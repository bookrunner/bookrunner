package v1alpha1_test

import (
	"testing"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestAddToScheme(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme: %v", err)
	}
	for _, kind := range []string{"Runbook", "RunbookList", "RunbookExecution", "RunbookExecutionList"} {
		if _, err := scheme.New(v1alpha1.GroupVersion.WithKind(kind)); err != nil {
			t.Errorf("scheme missing %s: %v", kind, err)
		}
	}
}
