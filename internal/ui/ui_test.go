package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestSentencesCoverAPILists(t *testing.T) {
	for _, value := range listedValues() {
		if _, ok := sentences[value]; !ok {
			t.Errorf("no sentence for %q", value)
		}
	}
}

func TestStripRemovesScriptAndAnnotations(t *testing.T) {
	rb := sampleRunbook("clean")
	rb.Spec.Job.Script = "echo secret-script"
	rb.Annotations = map[string]string{
		"kubectl.kubernetes.io/last-applied-configuration": `{"script":"echo secret-script"}`,
		v1alpha1.AnnotationResumeRequest:                   "please",
		"other":                                            "drop",
	}
	StripRunbook(rb)
	if rb.Spec.Job.Script != "" {
		t.Fatal("script kept")
	}
	if _, ok := rb.Annotations["kubectl.kubernetes.io/last-applied-configuration"]; ok {
		t.Fatal("last-applied kept")
	}
	if rb.Annotations[v1alpha1.AnnotationResumeRequest] != "please" {
		t.Fatal("resume request dropped")
	}
}

func TestQueryInputTable(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := filledStore(now)
	srv := testServer(t, store, now)

	cases := []struct {
		name string
		url  string
		want []string
		deny []string
	}{
		{"unknown parameter", "/executions?foo=1&phase=Failed", []string{"failed-1", "Active filters: phase=Failed"}, nil},
		{"invalid phase ignored", "/executions?phase=Nope&phase=Failed", []string{"failed-1", "phase=Failed"}, []string{"ok-1"}},
		{"all invalid phases drop filter", "/executions?phase=Nope", []string{"ok-1", "failed-1", "Active filters: none"}, nil},
		{"invalid mode ignored", "/executions?mode=Nope", []string{"ok-1", "Active filters: none"}, nil},
		{"invalid outcome ignored", "/executions?outcome=Nope", []string{"ok-1", "Active filters: none"}, nil},
		{"invalid since ignored", "/executions?since=2h", []string{"old-1", "Active filters: none"}, nil},
		{"unknown runbook empty", "/executions?runbook=missing", []string{"No executions.", "runbook=missing"}, []string{"ok-1"}},
		{"first mode counts", "/executions?mode=Auto&mode=DryRun", []string{"mode=Auto", "auto-1"}, []string{"dry-1"}},
		{"bad page is page 1", "/executions?page=nope", []string{"page 1"}, nil},
		{"page below 1 is page 1", "/executions?page=0", []string{"page 1"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := get(t, srv, tc.url, http.StatusOK)
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q in %s", want, body)
				}
			}
			for _, deny := range tc.deny {
				if strings.Contains(body, deny) {
					t.Errorf("did not want %q", deny)
				}
			}
		})
	}

	body := get(t, srv, "/executions?page=99", http.StatusOK)
	if !strings.Contains(body, "page 1 of 1") {
		t.Fatalf("past last page: %s", body)
	}
}

func TestFiltersAndPages(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := NewStore()
	store.MarkReady(now)
	for i := 0; i < 60; i++ {
		exec := sampleExec(fmt.Sprintf("ex-%02d", i), "clean", v1alpha1.PhaseSucceeded, now.Add(-time.Duration(i)*time.Minute))
		exec.Status.Resolved = &v1alpha1.Resolved{Mode: v1alpha1.ModeAuto, Target: v1alpha1.Target{Namespace: "payments", Name: "api"}}
		exec.Spec.Trigger.Source = "manual"
		store.PutExecution(exec)
	}
	other := sampleExec("other", "other", v1alpha1.PhaseFailed, now)
	other.Status.Resolved = &v1alpha1.Resolved{Mode: v1alpha1.ModeDryRun, Target: v1alpha1.Target{Namespace: "shop", Name: "web"}}
	store.PutExecution(other)
	srv := testServer(t, store, now)

	body := get(t, srv, "/executions?runbook=clean&phase=Succeeded&namespace=payments&mode=Auto&source=manual&since=24h", http.StatusOK)
	if !strings.Contains(body, "60 executions, page 1 of 2") {
		t.Fatalf("combined filters: %s", body)
	}
	page2 := get(t, srv, "/executions?runbook=clean&phase=Succeeded&namespace=payments&mode=Auto&source=manual&since=24h&page=2", http.StatusOK)
	if !strings.Contains(page2, "page 2 of 2") || !strings.Contains(page2, "runbook=clean") {
		t.Fatalf("page 2 lost filters: %s", page2)
	}
	if strings.Contains(page2, "other") {
		t.Fatal("page 2 included other runbook")
	}
}

