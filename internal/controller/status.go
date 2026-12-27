package controller

import (
	"context"
	"fmt"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func isFinalPhase(phase string) bool {
	switch phase {
	case v1alpha1.PhaseSucceeded, v1alpha1.PhaseSkipped, v1alpha1.PhaseFailed, v1alpha1.PhaseRejected, v1alpha1.PhaseExpired:
		return true
	default:
		return false
	}
}

func setReady(rb *v1alpha1.Runbook, status metav1.ConditionStatus, reason, message string) {
	rb.Status.ObservedGeneration = rb.Generation
	meta.SetStatusCondition(&rb.Status.Conditions, metav1.Condition{
		Type:               readyCondition,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: rb.Generation,
	})
}

func patchExecutionStatus(ctx context.Context, c client.Client, exec *v1alpha1.RunbookExecution) error {
	if err := c.Status().Update(ctx, exec); err != nil {
		return fmt.Errorf("update execution status: %w", err)
	}
	return nil
}
