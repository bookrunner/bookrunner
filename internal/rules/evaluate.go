package rules

import (
	"fmt"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	PhasePending  = v1alpha1.PhasePending
	PhaseRejected = v1alpha1.PhaseRejected
	PhaseExpired  = v1alpha1.PhaseExpired

	ReasonRunbookNotFound     = "RunbookNotFound"
	ReasonStartDeadline       = "StartDeadlinePassed"
	ReasonWaitingForRunbook   = "WaitingForRunbook"
	ReasonRunbookNotReady     = "RunbookNotReady"
	ReasonSuspended           = "Suspended"
	ReasonRequesterNotAllowed = "RequesterNotAllowed"
	ReasonInvalidParams       = "InvalidParams"
	ReasonOutOfScope          = "OutOfScope"
	ReasonWaitingForLock      = "WaitingForLock"
	ReasonLimitReached        = "LimitReached"

	readyCondition     = "Ready"
	defaultStartWithin = "30m"
	defaultLimitCount  = 3
	defaultLimitWindow = "24h"
)

// Input is everything Evaluate needs. The controller fills the cluster facts.
type Input struct {
	Now                     time.Time
	Execution               *v1alpha1.RunbookExecution
	Runbook                 *v1alpha1.Runbook
	NamespaceExists         bool
	NamespaceLabels         map[string]string
	NamespaceProtected      bool
	PriorExecutions         []PriorExecution
	LockFree                bool
	LockHeldByThisExecution bool
}

// PriorExecution is one stored execution for the same runbook and target.
type PriorExecution struct {
	Name      string
	StartedAt *time.Time
}

// Result is the first rule that did not pass, or Allowed if every rule passed.
type Result struct {
	Allowed        bool
	Phase          string
	Reason         string
	Message        string
	ResolvedParams map[string]string
	ResolvedTarget v1alpha1.Target
}

// Evaluate returns the first failing rule in the contract order.
func Evaluate(in Input) Result {
	return evaluate(in, true)
}

// EvaluatePreLock runs rules 1 to 7. The controller uses it before taking the lock.
func EvaluatePreLock(in Input) Result {
	return evaluate(in, false)
}

func evaluate(in Input, includeLockAndLimit bool) Result {
	if in.Execution == nil {
		return reject(ReasonInvalidParams, "execution is missing")
	}
	if in.Runbook == nil {
		return reject(ReasonRunbookNotFound, fmt.Sprintf("runbook %q was not found", in.Execution.Spec.RunbookRef))
	}

	deadline, err := StartDeadline(in.Execution, in.Runbook)
	if err != nil {
		return reject(ReasonRunbookNotReady, err.Error())
	}
	if in.Now.After(deadline) {
		return Result{
			Phase:   PhaseExpired,
			Reason:  ReasonStartDeadline,
			Message: "the start deadline has passed",
		}
	}

	if !runbookProcessed(in.Runbook) {
		return pending(ReasonWaitingForRunbook, "the runbook has not been processed for its current generation")
	}
	if !runbookReady(in.Runbook) {
		return reject(ReasonRunbookNotReady, "the runbook is not Ready")
	}
	if in.Runbook.Spec.Suspended {
		return reject(ReasonSuspended, "the runbook is suspended")
	}
	if !requesterAllowed(in.Runbook, in.Execution.Spec.Trigger.RequestedBy) {
		return reject(ReasonRequesterNotAllowed, fmt.Sprintf("requester %q is not allowed", in.Execution.Spec.Trigger.RequestedBy))
	}

	params, err := ResolveParams(in.Runbook, in.Execution.Spec.Params)
	if err != nil {
		return reject(ReasonInvalidParams, err.Error())
	}
	target, err := ResolveTarget(in.Runbook.Spec.Target, params)
	if err != nil {
		return reject(ReasonInvalidParams, err.Error())
	}

	if !in.NamespaceExists {
		return reject(ReasonOutOfScope, fmt.Sprintf("namespace %q does not exist", target.Namespace))
	}
	if in.NamespaceProtected {
		return reject(ReasonOutOfScope, fmt.Sprintf("namespace %q is protected", target.Namespace))
	}
	if err := MatchScope(in.Runbook.Spec.Policy.Scope, target, in.NamespaceLabels); err != nil {
		return reject(ReasonOutOfScope, err.Error())
	}

	if !includeLockAndLimit {
		return Result{
			Allowed:        true,
			ResolvedParams: params,
			ResolvedTarget: target,
		}
	}

	if !in.LockFree && !in.LockHeldByThisExecution {
		return pending(ReasonWaitingForLock, "another execution holds the target lock")
	}

	reached, err := LimitReached(in.Now, in.Runbook, in.Execution.Name, in.PriorExecutions)
	if err != nil {
		return reject(ReasonRunbookNotReady, err.Error())
	}
	if reached {
		return reject(ReasonLimitReached, "the run limit for this runbook and target is reached")
	}

	return Result{
		Allowed:        true,
		ResolvedParams: params,
		ResolvedTarget: target,
	}
}

