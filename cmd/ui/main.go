package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/bookrunner/bookrunner/internal/ui"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	toolscache "k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func main() {
	var runbooksNamespace, systemNamespace, clusterName string
	var maxConcurrent int
	flag.StringVar(&runbooksNamespace, "runbooks-namespace", "runbooks", "namespace of Runbooks and executions")
	flag.StringVar(&systemNamespace, "system-namespace", "bookrunner-system", "namespace of the controller Lease")
	flag.StringVar(&clusterName, "cluster-name", "", "cluster name shown in the header")
	flag.IntVar(&maxConcurrent, "max-concurrent-executions", 10, "overall cap shown next to active runs")
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	if maxConcurrent < 1 || maxConcurrent > 500 {
		fmt.Fprintf(os.Stderr, "max-concurrent-executions must be between 1 and 500\n")
		os.Exit(1)
	}
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))

	store := ui.NewStore()
	server, err := ui.NewServer(store, clusterName, int32(maxConcurrent))
	if err != nil {
		ctrl.Log.Error(err, "unable to parse templates")
		os.Exit(1)
	}

	go func() {
		if err := ui.PageServer(":8081", server.HealthHandler()).ListenAndServe(); err != nil {
			ctrl.Log.Error(err, "health stopped")
			os.Exit(1)
		}
	}()

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme: scheme,
		Cache: cache.Options{
			DefaultNamespaces: map[string]cache.Config{
				runbooksNamespace: {},
			},
			DefaultTransform: ui.CacheTransform,
			DefaultWatchErrorHandler: func(r *toolscache.Reflector, err error) {
				store.NoteWatchError(time.Now().UTC())
				toolscache.DefaultWatchErrorHandler(r, err)
			},
		},
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	if err != nil {
		ctrl.Log.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := ui.Watch(context.Background(), mgr.GetCache(), store); err != nil {
		ctrl.Log.Error(err, "unable to watch")
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := mgr.Start(ctx); err != nil {
			ctrl.Log.Error(err, "manager stopped")
			os.Exit(1)
		}
	}()
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		ctrl.Log.Error(fmt.Errorf("cache sync failed"), "unable to load data")
		os.Exit(1)
	}
	store.MarkReady(time.Now().UTC())

	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		ui.PollLease(ctx, mgr.GetAPIReader(), store, systemNamespace, time.Now().UTC())
		ui.CheckAPI(ctx, mgr.GetAPIReader(), store, runbooksNamespace, time.Now().UTC())
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				ui.PollLease(ctx, mgr.GetAPIReader(), store, systemNamespace, now.UTC())
				ui.CheckAPI(ctx, mgr.GetAPIReader(), store, runbooksNamespace, now.UTC())
			}
		}
	}()

	if err := ui.PageServer(":8080", server.Handler()).ListenAndServe(); err != nil {
		ctrl.Log.Error(err, "ui stopped")
		os.Exit(1)
	}
}
