package controller

import (
	"testing"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestBuildJobSetsDryRunAndEscapesDollars(t *testing.T) {
	exec := &v1alpha1.RunbookExecution{
		ObjectMeta: metav1.ObjectMeta{Name: "sample-1", Namespace: NamespaceRunbooks, UID: "uid-1"},
		Spec: v1alpha1.RunbookExecutionSpec{
			RunbookRef: "sample-success",
			Trigger:    v1alpha1.Trigger{RequestedBy: "kubernetes-admin", Source: "manual", CorrelationID: "a$(b)"},
		},
	}
	rb := sampleRunbook("sample-success", v1alpha1.ModeDryRun, "echo RB_DRY_RUN")
	job, err := buildJob(exec, rb, map[string]string{"RB_NAMESPACE": "default", "RB_NAME": "demo$(HOME)"}, defaultJobResources())
	if err != nil {
		t.Fatal(err)
	}
	env := envMapFromCore(job.Spec.Template.Spec.Containers[0].Env)
	if env["RB_DRY_RUN"] != "true" {
		t.Fatalf("RB_DRY_RUN = %q", env["RB_DRY_RUN"])
	}
	if env["RB_NAME"] != "demo$$(HOME)" {
		t.Fatalf("RB_NAME = %q", env["RB_NAME"])
	}
	if env["RB_CORRELATION_ID"] != "a$$(b)" {
		t.Fatalf("RB_CORRELATION_ID = %q", env["RB_CORRELATION_ID"])
	}
	if job.Spec.Template.Spec.Containers[0].Command[1] != "/runbook/script.sh" {
		t.Fatalf("command = %#v", job.Spec.Template.Spec.Containers[0].Command)
	}

	rb.Spec.Policy.Mode = v1alpha1.ModeAuto
	job, err = buildJob(exec, rb, map[string]string{"RB_NAMESPACE": "default"}, defaultJobResources())
	if err != nil {
		t.Fatal(err)
	}
	if envMapFromCore(job.Spec.Template.Spec.Containers[0].Env)["RB_DRY_RUN"] != "false" {
		t.Fatal("Auto mode must set RB_DRY_RUN=false")
	}
}
