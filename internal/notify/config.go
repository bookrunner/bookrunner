package notify

import (
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

const (
	configFile = "notifications.yaml"
	caFile     = "ca.crt"
)

var receiverName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// Config is the notifications.yaml file.
type Config struct {
	Version   string     `json:"version"`
	Receivers []Receiver `json:"receivers"`
	Rules     []Rule     `json:"rules,omitempty"`
	raw       []byte
	ca        []byte
	pool      *x509.CertPool
}

// Receiver is one webhook or Slack destination.
type Receiver struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	URL       string `json:"url,omitempty"`
	AllowHTTP bool   `json:"allowHTTP,omitempty"`
	ProxyURL  string `json:"proxyUrl,omitempty"`
}

// Rule selects events for receivers.
type Rule struct {
	Match     Match    `json:"match,omitempty"`
	Events    []string `json:"events,omitempty"`
	Phases    []string `json:"phases,omitempty"`
	Receivers []string `json:"receivers"`
}

// Match compares owner, runbook and mode exactly.
type Match struct {
	Owner   string `json:"owner,omitempty"`
	Runbook string `json:"runbook,omitempty"`
	Mode    string `json:"mode,omitempty"`
}

func loadConfig(dir string) (*Config, bool, error) {
	path := filepath.Join(dir, configFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, true, err
	}
	ca, _ := os.ReadFile(filepath.Join(dir, caFile))
	cfg, err := parseConfig(raw, ca)
	if err != nil {
		return nil, true, err
	}
	return cfg, true, nil
}

func parseConfig(raw, ca []byte) (*Config, error) {
	var cfg Config
	if err := yaml.UnmarshalStrict(raw, &cfg); err != nil {
		return nil, err
	}
	if cfg.Version != "v1alpha1" {
		return nil, fmt.Errorf("version must be v1alpha1")
	}
	if len(cfg.Receivers) == 0 || len(cfg.Receivers) > 20 {
		return nil, fmt.Errorf("receivers must contain 1 to 20 entries")
	}
	seen := map[string]Receiver{}
	for _, recv := range cfg.Receivers {
		if !receiverName.MatchString(recv.Name) || len(recv.Name) > 40 {
			return nil, fmt.Errorf("invalid receiver name %q", recv.Name)
		}
		if _, ok := seen[recv.Name]; ok {
			return nil, fmt.Errorf("duplicate receiver %q", recv.Name)
		}
		switch recv.Type {
		case "webhook":
			if recv.URL != "" {
				if err := checkURL(recv.URL, recv.AllowHTTP, false); err != nil {
					return nil, fmt.Errorf("receiver %s: %w", recv.Name, err)
				}
			}
		case "slack":
			if recv.URL != "" {
				return nil, fmt.Errorf("receiver %s: slack url must come from the Secret", recv.Name)
			}
			if recv.AllowHTTP {
				return nil, fmt.Errorf("receiver %s: allowHTTP is only for webhook", recv.Name)
			}
		default:
			return nil, fmt.Errorf("receiver %s: unknown type %q", recv.Name, recv.Type)
		}
		if recv.ProxyURL != "" {
			if _, err := url.Parse(recv.ProxyURL); err != nil {
				return nil, fmt.Errorf("receiver %s: invalid proxyUrl", recv.Name)
			}
		}
		seen[recv.Name] = recv
	}
	for _, rule := range cfg.Rules {
		if len(rule.Receivers) == 0 {
			return nil, fmt.Errorf("rule receivers are required")
		}
		for _, name := range rule.Receivers {
			if _, ok := seen[name]; !ok {
				return nil, fmt.Errorf("unknown receiver %q", name)
			}
		}
		for _, event := range rule.Events {
			if !knownEvent(event) {
				return nil, fmt.Errorf("unknown event %q", event)
			}
		}
		for _, phase := range rule.Phases {
			if !finalPhase(phase) {
				return nil, fmt.Errorf("unknown phase %q", phase)
			}
		}
	}
	cfg.raw = append([]byte(nil), raw...)
	cfg.ca = append([]byte(nil), ca...)
	if len(bytesTrim(ca)) > 0 {
		pool, err := certPool(ca)
		if err != nil {
			return nil, err
		}
		cfg.pool = pool
	}
	return &cfg, nil
}

func checkURL(raw string, allowHTTP, slack bool) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("invalid URL")
	}
	if parsed.User != nil {
		return fmt.Errorf("URL must not contain a user name or password")
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		if slack || !allowHTTP {
			return fmt.Errorf("http URL is not allowed")
		}
		return nil
	default:
		return fmt.Errorf("URL must use https")
	}
}

func certPool(ca []byte) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("ca.crt contains no valid certificate")
	}
	return pool, nil
}

func knownEvent(event string) bool {
	switch event {
	case "finished", "outcome", "paused", "resumed":
		return true
	default:
		return false
	}
}

func finalPhase(phase string) bool {
	switch phase {
	case "Succeeded", "Skipped", "Failed", "Rejected", "Expired":
		return true
	default:
		return false
	}
}

func bytesTrim(value []byte) []byte {
	return []byte(strings.TrimSpace(string(value)))
}

func readSecret(dir, key string) string {
	if dir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func sameConfig(a, b *Config) bool {
	if a == nil || b == nil {
		return a == b
	}
	return string(a.raw) == string(b.raw) && string(a.ca) == string(b.ca)
}
