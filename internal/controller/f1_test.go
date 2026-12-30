package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestCRDRefusesInvalidF1Values(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)

	zeroConcurrent := sampleRunbook(unique("crd-conc"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(zeroConcurrent)
	if err != nil {
		t.Fatal(err)
	}
	obj := &unstructured.Unstructured{Object: raw}
	obj.SetGroupVersionKind(v1alpha1.GroupVersion.WithKind("Runbook"))
	if err := unstructured.SetNestedField(obj.Object, int64(0), "spec", "policy", "maxConcurrent"); err != nil {
		t.Fatal(err)
	}
	if err := testClient.Create(ctx, obj); err == nil {
		t.Fatal("maxConcurrent 0 should be refused")
	}

	tooMany := sampleRunbook(unique("crd-pause"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	tooMany.Spec.Policy.PauseAfterFailures = ptrInt32(21)
	if err := testClient.Create(ctx, tooMany); err == nil {
		t.Fatal("pauseAfterFailures 21 should be refused")
	}

	zeroTotal := sampleRunbook(unique("crd-total"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	zeroTotal.Spec.Policy.TotalLimit.Count = 0
	if err := testClient.Create(ctx, zeroTotal); err == nil {
		t.Fatal("totalLimit.count 0 should be refused")
	}
}

func TestPauseAfterFailuresZeroIsStored(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("pause-zero"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	rb.Spec.Policy.PauseAfterFailures = ptrInt32(0)
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)
	var got v1alpha1.Runbook
	if err := testReader.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Policy.PauseAfterFailures == nil || *got.Spec.Policy.PauseAfterFailures != 0 {
		t.Fatalf("pauseAfterFailures = %v", got.Spec.Policy.PauseAfterFailures)
	}
}

func TestTotalLimitWindowRetentionTooShort(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("total-retain"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	rb.Spec.Policy.TotalLimit.Window = "200h"
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionFalse, reasonRetentionTooShort)
}

func TestStormHonoursTotalLimitAndCapacity(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("storm"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.Limit = v1alpha1.Limit{Count: 100, Window: "1h"}
	rb.Spec.Policy.TotalLimit = v1alpha1.Limit{Count: 20, Window: "1h"}
	rb.Spec.Policy.MaxConcurrent = 5
	rb.Spec.Policy.StartWithin = "30m"
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	names := make([]string, 200)
	for i := 0; i < 200; i++ {
		exec := sampleExecution(fmt.Sprintf("%s-%d", rb.Name, i), rb.Name, map[string]v1alpha1.ParamValue{
			"RB_NAMESPACE": "default",
			"RB_NAME":      v1alpha1.ParamValue(fmt.Sprintf("t%d", i)),
		})
		if err := testClient.Create(ctx, exec); err != nil {
			t.Fatal(err)
		}
		names[i] = exec.Name
	}

	deadline := time.Now().Add(4 * time.Minute)
	started := 0
	rejected := 0
	for time.Now().Before(deadline) {
		completeRunbookJobs(t, ctx, rb.Name, 0)
		started, rejected = 0, 0
		active := 0
		pending := 0
		preparing := false
		for _, name := range names {
			var exec v1alpha1.RunbookExecution
			if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &exec); err != nil {
				t.Fatal(err)
			}
			if rulesActive(&exec) {
				active++
			}
			if exec.Status.Reason == reasonPreparingAccess {
				preparing = true
			}
			switch exec.Status.Phase {
			case v1alpha1.PhaseSucceeded:
				started++
			case v1alpha1.PhaseRejected:
				if exec.Status.Reason != "TotalLimitReached" {
					t.Fatalf("%s rejected as %s", name, exec.Status.Reason)
				}
				rejected++
			case v1alpha1.PhaseExpired:
				t.Fatalf("%s expired", name)
			default:
				pending++
			}
		}
		if preparing && active > 5 {
			t.Fatalf("active = %d while an execution is PreparingAccess", active)
		}
		if active > 5 {
			t.Fatalf("active = %d", active)
		}
		if pending == 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if started != 20 || rejected != 180 {
		t.Fatalf("started=%d rejected=%d", started, rejected)
	}
}

func TestCapacityWinsOverBusyLock(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("cap-lock"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.MaxConcurrent = 1
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	first := sampleExecution(unique("cap-a"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, first.Name)

	second := sampleExecution(unique("cap-b"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, second); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, func() bool {
		var exec v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: second.Name}, &exec); err != nil {
			return false
		}
		return exec.Status.Reason == "WaitingForCapacity"
	})
	var waiting v1alpha1.RunbookExecution
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: second.Name}, &waiting); err != nil {
		t.Fatal(err)
	}
	if hasFinalizer(&waiting) {
		t.Fatal("waiting execution should not have a finalizer")
	}
	var sa corev1.ServiceAccount
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: objectName(string(waiting.UID))}, &sa); !apierrors.IsNotFound(err) {
		t.Fatalf("service account leftover: %v", err)
	}
	finishPod(t, ctx, first, job.Name, 0, "ok")
	waitPhase(t, ctx, first.Name, v1alpha1.PhaseSucceeded)
	waitFor(t, 45*time.Second, func() bool {
		var exec v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: second.Name}, &exec); err != nil {
			return false
		}
		return exec.Status.JobName != ""
	})
	var started v1alpha1.RunbookExecution
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: second.Name}, &started); err != nil {
		t.Fatal(err)
	}
	finishPod(t, ctx, second, started.Status.JobName, 0, "ok")
	waitPhase(t, ctx, second.Name, v1alpha1.PhaseSucceeded)
}

