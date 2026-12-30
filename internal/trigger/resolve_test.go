package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestResolvedAlertFindsAndAnnotatesRuns(t *testing.T) {
	srv, kube := testServer(t)
	handler := srv.Handler()
	starts := time.Date(2027, 1, 12, 3, 11, 58, 412000000, time.UTC)

	if rec := post(handler, "secret", samplePayload("BookrunnerTest", "b1946ac92492d234", starts)); rec.Code != http.StatusOK {
		t.Fatalf("create status = %d", rec.Code)
	}
	exec := onlyExecution(t, kube)
	if exec.Labels[v1alpha1.LabelAlertFingerprint] != "b1946ac92492d234" {
		t.Fatalf("label = %v", exec.Labels)
	}
	if exec.Annotations[v1alpha1.AnnotationAlertStartsAt] == "" {
		t.Fatal("alert-starts-at missing")
	}

	ends := starts.Add(2 * time.Minute)
	if rec := post(handler, "secret", resolvedPayload("b1946ac92492d234", starts.Add(-time.Minute), ends)); rec.Code != http.StatusOK {
		t.Fatalf("earlier startsAt status = %d", rec.Code)
	}
	got := onlyExecution(t, kube)
	if got.Annotations[v1alpha1.AnnotationAlertResolvedAt] == "" {
		t.Fatal("resolved annotation missing")
	}

	if rec := post(handler, "secret", resolvedPayload("b1946ac92492d234", starts.Add(time.Hour), ends.Add(time.Minute))); rec.Code != http.StatusOK {
		t.Fatalf("later startsAt status = %d", rec.Code)
	}
	again := onlyExecution(t, kube)
	if again.Annotations[v1alpha1.AnnotationAlertResolvedAt] != got.Annotations[v1alpha1.AnnotationAlertResolvedAt] {
		t.Fatal("annotation must be written once")
	}
}

func TestResolvedAlertLeavesNewerOccurrenceAlone(t *testing.T) {
	srv, kube := testServer(t)
	handler := srv.Handler()
	oldStart := time.Date(2027, 1, 12, 3, 0, 0, 0, time.UTC)
	newStart := oldStart.Add(10 * time.Minute)

	if rec := post(handler, "secret", samplePayload("BookrunnerTest", "fp-occ", oldStart)); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := post(handler, "secret", resolvedPayload("fp-occ", oldStart, oldStart.Add(time.Minute))); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := post(handler, "secret", samplePayload("BookrunnerTest", "fp-occ", newStart)); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := post(handler, "secret", resolvedPayload("fp-occ", oldStart, oldStart.Add(2*time.Minute))); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}

	var list v1alpha1.RunbookExecutionList
	if err := kube.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("executions = %d", len(list.Items))
	}
	for _, item := range list.Items {
		starts, ok := parseAlertTime(item.Annotations[v1alpha1.AnnotationAlertStartsAt])
		if !ok {
			t.Fatal("missing starts-at")
		}
		resolved := item.Annotations[v1alpha1.AnnotationAlertResolvedAt]
		if starts.Equal(newStart) && resolved != "" {
			t.Fatal("newer occurrence was annotated by the old resolve")
		}
		if starts.Equal(oldStart) && resolved == "" {
			t.Fatal("old occurrence should keep its annotation")
		}
	}
}

