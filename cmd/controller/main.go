package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bookrunner/bookrunner/internal/controller"
	"github.com/bookrunner/bookrunner/internal/notify"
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
	var maxConcurrent int
	var clusterName string
	flag.DurationVar(&retention, "retention", 168*time.Hour, "how long finished executions are kept")
	flag.IntVar(&maxConcurrent, "max-concurrent-executions", 10, "how many executions may be active at once")
	flag.StringVar(&runbooksNamespace, "runbooks-namespace", "runbooks", "namespace for Runbooks, RunbookExecutions and Jobs")
	flag.StringVar(&systemNamespace, "system-namespace", "bookrunner-system", "namespace the controller runs in")
	flag.StringVar(&protected, "protected-namespaces", "kube-*,openshift,openshift-*,argocd,runbooks,bookrunner-system", "comma-separated protected namespaces")
	flag.StringVar(&cpuRequest, "job-cpu-request", "50m", "CPU request for runbook Jobs")
	flag.StringVar(&memoryRequest, "job-memory-request", "64Mi", "memory request for runbook Jobs")
	flag.StringVar(&memoryLimit, "job-memory-limit", "256Mi", "memory limit for runbook Jobs")
	flag.BoolVar(&leaderElection, "leader-elect", true, "enable leader election")
	flag.StringVar(&clusterName, "cluster-name", "", "cluster name shown in notifications")
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	if maxConcurrent < 1 || maxConcurrent > 500 {
		fmt.Fprintf(os.Stderr, "max-concurrent-executions must be between 1 and 500\n")
		os.Exit(1)
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	controller.Configure(runbooksNamespace, systemNamespace)
	cfg := controller.Options{
		Retention:               retention,
		ProtectedNamespaces:     splitCSV(protected),
		EnableLeaderElection:    leaderElection,
		MaxConcurrentExecutions: int32(maxConcurrent),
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
	restCfg := ctrl.GetConfigOrDie()
	restCfg.QPS = 50
	restCfg.Burst = 100
	mgr, err := ctrl.NewManager(restCfg, controller.ManagerOptions(cfg))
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
	if err := mgr.Add(&notify.Notifier{
		Client:    mgr.GetClient(),
		Namespace: runbooksNamespace,
		Cluster:   clusterName,
	}); err != nil {
		ctrl.Log.Error(err, "unable to set up notifications")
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
