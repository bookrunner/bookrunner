package rules

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

var (
	placeholderRE = regexp.MustCompile(`\$\((RB_[A-Z0-9_]+)\)`)
	kindRE        = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	dnsLabelRE    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	dns1123RE     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
)

// ResolveTarget fills $(RB_NAME) placeholders and checks the resulting names.
func ResolveTarget(target v1alpha1.Target, params map[string]string) (v1alpha1.Target, error) {
	namespace, err := substitute(target.Namespace, params)
	if err != nil {
		return v1alpha1.Target{}, err
	}
	kind, err := substitute(target.Kind, params)
	if err != nil {
		return v1alpha1.Target{}, err
	}
	name, err := substitute(target.Name, params)
	if err != nil {
		return v1alpha1.Target{}, err
	}
	if !validNamespace(namespace) {
		return v1alpha1.Target{}, fmt.Errorf("target namespace %q is invalid", namespace)
	}
	if !kindRE.MatchString(kind) {
		return v1alpha1.Target{}, fmt.Errorf("target kind %q is invalid", kind)
	}
	if !validObjectName(name) {
		return v1alpha1.Target{}, fmt.Errorf("target name %q is invalid", name)
	}
	return v1alpha1.Target{Namespace: namespace, Kind: kind, Name: name}, nil
}

// UnknownPlaceholders returns target placeholders that the runbook does not declare.
func UnknownPlaceholders(rb *v1alpha1.Runbook) []string {
	declared := make(map[string]struct{}, len(rb.Spec.Params))
	for _, param := range rb.Spec.Params {
		declared[param.Name] = struct{}{}
	}
	seen := map[string]struct{}{}
	var unknown []string
	for _, field := range []string{rb.Spec.Target.Namespace, rb.Spec.Target.Kind, rb.Spec.Target.Name} {
		for _, match := range placeholderRE.FindAllStringSubmatch(field, -1) {
			name := match[1]
			if _, ok := declared[name]; ok {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			unknown = append(unknown, name)
		}
	}
	return unknown
}

func substitute(value string, params map[string]string) (string, error) {
	var missing string
	out := placeholderRE.ReplaceAllStringFunc(value, func(match string) string {
		name := placeholderRE.FindStringSubmatch(match)[1]
		resolved, ok := params[name]
		if !ok || resolved == "" {
			missing = name
			return match
		}
		return resolved
	})
	if missing != "" {
		return "", fmt.Errorf("target placeholder %s has no value", missing)
	}
	if strings.Contains(out, "$(") {
		return "", fmt.Errorf("target %q contains an invalid placeholder", value)
	}
	return out, nil
}

func validNamespace(name string) bool {
	return len(name) >= 1 && len(name) <= 63 && dnsLabelRE.MatchString(name)
}

func validObjectName(name string) bool {
	return len(name) >= 1 && len(name) <= 253 && dns1123RE.MatchString(name)
}
