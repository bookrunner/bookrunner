package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestRunbookReadyReasons(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)

	t.Run("ready", func(t *testing.T) {
		rb := sampleRunbook(unique("ready"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
		createRunbook(t, ctx, rb)
		waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)
	})
	t.Run("invalid pattern", func(t *testing.T) {
		rb := sampleRunbook(unique("pattern"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
		rb.Spec.Params[0].Pattern = "("
		createRunbook(t, ctx, rb)
		waitReady(t, ctx, rb.Name, metav1.ConditionFalse, reasonInvalidPattern)
	})
	t.Run("unknown placeholder", func(t *testing.T) {
		rb := sampleRunbook(unique("placeholder"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
		rb.Spec.Target.Name = "$(RB_MISSING)"
		createRunbook(t, ctx, rb)
		waitReady(t, ctx, rb.Name, metav1.ConditionFalse, reasonUnknownPlaceholder)
	})
	t.Run("cluster role missing", func(t *testing.T) {
		rb := sampleRunbook(unique("norole"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
		rb.Spec.Job.ClusterRoleName = "rb-missing"
		createRunbook(t, ctx, rb)
		waitReady(t, ctx, rb.Name, metav1.ConditionFalse, reasonClusterRoleNotFound)
	})
	t.Run("cluster role not allowed", func(t *testing.T) {
		role := &rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: unique("rb-bad")},
			Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"*"}, Resources: []string{"pods"}, Verbs: []string{"get"}}},
		}
		if err := testClient.Create(ctx, role); err != nil {
			t.Fatal(err)
		}
		rb := sampleRunbook(unique("badrole"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
		rb.Spec.Job.ClusterRoleName = role.Name
		createRunbook(t, ctx, rb)
		waitReady(t, ctx, rb.Name, metav1.ConditionFalse, reasonClusterRoleNotAllowed)
	})
	t.Run("retention too short", func(t *testing.T) {
		rb := sampleRunbook(unique("retain"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
		rb.Spec.Policy.Limit.Window = "200h"
		createRunbook(t, ctx, rb)
		waitReady(t, ctx, rb.Name, metav1.ConditionFalse, reasonRetentionTooShort)
	})
}

func TestExecutionResults(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)

	cases := []struct {
		name    string
		exit    int32
		phase   string
		reason  string
		mode    string
		wantDry string
	}{
		{name: "success", exit: 0, phase: v1alpha1.PhaseSucceeded, reason: reasonCompleted, mode: v1alpha1.ModeDryRun, wantDry: "true"},
		{name: "nothing", exit: 10, phase: v1alpha1.PhaseSkipped, reason: reasonNothingToDo, mode: v1alpha1.ModeAuto, wantDry: "false"},
		{name: "failure", exit: 1, phase: v1alpha1.PhaseFailed, reason: reasonScriptFailed, mode: v1alpha1.ModeAuto, wantDry: "false"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			rb := sampleRunbook(unique("rb-"+tt.name), tt.mode, "echo RB_DRY_RUN")
			createRunbook(t, ctx, rb)
			waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

			exec := sampleExecution(unique("ex-"+tt.name), rb.Name, defaultParams())
			if err := testClient.Create(ctx, exec); err != nil {
				t.Fatal(err)
			}
			job := waitJob(t, ctx, exec.Name)
			if envMapFromCore(job.Spec.Template.Spec.Containers[0].Env)["RB_DRY_RUN"] != tt.wantDry {
				t.Fatalf("RB_DRY_RUN = %q, want %s", envMapFromCore(job.Spec.Template.Spec.Containers[0].Env)["RB_DRY_RUN"], tt.wantDry)
			}
			finishPod(t, ctx, exec, job.Name, tt.exit, tt.name+" done")
			got := waitPhase(t, ctx, exec.Name, tt.phase)
			if got.Status.Reason != tt.reason {
				t.Fatalf("reason = %s, want %s", got.Status.Reason, tt.reason)
			}
			if got.Status.ExitCode == nil || *got.Status.ExitCode != tt.exit {
				t.Fatalf("exitCode = %v", got.Status.ExitCode)
			}
			if got.Status.Message != tt.name+" done" {
				t.Fatalf("message = %q", got.Status.Message)
			}
			if got.Status.StartedAt == nil {
				t.Fatal("startedAt should be set")
			}
			if got.Status.Resolved == nil || got.Status.Resolved.Mode != tt.mode {
				t.Fatalf("resolved = %+v", got.Status.Resolved)
			}
		})
	}
}

func TestRunbookChangeWhileWaitingIsRecorded(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("change"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN first")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
		t.Fatal(err)
	}
	rb.Spec.Job.Script = "echo RB_DRY_RUN second"
	if err := testClient.Update(ctx, rb); err != nil {
		t.Fatal(err)
	}

	exec := sampleExecution(unique("ex-change"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	var cm corev1.ConfigMap
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: job.Name}, &cm); err != nil {
		t.Fatal(err)
	}
	if cm.Data[scriptKey] != "echo RB_DRY_RUN second" {
		t.Fatalf("script = %q", cm.Data[scriptKey])
	}
	finishPod(t, ctx, exec, job.Name, 0, "ok")
	got := waitPhase(t, ctx, exec.Name, v1alpha1.PhaseSucceeded)
	if got.Status.Resolved == nil || got.Status.Resolved.RunbookGeneration != rb.Generation {
		t.Fatalf("resolved generation = %+v, want %d", got.Status.Resolved, rb.Generation)
	}
}

func TestImagePullFailureLeavesStartedAtEmpty(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("pull"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	exec := sampleExecution(unique("ex-pull"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	createPullPod(t, ctx, exec, job.Name)
	waitFor(t, 10*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			return false
		}
		return current.Annotations[annotationImagePull] == "true"
	})
	markDeadline(t, ctx, job.Name)
	stopPod(t, ctx, job.Name)
	got := waitPhase(t, ctx, exec.Name, v1alpha1.PhaseFailed)
	if got.Status.Reason != reasonImagePullFailed {
		t.Fatalf("reason = %s", got.Status.Reason)
	}
	if got.Status.StartedAt != nil {
		t.Fatal("startedAt should stay empty")
	}
}

func TestJobBackoffFailureReleasesLock(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("backoff"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	exec := sampleExecution(unique("ex-backoff"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "backoff"})
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	createRunningPod(t, ctx, exec, job.Name)
	waitFor(t, 10*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			return false
		}
		return current.Status.StartedAt != nil
	})
	if err := testClient.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job.Name, Namespace: NamespaceRunbooks}}); err != nil {
		t.Fatal(err)
	}
	markJobFailed(t, ctx, job.Name, "BackoffLimitExceeded")
	got := waitPhase(t, ctx, exec.Name, v1alpha1.PhaseFailed)
	if got.Status.Reason != reasonScriptFailed {
		t.Fatalf("reason = %s", got.Status.Reason)
	}
	waitGone(t, ctx, exec)

	next := sampleExecution(unique("ex-backoff-next"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "backoff"})
	if err := testClient.Create(ctx, next); err != nil {
		t.Fatal(err)
	}
	nextJob := waitJob(t, ctx, next.Name)
	finishPod(t, ctx, next, nextJob.Name, 0, "ok")
	waitPhase(t, ctx, next.Name, v1alpha1.PhaseSucceeded)
}

