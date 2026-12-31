package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
)

func TestWithoutConfigNothingIsSent(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	kube := fakeClient(t, finishedExec("ex-1", false), sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	time.Sleep(200 * time.Millisecond)
	if count.Load() != 0 {
		t.Fatalf("sent %d messages without configuration", count.Load())
	}
}

func TestInvalidConfigAtStartupAndLater(t *testing.T) {
	var events []string
	var mu sync.Mutex
	srv := captureEvents(t, &mu, &events)

	dir := t.TempDir()
	writeConfig(t, dir, "version: v0\nreceivers: []\n")
	kube := fakeClient(t, finishedExec("ex-1", false), sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	time.Sleep(150 * time.Millisecond)
	if metricPresent(t, "bookrunner_notifications_config_valid") && gaugeValue(t, configValid) != 0 {
		t.Fatal("invalid startup config should set config_valid to 0")
	}

	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")
	waitEvents(t, &mu, &events, []string{"finished"})

	writeConfig(t, dir, "not: valid: yaml: [")
	time.Sleep(200 * time.Millisecond)
	if gaugeValue(t, configValid) != 0 {
		t.Fatal("later invalid config should set config_valid to 0")
	}
	mu.Lock()
	got := len(events)
	mu.Unlock()
	if got != 1 {
		t.Fatalf("last valid config should stay in use, events=%d", got)
	}
}

func TestConfigCanChangeWithoutRestart(t *testing.T) {
	var first, second []string
	var mu1, mu2 sync.Mutex
	a := captureEvents(t, &mu1, &first)
	b := captureEvents(t, &mu2, &second)

	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+a.URL+"\n    allowHTTP: true\n")
	kube := fakeClient(t, finishedExec("ex-1", false), sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	waitEvents(t, &mu1, &first, []string{"finished"})

	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: other\n    type: webhook\n    url: "+b.URL+"\n    allowHTTP: true\n")
	waitEvents(t, &mu2, &second, []string{"finished"})

	if err := os.Remove(filepath.Join(dir, "notifications.yaml")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !metricPresent(t, "bookrunner_notifications_config_valid") && !metricPresent(t, "bookrunner_notifications_oldest_pending_seconds") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("metrics remained after the configuration was removed")
}

func TestSecondReceiverIsNotBlocked(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(down.Close)
	var events []string
	var mu sync.Mutex
	up := captureEvents(t, &mu, &events)

	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: down\n    type: webhook\n    url: "+down.URL+"\n    allowHTTP: true\n  - name: up\n    type: webhook\n    url: "+up.URL+"\n    allowHTTP: true\n")
	kube := fakeClient(t, finishedExec("ex-1", false), sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	waitEvents(t, &mu, &events, []string{"finished"})
}

func TestRestartKeepsUnsentEvents(t *testing.T) {
	var events []string
	var mu sync.Mutex
	srv := captureEvents(t, &mu, &events)
	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")
	exec := finishedExec("ex-1", true)
	kube := fakeClient(t, exec, sampleRB())

	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	waitEvents(t, &mu, &events, []string{"finished", "outcome"})
	stop()

	n = testNotifier(kube, dir)
	stop = startNotifier(t, n)
	defer stop()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	got := append([]string(nil), events...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("restart resent events: %v", got)
	}
}

func TestRetryAndDropResponses(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		n := hits.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		if strings.Contains(string(body), `"name":"drop-me"`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")
	drop := finishedExec("drop-me", false)
	keep := finishedExec("keep-me", false)
	kube := fakeClient(t, drop, keep, sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var dropped, kept v1alpha1.RunbookExecution
		_ = kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: "drop-me"}, &dropped)
		_ = kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: "keep-me"}, &kept)
		if dropped.Status.Notifications["portal"].Finished == "Dropped" && kept.Status.Notifications["portal"].Finished == "Sent" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("500 did not retry or 400 was not dropped")
}

func TestRetryAfterDoesNotExtendHour(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)

	clock := &fakeClock{now: time.Now().UTC()}
	exec := finishedExec("ex-1", false)
	finished := metav1.NewTime(clock.Now().Add(-50 * time.Minute))
	exec.Status.FinishedAt = &finished
	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")
	kube := fakeClient(t, exec, sampleRB())
	n := testNotifier(kube, dir)
	n.Now = clock.Now
	stop := startNotifier(t, n)
	defer stop()
	time.Sleep(150 * time.Millisecond)
	clock.Add(20 * time.Minute)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var got v1alpha1.RunbookExecution
		if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: "ex-1"}, &got); err != nil {
			t.Fatal(err)
		}
		if got.Status.Notifications["portal"].Finished == "Dropped" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("event was not dropped after one hour during Retry-After")
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(redirect.Close)

	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+redirect.URL+"\n    allowHTTP: true\n")
	kube := fakeClient(t, finishedExec("ex-1", false), sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	time.Sleep(250 * time.Millisecond)
	if followed.Load() != 0 {
		t.Fatal("redirect was followed")
	}
	var got v1alpha1.RunbookExecution
	if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: "ex-1"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Notifications["portal"].Finished == "Sent" {
		t.Fatal("redirect was treated as success")
	}
}

