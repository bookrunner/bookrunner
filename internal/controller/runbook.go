package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/bookrunner/bookrunner/internal/rules"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// RunbookReconciler sets the Ready and Paused conditions on Runbooks.
type RunbookReconciler struct {
	client.Client
	APIReader client.Reader
	Retention time.Duration
	Recorder  record.EventRecorder
}

func (r *RunbookReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Namespace != NamespaceRunbooks {
		return ctrl.Result{}, nil
	}
	reader := r.reader()
	var rb v1alpha1.Runbook
	if err := reader.Get(ctx, req.NamespacedName, &rb); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	previousGeneration := rb.Status.ObservedGeneration
	status, reason, message, err := r.evaluateReady(ctx, &rb)
	if err != nil {
		return ctrl.Result{}, err
	}
	setReady(&rb, status, reason, message)
	notice, err := r.reconcilePause(ctx, &rb, previousGeneration)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Status().Update(ctx, &rb); err != nil {
		return ctrl.Result{}, err
	}
	r.emitPauseNotice(&rb, notice)
	initStormCounters(rb.Name)
	return ctrl.Result{}, nil
}

type pauseNotice struct {
	paused  bool
	resumed bool
	reason  string
	message string
}

func (r *RunbookReconciler) emitPauseNotice(rb *v1alpha1.Runbook, notice pauseNotice) {
	if notice.paused {
		r.event(rb, corev1.EventTypeWarning, "Paused", notice.message)
		writeRunbookAudit(rb, "paused", v1alpha1.ReasonConsecutiveFailures, notice.message)
	}
	if notice.resumed {
		r.event(rb, corev1.EventTypeNormal, "Resumed", notice.message)
		writeRunbookAudit(rb, "resumed", notice.reason, notice.message)
	}
	setRunbookPausedMetric(rb.Name, pausedConditionTrue(rb))
}

func (r *RunbookReconciler) reconcilePause(ctx context.Context, rb *v1alpha1.Runbook, previousGeneration int64) (pauseNotice, error) {
	var notice pauseNotice
	now := metav1.Now()
	wasPaused := pausedConditionTrue(rb)
	resumed := false
	resumeReason := ""
	resumeMessage := ""

	if rb.Status.FailuresCountedSince == nil {
		rb.Status.FailuresCountedSince = &now
	}
	if previousGeneration != 0 && previousGeneration != rb.Generation {
		rb.Status.FailuresCountedSince = &now
		if wasPaused {
			resumed = true
			resumeReason = v1alpha1.ReasonSpecChanged
			resumeMessage = "the runbook spec changed"
		}
		wasPaused = false
		setPaused(rb, metav1.ConditionFalse, v1alpha1.ReasonSpecChanged, "the runbook spec changed")
	}

	request := rb.Annotations[v1alpha1.AnnotationResumeRequest]
	if request != "" && request != rb.Status.LastResumeRequest {
		rb.Status.LastResumeRequest = request
		rb.Status.FailuresCountedSince = &now
		if wasPaused {
			resumed = true
			resumeReason = v1alpha1.ReasonResumed
			resumeMessage = "the runbook was resumed by request"
		}
		wasPaused = false
		setPaused(rb, metav1.ConditionFalse, v1alpha1.ReasonResumed, "the runbook was resumed by request")
	}

	executions, err := r.runbookFacts(ctx, rb.Name)
	if err != nil {
		return notice, err
	}
	if pause, names := rules.MustPause(rb, executions); pause {
		message := fmt.Sprintf("paused after consecutive failures: %v", names)
		setPaused(rb, metav1.ConditionTrue, v1alpha1.ReasonConsecutiveFailures, message)
		if !wasPaused {
			notice.paused = true
			notice.message = message
		}
		return notice, nil
	}
	if !pausedConditionTrue(rb) {
		reason := v1alpha1.ReasonNotPaused
		message := "the runbook is not paused"
		if resumed {
			reason = resumeReason
			message = resumeMessage
		} else if cond := meta.FindStatusCondition(rb.Status.Conditions, v1alpha1.ConditionPaused); cond != nil {
			reason = cond.Reason
			message = cond.Message
		}
		setPaused(rb, metav1.ConditionFalse, reason, message)
	}
	if resumed {
		notice.resumed = true
		notice.reason = resumeReason
		notice.message = resumeMessage
	}
	return notice, nil
}

func (r *RunbookReconciler) runbookFacts(ctx context.Context, name string) ([]rules.ExecutionFact, error) {
	var list v1alpha1.RunbookExecutionList
	if err := r.reader().List(ctx, &list, client.InNamespace(NamespaceRunbooks)); err != nil {
		return nil, err
	}
	var facts []rules.ExecutionFact
	for i := range list.Items {
		if list.Items[i].Spec.RunbookRef != name {
			continue
		}
		facts = append(facts, executionFact(&list.Items[i]))
	}
	return facts, nil
}

