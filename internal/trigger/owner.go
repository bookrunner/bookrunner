package trigger

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Owner is the workload that owns a pod.
type Owner struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func LookupOwner(ctx context.Context, c client.Reader, namespace, podName string) (*Owner, error) {
	if namespace == "" || podName == "" {
		return nil, nil
	}
	var pod corev1.Pod
	err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: podName}, &pod)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return followOwner(ctx, c, namespace, controllerOwner(pod.OwnerReferences))
}

func followOwner(ctx context.Context, c client.Reader, namespace string, owner *metav1.OwnerReference) (*Owner, error) {
	if owner == nil {
		return nil, nil
	}
	switch owner.Kind {
	case "ReplicaSet":
		var rs appsv1.ReplicaSet
		err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: owner.Name}, &rs)
		if apierrors.IsNotFound(err) {
			return &Owner{Kind: owner.Kind, Name: owner.Name}, nil
		}
		if err != nil {
			return nil, err
		}
		if next := controllerOwner(rs.OwnerReferences); next != nil {
			return followOwner(ctx, c, namespace, next)
		}
		return &Owner{Kind: "ReplicaSet", Name: rs.Name}, nil
	case "Job":
		var job batchv1.Job
		err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: owner.Name}, &job)
		if apierrors.IsNotFound(err) {
			return &Owner{Kind: "Job", Name: owner.Name}, nil
		}
		if err != nil {
			return nil, err
		}
		if next := controllerOwner(job.OwnerReferences); next != nil && next.Kind == "CronJob" {
			return &Owner{Kind: "CronJob", Name: next.Name}, nil
		}
		return &Owner{Kind: "Job", Name: job.Name}, nil
	default:
		return &Owner{Kind: owner.Kind, Name: owner.Name}, nil
	}
}

func controllerOwner(refs []metav1.OwnerReference) *metav1.OwnerReference {
	for i := range refs {
		if refs[i].Controller != nil && *refs[i].Controller {
			return &refs[i]
		}
	}
	if len(refs) == 1 {
		return &refs[0]
	}
	return nil
}
