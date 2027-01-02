package ui

import (
	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

var keptAnnotations = map[string]struct{}{
	v1alpha1.AnnotationAlertStartsAt:   {},
	v1alpha1.AnnotationAlertResolvedAt: {},
	v1alpha1.AnnotationResumeRequest:   {},
}

// StripRunbook removes fields the UI must not keep, including the script.
func StripRunbook(rb *v1alpha1.Runbook) {
	if rb == nil {
		return
	}
	rb.ManagedFields = nil
	rb.Spec.Job.Script = ""
	rb.Annotations = keepAnnotations(rb.Annotations)
}

// StripExecution removes fields the UI must not keep.
func StripExecution(exec *v1alpha1.RunbookExecution) {
	if exec == nil {
		return
	}
	exec.ManagedFields = nil
	exec.Annotations = keepAnnotations(exec.Annotations)
}

func keepAnnotations(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, 3)
	for key, value := range in {
		if _, ok := keptAnnotations[key]; ok {
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