func (r *RunbookReconciler) evaluateReady(ctx context.Context, rb *v1alpha1.Runbook) (metav1.ConditionStatus, string, string, error) {
	if err := rules.CheckParams(rb); err != nil {
		return metav1.ConditionFalse, reasonInvalidPattern, err.Error(), nil
	}
	if unknown := rules.UnknownPlaceholders(rb); len(unknown) > 0 {
		return metav1.ConditionFalse, reasonUnknownPlaceholder, fmt.Sprintf("target uses undeclared parameter %s", unknown[0]), nil
	}

	var role rbacv1.ClusterRole
	err := r.reader().Get(ctx, types.NamespacedName{Name: rb.Spec.Job.ClusterRoleName}, &role)
	if apierrors.IsNotFound(err) {
		return metav1.ConditionFalse, reasonClusterRoleNotFound, fmt.Sprintf("ClusterRole %s was not found", rb.Spec.Job.ClusterRoleName), nil
	}
	if err != nil {
		return "", "", "", err
	}
	if err := clusterRoleAllowed(&role); err != nil {
		return metav1.ConditionFalse, reasonClusterRoleNotAllowed, err.Error(), nil
	}

	retention := r.Retention
	if retention == 0 {
		retention = defaultRetention
	}
	if err := windowFitsRetention(rb.Spec.Policy.Limit.Window, "24h", "limit", retention); err != nil {
		return metav1.ConditionFalse, reasonRetentionTooShort, err.Error(), nil
	}
	if err := windowFitsRetention(rb.Spec.Policy.TotalLimit.Window, "1h", "totalLimit", retention); err != nil {
		return metav1.ConditionFalse, reasonRetentionTooShort, err.Error(), nil
	}
	resolveWithin := rb.Spec.Policy.ResolveWithin
	if resolveWithin == "" {
		resolveWithin = "15m"
	}
	parsed, err := time.ParseDuration(resolveWithin)
	if err != nil {
		return metav1.ConditionFalse, reasonRetentionTooShort, "resolveWithin is invalid: " + err.Error(), nil
	}
	if parsed+10*time.Minute > retention {
		return metav1.ConditionFalse, reasonRetentionTooShort, "resolveWithin " + resolveWithin + " plus 10 minutes is longer than retention " + retention.String(), nil
	}
	return metav1.ConditionTrue, reasonReady, "the runbook can be used", nil
}

func windowFitsRetention(windowText, fallback, name string, retention time.Duration) error {
	if windowText == "" {
		windowText = fallback
	}
	window, err := time.ParseDuration(windowText)
	if err != nil {
		return fmt.Errorf("%s.window is invalid: %v", name, err)
	}
	if window > retention {
		return fmt.Errorf("%s window %s is longer than retention %s", name, window, retention)
	}
	return nil
}

func (r *RunbookReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func (r *RunbookReconciler) event(rb *v1alpha1.Runbook, kind, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(rb, kind, reason, message)
	}
}

func (r *RunbookReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("bookrunner-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Runbook{}).
		Watches(&rbacv1.ClusterRole{}, handler.EnqueueRequestsFromMapFunc(r.clusterRoleToRunbooks)).
		Watches(&v1alpha1.RunbookExecution{}, handler.EnqueueRequestsFromMapFunc(r.executionToRunbook)).
		Complete(r)
}

func (r *RunbookReconciler) clusterRoleToRunbooks(ctx context.Context, obj client.Object) []reconcile.Request {
	var list v1alpha1.RunbookList
	if err := r.List(ctx, &list, client.InNamespace(NamespaceRunbooks)); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for _, rb := range list.Items {
		if rb.Spec.Job.ClusterRoleName == obj.GetName() {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: rb.Namespace, Name: rb.Name}})
		}
	}
	return reqs
}

func (r *RunbookReconciler) executionToRunbook(_ context.Context, obj client.Object) []reconcile.Request {
	exec, ok := obj.(*v1alpha1.RunbookExecution)
	if !ok || exec.Spec.RunbookRef == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: exec.Namespace, Name: exec.Spec.RunbookRef}}}
}

func setPaused(rb *v1alpha1.Runbook, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&rb.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionPaused,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: rb.Generation,
	})
}

func pausedConditionTrue(rb *v1alpha1.Runbook) bool {
	cond := meta.FindStatusCondition(rb.Status.Conditions, v1alpha1.ConditionPaused)
	return cond != nil && cond.Status == metav1.ConditionTrue
}