func TestTimeoutAfterStart(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("timeout"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	exec := sampleExecution(unique("ex-timeout"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	createRunningPod(t, ctx, exec, job.Name)
	waitFor(t, 10*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			return false
		}
		return current.Status.StartedAt != nil
	})
	markDeadline(t, ctx, job.Name)
	stopPod(t, ctx, job.Name)
	got := waitPhase(t, ctx, exec.Name, v1alpha1.PhaseFailed)
	if got.Status.Reason != reasonTimeout {
		t.Fatalf("reason = %s", got.Status.Reason)
	}
}

func TestRejectedInvalidParamsAndProtectedNamespace(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("reject"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	bad := sampleExecution(unique("ex-params"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_OTHER": "x"})
	if err := testClient.Create(ctx, bad); err != nil {
		t.Fatal(err)
	}
	got := waitPhase(t, ctx, bad.Name, v1alpha1.PhaseRejected)
	if got.Status.Reason != "InvalidParams" {
		t.Fatalf("reason = %s", got.Status.Reason)
	}

	protected := sampleExecution(unique("ex-scope"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "kube-system"})
	if err := testClient.Create(ctx, protected); err != nil {
		t.Fatal(err)
	}
	got = waitPhase(t, ctx, protected.Name, v1alpha1.PhaseRejected)
	if got.Status.Reason != "OutOfScope" {
		t.Fatalf("reason = %s", got.Status.Reason)
	}
}

func TestTransientJobCreateErrorRetries(t *testing.T) {
	ctx := context.Background()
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
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}
	rb := sampleRunbook("jobretry", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution("ex-jobretry", rb.Name, defaultParams())
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	flaky := &flakyJobClient{Client: c}
	reconciler := &ExecutionReconciler{Client: flaky, APIReader: c, AccessTimeout: 5 * time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}})
		if err != nil && !flaky.failed {
			t.Fatal(err)
		}
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Phase == v1alpha1.PhaseFailed {
			t.Fatalf("transient create error ended the run: %s", current.Status.Reason)
		}
		if current.Status.JobName != "" {
			var job batchv1.Job
			if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: current.Status.JobName}, &job); err == nil {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("job was not created after a transient error")
}

func TestTransientClusterRoleReadRetries(t *testing.T) {
	ctx := context.Background()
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
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}
	rb := sampleRunbook("roleretry", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution("ex-roleretry", rb.Name, defaultParams())
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reader := &flakyRoleReader{Reader: c}
	reconciler := &ExecutionReconciler{Client: c, APIReader: reader, AccessTimeout: 5 * time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}})
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Phase == v1alpha1.PhaseRejected {
			t.Fatalf("transient ClusterRole read rejected the run: %s", current.Status.Message)
		}
		if current.Status.JobName != "" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("execution did not continue after a transient ClusterRole read")
}

