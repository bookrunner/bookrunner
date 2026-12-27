package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	authzv1 "k8s.io/api/authorization/v1"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestTemporaryAccountIsBoundOnlyInTargetNamespace(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("access"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	exec := sampleExecution(unique("ex-access"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	sa := objectName(string(exec.UID))
	if job.Spec.Template.Spec.ServiceAccountName != sa {
		t.Fatalf("job service account = %s", job.Spec.Template.Spec.ServiceAccountName)
	}

	if !sarAllowed(t, ctx, sa, "default", "list", "pods") {
		t.Fatal("temporary account should list pods in the target namespace")
	}
	if sarAllowed(t, ctx, sa, "kube-system", "list", "pods") {
		t.Fatal("temporary account should not list pods in another namespace")
	}

	finishPod(t, ctx, exec, job.Name, 0, "ok")
	waitPhase(t, ctx, exec.Name, v1alpha1.PhaseSucceeded)
	waitFor(t, 10*time.Second, func() bool {
		var account corev1.ServiceAccount
		err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: sa}, &account)
		return apierrors.IsNotFound(err)
	})
	var binding rbacv1.RoleBinding
	if err := testReader.Get(ctx, types.NamespacedName{Namespace: "default", Name: sa}, &binding); !apierrors.IsNotFound(err) {
		t.Fatalf("RoleBinding leftover: %v", err)
	}
}

func TestSecondExecutionWaitsForLock(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("lock"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	first := sampleExecution(unique("ex-lock-a"), rb.Name, defaultParams())
	second := sampleExecution(unique("ex-lock-b"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, first.Name)
	if err := testClient.Create(ctx, second); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		var exec v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: second.Name}, &exec); err != nil {
			return false
		}
		return exec.Status.Reason == "WaitingForLock"
	})
	finishPod(t, ctx, first, job.Name, 0, "ok")
	waitPhase(t, ctx, first.Name, v1alpha1.PhaseSucceeded)
	secondJob := waitJob(t, ctx, second.Name)
	finishPod(t, ctx, second, secondJob.Name, 0, "ok")
	waitPhase(t, ctx, second.Name, v1alpha1.PhaseSucceeded)
}

func TestTwoNamespacesStayIsolated(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("iso"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	first := sampleExecution(unique("ex-iso-a"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "one"})
	second := sampleExecution(unique("ex-iso-b"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "other", "RB_NAME": "two"})
	if err := testClient.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := testClient.Create(ctx, second); err != nil {
		t.Fatal(err)
	}
	jobA := waitJob(t, ctx, first.Name)
	jobB := waitJob(t, ctx, second.Name)
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: first.Name}, first); err != nil {
		t.Fatal(err)
	}
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: second.Name}, second); err != nil {
		t.Fatal(err)
	}
	saA := objectName(string(first.UID))
	saB := objectName(string(second.UID))
	if !sarAllowed(t, ctx, saA, "default", "list", "pods") || sarAllowed(t, ctx, saA, "other", "list", "pods") {
		t.Fatal("first account should reach only default")
	}
	if !sarAllowed(t, ctx, saB, "other", "list", "pods") || sarAllowed(t, ctx, saB, "default", "list", "pods") {
		t.Fatal("second account should reach only other")
	}
	finishPod(t, ctx, first, jobA.Name, 0, "ok")
	finishPod(t, ctx, second, jobB.Name, 0, "ok")
	waitPhase(t, ctx, first.Name, v1alpha1.PhaseSucceeded)
	waitPhase(t, ctx, second.Name, v1alpha1.PhaseSucceeded)
}

