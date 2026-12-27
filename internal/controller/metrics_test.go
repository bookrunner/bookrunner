package controller

import (
	"context"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestDurationBucketsCoverLongJobs(t *testing.T) {
	if len(durationBuckets) == 0 {
		t.Fatal("duration buckets are empty")
	}
	if durationBuckets[len(durationBuckets)-1] < 3600 {
		t.Fatalf("last bucket = %v, want at least one hour", durationBuckets[len(durationBuckets)-1])
	}
}

func TestCleanupBlockedCountsRuns(t *testing.T) {
	markCleanupBlocked("run-a")
	markCleanupBlocked("run-b")
	t.Cleanup(func() {
		clearCleanupBlocked("run-a")
		clearCleanupBlocked("run-b")
	})
	if got := cleanupBlockedValue(t); got != 2 {
		t.Fatalf("blocked = %v, want 2", got)
	}
	clearCleanupBlocked("run-a")
	if got := cleanupBlockedValue(t); got != 1 {
		t.Fatalf("blocked = %v, want 1", got)
	}
}

func TestCleanupBlockedStaysSetWhileAnotherRunWaits(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("blocked"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	first := sampleExecution(unique("ex-blocked-a"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "blocked-a"})
	second := sampleExecution(unique("ex-blocked-b"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "blocked-b"})
	if err := testClient.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := testClient.Create(ctx, second); err != nil {
		t.Fatal(err)
	}
	firstJob := waitJob(t, ctx, first.Name)
	secondJob := waitJob(t, ctx, second.Name)
	createRunningPod(t, ctx, first, firstJob.Name)
	createRunningPod(t, ctx, second, secondJob.Name)
	waitFor(t, 10*time.Second, func() bool {
		var a, b v1alpha1.RunbookExecution
		if testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: first.Name}, &a) != nil {
			return false
		}
		if testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: second.Name}, &b) != nil {
			return false
		}
		return a.Status.StartedAt != nil && b.Status.StartedAt != nil
	})
	markDeadline(t, ctx, firstJob.Name)
	markDeadline(t, ctx, secondJob.Name)
	waitFor(t, 10*time.Second, func() bool {
		return cleanupBlockedValue(t) >= 2
	})
	stopPod(t, ctx, firstJob.Name)
	waitPhase(t, ctx, first.Name, v1alpha1.PhaseFailed)
	if got := cleanupBlockedValue(t); got < 1 {
		t.Fatalf("blocked = %v after one run finished", got)
	}
	stopPod(t, ctx, secondJob.Name)
	waitPhase(t, ctx, second.Name, v1alpha1.PhaseFailed)
	waitFor(t, 10*time.Second, func() bool {
		return cleanupBlockedValue(t) == 0
	})
}

func cleanupBlockedValue(t *testing.T) float64 {
	t.Helper()
	var metric dto.Metric
	if err := cleanupBlocked.Write(&metric); err != nil {
		t.Fatal(err)
	}
	return metric.GetGauge().GetValue()
}
