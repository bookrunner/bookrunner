package rules

import (
	"fmt"
	"sort"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	PhasePending  = v1alpha1.PhasePending
	PhaseRejected = v1alpha1.PhaseRejected
	PhaseExpired  = v1alpha1.PhaseExpired

	ReasonRunbookNotFound     = v1alpha1.ReasonRunbookNotFound
	ReasonStartDeadline       = v1alpha1.ReasonStartDeadline
	ReasonAlertResolved       = v1alpha1.ReasonAlertResolved
	ReasonWaitingForRunbook   = v1alpha1.ReasonWaitingForRunbook
	ReasonRunbookNotReady     = v1alpha1.ReasonRunbookNotReady
	ReasonSuspended           = v1alpha1.ReasonSuspended
	ReasonRunbookPaused       = v1alpha1.ReasonRunbookPaused
	ReasonRequesterNotAllowed = v1alpha1.ReasonRequesterNotAllowed
	ReasonInvalidParams       = v1alpha1.ReasonInvalidParams
	ReasonOutOfScope          = v1alpha1.ReasonOutOfScope
	ReasonWaitingForLock      = v1alpha1.ReasonWaitingForLock
	ReasonLimitReached        = v1alpha1.ReasonLimitReached
	ReasonTotalLimitReached   = v1alpha1.ReasonTotalLimitReached
	ReasonWaitingForCapacity  = v1alpha1.ReasonWaitingForCapacity

	readyCondition       = v1alpha1.ConditionReady
	pausedCondition      = v1alpha1.ConditionPaused
	defaultStartWithin   = "30m"
	defaultLimitCount    = 3
	defaultLimitWindow   = "24h"
	defaultTotalCount    = 20
	defaultTotalWindow   = "1h"
	defaultMaxConcurrent = 5
	defaultPauseAfter    = 3
	defaultGlobalCap     = 10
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
	RunbookExecutions       []ExecutionFact
	ActiveExecutions        []ExecutionFact
	LockFree                bool
	LockHeldByThisExecution bool
	AlreadyActive           bool
	MaxConcurrentExecutions int32
}

// PriorExecution is one stored execution for the same runbook and target.
type PriorExecution struct {
	Name      string
	StartedAt *time.Time
}

