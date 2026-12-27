package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func leaseName(target v1alpha1.Target) string {
	sum := sha256.Sum256([]byte(target.Namespace + "/" + target.Kind + "/" + target.Name))
	return "rbx-lock-" + hex.EncodeToString(sum[:])[:40]
}

type lockState struct {
	free     bool
	heldHere bool
	lease    *coordinationv1.Lease
}

func (r *ExecutionReconciler) inspectLock(ctx context.Context, exec *v1alpha1.RunbookExecution, target v1alpha1.Target) (lockState, error) {
	var lease coordinationv1.Lease
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: leaseName(target)}, &lease)
	if apierrors.IsNotFound(err) {
		return lockState{free: true}, nil
	}
	if err != nil {
		return lockState{}, err
	}
	holder := ""
	if lease.Spec.HolderIdentity != nil {
		holder = *lease.Spec.HolderIdentity
	}
	if holder == string(exec.UID) {
		return lockState{heldHere: true, lease: &lease}, nil
	}
	stale, err := r.lockHolderStale(ctx, holder)
	if err != nil {
		return lockState{}, err
	}
	if stale {
		return lockState{free: true, lease: &lease}, nil
	}
	return lockState{lease: &lease}, nil
}

func (r *ExecutionReconciler) takeLock(ctx context.Context, exec *v1alpha1.RunbookExecution, target v1alpha1.Target) (bool, error) {
	state, err := r.inspectLock(ctx, exec, target)
	if err != nil {
		return false, err
	}
	if state.heldHere {
		return true, nil
	}
	if !state.free {
		return false, nil
	}
	if state.lease != nil {
		uid := state.lease.UID
		rv := state.lease.ResourceVersion
		if err := r.Delete(ctx, state.lease, client.Preconditions{UID: &uid, ResourceVersion: &rv}); err != nil && !apierrors.IsNotFound(err) {
			return false, err
		}
	}
	holder := string(exec.UID)
	lease := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Name:      leaseName(target),
			Namespace: NamespaceRunbooks,
			Annotations: map[string]string{
				leaseAnnotation: exec.Name,
			},
		},
		Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder},
	}
	if err := r.Create(ctx, lease); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (r *ExecutionReconciler) releaseOtherLocks(ctx context.Context, exec *v1alpha1.RunbookExecution, keep v1alpha1.Target) error {
	var leases coordinationv1.LeaseList
	if err := r.reader().List(ctx, &leases, client.InNamespace(NamespaceRunbooks)); err != nil {
		return err
	}
	keepName := ""
	if keep.Namespace != "" {
		keepName = leaseName(keep)
	}
	for i := range leases.Items {
		lease := &leases.Items[i]
		if lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity != string(exec.UID) {
			continue
		}
		if lease.Name == keepName {
			continue
		}
		if err := r.Delete(ctx, lease); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (r *ExecutionReconciler) releaseLock(ctx context.Context, exec *v1alpha1.RunbookExecution, target v1alpha1.Target) error {
	var lease coordinationv1.Lease
	err := r.reader().Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: leaseName(target)}, &lease)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity != string(exec.UID) {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, &lease))
}

func (r *ExecutionReconciler) lockHolderStale(ctx context.Context, holderUID string) (bool, error) {
	if holderUID == "" {
		return true, nil
	}
	var list v1alpha1.RunbookExecutionList
	if err := r.reader().List(ctx, &list, client.InNamespace(NamespaceRunbooks)); err != nil {
		return false, err
	}
	for i := range list.Items {
		item := &list.Items[i]
		if string(item.UID) != holderUID {
			continue
		}
		if !isFinalPhase(item.Status.Phase) {
			return false, nil
		}
		if item.Status.JobName == "" {
			return true, nil
		}
		var job batchv1.Job
		err := r.reader().Get(ctx, types.NamespacedName{Namespace: item.Namespace, Name: item.Status.JobName}, &job)
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return false, nil
	}
	return true, nil
}
