package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/bookrunner/bookrunner/internal/rules"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	stateBeingChecked = "Being checked"
	stateNotReady     = "Not ready"
	stateSuspended    = "Suspended"
	statePaused       = "Paused"
	stateReady        = "Ready"
)

// Page is the data every template needs.
type Page struct {
	Title       string
	ClusterName string
	Nav         string
	Controller  ControllerView
	DataTime    time.Time
	Stale       bool
	StaleAt     time.Time
	History     string
}

type ControllerView struct {
	State    string
	LastSeen time.Time
}

type OverviewView struct {
	Page
	Active     int
	ActiveCap  int32
	Waiting    int
	WaitingBy  []Count
	Paused     int
	Failed24h  int
	Attention  []AttentionRow
	Last24h    []Count
	ClearRates []ClearRateRow
	Latest     []ExecutionRow
}

type Count struct {
	Name  string
	Value int
	Link  string
}

type AttentionRow struct {
	Name   string
	State  string
	Detail string
	Owner  string
}

type ClearRateRow struct {
	Runbook string
	DryRun  string
	Auto    string
}

type ExecutionRow struct {
	Name    string
	Time    time.Time
	Runbook string
	Target  string
	Mode    string
	Phase   string
	Outcome string
	Source  string
}

type ExecutionListView struct {
	Page
	Query      Query
	FilterText string
	Rows       []ExecutionRow
	PageNum    int
	LastPage   int
	PrevLink   string
	NextLink   string
	Total      int
}

type ExecutionView struct {
	Page
	Missing       bool
	Name          string
	Phase         string
	PhaseText     string
	Reason        string
	ReasonText    string
	Message       string
	ExitCode      *int32
	Runbook       string
	Generation    int64
	Mode          string
	Target        string
	Params        []KV
	Image         string
	ClusterRole   string
	Timeout       string
	Source        string
	RequestedBy   string
	Correlation   string
	TriggerWhy    string
	Timeline      []TimelineStep
	Outcome       string
	OutcomeText   string
	Notifications []KV
}

type TimelineStep struct {
	Name string
	Time time.Time
}

type KV struct {
	Key   string
	Value string
}

type RunbookListView struct {
	Page
	Rows []RunbookRow
}

type RunbookRow struct {
	Name     string
	Owner    string
	Mode     string
	State    string
	Detail   string
	Last24h  int
	LastExec string
	LastTime time.Time
}

type RunbookView struct {
	Page
	Missing     bool
	Name        string
	Description string
	Owner       string
	Mode        string
	State       string
	Detail      string
	Params      []ParamRow
	Target      string
	Scope       string
	Requesters  []string
	Limits      []KV
	ClearDryRun string
	ClearAuto   string
	Latest      []ExecutionRow
}

type ParamRow struct {
	Name     string
	Pattern  string
	Default  string
	Required bool
}

func controllerView(snap Snapshot, now time.Time) ControllerView {
	if snap.LeaseReadError {
		return ControllerView{State: "Unknown"}
	}
	if snap.Lease == nil || snap.Lease.Spec.HolderIdentity == nil || *snap.Lease.Spec.HolderIdentity == "" || snap.Lease.Spec.RenewTime == nil {
		view := ControllerView{State: "Not responding"}
		if snap.Lease != nil && snap.Lease.Spec.RenewTime != nil {
			view.LastSeen = snap.Lease.Spec.RenewTime.Time
		}
		return view
	}
	renewed := snap.Lease.Spec.RenewTime.Time
	if now.Sub(renewed) <= 30*time.Second {
		return ControllerView{State: "Running", LastSeen: renewed}
	}
	return ControllerView{State: "Not responding", LastSeen: renewed}
}

func basePage(title, nav, cluster string, snap Snapshot, now time.Time) Page {
	return Page{
		Title:       title,
		ClusterName: cluster,
		Nav:         nav,
		Controller:  controllerView(snap, now),
		DataTime:    snap.LastUpdate,
		Stale:       snap.Stale,
		StaleAt:     snap.LastUpdate,
		History:     "The pages show the history stored in the cluster, 7 days by default.",
	}
}

