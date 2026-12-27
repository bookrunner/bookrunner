package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func (r *ExecutionReconciler) ensureAccess(ctx context.Context, exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook, target v1alpha1.Target) error {
	if err := r.ensureServiceAccount(ctx, exec); err != nil {
		return err
	}
	return r.ensureRoleBinding(ctx, exec, rb, target)
}

func (r *ExecutionReconciler) ensureServiceAccount(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:            objectName(string(exec.UID)),
			Namespace:       NamespaceRunbooks,
			Labels:          executionLabels(exec),
			OwnerReferences: []metav1.OwnerReference{ownerRef(exec)},
		},
	}
	err := r.Create(ctx, sa)
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

func (r *ExecutionReconciler) ensureRoleBinding(ctx context.Context, exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook, target v1alpha1.Target) error {
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      objectName(string(exec.UID)),
			Namespace: target.Namespace,
			Labels:    executionLabels(exec),
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     rb.Spec.Job.ClusterRoleName,
		},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      objectName(string(exec.UID)),
			Namespace: NamespaceRunbooks,
		}},
	}
	err := r.Create(ctx, binding)
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

func (r *ExecutionReconciler) accessReady(ctx context.Context, exec *v1alpha1.RunbookExecution, roleName, namespace string) (bool, error) {
	var role rbacv1.ClusterRole
	if err := r.reader().Get(ctx, types.NamespacedName{Name: roleName}, &role); err != nil {
		return false, err
	}
	user := "system:serviceaccount:" + NamespaceRunbooks + ":" + objectName(string(exec.UID))
	for _, rule := range role.Rules {
		for _, group := range rule.APIGroups {
			for _, resource := range rule.Resources {
				for _, verb := range rule.Verbs {
					sar := &authzv1.SubjectAccessReview{
						Spec: authzv1.SubjectAccessReviewSpec{
							User: user,
							ResourceAttributes: &authzv1.ResourceAttributes{
								Namespace: namespace,
								Verb:      verb,
								Group:     group,
								Resource:  resource,
							},
						},
					}
					if err := r.Create(ctx, sar); err != nil {
						return false, err
					}
					if !sar.Status.Allowed {
						return false, nil
					}
				}
			}
		}
	}
	return true, nil
}

func (r *ExecutionReconciler) accessTimedOut(exec *v1alpha1.RunbookExecution) bool {
	raw := exec.Annotations[annotationAccessStarted]
	if raw == "" {
		return false
	}
	started, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return false
	}
	return r.now().Sub(started) >= r.accessWait()
}

func (r *ExecutionReconciler) markAccessStarted(ctx context.Context, exec *v1alpha1.RunbookExecution) error {
	if exec.Annotations[annotationAccessStarted] != "" {
		return nil
	}
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations[annotationAccessStarted] = r.now().UTC().Format(time.RFC3339Nano)
	return r.Update(ctx, exec)
}

func (r *ExecutionReconciler) accessWait() time.Duration {
	if r.AccessTimeout > 0 {
		return r.AccessTimeout
	}
	return defaultAccessWait
}

func (r *ExecutionReconciler) recheckClusterRole(ctx context.Context, rb *v1alpha1.Runbook) error {
	var role rbacv1.ClusterRole
	err := r.reader().Get(ctx, types.NamespacedName{Name: rb.Spec.Job.ClusterRoleName}, &role)
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("ClusterRole %s was not found", rb.Spec.Job.ClusterRoleName)
	}
	if err != nil {
		return err
	}
	return clusterRoleAllowed(&role)
}
