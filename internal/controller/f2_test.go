package controller

import (
	"context"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestAlertResolvedCancelsBeforeJobName(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}

	t.Run("waiting", func(t *testing.T) {
		rb, exec, reconciler := readyTracked(t, ctx, c, "wait-clear")
		_ = rb
		annotateResolved(t, ctx, c, exec, time.Now().UTC().Format(time.RFC3339Nano))
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		got := getExec(t, ctx, c, exec.Name)
		if got.Status.Phase != v1alpha1.PhaseExpired || got.Status.Reason != "AlertResolved" {
			t.Fatalf("got %s/%s", got.Status.Phase, got.Status.Reason)
		}
		if got.Status.JobName != "" {
			t.Fatal("cancelled run created a Job")
		}
	})

	t.Run("preparing access", func(t *testing.T) {
		rb, exec, reconciler := holdPreparingTracked(t, ctx, c, "prep-clear")
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
			t.Fatal(err)
		}
		rb.Spec.Description = "changed"
		if err := c.Update(ctx, rb); err != nil {
			t.Fatal(err)
		}
		annotateResolved(t, ctx, c, exec, time.Now().UTC().Format(time.RFC3339Nano))
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		got := getExec(t, ctx, c, exec.Name)
		if got.Status.Phase != v1alpha1.PhaseExpired || got.Status.Reason != "AlertResolved" {
			t.Fatalf("got %s/%s", got.Status.Phase, got.Status.Reason)
		}
		assertNothingHeld(t, ctx, c, got)
	})
}

func TestAlertResolvedDoesNotStopStartedRun(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("keep-running"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	exec := trackedExecution(unique("ex-keep"), rb.Name, "fp-keep")
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	annotateResolved(t, ctx, testClient, exec, time.Now().UTC().Format(time.RFC3339Nano))
	createPullPod(t, ctx, exec, job.Name)
	waitFor(t, 10*time.Second, func() bool {
		got := getExec(t, ctx, testClient, exec.Name)
		return got.Status.Phase == v1alpha1.PhaseRunning
	})
	got := getExec(t, ctx, testClient, exec.Name)
	if got.Status.Phase != v1alpha1.PhaseRunning {
		t.Fatalf("phase = %s", got.Status.Phase)
	}
	if err := testClient.Delete(ctx, got); err != nil {
		t.Fatal(err)
	}
	stopPod(t, ctx, job.Name)
	waitFor(t, 15*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current)
		return apierrors.IsNotFound(err)
	})
}

