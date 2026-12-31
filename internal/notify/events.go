package notify

import (
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	finalizerCleanup = "bookrunner.github.io/cleanup"
	maxAge           = time.Hour
	groupWait        = 5 * time.Minute
	resultSent       = "Sent"
	resultDropped    = "Dropped"
)

type pendingEvent struct {
	key           string
	kind          string
	eventTime     time.Time
	attempts      int
	exec          *v1alpha1.RunbookExecution
	runbook       *v1alpha1.Runbook
	phase         string
	reason        string
	message       string
	runbookName   string
	owner         string
	mode          string
	targetKind    string
	targetNS      string
	targetName    string
	paramText     string
	duration      string
	exitCode      *int32
	outcome       string
	clearAfter    string
	clearedDuring bool
	resolveWithin string
	count         int
	members       []pendingEvent
}

func collectEvents(now time.Time, recv Receiver, cfg *Config, executions []v1alpha1.RunbookExecution, runbooks []v1alpha1.Runbook, seen map[string]struct{}, attempts map[string]int) (due []pendingEvent, drop []pendingEvent) {
	byName := map[string]*v1alpha1.Runbook{}
	for i := range runbooks {
		byName[runbooks[i].Name] = &runbooks[i]
	}
	for i := range executions {
		exec := &executions[i]
		rb := byName[exec.Spec.RunbookRef]
		if event, ok := finishedEvent(exec, rb); ok {
			classify(now, recv, cfg, event, recordedExec(exec, recv.Name, "finished"), seen, attempts, &due, &drop)
		}
		if event, ok := outcomeEvent(exec, rb); ok {
			if finishedStillDue(now, recv, cfg, exec, rb, seen) {
				continue
			}
			classify(now, recv, cfg, event, recordedExec(exec, recv.Name, "outcome"), seen, attempts, &due, &drop)
		}
	}
	for i := range runbooks {
		rb := &runbooks[i]
		if event, ok := pausedEvent(rb); ok {
			classify(now, recv, cfg, event, recordedRunbook(rb, recv.Name, "paused", event.eventTime), seen, attempts, &due, &drop)
		}
		if event, ok := resumedEvent(rb, recv.Name); ok {
			classify(now, recv, cfg, event, recordedRunbook(rb, recv.Name, "resumed", event.eventTime), seen, attempts, &due, &drop)
		}
	}
	return due, drop
}

func classify(now time.Time, recv Receiver, cfg *Config, event pendingEvent, recorded bool, seen map[string]struct{}, attempts map[string]int, due, drop *[]pendingEvent) {
	if recorded || !ruleSends(cfg, recv.Name, event) {
		return
	}
	age := now.Sub(event.eventTime)
	if age <= maxAge {
		seen[event.key] = struct{}{}
		event.attempts = attempts[event.key]
		*due = append(*due, event)
		return
	}
	if _, ok := seen[event.key]; ok {
		*drop = append(*drop, event)
	}
}

func finishedStillDue(now time.Time, recv Receiver, cfg *Config, exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook, seen map[string]struct{}) bool {
	event, ok := finishedEvent(exec, rb)
	if !ok || recordedExec(exec, recv.Name, "finished") || !ruleSends(cfg, recv.Name, event) {
		return false
	}
	if now.Sub(event.eventTime) <= maxAge {
		return true
	}
	_, seenBefore := seen[event.key]
	return seenBefore
}

func finishedEvent(exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook) (pendingEvent, bool) {
	if !finalPhase(exec.Status.Phase) || exec.Status.FinishedAt == nil || hasFinalizer(exec) {
		return pendingEvent{}, false
	}
	event := baseExecEvent(exec, rb, "finished", exec.Status.FinishedAt.Time)
	return event, true
}

func outcomeEvent(exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook) (pendingEvent, bool) {
	if exec.Status.Outcome == nil {
		return pendingEvent{}, false
	}
	event := baseExecEvent(exec, rb, "outcome", exec.Status.Outcome.DecidedAt.Time)
	event.outcome = exec.Status.Outcome.Result
	if exec.Status.Resolved != nil {
		event.resolveWithin = exec.Status.Resolved.ResolveWithin
	}
	if exec.Status.Outcome.AlertResolvedAt != nil && exec.Status.FinishedAt != nil {
		cleared := exec.Status.Outcome.AlertResolvedAt.Time
		finished := exec.Status.FinishedAt.Time
		if !cleared.After(finished) {
			event.clearedDuring = true
		} else {
			event.clearAfter = formatDuration(finished, cleared)
		}
	}
	return event, true
}

func pausedEvent(rb *v1alpha1.Runbook) (pendingEvent, bool) {
	cond := pausedCondition(rb)
	if cond == nil || cond.Status != metav1.ConditionTrue {
		return pendingEvent{}, false
	}
	return baseRunbookEvent(rb, "paused", cond.LastTransitionTime.Time), true
}