func factOf(exec *v1alpha1.RunbookExecution) rules.ExecutionFact {
	fact := rules.ExecutionFact{
		Name:    exec.Name,
		Runbook: exec.Spec.RunbookRef,
		Phase:   exec.Status.Phase,
		Reason:  exec.Status.Reason,
	}
	if exec.Status.StartedAt != nil {
		started := exec.Status.StartedAt.Time
		fact.StartedAt = &started
	}
	if exec.Status.FinishedAt != nil {
		finished := exec.Status.FinishedAt.Time
		fact.FinishedAt = &finished
	}
	return fact
}

func executionRow(exec *v1alpha1.RunbookExecution) ExecutionRow {
	row := ExecutionRow{
		Name:    exec.Name,
		Time:    exec.CreationTimestamp.Time,
		Runbook: exec.Spec.RunbookRef,
		Phase:   phaseLabel(exec.Status.Phase),
		Source:  exec.Spec.Trigger.Source,
	}
	if exec.Status.Resolved != nil {
		row.Mode = exec.Status.Resolved.Mode
		row.Target = targetText(exec.Status.Resolved.Target)
	}
	if exec.Status.Outcome != nil {
		row.Outcome = exec.Status.Outcome.Result
	}
	return row
}

func targetText(target v1alpha1.Target) string {
	if target.Namespace == "" && target.Name == "" && target.Kind == "" {
		return ""
	}
	name := target.Name
	if target.Namespace != "" {
		name = target.Namespace + "/" + target.Name
	}
	if target.Kind == "" {
		return name
	}
	if name == "" {
		return target.Kind
	}
	return target.Kind + " " + name
}

func finalPhase(phase string) bool {
	switch phase {
	case v1alpha1.PhaseSucceeded, v1alpha1.PhaseSkipped, v1alpha1.PhaseFailed, v1alpha1.PhaseRejected, v1alpha1.PhaseExpired:
		return true
	default:
		return false
	}
}

func BuildOverview(cluster string, cap int32, snap Snapshot, now time.Time) OverviewView {
	view := OverviewView{
		Page:      basePage("Overview", "overview", cluster, snap, now),
		ActiveCap: cap,
	}
	waiting := map[string]int{}
	last24 := map[string]int{}
	paused := 0
	cutoff := now.Add(-24 * time.Hour)
	for _, exec := range snap.Executions {
		if rules.IsActive(factOf(exec)) {
			view.Active++
			continue
		}
		if exec.Status.Phase == "" {
			view.Waiting++
			waiting["New"]++
			continue
		}
		if exec.Status.Phase == v1alpha1.PhasePending {
			view.Waiting++
			reason := exec.Status.Reason
			if reason == "" {
				reason = "Pending"
			}
			waiting[reason]++
		}
	}
	for _, rb := range snap.Runbooks {
		if pausedTrue(rb) {
			paused++
		}
		if row, ok := attentionRow(rb); ok {
			view.Attention = append(view.Attention, row)
		}
	}
	view.Paused = paused
	sort.Slice(view.Attention, func(i, j int) bool {
		ri, rj := attentionRank(view.Attention[i].State), attentionRank(view.Attention[j].State)
		if ri != rj {
			return ri < rj
		}
		return view.Attention[i].Name < view.Attention[j].Name
	})
	for _, exec := range snap.Executions {
		if exec.CreationTimestamp.Time.Before(cutoff) {
			continue
		}
		if finalPhase(exec.Status.Phase) {
			last24[exec.Status.Phase]++
		}
	}
	view.Failed24h = last24[v1alpha1.PhaseFailed]
	view.WaitingBy = sortedCounts(waiting)
	for _, phase := range []string{v1alpha1.PhaseSucceeded, v1alpha1.PhaseSkipped, v1alpha1.PhaseFailed, v1alpha1.PhaseRejected, v1alpha1.PhaseExpired} {
		view.Last24h = append(view.Last24h, Count{
			Name:  phase,
			Value: last24[phase],
			Link:  "/executions?phase=" + phase + "&since=24h",
		})
	}
	view.ClearRates = clearRates(snap)
	limit := 10
	if len(snap.Executions) < limit {
		limit = len(snap.Executions)
	}
	for _, exec := range snap.Executions[:limit] {
		view.Latest = append(view.Latest, executionRow(exec))
	}
	return view
}

