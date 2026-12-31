package controller

import (
	"context"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/bookrunner/bookrunner/internal/rules"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestPauseSideEffectsWaitForStatusWrite(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}

	rb := sampleRunbook(unique("pause-conflict"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.PauseAfterFailures = ptrInt32(3)
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	recorder := record.NewFakeRecorder(10)
	if _, err := (&RunbookReconciler{Client: c, APIReader: c, Recorder: recorder}).Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	now := metav1.Now()
	for i, name := range []string{"c1", "c2", "c3"} {
		finished := metav1.NewTime(now.Add(time.Duration(i) * time.Second))
		exec := sampleExecution(unique(name), rb.Name, defaultParams())
		if err := c.Create(ctx, exec); err != nil {
			t.Fatal(err)
		}
		exec.Status.Phase = v1alpha1.PhaseFailed
		exec.Status.Reason = "ScriptFailed"
		exec.Status.FinishedAt = &finished
		if err := c.Status().Update(ctx, exec); err != nil {
			t.Fatal(err)
		}
	}

	flaky := &conflictOnceStatusClient{Client: c}
	runbooks := &RunbookReconciler{Client: flaky, APIReader: c, Recorder: recorder}
	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err == nil {
		t.Fatal("expected a status conflict")
	}
	select {
	case <-recorder.Events:
		t.Fatal("pause event was written before the status save")
	default:
	}
	var current v1alpha1.Runbook
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &current); err != nil {
		t.Fatal(err)
	}
	if pausedConditionTrue(&current) {
		t.Fatal("conflicted write must not pause the runbook")
	}

	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &current); err != nil {
		t.Fatal(err)
	}
	if !pausedConditionTrue(&current) {
		t.Fatal("runbook was not paused")
	}
	select {
	case <-recorder.Events:
	default:
		t.Fatal("expected one Paused event")
	}
	select {
	case <-recorder.Events:
		t.Fatal("pause wrote more than one event")
	default:
	}
}

func TestFinalMetricsWaitForStatusWrite(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}
	rb := sampleRunbook(unique("metric-conflict"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution(unique("bad-params"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_UNKNOWN": "x"})
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}

	registerMetrics()
	before := counterValue(t, executionsTotal.WithLabelValues(rb.Name, v1alpha1.PhaseRejected, rules.ReasonInvalidParams, "", "manual"))
	flaky := &conflictOnceStatusClient{Client: c}
	reconciler := &ExecutionReconciler{Client: flaky, APIReader: c}
	if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err == nil {
		t.Fatal("expected a status conflict")
	}
	if got := counterValue(t, executionsTotal.WithLabelValues(rb.Name, v1alpha1.PhaseRejected, rules.ReasonInvalidParams, "", "manual")); got != before {
		t.Fatalf("metrics counted a conflicted write: %v -> %v", before, got)
	}

	if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
		t.Fatal(err)
	}
	got := getExec(t, ctx, c, exec.Name)
	if got.Status.Phase != v1alpha1.PhaseRejected {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if counterValue(t, executionsTotal.WithLabelValues(rb.Name, v1alpha1.PhaseRejected, rules.ReasonInvalidParams, "", "manual")) != before+1 {
		t.Fatal("final metrics were not recorded after the status write")
	}
}

type conflictOnceStatusClient struct {
	client.Client
	failed bool
}

func (c *conflictOnceStatusClient) Status() client.StatusWriter {
	return &conflictOnceStatusWriter{StatusWriter: c.Client.Status(), parent: c}
}

type conflictOnceStatusWriter struct {
	client.StatusWriter
	parent *conflictOnceStatusClient
}

func (w *conflictOnceStatusWriter) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	if !w.parent.failed {
		w.parent.failed = true
		return apierrors.NewConflict(schema.GroupResource{Group: "bookrunner.github.io", Resource: "status"}, obj.GetName(), nil)
	}
	return w.StatusWriter.Update(ctx, obj, opts...)
}

func counterValue(t *testing.T, counter prometheus.Counter) float64 {
	t.Helper()
	var metric dto.Metric
	if err := counter.Write(&metric); err != nil {
		t.Fatal(err)
	}
	return metric.GetCounter().GetValue()
}
