package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/bookrunner/bookrunner/internal/rules"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// RunbookReconciler sets the Ready condition on Runbooks.
type RunbookReconciler struct {
	client.Client
	APIReader client.Reader
	Retention time.Duration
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

	status, reason, message, err := r.evaluateReady(ctx, &rb)
	if err != nil {
		return ctrl.Result{}, err
	}
	setReady(&rb, status, reason, message)
	if err := r.Status().Update(ctx, &rb); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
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

	windowText := rb.Spec.Policy.Limit.Window
	if windowText == "" {
		windowText = "24h"
	}
	window, err := time.ParseDuration(windowText)
	if err != nil {
		return metav1.ConditionFalse, reasonInvalidPattern, fmt.Sprintf("limit.window is invalid: %v", err), nil
	}
	retention := r.Retention
	if retention == 0 {
		retention = defaultRetention
	}
	if window > retention {
		return metav1.ConditionFalse, reasonRetentionTooShort, fmt.Sprintf("limit window %s is longer than retention %s", window, retention), nil
	}
	return metav1.ConditionTrue, reasonReady, "the runbook can be used", nil
}

func (r *RunbookReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func (r *RunbookReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Runbook{}).
		Watches(&rbacv1.ClusterRole{}, handler.EnqueueRequestsFromMapFunc(r.clusterRoleToRunbooks)).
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
