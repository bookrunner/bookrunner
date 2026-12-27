package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

var (
	testCfg    *rest.Config
	testClient client.Client
	testReader client.Reader
	testEnv    *envtest.Environment
	testUser   = "kubernetes-admin"
)

func TestMain(m *testing.M) {
	if assets := os.Getenv("KUBEBUILDER_ASSETS"); assets == "" {
		if found := localEnvtestAssets(); found != "" {
			_ = os.Setenv("KUBEBUILDER_ASSETS", found)
		}
	} else if abs, err := filepath.Abs(assets); err == nil {
		_ = os.Setenv("KUBEBUILDER_ASSETS", abs)
	}
	testEnv = &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	if err != nil {
		panic(err)
	}
	testCfg = cfg

	opts := ManagerOptions(Options{AccessTimeout: 5 * time.Second})
	opts.Metrics = metricsserver.Options{BindAddress: "0"}
	opts.HealthProbeBindAddress = "0"
	mgr, err := ctrl.NewManager(cfg, opts)
	if err != nil {
		panic(err)
	}
	if err := Setup(mgr, Options{AccessTimeout: 5 * time.Second}); err != nil {
		panic(err)
	}
	testClient = mgr.GetClient()
	testReader = mgr.GetAPIReader()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		if err := mgr.Start(ctx); err != nil {
			panic(err)
		}
	}()
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		panic("cache sync failed")
	}
	if err := ensureTestNamespaces(context.Background(), testClient); err != nil {
		panic(err)
	}
	if err := applyAdmissionPolicies(context.Background(), testClient); err != nil {
		panic(err)
	}
	if err := waitForAdmission(context.Background(), testClient); err != nil {
		panic(err)
	}
	if user, err := currentUsername(context.Background(), testClient); err != nil {
		panic(err)
	} else if user != "" {
		testUser = user
	}

	code := m.Run()
	cancel()
	_ = testEnv.Stop()
	os.Exit(code)
}

func localEnvtestAssets() string {
	root, err := filepath.Abs(filepath.Join("..", "..", "bin", "k8s", "k8s"))
	if err != nil {
		return ""
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	preferred := ""
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() > preferred {
			preferred = entry.Name()
		}
	}
	if preferred == "" {
		return ""
	}
	return filepath.Join(root, preferred)
}

func ensureTestNamespaces(ctx context.Context, c client.Client) error {
	for _, name := range []string{NamespaceRunbooks, "default", "kube-system", "other", controllerNamespace} {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if err := c.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
	}
	return nil
}

func currentUsername(ctx context.Context, c client.Client) (string, error) {
	review := &authenticationv1.SelfSubjectReview{}
	if err := c.Create(ctx, review); err != nil {
		return "", err
	}
	return review.Status.UserInfo.Username, nil
}

func waitForAdmission(ctx context.Context, c client.Client) error {
	deadline := time.Now().Add(15 * time.Second)
	probe := &v1alpha1.Runbook{
		ObjectMeta: metav1.ObjectMeta{Name: "admission-probe", Namespace: "default"},
		Spec:       sampleRunbook("admission-probe", v1alpha1.ModeDryRun, "echo RB_DRY_RUN").Spec,
	}
	for time.Now().Before(deadline) {
		err := c.Create(ctx, probe)
		if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
			return nil
		}
		if err == nil {
			_ = c.Delete(ctx, probe)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("admission policies did not become active")
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("timed out waiting for condition")
}
