package trigger

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	resultCreated      = "created"
	resultExists       = "exists"
	resultResolved     = "resolved"
	resultInternal     = "internal"
	resultTooOld       = "too_old"
	resultNoRoute      = "no_route"
	resultMissingValue = "missing_value"
	resultRefused      = "refused"
	resultError        = "error"
	maxRequestBytes    = 1 << 20
)

// Server is the Alertmanager webhook.
type Server struct {
	// Namespace is where executions are created. Empty means "runbooks".
	Namespace string
	// RequestedBy is the trigger identity recorded on each execution. Empty
	// means the default service account in bookrunner-system.
	RequestedBy string
	Client      client.Client
	Reader      client.Reader
	RoutesPath  string
	TokenPath   string
	PrevPath    string
	Now         func() time.Time

	mu     sync.RWMutex
	config *Config
	mtime  time.Time
}

type webhook struct {
	Alerts []alert `json:"alerts"`
}

type alert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Fingerprint string            `json:"fingerprint"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
}

func (s *Server) LoadInitial() error {
	cfg, err := LoadRoutes(s.RoutesPath)
	if err != nil {
		return err
	}
	s.setConfig(cfg)
	initRouteCounters(cfg)
	setRoutesValid(true)
	return nil
}

func (s *Server) ReloadIfChanged() {
	info, err := os.Stat(s.RoutesPath)
	if err != nil {
		setRoutesValid(false)
		return
	}
	s.mu.RLock()
	same := !info.ModTime().After(s.mtime)
	s.mu.RUnlock()
	if same {
		return
	}
	cfg, err := LoadRoutes(s.RoutesPath)
	if err != nil {
		log.Printf("keeping last valid routes: %v", err)
		setRoutesValid(false)
		return
	}
	s.setConfig(cfg)
	initRouteCounters(cfg)
	setRoutesValid(true)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/alertmanager", s.handleWebhook)
	mux.HandleFunc("/explain/alertmanager", s.handleExplain)
	return mux
}

func (s *Server) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if s.current() == nil {
			http.Error(w, "routes not loaded", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	s.handleAlertRequest(w, r, false)
}

func (s *Server) handleExplain(w http.ResponseWriter, r *http.Request) {
	s.handleAlertRequest(w, r, true)
}

func (s *Server) handleAlertRequest(w http.ResponseWriter, r *http.Request, explain bool) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.ReloadIfChanged()
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var payload webhook
	if err := json.Unmarshal(body, &payload); err != nil || payload.Alerts == nil {
		http.Error(w, "invalid Alertmanager JSON", http.StatusBadRequest)
		return
	}
	retry := false
	explained := make([]AlertExplanation, 0, len(payload.Alerts))
	for _, item := range payload.Alerts {
		result, err := s.evaluateAlert(r.Context(), item)
		if err != nil {
			retry = true
			if !explain {
				countAlert(result.Route, resultError)
			}
			continue
		}
		if explain {
			explained = append(explained, result)
			continue
		}
		if err := s.applyAlert(r.Context(), item, result); err != nil {
			retry = true
		}
	}
	if retry {
		http.Error(w, "temporary API error", http.StatusServiceUnavailable)
		return
	}
	if explain {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"alerts": explained})
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) applyAlert(ctx context.Context, item alert, result AlertExplanation) error {
	switch result.Result {
	case resultResolved:
		return s.applyResolved(ctx, item)
	case resultInternal:
		countAlert("", resultInternal)
		return nil
	case resultTooOld:
		countAlert("", resultTooOld)
		return nil
	case resultNoRoute:
		countAlert("", resultNoRoute)
		log.Printf("no matching route")
		return nil
	case resultMissingValue:
		countAlert(result.Route, resultMissingValue)
		log.Printf("%s", result.Message)
		return nil
	case explainMatched:
		if result.ExecutionExists {
			countAlert(result.Route, resultExists)
			return nil
		}
	default:
		return fmt.Errorf("unknown alert result %s", result.Result)
	}

	params := map[string]v1alpha1.ParamValue{}
	for name, value := range result.Params {
		params[name] = v1alpha1.ParamValue(value)
	}
	exec := &v1alpha1.RunbookExecution{
		ObjectMeta: metav1.ObjectMeta{
			Name:      result.ExecutionName,
			Namespace: s.namespace(),
		},
	}
	if validLabelValue(item.Fingerprint) && !item.StartsAt.IsZero() {
		exec.Labels = map[string]string{v1alpha1.LabelAlertFingerprint: item.Fingerprint}
		exec.Annotations = map[string]string{v1alpha1.AnnotationAlertStartsAt: formatAlertTime(item.StartsAt)}
	}
	exec.Spec = v1alpha1.RunbookExecutionSpec{
		RunbookRef: result.Runbook,
		Params:     params,
		Trigger: v1alpha1.Trigger{
			Source:        "alertmanager",
			RequestedBy:   s.requestedBy(),
			CorrelationID: item.Fingerprint,
		},
	}
	err := s.Client.Create(ctx, exec)
	if apierrors.IsAlreadyExists(err) {
		countAlert(result.Route, resultExists)
		return nil
	}
	if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
		countAlert(result.Route, resultRefused)
		log.Printf("execution refused: %v", err)
		return nil
	}
	if err != nil {
		countAlert(result.Route, resultError)
		return err
	}
	countAlert(result.Route, resultCreated)
	return nil
}

func (s *Server) NeedsOwnerLookup(cfg *Config, route Route, values map[string]string) bool {
	if !cfg.NeedsOwner(route) {
		return false
	}
	for key, want := range route.Match {
		if key == "owner.kind" || key == "owner.name" {
			continue
		}
		if values[key] != want {
			return false
		}
	}
	return true
}

func (s *Server) authorized(r *http.Request) bool {
	header := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return false
	}
	for _, path := range []string{s.TokenPath, s.PrevPath} {
		if path == "" {
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(string(want))), []byte(token)) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) current() *Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.config
}

func (s *Server) setConfig(cfg *Config) {
	info, _ := os.Stat(s.RoutesPath)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.config = cfg
	if info != nil {
		s.mtime = info.ModTime()
	}
}

func (s *Server) reader() client.Reader {
	if s.Reader != nil {
		return s.Reader
	}
	return s.Client
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) namespace() string {
	if s.Namespace != "" {
		return s.Namespace
	}
	return "runbooks"
}

func (s *Server) requestedBy() string {
	if s.RequestedBy != "" {
		return s.RequestedBy
	}
	return "system:serviceaccount:bookrunner-system:bookrunner-trigger"
}
