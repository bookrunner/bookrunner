package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestParseConfig(t *testing.T) {
	cfg, err := parseConfig([]byte("version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: https://portal.example.com/hooks\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Receivers) != 1 {
		t.Fatalf("receivers = %d", len(cfg.Receivers))
	}
	if _, err := parseConfig([]byte("version: v1\nreceivers:\n  - name: portal\n    type: webhook\n    url: https://x\n"), nil); err == nil {
		t.Fatal("expected invalid version")
	}
	if _, err := parseConfig([]byte("version: v1alpha1\nreceivers:\n  - name: slack\n    type: slack\n    url: https://hooks.slack.com/x\n"), nil); err == nil {
		t.Fatal("expected slack url to be refused")
	}
	if _, err := parseConfig([]byte("version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: http://portal\n"), nil); err == nil {
		t.Fatal("expected http without allowHTTP to be refused")
	}
}

func TestSignatureExample(t *testing.T) {
	body := []byte(`{"version":"v1","event":"finished","id":"3f0c5a52-0d6e-4c55-9d0e-0b6a5a1f7f11-finished"}`)
	got := signBody("example-key", body)
	want := "sha256=c701782fc47015e0e026a4dcd8d73535e3bc387ee63a1d81de1bf2bf5fd12311"
	if got != want {
		t.Fatalf("signature = %s", got)
	}
}

func TestSlackLines(t *testing.T) {
	code := int32(1)
	cases := []struct {
		event pendingEvent
		want  string
	}{
		{pendingEvent{kind: "finished", phase: "Succeeded", runbookName: "restart-workload", targetKind: "Deployment", targetNS: "payments", targetName: "api", mode: "Auto", duration: "14s"}, "Succeeded: restart-workload on Deployment payments/api (Auto, 14s)"},
		{pendingEvent{kind: "finished", phase: "Succeeded", runbookName: "restart-workload"}, "Succeeded: restart-workload"},
		{pendingEvent{kind: "finished", phase: "Succeeded", runbookName: "restart-workload", paramText: "RB_NAME=api", duration: "14s"}, "Succeeded: restart-workload with RB_NAME=api (14s)"},
		{pendingEvent{kind: "finished", phase: "Skipped", runbookName: "restart-workload", targetKind: "Deployment", targetNS: "payments", targetName: "api", mode: "Auto", duration: "3s"}, "Nothing to do: restart-workload on Deployment payments/api (Auto, 3s)"},
		{pendingEvent{kind: "finished", phase: "Failed", runbookName: "restart-workload", targetKind: "Deployment", targetNS: "payments", targetName: "api", mode: "Auto", duration: "5m0s", reason: "Timeout", exitCode: &code}, "Failed: restart-workload on Deployment payments/api (Auto, 5m0s). Timeout, exit code 1"},
		{pendingEvent{kind: "finished", phase: "Failed", runbookName: "restart-workload", targetKind: "Deployment", targetNS: "payments", targetName: "api", mode: "Auto", reason: "ImagePullFailed"}, "Failed: restart-workload on Deployment payments/api (Auto). ImagePullFailed"},
		{pendingEvent{kind: "finished", phase: "Rejected", runbookName: "restart-workload", paramText: "RB_NAME=api, RB_NAMESPACE=payments", reason: "LimitReached"}, "Rejected: restart-workload with RB_NAME=api, RB_NAMESPACE=payments. LimitReached"},
		{pendingEvent{kind: "finished", phase: "Expired", runbookName: "restart-workload", reason: "AlertResolved"}, "Expired: restart-workload. AlertResolved"},
		{pendingEvent{kind: "finished", phase: "Rejected", runbookName: "restart-workload", reason: "TotalLimitReached", count: 180}, "180 runs of restart-workload rejected: TotalLimitReached"},
		{pendingEvent{kind: "outcome", outcome: "Resolved", runbookName: "restart-workload", targetKind: "Deployment", targetNS: "payments", targetName: "api", clearAfter: "2m25s"}, "Alert cleared 2m25s after restart-workload on Deployment payments/api"},
		{pendingEvent{kind: "outcome", outcome: "Resolved", runbookName: "restart-workload", targetKind: "Deployment", targetNS: "payments", targetName: "api", clearedDuring: true}, "Alert cleared during restart-workload on Deployment payments/api"},
		{pendingEvent{kind: "outcome", outcome: "NotResolved", runbookName: "restart-workload", targetKind: "Deployment", targetNS: "payments", targetName: "api", resolveWithin: "15m"}, "Alert did not clear within 15m after restart-workload on Deployment payments/api"},
		{pendingEvent{kind: "outcome", outcome: "AlreadyResolved", runbookName: "restart-workload"}, "Alert had already cleared before restart-workload"},
		{pendingEvent{kind: "paused", runbookName: "restart-workload", owner: "platform"}, "Paused: restart-workload. Owner: platform"},
		{pendingEvent{kind: "resumed", runbookName: "restart-workload", reason: "SpecChanged"}, "Resumed: restart-workload, because it was changed"},
		{pendingEvent{kind: "resumed", runbookName: "restart-workload", reason: "Resumed"}, "Resumed: restart-workload, on request"},
	}
	for _, tc := range cases {
		if got := slackLine(tc.event); got != tc.want {
			t.Fatalf("got %q want %q", got, tc.want)
		}
		if got := slackText("prod-1", tc.event); got != "[prod-1] "+tc.want {
			t.Fatalf("cluster text = %q", got)
		}
	}
	escaped := slackText("", pendingEvent{kind: "finished", phase: "Succeeded", runbookName: "rb", message: "<!channel>"})
	if escaped != "Succeeded: rb\n&lt;!channel&gt;" {
		t.Fatalf("escaped = %q", escaped)
	}
}

func TestWebhookSendsFinishedAndOutcome(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	t.Setenv("https_proxy", "http://127.0.0.1:1")
	var mu sync.Mutex
	var events []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg Message
		if err := json.Unmarshal(body, &msg); err != nil {
			t.Errorf("json: %v", err)
		}
		mu.Lock()
		events = append(events, msg.Event)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")
	kube := fakeClient(t, finishedExec("ex-1", true), sampleRB())
	n := testNotifier(kube, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = n.Start(ctx) }()
	waitEvents(t, &mu, &events, []string{"finished", "outcome"})

	var exec v1alpha1.RunbookExecution
	if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: "ex-1"}, &exec); err != nil {
		t.Fatal(err)
	}
	if exec.Status.Notifications["portal"].Finished != "Sent" || exec.Status.Notifications["portal"].Outcome != "Sent" {
		t.Fatalf("record = %+v", exec.Status.Notifications)
	}
}