func attentionRank(state string) int {
	switch state {
	case stateNotReady:
		return 0
	case statePaused:
		return 1
	case stateSuspended:
		return 2
	default:
		return 3
	}
}

func attentionRow(rb *v1alpha1.Runbook) (AttentionRow, bool) {
	if readyFalse(rb) {
		return AttentionRow{Name: rb.Name, State: stateNotReady, Detail: readyDetail(rb), Owner: rb.Spec.Owner}, true
	}
	if pausedTrue(rb) {
		return AttentionRow{Name: rb.Name, State: statePaused, Detail: pausedDetail(rb), Owner: rb.Spec.Owner}, true
	}
	if rb.Spec.Suspended {
		return AttentionRow{Name: rb.Name, State: stateSuspended, Detail: "The runbook is suspended.", Owner: rb.Spec.Owner}, true
	}
	return AttentionRow{}, false
}

func sortedCounts(in map[string]int) []Count {
	out := make([]Count, 0, len(in))
	for name, value := range in {
		out = append(out, Count{Name: waitingLabel(name), Value: value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func waitingLabel(reason string) string {
	switch reason {
	case "New":
		return "new"
	case "Pending":
		return "pending"
	case v1alpha1.ReasonWaitingForLock:
		return "same target busy"
	case v1alpha1.ReasonWaitingForCapacity:
		return "limit of active runs"
	case v1alpha1.ReasonWaitingForRunbook:
		return "runbook being checked"
	default:
		return reason
	}
}

func FilterExecutions(snap Snapshot, q Query, now time.Time) []*v1alpha1.RunbookExecution {
	out := make([]*v1alpha1.RunbookExecution, 0, len(snap.Executions))
	for _, exec := range snap.Executions {
		if q.Matches(exec, now) {
			out = append(out, exec)
		}
	}
	return out
}

func BuildExecutionList(cluster string, snap Snapshot, q Query, now time.Time) ExecutionListView {
	matched := FilterExecutions(snap, q, now)
	pageItems, current, last := paginate(matched, q.Page)
	q.Page = current
	view := ExecutionListView{
		Page:       basePage("Executions", "executions", cluster, snap, now),
		Query:      q,
		FilterText: joinFilters(q.Active),
		PageNum:    current,
		LastPage:   last,
		Total:      len(matched),
	}
	if current > 1 {
		view.PrevLink = q.Link(current - 1)
	}
	if current < last {
		view.NextLink = q.Link(current + 1)
	}
	for _, exec := range pageItems {
		view.Rows = append(view.Rows, executionRow(exec))
	}
	return view
}

func BuildExecution(cluster, name string, snap Snapshot, now time.Time) ExecutionView {
	view := ExecutionView{Page: basePage("Execution", "executions", cluster, snap, now), Name: name}
	var exec *v1alpha1.RunbookExecution
	for _, item := range snap.Executions {
		if item.Name == name {
			exec = item
			break
		}
	}
	if exec == nil {
		view.Missing = true
		return view
	}
	view.Phase = phaseLabel(exec.Status.Phase)
	view.PhaseText = Sentence(exec.Status.Phase)
	view.Reason = exec.Status.Reason
	if exec.Status.Reason != "" {
		view.ReasonText = Sentence(exec.Status.Reason)
	}
	view.Message = exec.Status.Message
	view.ExitCode = exec.Status.ExitCode
	view.Runbook = exec.Spec.RunbookRef
	view.Source = exec.Spec.Trigger.Source
	view.RequestedBy = exec.Spec.Trigger.RequestedBy
	view.Correlation = exec.Spec.Trigger.CorrelationID
	view.TriggerWhy = exec.Spec.Trigger.Reason
	if exec.Status.Resolved != nil {
		view.Generation = exec.Status.Resolved.RunbookGeneration
		view.Mode = exec.Status.Resolved.Mode
		view.Target = targetText(exec.Status.Resolved.Target)
		view.Image = exec.Status.Resolved.Image
		view.ClusterRole = exec.Status.Resolved.ClusterRoleName
		view.Timeout = exec.Status.Resolved.Timeout
		view.Params = sortedParams(exec.Status.Resolved.Params)
	} else {
		view.Params = sortedParams(exec.Spec.Params)
	}
	view.Timeline = timeline(exec)
	if exec.Status.Outcome != nil {
		view.Outcome = exec.Status.Outcome.Result
		view.OutcomeText = Sentence(exec.Status.Outcome.Result)
	}
	view.Notifications = notificationRows(exec.Status.Notifications)
	return view
}

func timeline(exec *v1alpha1.RunbookExecution) []TimelineStep {
	var steps []TimelineStep
	if raw := exec.Annotations[v1alpha1.AnnotationAlertStartsAt]; raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			steps = append(steps, TimelineStep{Name: "Alert started", Time: t})
		}
	}
	if !exec.CreationTimestamp.IsZero() {
		steps = append(steps, TimelineStep{Name: "Created", Time: exec.CreationTimestamp.Time})
	}
	if exec.Status.StartedAt != nil {
		steps = append(steps, TimelineStep{Name: "Script started", Time: exec.Status.StartedAt.Time})
	}
	if exec.Status.FinishedAt != nil {
		steps = append(steps, TimelineStep{Name: "Finished", Time: exec.Status.FinishedAt.Time})
	}
	if raw := exec.Annotations[v1alpha1.AnnotationAlertResolvedAt]; raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			steps = append(steps, TimelineStep{Name: "Alert cleared", Time: t})
		}
	} else if exec.Status.Outcome != nil && exec.Status.Outcome.AlertResolvedAt != nil {
		steps = append(steps, TimelineStep{Name: "Alert cleared", Time: exec.Status.Outcome.AlertResolvedAt.Time})
	}
	if exec.Status.Outcome != nil && !exec.Status.Outcome.DecidedAt.IsZero() {
		steps = append(steps, TimelineStep{Name: "Outcome decided", Time: exec.Status.Outcome.DecidedAt.Time})
	}
	return steps
}