func TestResolvedAlertChecks(t *testing.T) {
	srv, kube := testServer(t)
	handler := srv.Handler()
	starts := time.Now()
	if rec := post(handler, "secret", samplePayload("BookrunnerTest", "fp-old-resolve", starts)); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}

	if rec := post(handler, "secret", resolvedPayload("fp-old-resolve", starts.Add(-2*time.Hour), time.Now())); rec.Code != http.StatusOK {
		t.Fatalf("old resolved status = %d", rec.Code)
	}
	if onlyExecution(t, kube).Annotations[v1alpha1.AnnotationAlertResolvedAt] == "" {
		t.Fatal("resolved alert older than maxAlertAge should still match")
	}

	missing := resolvedPayload("", starts, time.Now())
	if rec := post(handler, "secret", missing); rec.Code != http.StatusOK {
		t.Fatalf("missing fingerprint status = %d", rec.Code)
	}
	invalid := resolvedPayload("bad/fingerprint", starts, time.Now())
	if rec := post(handler, "secret", invalid); rec.Code != http.StatusOK {
		t.Fatalf("invalid fingerprint status = %d", rec.Code)
	}
	noEnd := resolvedPayload("fp-old-resolve", starts, time.Time{})
	if rec := post(handler, "secret", noEnd); rec.Code != http.StatusOK {
		t.Fatalf("missing endsAt status = %d", rec.Code)
	}

	internal, _ := json.Marshal(map[string]any{"alerts": []map[string]any{{
		"status":      "resolved",
		"fingerprint": "fp-internal-resolve",
		"startsAt":    starts.UTC().Format(time.RFC3339Nano),
		"endsAt":      time.Now().UTC().Format(time.RFC3339Nano),
		"labels":      map[string]string{"alertname": "BookrunnerTest", "bookrunner_internal": "true"},
	}}})
	if rec := post(handler, "secret", internal); rec.Code != http.StatusOK {
		t.Fatalf("internal status = %d", rec.Code)
	}

	explain := postPath(handler, "/explain/alertmanager", "secret", resolvedPayload("fp-old-resolve", starts, time.Now().Add(time.Minute)))
	if explain.Code != http.StatusOK {
		t.Fatalf("explain status = %d", explain.Code)
	}
	got := onlyExecution(t, kube)
	if got.Annotations[v1alpha1.AnnotationAlertResolvedAt] == "" {
		t.Fatal("explain must not be required for the earlier resolve")
	}
}

func TestResolvedAlertInvalidFingerprint(t *testing.T) {
	srv, kube := testServer(t)
	handler := srv.Handler()
	starts := time.Now()
	if rec := post(handler, "secret", samplePayload("BookrunnerTest", "fp-valid", starts)); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := post(handler, "secret", resolvedPayload("bad/fingerprint", starts, time.Now())); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if onlyExecution(t, kube).Annotations[v1alpha1.AnnotationAlertResolvedAt] != "" {
		t.Fatal("invalid fingerprint must not annotate a run")
	}
}

func TestResolvedAlertAPIError(t *testing.T) {
	srv, kube := testServer(t)
	srv.Reader = failingReader{Reader: kube}
	handler := srv.Handler()
	starts := time.Now()
	if rec := post(handler, "secret", samplePayload("BookrunnerTest", "fp-err", starts)); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := post(handler, "secret", resolvedPayload("fp-err", starts, starts.Add(time.Minute))); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
	srv.Reader = kube
	if rec := post(handler, "secret", resolvedPayload("fp-err", starts, starts.Add(time.Minute))); rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d", rec.Code)
	}
	if onlyExecution(t, kube).Annotations[v1alpha1.AnnotationAlertResolvedAt] == "" {
		t.Fatal("retry should write the annotation")
	}
}

func resolvedPayload(fingerprint string, starts, ends time.Time) []byte {
	alert := map[string]any{
		"status":      "resolved",
		"fingerprint": fingerprint,
		"startsAt":    starts.UTC().Format(time.RFC3339Nano),
		"labels":      map[string]string{"alertname": "BookrunnerTest", "namespace": "default"},
	}
	if !ends.IsZero() {
		alert["endsAt"] = ends.UTC().Format(time.RFC3339Nano)
	}
	raw, _ := json.Marshal(map[string]any{"alerts": []map[string]any{alert}})
	return raw
}

func onlyExecution(t *testing.T, kube client.Client) *v1alpha1.RunbookExecution {
	t.Helper()
	var list v1alpha1.RunbookExecutionList
	if err := kube.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("executions = %d", len(list.Items))
	}
	return &list.Items[0]
}

type failingReader struct {
	client.Reader
}

func (f failingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return errors.New("list failed")
}
