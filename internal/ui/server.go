package ui

import (
	"bytes"
	"embed"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"
)

//go:embed templates/*.html static/*
var assets embed.FS

const (
	headerCSP = "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
)

// Server renders the read-only pages.
type Server struct {
	Store                   *Store
	ClusterName             string
	MaxConcurrentExecutions int32
	Now                     func() time.Time
	templates               *template.Template
}

func NewServer(store *Store, clusterName string, maxConcurrent int32) (*Server, error) {
	tmpl, err := template.New("").Funcs(template.FuncMap{
		"utc": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.UTC().Format(time.RFC3339)
		},
		"utcStamp": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.UTC().Format("2006-01-02 15:04:05")
		},
		"sentence": Sentence,
		"listPhases": func() []string {
			return []string{"Pending", "Running", "Succeeded", "Skipped", "Failed", "Rejected", "Expired"}
		},
		"hasPhase": func(phases []string, want string) bool {
			for _, phase := range phases {
				if phase == want {
					return true
				}
			}
			return false
		},
	}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	if maxConcurrent <= 0 {
		maxConcurrent = 10
	}
	return &Server{
		Store:                   store,
		ClusterName:             clusterName,
		MaxConcurrentExecutions: maxConcurrent,
		Now:                     func() time.Time { return time.Now().UTC() },
		templates:               tmpl,
	}, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/static/ui.css", s.staticFile)
	mux.HandleFunc("/static/ui.js", s.staticFile)
	mux.HandleFunc("/", s.route)
	return s.secure(mux)
}

func (s *Server) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !s.Store.Ready() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/":
		s.overview(w, r)
	case path == "/executions":
		s.executions(w, r)
	case strings.HasPrefix(path, "/executions/"):
		s.execution(w, r, strings.TrimPrefix(path, "/executions/"))
	case path == "/runbooks":
		s.runbooks(w, r)
	case strings.HasPrefix(path, "/runbooks/"):
		s.runbook(w, r, strings.TrimPrefix(path, "/runbooks/"))
	default:
		s.notFound(w, r, "This page does not exist.")
	}
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	snap := s.Store.Snapshot(now)
	s.render(w, r, "overview.html", BuildOverview(s.ClusterName, s.MaxConcurrentExecutions, snap, now), http.StatusOK)
}

func (s *Server) executions(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	snap := s.Store.Snapshot(now)
	q := ParseQuery(r.URL.Query())
	s.render(w, r, "executions.html", BuildExecutionList(s.ClusterName, snap, q, now), http.StatusOK)
}

func (s *Server) execution(w http.ResponseWriter, r *http.Request, name string) {
	if name == "" || strings.Contains(name, "/") {
		s.notFound(w, r, "This page does not exist.")
		return
	}
	now := s.now()
	snap := s.Store.Snapshot(now)
	view := BuildExecution(s.ClusterName, name, snap, now)
	status := http.StatusOK
	if view.Missing {
		status = http.StatusNotFound
	}
	s.render(w, r, "execution.html", view, status)
}

func (s *Server) runbooks(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	snap := s.Store.Snapshot(now)
	s.render(w, r, "runbooks.html", BuildRunbookList(s.ClusterName, snap, now), http.StatusOK)
}

func (s *Server) runbook(w http.ResponseWriter, r *http.Request, name string) {
	if name == "" || strings.Contains(name, "/") {
		s.notFound(w, r, "This page does not exist.")
		return
	}
	now := s.now()
	snap := s.Store.Snapshot(now)
	view := BuildRunbook(s.ClusterName, name, snap, now)
	status := http.StatusOK
	if view.Missing {
		status = http.StatusNotFound
	}
	s.render(w, r, "runbook.html", view, status)
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request, message string) {
	now := s.now()
	snap := s.Store.Snapshot(now)
	s.render(w, r, "notfound.html", struct {
		Page
		Message string
	}{Page: basePage("Not found", "", s.ClusterName, snap, now), Message: message}, http.StatusNotFound)
}

func (s *Server) staticFile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	body, err := assets.ReadFile(name)
	if err != nil {
		s.notFound(w, r, "This page does not exist.")
		return
	}
	switch {
	case strings.HasSuffix(name, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(name, ".js"):
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data any, status int) {
	var buf bytes.Buffer
	if err := s.templates.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("ui render failed: %s %s", r.Method, r.URL.Path)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", headerCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			log.Printf("ui refused: %s %s", r.Method, r.URL.Path)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("ui panic: %s %s", r.Method, r.URL.Path)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// PageServer returns an HTTP server with the UI limits.
func PageServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}
