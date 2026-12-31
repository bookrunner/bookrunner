package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/bookrunner/bookrunner/internal/rules"
)

// ExecutionReconciler moves a RunbookExecution through its lifecycle.
type ExecutionReconciler struct {
	client.Client
	APIReader               client.Reader
	Now                     func() time.Time
	ProtectedNamespaces     []string
	JobResources            corev1.ResourceRequirements
	AccessTimeout           time.Duration
	MaxConcurrentExecutions int32
	admitMu                 sync.Mutex
}

type pendingResult struct {
	Phase    string `json:"phase"`
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	ExitCode *int32 `json:"exitCode,omitempty"`
}

func (r *ExecutionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Namespace != NamespaceRunbooks {
		return ctrl.Result{}, nil
	}
	var exec v1alpha1.RunbookExecution
	if err := r.reader().Get(ctx, req.NamespacedName, &exec); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !exec.DeletionTimestamp.IsZero() {
		return r.cleanupDeleted(ctx, &exec)
	}
	if isFinalPhase(exec.Status.Phase) {
		result, err := r.finishCleanup(ctx, &exec)
		if err != nil || result.RequeueAfter > 0 || result.Requeue {
			return result, err
		}
		return r.decideOutcome(ctx, &exec)
	}
	if exec.Status.JobName != "" {
		return r.observeJob(ctx, &exec)
	}
	if exec.Status.Reason == reasonPreparingAccess {
		return r.continuePreparing(ctx, &exec)
	}
	return r.start(ctx, &exec)
}

func (r *ExecutionReconciler) start(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	in, _, err := r.facts(ctx, exec, false)
	if err != nil {
		return ctrl.Result{}, err
	}
	pre := rules.EvaluatePreLock(in)
	if !pre.Allowed {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		return r.writeEvaluation(ctx, exec, pre)
	}

	if !hasFinalizer(exec) {
		controllerutil.AddFinalizer(exec, finalizerCleanup)
		if err := r.Update(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}, exec); err != nil {
			return ctrl.Result{}, err
		}
	}

	held, err := r.takeLock(ctx, exec, pre.ResolvedTarget)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !held {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		return r.writeEvaluation(ctx, exec, rules.Result{
			Phase:   v1alpha1.PhasePending,
			Reason:  rules.ReasonWaitingForLock,
			Message: "another execution holds the target lock",
		})
	}
	if err := r.releaseOtherLocks(ctx, exec, pre.ResolvedTarget); err != nil {
		return ctrl.Result{}, err
	}

	admitted := false
	r.admitMu.Lock()
	defer func() {
		if !admitted {
			r.admitMu.Unlock()
		}
	}()

	in, rb, err := r.facts(ctx, exec, true)
	if err != nil {
		return ctrl.Result{}, err
	}
	result := rules.Evaluate(in)
	if !result.Allowed {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		return r.writeEvaluation(ctx, exec, result)
	}
	if result.ResolvedTarget != pre.ResolvedTarget {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}

	if rb != nil {
		if err := r.recheckClusterRole(ctx, rb); err != nil {
			if retryableAPIError(err) {
				return ctrl.Result{}, err
			}
			message := err.Error()
			if apierrors.IsNotFound(err) {
				message = fmt.Sprintf("ClusterRole %s was not found", rb.Spec.Job.ClusterRoleName)
			}
			_ = r.releaseInactive(ctx, exec)
			return r.failStart(ctx, exec, rules.ReasonRunbookNotReady, message)
		}
	}

	if err := r.setPending(ctx, exec, reasonPreparingAccess, "creating temporary access and the script ConfigMap"); err != nil {
		return ctrl.Result{}, err
	}
	admitted = true
	r.admitMu.Unlock()
	if err := r.markAccessStarted(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}, exec); err != nil {
		return ctrl.Result{}, err
	}
	if rules.AlertAlreadyCleared(exec) {
		return ctrl.Result{Requeue: true}, nil
	}
	if err := r.ensureAccess(ctx, exec, rb, result.ResolvedTarget); err != nil {
		return r.retryOrFailAccess(ctx, exec, result.ResolvedTarget, pre.ResolvedTarget)
	}
	if err := r.ensureConfigMap(ctx, exec, rb); err != nil {
		return r.retryOrFailAccess(ctx, exec, result.ResolvedTarget, pre.ResolvedTarget)
	}

	ready, err := r.accessReady(ctx, exec, rb.Spec.Job.ClusterRoleName, result.ResolvedTarget.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ready {
		return r.retryOrFailAccess(ctx, exec, result.ResolvedTarget, pre.ResolvedTarget)
	}

	now := metav1.NewTime(r.now())
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations[annotationJobNamed] = now.UTC().Format(time.RFC3339Nano)
	if err := r.Update(ctx, exec); err != nil {
		return r.recheckAfterConflict(err)
	}

	resolvedParams := map[string]v1alpha1.ParamValue{}
	for name, value := range result.ResolvedParams {
		resolvedParams[name] = v1alpha1.ParamValue(value)
	}
	exec.Status.Resolved = &v1alpha1.Resolved{
		RunbookGeneration: rb.Generation,
		Mode:              runbookMode(rb),
		Target:            result.ResolvedTarget,
		Image:             rb.Spec.Job.Image,
		ClusterRoleName:   rb.Spec.Job.ClusterRoleName,
		Timeout:           jobTimeout(rb),
		ScriptHash:        scriptHash(rb.Spec.Job.Script),
		ResolveWithin:     resolveWithinText(rb),
	}
	if len(resolvedParams) > 0 {
		exec.Status.Resolved.Params = resolvedParams
	}
	exec.Status.JobName = objectName(string(exec.UID))
	exec.Status.Phase = v1alpha1.PhasePending
	exec.Status.Reason = reasonStarting
	exec.Status.Message = "creating the Job"
	if err := r.writeStatus(ctx, exec); err != nil {
		return r.recheckAfterConflict(err)
	}

	return r.createResolvedJob(ctx, exec, rb, result.ResolvedParams)
}