func TestImagePullCountsForCapacityAndTotalLimit(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)

	capRB := sampleRunbook(unique("pull-cap"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	capRB.Spec.Policy.MaxConcurrent = 1
	createRunbook(t, ctx, capRB)
	waitReady(t, ctx, capRB.Name, metav1.ConditionTrue, reasonReady)

	capFirst := sampleExecution(unique("pull-cap-a"), capRB.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "pull-cap-a"})
	if err := testClient.Create(ctx, capFirst); err != nil {
		t.Fatal(err)
	}
	capJob := waitJob(t, ctx, capFirst.Name)
	createPullPod(t, ctx, capFirst, capJob.Name)
	waitFor(t, 10*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: capFirst.Name}, &current); err != nil {
			return false
		}
		return current.Annotations[annotationImagePull] == "true"
	})

	capSecond := sampleExecution(unique("pull-cap-b"), capRB.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "pull-cap-b"})
	if err := testClient.Create(ctx, capSecond); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, func() bool {
		var exec v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: capSecond.Name}, &exec); err != nil {
			return false
		}
		return exec.Status.Reason == "WaitingForCapacity"
	})
	if err := testClient.Delete(ctx, capSecond); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, func() bool {
		var exec v1alpha1.RunbookExecution
		err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: capSecond.Name}, &exec)
		return apierrors.IsNotFound(err)
	})
	releasePullRun(t, ctx, capFirst, capJob.Name)

	limitRB := sampleRunbook(unique("pull-limit"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	limitRB.Spec.Policy.TotalLimit = v1alpha1.Limit{Count: 1, Window: "1h"}
	createRunbook(t, ctx, limitRB)
	waitReady(t, ctx, limitRB.Name, metav1.ConditionTrue, reasonReady)

	limitFirst := sampleExecution(unique("pull-limit-a"), limitRB.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "pull-limit-a"})
	if err := testClient.Create(ctx, limitFirst); err != nil {
		t.Fatal(err)
	}
	limitJob := waitJob(t, ctx, limitFirst.Name)
	createPullPod(t, ctx, limitFirst, limitJob.Name)
	waitFor(t, 10*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: limitFirst.Name}, &current); err != nil {
			return false
		}
		return current.Annotations[annotationImagePull] == "true"
	})

	limitSecond := sampleExecution(unique("pull-limit-b"), limitRB.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "pull-limit-b"})
	if err := testClient.Create(ctx, limitSecond); err != nil {
		t.Fatal(err)
	}
	got := waitPhase(t, ctx, limitSecond.Name, v1alpha1.PhaseRejected)
	if got.Status.Reason != "TotalLimitReached" {
		t.Fatalf("reason = %s", got.Status.Reason)
	}
	releasePullRun(t, ctx, limitFirst, limitJob.Name)
}

