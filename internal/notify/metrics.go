package notify

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	metricsMu sync.Mutex

	notificationsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bookrunner_notifications_total",
		Help: "Notification events by receiver, event and result.",
	}, []string{"receiver", "event", "result"})

	oldestPending = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bookrunner_notifications_oldest_pending_seconds",
		Help: "Age of the oldest due notification event.",
	}, []string{"receiver"})

	configValid = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "bookrunner_notifications_config_valid",
		Help: "1 if the notification configuration is valid, otherwise 0.",
	})

	countersRegistered bool
	configRegistered   bool
)

func registerMetrics() {
	metricsMu.Lock()
	defer metricsMu.Unlock()
	registerMetricsLocked()
}

func registerMetricsLocked() {
	if !countersRegistered {
		metrics.Registry.MustRegister(notificationsTotal, oldestPending)
		countersRegistered = true
	}
	if !configRegistered {
		metrics.Registry.MustRegister(configValid)
		configRegistered = true
	}
}

func setConfigValid(valid bool, present bool) {
	if !present {
		hideConfigValid()
		return
	}
	registerMetrics()
	if valid {
		configValid.Set(1)
		return
	}
	configValid.Set(0)
}

func hideConfigValid() {
	metricsMu.Lock()
	defer metricsMu.Unlock()
	if configRegistered {
		metrics.Registry.Unregister(configValid)
		configRegistered = false
	}
}

func clearNotificationMetrics(cfg *Config) {
	hideConfigValid()
	if cfg == nil {
		oldestPending.Reset()
		return
	}
	for _, recv := range cfg.Receivers {
		deleteReceiverSeries(recv.Name)
	}
	oldestPending.Reset()
}

func countResult(receiver, event, result string) {
	metricsMu.Lock()
	registerMetricsLocked()
	metricsMu.Unlock()
	notificationsTotal.WithLabelValues(receiver, event, result).Inc()
}

func seedDropped(receivers []Receiver) {
	metricsMu.Lock()
	registerMetricsLocked()
	metricsMu.Unlock()
	for _, recv := range receivers {
		for _, event := range []string{"finished", "outcome", "paused", "resumed"} {
			notificationsTotal.WithLabelValues(recv.Name, event, "dropped").Add(0)
		}
	}
}

func deleteReceiverSeries(name string) {
	notificationsTotal.DeleteLabelValues(name, "finished", "sent")
	notificationsTotal.DeleteLabelValues(name, "finished", "dropped")
	notificationsTotal.DeleteLabelValues(name, "finished", "failed")
	notificationsTotal.DeleteLabelValues(name, "outcome", "sent")
	notificationsTotal.DeleteLabelValues(name, "outcome", "dropped")
	notificationsTotal.DeleteLabelValues(name, "outcome", "failed")
	notificationsTotal.DeleteLabelValues(name, "paused", "sent")
	notificationsTotal.DeleteLabelValues(name, "paused", "dropped")
	notificationsTotal.DeleteLabelValues(name, "paused", "failed")
	notificationsTotal.DeleteLabelValues(name, "resumed", "sent")
	notificationsTotal.DeleteLabelValues(name, "resumed", "dropped")
	notificationsTotal.DeleteLabelValues(name, "resumed", "failed")
	oldestPending.DeleteLabelValues(name)
}