func TestOutcomeAfterAlertRun(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("outcome"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.ResolveWithin = "1s"
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	exec := trackedExecution(unique("ex-outcome"), rb.Name, "fp-outcome")
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	createRunningPod(t, ctx, exec, job.Name)
	waitFor(t, 10*time.Second, func() bool {
		got := getExec(t, ctx, testClient, exec.Name)
		return got.Status.StartedAt != nil && time.Now().After(got.Status.StartedAt.Add(time.Second))
	})
	succeedRunningPod(t, ctx, job.Name)
	got := waitPhase(t, ctx, exec.Name, v1alpha1.PhaseSucceeded)
	if got.Status.Resolved == nil || got.Status.Resolved.ResolveWithin != "1s" {
		t.Fatalf("resolveWithin = %+v", got.Status.Resolved)
	}
	if !got.Status.FinishedAt.After(got.Status.StartedAt.Time) {
		t.Fatal("finishedAt must be after startedAt for a Resolved outcome")
	}
	cleared := got.Status.FinishedAt.UTC().Format(time.RFC3339Nano)
	annotateResolved(t, ctx, testClient, got, cleared)
	waitFor(t, 15*time.Second, func() bool {
		current := getExec(t, ctx, testClient, exec.Name)
		return current.Status.Outcome != nil
	})
	current := getExec(t, ctx, testClient, exec.Name)
	if current.Status.Outcome.Result != v1alpha1.OutcomeResolved {
		t.Fatalf("outcome = %+v", current.Status.Outcome)
	}
	if current.Status.Phase != v1alpha1.PhaseSucceeded {
		t.Fatal("outcome must not change the phase")
	}

	manual := sampleExecution(unique("ex-manual-out"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, manual); err != nil {
		t.Fatal(err)
	}
	manualJob := waitJob(t, ctx, manual.Name)
	finishPod(t, ctx, manual, manualJob.Name, 0, "ok")
	waitPhase(t, ctx, manual.Name, v1alpha1.PhaseSucceeded)
	time.Sleep(2 * time.Second)
	manualGot := getExec(t, ctx, testClient, manual.Name)
	if manualGot.Status.Outcome != nil {
		t.Fatal("manual runs get no outcome")
	}
}

func TestOutcomeDecisionOnIsolatedExecution(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)

	rb := sampleRunbook(unique("decide"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2027, 1, 12, 3, 12, 0, 0, time.UTC)
	finished := started.Add(2 * time.Minute)
	exec := trackedExecution(unique("ex-decide"), rb.Name, "fp-decide")
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	startedAt := metav1.NewTime(started)
	finishedAt := metav1.NewTime(finished)
	exec.Status.Phase = v1alpha1.PhaseSucceeded
	exec.Status.StartedAt = &startedAt
	exec.Status.FinishedAt = &finishedAt
	exec.Status.Resolved = &v1alpha1.Resolved{
		RunbookGeneration: 1,
		Mode:              v1alpha1.ModeDryRun,
		Target:            v1alpha1.Target{Namespace: "default", Kind: "Deployment", Name: "demo"},
		Image:             "example:dev",
		ClusterRoleName:   "rb-sample",
		Timeout:           "1m",
		ScriptHash:        "sha256:411850fdec56a505dc6ace67889a7d04c83c9a1bab7f637286a6e000265277f1",
		ResolveWithin:     "15m",
	}
	if err := c.Status().Update(ctx, exec); err != nil {
		t.Fatal(err)
	}
	annotateResolved(t, ctx, c, exec, "2027-01-12T03:12:00.900Z")

	reconciler := &ExecutionReconciler{Client: c, APIReader: c, Now: func() time.Time { return finished.Add(time.Hour) }}
	if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
		t.Fatal(err)
	}
	got := getExec(t, ctx, c, exec.Name)
	if got.Status.Outcome == nil || got.Status.Outcome.Result != v1alpha1.OutcomeAlreadyResolved {
		t.Fatalf("outcome = %+v", got.Status.Outcome)
	}
	first := got.Status.Outcome.DecidedAt
	annotateResolved(t, ctx, c, got, "2027-01-12T03:20:00Z")
	if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
		t.Fatal(err)
	}
	again := getExec(t, ctx, c, exec.Name)
	if again.Status.Outcome.Result != v1alpha1.OutcomeAlreadyResolved || !again.Status.Outcome.DecidedAt.Equal(&first) {
		t.Fatalf("outcome changed: %+v", again.Status.Outcome)
	}
}

func TestResolveWithinRetention(t *testing.T) {
	ctx := context.Background()
	rb := sampleRunbook(unique("resolve-ret"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	rb.Spec.Policy.ResolveWithin = "200h"
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionFalse, reasonRetentionTooShort)
}

func readyTracked(t *testing.T, ctx context.Context, c client.Client, prefix string) (*v1alpha1.Runbook, *v1alpha1.RunbookExecution, *ExecutionReconciler) {
	t.Helper()
	rb := sampleRunbook(unique(prefix), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	exec := trackedExecution(unique("ex-"+prefix), rb.Name, "fp-"+prefix)
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	return rb, exec, &ExecutionReconciler{Client: c, APIReader: c, AccessTimeout: 5 * time.Second}
}

func holdPreparingTracked(t *testing.T, ctx context.Context, c client.Client, prefix string) (*v1alpha1.Runbook, *v1alpha1.RunbookExecution, *ExecutionReconciler) {
	t.Helper()
	rb := sampleRunbook(unique(prefix), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, requestFor(rb)); err != nil {
		t.Fatal(err)
	}
	exec := trackedExecution(unique("ex-"+prefix), rb.Name, "fp-"+prefix)
	exec.Spec.Params["RB_NAME"] = v1alpha1.ParamValue(prefix)
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reconciler := &ExecutionReconciler{Client: denySARClient{Client: c}, APIReader: c, AccessTimeout: 30 * time.Second}
	waitPreparing(t, ctx, c, reconciler, exec)
	return rb, exec, reconciler
}

func trackedExecution(name, runbook, fingerprint string) *v1alpha1.RunbookExecution {
	exec := sampleExecution(name, runbook, defaultParams())
	exec.Spec.Trigger.Source = "alertmanager"
	exec.Labels = map[string]string{v1alpha1.LabelAlertFingerprint: fingerprint}
	exec.Annotations = map[string]string{v1alpha1.AnnotationAlertStartsAt: time.Now().UTC().Format(time.RFC3339Nano)}
	return exec
}

func annotateResolved(t *testing.T, ctx context.Context, c client.Client, exec *v1alpha1.RunbookExecution, value string) {
	t.Helper()
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations[v1alpha1.AnnotationAlertResolvedAt] = value
	if err := c.Update(ctx, exec); err != nil {
		t.Fatal(err)
	}
}

func succeedRunningPod(t *testing.T, ctx context.Context, jobName string) {
	t.Helper()
	var pod corev1.Pod
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: jobName}, &pod); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	pod.Status.Phase = corev1.PodSucceeded
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:    containerName,
		Image:   "example:dev",
		ImageID: "test-image-id",
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			ExitCode:   0,
			Message:    "ok",
			StartedAt:  now,
			FinishedAt: now,
		}},
	}}
	if err := testClient.Status().Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
}

