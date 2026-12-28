package main

import (
	"crypto/tls"
	"flag"
	"net/http"
	"os"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/bookrunner/bookrunner/internal/trigger"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func main() {
	var runbooksNamespace, systemNamespace, routesPath, tokenPath, prevPath, tlsCert, tlsKey string
	flag.StringVar(&runbooksNamespace, "runbooks-namespace", "runbooks", "namespace to create RunbookExecutions in")
	flag.StringVar(&systemNamespace, "system-namespace", "bookrunner-system", "namespace the trigger service runs in")
	flag.StringVar(&routesPath, "routes", "/etc/bookrunner/routes.yaml", "route configuration file")
	flag.StringVar(&tokenPath, "token", "/etc/bookrunner/token/token", "current webhook token")
	flag.StringVar(&prevPath, "token-previous", "/etc/bookrunner/token/token-previous", "previous webhook token")
	flag.StringVar(&tlsCert, "tls-cert", "", "TLS certificate")
	flag.StringVar(&tlsKey, "tls-key", "", "TLS key")
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
	kube, err := client.New(ctrl.GetConfigOrDie(), client.Options{Scheme: scheme})
	if err != nil {
		ctrl.Log.Error(err, "unable to create client")
		os.Exit(1)
	}

	trigger.RegisterMetrics(prometheus.DefaultRegisterer)
	server := &trigger.Server{
		Namespace:   runbooksNamespace,
		RequestedBy: "system:serviceaccount:" + systemNamespace + ":bookrunner-trigger",
		Client:      kube,
		Reader:      kube,
		RoutesPath:  routesPath,
		TokenPath:   tokenPath,
		PrevPath:    prevPath,
	}
	if err := server.LoadInitial(); err != nil {
		ctrl.Log.Error(err, "invalid route file")
		os.Exit(1)
	}

	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			server.ReloadIfChanged()
		}
	}()

	go serve("health", ":8081", server.HealthHandler(), "", "")
	go serve("metrics", ":9090", promhttp.Handler(), "", "")
	if err := serveTLS(":8080", server.Handler(), tlsCert, tlsKey); err != nil {
		ctrl.Log.Error(err, "webhook stopped")
		os.Exit(1)
	}
}

func serve(name, addr string, handler http.Handler, cert, key string) {
	if err := serveTLS(addr, handler, cert, key); err != nil {
		ctrl.Log.Error(err, name+" stopped")
		os.Exit(1)
	}
}

func serveTLS(addr string, handler http.Handler, cert, key string) error {
	srv := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	if cert != "" && key != "" {
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		return srv.ListenAndServeTLS(cert, key)
	}
	return srv.ListenAndServe()
}