func notificationRows(in map[string]v1alpha1.ExecutionNotification) []KV {
	if len(in) == 0 {
		return nil
	}
	names := make([]string, 0, len(in))
	for name := range in {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []KV
	for _, name := range names {
		item := in[name]
		if item.Finished != "" {
			out = append(out, KV{Key: name + " finished", Value: item.Finished})
		}
		if item.Outcome != "" {
			out = append(out, KV{Key: name + " outcome", Value: item.Outcome})
		}
	}
	return out
}

func sortedParams(in map[string]v1alpha1.ParamValue) []KV {
	if len(in) == 0 {
		return nil
	}
	names := make([]string, 0, len(in))
	for name := range in {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]KV, 0, len(names))
	for _, name := range names {
		out = append(out, KV{Key: name, Value: string(in[name])})
	}
	return out
}

func runbookState(rb *v1alpha1.Runbook) (string, string) {
	if !rules.RunbookProcessed(rb) {
		return stateBeingChecked, "The controller has not processed the current generation or the latest resume request."
	}
	if readyFalse(rb) {
		return stateNotReady, readyDetail(rb)
	}
	if rb.Spec.Suspended {
		return stateSuspended, "The runbook is suspended."
	}
	if pausedTrue(rb) {
		return statePaused, pausedDetail(rb)
	}
	return stateReady, Sentence(v1alpha1.ReasonReady)
}

func readyFalse(rb *v1alpha1.Runbook) bool {
	cond := findCondition(rb, v1alpha1.ConditionReady)
	return cond != nil && cond.Status == metav1.ConditionFalse
}

func pausedTrue(rb *v1alpha1.Runbook) bool {
	cond := findCondition(rb, v1alpha1.ConditionPaused)
	return cond != nil && cond.Status == metav1.ConditionTrue
}

func readyDetail(rb *v1alpha1.Runbook) string {
	cond := findCondition(rb, v1alpha1.ConditionReady)
	if cond == nil {
		return stateNotReady
	}
	text := Sentence(cond.Reason)
	if cond.Message != "" {
		return text + " " + cond.Message
	}
	return text
}

func pausedDetail(rb *v1alpha1.Runbook) string {
	cond := findCondition(rb, v1alpha1.ConditionPaused)
	if cond == nil {
		return statePaused
	}
	if cond.Message != "" {
		return cond.Message
	}
	return Sentence(cond.Reason)
}

func findCondition(rb *v1alpha1.Runbook, kind string) *metav1.Condition {
	for i := range rb.Status.Conditions {
		if rb.Status.Conditions[i].Type == kind {
			return &rb.Status.Conditions[i]
		}
	}
	return nil
}