func releasePullRun(t *testing.T, ctx context.Context, exec *v1alpha1.RunbookExecution, jobName string) {
	t.Helper()
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	if err := testClient.Delete(ctx, exec); err != nil {
		t.Fatal(err)
	}
	stopPod(t, ctx, jobName)
	waitFor(t, 15*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current)
		return apierrors.IsNotFound(err)
	})
}

func TestGlobalCapAcrossRunbooks(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}

	var executions []*v1alpha1.RunbookExecution
	runbooks := map[string]*v1alpha1.Runbook{}
	for _, prefix := range []string{"g1", "g2"} {
		rb := sampleRunbook(unique(prefix), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
		rb.Spec.Policy.MaxConcurrent = 5
		if err := c.Create(ctx, rb); err != nil {
			t.Fatal(err)
		}
		if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
			t.Fatal(err)
		}
		runbooks[rb.Name] = rb
		for i := 0; i < 8; i++ {
			exec := sampleExecution(unique(fmt.Sprintf("%s-%d", prefix, i)), rb.Name, map[string]v1alpha1.ParamValue{
				"RB_NAMESPACE": "default",
				"RB_NAME":      v1alpha1.ParamValue(fmt.Sprintf("%s-%d", prefix, i)),
			})
			if err := c.Create(ctx, exec); err != nil {
				t.Fatal(err)
			}
			executions = append(executions, exec)
		}
	}

	reconciler := &ExecutionReconciler{Client: c, APIReader: c, AccessTimeout: 5 * time.Second, MaxConcurrentExecutions: 6}
	deadline := time.Now().Add(15 * time.Second)
	sawActive := false
	for time.Now().Before(deadline) {
		for _, exec := range executions {
			if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
				t.Fatal(err)
			}
		}
		active := 0
		for _, exec := range executions {
			var current v1alpha1.RunbookExecution
			if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
				t.Fatal(err)
			}
			if rulesActive(&current) {
				active++
			}
		}
		if active > 6 {
			t.Fatalf("active = %d", active)
		}
		if active == 6 {
			sawActive = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !sawActive {
		t.Fatal("expected the overall cap to fill")
	}
}