func TestLast24HoursMatchLinks(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := filledStore(now)
	srv := testServer(t, store, now)
	overview := get(t, srv, "/", http.StatusOK)
	for _, phase := range []string{"Succeeded", "Skipped", "Failed", "Rejected", "Expired"} {
		list := get(t, srv, "/executions?phase="+phase+"&since=24h", http.StatusOK)
		count := strings.Count(list, `href="/executions/`)
		want := fmt.Sprintf("%s %d", phase, count)
		if !strings.Contains(overview, want) {
			t.Errorf("overview missing %q", want)
		}
	}
}

func TestEmptyPhaseShownAndPendingFilter(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := NewStore()
	store.MarkReady(now)
	store.PutExecution(sampleExec("fresh", "clean", "", now))
	srv := testServer(t, store, now)
	list := get(t, srv, "/executions", http.StatusOK)
	if !strings.Contains(list, ">New<") {
		t.Fatalf("empty phase not shown: %s", list)
	}
	pending := get(t, srv, "/executions?phase=Pending", http.StatusOK)
	if !strings.Contains(pending, "fresh") {
		t.Fatal("phase=Pending did not include empty phase")
	}
}

func TestActiveCountUsesRules(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := NewStore()
	running := sampleExec("run", "clean", v1alpha1.PhaseRunning, now)
	waiting := sampleExec("wait", "clean", v1alpha1.PhasePending, now)
	waiting.Status.Reason = v1alpha1.ReasonWaitingForLock
	store.PutExecution(running)
	store.PutExecution(waiting)
	snap := store.Snapshot(now)
	if ActiveCount(snap.Executions) != 1 {
		t.Fatalf("active = %d", ActiveCount(snap.Executions))
	}
	view := BuildOverview("prod", 10, snap, now)
	if view.Active != 1 || view.Waiting != 1 {
		t.Fatalf("overview active=%d waiting=%d", view.Active, view.Waiting)
	}
	if len(view.WaitingBy) != 1 || view.WaitingBy[0].Name != "same target busy" {
		t.Fatalf("waiting labels = %+v", view.WaitingBy)
	}
}

func TestClearRate(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := NewStore()
	for i := 0; i < 4; i++ {
		exec := outcomeExec(fmt.Sprintf("a-%d", i), "clean", v1alpha1.ModeAuto, v1alpha1.OutcomeResolved, now)
		store.PutExecution(exec)
	}
	store.PutExecution(outcomeExec("already", "clean", v1alpha1.ModeAuto, v1alpha1.OutcomeAlreadyResolved, now))
	text := clearRateText(store.Snapshot(now), "clean", v1alpha1.ModeAuto)
	if text != "4 of 4" {
		t.Fatalf("below 5 = %q", text)
	}
	store.PutExecution(outcomeExec("fifth", "clean", v1alpha1.ModeAuto, v1alpha1.OutcomeNotResolved, now))
	text = clearRateText(store.Snapshot(now), "clean", v1alpha1.ModeAuto)
	if text != "4 of 5 (80%)" {
		t.Fatalf("from 5 = %q", text)
	}
}

