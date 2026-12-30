package controller

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/serializer/yaml"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestAdmissionPolicies(t *testing.T) {
	if testCfg == nil {
		t.Skip("envtest is not running")
	}
	ctx := context.Background()

	other := sampleRunbook("outside", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	other.Namespace = "default"
	if err := testClient.Create(ctx, other); err == nil {
		t.Fatal("Runbook outside runbooks should be refused")
	} else if !apierrors.IsInvalid(err) && !apierrors.IsForbidden(err) {
		t.Fatalf("unexpected error: %v", err)
	}

	ensureRole(t, ctx)
	rb := sampleRunbook(unique("admit"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)

	outsideExec := sampleExecution(unique("outside-ex"), rb.Name, defaultParams())
	outsideExec.Namespace = "default"
	if err := testClient.Create(ctx, outsideExec); err == nil {
		t.Fatal("RunbookExecution outside runbooks should be refused")
	}

	forged := sampleExecution(unique("forged"), rb.Name, defaultParams())
	forged.Spec.Trigger.RequestedBy = "someone-else"
	if err := testClient.Create(ctx, forged); err == nil {
		t.Fatal("forged requestedBy should be refused")
	}

	ok := sampleExecution(unique("ex-admit"), rb.Name, defaultParams())
	if err := testClient.Create(ctx, ok); err != nil {
		t.Fatalf("normal execution should be accepted: %v", err)
	}
	job := waitJob(t, ctx, ok.Name)
	finishPod(t, ctx, ok, job.Name, 0, "ok")
	waitPhase(t, ctx, ok.Name, v1alpha1.PhaseSucceeded)
}

func TestGuardedTriggerAdmission(t *testing.T) {
	if testCfg == nil {
		t.Skip("envtest is not running")
	}
	ctx := context.Background()
	ensureTriggerIdentity(t, ctx)
	triggerClient := impersonatingClient(t, "system:serviceaccount:bookrunner-system:bookrunner-trigger")

	ensureRole(t, ctx)
	rb := sampleRunbook(unique("trig-admit"), v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	createRunbook(t, ctx, rb)
	exec := trackedExecution(unique("ex-trig"), rb.Name, "b1946ac92492d234")
	if err := testClient.Create(ctx, exec); err != nil {
		t.Fatal(err)
	}

	if err := triggerClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations[v1alpha1.AnnotationAlertResolvedAt] = "2027-01-12T03:14:40.107Z"
	if err := triggerClient.Update(ctx, exec); err != nil {
		t.Fatalf("trigger should write alert-resolved-at once: %v", err)
	}

	if err := triggerClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	exec.Annotations[v1alpha1.AnnotationAlertResolvedAt] = "2027-01-12T03:15:00Z"
	if err := triggerClient.Update(ctx, exec); err == nil {
		t.Fatal("trigger must not change alert-resolved-at")
	}

	if err := triggerClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	exec.Annotations["other"] = "x"
	if err := triggerClient.Update(ctx, exec); err == nil {
		t.Fatal("trigger must not add other annotations")
	}

	if err := triggerClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	exec.Status.Phase = v1alpha1.PhaseSucceeded
	if err := triggerClient.Status().Update(ctx, exec); err == nil {
		t.Fatal("trigger must not write status")
	}

	ctrlClient := impersonatingClient(t, "system:serviceaccount:bookrunner-system:bookrunner-controller")
	if err := testClient.Get(ctx, types.NamespacedName{Namespace: NamespaceRunbooks, Name: exec.Name}, exec); err != nil {
		t.Fatal(err)
	}
	if exec.Annotations == nil {
		exec.Annotations = map[string]string{}
	}
	exec.Annotations["bookrunner.github.io/image-pull-error"] = "true"
	if err := ctrlClient.Update(ctx, exec); err != nil {
		t.Fatalf("controller updates must still be allowed: %v", err)
	}
}

func ensureTriggerIdentity(t *testing.T, ctx context.Context) {
	t.Helper()
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "bookrunner-trigger", Namespace: controllerNamespace}}
	if err := testClient.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "bookrunner-trigger", Namespace: NamespaceRunbooks},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{"bookrunner.github.io"},
			Resources: []string{"runbookexecutions"},
			Verbs:     []string{"create", "get", "list", "patch", "update"},
		}},
	}
	if err := testClient.Create(ctx, role); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bookrunner-trigger", Namespace: NamespaceRunbooks},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: role.Name},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      "bookrunner-trigger",
			Namespace: controllerNamespace,
		}},
	}
	if err := testClient.Create(ctx, binding); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	ctrlRole := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "bookrunner-controller-execution-test", Namespace: NamespaceRunbooks},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{"bookrunner.github.io"},
			Resources: []string{"runbookexecutions"},
			Verbs:     []string{"get", "update", "patch"},
		}},
	}
	if err := testClient.Create(ctx, ctrlRole); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	ctrlBind := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bookrunner-controller-execution-test", Namespace: NamespaceRunbooks},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: ctrlRole.Name},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      "bookrunner-controller",
			Namespace: controllerNamespace,
		}},
	}
	if err := testClient.Create(ctx, ctrlBind); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func TestGuardedControllerAdmission(t *testing.T) {
	if testCfg == nil {
		t.Skip("envtest is not running")
	}
	ctx := context.Background()
	ensureControllerIdentity(t, ctx)
	ctrlClient := impersonatingClient(t, "system:serviceaccount:bookrunner-system:bookrunner-controller")

	good := controllerBinding("rbx-good", "default", "rb-sample", "rbx-temp")
	if err := ctrlClient.Create(ctx, good); err != nil {
		t.Fatalf("controller should bind rb-* to a temporary account: %v", err)
	}

	if err := ctrlClient.Create(ctx, controllerBinding("rbx-bad-role", "default", "admin", "rbx-temp")); err == nil {
		t.Fatal("controller should not bind a role that is not rb-*")
	}
	if err := ctrlClient.Create(ctx, controllerBinding("rbx-bad-sa", "default", "rb-sample", "default")); err == nil {
		t.Fatal("controller should not bind a non-temporary account")
	}
	if err := ctrlClient.Create(ctx, controllerBinding("not-rbx", "default", "rb-sample", "rbx-temp")); err == nil {
		t.Fatal("controller should not create a binding whose name does not start with rbx-")
	}
	if err := ctrlClient.Create(ctx, controllerBinding("rbx-protected", "kube-system", "rb-sample", "rbx-temp")); err == nil {
		t.Fatal("controller should not bind in a protected namespace")
	}

	foreign := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "foreign-binding", Namespace: "default"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "rb-sample"},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "default", Namespace: "default"}},
	}
	if err := testClient.Create(ctx, foreign); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	if err := ctrlClient.Delete(ctx, foreign); err == nil {
		t.Fatal("controller should not delete a binding it did not create")
	}
	if err := ctrlClient.Delete(ctx, good); err != nil {
		t.Fatalf("controller should delete its own binding: %v", err)
	}
}