func BuildRunbookList(cluster string, snap Snapshot, now time.Time) RunbookListView {
	view := RunbookListView{Page: basePage("Runbooks", "runbooks", cluster, snap, now)}
	cutoff := now.Add(-24 * time.Hour)
	latest := map[string]*v1alpha1.RunbookExecution{}
	counts := map[string]int{}
	for _, exec := range snap.Executions {
		if !exec.CreationTimestamp.Time.Before(cutoff) {
			counts[exec.Spec.RunbookRef]++
		}
		if current, ok := latest[exec.Spec.RunbookRef]; !ok || exec.CreationTimestamp.After(current.CreationTimestamp.Time) || (exec.CreationTimestamp.Equal(&current.CreationTimestamp) && exec.Name < current.Name) {
			latest[exec.Spec.RunbookRef] = exec
		}
	}
	for _, rb := range snap.Runbooks {
		state, detail := runbookState(rb)
		row := RunbookRow{
			Name:    rb.Name,
			Owner:   rb.Spec.Owner,
			Mode:    rb.Spec.Policy.Mode,
			State:   state,
			Detail:  detail,
			Last24h: counts[rb.Name],
		}
		if exec, ok := latest[rb.Name]; ok {
			row.LastExec = exec.Name
			row.LastTime = exec.CreationTimestamp.Time
		}
		view.Rows = append(view.Rows, row)
	}
	return view
}

func BuildRunbook(cluster, name string, snap Snapshot, now time.Time) RunbookView {
	view := RunbookView{Page: basePage("Runbook", "runbooks", cluster, snap, now), Name: name}
	var rb *v1alpha1.Runbook
	for _, item := range snap.Runbooks {
		if item.Name == name {
			rb = item
			break
		}
	}
	if rb == nil {
		view.Missing = true
		return view
	}
	view.Description = rb.Spec.Description
	view.Owner = rb.Spec.Owner
	view.Mode = rb.Spec.Policy.Mode
	view.State, view.Detail = runbookState(rb)
	view.Target = rb.Spec.Target.Kind + " " + rb.Spec.Target.Namespace + "/" + rb.Spec.Target.Name
	view.Scope = scopeText(rb.Spec.Policy.Scope)
	for _, item := range rb.Spec.Policy.AllowedRequesters {
		view.Requesters = append(view.Requesters, string(item))
	}
	for _, param := range rb.Spec.Params {
		row := ParamRow{Name: param.Name, Pattern: param.Pattern, Required: param.Required}
		if param.Default != nil {
			row.Default = *param.Default
		}
		view.Params = append(view.Params, row)
	}
	view.Limits = []KV{
		{Key: "Per target", Value: limitText(rb.Spec.Policy.Limit, 3, "24h")},
		{Key: "Total", Value: limitText(rb.Spec.Policy.TotalLimit, 20, "1h")},
		{Key: "Concurrent", Value: fmt.Sprintf("%d", concurrentOf(rb))},
		{Key: "Start within", Value: orDefault(rb.Spec.Policy.StartWithin, "30m")},
		{Key: "Pause after", Value: pauseText(rb)},
		{Key: "Resolve within", Value: orDefault(rb.Spec.Policy.ResolveWithin, "15m")},
	}
	rates := clearRatesFor(snap, rb.Name)
	view.ClearDryRun = rates.DryRun
	view.ClearAuto = rates.Auto
	count := 0
	for _, exec := range snap.Executions {
		if exec.Spec.RunbookRef != rb.Name {
			continue
		}
		view.Latest = append(view.Latest, executionRow(exec))
		count++
		if count == 10 {
			break
		}
	}
	return view
}

func namePatterns(in []v1alpha1.NamePattern) []string {
	out := make([]string, 0, len(in))
	for _, item := range in {
		out = append(out, string(item))
	}
	return out
}