func TestRunbookStates(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	checking := sampleRunbook("checking")
	checking.Generation = 2
	checking.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: 1, Reason: v1alpha1.ReasonReady}}

	resume := sampleRunbook("resume")
	resume.Generation = 1
	resume.Annotations = map[string]string{v1alpha1.AnnotationResumeRequest: "again"}
	resume.Status.LastResumeRequest = "old"
	resume.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: 1, Reason: v1alpha1.ReasonReady}}

	notReady := sampleRunbook("not-ready")
	notReady.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, ObservedGeneration: 1, Reason: v1alpha1.ReasonClusterRoleNotFound, Message: "ClusterRole rb-clean was not found"}}

	suspended := sampleRunbook("suspended")
	suspended.Spec.Suspended = true
	suspended.Status.Conditions = readyCond()

	paused := sampleRunbook("paused")
	paused.Status.Conditions = append(readyCond(), metav1.Condition{Type: v1alpha1.ConditionPaused, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonConsecutiveFailures, Message: "paused after consecutive failures: [a b c]"})

	ready := sampleRunbook("ready")
	ready.Status.Conditions = readyCond()

	cases := []struct {
		rb    *v1alpha1.Runbook
		state string
	}{
		{checking, stateBeingChecked},
		{resume, stateBeingChecked},
		{notReady, stateNotReady},
		{suspended, stateSuspended},
		{paused, statePaused},
		{ready, stateReady},
	}
	for _, tc := range cases {
		got, _ := runbookState(tc.rb)
		if got != tc.state {
			t.Errorf("%s: got %s want %s", tc.rb.Name, got, tc.state)
		}
	}

	store := NewStore()
	store.PutRunbook(paused)
	store.PutRunbook(notReady)
	store.PutRunbook(suspended)
	view := BuildOverview("", 10, store.Snapshot(now), now)
	if len(view.Attention) != 3 || view.Attention[0].Name != "not-ready" || view.Attention[1].Name != "paused" || view.Attention[2].Name != "suspended" {
		t.Fatalf("attention order: %+v", view.Attention)
	}
}

func TestPagesAndSecurity(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := filledStore(now)
	rb := sampleRunbook("clean")
	rb.Spec.Job.Script = "echo secret-script"
	rb.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "echo secret-script"}
	rb.Status.Conditions = readyCond()
	store.PutRunbook(rb)
	msg := sampleExec("xss", "clean", v1alpha1.PhaseFailed, now)
	msg.Status.Message = "<script>alert(1)</script>\n<a href=\"http://evil.example\">link</a>"
	store.PutExecution(msg)
	srv := testServer(t, store, now)

	for _, path := range []string{"/", "/executions", "/executions/ok-1", "/runbooks", "/runbooks/clean", "/static/ui.css", "/static/ui.js"} {
		rec := request(t, srv, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Errorf("%s status %d", path, rec.Code)
		}
		assertHeaders(t, rec)
		if strings.Contains(rec.Body.String(), "secret-script") {
			t.Errorf("%s leaked script", path)
		}
		if strings.Contains(rec.Body.String(), "http://") || strings.Contains(rec.Body.String(), "https://") {
			t.Errorf("%s loads another server", path)
		}
	}

	empty := testServer(t, NewStore(), now)
	for _, path := range []string{"/", "/executions", "/runbooks"} {
		if rec := request(t, empty, http.MethodGet, path); rec.Code != http.StatusOK {
			t.Errorf("empty %s status %d", path, rec.Code)
		}
	}

	xss := get(t, srv, "/executions/xss", http.StatusOK)
	if strings.Contains(xss, "<script>alert(1)</script>") || strings.Contains(xss, `<a href="http://evil.example">`) {
		t.Fatalf("message was not escaped: %s", xss)
	}
	if !strings.Contains(xss, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("escaped script missing")
	}

	for _, path := range []string{"/", "/executions", "/executions/ok-1", "/runbooks", "/runbooks/clean", "/missing"} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			rec := request(t, srv, method, path)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s = %d", method, path, rec.Code)
			}
		}
	}

	if rec := request(t, srv, http.MethodGet, "/executions/missing"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "retention") {
		t.Fatalf("missing execution: %d %s", rec.Code, rec.Body.String())
	}
	if rec := request(t, srv, http.MethodGet, "/runbooks/missing"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing runbook: %d", rec.Code)
	}
	if rec := request(t, srv, http.MethodGet, "/nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path: %d", rec.Code)
	}
}

