package controller

import (
	"context"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

func (r *ExecutionReconciler) cleanupAccess(ctx context.Context, exec *v1alpha1.RunbookExecution, namespace string) error {
	name := objectName(string(exec.UID))
	if namespace != "" {
		rb := &rbacv1.RoleBinding{}
		err := r.reader().Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, rb)
		if err == nil {
			if err := r.Delete(ctx, rb); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		} else if !apierrors.IsNotFound(err) {
			return err
		}
	}
	if err := r.deleteExecutionBindings(ctx, exec); err != nil {
		return err
	}
	sa := &corev1.ServiceAccount{}
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, sa)
	if err == nil {
		if err := r.Delete(ctx, sa); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *ExecutionReconciler) deleteExecutionBindings(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	var bindings rbacv1.RoleBindingList
	if err := r.reader().List(ctx, &bindings, client.MatchingLabels{
		labelManagedBy: managedByValue,
		labelExecution: exec.Name,
	}); err != nil {
		return err
	}
	name := objectName(string(exec.UID))
	for i := range bindings.Items {
		if bindings.Items[i].Name != name {
			continue
		}
		if err := r.Delete(ctx, &bindings.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (r *ExecutionReconciler) releaseHeldLocks(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	var leases coordinationv1.LeaseList
	if err := r.reader().List(ctx, &leases, client.InNamespace(NamespaceRunbooks)); err != nil {
		return err
	}
	for i := range leases.Items {
		lease := &leases.Items[i]
		if lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity != string(exec.UID) {
			continue
		}
		if err := r.Delete(ctx, lease); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (r *ExecutionReconciler) podsStopped(ctx context.Context, exec *v1alpha1.RunbookExecution) (bool, error) {
	if exec.Status.JobName == "" {
		return true, nil
	}
	var pods corev1.PodList
	if err := r.reader().List(ctx, &pods, client.InNamespace(exec.Namespace), client.MatchingLabels{"job-name": exec.Status.JobName}); err != nil {
		return false, err
	}
	if len(pods.Items) == 0 {
		if err := r.reader().List(ctx, &pods, client.InNamespace(exec.Namespace), client.MatchingLabels{"batch.kubernetes.io/job-name": exec.Status.JobName}); err != nil {
			return false, err
		}
	}
	for _, pod := range pods.Items {
		if pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
			return false, nil
		}
	}
	return true, nil
}

func (r *ExecutionReconciler) deleteJob(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	if exec.Status.JobName == "" {
		return nil
	}
	job := &batchv1.Job{}
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: exec.Namespace, Name: exec.Status.JobName}, job)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	policy := metav1.DeletePropagationBackground
	return client.IgnoreNotFound(r.Delete(ctx, job, client.PropagationPolicy(policy)))
}

func targetNamespace(exec *v1alpha1.RunbookExecution) string {
	if exec.Status.Resolved != nil {
		return exec.Status.Resolved.Target.Namespace
	}
	return ""
}

func hasFinalizer(exec *v1alpha1.RunbookExecution) bool {
	return controllerutil.ContainsFinalizer(exec, finalizerCleanup)
}