func TestCleanupAfterFailureTimeoutAndDeletion(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("clean"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	failed := sampleExecution(unique("ex-clean-fail"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "fail"})
	if err := testClient.Create(ctx, failed); err != nil {
		t.Fatal(err)
	}
	failJob := waitJob(t, ctx, failed.Name)
	finishPod(t, ctx, failed, failJob.Name, 1, "no")
	waitPhase(t, ctx, failed.Name, v1alpha1.PhaseFailed)
	waitGone(t, ctx, failed)

	timed := sampleExecution(unique("ex-clean-time"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "time"})
	if err := testClient.Create(ctx, timed); err != nil {
		t.Fatal(err)
	}
	timeJob := waitJob(t, ctx, timed.Name)
	createRunningPod(t, ctx, timed, timeJob.Name)
	waitFor(t, 10*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: timed.Name}, &current); err != nil {
			return false
		}
		return current.Status.StartedAt != nil
	})
	markDeadline(t, ctx, timeJob.Name)
	stopPod(t, ctx, timeJob.Name)
	waitPhase(t, ctx, timed.Name, v1alpha1.PhaseFailed)
	waitGone(t, ctx, timed)

	deleted := sampleExecution(unique("ex-clean-del"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "del"})
	if err := testClient.Create(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	delJob := waitJob(t, ctx, deleted.Name)
	createRunningPod(t, ctx, deleted, delJob.Name)
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: deleted.Name}, deleted); err != nil {
		t.Fatal(err)
	}
	if err := testClient.Delete(ctx, deleted); err != nil {
		t.Fatal(err)
	}
	stopPod(t, ctx, delJob.Name)
	waitFor(t, 15*time.Second, func() bool {
		var current v1alpha1.RunbookExecution
		err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: deleted.Name}, &current)
		return apierrors.IsNotFound(err)
	})
	var job batchv1.Job
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: delJob.Name}, &job); !apierrors.IsNotFound(err) {
		t.Fatalf("deleted execution left Job: %v", err)
	}
}

func TestSimultaneousRequestsDoNotOverlap(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("many"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	var names []string
	for i := 0; i < 5; i++ {
		exec := sampleExecution(unique("ex-many"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "shared"})
		if err := testClient.Create(ctx, exec); err != nil {
			t.Fatal(err)
		}
		names = append(names, exec.Name)
	}

	finished := 0
	deadline := time.Now().Add(30 * time.Second)
	for finished < len(names) && time.Now().Before(deadline) {
		running := 0
		for _, name := range names {
			var exec v1alpha1.RunbookExecution
			if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &exec); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				t.Fatal(err)
			}
			if exec.Status.JobName != "" && !isFinalPhase(exec.Status.Phase) {
				running++
				var job batchv1.Job
				if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Status.JobName}, &job); err == nil {
					var pods corev1.PodList
					_ = testClient.List(ctx, &pods, client.InNamespace(NamespaceRunbooks), client.MatchingLabels{"job-name": job.Name})
					if len(pods.Items) == 0 {
						finishPod(t, ctx, &exec, job.Name, 0, "ok")
					}
				}
			}
		}
		if running > 1 {
			t.Fatalf("overlapping jobs: %d", running)
		}
		finished = 0
		for _, name := range names {
			var exec v1alpha1.RunbookExecution
			if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &exec); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				t.Fatal(err)
			}
			if exec.Status.Phase == v1alpha1.PhaseSucceeded {
				finished++
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if finished != len(names) {
		t.Fatalf("finished %d of %d", finished, len(names))
	}
}