func TestPreparingAccessWindows(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}

	t.Run("unprocessed generation stays preparing", func(t *testing.T) {
		rb, exec, reconciler := holdPreparing(t, ctx, c, "gen-wait")
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
			t.Fatal(err)
		}
		rb.Spec.Description = "changed"
		if err := c.Update(ctx, rb); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Reason != reasonPreparingAccess {
			t.Fatalf("reason = %s", current.Status.Reason)
		}
		assertAccessHeld(t, ctx, c, &current)
		if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Reason != reasonPreparingAccess {
			t.Fatalf("after process reason = %s", current.Status.Reason)
		}
	})

	t.Run("lowering limits keeps preparing", func(t *testing.T) {
		rb, exec, reconciler := holdPreparing(t, ctx, c, "lower")
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
			t.Fatal(err)
		}
		rb.Spec.Policy.Limit.Count = 1
		rb.Spec.Policy.TotalLimit.Count = 1
		rb.Spec.Policy.MaxConcurrent = 1
		if err := c.Update(ctx, rb); err != nil {
			t.Fatal(err)
		}
		if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Reason != reasonPreparingAccess {
			t.Fatalf("reason = %s", current.Status.Reason)
		}
		assertAccessHeld(t, ctx, c, &current)
	})

	t.Run("target change with reached limit rejects", func(t *testing.T) {
		rb := sampleRunbook(unique("retarget"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
		rb.Spec.Policy.Limit.Count = 1
		if err := c.Create(ctx, rb); err != nil {
			t.Fatal(err)
		}
		if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
			t.Fatal(err)
		}
		started := metav1.Now()
		prior := sampleExecution(unique("prior"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "taken"})
		prior.Status.Phase = v1alpha1.PhaseSucceeded
		prior.Status.StartedAt = &started
		prior.Status.FinishedAt = &started
		prior.Status.Resolved = &v1alpha1.Resolved{
			RunbookGeneration: 1,
			Mode:              v1alpha1.ModeDryRun,
			Target:            v1alpha1.Target{Namespace: "default", Kind: "Deployment", Name: "taken"},
			Image:             "example:dev",
			ClusterRoleName:   "rb-sample",
			Timeout:           "1m",
			ScriptHash:        "sha256:411850fdec56a505dc6ace67889a7d04c83c9a1bab7f637286a6e000265277f1",
		}
		if err := c.Create(ctx, prior); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: prior.Name}, prior); err != nil {
			t.Fatal(err)
		}
		prior.Status.Phase = v1alpha1.PhaseSucceeded
		prior.Status.StartedAt = &started
		prior.Status.FinishedAt = &started
		prior.Status.Resolved = &v1alpha1.Resolved{
			RunbookGeneration: 1,
			Mode:              v1alpha1.ModeDryRun,
			Target:            v1alpha1.Target{Namespace: "default", Kind: "Deployment", Name: "taken"},
			Image:             "example:dev",
			ClusterRoleName:   "rb-sample",
			Timeout:           "1m",
			ScriptHash:        "sha256:411850fdec56a505dc6ace67889a7d04c83c9a1bab7f637286a6e000265277f1",
		}
		if err := c.Status().Update(ctx, prior); err != nil {
			t.Fatal(err)
		}
		var stored v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: prior.Name}, &stored); err != nil {
			t.Fatal(err)
		}
		if stored.Status.StartedAt == nil || stored.Status.Resolved == nil {
			t.Fatal("prior execution status was not stored")
		}

		exec := sampleExecution(unique("moving"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "other"})
		if err := c.Create(ctx, exec); err != nil {
			t.Fatal(err)
		}
		reconciler := &ExecutionReconciler{Client: denySARClient{Client: c}, APIReader: c, AccessTimeout: 30 * time.Second}
		waitPreparing(t, ctx, c, reconciler, exec)
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
			t.Fatal(err)
		}
		rb.Spec.Target.Name = "taken"
		if err := c.Update(ctx, rb); err != nil {
			t.Fatal(err)
		}
		if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Phase != v1alpha1.PhaseRejected || current.Status.Reason != "LimitReached" {
			t.Fatalf("got %s/%s", current.Status.Phase, current.Status.Reason)
		}
		assertNothingHeld(t, ctx, c, &current)
	})

	t.Run("waiting clears access timer", func(t *testing.T) {
		rb, exec, reconciler := holdPreparing(t, ctx, c, "timer")
		reconciler.AccessTimeout = 2 * time.Second
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Annotations[annotationAccessStarted] == "" {
			t.Fatal("access timer should be set")
		}

		holder := sampleExecution(unique("holder"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "held"})
		if err := c.Create(ctx, holder); err != nil {
			t.Fatal(err)
		}
		waitPreparing(t, ctx, c, reconciler, holder)

		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
			t.Fatal(err)
		}
		rb.Spec.Target.Name = "held"
		if err := c.Update(ctx, rb); err != nil {
			t.Fatal(err)
		}
		if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Reason != "WaitingForLock" && current.Status.Reason != "WaitingForCapacity" {
			t.Fatalf("reason = %s", current.Status.Reason)
		}
		if current.Annotations[annotationAccessStarted] != "" {
			t.Fatal("access timer should be cleared")
		}
		assertNothingHeld(t, ctx, c, &current)

		time.Sleep(3 * time.Second)
		if err := c.Delete(ctx, holder); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Reconcile(ctx, requestFor(holder)); err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
				t.Fatal(err)
			}
			if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
				t.Fatal(err)
			}
			if current.Status.Reason == reasonPreparingAccess {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if current.Status.Reason != reasonPreparingAccess {
			t.Fatalf("returned as %s/%s", current.Status.Phase, current.Status.Reason)
		}
		if current.Status.Phase == v1alpha1.PhaseFailed {
			t.Fatal("returning execution failed immediately")
		}
	})
}