func (r *ExecutionReconciler) continuePreparing(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	in, rb, err := r.facts(ctx, exec, false)
	if err != nil {
		return ctrl.Result{}, err
	}
	if result := rules.EvaluateEarly(in); !result.Allowed {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		return r.writeEvaluation(ctx, exec, result)
	}
	if result := rules.EvaluateProcessed(in); !result.Allowed {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if rb == nil {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		return r.writeEvaluation(ctx, exec, rules.Result{Phase: v1alpha1.PhaseRejected, Reason: rules.ReasonRunbookNotFound, Message: "runbook was not found"})
	}

	params, paramErr := rules.ResolveParams(rb, exec.Spec.Params)
	var target v1alpha1.Target
	var targetErr error
	if paramErr == nil {
		target, targetErr = rules.ResolveTarget(rb.Spec.Target, params)
	}
	if paramErr != nil || targetErr != nil {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		message := "parameters or target are invalid"
		if paramErr != nil {
			message = paramErr.Error()
		} else if targetErr != nil {
			message = targetErr.Error()
		}
		return r.writeEvaluation(ctx, exec, rules.Result{Phase: v1alpha1.PhaseRejected, Reason: rules.ReasonInvalidParams, Message: message})
	}

	state, err := r.inspectLock(ctx, exec, target)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !state.heldHere {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		exec.Status.Phase = v1alpha1.PhasePending
		exec.Status.Reason = ""
		if err := r.writeStatus(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		return r.start(ctx, exec)
	}

	in, rb, err = r.facts(ctx, exec, true)
	if err != nil {
		return ctrl.Result{}, err
	}
	if result := rules.EvaluateAdmission(in); !result.Allowed {
		if err := r.releaseInactive(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		return r.writeEvaluation(ctx, exec, result)
	}

	if err := r.markAccessStarted(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}, exec); err != nil {
		return ctrl.Result{}, err
	}
	if rules.AlertAlreadyCleared(exec) {
		return ctrl.Result{Requeue: true}, nil
	}
	if err := r.ensureAccess(ctx, exec, rb, target); err != nil {
		return r.retryOrFailAccess(ctx, exec, target)
	}
	if err := r.ensureConfigMap(ctx, exec, rb); err != nil {
		return r.retryOrFailAccess(ctx, exec, target)
	}
	ready, err := r.accessReady(ctx, exec, rb.Spec.Job.ClusterRoleName, target.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ready {
		return r.retryOrFailAccess(ctx, exec, target)
	}

	now := metav1.NewTime(r.now())
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations[annotationJobNamed] = now.UTC().Format(time.RFC3339Nano)
	if err := r.Update(ctx, exec); err != nil {
		return r.recheckAfterConflict(err)
	}
	resolvedParams := map[string]v1alpha1.ParamValue{}
	for name, value := range params {
		resolvedParams[name] = v1alpha1.ParamValue(value)
	}
	exec.Status.Resolved = &v1alpha1.Resolved{
		RunbookGeneration: rb.Generation,
		Mode:              runbookMode(rb),
		Target:            target,
		Image:             rb.Spec.Job.Image,
		ClusterRoleName:   rb.Spec.Job.ClusterRoleName,
		Timeout:           jobTimeout(rb),
		ScriptHash:        scriptHash(rb.Spec.Job.Script),
		ResolveWithin:     resolveWithinText(rb),
	}
	if len(resolvedParams) > 0 {
		exec.Status.Resolved.Params = resolvedParams
	}
	exec.Status.JobName = objectName(string(exec.UID))
	exec.Status.Phase = v1alpha1.PhasePending
	exec.Status.Reason = reasonStarting
	exec.Status.Message = "creating the Job"
	if err := r.writeStatus(ctx, exec); err != nil {
		return r.recheckAfterConflict(err)
	}
	return r.createResolvedJob(ctx, exec, rb, params)
}

func (r *ExecutionReconciler) createResolvedJob(ctx context.Context, exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook, params map[string]string) (ctrl.Result, error) {
	job, err := buildJob(exec, rb, params, r.jobResources())
	if err != nil {
		return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonJobCreationFailed, err.Error(), nil)
	}
	if err := r.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		if refusedJobCreate(err) {
			return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonJobCreationFailed, err.Error(), nil)
		}
		return ctrl.Result{}, err
	}

	exec.Status.Phase = v1alpha1.PhaseRunning
	exec.Status.Reason = reasonJobCreated
	exec.Status.Message = "the Job was created"
	if err := r.writeStatus(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: time.Second}, nil
}