func TestWaitingExpiresAndSuspendRejectsWaiters(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)

	expireRB := sampleRunbook(unique("expire"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	expireRB.Spec.Policy.StartWithin = "3s"
	createRunbook(t, ctx, expireRB)
	waitReady(t, ctx, expireRB.Name, metav1.ConditionTrue, reasonReady)
	holder := sampleExecution(unique("ex-hold"), expireRB.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "expire"})
	waiter := sampleExecution(unique("ex-wait"), expireRB.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "expire"})
	if err := testClient.Create(ctx, holder); err != nil {
		t.Fatal(err)
	}
	holdJob := waitJob(t, ctx, holder.Name)
	createRunningPod(t, ctx, holder, holdJob.Name)
	if err := testClient.Create(ctx, waiter); err != nil {
		t.Fatal(err)
	}
	got := waitPhase(t, ctx, waiter.Name, v1alpha1.PhaseExpired)
	if got.Status.Reason != "StartDeadlinePassed" {
		t.Fatalf("reason = %s", got.Status.Reason)
	}
	stopPod(t, ctx, holdJob.Name)
	finishExistingOrStop(t, ctx, holder, holdJob.Name)

	suspendRB := sampleRunbook(unique("suspend"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	createRunbook(t, ctx, suspendRB)
	waitReady(t, ctx, suspendRB.Name, metav1.ConditionTrue, reasonReady)
	first := sampleExecution(unique("ex-sus-a"), suspendRB.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "suspend"})
	second := sampleExecution(unique("ex-sus-b"), suspendRB.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "suspend"})
	if err := testClient.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	firstJob := waitJob(t, ctx, first.Name)
	if err := testClient.Create(ctx, second); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		var exec v1alpha1.RunbookExecution
		if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: second.Name}, &exec); err != nil {
			return false
		}
		return exec.Status.Reason == "WaitingForLock"
	})
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: suspendRB.Name}, suspendRB); err != nil {
		t.Fatal(err)
	}
	suspendRB.Spec.Suspended = true
	if err := testClient.Update(ctx, suspendRB); err != nil {
		t.Fatal(err)
	}
	finishPod(t, ctx, first, firstJob.Name, 0, "ok")
	waitPhase(t, ctx, first.Name, v1alpha1.PhaseSucceeded)
	got = waitPhase(t, ctx, second.Name, v1alpha1.PhaseRejected)
	if got.Status.Reason != "Suspended" {
		t.Fatalf("reason = %s", got.Status.Reason)
	}
}

func TestLimitCountsFinishedRun(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	rb := sampleRunbook(unique("limit"), v1alpha1.ModeAuto, "echo RB_DRY_RUN")
	rb.Spec.Policy.Limit.Count = 1
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)

	first := sampleExecution(unique("ex-limit-a"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "limit"})
	if err := testClient.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, first.Name)
	finishPod(t, ctx, first, job.Name, 0, "ok")
	waitPhase(t, ctx, first.Name, v1alpha1.PhaseSucceeded)

	second := sampleExecution(unique("ex-limit-b"), rb.Name, map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default", "RB_NAME": "limit"})
	if err := testClient.Create(ctx, second); err != nil {
		t.Fatal(err)
	}
	got := waitPhase(t, ctx, second.Name, v1alpha1.PhaseRejected)
	if got.Status.Reason != "LimitReached" {
		t.Fatalf("reason = %s", got.Status.Reason)
	}
}

func TestSuspendDuringPreparingAccessCleansUp(t *testing.T) {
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
	rb := sampleRunbook("suspend-access", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution("ex-suspend-access", rb.Name, defaultParams())
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reconciler := &ExecutionReconciler{Client: denySARClient{Client: c}, APIReader: c, AccessTimeout: 30 * time.Second}
	deadline := time.Now().Add(10 * time.Second)
	var current v1alpha1.RunbookExecution
	for time.Now().Before(deadline) {
		if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Reason == reasonPreparingAccess {
			var sa corev1.ServiceAccount
			if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: objectName(string(current.UID))}, &sa); err == nil {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if current.Status.Reason != reasonPreparingAccess {
		t.Fatalf("reason = %s", current.Status.Reason)
	}
	name := objectName(string(current.UID))
	var binding rbacv1.RoleBinding
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &binding); err != nil {
		t.Fatalf("RoleBinding should exist during PreparingAccess: %v", err)
	}

	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
		t.Fatal(err)
	}
	rb.Spec.Suspended = true
	if err := c.Update(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
		t.Fatal(err)
	}
	if current.Status.Phase != v1alpha1.PhaseRejected || current.Status.Reason != "Suspended" {
		t.Fatalf("got %s/%s", current.Status.Phase, current.Status.Reason)
	}
	var sa corev1.ServiceAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &sa); !apierrors.IsNotFound(err) {
		t.Fatalf("service account leftover: %v", err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &binding); !apierrors.IsNotFound(err) {
		t.Fatalf("RoleBinding leftover: %v", err)
	}
	var leases coordinationv1.LeaseList
	if err := c.List(ctx, &leases, client.InNamespace(NamespaceRunbooks)); err != nil {
		t.Fatal(err)
	}
	for _, lease := range leases.Items {
		if lease.Spec.HolderIdentity != nil && *lease.Spec.HolderIdentity == string(current.UID) {
			t.Fatalf("lock leftover: %s", lease.Name)
		}
	}
}