func TestPauseAndResume(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)

	rb := sampleRunbook(unique("pause"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.PauseAfterFailures = ptrInt32(3)
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)
	waitFailureWindow(t, ctx, rb.Name)

	failRun(t, ctx, rb.Name, "one")
	rejectRun(t, ctx, rb.Name)
	failRun(t, ctx, rb.Name, "two")
	failRun(t, ctx, rb.Name, "three")
	waitPaused(t, ctx, rb.Name, true)

	fourth := sampleExecution(unique("fourth"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "four"})
	if err := testClient.Create(ctx, fourth); err != nil {
		t.Fatal(err)
	}
	got := waitPhase(t, ctx, fourth.Name, v1alpha1.PhaseRejected)
	if got.Status.Reason != "RunbookPaused" {
		t.Fatalf("reason = %s", got.Status.Reason)
	}

	var paused v1alpha1.Runbook
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &paused); err != nil {
		t.Fatal(err)
	}
	var failed v1alpha1.RunbookExecutionList
	if err := testClient.List(ctx, &failed, client.InNamespace(NamespaceRunbooks)); err != nil {
		t.Fatal(err)
	}
	for i := range failed.Items {
		if failed.Items[i].Spec.RunbookRef == rb.Name && failed.Items[i].Status.Phase == v1alpha1.PhaseFailed {
			if err := testClient.Delete(ctx, &failed.Items[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	time.Sleep(time.Second)
	waitPaused(t, ctx, rb.Name, true)

	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &paused); err != nil {
		t.Fatal(err)
	}
	paused.Spec.Description = "resumed by spec"
	if err := testClient.Update(ctx, &paused); err != nil {
		t.Fatal(err)
	}
	waitPaused(t, ctx, rb.Name, false)
	waitResumeEvent(t, ctx, rb.Name)
	waitFailureWindow(t, ctx, rb.Name)

	failRun(t, ctx, rb.Name, "five")
	failRun(t, ctx, rb.Name, "six")
	failRun(t, ctx, rb.Name, "seven")
	waitPaused(t, ctx, rb.Name, true)

	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &paused); err != nil {
		t.Fatal(err)
	}
	if paused.Annotations == nil {
		paused.Annotations = map[string]string{}
	}
	paused.Annotations[v1alpha1.AnnotationResumeRequest] = "2000-01-01T00:00:00Z"
	if err := testClient.Update(ctx, &paused); err != nil {
		t.Fatal(err)
	}
	waitPaused(t, ctx, rb.Name, false)
	waitFailureWindow(t, ctx, rb.Name)

	waiting := sampleExecution(unique("after-resume"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "after"})
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &paused); err != nil {
		t.Fatal(err)
	}
	paused.Annotations[v1alpha1.AnnotationResumeRequest] = "resume-again"
	if err := testClient.Update(ctx, &paused); err != nil {
		t.Fatal(err)
	}
	if err := testClient.Create(ctx, waiting); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, waiting.Name)
	finishPod(t, ctx, waiting, job.Name, 0, "ok")
	waitPhase(t, ctx, waiting.Name, v1alpha1.PhaseSucceeded)
	waitFailureWindow(t, ctx, rb.Name)

	failRun(t, ctx, rb.Name, "eight")
	failRun(t, ctx, rb.Name, "nine")
	failRun(t, ctx, rb.Name, "ten")
	waitPaused(t, ctx, rb.Name, true)
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &paused); err != nil {
		t.Fatal(err)
	}
	paused.Annotations[v1alpha1.AnnotationResumeRequest] = "resume-again"
	if err := testClient.Update(ctx, &paused); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	waitPaused(t, ctx, rb.Name, true)
}