func (r *ExecutionReconciler) observeJob(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	if exec.Annotations[annotationPendingResult] != "" {
		return r.completeFinish(ctx, exec)
	}

	var job batchv1.Job
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Status.JobName}, &job)
	if apierrors.IsNotFound(err) {
		return r.handleMissingJob(ctx, exec)
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	pod, err := r.findPod(ctx, exec)
	if err != nil {
		return ctrl.Result{}, err
	}
	outcome := inspectJob(&job, pod)
	if outcome.imagePull {
		if err := r.markImagePull(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}, exec); err != nil {
			return ctrl.Result{}, err
		}
	}
	if outcome.started && exec.Status.StartedAt == nil {
		started := metav1.NewTime(r.now())
		exec.Status.StartedAt = &started
		exec.Status.Phase = v1alpha1.PhaseRunning
		exec.Status.Reason = reasonJobCreated
		if err := r.writeStatus(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
	}
	if outcome.imageID != "" && exec.Status.Resolved != nil && exec.Status.Resolved.ImageID == "" {
		exec.Status.Resolved.ImageID = outcome.imageID
		if err := r.writeStatus(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
	}

	if outcome.deadline {
		if exec.Status.StartedAt != nil || outcome.started {
			return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonTimeout, "the Job deadline passed after the script started", outcome.exitCode)
		}
		if exec.Annotations[annotationImagePull] == "true" || outcome.imagePull {
			return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonImagePullFailed, "the image could not be pulled", nil)
		}
		return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonPodNotStarted, "the script did not start before the Job deadline", nil)
	}
	if outcome.finished && outcome.exitCode != nil {
		phase, reason := phaseForExit(*outcome.exitCode)
		return r.beginFinish(ctx, exec, phase, reason, outcome.message, outcome.exitCode)
	}
	if outcome.jobFailed {
		if exec.Status.StartedAt != nil || outcome.started {
			message := "the Job failed after the script started"
			if outcome.failReason != "" {
				message = "the Job failed after the script started: " + outcome.failReason
			}
			return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonScriptFailed, message, outcome.exitCode)
		}
		if exec.Annotations[annotationImagePull] == "true" || outcome.imagePull {
			return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonImagePullFailed, "the image could not be pulled", nil)
		}
		message := "the Job failed before the script started"
		if outcome.failReason != "" {
			message = "the Job failed before the script started: " + outcome.failReason
		}
		return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonPodNotStarted, message, nil)
	}
	if exec.Status.Phase == v1alpha1.PhasePending {
		exec.Status.Phase = v1alpha1.PhaseRunning
		exec.Status.Reason = reasonJobCreated
		exec.Status.Message = "the Job was created"
		if err := r.writeStatus(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: time.Second}, nil
}