func applyAdmissionPolicies(ctx context.Context, c client.Client) error {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "admission", "policies.yaml"))
	if err != nil {
		return err
	}
	dec := yaml.NewDecodingSerializer(unstructured.UnstructuredJSONScheme)
	for _, doc := range splitYAML(string(raw)) {
		obj := &unstructured.Unstructured{}
		if _, _, err := dec.Decode([]byte(doc), nil, obj); err != nil {
			return err
		}
		if obj.GetName() == "" {
			continue
		}
		existing := obj.DeepCopy()
		err := c.Get(ctx, types.NamespacedName{Name: obj.GetName()}, existing)
		if apierrors.IsNotFound(err) {
			if err := c.Create(ctx, obj); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func ensureControllerIdentity(t *testing.T, ctx context.Context) {
	t.Helper()
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "bookrunner-controller", Namespace: controllerNamespace}}
	if err := testClient.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "bookrunner-controller-admission-test"},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{"rbac.authorization.k8s.io"},
				Resources: []string{"rolebindings"},
				Verbs:     []string{"get", "create", "delete"},
			},
			{
				APIGroups:     []string{"rbac.authorization.k8s.io"},
				Resources:     []string{"clusterroles"},
				ResourceNames: []string{"rb-sample", "admin"},
				Verbs:         []string{"bind"},
			},
		},
	}
	if err := testClient.Create(ctx, role); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	binding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bookrunner-controller-admission-test"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      "bookrunner-controller",
			Namespace: controllerNamespace,
		}},
	}
	if err := testClient.Create(ctx, binding); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func impersonatingClient(t *testing.T, username string) client.Client {
	t.Helper()
	cfg := rest.CopyConfig(testCfg)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: username}
	c, err := client.New(cfg, client.Options{Scheme: NewScheme()})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func controllerBinding(name, namespace, role, sa string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    map[string]string{labelManagedBy: managedByValue},
		},
		RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      sa,
			Namespace: NamespaceRunbooks,
		}},
	}
}

func splitYAML(raw string) []string {
	var docs []string
	current := ""
	for _, line := range splitLines(raw) {
		if line == "---" {
			if current != "" {
				docs = append(docs, current)
			}
			current = ""
			continue
		}
		current += line + "\n"
	}
	if current != "" {
		docs = append(docs, current)
	}
	return docs
}

func splitLines(raw string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\n' {
			lines = append(lines, raw[start:i])
			start = i + 1
		}
	}
	if start < len(raw) {
		lines = append(lines, raw[start:])
	}
	return lines
}
