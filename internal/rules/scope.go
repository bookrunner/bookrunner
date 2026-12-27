package rules

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// MatchScope reports whether the resolved target is inside the runbook scope.
// Excludes always win.
func MatchScope(scope v1alpha1.Scope, target v1alpha1.Target, namespaceLabels map[string]string) error {
	if matchesAny(scope.ExcludedNamespaces, target.Namespace) {
		return fmt.Errorf("namespace %q is excluded", target.Namespace)
	}
	if !matchesAny(scope.IncludedNamespaces, target.Namespace) {
		return fmt.Errorf("namespace %q is not included", target.Namespace)
	}
	if scope.NamespaceSelector != nil {
		selector, err := metav1.LabelSelectorAsSelector(scope.NamespaceSelector)
		if err != nil {
			return fmt.Errorf("namespace selector is invalid: %w", err)
		}
		if !selector.Matches(labels.Set(namespaceLabels)) {
			return fmt.Errorf("namespace %q does not match the namespace selector", target.Namespace)
		}
	}
	if resourceExcluded(scope.ExcludedResources, target) {
		return fmt.Errorf("target %s/%s is excluded", target.Kind, target.Name)
	}
	if len(scope.IncludedResources) > 0 && !resourceIncluded(scope.IncludedResources, target) {
		return fmt.Errorf("target %s/%s is not included", target.Kind, target.Name)
	}
	return nil
}

// NamespaceProtected reports whether name matches a protected-namespace entry.
// An entry is an exact name or a prefix that ends in *.
func NamespaceProtected(name string, entries []string) bool {
	for _, entry := range entries {
		if strings.HasSuffix(entry, "*") {
			if strings.HasPrefix(name, strings.TrimSuffix(entry, "*")) {
				return true
			}
			continue
		}
		if name == entry {
			return true
		}
	}
	return false
}

func matchesAny(patterns []v1alpha1.NamePattern, value string) bool {
	for _, pattern := range patterns {
		if globMatch(string(pattern), value) {
			return true
		}
	}
	return false
}

func resourceExcluded(matches []v1alpha1.ResourceMatch, target v1alpha1.Target) bool {
	for _, match := range matches {
		if resourceMatches(match, target) {
			return true
		}
	}
	return false
}

func resourceIncluded(matches []v1alpha1.ResourceMatch, target v1alpha1.Target) bool {
	for _, match := range matches {
		if resourceMatches(match, target) {
			return true
		}
	}
	return false
}

func resourceMatches(match v1alpha1.ResourceMatch, target v1alpha1.Target) bool {
	if match.Kind != target.Kind {
		return false
	}
	if match.Name != "" && !globMatch(string(match.Name), target.Name) {
		return false
	}
	if match.Namespace != "" && !globMatch(string(match.Namespace), target.Namespace) {
		return false
	}
	return true
}

func globMatch(pattern, value string) bool {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '*' {
			b.WriteString(".*")
			continue
		}
		b.WriteString(regexp.QuoteMeta(string(pattern[i])))
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return false
	}
	return re.MatchString(value)
}
