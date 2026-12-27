package rules

import (
	"fmt"
	"regexp"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

// CheckParams reports whether every declared pattern compiles and every default
// matches its pattern. The controller uses this for Runbook Ready.
func CheckParams(rb *v1alpha1.Runbook) error {
	for _, param := range rb.Spec.Params {
		if _, err := regexp.Compile("^(?:" + param.Pattern + ")$"); err != nil {
			return fmt.Errorf("parameter %s: pattern does not compile", param.Name)
		}
		if param.Default != nil {
			if err := matchEntire(param.Pattern, *param.Default); err != nil {
				return fmt.Errorf("parameter %s: default does not match the pattern", param.Name)
			}
		}
	}
	return nil
}
