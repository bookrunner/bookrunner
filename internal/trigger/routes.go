package trigger

import (
	"fmt"
	"os"
	"time"

	"sigs.k8s.io/yaml"
)

// RouteFile is the on-disk route configuration.
type RouteFile struct {
	Version     string  `json:"version"`
	MaxAlertAge string  `json:"maxAlertAge"`
	Routes      []Route `json:"routes"`
}

// Route maps matching alerts to a runbook.
type Route struct {
	Name    string            `json:"name"`
	Source  string            `json:"source"`
	Match   map[string]string `json:"match"`
	Runbook string            `json:"runbook"`
	Params  map[string]Param  `json:"params"`
}

// Param is either a fixed value or a field lookup.
type Param struct {
	From  string `json:"from,omitempty"`
	Value string `json:"value,omitempty"`
}

// Config is a validated route file.
type Config struct {
	MaxAlertAge time.Duration
	Routes      []Route
}

func LoadRoutes(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseRoutes(raw)
}

func ParseRoutes(raw []byte) (*Config, error) {
	var file RouteFile
	if err := yaml.UnmarshalStrict(raw, &file); err != nil {
		return nil, err
	}
	if file.Version != "v1alpha1" {
		return nil, fmt.Errorf("version must be v1alpha1")
	}
	age := time.Hour
	if file.MaxAlertAge != "" {
		parsed, err := time.ParseDuration(file.MaxAlertAge)
		if err != nil {
			return nil, fmt.Errorf("maxAlertAge is invalid: %w", err)
		}
		age = parsed
	}
	seen := map[string]struct{}{}
	for _, route := range file.Routes {
		if route.Name == "" || route.Runbook == "" || route.Source == "" {
			return nil, fmt.Errorf("route name, source and runbook are required")
		}
		if len(route.Match) == 0 {
			return nil, fmt.Errorf("route %s must set at least one match", route.Name)
		}
		if _, ok := seen[route.Name]; ok {
			return nil, fmt.Errorf("duplicate route name %s", route.Name)
		}
		seen[route.Name] = struct{}{}
		for key, param := range route.Params {
			if (param.From == "") == (param.Value == "") {
				return nil, fmt.Errorf("route %s param %s must set exactly one of from or value", route.Name, key)
			}
		}
	}
	return &Config{MaxAlertAge: age, Routes: file.Routes}, nil
}

func (c *Config) NeedsOwner(route Route) bool {
	for key := range route.Match {
		if key == "owner.kind" || key == "owner.name" {
			return true
		}
	}
	for _, param := range route.Params {
		if param.From == "owner.kind" || param.From == "owner.name" {
			return true
		}
	}
	return false
}

func matchRoute(route Route, values map[string]string) bool {
	if len(route.Match) == 0 {
		return false
	}
	for key, want := range route.Match {
		if values[key] != want {
			return false
		}
	}
	return true
}