func resumedEvent(rb *v1alpha1.Runbook, receiver string) (pendingEvent, bool) {
	cond := pausedCondition(rb)
	if cond == nil || cond.Status != metav1.ConditionFalse {
		return pendingEvent{}, false
	}
	rec := rb.Status.Notifications[receiver]
	if rec.Paused == nil || rec.Paused.Result != resultSent {
		return pendingEvent{}, false
	}
	if rec.Resumed != nil && !rec.Resumed.TransitionTime.Time.Before(cond.LastTransitionTime.Time) {
		return pendingEvent{}, false
	}
	event := baseRunbookEvent(rb, "resumed", cond.LastTransitionTime.Time)
	event.reason = cond.Reason
	return event, true
}

func baseExecEvent(exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook, kind string, at time.Time) pendingEvent {
	event := pendingEvent{
		key:         string(exec.UID) + "-" + kind,
		kind:        kind,
		eventTime:   at,
		exec:        exec,
		runbook:     rb,
		phase:       exec.Status.Phase,
		reason:      exec.Status.Reason,
		message:     exec.Status.Message,
		runbookName: exec.Spec.RunbookRef,
		exitCode:    exec.Status.ExitCode,
		count:       1,
		paramText:   sortedParamText(executionParams(exec)),
	}
	event.runbook = rb
	if rb != nil {
		event.owner = rb.Spec.Owner
		event.runbookName = rb.Name
	}
	if exec.Status.Resolved != nil {
		event.mode = exec.Status.Resolved.Mode
		event.targetKind = exec.Status.Resolved.Target.Kind
		event.targetNS = exec.Status.Resolved.Target.Namespace
		event.targetName = exec.Status.Resolved.Target.Name
	}
	if exec.Status.StartedAt != nil && exec.Status.FinishedAt != nil {
		event.duration = formatDuration(exec.Status.StartedAt.Time, exec.Status.FinishedAt.Time)
	}
	return event
}

func baseRunbookEvent(rb *v1alpha1.Runbook, kind string, at time.Time) pendingEvent {
	event := pendingEvent{
		key:         string(rb.UID) + "-" + kind + "-" + formatTime(at),
		kind:        kind,
		eventTime:   at,
		runbook:     rb,
		runbookName: rb.Name,
		owner:       rb.Spec.Owner,
		mode:        rb.Spec.Policy.Mode,
		count:       1,
	}
	if cond := pausedCondition(rb); cond != nil {
		event.reason = cond.Reason
		event.message = cond.Message
	}
	return event
}

func recordedExec(exec *v1alpha1.RunbookExecution, receiver, event string) bool {
	rec, ok := exec.Status.Notifications[receiver]
	if !ok {
		return false
	}
	switch event {
	case "finished":
		return rec.Finished == resultSent || rec.Finished == resultDropped
	case "outcome":
		return rec.Outcome == resultSent || rec.Outcome == resultDropped
	default:
		return false
	}
}

func recordedRunbook(rb *v1alpha1.Runbook, receiver, event string, at time.Time) bool {
	rec, ok := rb.Status.Notifications[receiver]
	if !ok {
		return false
	}
	var got *v1alpha1.NotificationRecord
	if event == "paused" {
		got = rec.Paused
	} else {
		got = rec.Resumed
	}
	if got == nil {
		return false
	}
	return got.TransitionTime.Time.Equal(at) && (got.Result == resultSent || got.Result == resultDropped)
}

func ruleSends(cfg *Config, receiver string, event pendingEvent) bool {
	if len(cfg.Rules) == 0 {
		return true
	}
	for _, rule := range cfg.Rules {
		if !contains(rule.Receivers, receiver) {
			continue
		}
		if len(rule.Events) > 0 && !contains(rule.Events, event.kind) {
			continue
		}
		if event.kind == "finished" && len(rule.Phases) > 0 && !contains(rule.Phases, event.phase) {
			continue
		}
		if rule.Match.Owner != "" && rule.Match.Owner != event.owner {
			continue
		}
		if rule.Match.Runbook != "" && rule.Match.Runbook != event.runbookName {
			continue
		}
		if rule.Match.Mode != "" && rule.Match.Mode != event.mode {
			continue
		}
		return true
	}
	return false
}

func hasFinalizer(exec *v1alpha1.RunbookExecution) bool {
	for _, item := range exec.Finalizers {
		if item == finalizerCleanup {
			return true
		}
	}
	return false
}

func pausedCondition(rb *v1alpha1.Runbook) *metav1.Condition {
	return meta.FindStatusCondition(rb.Status.Conditions, v1alpha1.ConditionPaused)
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
