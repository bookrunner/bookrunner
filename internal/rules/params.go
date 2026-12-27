package rules

import (
	"fmt"
	"regexp"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

// ResolveParams checks declared parameters, applies defaults, and matches each
// value against its pattern as a whole.
func ResolveParams(rb *v1alpha1.Runbook, given map[string]v1alpha1.ParamValue) (map[string]string, error) {
	declared := make(map[string]v1alpha1.Param, len(rb.Spec.Params))
	for _, param := range rb.Spec.Params {
		declared[param.Name] = param
	}
	for name := range given {
		if _, ok := declared[name]; !ok {
			return nil, fmt.Errorf("parameter %s is not declared", name)
		}
	}

	resolved := make(map[string]string, len(rb.Spec.Params))
	for _, param := range rb.Spec.Params {
		value, set := given[param.Name]
		switch {
		case set:
			resolved[param.Name] = string(value)
		case param.Default != nil:
			resolved[param.Name] = *param.Default
		case param.Required:
			return nil, fmt.Errorf("parameter %s is required", param.Name)
		default:
			continue
		}
		if err := matchEntire(param.Pattern, resolved[param.Name]); err != nil {
			return nil, fmt.Errorf("parameter %s: %w", param.Name, err)
		}
	}
	return resolved, nil
}

func matchEntire(pattern, value string) error {
	re, err := regexp.Compile("^(?:" + pattern + ")$")
	if err != nil {
		return fmt.Errorf("pattern does not compile")
	}
	if !re.MatchString(value) {
		return fmt.Errorf("value does not match the pattern")
	}
	return nil
}
