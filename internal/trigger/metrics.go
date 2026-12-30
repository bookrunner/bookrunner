package trigger

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	metricsOnce sync.Once

	alertsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bookrunner_trigger_alerts_total",
		Help: "Alertmanager alerts processed by the trigger service.",
	}, []string{"source", "route", "result"})

	routesValid = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "bookrunner_trigger_routes_valid",
		Help: "1 if the latest route file is valid.",
	})
)

func RegisterMetrics(reg prometheus.Registerer) {
	metricsOnce.Do(func() {
		reg.MustRegister(alertsTotal, routesValid)
	})
}

func countAlert(route, result string) {
	alertsTotal.WithLabelValues("alertmanager", route, result).Inc()
}

func setRoutesValid(ok bool) {
	if ok {
		routesValid.Set(1)
		return
	}
	routesValid.Set(0)
}

func initRouteCounters(cfg *Config) {
	alertsTotal.WithLabelValues("alertmanager", "", "refused").Add(0)
	for _, route := range cfg.Routes {
		alertsTotal.WithLabelValues("alertmanager", route.Name, "refused").Add(0)
	}
}
