package controller

import (
	"sync"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	metricsOnce sync.Once

	executionsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bookrunner_executions_total",
		Help: "Executions that reached a final phase.",
	}, []string{"runbook", "phase", "reason", "mode", "source"})

	executionDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "bookrunner_execution_duration_seconds",
		Help:    "Time from startedAt to finishedAt.",
		Buckets: durationBuckets,
	}, []string{"runbook", "mode"})

	lastFailure = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bookrunner_execution_last_failure_timestamp_seconds",
		Help: "Unix time of the last failed execution.",
	}, []string{"runbook"})

	cleanupBlocked = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "bookrunner_cleanup_blocked",
		Help: "Runs whose pod cannot be confirmed as stopped.",
	})

	blockedMu   sync.Mutex
	blockedRuns = map[string]struct{}{}
)

// durationBuckets covers runbook Jobs, whose default timeout is 5 minutes and
// whose timeout may be many hours.
var durationBuckets = []float64{1, 5, 10, 30, 60, 120, 300, 600, 1800, 3600, 7200, 14400, 28800, 86400}

func registerMetrics() {
	metricsOnce.Do(func() {
		metrics.Registry.MustRegister(executionsTotal, executionDuration, lastFailure, cleanupBlocked)
	})
}

func recordFinalMetrics(exec *v1alpha1.RunbookExecution) {
	registerMetrics()
	mode := ""
	runbook := exec.Spec.RunbookRef
	if exec.Status.Resolved != nil {
		mode = exec.Status.Resolved.Mode
	}
	if exec.Status.Reason == "RunbookNotFound" {
		runbook = ""
	}
	executionsTotal.WithLabelValues(runbook, exec.Status.Phase, exec.Status.Reason, mode, exec.Spec.Trigger.Source).Inc()
	if exec.Status.StartedAt != nil && exec.Status.FinishedAt != nil {
		executionDuration.WithLabelValues(exec.Spec.RunbookRef, mode).Observe(exec.Status.FinishedAt.Sub(exec.Status.StartedAt.Time).Seconds())
	}
	if exec.Status.Phase == v1alpha1.PhaseFailed {
		lastFailure.WithLabelValues(exec.Spec.RunbookRef).Set(float64(time.Now().Unix()))
	}
}

func markCleanupBlocked(uid string) {
	registerMetrics()
	blockedMu.Lock()
	defer blockedMu.Unlock()
	blockedRuns[uid] = struct{}{}
	cleanupBlocked.Set(float64(len(blockedRuns)))
}

func clearCleanupBlocked(uid string) {
	registerMetrics()
	blockedMu.Lock()
	defer blockedMu.Unlock()
	delete(blockedRuns, uid)
	cleanupBlocked.Set(float64(len(blockedRuns)))
}
