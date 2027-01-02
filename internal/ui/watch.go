package ui

import (
	"context"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	leaderLease  = "bookrunner-controller"
	checkTimeout = 5 * time.Second
)

// CacheTransform strips objects before they enter the informer cache.
func CacheTransform(obj any) (any, error) {
	switch o := obj.(type) {
	case *v1alpha1.Runbook:
		StripRunbook(o)
	case *v1alpha1.RunbookExecution:
		StripExecution(o)
	}
	return obj, nil
}

// Watch loads Runbooks and executions into the store.
func Watch(ctx context.Context, c cache.Cache, store *Store) error {
	rbInformer, err := c.GetInformer(ctx, &v1alpha1.Runbook{})
	if err != nil {
		return err
	}
	exInformer, err := c.GetInformer(ctx, &v1alpha1.RunbookExecution{})
	if err != nil {
		return err
	}
	if _, err := rbInformer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj interface{}) { putRunbook(store, obj) },
		UpdateFunc: func(_, obj interface{}) { putRunbook(store, obj) },
		DeleteFunc: func(obj interface{}) { deleteRunbook(store, obj) },
	}); err != nil {
		return err
	}
	if _, err := exInformer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj interface{}) { putExecution(store, obj) },
		UpdateFunc: func(_, obj interface{}) { putExecution(store, obj) },
		DeleteFunc: func(obj interface{}) { deleteExecution(store, obj) },
	}); err != nil {
		return err
	}
	return nil
}

func putRunbook(store *Store, obj interface{}) {
	rb, ok := obj.(*v1alpha1.Runbook)
	if !ok {
		return
	}
	store.PutRunbook(rb)
}

func putExecution(store *Store, obj interface{}) {
	exec, ok := obj.(*v1alpha1.RunbookExecution)
	if !ok {
		return
	}
	store.PutExecution(exec)
}

func deleteRunbook(store *Store, obj interface{}) {
	if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	rb, ok := obj.(*v1alpha1.Runbook)
	if !ok {
		return
	}
	store.DeleteRunbook(rb.Name)
}

func deleteExecution(store *Store, obj interface{}) {
	if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	exec, ok := obj.(*v1alpha1.RunbookExecution)
	if !ok {
		return
	}
	store.DeleteExecution(exec.Name)
}

// PollLease reads the controller leader election Lease.
func PollLease(ctx context.Context, reader client.Reader, store *Store, namespace string, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var lease coordinationv1.Lease
	err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: leaderLease}, &lease)
	if apierrors.IsNotFound(err) {
		store.SetLease(nil, now, false)
		return
	}
	if err != nil {
		store.SetLease(nil, now, true)
		return
	}
	store.SetLease(&lease, now, false)
}

// CheckAPI asks whether the API server still answers. It does not clear watch errors.
func CheckAPI(ctx context.Context, reader client.Reader, store *Store, namespace string, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var runbooks v1alpha1.RunbookList
	var executions v1alpha1.RunbookExecutionList
	if err := reader.List(ctx, &runbooks, client.InNamespace(namespace), client.Limit(1)); err != nil {
		store.MarkAPIFailed(now)
		return
	}
	if err := reader.List(ctx, &executions, client.InNamespace(namespace), client.Limit(1)); err != nil {
		store.MarkAPIFailed(now)
		return
	}
	store.MarkAPIOK(now)
}