func scopeText(scope v1alpha1.Scope) string {
	parts := []string{"included namespaces " + strings.Join(namePatterns(scope.IncludedNamespaces), ", ")}
	if len(scope.ExcludedNamespaces) > 0 {
		parts = append(parts, "excluded namespaces "+strings.Join(namePatterns(scope.ExcludedNamespaces), ", "))
	}
	if len(scope.IncludedResources) > 0 {
		parts = append(parts, "included resources "+resourceText(scope.IncludedResources))
	}
	if len(scope.ExcludedResources) > 0 {
		parts = append(parts, "excluded resources "+resourceText(scope.ExcludedResources))
	}
	if scope.NamespaceSelector != nil {
		parts = append(parts, "namespace selector "+selectorText(scope.NamespaceSelector))
	}
	return strings.Join(parts, "; ")
}

func resourceText(in []v1alpha1.ResourceMatch) string {
	parts := make([]string, 0, len(in))
	for _, item := range in {
		ns := string(item.Namespace)
		name := string(item.Name)
		switch {
		case ns == "" && name == "":
			parts = append(parts, item.Kind)
		case ns == "":
			parts = append(parts, item.Kind+" */"+name)
		case name == "":
			parts = append(parts, item.Kind+" "+ns+"/*")
		default:
			parts = append(parts, item.Kind+" "+ns+"/"+name)
		}
	}
	return strings.Join(parts, ", ")
}

func selectorText(sel *metav1.LabelSelector) string {
	if sel == nil {
		return ""
	}
	var parts []string
	for key, value := range sel.MatchLabels {
		parts = append(parts, key+"="+value)
	}
	sort.Strings(parts)
	for _, expr := range sel.MatchExpressions {
		parts = append(parts, expr.Key+" "+string(expr.Operator)+" "+strings.Join(expr.Values, ","))
	}
	if len(parts) == 0 {
		return "any"
	}
	return strings.Join(parts, ", ")
}

func pauseText(rb *v1alpha1.Runbook) string {
	if rb.Spec.Policy.PauseAfterFailures == nil {
		return "3"
	}
	if *rb.Spec.Policy.PauseAfterFailures == 0 {
		return "off"
	}
	return fmt.Sprintf("%d", *rb.Spec.Policy.PauseAfterFailures)
}

func limitText(limit v1alpha1.Limit, defaultCount int32, defaultWindow string) string {
	count := limit.Count
	if count == 0 {
		count = defaultCount
	}
	window := limit.Window
	if window == "" {
		window = defaultWindow
	}
	return fmt.Sprintf("%d in %s", count, window)
}

func concurrentOf(rb *v1alpha1.Runbook) int32 {
	if rb.Spec.Policy.MaxConcurrent == 0 {
		return 5
	}
	return rb.Spec.Policy.MaxConcurrent
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func clearRates(snap Snapshot) []ClearRateRow {
	names := map[string]struct{}{}
	for _, exec := range snap.Executions {
		if exec.Status.Outcome != nil {
			names[exec.Spec.RunbookRef] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	var rows []ClearRateRow
	for _, name := range ordered {
		row := clearRatesFor(snap, name)
		if row.DryRun == "–" && row.Auto == "–" {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

func clearRatesFor(snap Snapshot, runbook string) ClearRateRow {
	return ClearRateRow{
		Runbook: runbook,
		DryRun:  clearRateText(snap, runbook, v1alpha1.ModeDryRun),
		Auto:    clearRateText(snap, runbook, v1alpha1.ModeAuto),
	}
}

func clearRateText(snap Snapshot, runbook, mode string) string {
	resolved, total := 0, 0
	for _, exec := range snap.Executions {
		if exec.Spec.RunbookRef != runbook || exec.Status.Resolved == nil || exec.Status.Resolved.Mode != mode || exec.Status.Outcome == nil {
			continue
		}
		switch exec.Status.Outcome.Result {
		case v1alpha1.OutcomeAlreadyResolved:
			continue
		case v1alpha1.OutcomeResolved:
			resolved++
			total++
		case v1alpha1.OutcomeNotResolved:
			total++
		}
	}
	if total == 0 {
		return "–"
	}
	text := fmt.Sprintf("%d of %d", resolved, total)
	if total >= 5 {
		text += fmt.Sprintf(" (%d%%)", (resolved*100)/total)
	}
	return text
}

// ActiveCount is the number of executions that use capacity.
func ActiveCount(executions []*v1alpha1.RunbookExecution) int {
	n := 0
	for _, exec := range executions {
		if rules.IsActive(factOf(exec)) {
			n++
		}
	}
	return n
}
