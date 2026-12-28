package trigger

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestWebhookResponses(t *testing.T) {
	srv, kube := testServer(t)
	handler := srv.Handler()

	t.Run("unauthorized", func(t *testing.T) {
		rec := post(handler, "", samplePayload("BookrunnerTest", "fp-1", time.Now()))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("invalid json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/webhook/alertmanager", bytes.NewBufferString("{"))
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("created and exists", func(t *testing.T) {
		body := samplePayload("BookrunnerTest", "fp-create", time.Now())
		if rec := post(handler, "secret", body); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if rec := post(handler, "secret", body); rec.Code != http.StatusOK {
			t.Fatalf("second status = %d", rec.Code)
		}
		var list v1alpha1.RunbookExecutionList
		if err := kube.List(context.Background(), &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 1 {
			t.Fatalf("executions = %d", len(list.Items))
		}
	})
	t.Run("resolved", func(t *testing.T) {
		payload := samplePayload("BookrunnerTest", "fp-resolved", time.Now())
		payload = bytes.ReplaceAll(payload, []byte(`"firing"`), []byte(`"resolved"`))
		if rec := post(handler, "secret", payload); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("internal", func(t *testing.T) {
		body := samplePayload("BookrunnerTest", "fp-internal", time.Now())
		body = bytes.ReplaceAll(body, []byte(`"alertname":"BookrunnerTest"`), []byte(`"alertname":"BookrunnerTest","bookrunner_internal":"true"`))
		if rec := post(handler, "secret", body); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("too old", func(t *testing.T) {
		if rec := post(handler, "secret", samplePayload("BookrunnerTest", "fp-old", time.Now().Add(-2*time.Hour))); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("no route", func(t *testing.T) {
		if rec := post(handler, "secret", samplePayload("Other", "fp-none", time.Now())); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("missing fingerprint", func(t *testing.T) {
		if rec := post(handler, "secret", samplePayload("BookrunnerTest", "", time.Now())); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("previous token", func(t *testing.T) {
		if rec := post(handler, "previous", samplePayload("BookrunnerTest", "fp-prev", time.Now())); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("request too large", func(t *testing.T) {
		body := bytes.Repeat([]byte("a"), maxRequestBytes+1)
		if rec := post(handler, "secret", body); rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("several alerts", func(t *testing.T) {
		payload := map[string]any{
			"alerts": []map[string]any{
				{
					"status":      "firing",
					"fingerprint": "fp-multi-1",
					"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
					"labels":      map[string]string{"alertname": "BookrunnerTest", "namespace": "default"},
				},
				{
					"status":      "firing",
					"fingerprint": "fp-multi-2",
					"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
					"labels":      map[string]string{"alertname": "Other", "namespace": "default"},
				},
			},
		}
		raw, _ := json.Marshal(payload)
		if rec := post(handler, "secret", raw); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		var list v1alpha1.RunbookExecutionList
		if err := kube.List(context.Background(), &list); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, item := range list.Items {
			if item.Spec.Trigger.CorrelationID == "fp-multi-1" {
				found = true
			}
			if item.Spec.Trigger.CorrelationID == "fp-multi-2" {
				t.Fatal("unmatched alert should not create an execution")
			}
		}
		if !found {
			t.Fatal("matching alert in a mixed request was not created")
		}
	})
}

func TestHealthAndReady(t *testing.T) {
	srv, _ := testServer(t)
	handler := srv.HealthHandler()
	for _, path := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
	}
	empty := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	empty.HealthHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz without routes = %d", rec.Code)
	}
}

func TestEmptyMatchDoesNotMatch(t *testing.T) {
	if matchRoute(Route{Name: "catch-all"}, map[string]string{"alertname": "Anything"}) {
		t.Fatal("a route with no match must not accept an alert")
	}
}

func TestOwnerRouteDoesNotMatchWithoutOwner(t *testing.T) {
	dir := t.TempDir()
	routes := filepath.Join(dir, "routes.yaml")
	token := filepath.Join(dir, "token")
	content := []byte(`
version: v1alpha1
maxAlertAge: 1h
routes:
  - name: owner
    source: alertmanager
    match:
      alertname: BookrunnerPodTest
      owner.kind: Deployment
    runbook: sample-sleep
    params:
      RB_NAMESPACE: { from: namespace }
      RB_NAME: { from: owner.name }
`)
	if err := os.WriteFile(routes, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "lonely", Namespace: "default"}},
	).Build()
	srv := &Server{Client: kube, Reader: kube, RoutesPath: routes, TokenPath: token}
	if err := srv.LoadInitial(); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"alerts": []map[string]any{{
			"status":      "firing",
			"fingerprint": "fp-owner",
			"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
			"labels":      map[string]string{"alertname": "BookrunnerPodTest", "namespace": "default", "pod": "lonely"},
		}},
	}
	raw, _ := json.Marshal(payload)
	if rec := post(srv.Handler(), "secret", raw); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var list v1alpha1.RunbookExecutionList
	if err := kube.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Fatalf("unowned pod created %d executions", len(list.Items))
	}
}

func TestOwnerRouteWithoutPodLabelDoesNotFailWebhook(t *testing.T) {
	dir := t.TempDir()
	routes := filepath.Join(dir, "routes.yaml")
	token := filepath.Join(dir, "token")
	content := []byte(`
version: v1alpha1
maxAlertAge: 1h
routes:
  - name: owner
    source: alertmanager
    match:
      alertname: BookrunnerPodTest
      owner.kind: Deployment
    runbook: sample-sleep
    params:
      RB_NAMESPACE: { from: namespace }
      RB_NAME: { from: owner.name }
  - name: sample
    source: alertmanager
    match:
      alertname: BookrunnerTest
    runbook: sample-success
    params:
      RB_NAMESPACE: { from: namespace }
`)
	if err := os.WriteFile(routes, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	kube := fake.NewClientBuilder().WithScheme(scheme).Build()
	srv := &Server{Client: kube, Reader: kube, RoutesPath: routes, TokenPath: token}
	if err := srv.LoadInitial(); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"alerts": []map[string]any{
			{
				"status":      "firing",
				"fingerprint": "fp-missing-pod",
				"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
				"labels":      map[string]string{"alertname": "BookrunnerPodTest", "namespace": "default"},
			},
			{
				"status":      "firing",
				"fingerprint": "fp-after-missing-pod",
				"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
				"labels":      map[string]string{"alertname": "BookrunnerTest", "namespace": "default"},
			},
		},
	}
	raw, _ := json.Marshal(payload)
	if rec := post(srv.Handler(), "secret", raw); rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var list v1alpha1.RunbookExecutionList
	if err := kube.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Spec.Trigger.CorrelationID != "fp-after-missing-pod" {
		t.Fatalf("executions = %#v", list.Items)
	}
}

func TestExplainAlertmanager(t *testing.T) {
	srv, kube := testServer(t)
	handler := srv.Handler()

	t.Run("unauthorized", func(t *testing.T) {
		rec := postPath(handler, "/explain/alertmanager", "", samplePayload("BookrunnerTest", "fp-explain-auth", time.Now()))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("invalid json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/explain/alertmanager", bytes.NewBufferString("{"))
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	t.Run("matched without creating", func(t *testing.T) {
		starts := time.Now().UTC()
		body := samplePayload("BookrunnerTest", "fp-explain", starts)
		rec := postPath(handler, "/explain/alertmanager", "secret", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Alerts []AlertExplanation `json:"alerts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Alerts) != 1 {
			t.Fatalf("alerts = %d", len(payload.Alerts))
		}
		got := payload.Alerts[0]
		if got.Result != explainMatched || got.Route != "sample" || got.Runbook != "sample-success" {
			t.Fatalf("explanation = %+v", got)
		}
		if got.Params["RB_NAMESPACE"] != "default" {
			t.Fatalf("params = %#v", got.Params)
		}
		if got.ExecutionName != ExecutionName("sample-success", "fp-explain", starts) {
			t.Fatalf("executionName = %s", got.ExecutionName)
		}
		if !got.WouldCreate {
			t.Fatal("expected wouldCreate")
		}
		var list v1alpha1.RunbookExecutionList
		if err := kube.List(context.Background(), &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 0 {
			t.Fatalf("explain created %d executions", len(list.Items))
		}
	})
	t.Run("no route and missing value", func(t *testing.T) {
		rec := postPath(handler, "/explain/alertmanager", "secret", samplePayload("Other", "fp-explain-none", time.Now()))
		got := decodeExplain(t, rec)
		if got.Result != resultNoRoute {
			t.Fatalf("result = %s", got.Result)
		}

		payload := map[string]any{
			"alerts": []map[string]any{{
				"status":      "firing",
				"fingerprint": "fp-explain-missing",
				"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
				"labels":      map[string]string{"alertname": "BookrunnerTest"},
			}},
		}
		raw, _ := json.Marshal(payload)
		got = decodeExplain(t, postPath(handler, "/explain/alertmanager", "secret", raw))
		if got.Result != resultMissingValue || got.MissingParam != "RB_NAMESPACE" || got.MissingField != "namespace" {
			t.Fatalf("missing = %+v", got)
		}
	})
	t.Run("already exists", func(t *testing.T) {
		body := samplePayload("BookrunnerTest", "fp-explain-exists", time.Now())
		if rec := post(handler, "secret", body); rec.Code != http.StatusOK {
			t.Fatalf("create status = %d", rec.Code)
		}
		got := decodeExplain(t, postPath(handler, "/explain/alertmanager", "secret", body))
		if !got.ExecutionExists || got.WouldCreate {
			t.Fatalf("exists = %+v", got)
		}
	})
	t.Run("mixed alerts", func(t *testing.T) {
		payload := map[string]any{
			"alerts": []map[string]any{
				{
					"status":      "firing",
					"fingerprint": "fp-explain-mix-1",
					"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
					"labels":      map[string]string{"alertname": "BookrunnerTest", "namespace": "default"},
				},
				{
					"status":      "firing",
					"fingerprint": "fp-explain-mix-2",
					"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
					"labels":      map[string]string{"alertname": "Other", "namespace": "default"},
				},
			},
		}
		raw, _ := json.Marshal(payload)
		rec := postPath(handler, "/explain/alertmanager", "secret", raw)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
		}
		var decoded struct {
			Alerts []AlertExplanation `json:"alerts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded.Alerts) != 2 {
			t.Fatalf("alerts = %d", len(decoded.Alerts))
		}
		if decoded.Alerts[0].Result != explainMatched || decoded.Alerts[1].Result != resultNoRoute {
			t.Fatalf("mixed = %+v", decoded.Alerts)
		}
		var list v1alpha1.RunbookExecutionList
		if err := kube.List(context.Background(), &list); err != nil {
			t.Fatal(err)
		}
		for _, item := range list.Items {
			if item.Spec.Trigger.CorrelationID == "fp-explain-mix-1" || item.Spec.Trigger.CorrelationID == "fp-explain-mix-2" {
				t.Fatal("explain created an execution")
			}
		}
	})
}

func TestExplainOwnerLookup(t *testing.T) {
	dir := t.TempDir()
	routes := filepath.Join(dir, "routes.yaml")
	token := filepath.Join(dir, "token")
	content := []byte(`
version: v1alpha1
maxAlertAge: 1h
routes:
  - name: owner
    source: alertmanager
    match:
      alertname: BookrunnerPodTest
      owner.kind: Deployment
    runbook: sample-sleep
    params:
      RB_NAMESPACE: { from: namespace }
      RB_NAME: { from: owner.name }
`)
	if err := os.WriteFile(routes, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	controller := true
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-abc", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", Controller: &controller}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-abc-1", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc", Controller: &controller}}}},
	).Build()
	srv := &Server{Client: kube, Reader: kube, RoutesPath: routes, TokenPath: token}
	if err := srv.LoadInitial(); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"alerts": []map[string]any{{
			"status":      "firing",
			"fingerprint": "fp-explain-owner",
			"startsAt":    time.Now().UTC().Format(time.RFC3339Nano),
			"labels":      map[string]string{"alertname": "BookrunnerPodTest", "namespace": "default", "pod": "web-abc-1"},
		}},
	}
	raw, _ := json.Marshal(payload)
	got := decodeExplain(t, postPath(srv.Handler(), "/explain/alertmanager", "secret", raw))
	if got.Result != explainMatched || got.Owner == nil || got.Owner.Kind != "Deployment" || got.Owner.Name != "web" {
		t.Fatalf("owner explanation = %+v", got)
	}
	if got.Params["RB_NAME"] != "web" || got.Params["RB_NAMESPACE"] != "default" {
		t.Fatalf("params = %#v", got.Params)
	}
}

func decodeExplain(t *testing.T, rec *httptest.ResponseRecorder) AlertExplanation {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Alerts []AlertExplanation `json:"alerts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Alerts) != 1 {
		t.Fatalf("alerts = %d", len(payload.Alerts))
	}
	return payload.Alerts[0]
}

func TestInvalidRoutesStopStartupAndReloadKeepsLastValid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "routes.yaml")
	if err := os.WriteFile(path, []byte("version: v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := &Server{RoutesPath: path}
	if err := srv.LoadInitial(); err == nil {
		t.Fatal("invalid routes should fail startup")
	}
	emptyMatch := []byte(`
version: v1alpha1
routes:
  - name: catch-all
    source: alertmanager
    runbook: sample-success
`)
	if err := os.WriteFile(path, emptyMatch, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.LoadInitial(); err == nil {
		t.Fatal("a route with no match should fail startup")
	}

	good := []byte(`
version: v1alpha1
maxAlertAge: 1h
routes:
  - name: sample
    source: alertmanager
    match:
      alertname: BookrunnerTest
    runbook: sample-success
    params:
      RB_NAMESPACE: { from: namespace }
`)
	if err := os.WriteFile(path, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.LoadInitial(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("version: nope\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	srv.ReloadIfChanged()
	if srv.current() == nil || len(srv.current().Routes) != 1 {
		t.Fatal("reload should keep the last valid routes")
	}
}

func TestOwnerLookup(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	controller := true
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-abc", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", Controller: &controller}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-abc-1", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc", Controller: &controller}}}},
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "default"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", Controller: &controller}}}},
		&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "node", Namespace: "default"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "node-1", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "DaemonSet", Name: "node", Controller: &controller}}}},
		&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "default"}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "nightly-1", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "nightly", Controller: &controller}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "nightly-1-x", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "nightly-1", Controller: &controller}}}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "once", Namespace: "default"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "once-x", Namespace: "default", OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "once", Controller: &controller}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "lonely", Namespace: "default"}},
	).Build()

	cases := []struct {
		pod  string
		kind string
		name string
	}{
		{"web-abc-1", "Deployment", "web"},
		{"db-0", "StatefulSet", "db"},
		{"node-1", "DaemonSet", "node"},
		{"nightly-1-x", "CronJob", "nightly"},
		{"once-x", "Job", "once"},
	}
	for _, tt := range cases {
		got, err := LookupOwner(context.Background(), kube, "default", tt.pod)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || got.Kind != tt.kind || got.Name != tt.name {
			t.Fatalf("%s -> %+v, want %s/%s", tt.pod, got, tt.kind, tt.name)
		}
	}
	got, err := LookupOwner(context.Background(), kube, "default", "lonely")
	if err != nil || got != nil {
		t.Fatalf("unowned pod = %+v %v", got, err)
	}
	got, err = LookupOwner(context.Background(), kube, "default", "missing")
	if err != nil || got != nil {
		t.Fatalf("missing pod = %+v %v", got, err)
	}
}

func TestExecutionName(t *testing.T) {
	starts := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	got := ExecutionName("sample.success", "fp", starts)
	if got != ExecutionName("sample.success", "fp", starts) {
		t.Fatal("name should be deterministic")
	}
	if len(got) > 63 {
		t.Fatalf("name too long: %s", got)
	}
}

func testServer(t *testing.T) (*Server, client.Client) {
	t.Helper()
	dir := t.TempDir()
	routes := filepath.Join(dir, "routes.yaml")
	token := filepath.Join(dir, "token")
	prev := filepath.Join(dir, "token-previous")
	content := []byte(`
version: v1alpha1
maxAlertAge: 1h
routes:
  - name: sample
    source: alertmanager
    match:
      alertname: BookrunnerTest
    runbook: sample-success
    params:
      RB_NAMESPACE: { from: namespace }
`)
	if err := os.WriteFile(routes, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prev, []byte("previous\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	kube := fake.NewClientBuilder().WithScheme(scheme).Build()
	srv := &Server{Client: kube, Reader: kube, RoutesPath: routes, TokenPath: token, PrevPath: prev}
	if err := srv.LoadInitial(); err != nil {
		t.Fatal(err)
	}
	return srv, kube
}

func samplePayload(alertname, fingerprint string, starts time.Time) []byte {
	payload := map[string]any{
		"alerts": []map[string]any{{
			"status":      "firing",
			"fingerprint": fingerprint,
			"startsAt":    starts.UTC().Format(time.RFC3339Nano),
			"labels": map[string]string{
				"alertname": alertname,
				"namespace": "default",
			},
		}},
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func post(handler http.Handler, token string, body []byte) *httptest.ResponseRecorder {
	return postPath(handler, "/webhook/alertmanager", token, body)
}

func postPath(handler http.Handler, path, token string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestConfiguredNamespaceAndIdentity(t *testing.T) {
	srv, kube := testServer(t)
	srv.Namespace = "custom-ns"
	srv.RequestedBy = "system:serviceaccount:custom-ns:bookrunner-trigger"
	if rec := post(srv.Handler(), "secret", samplePayload("BookrunnerTest", "fp-ns", time.Now())); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var list v1alpha1.RunbookExecutionList
	if err := kube.List(context.Background(), &list, client.InNamespace("custom-ns")); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("executions in custom-ns = %d", len(list.Items))
	}
	if got := list.Items[0].Spec.Trigger.RequestedBy; got != srv.RequestedBy {
		t.Fatalf("requestedBy = %q", got)
	}
}
