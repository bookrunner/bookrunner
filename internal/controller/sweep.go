package controller

import (
	"context"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// Maintenance runs leftover cleanup and retention deletes.
type Maintenance struct {
	client.Client
	APIReader  client.Reader
	Retention  time.Duration
	SweepEvery time.Duration
}

func (m *Maintenance) Start(ctx context.Context) error {
	sweep := m.SweepEvery
	if sweep == 0 {
		sweep = defaultSweepEvery
	}
	ticker := time.NewTicker(time.Minute)
	sweepTicker := time.NewTicker(sweep)
	defer ticker.Stop()
	defer sweepTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			_ = m.deleteExpired(ctx)
		case <-sweepTicker.C:
			_ = m.sweep(ctx)
		}
	}
}

func (m *Maintenance) NeedLeaderElection() bool { return true }

func (m *Maintenance) deleteExpired(ctx context.Context) error {
	retention := m.Retention
	if retention == 0 {
		retention = defaultRetention
	}
	var list v1alpha1.RunbookExecutionList
	if err := m.reader().List(ctx, &list, client.InNamespace(NamespaceRunbooks)); err != nil {
		return err
	}
	cutoff := time.Now().Add(-retention)
	for i := range list.Items {
		item := &list.Items[i]
		if !isFinalPhase(item.Status.Phase) || item.Status.FinishedAt == nil {
			continue
		}
		if item.Status.FinishedAt.Time.Before(cutoff) {
			if err := m.Delete(ctx, item); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
	}
	return nil
}

func (m *Maintenance) sweep(ctx context.Context) error {
	alive := map[string]struct{}{}
	var executions v1alpha1.RunbookExecutionList
	if err := m.reader().List(ctx, &executions, client.InNamespace(NamespaceRunbooks)); err != nil {
		return err
	}
	for _, exec := range executions.Items {
		alive[string(exec.UID)] = struct{}{}
	}
	labels := client.MatchingLabels{labelManagedBy: managedByValue}

	var sas corev1.ServiceAccountList
	if err := m.reader().List(ctx, &sas, client.InNamespace(NamespaceRunbooks), labels); err != nil {
		return err
	}
	for i := range sas.Items {
		if leftover(sas.Items[i].Name, alive) {
			_ = m.Delete(ctx, &sas.Items[i])
		}
	}

	var cms corev1.ConfigMapList
	if err := m.reader().List(ctx, &cms, client.InNamespace(NamespaceRunbooks), labels); err != nil {
		return err
	}
	for i := range cms.Items {
		if leftover(cms.Items[i].Name, alive) {
			_ = m.Delete(ctx, &cms.Items[i])
		}
	}

	var jobs batchv1.JobList
	if err := m.reader().List(ctx, &jobs, client.InNamespace(NamespaceRunbooks), labels); err != nil {
		return err
	}
	for i := range jobs.Items {
		if leftover(jobs.Items[i].Name, alive) {
			_ = m.Delete(ctx, &jobs.Items[i])
		}
	}

	var bindings rbacv1.RoleBindingList
	if err := m.reader().List(ctx, &bindings, labels); err != nil {
		return err
	}
	for i := range bindings.Items {
		if leftover(bindings.Items[i].Name, alive) {
			_ = m.Delete(ctx, &bindings.Items[i])
		}
	}
	return nil
}

func leftover(name string, alive map[string]struct{}) bool {
	if len(name) < 5 || name[:4] != "rbx-" {
		return false
	}
	_, ok := alive[name[4:]]
	return !ok
}

func (m *Maintenance) reader() client.Reader {
	if m.APIReader != nil {
		return m.APIReader
	}
	return m.Client
}

var _ manager.Runnable = (*Maintenance)(nil)
var _ manager.LeaderElectionRunnable = (*Maintenance)(nil)
