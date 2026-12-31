package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Message is the webhook JSON body.
type Message struct {
	Version   string            `json:"version"`
	ID        string            `json:"id"`
	Event     string            `json:"event"`
	EventTime string            `json:"eventTime"`
	SentAt    string            `json:"sentAt"`
	Cluster   string            `json:"cluster,omitempty"`
	Runbook   MessageRunbook    `json:"runbook"`
	Execution *MessageExecution `json:"execution,omitempty"`
}

// MessageRunbook is the runbook part of a notification.
type MessageRunbook struct {
	Name       string `json:"name"`
	Owner      string `json:"owner,omitempty"`
	Generation int64  `json:"generation,omitempty"`
	Paused     *bool  `json:"paused,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Message    string `json:"message,omitempty"`
}

// MessageExecution is the execution part of a notification.
type MessageExecution struct {
	Name          string            `json:"name"`
	UID           string            `json:"uid"`
	Phase         string            `json:"phase,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Message       string            `json:"message,omitempty"`
	ExitCode      *int32            `json:"exitCode,omitempty"`
	Mode          string            `json:"mode,omitempty"`
	Target        *v1alpha1.Target  `json:"target,omitempty"`
	Params        map[string]string `json:"params,omitempty"`
	Source        string            `json:"source,omitempty"`
	RequestedBy   string            `json:"requestedBy,omitempty"`
	CorrelationID string            `json:"correlationId,omitempty"`
	CreatedAt     string            `json:"createdAt,omitempty"`
	StartedAt     string            `json:"startedAt,omitempty"`
	FinishedAt    string            `json:"finishedAt,omitempty"`
	Outcome       *MessageOutcome   `json:"outcome,omitempty"`
}

// MessageOutcome is the F2 outcome in a notification.
type MessageOutcome struct {
	Result          string `json:"result"`
	AlertResolvedAt string `json:"alertResolvedAt,omitempty"`
}

func executionMessage(event string, eventTime time.Time, sentAt time.Time, cluster string, exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook) Message {
	msg := Message{
		Version:   "v1",
		ID:        string(exec.UID) + "-" + event,
		Event:     event,
		EventTime: formatTime(eventTime),
		SentAt:    formatTime(sentAt),
		Cluster:   cluster,
		Runbook:   MessageRunbook{Name: exec.Spec.RunbookRef},
		Execution: &MessageExecution{
			Name:          exec.Name,
			UID:           string(exec.UID),
			Phase:         exec.Status.Phase,
			Reason:        exec.Status.Reason,
			Message:       exec.Status.Message,
			ExitCode:      exec.Status.ExitCode,
			Source:        exec.Spec.Trigger.Source,
			RequestedBy:   exec.Spec.Trigger.RequestedBy,
			CorrelationID: exec.Spec.Trigger.CorrelationID,
			CreatedAt:     formatTime(exec.CreationTimestamp.Time),
		},
	}
	if rb != nil {
		msg.Runbook.Owner = rb.Spec.Owner
	}
	if exec.Status.Resolved != nil {
		msg.Runbook.Generation = exec.Status.Resolved.RunbookGeneration
		msg.Execution.Mode = exec.Status.Resolved.Mode
		target := exec.Status.Resolved.Target
		msg.Execution.Target = &target
	}
	msg.Execution.Params = executionParams(exec)
	if exec.Status.StartedAt != nil {
		msg.Execution.StartedAt = formatTime(exec.Status.StartedAt.Time)
	}
	if exec.Status.FinishedAt != nil {
		msg.Execution.FinishedAt = formatTime(exec.Status.FinishedAt.Time)
	}
	if exec.Status.Outcome != nil {
		out := &MessageOutcome{Result: exec.Status.Outcome.Result}
		if exec.Status.Outcome.AlertResolvedAt != nil {
			out.AlertResolvedAt = formatTime(exec.Status.Outcome.AlertResolvedAt.Time)
		}
		msg.Execution.Outcome = out
	}
	return msg
}

func runbookMessage(event string, eventTime time.Time, sentAt time.Time, cluster string, rb *v1alpha1.Runbook) Message {
	paused := false
	reason, message := "", ""
	if cond := pausedCondition(rb); cond != nil {
		paused = cond.Status == metav1.ConditionTrue
		reason = cond.Reason
		message = cond.Message
	}
	return Message{
		Version:   "v1",
		ID:        string(rb.UID) + "-" + event + "-" + formatTime(eventTime),
		Event:     event,
		EventTime: formatTime(eventTime),
		SentAt:    formatTime(sentAt),
		Cluster:   cluster,
		Runbook: MessageRunbook{
			Name:       rb.Name,
			Owner:      rb.Spec.Owner,
			Generation: rb.Generation,
			Paused:     &paused,
			Reason:     reason,
			Message:    message,
		},
	}
}

func executionParams(exec *v1alpha1.RunbookExecution) map[string]string {
	src := map[string]string{}
	if exec.Status.Resolved != nil && len(exec.Status.Resolved.Params) > 0 {
		for k, v := range exec.Status.Resolved.Params {
			src[k] = string(v)
		}
		return src
	}
	if len(exec.Spec.Params) == 0 {
		return nil
	}
	for k, v := range exec.Spec.Params {
		src[k] = string(v)
	}
	return src
}

func encodeMessage(msg Message) ([]byte, error) {
	return json.Marshal(msg)
}

func signBody(key string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func cutRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func sortedParamText(params map[string]string) string {
	if len(params) == 0 {
		return ""
	}
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		value := cutRunes(params[name], 100)
		parts = append(parts, name+"="+value)
	}
	out := parts[0]
	for _, part := range parts[1:] {
		out += ", " + part
	}
	return out
}
