package notify

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

func (n *Notifier) runReceiver(ctx context.Context, name string) {
	seen := map[string]struct{}{}
	attempts := map[string]int{}
	pendingRecord := map[string]string{}
	counted := map[string]struct{}{}
	backoff := time.Second
	var waitUntil time.Time
	var lastSlack time.Time
	var blockedAt time.Time
	blocked := false
	ticker := time.NewTicker(n.PollEvery)
	defer ticker.Stop()
	for {
		n.round(ctx, name, seen, attempts, pendingRecord, counted, &backoff, &waitUntil, &lastSlack, &blockedAt, &blocked)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (n *Notifier) round(ctx context.Context, name string, seen map[string]struct{}, attempts map[string]int, pendingRecord map[string]string, counted map[string]struct{}, backoff *time.Duration, waitUntil, lastSlack, blockedAt *time.Time, blocked *bool) {
	cfg := n.current()
	if cfg == nil {
		return
	}
	recv, ok := findReceiver(cfg, name)
	if !ok {
		return
	}
	executions, runbooks, err := n.listObjects(ctx)
	if err != nil {
		return
	}
	now := n.now()
	due, drops := collectEvents(now, recv, cfg, executions, runbooks, seen, attempts)
	due = withoutPending(due, pendingRecord)
	for _, event := range drops {
		if _, pending := pendingRecord[event.key]; pending {
			continue
		}
		n.dropEvent(ctx, recv, event, pendingRecord, counted, blocked, blockedAt, now)
	}
	n.updateOldest(name, due, now)
	if *blocked {
		if blockedAt.IsZero() || now.Sub(*blockedAt) >= 60*time.Second {
			n.retryBlocked(ctx, recv, executions, runbooks, pendingRecord, counted, blocked)
			*blockedAt = now
		}
		return
	}
	n.confirmPending(ctx, recv, executions, runbooks, pendingRecord, counted, blocked, blockedAt, now)
	if *blocked {
		return
	}
	if now.Before(*waitUntil) {
		return
	}
	sort.Slice(due, func(i, j int) bool {
		if due[i].attempts != due[j].attempts {
			return due[i].attempts < due[j].attempts
		}
		return due[i].eventTime.Before(due[j].eventTime)
	})
	toSend := due
	if recv.Type == "slack" {
		toSend = slackBatch(due, now)
	}
	client := newHTTPClient(cfg, recv)
	defer client.CloseIdleConnections()
	for _, event := range toSend {
		if recv.Type == "slack" && !lastSlack.IsZero() && now.Sub(*lastSlack) < time.Second {
			time.Sleep(time.Second - now.Sub(*lastSlack))
			now = n.now()
		}
		result, retry := n.deliver(ctx, client, cfg, recv, event)
		if recv.Type == "slack" {
			*lastSlack = n.now()
		}
		switch result {
		case resultSent, resultDropped:
			members := event.members
			if len(members) == 0 {
				members = []pendingEvent{event}
			}
			for _, member := range members {
				pendingRecord[member.key] = result
			}
			for _, member := range members {
				if !n.storeRecord(ctx, recv, member, result, pendingRecord, counted, blocked, blockedAt, now) {
					return
				}
			}
			*backoff = time.Second
			*waitUntil = time.Time{}
		default:
			countResult(recv.Name, event.kind, "failed")
			attempts[event.key]++
			wait := *backoff
			if retry > wait {
				wait = retry
			}
			*waitUntil = n.now().Add(wait)
			if *backoff < 60*time.Second {
				*backoff *= 2
				if *backoff > 60*time.Second {
					*backoff = 60 * time.Second
				}
			}
			return
		}
	}
}

func (n *Notifier) deliver(ctx context.Context, client *http.Client, cfg *Config, recv Receiver, event pendingEvent) (string, time.Duration) {
	rawURL, err := receiverURL(n.SecretDir, recv)
	if err != nil {
		log.Printf("receiver %s: %v", recv.Name, err)
		return "", 0
	}
	var body []byte
	headers := map[string]string{}
	if recv.Type == "slack" {
		body = slackBody(slackText(n.Cluster, event))
	} else {
		msg := n.messageFor(event)
		body, err = encodeMessage(msg)
		if err != nil {
			return "", 0
		}
		headers = webhookHeaders(event, readSecret(n.SecretDir, recv.Name+".token"), readSecret(n.SecretDir, recv.Name+".hmac"), body)
	}
	sent := postJSON(ctx, client, rawURL, headers, body)
	if sent.err != nil {
		log.Printf("receiver %s: %s", recv.Name, safeError(sent.err))
		return "", 0
	}
	switch {
	case sent.status >= 200 && sent.status < 300:
		return resultSent, 0
	case sent.status == 400 || sent.status == 413 || sent.status == 422:
		return resultDropped, 0
	default:
		log.Printf("receiver %s: status %d", recv.Name, sent.status)
		return "", sent.retryAfter
	}
}

func (n *Notifier) messageFor(event pendingEvent) Message {
	now := n.now()
	if event.exec != nil {
		return executionMessage(event.kind, event.eventTime, now, n.Cluster, event.exec, event.runbook)
	}
	return runbookMessage(event.kind, event.eventTime, now, n.Cluster, event.runbook)
}

func (n *Notifier) dropEvent(ctx context.Context, recv Receiver, event pendingEvent, pendingRecord map[string]string, counted map[string]struct{}, blocked *bool, blockedAt *time.Time, now time.Time) {
	pendingRecord[event.key] = resultDropped
	n.storeRecord(ctx, recv, event, resultDropped, pendingRecord, counted, blocked, blockedAt, now)
}

func (n *Notifier) confirmPending(ctx context.Context, recv Receiver, executions []v1alpha1.RunbookExecution, runbooks []v1alpha1.Runbook, pendingRecord map[string]string, counted map[string]struct{}, blocked *bool, blockedAt *time.Time, now time.Time) {
	for key, result := range pendingRecord {
		if cacheRecorded(key, recv.Name, executions, runbooks) {
			delete(pendingRecord, key)
			delete(counted, key)
			continue
		}
		event, found := findEvent(nil, executions, runbooks, key)
		if !found {
			delete(pendingRecord, key)
			delete(counted, key)
			continue
		}
		if !n.storeRecord(ctx, recv, event, result, pendingRecord, counted, blocked, blockedAt, now) {
			return
		}
	}
}

func (n *Notifier) retryBlocked(ctx context.Context, recv Receiver, executions []v1alpha1.RunbookExecution, runbooks []v1alpha1.Runbook, pendingRecord map[string]string, counted map[string]struct{}, blocked *bool) {
	now := n.now()
	var blockedAt time.Time
	n.confirmPending(ctx, recv, executions, runbooks, pendingRecord, counted, blocked, &blockedAt, now)
	if *blocked {
		return
	}
	if len(pendingRecord) == 0 || allPendingStored(pendingRecord, counted) {
		*blocked = false
		n.setReceiverBlocked(recv.Name, false)
		if !n.anyReceiverBlocked() {
			setConfigValid(true, true)
		}
	}
}

func (n *Notifier) storeRecord(ctx context.Context, recv Receiver, event pendingEvent, result string, pendingRecord map[string]string, counted map[string]struct{}, blocked *bool, blockedAt *time.Time, now time.Time) bool {
	stored, err := recordEvent(ctx, n.Client, event, recv.Name, result)
	if err != nil {
		return false
	}
	if !stored {
		n.blockSends(recv.Name, blocked)
		*blockedAt = now
		return false
	}
	if _, ok := counted[event.key]; !ok {
		countResult(recv.Name, event.kind, resultName(result))
		counted[event.key] = struct{}{}
	}
	return true
}

func (n *Notifier) blockSends(receiver string, blocked *bool) {
	*blocked = true
	n.setReceiverBlocked(receiver, true)
	setConfigValid(false, true)
	log.Printf("notification records are not stored; upgrade the CRDs")
}

func withoutPending(due []pendingEvent, pendingRecord map[string]string) []pendingEvent {
	if len(pendingRecord) == 0 {
		return due
	}
	out := due[:0]
	for _, event := range due {
		if _, pending := pendingRecord[event.key]; pending {
			continue
		}
		out = append(out, event)
	}
	return out
}

func cacheRecorded(key, receiver string, executions []v1alpha1.RunbookExecution, runbooks []v1alpha1.Runbook) bool {
	event, found := findEvent(nil, executions, runbooks, key)
	if !found {
		return false
	}
	if event.exec != nil {
		return recordedExec(event.exec, receiver, event.kind)
	}
	if event.runbook != nil {
		return recordedRunbook(event.runbook, receiver, event.kind, event.eventTime)
	}
	return false
}

func allPendingStored(pendingRecord map[string]string, counted map[string]struct{}) bool {
	for key := range pendingRecord {
		if _, ok := counted[key]; !ok {
			return false
		}
	}
	return true
}

func (n *Notifier) updateOldest(receiver string, due []pendingEvent, now time.Time) {
	oldest := 0.0
	for _, event := range due {
		age := now.Sub(event.eventTime).Seconds()
		if age > oldest {
			oldest = age
		}
	}
	oldestPending.WithLabelValues(receiver).Set(oldest)
}

func slackBatch(due []pendingEvent, now time.Time) []pendingEvent {
	var immediate []pendingEvent
	groups := map[string][]pendingEvent{}
	for _, event := range due {
		if event.kind == "finished" && (event.phase == v1alpha1.PhaseRejected || event.phase == v1alpha1.PhaseExpired) {
			key := event.phase + "/" + event.runbookName + "/" + event.reason
			groups[key] = append(groups[key], event)
			continue
		}
		immediate = append(immediate, event)
	}
	for _, members := range groups {
		oldest := members[0].eventTime
		for _, member := range members[1:] {
			if member.eventTime.Before(oldest) {
				oldest = member.eventTime
			}
		}
		if now.Sub(oldest) < groupWait {
			continue
		}
		if len(members) == 1 {
			immediate = append(immediate, members[0])
			continue
		}
		group := members[0]
		group.count = len(members)
		group.members = members
		group.key = "group-" + group.phase + "-" + group.runbookName + "-" + group.reason
		immediate = append(immediate, group)
	}
	return immediate
}

func findReceiver(cfg *Config, name string) (Receiver, bool) {
	for _, recv := range cfg.Receivers {
		if recv.Name == name {
			return recv, true
		}
	}
	return Receiver{}, false
}

func findEvent(due []pendingEvent, executions []v1alpha1.RunbookExecution, runbooks []v1alpha1.Runbook, key string) (pendingEvent, bool) {
	for _, event := range due {
		if event.key == key {
			return event, true
		}
	}
	byName := map[string]*v1alpha1.Runbook{}
	for i := range runbooks {
		byName[runbooks[i].Name] = &runbooks[i]
	}
	for i := range executions {
		exec := &executions[i]
		rb := byName[exec.Spec.RunbookRef]
		if event, ok := finishedEvent(exec, rb); ok && event.key == key {
			return event, true
		}
		if event, ok := outcomeEvent(exec, rb); ok && event.key == key {
			return event, true
		}
	}
	for i := range runbooks {
		rb := &runbooks[i]
		if event, ok := pausedEvent(rb); ok && event.key == key {
			return event, true
		}
		if cond := pausedCondition(rb); cond != nil {
			event := baseRunbookEvent(rb, "resumed", cond.LastTransitionTime.Time)
			if event.key == key {
				return event, true
			}
		}
	}
	return pendingEvent{}, false
}

func resultName(result string) string {
	if result == resultDropped {
		return "dropped"
	}
	return "sent"
}

func safeError(err error) string {
	if urlErr, ok := err.(*url.Error); ok {
		if urlErr.Err != nil {
			return urlErr.Err.Error()
		}
		return "request failed"
	}
	return err.Error()
}
