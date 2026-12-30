package controller

import (
	"context"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/bookrunner/bookrunner/internal/rules"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
)

func resolveWithinText(rb *v1alpha1.Runbook) string {
	if rb != nil && rb.Spec.Policy.ResolveWithin != "" {
		return rb.Spec.Policy.ResolveWithin
	}
	return "15m"
}

func (r *ExecutionReconciler) recheckAfterConflict(err error) (ctrl.Result, error) {
	if apierrors.IsConflict(err) {
		return ctrl.Result{Requeue: true}, nil
	}
	return ctrl.Result{}, err
}

func (r *ExecutionReconciler) decideOutcome(ctx context.Context, exec *v1alpha1.RunbookExecution) (ctrl.Result, error) {
	if err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Name}, exec); err != nil {
		return ctrl.Result{}, clientIgnoreNotFound(err)
	}
	if exec.Status.Outcome != nil {
		return ctrl.Result{}, nil
	}
	if !outcomeEligible(exec) {
		return ctrl.Result{}, nil
	}
	resolveWithin, err := time.ParseDuration(exec.Status.Resolved.ResolveWithin)
	if err != nil {
		return ctrl.Result{}, nil
	}
	decision := rules.DecideOutcome(
		r.now(),
		exec.Status.StartedAt.Time,
		exec.Status.FinishedAt.Time,
		resolveWithin,
		exec.Annotations[v1alpha1.AnnotationAlertResolvedAt],
	)
	if !decision.Ready {
		wait := decision.RecheckAt.Sub(r.now())
		if wait < time.Second {
			wait = time.Second
		}
		return ctrl.Result{RequeueAfter: wait}, nil
	}

	now := metav1.NewTime(r.now())
	exec.Status.Outcome = &v1alpha1.Outcome{
		Result:    decision.Result,
		DecidedAt: now,
	}
	if decision.AlertResolvedAt != nil {
		stamp := metav1.NewTime(*decision.AlertResolvedAt)
		exec.Status.Outcome.AlertResolvedAt = &stamp
	}
	if err := r.writeOutcome(ctx, exec); err != nil {
		return ctrl.Result{}, err
	}
	recordOutcomeMetric(exec)
	writeOutcomeAudit(exec)
	return ctrl.Result{}, nil
}

func outcomeEligible(exec *v1alpha1.RunbookExecution) bool {
	if !rules.Tracked(exec) {
		return false
	}
	switch exec.Status.Phase {
	case v1alpha1.PhaseSucceeded, v1alpha1.PhaseSkipped, v1alpha1.PhaseFailed:
	default:
		return false
	}
	return exec.Status.StartedAt != nil && exec.Status.FinishedAt != nil && exec.Status.Resolved != nil && exec.Status.Resolved.ResolveWithin != ""
}

func (r *ExecutionReconciler) writeOutcome(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	return patchExecutionStatus(ctx, r.Client, exec)
}

func clientIgnoreNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
