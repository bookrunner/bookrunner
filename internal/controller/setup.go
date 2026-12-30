package controller

import (
	"fmt"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// Options configures the controller manager.
type Options struct {
	Retention               time.Duration
	ProtectedNamespaces     []string
	JobResources            corev1.ResourceRequirements
	AccessTimeout           time.Duration
	MaxConcurrentExecutions int32
	EnableLeaderElection    bool
}

// NewScheme registers the types the controller uses.
func NewScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
	return scheme
}

// Setup registers the Runbook and execution reconcilers.
func Setup(mgr ctrl.Manager, opts Options) error {
	if opts.Retention == 0 {
		opts.Retention = defaultRetention
	}
	if err := (&RunbookReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Retention: opts.Retention,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("runbook controller: %w", err)
	}
	if err := (&ExecutionReconciler{
		Client:                  mgr.GetClient(),
		APIReader:               mgr.GetAPIReader(),
		ProtectedNamespaces:     opts.ProtectedNamespaces,
		JobResources:            opts.JobResources,
		AccessTimeout:           opts.AccessTimeout,
		MaxConcurrentExecutions: opts.MaxConcurrentExecutions,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("execution controller: %w", err)
	}
	if err := mgr.Add(&GaugeReporter{Client: mgr.GetClient()}); err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	if err := mgr.Add(&Maintenance{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Retention: opts.Retention,
	}); err != nil {
		return fmt.Errorf("maintenance: %w", err)
	}
	return nil
}

// ManagerOptions returns default manager options for the controller process.
func ManagerOptions(opts Options) ctrl.Options {
	return ctrl.Options{
		Scheme:  NewScheme(),
		Metrics: metricsserver.Options{BindAddress: ":9090"},
		Cache: cache.Options{
			DefaultNamespaces: map[string]cache.Config{
				NamespaceRunbooks: {},
			},
		},
		HealthProbeBindAddress:  ":8081",
		LeaderElection:          opts.EnableLeaderElection,
		LeaderElectionID:        leaderElectionID,
		LeaderElectionNamespace: controllerNamespace,
	}
}