func TestJobCreationFailed(t *testing.T) {
	ctx := context.Background()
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
	if err := c.Create(ctx, sampleRole()); err != nil {
		t.Fatal(err)
	}
	rb := sampleRunbook("jobfail", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}

	exec := sampleExecution("ex-jobfail", rb.Name, defaultParams())
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reconciler := &ExecutionReconciler{Client: failJobClient{Client: c}, APIReader: c, AccessTimeout: 5 * time.Second}
	for i := 0; i < 10; i++ {
		if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
			t.Fatal(err)
		}
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Phase == v1alpha1.PhaseFailed {
			break
		}
	}
	var got v1alpha1.RunbookExecution
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != v1alpha1.PhaseFailed || got.Status.Reason != reasonJobCreationFailed {
		t.Fatalf("got %s/%s: %s", got.Status.Phase, got.Status.Reason, got.Status.Message)
	}
	if got.Status.StartedAt != nil {
		t.Fatal("startedAt should stay empty")
	}
}

type failJobClient struct {
	client.Client
}

func (c failJobClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if _, ok := obj.(*batchv1.Job); ok {
		return apierrors.NewForbidden(batchv1.Resource("jobs"), obj.GetName(), fmt.Errorf("refused"))
	}
	return c.Client.Create(ctx, obj, opts...)
}

type flakyJobClient struct {
	client.Client
	failed bool
}

func (c *flakyJobClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if _, ok := obj.(*batchv1.Job); ok && !c.failed {
		c.failed = true
		return apierrors.NewTimeoutError("temporary", 1)
	}
	return c.Client.Create(ctx, obj, opts...)
}

type flakyRoleReader struct {
	client.Reader
	failed bool
}

func (r *flakyRoleReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*rbacv1.ClusterRole); ok && !r.failed {
		r.failed = true
		return apierrors.NewTimeoutError("temporary", 1)
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func ensureRole(t *testing.T, ctx context.Context) {
	t.Helper()
	role := sampleRole()
	if err := testClient.Create(ctx, role); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func createRunbook(t *testing.T, ctx context.Context, rb *v1alpha1.Runbook) {
	t.Helper()
	if err := testClient.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
}

func waitReady(t *testing.T, ctx context.Context, name string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	waitFor(t, 15*time.Second, func() bool {
		var rb v1alpha1.Runbook
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &rb); err != nil {
			return false
		}
		cond := meta.FindStatusCondition(rb.Status.Conditions, readyCondition)
		return cond != nil && cond.Status == status && cond.Reason == reason && cond.ObservedGeneration == rb.Generation
	})
}

func waitJob(t *testing.T, ctx context.Context, execName string) *batchv1.Job {
	t.Helper()
	var job batchv1.Job
	waitFor(t, 15*time.Second, func() bool {
		var exec v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: execName}, &exec); err != nil {
			return false
		}
		if exec.Status.JobName == "" {
			return false
		}
		return testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Status.JobName}, &job) == nil
	})
	return &job
}