func TestFiveThousandExecutions(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := NewStore()
	store.MarkReady(now)
	rb := sampleRunbook("clean")
	rb.Status.Conditions = readyCond()
	store.PutRunbook(rb)
	for i := 0; i < 5000; i++ {
		store.PutExecution(sampleExec(fmt.Sprintf("ex-%04d", i), "clean", v1alpha1.PhaseSucceeded, now.Add(-time.Duration(i)*time.Second)))
	}
	srv := testServer(t, store, now)
	start := time.Now()
	body := get(t, srv, "/executions?page=2", http.StatusOK)
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("list took %s", time.Since(start))
	}
	if !strings.Contains(body, "page 2 of 100") {
		t.Fatalf("paging: %s", body)
	}
	if rec := request(t, srv, http.MethodGet, "/"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
}

func TestControllerAndStaleData(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := filledStore(now)
	holder := "controller-0"
	renewed := metav1.NewMicroTime(now.Add(-10 * time.Second))
	store.SetLease(&coordinationv1.Lease{Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder, RenewTime: &renewed}}, now, false)
	srv := testServer(t, store, now)
	if !strings.Contains(get(t, srv, "/", http.StatusOK), "Controller: Running") {
		t.Fatal("expected running")
	}

	old := metav1.NewMicroTime(now.Add(-45 * time.Second))
	store.SetLease(&coordinationv1.Lease{Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder, RenewTime: &old}}, now, false)
	if !strings.Contains(get(t, srv, "/", http.StatusOK), "Controller: Not responding") {
		t.Fatal("expected not responding")
	}

	store.SetLease(nil, now, true)
	store.NoteWatchError(now.Add(-31 * time.Second))
	store.NoteWatchError(now)
	body := get(t, srv, "/", http.StatusOK)
	if !strings.Contains(body, "Controller: Unknown") || !strings.Contains(body, "Data may be out of date") {
		t.Fatalf("stale page: %s", body)
	}
	if !strings.Contains(body, "ok-1") {
		t.Fatal("last data missing")
	}
}

func TestHealth(t *testing.T) {
	store := NewStore()
	srv, err := NewServer(store, "prod", 10)
	if err != nil {
		t.Fatal(err)
	}
	health := srv.HealthHandler()
	rec := httptest.NewRecorder()
	health.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ready before load = %d", rec.Code)
	}
	store.MarkReady(time.Now())
	rec = httptest.NewRecorder()
	health.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ready after load = %d", rec.Code)
	}
	store.NoteWatchError(time.Now().Add(-time.Minute))
	rec = httptest.NewRecorder()
	health.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatal("readyz must keep passing")
	}
}

func TestRefreshScript(t *testing.T) {
	raw, err := assets.ReadFile("static/ui.js")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{"10000", "fetch(location.href", `"status"`, `"stale"`, `"content"`, "not a Bookrunner page"} {
		if !strings.Contains(text, want) {
			t.Fatalf("refresh script missing %s", want)
		}
	}
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	body := get(t, testServer(t, filledStore(now), now), "/", http.StatusOK)
	for _, id := range []string{`id="status"`, `id="stale"`, `id="content"`} {
		if !strings.Contains(body, id) {
			t.Fatalf("page missing %s", id)
		}
	}
}

func TestWatchErrorSurvivesEventsAndAPIChecks(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := filledStore(now)
	store.NoteWatchError(now.Add(-31 * time.Second))
	store.NoteWatchError(now)
	before := store.Snapshot(now).LastUpdate
	store.PutExecution(sampleExec("later", "clean", v1alpha1.PhaseSucceeded, now))
	store.MarkAPIOK(now)
	if !store.Snapshot(now).Stale {
		t.Fatal("event or API check cleared the watch failure")
	}
	if !store.Snapshot(now).LastUpdate.Equal(before) {
		t.Fatal("event or API check moved the data time while a watch was failing")
	}
	if store.Snapshot(now.Add(91 * time.Second)).Stale {
		t.Fatal("watch failure did not clear after 90 seconds without an error")
	}
}