func TestRoleChangeDuringPreparationRebinds(t *testing.T) {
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
	other := sampleRole()
	other.Name = "rb-other"
	if err := c.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	rb := sampleRunbook("role-change", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution("ex-role-change", rb.Name, defaultParams())
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reconciler := &ExecutionReconciler{Client: denySARClient{Client: c}, APIReader: c, AccessTimeout: 30 * time.Second}
	var current v1alpha1.RunbookExecution
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		var binding rbacv1.RoleBinding
		if current.Status.Reason == reasonPreparingAccess && c.Get(ctx, types.NamespacedName{Namespace: "default", Name: objectName(string(current.UID))}, &binding) == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
		t.Fatal(err)
	}
	rb.Spec.Job.ClusterRoleName = "rb-other"
	if err := c.Update(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	ready := &ExecutionReconciler{Client: c, APIReader: c, AccessTimeout: 5 * time.Second}
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := ready.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.JobName != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if current.Status.Resolved == nil || current.Status.Resolved.ClusterRoleName != "rb-other" {
		t.Fatalf("resolved = %+v", current.Status.Resolved)
	}
	var binding rbacv1.RoleBinding
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: objectName(string(current.UID))}, &binding); err != nil {
		t.Fatal(err)
	}
	if binding.RoleRef.Name != "rb-other" {
		t.Fatalf("bound role = %s", binding.RoleRef.Name)
	}
}

func TestTargetChangeRelocks(t *testing.T) {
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
	rb := sampleRunbook("target-change", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution("ex-target-change", rb.Name, defaultParams())
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reconciler := &ExecutionReconciler{Client: denySARClient{Client: c}, APIReader: c, AccessTimeout: 30 * time.Second}
	var current v1alpha1.RunbookExecution
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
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
	oldLock := leaseName(v1alpha1.Target{Namespace: "default", Kind: "Deployment", Name: "demo"})
	var lease coordinationv1.Lease
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: oldLock}, &lease); err != nil {
		t.Fatalf("original lock missing: %v", err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}, rb); err != nil {
		t.Fatal(err)
	}
	next := "other"
	rb.Spec.Params[1].Default = &next
	if err := c.Update(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: oldLock}, &lease); !apierrors.IsNotFound(err) {
		t.Fatalf("old lock still held: %v", err)
	}
	ready := &ExecutionReconciler{Client: c, APIReader: c, AccessTimeout: 5 * time.Second}
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := ready.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Resolved != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if current.Status.Resolved == nil || current.Status.Resolved.Target.Name != "other" {
		t.Fatalf("resolved = %+v", current.Status.Resolved)
	}
	newLock := leaseName(v1alpha1.Target{Namespace: "default", Kind: "Deployment", Name: "other"})
	if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: newLock}, &lease); err != nil {
		t.Fatalf("new lock missing: %v", err)
	}
}

