package main

import (
	"flag"
	"os"
	"strings"
	"time"

	"github.com/bookrunner/bookrunner/internal/controller"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func main() {
	var retention time.Duration
	var runbooksNamespace, systemNamespace, protected, cpuRequest, memoryRequest, memoryLimit string
	var leaderElection bool
	flag.DurationVar(&retention, "retention", 168*time.Hour, "how long finished executions are kept")
	flag.StringVar(&runbooksNamespace, "runbooks-namespace", "runbooks", "namespace for Runbooks, RunbookExecutions and Jobs")
	flag.StringVar(&systemNamespace, "system-namespace", "bookrunner-system", "namespace the controller runs in")
	flag.StringVar(&protected, "protected-namespaces", "kube-*,openshift,openshift-*,argocd,runbooks,bookrunner-system", "comma-separated protected namespaces")
	flag.StringVar(&cpuRequest, "job-cpu-request", "50m", "CPU request for runbook Jobs")
	flag.StringVar(&memoryRequest, "job-memory-request", "64Mi", "memory request for runbook Jobs")
	flag.StringVar(&memoryLimit, "job-memory-limit", "256Mi", "memory limit for runbook Jobs")
	flag.BoolVar(&leaderElection, "leader-elect", true, "enable leader election")
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	controller.Configure(runbooksNamespace, systemNamespace)
	cfg := controller.Options{
		Retention:            retention,
		ProtectedNamespaces:  splitCSV(protected),
		EnableLeaderElection: leaderElection,
		JobResources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse(cpuRequest),
				corev1.ResourceMemory: resource.MustParse(memoryRequest),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceMemory: resource.MustParse(memoryLimit),
			},
		},
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), controller.ManagerOptions(cfg))
	if err != nil {
		ctrl.Log.Error(err, "unable to start manager")
		os.Exit(1)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		ctrl.Log.Error(err, "unable to add health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		ctrl.Log.Error(err, "unable to add ready check")
		os.Exit(1)
	}
	if err := controller.Setup(mgr, cfg); err != nil {
		ctrl.Log.Error(err, "unable to set up controllers")
		os.Exit(1)
	}
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		ctrl.Log.Error(err, "manager stopped")
		os.Exit(1)
	}
}

func splitCSV(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