func TestDataTimeFollowsSuccessfulChecks(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	store := filledStore(now)
	later := now.Add(3 * time.Hour)
	store.MarkAPIOK(later)
	if !store.Snapshot(later).LastUpdate.Equal(later) {
		t.Fatalf("quiet cluster kept data time %s", store.Snapshot(later).LastUpdate)
	}

	store.NoteWatchError(later.Add(10 * time.Second))
	store.PutExecution(sampleExec("during", "clean", v1alpha1.PhaseSucceeded, later))
	store.MarkAPIOK(later.Add(20 * time.Second))
	if !store.Snapshot(later.Add(20 * time.Second)).LastUpdate.Equal(later) {
		t.Fatal("data time moved after a watch error")
	}
	if store.Snapshot(later.Add(41 * time.Second)).Stale {
		t.Fatal("a single watch error showed the notice")
	}

	store.NoteWatchError(later.Add(40 * time.Second))
	if !store.Snapshot(later.Add(40 * time.Second)).Stale {
		t.Fatal("watch errors lasting 30 seconds did not show the notice")
	}
	recovered := later.Add(40*time.Second + 90*time.Second)
	store.MarkAPIOK(recovered)
	if !store.Snapshot(recovered).LastUpdate.Equal(recovered) {
		t.Fatal("data time did not move after the watch had been fine for 90 seconds")
	}
}

func TestStaticListingIsNotFound(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	rec := request(t, testServer(t, filledStore(now), now), http.MethodGet, "/static/")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/static/ = %d", rec.Code)
	}
}

func TestTimesIncludeDate(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	body := get(t, testServer(t, filledStore(now), now), "/executions", http.StatusOK)
	if !strings.Contains(body, "2027-01-01") {
		t.Fatalf("date missing: %s", body)
	}
}

func TestCacheTransformStripsScript(t *testing.T) {
	rb := sampleRunbook("clean")
	rb.Spec.Job.Script = "echo secret-script"
	rb.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "echo secret-script"}
	out, err := CacheTransform(rb)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(*v1alpha1.Runbook)
	if got.Spec.Job.Script != "" {
		t.Fatal("cache still holds the script")
	}
	if _, ok := got.Annotations["kubectl.kubernetes.io/last-applied-configuration"]; ok {
		t.Fatal("cache still holds last-applied-configuration")
	}
}

func TestRunbookScopeAndLimits(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	rb := sampleRunbook("clean")
	rb.Status.Conditions = readyCond()
	rb.Spec.Policy.Scope.IncludedNamespaces = []v1alpha1.NamePattern{"*"}
	rb.Spec.Policy.Scope.ExcludedNamespaces = []v1alpha1.NamePattern{"kube-system"}
	rb.Spec.Policy.Scope.IncludedResources = []v1alpha1.ResourceMatch{{Kind: "Deployment", Namespace: "payments"}, {Kind: "Deployment", Name: "payments"}}
	rb.Spec.Policy.Scope.ExcludedResources = []v1alpha1.ResourceMatch{{Kind: "DaemonSet"}}
	rb.Spec.Policy.Scope.NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"team": "payments"}}
	zero := int32(0)
	rb.Spec.Policy.PauseAfterFailures = &zero
	rb.Spec.Policy.ResolveWithin = "10m"
	store := NewStore()
	store.PutRunbook(rb)
	body := get(t, testServer(t, store, now), "/runbooks/clean", http.StatusOK)
	for _, want := range []string{"excluded namespaces kube-system", "included resources Deployment payments/*, Deployment */payments", "excluded resources DaemonSet", "team=payments", "Pause after: off", "Resolve within: 10m", `Ready</span>: `} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func filledStore(now time.Time) *Store {
	store := NewStore()
	store.MarkReady(now)
	rb := sampleRunbook("clean")
	rb.Status.Conditions = readyCond()
	store.PutRunbook(rb)
	ok := sampleExec("ok-1", "clean", v1alpha1.PhaseSucceeded, now.Add(-time.Hour))
	ok.Status.Resolved = &v1alpha1.Resolved{Mode: v1alpha1.ModeDryRun, Target: v1alpha1.Target{Namespace: "payments", Name: "api"}}
	failed := sampleExec("failed-1", "clean", v1alpha1.PhaseFailed, now.Add(-2*time.Hour))
	failed.Status.Resolved = &v1alpha1.Resolved{Mode: v1alpha1.ModeAuto, Target: v1alpha1.Target{Namespace: "payments", Name: "api"}}
	auto := sampleExec("auto-1", "clean", v1alpha1.PhaseSucceeded, now.Add(-3*time.Hour))
	auto.Status.Resolved = &v1alpha1.Resolved{Mode: v1alpha1.ModeAuto, Target: v1alpha1.Target{Namespace: "payments", Name: "api"}}
	dry := sampleExec("dry-1", "clean", v1alpha1.PhaseSucceeded, now.Add(-4*time.Hour))
	dry.Status.Resolved = &v1alpha1.Resolved{Mode: v1alpha1.ModeDryRun, Target: v1alpha1.Target{Namespace: "payments", Name: "api"}}
	old := sampleExec("old-1", "clean", v1alpha1.PhaseSucceeded, now.Add(-48*time.Hour))
	store.PutExecution(ok)
	store.PutExecution(failed)
	store.PutExecution(auto)
	store.PutExecution(dry)
	store.PutExecution(old)
	return store
}

