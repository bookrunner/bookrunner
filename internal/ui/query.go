package ui

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

const pageSize = 50

var (
	validPhases = map[string]struct{}{
		v1alpha1.PhasePending:   {},
		v1alpha1.PhaseRunning:   {},
		v1alpha1.PhaseSucceeded: {},
		v1alpha1.PhaseSkipped:   {},
		v1alpha1.PhaseFailed:    {},
		v1alpha1.PhaseRejected:  {},
		v1alpha1.PhaseExpired:   {},
	}
	validModes = map[string]struct{}{
		v1alpha1.ModeDryRun: {},
		v1alpha1.ModeAuto:   {},
	}
	validOutcomes = map[string]struct{}{
		v1alpha1.OutcomeResolved:        {},
		v1alpha1.OutcomeNotResolved:     {},
		v1alpha1.OutcomeAlreadyResolved: {},
	}
	validSince = map[string]time.Duration{
		"1h":  time.Hour,
		"24h": 24 * time.Hour,
		"7d":  7 * 24 * time.Hour,
	}
)

// Query is the parsed execution list filter.
type Query struct {
	Runbook   string
	Phases    []string
	Namespace string
	Mode      string
	Source    string
	Outcome   string
	Since     string
	Page      int
	Active    []ActiveFilter
}

// ActiveFilter is one filter shown above the list.
type ActiveFilter struct {
	Name  string
	Value string
}

func ParseQuery(values url.Values) Query {
	q := Query{Page: 1}
	if runbook := first(values, "runbook"); runbook != "" {
		q.Runbook = runbook
		q.Active = append(q.Active, ActiveFilter{Name: "runbook", Value: runbook})
	}
	seenPhase := map[string]struct{}{}
	for _, raw := range values["phase"] {
		if _, ok := validPhases[raw]; !ok {
			continue
		}
		if _, dup := seenPhase[raw]; dup {
			continue
		}
		seenPhase[raw] = struct{}{}
		q.Phases = append(q.Phases, raw)
		q.Active = append(q.Active, ActiveFilter{Name: "phase", Value: raw})
	}
	if namespace := first(values, "namespace"); namespace != "" {
		q.Namespace = namespace
		q.Active = append(q.Active, ActiveFilter{Name: "namespace", Value: namespace})
	}
	if mode := first(values, "mode"); mode != "" {
		if _, ok := validModes[mode]; ok {
			q.Mode = mode
			q.Active = append(q.Active, ActiveFilter{Name: "mode", Value: mode})
		}
	}
	if source := first(values, "source"); source != "" {
		q.Source = source
		q.Active = append(q.Active, ActiveFilter{Name: "source", Value: source})
	}
	if outcome := first(values, "outcome"); outcome != "" {
		if _, ok := validOutcomes[outcome]; ok {
			q.Outcome = outcome
			q.Active = append(q.Active, ActiveFilter{Name: "outcome", Value: outcome})
		}
	}
	if since := first(values, "since"); since != "" {
		if _, ok := validSince[since]; ok {
			q.Since = since
			q.Active = append(q.Active, ActiveFilter{Name: "since", Value: since})
		}
	}
	if pageText := first(values, "page"); pageText != "" {
		page, err := strconv.Atoi(pageText)
		if err == nil && page >= 1 {
			q.Page = page
		}
	}
	return q
}

func first(values url.Values, key string) string {
	items := values[key]
	if len(items) == 0 {
		return ""
	}
	return items[0]
}

func (q Query) Matches(exec *v1alpha1.RunbookExecution, now time.Time) bool {
	if q.Runbook != "" && exec.Spec.RunbookRef != q.Runbook {
		return false
	}
	if len(q.Phases) > 0 && !phaseMatches(exec.Status.Phase, q.Phases) {
		return false
	}
	if q.Namespace != "" {
		if exec.Status.Resolved == nil || exec.Status.Resolved.Target.Namespace != q.Namespace {
			return false
		}
	}
	if q.Mode != "" {
		if exec.Status.Resolved == nil || exec.Status.Resolved.Mode != q.Mode {
			return false
		}
	}
	if q.Source != "" && exec.Spec.Trigger.Source != q.Source {
		return false
	}
	if q.Outcome != "" {
		if exec.Status.Outcome == nil || exec.Status.Outcome.Result != q.Outcome {
			return false
		}
	}
	if q.Since != "" {
		window := validSince[q.Since]
		if exec.CreationTimestamp.Time.Before(now.Add(-window)) {
			return false
		}
	}
	return true
}

func phaseMatches(phase string, want []string) bool {
	shown := phase
	if shown == "" {
		shown = v1alpha1.PhasePending
	}
	for _, item := range want {
		if item == shown {
			return true
		}
	}
	return false
}

func (q Query) Values() url.Values {
	values := url.Values{}
	if q.Runbook != "" {
		values.Set("runbook", q.Runbook)
	}
	for _, phase := range q.Phases {
		values.Add("phase", phase)
	}
	if q.Namespace != "" {
		values.Set("namespace", q.Namespace)
	}
	if q.Mode != "" {
		values.Set("mode", q.Mode)
	}
	if q.Source != "" {
		values.Set("source", q.Source)
	}
	if q.Outcome != "" {
		values.Set("outcome", q.Outcome)
	}
	if q.Since != "" {
		values.Set("since", q.Since)
	}
	if q.Page > 1 {
		values.Set("page", strconv.Itoa(q.Page))
	}
	return values
}

func (q Query) Link(page int) string {
	copied := q
	copied.Page = page
	encoded := copied.Values().Encode()
	if encoded == "" {
		return "/executions"
	}
	return "/executions?" + encoded
}

func paginate[T any](items []T, page int) (out []T, current, last int) {
	last = 1
	if len(items) > 0 {
		last = (len(items) + pageSize - 1) / pageSize
	}
	current = page
	if current < 1 {
		current = 1
	}
	if current > last {
		current = last
	}
	start := (current - 1) * pageSize
	if start > len(items) {
		start = len(items)
	}
	end := start + pageSize
	if end > len(items) {
		end = len(items)
	}
	return items[start:end], current, last
}

func phaseLabel(phase string) string {
	if phase == "" {
		return "New"
	}
	return phase
}

func joinFilters(filters []ActiveFilter) string {
	parts := make([]string, 0, len(filters))
	for _, item := range filters {
		parts = append(parts, item.Name+"="+item.Value)
	}
	return strings.Join(parts, ", ")
}