func TestSecretsStayOutOfLogs(t *testing.T) {
	buf := &syncBuffer{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	dir := t.TempDir()
	secretURL := "http://127.0.0.1:1/hooks/secret-url-token"
	if err := os.WriteFile(filepath.Join(dir, "portal"), []byte(secretURL), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "portal.token"), []byte("secret-bearer-token"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "portal.hmac"), []byte("secret-hmac-key"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    allowHTTP: true\n")
	kube := fakeClient(t, finishedExec("ex-1", false), sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	time.Sleep(250 * time.Millisecond)
	stop()
	logs := buf.String()
	for _, secret := range []string{secretURL, "secret-url-token", "secret-bearer-token", "secret-hmac-key"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("log contains secret %q: %s", secret, logs)
		}
	}
}

func TestCustomCAIsAccepted(t *testing.T) {
	certPEM, keyPEM := selfSignedCert(t)
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	var mu sync.Mutex
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg Message
		_ = json.Unmarshal(body, &msg)
		mu.Lock()
		events = append(events, msg.Event)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{tlsCert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n")
	kube := fakeClient(t, finishedExec("ex-1", false), sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	waitEvents(t, &mu, &events, []string{"finished"})
}

func TestSlackHTTPURLIsNeverUsed(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "slack"), []byte(srv.URL), 0o644); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: slack\n    type: slack\n")
	kube := fakeClient(t, finishedExec("ex-1", false), sampleRB())
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	time.Sleep(200 * time.Millisecond)
	if count.Load() != 0 {
		t.Fatal("http Slack URL was used")
	}
}

func TestPauseAndResumeTwice(t *testing.T) {
	var events []string
	var mu sync.Mutex
	srv := captureEvents(t, &mu, &events)
	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")

	rb := sampleRB()
	kube := fakeClient(t, rb)
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()

	setPaused(t, kube, rb.Name, true, "ConsecutiveFailures", time.Now().UTC())
	waitEvents(t, &mu, &events, []string{"paused"})
	setPaused(t, kube, rb.Name, false, "Resumed", time.Now().UTC().Add(time.Second))
	waitEvents(t, &mu, &events, []string{"paused", "resumed"})
	setPaused(t, kube, rb.Name, true, "ConsecutiveFailures", time.Now().UTC().Add(2*time.Second))
	waitEvents(t, &mu, &events, []string{"paused", "resumed", "paused"})
	setPaused(t, kube, rb.Name, false, "SpecChanged", time.Now().UTC().Add(3*time.Second))
	waitEvents(t, &mu, &events, []string{"paused", "resumed", "paused", "resumed"})
}

func TestNeverPausedSendsNoResume(t *testing.T) {
	var events []string
	var mu sync.Mutex
	srv := captureEvents(t, &mu, &events)
	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")
	rb := pausedRB(false, "SpecChanged")
	kube := fakeClient(t, rb)
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	got := len(events)
	mu.Unlock()
	if got != 0 {
		t.Fatalf("sent %v", events)
	}
}

func TestSlackGroupFailedWriteDoesNotResend(t *testing.T) {
	var texts []string
	var mu sync.Mutex
	dir := t.TempDir()
	srv := slackTLSServer(t, dir, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		texts = append(texts, payload["text"].(string))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	if err := os.WriteFile(filepath.Join(dir, "slack"), []byte(srv.URL), 0o644); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: slack\n    type: slack\n")
	objs := []client.Object{sampleRB()}
	for i := 0; i < 5; i++ {
		exec := finishedExec("rej-"+string(rune('a'+i)), false)
		exec.Status.Phase = v1alpha1.PhaseRejected
		exec.Status.Reason = "TotalLimitReached"
		finished := metav1.NewTime(time.Now().Add(-6 * time.Minute))
		exec.Status.FinishedAt = &finished
		objs = append(objs, exec)
	}
	kube := &failSecondPatch{Client: fakeClient(t, objs...)}
	n := testNotifier(kube, dir)
	n.SecretDir = dir
	stop := startNotifier(t, n)
	defer stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := append([]string(nil), texts...)
		mu.Unlock()
		if len(got) > 1 {
			t.Fatalf("slack messages = %v", got)
		}
		if len(got) == 1 && strings.Contains(got[0], "5 runs of restart-workload rejected") {
			time.Sleep(200 * time.Millisecond)
			mu.Lock()
			again := len(texts)
			mu.Unlock()
			if again != 1 {
				t.Fatalf("slack messages = %v", texts)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("slack messages = %v", texts)
}

func TestSlackRateLimitAndGrouping(t *testing.T) {
	var times []time.Time
	var texts []string
	var mu sync.Mutex
	dir := t.TempDir()
	srv := slackTLSServer(t, dir, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		times = append(times, time.Now())
		texts = append(texts, payload["text"].(string))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	if err := os.WriteFile(filepath.Join(dir, "slack"), []byte(srv.URL), 0o644); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: slack\n    type: slack\n")
	objs := []client.Object{sampleRB(), finishedExec("ok-1", false), finishedExec("ok-2", false)}
	kube := fakeClient(t, objs...)
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := len(texts)
		mu.Unlock()
		if got >= 2 {
			mu.Lock()
			gap := times[1].Sub(times[0])
			mu.Unlock()
			if gap < time.Second {
				t.Fatalf("slack interval %s", gap)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("slack texts = %v", texts)
}

func TestRejectedRunsGroupOnSlack(t *testing.T) {
	var webhook atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhook.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(hook.Close)
	var texts []string
	var mu sync.Mutex
	dir := t.TempDir()
	slack := slackTLSServer(t, dir, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		texts = append(texts, payload["text"].(string))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	if err := os.WriteFile(filepath.Join(dir, "chat"), []byte(slack.URL), 0o644); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+hook.URL+"\n    allowHTTP: true\n  - name: chat\n    type: slack\n")
	objs := []client.Object{sampleRB()}
	for i := 0; i < 180; i++ {
		exec := finishedExec("rej-"+itoa(i), false)
		exec.Status.Phase = v1alpha1.PhaseRejected
		exec.Status.Reason = "TotalLimitReached"
		finished := metav1.NewTime(time.Now().Add(-6 * time.Minute))
		exec.Status.FinishedAt = &finished
		objs = append(objs, exec)
	}
	kube := fakeClient(t, objs...)
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	waitUntil(t, 8*time.Second, func() bool { return webhook.Load() == 180 })
	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(texts) == 1 && strings.Contains(texts[0], "180 runs of restart-workload rejected")
	})
	stop()

	n = testNotifier(kube, dir)
	stop = startNotifier(t, n)
	defer stop()
	time.Sleep(250 * time.Millisecond)
	if webhook.Load() != 180 {
		t.Fatalf("webhook resent after restart: %d", webhook.Load())
	}
	mu.Lock()
	got := len(texts)
	mu.Unlock()
	if got != 1 {
		t.Fatalf("slack messages after restart = %d", got)
	}
}

func TestOldCRDMetricStaysInvalid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	writeConfig(t, dir, "version: v1alpha1\nreceivers:\n  - name: portal\n    type: webhook\n    url: "+srv.URL+"\n    allowHTTP: true\n")
	kube := pruneClient{Client: fakeClient(t, finishedExec("ex-1", false), sampleRB())}
	n := testNotifier(kube, dir)
	stop := startNotifier(t, n)
	defer stop()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if metricPresent(t, "bookrunner_notifications_config_valid") && gaugeValue(t, configValid) == 0 {
			time.Sleep(200 * time.Millisecond)
			if gaugeValue(t, configValid) != 0 {
				t.Fatal("reload set config_valid back to 1 while a receiver was blocked")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("config_valid did not stay 0")
}

func TestSlackCutsByCharacters(t *testing.T) {
	msg := strings.Repeat("ä", 3001)
	got := slackText("", pendingEvent{kind: "finished", phase: "Succeeded", runbookName: "rb", message: msg})
	if strings.Contains(got, "\uFFFD") {
		t.Fatal("cut split a character")
	}
	line := strings.SplitN(got, "\n", 2)[1]
	if len([]rune(line)) != 3000 {
		t.Fatalf("cut length = %d", len([]rune(line)))
	}
	params := sortedParamText(map[string]string{"RB_NAME": strings.Repeat("ö", 101)})
	if params != "RB_NAME="+strings.Repeat("ö", 100) {
		t.Fatalf("params = %q", params)
	}
}

func TestSlackGroupDropsOnlyOldMember(t *testing.T) {
	now := time.Date(2027, 1, 12, 6, 0, 0, 0, time.UTC)
	cfg, err := parseConfig([]byte("version: v1alpha1\nreceivers:\n  - name: slack\n    type: slack\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var execs []v1alpha1.RunbookExecution
	seen := map[string]struct{}{}
	for i, age := range []time.Duration{70 * time.Minute, 10 * time.Minute, 9 * time.Minute} {
		exec := finishedExec("rej-"+itoa(i), false)
		exec.Status.Phase = v1alpha1.PhaseRejected
		exec.Status.Reason = "TotalLimitReached"
		finished := metav1.NewTime(now.Add(-age))
		exec.Status.FinishedAt = &finished
		execs = append(execs, *exec)
		if age > time.Hour {
			seen[string(exec.UID)+"-finished"] = struct{}{}
		}
	}
	due, drop := collectEvents(now, cfg.Receivers[0], cfg, execs, []v1alpha1.Runbook{*sampleRB()}, seen, map[string]int{})
	if len(drop) != 1 || len(due) != 2 {
		t.Fatalf("due=%d drop=%d", len(due), len(drop))
	}
	batch := slackBatch(due, now)
	if len(batch) != 1 || batch[0].count != 2 {
		t.Fatalf("batch = %+v", batch)
	}
}

func TestRecordingKeepsOtherStatus(t *testing.T) {
	exec := finishedExec("ex-1", false)
	kube := fakeClient(t, exec, sampleRB())
	stored, err := recordExecution(context.Background(), kube, exec, "portal", "finished", "Sent")
	if err != nil || !stored {
		t.Fatalf("record: stored=%v err=%v", stored, err)
	}
	var current v1alpha1.RunbookExecution
	if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: "ex-1"}, &current); err != nil {
		t.Fatal(err)
	}
	current.Status.Message = "changed elsewhere"
	if err := kube.Status().Update(context.Background(), &current); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: "ex-1"}, &current); err != nil {
		t.Fatal(err)
	}
	if current.Status.Message != "changed elsewhere" || current.Status.Notifications["portal"].Finished != "Sent" {
		t.Fatalf("status = %+v", current.Status)
	}
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type failSecondPatch struct {
	client.Client
	patches int
	mu      sync.Mutex
}

func (c *failSecondPatch) Status() client.StatusWriter {
	return failSecondStatus{StatusWriter: c.Client.Status(), parent: c}
}

type failSecondStatus struct {
	client.StatusWriter
	parent *failSecondPatch
}

func (w failSecondStatus) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	w.parent.mu.Lock()
	w.parent.patches++
	n := w.parent.patches
	w.parent.mu.Unlock()
	if n == 2 {
		return io.ErrUnexpectedEOF
	}
	return w.StatusWriter.Patch(ctx, obj, patch, opts...)
}

func slackTLSServer(t *testing.T, dir string, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	return srv
}

func captureEvents(t *testing.T, mu *sync.Mutex, events *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg Message
		if err := json.Unmarshal(body, &msg); err != nil {
			t.Errorf("json: %v", err)
		}
		mu.Lock()
		*events = append(*events, msg.Event)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func startNotifier(t *testing.T, n *Notifier) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = n.Start(ctx)
		close(done)
	}()
	return func() {
		cancel()
		<-done
	}
}

func waitUntil(t *testing.T, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func setPaused(t *testing.T, kube client.Client, name string, paused bool, reason string, at time.Time) {
	t.Helper()
	var rb v1alpha1.Runbook
	if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: name}, &rb); err != nil {
		t.Fatal(err)
	}
	status := metav1.ConditionFalse
	if paused {
		status = metav1.ConditionTrue
	}
	rb.Status.Conditions = []metav1.Condition{{
		Type:               v1alpha1.ConditionPaused,
		Status:             status,
		Reason:             reason,
		Message:            reason,
		LastTransitionTime: metav1.NewTime(at),
	}}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := kube.Status().Update(context.Background(), &rb)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "runbooks", Name: name}, &rb); err != nil {
			t.Fatal(err)
		}
		rb.Status.Conditions = []metav1.Condition{{
			Type:               v1alpha1.ConditionPaused,
			Status:             status,
			Reason:             reason,
			Message:            reason,
			LastTransitionTime: metav1.NewTime(at),
		}}
		time.Sleep(10 * time.Millisecond)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func gaugeValue(t *testing.T, gauge prometheus.Gauge) float64 {
	t.Helper()
	var metric dto.Metric
	if err := gauge.Write(&metric); err != nil {
		t.Fatal(err)
	}
	return metric.GetGauge().GetValue()
}

func metricPresent(t *testing.T, name string) bool {
	t.Helper()
	families, err := crmetrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == name {
			return true
		}
	}
	return false
}

func selfSignedCert(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "notify-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return certPEM, keyPEM
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