func (r *ExecutionReconciler) handleMissingJob(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	namedAt := exec.CreationTimestamp.Time
	if raw := exec.Annotations[annotationJobNamed]; raw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			namedAt = parsed
		}
	}
	if exec.Status.Reason == reasonStarting && r.now().Sub(namedAt) < jobMissingGrace {
		return r.retryStartingJob(ctx, exec)
	}
	if r.now().Sub(namedAt) < jobMissingGrace {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reasonJobMissing, "the Job is missing and will not be created again", nil)
}

func (r *ExecutionReconciler) retryStartingJob(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	if exec.Status.Resolved == nil {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	rb := runbookFromResolved(exec)
	var current v1alpha1.Runbook
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Spec.RunbookRef}, &current)
	if err == nil {
		rb.Spec.Job.ImagePullSecrets = current.Spec.Job.ImagePullSecrets
	} else if !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	params := map[string]string{}
	for name, value := range exec.Status.Resolved.Params {
		params[name] = string(value)
		rb.Spec.Params = append(rb.Spec.Params, v1alpha1.Param{Name: name})
	}
	return r.createResolvedJob(ctx, exec, rb, params)
}

func runbookFromResolved(exec *v1alpha1.RunbookExecution) *v1alpha1.Runbook {
	resolved := exec.Status.Resolved
	return &v1alpha1.Runbook{
		Spec: v1alpha1.RunbookSpec{
			Policy: v1alpha1.Policy{Mode: resolved.Mode},
			Job: v1alpha1.RunbookJob{
				Image:           resolved.Image,
				ClusterRoleName: resolved.ClusterRoleName,
				Timeout:         resolved.Timeout,
			},
		},
	}
}

