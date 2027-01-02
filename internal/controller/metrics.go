package controller

import (
	"context"
	"sync"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/bookrunner/bookrunner/internal/rules"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"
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

	executionsActive = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bookrunner_executions_active",
		Help: "Executions that currently use capacity.",
	}, []string{"runbook"})

	executionsWaiting = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bookrunner_executions_waiting",
		Help: "Pending executions that are not active.",
	}, []string{"reason"})

	runbookPaused = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bookrunner_runbook_paused",
		Help: "1 if the runbook is paused, otherwise 0.",
	}, []string{"runbook"})

	executionOutcomes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bookrunner_execution_outcomes_total",
		Help: "Alert outcomes decided for finished executions.",
	}, []string{"runbook", "mode", "result"})

	blockedMu   sync.Mutex
	blockedRuns = map[string]struct{}{}

	stormMu      sync.Mutex
	stormStarted = map[string]struct{}{}

	outcomeMu      sync.Mutex
	outcomeStarted = map[string]struct{}{}
)

// durationBuckets covers runbook Jobs, whose default timeout is 5 minutes and
// whose timeout may be many hours.
var durationBuckets = []float64{1, 5, 10, 30, 60, 120, 300, 600, 1800, 3600, 7200, 14400, 28800, 86400}

func registerMetrics() {
	metricsOnce.Do(func() {
		metrics.Registry.MustRegister(executionsTotal, executionDuration, lastFailure, cleanupBlocked, executionsActive, executionsWaiting, runbookPaused, executionOutcomes)
	})
}

func recordFinalMetrics(exec *v1alpha1.RunbookExecution) {
	registerMetrics()
	mode := ""
	runbook := exec.Spec.RunbookRef
	if exec.Status.Resolved != nil {
		mode = exec.Status.Resolved.Mode
	}
	if exec.Status.Reason == v1alpha1.ReasonRunbookNotFound {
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

func recordOutcomeMetric(exec *v1alpha1.RunbookExecution) {
	registerMetrics()
	mode := ""
	if exec.Status.Resolved != nil {
		mode = exec.Status.Resolved.Mode
	}
	result := ""
	if exec.Status.Outcome != nil {
		result = exec.Status.Outcome.Result
	}
	executionOutcomes.WithLabelValues(exec.Spec.RunbookRef, mode, result).Inc()
}

func initOutcomeCounters(runbook string) {
	registerMetrics()
	outcomeMu.Lock()
	defer outcomeMu.Unlock()
	if _, ok := outcomeStarted[runbook]; ok {
		return
	}
	outcomeStarted[runbook] = struct{}{}
	for _, mode := range []string{v1alpha1.ModeDryRun, v1alpha1.ModeAuto} {
		for _, result := range []string{v1alpha1.OutcomeResolved, v1alpha1.OutcomeNotResolved, v1alpha1.OutcomeAlreadyResolved} {
			executionOutcomes.WithLabelValues(runbook, mode, result).Add(0)
		}
	}
}

func initStormCounters(runbook string) {
	registerMetrics()
	stormMu.Lock()
	defer stormMu.Unlock()
	if _, ok := stormStarted[runbook]; ok {
		return
	}
	stormStarted[runbook] = struct{}{}
	executionsTotal.WithLabelValues(runbook, v1alpha1.PhaseRejected, rules.ReasonTotalLimitReached, "", "alertmanager").Add(0)
	executionsTotal.WithLabelValues(runbook, v1alpha1.PhaseRejected, rules.ReasonTotalLimitReached, "", "manual").Add(0)
}

func setRunbookPausedMetric(runbook string, paused bool) {
	registerMetrics()
	value := 0.0
	if paused {
		value = 1
	}
	runbookPaused.WithLabelValues(runbook).Set(value)
}

// GaugeReporter publishes the leader-only F1 gauges from the cache.
type GaugeReporter struct {
	Client client.Client
}

func (g *GaugeReporter) NeedLeaderElection() bool { return true }

func (g *GaugeReporter) Start(ctx context.Context) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	g.report(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			g.report(ctx)
		}
	}
}

func (g *GaugeReporter) report(ctx context.Context) {
	registerMetrics()
	var executions v1alpha1.RunbookExecutionList
	if err := g.Client.List(ctx, &executions, client.InNamespace(NamespaceRunbooks)); err != nil {
		return
	}
	active := map[string]float64{}
	waiting := map[string]float64{
		rules.ReasonWaitingForRunbook:  0,
		rules.ReasonWaitingForCapacity: 0,
		rules.ReasonWaitingForLock:     0,
	}
	for i := range executions.Items {
		item := &executions.Items[i]
		fact := executionFact(item)
		if rules.IsActive(fact) {
			active[item.Spec.RunbookRef]++
			continue
		}
		if item.Status.Phase == v1alpha1.PhasePending {
			if _, ok := waiting[item.Status.Reason]; ok {
				waiting[item.Status.Reason]++
			}
		}
	}
	executionsActive.Reset()
	for runbook, count := range active {
		executionsActive.WithLabelValues(runbook).Set(count)
	}
	for reason, count := range waiting {
		executionsWaiting.WithLabelValues(reason).Set(count)
	}

	var runbooks v1alpha1.RunbookList
	if err := g.Client.List(ctx, &runbooks, client.InNamespace(NamespaceRunbooks)); err != nil {
		return
	}
	runbookPaused.Reset()
	for i := range runbooks.Items {
		rb := &runbooks.Items[i]
		initStormCounters(rb.Name)
		initOutcomeCounters(rb.Name)
		setRunbookPausedMetric(rb.Name, pausedConditionTrue(rb))
	}
}