func waitPhase(t *testing.T, ctx context.Context, name, phase string) *v1alpha1.RunbookExecution {
	t.Helper()
	var exec v1alpha1.RunbookExecution
	waitFor(t, 15*time.Second, func() bool {
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &exec); err != nil {
			return false
		}
		return exec.Status.Phase == phase
	})
	return &exec
}

func finishPod(t *testing.T, ctx context.Context, exec *v1alpha1.RunbookExecution, jobName string, exit int32, message string) {
	t.Helper()
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	pod := jobPod(exec, jobName)
	if err := testClient.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	updatePodStatus(t, ctx, jobName, func(pod *corev1.Pod) {
		pod.Status.Phase = corev1.PodSucceeded
		if exit != 0 {
			pod.Status.Phase = corev1.PodFailed
		}
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:    containerName,
			Image:   "example:dev",
			ImageID: "test-image-id",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode:   exit,
				Message:    message,
				StartedAt:  now,
				FinishedAt: now,
			}},
		}}
	})
}

func createPullPod(t *testing.T, ctx context.Context, exec *v1alpha1.RunbookExecution, jobName string) {
	t.Helper()
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	pod := jobPod(exec, jobName)
	if err := testClient.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	updatePodStatus(t, ctx, jobName, func(pod *corev1.Pod) {
		pod.Status.Phase = corev1.PodPending
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  containerName,
			Image: "example:dev",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
		}}
	})
}

func createRunningPod(t *testing.T, ctx context.Context, exec *v1alpha1.RunbookExecution, jobName string) {
	t.Helper()
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	pod := jobPod(exec, jobName)
	if err := testClient.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	updatePodStatus(t, ctx, jobName, func(pod *corev1.Pod) {
		pod.Status.Phase = corev1.PodRunning
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name:  containerName,
			Image: "example:dev",
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
		}}
	})
}

func markJobFailed(t *testing.T, ctx context.Context, jobName, reason string) {
	t.Helper()
	var job batchv1.Job
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: jobName}, &job); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	job.Status.StartTime = &now
	job.Status.Conditions = []batchv1.JobCondition{
		{
			Type:   batchv1.JobFailureTarget,
			Status: corev1.ConditionTrue,
			Reason: reason,
		},
		{
			Type:   batchv1.JobFailed,
			Status: corev1.ConditionTrue,
			Reason: reason,
		},
	}
	if err := testClient.Status().Update(ctx, &job); err != nil {
		t.Fatal(err)
	}
}

func markDeadline(t *testing.T, ctx context.Context, jobName string) {
	t.Helper()
	var job batchv1.Job
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: jobName}, &job); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	job.Status.StartTime = &now
	job.Status.Conditions = []batchv1.JobCondition{
		{
			Type:   batchv1.JobFailureTarget,
			Status: corev1.ConditionTrue,
			Reason: "DeadlineExceeded",
		},
		{
			Type:   batchv1.JobFailed,
			Status: corev1.ConditionTrue,
			Reason: "DeadlineExceeded",
		},
	}
	if err := testClient.Status().Update(ctx, &job); err != nil {
		t.Fatal(err)
	}
}

func stopPod(t *testing.T, ctx context.Context, jobName string) {
	t.Helper()
	updatePodStatus(t, ctx, jobName, func(pod *corev1.Pod) {
		pod.Status.Phase = corev1.PodFailed
	})
}

func updatePodStatus(t *testing.T, ctx context.Context, name string, mutate func(*corev1.Pod)) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var pod corev1.Pod
		if err := testReader.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &pod); err != nil {
			return err
		}
		mutate(&pod)
		return testClient.Status().Update(ctx, &pod)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func jobPod(exec *v1alpha1.RunbookExecution, jobName string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: NamespaceRunbooks,
			Labels: map[string]string{
				"job-name":                     jobName,
				"batch.kubernetes.io/job-name": jobName,
				labelExecution:                 exec.Name,
				labelRunbook:                   exec.Spec.RunbookRef,
				labelManagedBy:                 managedByValue,
			},
		},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers:    []corev1.Container{{Name: containerName, Image: "example:dev"}},
		},
	}
}

func unique(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}