func (r *ExecutionReconciler) beginFinish(ctx context.Context, exec *v1alpha1.RunbookExecution, phase, reason, message string, exitCode *int32) (ctrl.Result, error) {
	payload, err := json.Marshal(pendingResult{Phase: phase, Reason: reason, Message: message, ExitCode: exitCode})
	if err != nil {
		return ctrl.Result{}, err
	}
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations[annotationPendingResult] = string(payload)
	if err := r.Update(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	return r.completeFinish(ctx, exec)
}

func (r *ExecutionReconciler) completeFinish(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	if err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}, exec); err != nil {
		return ctrl.Result{}, err
	}
	var pending pendingResult
	if err := json.Unmarshal([]byte(exec.Annotations[annotationPendingResult]), &pending); err != nil {
		return ctrl.Result{}, err
	}
	registerMetrics()
	if err := r.cleanupAccess(ctx, exec, targetNamespace(exec)); err != nil {
		return ctrl.Result{}, err
	}
	stopped, err := r.podsStopped(ctx, exec)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !stopped {
		markCleanupBlocked(string(exec.UID))
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	clearCleanupBlocked(string(exec.UID))

	finished := metav1.NewTime(r.now())
	exec.Status.Phase = pending.Phase
	exec.Status.Reason = pending.Reason
	exec.Status.Message = pending.Message
	exec.Status.ExitCode = pending.ExitCode
	exec.Status.FinishedAt = &finished
	if err := r.writeStatus(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	recordFinalMetrics(exec)

	if exec.Status.Resolved != nil {
		if err := r.releaseLock(ctx, exec, exec.Status.Resolved.Target); err != nil {
			return ctrl.Result{}, err
		}
	}
	return r.finishCleanup(ctx, exec)
}

func (r *ExecutionReconciler) finishCleanup(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	if err := r.cleanupAccess(ctx, exec, targetNamespace(exec)); err != nil {
		return ctrl.Result{}, err
	}
	if exec.Status.Resolved != nil {
		if err := r.releaseLock(ctx, exec, exec.Status.Resolved.Target); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.releaseHeldLocks(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	if hasFinalizer(exec) {
		controllerutil.RemoveFinalizer(exec, finalizerCleanup)
		if err := r.Update(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

func (r *ExecutionReconciler) cleanupDeleted(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	if err := r.deleteJob(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	stopped, err := r.podsStopped(ctx, exec)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !stopped {
		markCleanupBlocked(string(exec.UID))
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	clearCleanupBlocked(string(exec.UID))
	if err := r.cleanupAccess(ctx, exec, targetNamespace(exec)); err != nil {
		return ctrl.Result{}, err
	}
	if exec.Status.Resolved != nil {
		if err := r.releaseLock(ctx, exec, exec.Status.Resolved.Target); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.releaseHeldLocks(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	if hasFinalizer(exec) {
		controllerutil.RemoveFinalizer(exec, finalizerCleanup)
		if err := r.Update(ctx, exec); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

func (r *ExecutionReconciler) facts(ctx context.Context, exec *v1alpha1.RunbookExecution, withLock bool) (rules.Input, *v1alpha1.Runbook, error) {
	in := rules.Input{
		Now:       r.now(),
		Execution: exec,
		LockFree:  true,
	}

	var rb v1alpha1.Runbook
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Spec.RunbookRef}, &rb)
	if apierrors.IsNotFound(err) {
		return in, nil, nil
	}
	if err != nil {
		return in, nil, err
	}
	in.Runbook = &rb

	params, paramErr := rules.ResolveParams(&rb, exec.Spec.Params)
	if paramErr != nil {
		return r.factsWithoutTarget(ctx, exec, &rb, in)
	}
	target, targetErr := rules.ResolveTarget(rb.Spec.Target, params)
	if targetErr != nil {
		return r.factsWithoutTarget(ctx, exec, &rb, in)
	}

	var ns corev1.Namespace
	err = r.reader().Get(ctx, types.NamespacedName{Name: target.Namespace}, &ns)
	if apierrors.IsNotFound(err) {
		in.NamespaceExists = false
	} else if err != nil {
		return in, &rb, err
	} else {
		in.NamespaceExists = true
		in.NamespaceLabels = ns.Labels
	}
	in.NamespaceProtected = rules.NamespaceProtected(target.Namespace, r.protected())

	if err := r.fillExecutionFacts(ctx, exec, rb.Name, target, &in); err != nil {
		return in, &rb, err
	}
	in.AlreadyActive = executionActive(exec)
	in.MaxConcurrentExecutions = r.maxConcurrentExecutions()

	if withLock {
		state, err := r.inspectLock(ctx, exec, target)
		if err != nil {
			return in, &rb, err
		}
		in.LockFree = state.free || state.heldHere
		in.LockHeldByThisExecution = state.heldHere
	}
	return in, &rb, nil
}

func (r *ExecutionReconciler) factsWithoutTarget(ctx context.Context, exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook, in rules.Input) (rules.Input, *v1alpha1.Runbook, error) {
	if err := r.fillExecutionFacts(ctx, exec, rb.Name, v1alpha1.Target{}, &in); err != nil {
		return in, rb, err
	}
	in.AlreadyActive = executionActive(exec)
	in.MaxConcurrentExecutions = r.maxConcurrentExecutions()
	return in, rb, nil
}

func (r *ExecutionReconciler) fillExecutionFacts(ctx context.Context, current *v1alpha1.RunbookExecution, runbook string, target v1alpha1.Target, in *rules.Input) error {
	var list v1alpha1.RunbookExecutionList
	if err := r.reader().List(ctx, &list, client.InNamespace(NamespaceRunbooks)); err != nil {
		return err
	}
	for i := range list.Items {
		item := &list.Items[i]
		fact := executionFact(item)
		in.ActiveExecutions = append(in.ActiveExecutions, fact)
		if item.Spec.RunbookRef == runbook {
			in.RunbookExecutions = append(in.RunbookExecutions, fact)
		}
		if item.Spec.RunbookRef != runbook || item.Name == current.Name || item.Status.StartedAt == nil || item.Status.Resolved == nil {
			continue
		}
		if target.Namespace == "" || item.Status.Resolved.Target != target {
			continue
		}
		started := item.Status.StartedAt.Time
		in.PriorExecutions = append(in.PriorExecutions, rules.PriorExecution{Name: item.Name, StartedAt: &started})
	}
	return nil
}

func executionFact(item *v1alpha1.RunbookExecution) rules.ExecutionFact {
	fact := rules.ExecutionFact{
		Name:    item.Name,
		Runbook: item.Spec.RunbookRef,
		Phase:   item.Status.Phase,
		Reason:  item.Status.Reason,
	}
	if item.Status.StartedAt != nil {
		started := item.Status.StartedAt.Time
		fact.StartedAt = &started
	}
	if item.Status.FinishedAt != nil {
		finished := item.Status.FinishedAt.Time
		fact.FinishedAt = &finished
	}
	return fact
}

func executionActive(exec *v1alpha1.RunbookExecution) bool {
	return rules.IsActive(executionFact(exec))
}

func (r *ExecutionReconciler) findPod(ctx context.Context, exec *v1alpha1.RunbookExecution) (*corev1.Pod, error) {
	var pods corev1.PodList
	if err := r.reader().List(ctx, &pods, client.InNamespace(exec.Namespace), client.MatchingLabels{"job-name": exec.Status.JobName}); err != nil {
		return nil, err
	}
	if len(pods.Items) == 0 {
		if err := r.reader().List(ctx, &pods, client.InNamespace(exec.Namespace), client.MatchingLabels{"batch.kubernetes.io/job-name": exec.Status.JobName}); err != nil {
			return nil, err
		}
	}
	if len(pods.Items) == 0 {
		return nil, nil
	}
	return &pods.Items[0], nil
}

func (r *ExecutionReconciler) ensureConfigMap(ctx context.Context, exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook) error {
	desired := buildConfigMap(exec, rb.Spec.Job.Script)
	var existing corev1.ConfigMap
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: desired.Name}, &existing)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	if existing.Data[scriptKey] == rb.Spec.Job.Script {
		return nil
	}
	if err := r.Delete(ctx, &existing); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return r.Create(ctx, desired)
}

func (r *ExecutionReconciler) writeEvaluation(ctx context.Context, exec *v1alpha1.RunbookExecution, result rules.Result) (ctrl.Result, error) {
	if exec.Status.Phase == result.Phase && exec.Status.Reason == result.Reason && result.Phase == v1alpha1.PhasePending {
		if result.Reason == rules.ReasonWaitingForCapacity {
			return ctrl.Result{RequeueAfter: capacityWait()}, nil
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	exec.Status.Phase = result.Phase
	exec.Status.Reason = result.Reason
	exec.Status.Message = result.Message
	if isFinalPhase(result.Phase) {
		finished := metav1.NewTime(r.now())
		exec.Status.FinishedAt = &finished
	}
	if err := r.writeStatus(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	if isFinalPhase(result.Phase) {
		recordFinalMetrics(exec)
	}
	if result.Phase == v1alpha1.PhasePending {
		if result.Reason == rules.ReasonWaitingForCapacity {
			return ctrl.Result{RequeueAfter: capacityWait()}, nil
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return r.finishCleanup(ctx, exec)
}

func capacityWait() time.Duration {
	return 20*time.Second + time.Duration(rand.Intn(11))*time.Second
}

func (r *ExecutionReconciler) setPending(ctx context.Context, exec *v1alpha1.RunbookExecution, reason, message string) error {
	exec.Status.Phase = v1alpha1.PhasePending
	exec.Status.Reason = reason
	exec.Status.Message = message
	return r.writeStatus(ctx, exec)
}

func (r *ExecutionReconciler) fail(ctx context.Context, exec *v1alpha1.RunbookExecution, reason, message string, exitCode *int32) (ctrl.Result, error) {
	return r.beginFinish(ctx, exec, v1alpha1.PhaseFailed, reason, message, exitCode)
}

func (r *ExecutionReconciler) retryOrFailAccess(ctx context.Context, exec *v1alpha1.RunbookExecution, targets ...v1alpha1.Target) (ctrl.Result, error) {
	if r.accessTimedOut(exec) {
		if err := r.releaseAfterAbort(ctx, exec, targets...); err != nil {
			return ctrl.Result{}, err
		}
		return r.fail(ctx, exec, reasonAccessSetupFailed, "temporary access did not become active", nil)
	}
	return ctrl.Result{RequeueAfter: time.Second}, nil
}

func (r *ExecutionReconciler) failStart(ctx context.Context, exec *v1alpha1.RunbookExecution, reason, message string) (ctrl.Result, error) {
	return r.writeEvaluation(ctx, exec, rules.Result{Phase: v1alpha1.PhaseRejected, Reason: reason, Message: message})
}

func (r *ExecutionReconciler) releaseAfterAbort(ctx context.Context, exec *v1alpha1.RunbookExecution, targets ...v1alpha1.Target) error {
	return r.releaseInactive(ctx, exec)
}

func (r *ExecutionReconciler) releaseInactive(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	if err := r.cleanupAccess(ctx, exec, ""); err != nil {
		return err
	}
	if exec.Status.Resolved != nil {
		if err := r.cleanupAccess(ctx, exec, exec.Status.Resolved.Target.Namespace); err != nil {
			return err
		}
	}
	cm := &corev1.ConfigMap{}
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: objectName(string(exec.UID))}, cm)
	if err == nil {
		if err := r.Delete(ctx, cm); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	if err := r.releaseHeldLocks(ctx, exec); err != nil {
		return err
	}
	var current v1alpha1.RunbookExecution
	if err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}, &current); err != nil {
		return client.IgnoreNotFound(err)
	}
	if current.Annotations[annotationAccessStarted] == "" {
		return nil
	}
	delete(current.Annotations, annotationAccessStarted)
	if err := r.Update(ctx, &current); err != nil {
		return err
	}
	exec.Annotations = current.Annotations
	exec.ResourceVersion = current.ResourceVersion
	return nil
}

func (r *ExecutionReconciler) writeStatus(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	var previous v1alpha1.RunbookExecution
	_ = r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}, &previous)
	if err := patchExecutionStatus(ctx, r.Client, exec); err != nil {
		return err
	}
	if previous.Status.Phase != exec.Status.Phase || previous.Status.Reason != exec.Status.Reason {
		writeAudit(exec)
	}
	return nil
}

func (r *ExecutionReconciler) markImagePull(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	if exec.Annotations[annotationImagePull] == "true" {
		return nil
	}
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations[annotationImagePull] = "true"
	return r.Update(ctx, exec)
}

func (r *ExecutionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	registerMetrics()
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.RunbookExecution{}, indexRunbookRef, func(obj client.Object) []string {
		exec := obj.(*v1alpha1.RunbookExecution)
		return []string{exec.Spec.RunbookRef}
	}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 4}).
		For(&v1alpha1.RunbookExecution{}).
		Owns(&batchv1.Job{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.ServiceAccount{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.podToExecution)).
		Watches(&v1alpha1.Runbook{}, handler.EnqueueRequestsFromMapFunc(r.runbookToExecutions)).
		Complete(r)
}

func (r *ExecutionReconciler) podToExecution(ctx context.Context, obj client.Object) []reconcile.Request {
	pod, ok := obj.(*corev1.Pod)
	if !ok || pod.Namespace != NamespaceRunbooks {
		return nil
	}
	name := pod.Labels[labelExecution]
	if name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: pod.Namespace, Name: name}}}
}

func (r *ExecutionReconciler) runbookToExecutions(ctx context.Context, obj client.Object) []reconcile.Request {
	rb, ok := obj.(*v1alpha1.Runbook)
	if !ok || rb.Namespace != NamespaceRunbooks {
		return nil
	}
	var list v1alpha1.RunbookExecutionList
	if err := r.List(ctx, &list, client.InNamespace(rb.Namespace)); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for _, exec := range list.Items {
		if exec.Spec.RunbookRef != rb.Name || isFinalPhase(exec.Status.Phase) {
			continue
		}
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}})
	}
	return reqs
}

func (r *ExecutionReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func (r *ExecutionReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *ExecutionReconciler) protected() []string {
	if len(r.ProtectedNamespaces) > 0 {
		return r.ProtectedNamespaces
	}
	return defaultProtectedNamespaces
}

func (r *ExecutionReconciler) maxConcurrentExecutions() int32 {
	if r.MaxConcurrentExecutions > 0 {
		return r.MaxConcurrentExecutions
	}
	return 10
}

func (r *ExecutionReconciler) jobResources() corev1.ResourceRequirements {
	if r.JobResources.Requests != nil || r.JobResources.Limits != nil {
		return r.JobResources
	}
	return defaultJobResources()
}
