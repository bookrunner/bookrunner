package controller

import (
	"context"
	"testing"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestSweepDeletesLeftoversAndKeepsLiveObjects(t *testing.T) {
	ctx := context.Background()
	c := startSweepEnv(t, ctx)

	live := sampleExecution("ex-live", "sweep-live", defaultParams())
	if err := c.Create(ctx, live); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: live.Name}, live); err != nil {
		t.Fatal(err)
	}
	liveSA := sweepServiceAccount(live)
	if err := c.Create(ctx, liveSA); err != nil {
		t.Fatal(err)
	}

	orphan := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rbx-deadbeef",
			Namespace: NamespaceRunbooks,
			Labels:    map[string]string{labelManagedBy: managedByValue},
		},
	}
	if err := c.Create(ctx, orphan); err != nil {
		t.Fatal(err)
	}

	if err := (&Maintenance{Client: c, APIReader: c}).sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: orphan.Name}, orphan); !apierrors.IsNotFound(err) {
		t.Fatalf("orphan still present: %v", err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: liveSA.Name}, liveSA); err != nil {
		t.Fatalf("live object deleted: %v", err)
	}
}

func TestSweepKeepsObjectsCreatedDuringSweep(t *testing.T) {
	ctx := context.Background()
	c := startSweepEnv(t, ctx)

	exec := sampleExecution("ex-race", "sweep-race", defaultParams())
	reader := &sweepRaceReader{Reader: c, Client: c, exec: exec}
	if err := (&Maintenance{Client: c, APIReader: reader}).sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if !reader.inserted {
		t.Fatal("sweep did not list executions")
	}
	var sa corev1.ServiceAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: objectName(string(exec.UID))}, &sa); err != nil {
		t.Fatalf("new run object deleted: %v", err)
	}
}

func startSweepEnv(t *testing.T, ctx context.Context) client.Client {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{"../../config/crd/bases"},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	c, err := client.New(cfg, client.Options{Scheme: NewScheme()})
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureTestNamespaces(ctx, c); err != nil {
		t.Fatal(err)
	}
	return c
}

func sweepServiceAccount(exec *v1alpha1.RunbookExecution) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      objectName(string(exec.UID)),
			Namespace: NamespaceRunbooks,
			Labels:    executionLabels(exec),
		},
	}
}

type sweepRaceReader struct {
	client.Reader
	Client   client.Client
	exec     *v1alpha1.RunbookExecution
	inserted bool
}

func (r *sweepRaceReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*v1alpha1.RunbookExecutionList); ok && !r.inserted {
		r.inserted = true
		if err := r.Client.Create(ctx, r.exec); err != nil {
			return err
		}
		if err := r.Client.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: r.exec.Name}, r.exec); err != nil {
			return err
		}
		if err := r.Client.Create(ctx, sweepServiceAccount(r.exec)); err != nil {
			return err
		}
	}
	return r.Reader.List(ctx, list, opts...)
}
