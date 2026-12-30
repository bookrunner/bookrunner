package rules

import (
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

const (
	outcomeGrace = 10 * time.Minute
)

// Tracked reports whether an execution can receive an alert outcome.
func Tracked(exec *v1alpha1.RunbookExecution) bool {
	if exec == nil || exec.Spec.Trigger.Source != "alertmanager" {
		return false
	}
	_, ok := ParseAlertTime(exec.Annotations[v1alpha1.AnnotationAlertStartsAt])
	return ok
}

// AlertAlreadyCleared reports whether rule 2b must expire the execution.
func AlertAlreadyCleared(exec *v1alpha1.RunbookExecution) bool {
	if !Tracked(exec) {
		return false
	}
	_, ok := ParseAlertTime(exec.Annotations[v1alpha1.AnnotationAlertResolvedAt])
	return ok
}

// ParseAlertTime reads an RFC 3339 UTC timestamp.
func ParseAlertTime(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, value)
	}
	if err != nil || parsed.IsZero() {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

// OutcomeDecision is the result of the F2 decision table.
type OutcomeDecision struct {
	Ready           bool
	Result          string
	AlertResolvedAt *time.Time
	RecheckAt       time.Time
}

// DecideOutcome applies the F2 decision table. startedAt and finishedAt are whole seconds.
func DecideOutcome(now, startedAt, finishedAt time.Time, resolveWithin time.Duration, resolvedAt string) OutcomeDecision {
	cleared, hasCleared := ParseAlertTime(resolvedAt)
	if hasCleared {
		cleared = cleared.Truncate(time.Second)
		stamp := cleared
		if !cleared.After(startedAt) {
			return OutcomeDecision{Ready: true, Result: v1alpha1.OutcomeAlreadyResolved, AlertResolvedAt: &stamp}
		}
		if !cleared.After(finishedAt.Add(resolveWithin)) {
			return OutcomeDecision{Ready: true, Result: v1alpha1.OutcomeResolved, AlertResolvedAt: &stamp}
		}
		return OutcomeDecision{Ready: true, Result: v1alpha1.OutcomeNotResolved, AlertResolvedAt: &stamp}
	}
	deadline := finishedAt.Add(resolveWithin).Add(outcomeGrace)
	if !now.Before(deadline) {
		return OutcomeDecision{Ready: true, Result: v1alpha1.OutcomeNotResolved}
	}
	return OutcomeDecision{RecheckAt: deadline}
}

// ResolveWithin returns the runbook setting, or the default.
func ResolveWithin(rb *v1alpha1.Runbook) (time.Duration, error) {
	text := defaultResolveWithin
	if rb != nil && rb.Spec.Policy.ResolveWithin != "" {
		text = rb.Spec.Policy.ResolveWithin
	}
	return time.ParseDuration(text)
}

const defaultResolveWithin = "15m"