func TestSuccessBetweenFailuresPreventsPause(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}
	rb := sampleRunbook(unique("nopause"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.PauseAfterFailures = ptrInt32(3)
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	runbooks := &RunbookReconciler{Client: c, APIReader: c}
	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(2 * time.Second)
	writeFinished(t, ctx, c, rb.Name, "a", v1alpha1.PhaseFailed, base)
	writeFinished(t, ctx, c, rb.Name, "b", v1alpha1.PhaseSucceeded, base.Add(time.Second))
	writeFinished(t, ctx, c, rb.Name, "c", v1alpha1.PhaseFailed, base.Add(2*time.Second))
	writeFinished(t, ctx, c, rb.Name, "d", v1alpha1.PhaseFailed, base.Add(3*time.Second))
	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	var current v1alpha1.Runbook
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, &current); err != nil {
		t.Fatal(err)
	}
	if pausedConditionTrue(&current) {
		t.Fatal("a success between failures should prevent pausing")
	}
}

func TestPauseBeforeConditionAndUpgrade(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}

	rb := sampleRunbook(unique("early-pause"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.PauseAfterFailures = ptrInt32(3)
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	recorder := record.NewFakeRecorder(10)
	runbooks := &RunbookReconciler{Client: c, APIReader: c, Recorder: recorder}
	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	now := metav1.Now()
	for i, name := range []string{"f1", "f2", "f3"} {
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
	fourth := sampleExecution(unique("fourth-early"), rb.Name, defaultParams())
	if err := c.Create(ctx, fourth); err != nil {
		t.Fatal(err)
	}
	if _, err := (&ExecutionReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(fourth)); err != nil {
		t.Fatal(err)
	}
	var current v1alpha1.RunbookExecution
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: fourth.Name}, &current); err != nil {
		t.Fatal(err)
	}
	if current.Status.Reason != "RunbookPaused" {
		t.Fatalf("reason = %s", current.Status.Reason)
	}

	upgrade := sampleRunbook(unique("upgrade"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	upgrade.Spec.Policy.PauseAfterFailures = ptrInt32(3)
	if err := c.Create(ctx, upgrade); err != nil {
		t.Fatal(err)
	}
	old := metav1.NewTime(time.Now().Add(-time.Hour))
	for _, name := range []string{"o1", "o2", "o3"} {
		exec := sampleExecution(unique(name), upgrade.Name, defaultParams())
		if err := c.Create(ctx, exec); err != nil {
			t.Fatal(err)
		}
		exec.Status.Phase = v1alpha1.PhaseFailed
		exec.Status.FinishedAt = &old
		if err := c.Status().Update(ctx, exec); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runbooks.Reconcile(ctx, requestFor(upgrade)); err != nil {
		t.Fatal(err)
	}
	var upgraded v1alpha1.Runbook
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: upgrade.Name}, &upgraded); err != nil {
		t.Fatal(err)
	}
	if pausedConditionTrue(&upgraded) {
		t.Fatal("upgrade should not pause from old failures")
	}
	if upgraded.Status.FailuresCountedSince == nil {
		t.Fatal("failuresCountedSince should be set")
	}
}

func TestResumeEventsAndPreparingAccessPause(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}
	rb, exec, reconciler := holdPreparing(t, ctx, c, "pause-prep")
	recorder := record.NewFakeRecorder(10)
	runbooks := &RunbookReconciler{Client: c, APIReader: c, Recorder: recorder}

	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
		t.Fatal(err)
	}
	rb.Spec.Policy.PauseAfterFailures = ptrInt32(3)
	if err := c.Update(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)

	now := metav1.Now()
	for i, name := range []string{"p1", "p2", "p3"} {
		finished := metav1.NewTime(now.Add(time.Duration(i) * time.Second))
		failed := sampleExecution(unique(name), rb.Name, defaultParams())
		if err := c.Create(ctx, failed); err != nil {
			t.Fatal(err)
		}
		failed.Status.Phase = v1alpha1.PhaseFailed
		failed.Status.FinishedAt = &finished
		if err := c.Status().Update(ctx, failed); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
		t.Fatal(err)
	}
	var current v1alpha1.RunbookExecution
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
		t.Fatal(err)
	}
	if current.Status.Reason != "RunbookPaused" {
		t.Fatalf("reason = %s", current.Status.Reason)
	}
	assertNothingHeld(t, ctx, c, &current)
	drainEvents(recorder)

	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
		t.Fatal(err)
	}
	rb.Spec.Description = "resume"
	if err := c.Update(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-recorder.Events:
		if event == "" {
			t.Fatal("empty event")
		}
	default:
		t.Fatal("expected a Resumed event")
	}

	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
		t.Fatal(err)
	}
	rb.Spec.Description = "resume again while not paused"
	if err := c.Update(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := runbooks.Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recorder.Events:
		t.Fatal("did not expect a Resumed event when the runbook was not paused")
	default:
	}
}