// StartDeadline is creation time plus startWithin, or startBefore if that is earlier.
func StartDeadline(exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook) (time.Time, error) {
	startWithin := rb.Spec.Policy.StartWithin
	if startWithin == "" {
		startWithin = defaultStartWithin
	}
	window, err := time.ParseDuration(startWithin)
	if err != nil {
		return time.Time{}, fmt.Errorf("startWithin is invalid: %w", err)
	}
	deadline := exec.CreationTimestamp.Add(window)
	if exec.Spec.StartBefore != nil && exec.Spec.StartBefore.Time.Before(deadline) {
		deadline = exec.Spec.StartBefore.Time
	}
	return deadline, nil
}

// LimitReached reports whether the run limit is already used up.
// The current execution is ignored. Only executions with startedAt inside the
// window count. A count equal to the limit means the limit is reached.
func LimitReached(now time.Time, rb *v1alpha1.Runbook, currentName string, prior []PriorExecution) (bool, error) {
	count := rb.Spec.Policy.Limit.Count
	windowText := rb.Spec.Policy.Limit.Window
	if count == 0 {
		count = defaultLimitCount
	}
	if windowText == "" {
		windowText = defaultLimitWindow
	}
	window, err := time.ParseDuration(windowText)
	if err != nil {
		return false, fmt.Errorf("limit.window is invalid: %w", err)
	}
	cutoff := now.Add(-window)
	used := int32(0)
	for _, item := range prior {
		if item.Name == currentName || item.StartedAt == nil {
			continue
		}
		if item.StartedAt.Before(cutoff) || item.StartedAt.After(now) {
			continue
		}
		used++
	}
	return used >= count, nil
}

func runbookProcessed(rb *v1alpha1.Runbook) bool {
	cond := findReady(rb)
	return cond != nil && cond.ObservedGeneration == rb.Generation
}

func runbookReady(rb *v1alpha1.Runbook) bool {
	cond := findReady(rb)
	return cond != nil && cond.Status == metav1.ConditionTrue
}

func findReady(rb *v1alpha1.Runbook) *metav1.Condition {
	for i := range rb.Status.Conditions {
		if rb.Status.Conditions[i].Type == readyCondition {
			return &rb.Status.Conditions[i]
		}
	}
	return nil
}

func requesterAllowed(rb *v1alpha1.Runbook, requestedBy string) bool {
	for _, allowed := range rb.Spec.Policy.AllowedRequesters {
		if string(allowed) == requestedBy {
			return true
		}
	}
	return false
}

func reject(reason, message string) Result {
	return Result{Phase: PhaseRejected, Reason: reason, Message: message}
}

func pending(reason, message string) Result {
	return Result{Phase: PhasePending, Reason: reason, Message: message}
}