func getExec(t *testing.T, ctx context.Context, c client.Client, name string) *v1alpha1.RunbookExecution {
	t.Helper()
	var exec v1alpha1.RunbookExecution
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &exec); err != nil {
		t.Fatal(err)
	}
	return &exec
}

func TestAlertClearedJustBeforeJobName(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}

	t.Run("start", func(t *testing.T) {
		_, exec, _ := readyTracked(t, ctx, c, "race-start")
		assertClearedBeforeJobName(t, ctx, c, exec)
	})

	t.Run("preparing access", func(t *testing.T) {
		_, exec, _ := holdPreparingTracked(t, ctx, c, "race-prep")
		assertClearedBeforeJobName(t, ctx, c, exec)
	})
}

func assertClearedBeforeJobName(t *testing.T, ctx context.Context, c client.Client, exec *v1alpha1.RunbookExecution) {
	t.Helper()
	reader := &clearAfterAccessStarted{Reader: c, writer: c, name: exec.Name}
	reconciler := &ExecutionReconciler{Client: c, APIReader: reader, AccessTimeout: 5 * time.Second}
	if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
		t.Fatal(err)
	}
	got := getExec(t, ctx, c, exec.Name)
	if got.Status.JobName != "" {
		t.Fatal("a clear just before jobName created a Job")
	}
	if got.Annotations[v1alpha1.AnnotationAlertResolvedAt] == "" {
		t.Fatal("test did not write the resolved annotation in the race window")
	}
	if got.Status.Reason != reasonPreparingAccess {
		t.Fatalf("race reconcile left %s/%s", got.Status.Phase, got.Status.Reason)
	}

	plain := &ExecutionReconciler{Client: c, APIReader: c, AccessTimeout: 5 * time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := plain.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		got = getExec(t, ctx, c, exec.Name)
		if got.Status.Phase == v1alpha1.PhaseExpired && got.Status.Reason == "AlertResolved" {
			if got.Status.JobName != "" {
				t.Fatal("cancelled run created a Job")
			}
			assertNothingHeld(t, ctx, c, got)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("got %s/%s", got.Status.Phase, got.Status.Reason)
}

type clearAfterAccessStarted struct {
	client.Reader
	writer   client.Client
	name     string
	gets     int
	injected bool
}

func (c *clearAfterAccessStarted) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*v1alpha1.RunbookExecution); ok && key.Name == c.name {
		c.gets++
		if c.gets > 1 && !c.injected {
			var current v1alpha1.RunbookExecution
			if err := c.writer.Get(ctx, key, &current); err != nil {
				return err
			}
			if current.Annotations[annotationAccessStarted] != "" && current.Status.JobName == "" {
				current.Annotations[v1alpha1.AnnotationAlertResolvedAt] = time.Now().UTC().Format(time.RFC3339Nano)
				if err := c.writer.Update(ctx, &current); err != nil {
					return err
				}
				c.injected = true
			}
		}
	}
	return c.Reader.Get(ctx, key, obj, opts...)
}

func TestStartingContinuesWhenAlertClears(t *testing.T) {
	ctx := context.Background()
	c, stop := startIsolatedClient(t)
	t.Cleanup(stop)
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}
	_, exec, reconciler := readyTracked(t, ctx, c, "starting-clear")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
			t.Fatal(err)
		}
		got := getExec(t, ctx, c, exec.Name)
		if got.Status.JobName != "" {
			annotateResolved(t, ctx, c, got, time.Now().UTC().Format(time.RFC3339Nano))
			if _, err := reconciler.Reconcile(ctx, requestFor(exec)); err != nil {
				t.Fatal(err)
			}
			after := getExec(t, ctx, c, exec.Name)
			if after.Status.Phase == v1alpha1.PhaseExpired {
				t.Fatal("Starting must continue")
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("timed out waiting for jobName")
}