func TestStartingContinuesWhenPaused(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("start-pause"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.PauseAfterFailures = ptrInt32(3)
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)
	waitFailureWindow(t, ctx, rb.Name)

	exec := sampleExecution(unique("starting"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "starting"})
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	failRun(t, ctx, rb.Name, "s1")
	failRun(t, ctx, rb.Name, "s2")
	failRun(t, ctx, rb.Name, "s3")
	waitPaused(t, ctx, rb.Name, true)
	finishPod(t, ctx, exec, job.Name, 0, "ok")
	waitPhase(t, ctx, exec.Name, v1alpha1.PhaseSucceeded)
}

func completeRunbookJobs(t *testing.T, ctx context.Context, runbook string, exit int32) {
	t.Helper()
	var list v1alpha1.RunbookExecutionList
	if err := testClient.List(ctx, &list, client.InNamespace(NamespaceRunbooks)); err != nil {
		t.Fatal(err)
	}
	for i := range list.Items {
		exec := &list.Items[i]
		if exec.Spec.RunbookRef != runbook || exec.Status.JobName == "" || isFinalPhase(exec.Status.Phase) {
			continue
		}
		var pod corev1.Pod
		err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Status.JobName}, &pod)
		if apierrors.IsNotFound(err) {
			finishPod(t, ctx, exec, exec.Status.JobName, exit, "ok")
		}
	}
}

func failRun(t *testing.T, ctx context.Context, runbook, target string) {
	t.Helper()
	exec := sampleExecution(unique("fail-"+target), runbook, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": v1alpha1.ParamValue(target)})
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	finishPod(t, ctx, exec, job.Name, 1, "no")
	waitPhase(t, ctx, exec.Name, v1alpha1.PhaseFailed)
}

func rejectRun(t *testing.T, ctx context.Context, runbook string) {
	t.Helper()
	exec := sampleExecution(unique("reject"), runbook, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_OTHER": "x"})
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, ctx, exec.Name, v1alpha1.PhaseRejected)
}

func writeFinished(t *testing.T, ctx context.Context, c client.Client, runbook, target, phase string, finished time.Time) {
	t.Helper()
	exec := sampleExecution(unique(target), runbook, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": v1alpha1.ParamValue(target)})
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	at := metav1.NewTime(finished)
	exec.Status.Phase = phase
	exec.Status.FinishedAt = &at
	if err := c.Status().Update(ctx, exec); err != nil {
		t.Fatal(err)
	}
}

func waitFailureWindow(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	waitFor(t, 5*time.Second, func() bool {
		var rb v1alpha1.Runbook
		if err := testReader.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &rb); err != nil {
			return false
		}
		return rb.Status.FailuresCountedSince != nil && time.Now().After(rb.Status.FailuresCountedSince.Add(time.Second))
	})
}

func drainEvents(recorder *record.FakeRecorder) {
	for {
		select {
		case <-recorder.Events:
		default:
			return
		}
	}
}

func waitPaused(t *testing.T, ctx context.Context, name string, paused bool) {
	t.Helper()
	waitFor(t, 15*time.Second, func() bool {
		var rb v1alpha1.Runbook
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &rb); err != nil {
			return false
		}
		return pausedConditionTrue(&rb) == paused
	})
}