func TestOldEventsAreIgnoredUntilSeen(t *testing.T) {
	now := time.Date(2027, 1, 12, 5, 0, 0, 0, time.UTC)
	exec := finishedExec("old", false)
	finished := metav1.NewTime(now.Add(-2 * time.Hour))
	exec.Status.FinishedAt = &finished
	cfg, err := parseConfig([]byte("version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: https://example.com\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	due, drop := collectEvents(now, cfg.Receivers[0], cfg, []v1alpha1.RunbookExecution{*exec}, []v1alpha1.Runbook{*sampleRB()}, map[string]struct{}{}, map[string]int{})
	if len(due) != 0 || len(drop) != 0 {
		t.Fatalf("due=%d drop=%d", len(due), len(drop))
	}
	seen := map[string]struct{}{string(exec.UID) + "-finished": {}}
	due, drop = collectEvents(now, cfg.Receivers[0], cfg, []v1alpha1.RunbookExecution{*exec}, []v1alpha1.Runbook{*sampleRB()}, seen, map[string]int{})
	if len(due) != 0 || len(drop) != 1 {
		t.Fatalf("seen old event due=%d drop=%d", len(due), len(drop))
	}
}

func TestOutcomeSendsWhenFinishedIsTooOld(t *testing.T) {
	now := time.Date(2027, 1, 12, 6, 0, 0, 0, time.UTC)
	exec := finishedExec("late", true)
	finished := metav1.NewTime(now.Add(-2 * time.Hour))
	exec.Status.FinishedAt = &finished
	decided := metav1.NewTime(now.Add(-5 * time.Minute))
	exec.Status.Outcome.DecidedAt = decided
	cfg, _ := parseConfig([]byte("version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: https://example.com\n"), nil)
	due, _ := collectEvents(now, cfg.Receivers[0], cfg, []v1alpha1.RunbookExecution{*exec}, []v1alpha1.Runbook{*sampleRB()}, map[string]struct{}{}, map[string]int{})
	if len(due) != 1 || due[0].kind != "outcome" {
		t.Fatalf("due = %+v", due)
	}
}

func TestSlackGroupsRejectedRuns(t *testing.T) {
	now := time.Now().UTC()
	var due []pendingEvent
	for i := 0; i < 3; i++ {
		due = append(due, pendingEvent{
			key:         string(rune('a' + i)),
			kind:        "finished",
			phase:       "Rejected",
			reason:      "TotalLimitReached",
			runbookName: "restart-workload",
			eventTime:   now.Add(-6 * time.Minute),
			count:       1,
		})
	}
	got := slackBatch(due, now)
	if len(got) != 1 || got[0].count != 3 {
		t.Fatalf("batch = %+v", got)
	}
}

func TestMissingCRDStopsAfterOneMessage(t *testing.T) {
	var mu sync.Mutex
	var count int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		count++
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")
	kube := pruneClient{Client: fakeClient(t, finishedExec("ex-1", false), sampleRB())}
	n := testNotifier(kube, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = n.Start(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := count
		mu.Unlock()
		if got > 1 {
			t.Fatalf("sent %d messages with CRDs that drop notifications", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	got := count
	mu.Unlock()
	if got != 1 {
		t.Fatalf("sent %d messages, want 1", got)
	}
}

type pruneClient struct {
	client.Client
}

func (c pruneClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	stripNotifications(obj)
	return nil
}

func (c pruneClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := c.Client.List(ctx, list, opts...); err != nil {
		return err
	}
	switch items := list.(type) {
	case *v1alpha1.RunbookExecutionList:
		for i := range items.Items {
			items.Items[i].Status.Notifications = nil
		}
	case *v1alpha1.RunbookList:
		for i := range items.Items {
			items.Items[i].Status.Notifications = nil
		}
	}
	return nil
}

func (c pruneClient) Status() client.StatusWriter {
	return pruneStatus{StatusWriter: c.Client.Status()}
}

func stripNotifications(obj client.Object) {
	switch item := obj.(type) {
	case *v1alpha1.RunbookExecution:
		item.Status.Notifications = nil
	case *v1alpha1.Runbook:
		item.Status.Notifications = nil
	}
}

type pruneStatus struct {
	client.StatusWriter
}

func (w pruneStatus) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	if err := w.StatusWriter.Patch(ctx, obj, patch, opts...); err != nil {
		return err
	}
	switch item := obj.(type) {
	case *v1alpha1.RunbookExecution:
		item.Status.Notifications = nil
	case *v1alpha1.Runbook:
		item.Status.Notifications = nil
	}
	return nil
}

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.Runbook{}, &v1alpha1.RunbookExecution{}).WithObjects(objs...).Build()
}

func testNotifier(kube client.Client, dir string) *Notifier {
	return &Notifier{
		Client:      kube,
		Namespace:   "runbooks",
		ConfigDir:   dir,
		SecretDir:   dir,
		PollEvery:   50 * time.Millisecond,
		ReloadEvery: 50 * time.Millisecond,
	}
}

func writeConfig(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "notifications.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sampleRB() *v1alpha1.Runbook {
	return &v1alpha1.Runbook{
		ObjectMeta: metav1.ObjectMeta{Name: "restart-workload", Namespace: "runbooks", UID: "rb-uid"},
		Spec:       v1alpha1.RunbookSpec{Owner: "platform", Policy: v1alpha1.Policy{Mode: "Auto"}},
	}
}

func finishedExec(name string, withOutcome bool) *v1alpha1.RunbookExecution {
	finished := metav1.Now()
	started := metav1.NewTime(finished.Add(-14 * time.Second))
	exec := &v1alpha1.RunbookExecution{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "runbooks", UID: types.UID(name + "-uid")},
		Spec: v1alpha1.RunbookExecutionSpec{
			RunbookRef: "restart-workload",
			Trigger:    v1alpha1.Trigger{Source: "manual", RequestedBy: "alice"},
		},
		Status: v1alpha1.RunbookExecutionStatus{
			Phase:      v1alpha1.PhaseSucceeded,
			Reason:     "Completed",
			Message:    "ok",
			StartedAt:  &started,
			FinishedAt: &finished,
			Resolved: &v1alpha1.Resolved{
				RunbookGeneration: 1,
				Mode:              "Auto",
				Target:            v1alpha1.Target{Namespace: "payments", Kind: "Deployment", Name: "api"},
				ResolveWithin:     "15m",
			},
		},
	}
	if withOutcome {
		exec.Status.Outcome = &v1alpha1.Outcome{Result: v1alpha1.OutcomeResolved, DecidedAt: finished}
	}
	return exec
}

func waitEvents(t *testing.T, mu *sync.Mutex, events *[]string, want []string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := append([]string(nil), (*events)...)
		mu.Unlock()
		if len(got) >= len(want) {
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("events = %v", got)
				}
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("events = %v", *events)
}