// ExecutionFact is one stored execution used for limits, capacity and pausing.
type ExecutionFact struct {
	Name       string
	Runbook    string
	Phase      string
	Reason     string
	StartedAt  *time.Time
	FinishedAt *time.Time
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

// EvaluatePreLock runs rules 1 to 10. The controller uses it before taking the lock.
func EvaluatePreLock(in Input) Result {
	return evaluate(in, false)
}

// EvaluateEarly runs rules 1, 2 and 2b.
func EvaluateEarly(in Input) Result {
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
	if AlertAlreadyCleared(in.Execution) {
		return Result{
			Phase:   PhaseExpired,
			Reason:  ReasonAlertResolved,
			Message: "the alert has already cleared",
		}
	}
	return Result{Allowed: true}
}

// EvaluateProcessed runs rule 3a.
func EvaluateProcessed(in Input) Result {
	if in.Runbook == nil {
		return reject(ReasonRunbookNotFound, "runbook was not found")
	}
	if !RunbookProcessed(in.Runbook) {
		return pending(ReasonWaitingForRunbook, "the runbook has not been processed for its current generation or resume request")
	}
	return Result{Allowed: true}
}

// EvaluateAdmission runs rules 3b to 7.
func EvaluateAdmission(in Input) Result {
	if in.Runbook == nil {
		return reject(ReasonRunbookNotFound, "runbook was not found")
	}
	if !runbookReady(in.Runbook) {
		return reject(ReasonRunbookNotReady, "the runbook is not Ready")
	}
	if in.Runbook.Spec.Suspended {
		return reject(ReasonSuspended, "the runbook is suspended")
	}
	if paused, message := pausedNow(in); paused {
		return reject(ReasonRunbookPaused, message)
	}
	if in.Execution == nil || !requesterAllowed(in.Runbook, in.Execution.Spec.Trigger.RequestedBy) {
		requestedBy := ""
		if in.Execution != nil {
			requestedBy = in.Execution.Spec.Trigger.RequestedBy
		}
		return reject(ReasonRequesterNotAllowed, fmt.Sprintf("requester %q is not allowed", requestedBy))
	}

	params, err := ResolveParams(in.Runbook, executionParams(in))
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
	return Result{
		Allowed:        true,
		ResolvedParams: params,
		ResolvedTarget: target,
	}
}

func evaluate(in Input, includeLock bool) Result {
	if result := EvaluateEarly(in); !result.Allowed {
		return result
	}
	if result := EvaluateProcessed(in); !result.Allowed {
		return result
	}
	result := EvaluateAdmission(in)
	if !result.Allowed {
		return result
	}

	if !in.AlreadyActive {
		reached, err := LimitReached(in.Now, in.Runbook, in.Execution.Name, in.PriorExecutions)
		if err != nil {
			return reject(ReasonRunbookNotReady, err.Error())
		}
		if reached {
			return reject(ReasonLimitReached, "the run limit for this runbook and target is reached")
		}
		reached, err = TotalLimitReached(in.Now, in.Runbook, in.Execution.Name, in.RunbookExecutions)
		if err != nil {
			return reject(ReasonRunbookNotReady, err.Error())
		}
		if reached {
			return reject(ReasonTotalLimitReached, "the total run limit for this runbook is reached")
		}
		if message := capacityMessage(in); message != "" {
			return pending(ReasonWaitingForCapacity, message)
		}
	}

	if includeLock && !in.LockFree && !in.LockHeldByThisExecution {
		return pending(ReasonWaitingForLock, "another execution holds the target lock")
	}

	return Result{
		Allowed:        true,
		ResolvedParams: result.ResolvedParams,
		ResolvedTarget: result.ResolvedTarget,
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
func LimitReached(now time.Time, rb *v1alpha1.Runbook, currentName string, prior []PriorExecution) (bool, error) {
	count, window, err := limitWindow(rb.Spec.Policy.Limit, defaultLimitCount, defaultLimitWindow, "limit")
	if err != nil {
		return false, err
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

// TotalLimitReached reports whether the runbook-wide limit is already used up.
func TotalLimitReached(now time.Time, rb *v1alpha1.Runbook, currentName string, executions []ExecutionFact) (bool, error) {
	count, window, err := limitWindow(rb.Spec.Policy.TotalLimit, defaultTotalCount, defaultTotalWindow, "totalLimit")
	if err != nil {
		return false, err
	}
	cutoff := now.Add(-window)
	used := int32(0)
	for _, item := range executions {
		if item.Name == currentName || item.Runbook != rb.Name {
			continue
		}
		if item.StartedAt != nil && !item.StartedAt.Before(cutoff) && !item.StartedAt.After(now) {
			used++
			continue
		}
		if item.StartedAt == nil && IsActive(item) {
			used++
		}
	}
	return used >= count, nil
}

// IsActive reports whether an execution uses capacity.
func IsActive(item ExecutionFact) bool {
	switch item.Phase {
	case v1alpha1.PhaseSucceeded, v1alpha1.PhaseSkipped, v1alpha1.PhaseFailed, v1alpha1.PhaseRejected, v1alpha1.PhaseExpired, "":
		return false
	case v1alpha1.PhaseRunning:
		return true
	case v1alpha1.PhasePending:
		return item.Reason == v1alpha1.ReasonPreparingAccess || item.Reason == v1alpha1.ReasonStarting
	default:
		return false
	}
}

// MustPause reports whether the runbook has failed too often.
func MustPause(rb *v1alpha1.Runbook, executions []ExecutionFact) (bool, []string) {
	need := pauseAfter(rb)
	if need == 0 {
		return false, nil
	}
	var finished []ExecutionFact
	for _, item := range executions {
		if item.Runbook != "" && item.Runbook != rb.Name {
			continue
		}
		if item.FinishedAt == nil {
			continue
		}
		if rb.Status.FailuresCountedSince != nil && !item.FinishedAt.After(rb.Status.FailuresCountedSince.Time) {
			continue
		}
		switch item.Phase {
		case v1alpha1.PhaseSucceeded, v1alpha1.PhaseSkipped, v1alpha1.PhaseFailed:
			finished = append(finished, item)
		}
	}
	sort.Slice(finished, func(i, j int) bool {
		if !finished[i].FinishedAt.Equal(*finished[j].FinishedAt) {
			return finished[i].FinishedAt.After(*finished[j].FinishedAt)
		}
		return finished[i].Name < finished[j].Name
	})
	if int32(len(finished)) < need {
		return false, nil
	}
	names := make([]string, 0, need)
	for i := int32(0); i < need; i++ {
		if finished[i].Phase != v1alpha1.PhaseFailed {
			return false, nil
		}
		names = append(names, finished[i].Name)
	}
	return true, names
}

// RunbookProcessed reports whether rule 3a passes.
func RunbookProcessed(rb *v1alpha1.Runbook) bool {
	cond := findReady(rb)
	if cond == nil || cond.ObservedGeneration != rb.Generation {
		return false
	}
	request := rb.Annotations[v1alpha1.AnnotationResumeRequest]
	return request == "" || request == rb.Status.LastResumeRequest
}

func capacityMessage(in Input) string {
	self := ""
	runbook := ""
	if in.Execution != nil {
		self = in.Execution.Name
	}
	if in.Runbook != nil {
		runbook = in.Runbook.Name
	}
	perRunbook := maxConcurrent(in.Runbook)
	activeForRunbook := int32(0)
	activeAll := int32(0)
	for _, item := range in.ActiveExecutions {
		if item.Name == self || !IsActive(item) {
			continue
		}
		activeAll++
		if item.Runbook == runbook {
			activeForRunbook++
		}
	}
	if activeForRunbook >= perRunbook {
		return fmt.Sprintf("%d of %d runs of %s are active", activeForRunbook, perRunbook, runbook)
	}
	global := in.MaxConcurrentExecutions
	if global == 0 {
		global = defaultGlobalCap
	}
	if activeAll >= global {
		return fmt.Sprintf("%d of %d runs are active", activeAll, global)
	}
	return ""
}

func pausedNow(in Input) (bool, string) {
	if in.Runbook == nil {
		return false, ""
	}
	if cond := findCondition(in.Runbook, pausedCondition); cond != nil && cond.Status == metav1.ConditionTrue {
		return true, "the runbook is paused after consecutive failures"
	}
	if pause, names := MustPause(in.Runbook, in.RunbookExecutions); pause {
		return true, fmt.Sprintf("the runbook is paused after consecutive failures: %v", names)
	}
	return false, ""
}

func pauseAfter(rb *v1alpha1.Runbook) int32 {
	if rb.Spec.Policy.PauseAfterFailures == nil {
		return defaultPauseAfter
	}
	return *rb.Spec.Policy.PauseAfterFailures
}

func maxConcurrent(rb *v1alpha1.Runbook) int32 {
	if rb == nil || rb.Spec.Policy.MaxConcurrent == 0 {
		return defaultMaxConcurrent
	}
	return rb.Spec.Policy.MaxConcurrent
}

func limitWindow(limit v1alpha1.Limit, defaultCount int32, defaultWindow, name string) (int32, time.Duration, error) {
	count := limit.Count
	windowText := limit.Window
	if count == 0 {
		count = defaultCount
	}
	if windowText == "" {
		windowText = defaultWindow
	}
	window, err := time.ParseDuration(windowText)
	if err != nil {
		return 0, 0, fmt.Errorf("%s.window is invalid: %w", name, err)
	}
	return count, window, nil
}

func runbookReady(rb *v1alpha1.Runbook) bool {
	cond := findReady(rb)
	return cond != nil && cond.Status == metav1.ConditionTrue
}

func findReady(rb *v1alpha1.Runbook) *metav1.Condition {
	return findCondition(rb, readyCondition)
}

func findCondition(rb *v1alpha1.Runbook, kind string) *metav1.Condition {
	for i := range rb.Status.Conditions {
		if rb.Status.Conditions[i].Type == kind {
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

func executionParams(in Input) map[string]v1alpha1.ParamValue {
	if in.Execution == nil {
		return nil
	}
	return in.Execution.Spec.Params
}

func reject(reason, message string) Result {
	return Result{Phase: PhaseRejected, Reason: reason, Message: message}
}

func pending(reason, message string) Result {
	return Result{Phase: PhasePending, Reason: reason, Message: message}
}