func waitResumeEvent(t *testing.T, ctx context.Context, runbook string) {
	t.Helper()
	waitFor(t, 15*time.Second, func() bool {
		var events corev1.EventList
		if err := testClient.List(ctx, &events, client.InNamespace(NamespaceRunbooks)); err != nil {
			return false
		}
		for _, event := range events.Items {
			if event.InvolvedObject.Name == runbook && event.Reason == "Resumed" {
				return true
			}
		}
		return false
	})
}

func rulesActive(exec *v1alpha1.RunbookExecution) bool {
	return executionActive(exec)
}

func startIsolatedClient(t *testing.T) (client.Client, func()) {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{"../../config/crd/bases"},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: NewScheme()})
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureTestNamespaces(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return c, func() { _ = env.Stop() }
}

func holdPreparing(t *testing.T, ctx context.Context, c client.Client, prefix string) (*v1alpha1.Runbook, *v1alpha1.RunbookExecution, *ExecutionReconciler) {
	t.Helper()
	rb := sampleRunbook(unique(prefix), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution(unique("ex-"+prefix), rb.Name, map[string]v1alpha1.ParamValue{
		"RB_NAMESPACE": "default",
		"RB_NAME":      v1alpha1.ParamValue(prefix),
	})
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reconciler := &ExecutionReconciler{Client: denySARClient{Client: c}, APIReader: c, AccessTimeout: 30 * time.Second}
	waitPreparing(t, ctx, c, reconciler, exec)
	return rb, exec, reconciler
}

func waitPreparing(t *testing.T, ctx context.Context, c client.Client, reconciler *ExecutionReconciler, exec *v1alpha1.RunbookExecution) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Reason == reasonPreparingAccess {
			var sa corev1.ServiceAccount
			if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: objectName(string(current.UID))}, &sa); err == nil {
				*exec = current
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("timed out waiting for PreparingAccess")
}

func assertAccessHeld(t *testing.T, ctx context.Context, c client.Client, exec *v1alpha1.RunbookExecution) {
	t.Helper()
	name := objectName(string(exec.UID))
	var sa corev1.ServiceAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &sa); err != nil {
		t.Fatalf("service account missing: %v", err)
	}
	var binding rbacv1.RoleBinding
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &binding); err != nil {
		t.Fatalf("RoleBinding missing: %v", err)
	}
}

func assertNothingHeld(t *testing.T, ctx context.Context, c client.Client, exec *v1alpha1.RunbookExecution) {
	t.Helper()
	name := objectName(string(exec.UID))
	var sa corev1.ServiceAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &sa); !apierrors.IsNotFound(err) {
		t.Fatalf("service account leftover: %v", err)
	}
	var binding rbacv1.RoleBinding
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &binding); !apierrors.IsNotFound(err) {
		t.Fatalf("RoleBinding leftover: %v", err)
	}
	var cm corev1.ConfigMap
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &cm); !apierrors.IsNotFound(err) {
		t.Fatalf("ConfigMap leftover: %v", err)
	}
	var leases coordinationv1.LeaseList
	if err := c.List(ctx, &leases, client.InNamespace(NamespaceRunbooks)); err != nil {
		t.Fatal(err)
	}
	for _, lease := range leases.Items {
		if lease.Spec.HolderIdentity != nil && *lease.Spec.HolderIdentity == string(exec.UID) {
			t.Fatalf("lock leftover: %s", lease.Name)
		}
	}
}

func requestFor(obj client.Object) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()}}
}