func sampleRunbook(name string) *v1alpha1.Runbook {
	return &v1alpha1.Runbook{
		ObjectMeta: metav1.ObjectMeta{Name: name, Generation: 1},
		Spec: v1alpha1.RunbookSpec{
			Description: "sample",
			Owner:       "platform",
			Job:         v1alpha1.RunbookJob{Image: "example:dev", ClusterRoleName: "rb-clean", Script: "echo hi"},
			Policy: v1alpha1.Policy{
				Mode:              v1alpha1.ModeAuto,
				AllowedRequesters: []v1alpha1.Requester{"admin"},
				Scope:             v1alpha1.Scope{IncludedNamespaces: []v1alpha1.NamePattern{"*"}},
			},
			Target: v1alpha1.Target{Kind: "Deployment", Namespace: "payments", Name: "api"},
		},
	}
}

func sampleExec(name, runbook, phase string, created time.Time) *v1alpha1.RunbookExecution {
	return &v1alpha1.RunbookExecution{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(created)},
		Spec: v1alpha1.RunbookExecutionSpec{
			RunbookRef: runbook,
			Trigger:    v1alpha1.Trigger{Source: "manual", RequestedBy: "admin"},
		},
		Status: v1alpha1.RunbookExecutionStatus{Phase: phase, Reason: v1alpha1.ReasonCompleted},
	}
}

func outcomeExec(name, runbook, mode, result string, created time.Time) *v1alpha1.RunbookExecution {
	exec := sampleExec(name, runbook, v1alpha1.PhaseSucceeded, created)
	exec.Status.Resolved = &v1alpha1.Resolved{Mode: mode, Target: v1alpha1.Target{Namespace: "payments", Name: "api"}}
	exec.Status.Outcome = &v1alpha1.Outcome{Result: result, DecidedAt: metav1.NewTime(created)}
	return exec
}

func readyCond() []metav1.Condition {
	return []metav1.Condition{{Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: 1, Reason: v1alpha1.ReasonReady}}
}

func testServer(t *testing.T, store *Store, now time.Time) http.Handler {
	t.Helper()
	srv, err := NewServer(store, "prod-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	srv.Now = func() time.Time { return now }
	return srv.Handler()
}

func get(t *testing.T, handler http.Handler, path string, status int) string {
	t.Helper()
	rec := request(t, handler, http.MethodGet, path)
	if rec.Code != status {
		t.Fatalf("%s status %d body %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func request(t *testing.T, handler http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Header().Get("Content-Security-Policy") != headerCSP {
		t.Errorf("csp = %q", rec.Header().Get("Content-Security-Policy"))
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("nosniff missing")
	}
	if rec.Header().Get("Referrer-Policy") != "same-origin" {
		t.Error("referrer missing")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("cache-control missing")
	}
}

func TestParseQueryKeepsRepeatedPhase(t *testing.T) {
	q := ParseQuery(url.Values{"phase": []string{"Failed", "Rejected", "Nope"}})
	if len(q.Phases) != 2 {
		t.Fatalf("phases = %v", q.Phases)
	}
}