func TestResourceNamesRoleCanStart(t *testing.T) {
	ctx := context.Background()
	ensureRole(t, ctx)
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "rb-named"},
		Rules: []rbacv1.PolicyRule{{
			APIGroups:     []string{""},
			Resources:     []string{"pods"},
			ResourceNames: []string{"demo"},
			Verbs:         []string{"get"},
		}},
	}
	if err := testClient.Create(ctx, role); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	rb := sampleRunbook(unique("named"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	rb.Spec.Job.ClusterRoleName = role.Name
	createRunbook(t, ctx, rb)
	waitReady(t, ctx, rb.Name, metav1.ConditionTrue, reasonReady)
	exec := sampleExecution(unique("ex-named"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	job := waitJob(t, ctx, exec.Name)
	finishPod(t, ctx, exec, job.Name, 0, "ok")
	waitPhase(t, ctx, exec.Name, v1alpha1.PhaseSucceeded)
}

func TestAccessSetupFailedCreatesNoJob(t *testing.T) {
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
	rb := sampleRunbook("accessfail", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution("ex-accessfail", rb.Name, defaultParams())
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reconciler := &ExecutionReconciler{Client: failBindingClient{Client: c}, APIReader: c, AccessTimeout: 200 * time.Millisecond}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
			t.Fatal(err)
		}
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.Phase == v1alpha1.PhaseFailed {
			if current.Status.Reason != reasonAccessSetupFailed {
				t.Fatalf("reason = %s", current.Status.Reason)
			}
			var jobs batchv1.JobList
			if err := c.List(ctx, &jobs, client.InNamespace(NamespaceRunbooks)); err != nil {
				t.Fatal(err)
			}
			if len(jobs.Items) != 0 {
				t.Fatal("no Job should be created")
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("execution did not fail access setup")
}

func TestRestartDoesNotCreateSecondJob(t *testing.T) {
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
	rb := sampleRunbook("restart", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	if err := c.Create(ctx, rb); err != nil {
		t.Fatal(err)
	}
	if _, err := (&RunbookReconciler{Client: c, APIReader: c}).Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: rb.Name}}); err != nil {
		t.Fatal(err)
	}
	exec := sampleExecution("ex-restart", rb.Name, defaultParams())
	if err := c.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}
	reconciler := &ExecutionReconciler{Client: c, APIReader: c, AccessTimeout: 5 * time.Second}
	var jobName string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
			t.Fatal(err)
		}
		var current v1alpha1.RunbookExecution
		if err := c.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Status.JobName != "" {
			jobName = current.Status.JobName
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if jobName == "" {
		t.Fatal("job was not created")
	}
	restarted := &ExecutionReconciler{Client: c, APIReader: c, AccessTimeout: 5 * time.Second}
	for i := 0; i < 5; i++ {
		if _, err := restarted.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}}); err != nil {
			t.Fatal(err)
		}
	}
	var jobs batchv1.JobList
	if err := c.List(ctx, &jobs, client.InNamespace(NamespaceRunbooks)); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 1 || jobs.Items[0].Name != jobName {
		t.Fatalf("jobs = %#v", jobs.Items)
	}
}

func waitGone(t *testing.T, ctx context.Context, exec *v1alpha1.RunbookExecution) {
	t.Helper()
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	name := objectName(string(exec.UID))
	waitFor(t, 10*time.Second, func() bool {
		var sa corev1.ServiceAccount
		err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: name}, &sa)
		return apierrors.IsNotFound(err)
	})
	var binding rbacv1.RoleBinding
	if err := testReader.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &binding); !apierrors.IsNotFound(err) {
		t.Fatalf("RoleBinding leftover: %v", err)
	}
}

func finishExistingOrStop(t *testing.T, ctx context.Context, exec *v1alpha1.RunbookExecution, jobName string) {
	t.Helper()
	var pod corev1.Pod
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: jobName}, &pod); err != nil {
		finishPod(t, ctx, exec, jobName, 0, "ok")
		return
	}
	stopPod(t, ctx, jobName)
	markDeadline(t, ctx, jobName)
	waitPhase(t, ctx, exec.Name, v1alpha1.PhaseFailed)
}

type denySARClient struct {
	client.Client
}

func (c denySARClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if sar, ok := obj.(*authzv1.SubjectAccessReview); ok {
		sar.Status.Allowed = false
		return nil
	}
	return c.Client.Create(ctx, obj, opts...)
}

type failBindingClient struct {
	client.Client
}

func (c failBindingClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if _, ok := obj.(*rbacv1.RoleBinding); ok {
		return apierrors.NewForbidden(rbacv1.Resource("rolebindings"), obj.GetName(), fmt.Errorf("refused"))
	}
	return c.Client.Create(ctx, obj, opts...)
}

func sarAllowed(t *testing.T, ctx context.Context, sa, namespace, verb, resource string) bool {
	t.Helper()
	sar := &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User: "system:serviceaccount:" + NamespaceRunbooks + ":" + sa,
			ResourceAttributes: &authzv1.ResourceAttributes{
				Namespace: namespace,
				Verb:      verb,
				Resource:  resource,
			},
		},
	}
	if err := testClient.Create(ctx, sar); err != nil {
		t.Fatal(err)
	}
	return sar.Status.Allowed
}
