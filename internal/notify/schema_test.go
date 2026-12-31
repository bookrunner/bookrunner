package notify

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestMessagesMatchSchema(t *testing.T) {
	schema := loadSchema(t)
	now := time.Date(2027, 1, 12, 3, 14, 43, 0, time.UTC)
	rb := sampleRB()
	rb.Generation = 7
	code := int32(1)

	cases := []struct {
		name string
		msg  Message
	}{
		{"finished-succeeded", executionMessage("finished", now, now, "prod-1", phaseExec(v1alpha1.PhaseSucceeded, "Completed", nil), rb)},
		{"finished-skipped", executionMessage("finished", now, now, "", phaseExec(v1alpha1.PhaseSkipped, "NothingToDo", nil), rb)},
		{"finished-failed", executionMessage("finished", now, now, "", phaseExec(v1alpha1.PhaseFailed, "ScriptFailed", &code), rb)},
		{"finished-rejected", executionMessage("finished", now, now, "", rejectedExec(), rb)},
		{"finished-expired", executionMessage("finished", now, now, "", phaseExec(v1alpha1.PhaseExpired, "AlertResolved", nil), rb)},
		{"outcome", executionMessage("outcome", now, now, "prod-1", finishedExec("ex-1", true), rb)},
		{"paused", runbookMessage("paused", now, now, "prod-1", pausedRB(true, "ConsecutiveFailures"))},
		{"resumed", runbookMessage("resumed", now, now, "", pausedRB(false, "Resumed"))},
	}
	for _, tc := range cases {
		raw, err := encodeMessage(tc.msg)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateSchema(schema, raw); err != nil {
			t.Fatalf("%s: %v\n%s", tc.name, err, raw)
		}
	}

	examples, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "notification-v1-examples.json"))
	if err != nil {
		t.Fatal(err)
	}
	var byEvent map[string]json.RawMessage
	if err := json.Unmarshal(examples, &byEvent); err != nil {
		t.Fatal(err)
	}
	for event, raw := range byEvent {
		if err := validateSchema(schema, raw); err != nil {
			t.Fatalf("example %s: %v", event, err)
		}
	}

	unknown := []byte(`{"version":"v1","id":"x-approvalRequested","event":"approvalRequested","eventTime":"2027-01-12T03:14:41Z","sentAt":"2027-01-12T03:14:43Z","runbook":{"name":"restart-workload"}}`)
	if err := validateSchema(schema, unknown); err != nil {
		t.Fatalf("unknown event should stay valid within v1: %v", err)
	}
}

func TestSchemaListsMessageFields(t *testing.T) {
	schema := loadSchema(t)
	defs := schema["$defs"].(map[string]any)
	runbook := defs["runbook"].(map[string]any)["properties"].(map[string]any)
	execution := defs["execution"].(map[string]any)["properties"].(map[string]any)
	for _, field := range []string{"name", "owner", "generation", "paused", "reason", "message"} {
		if _, ok := runbook[field]; !ok {
			t.Fatalf("schema runbook missing %s", field)
		}
	}
	for _, field := range []string{"name", "uid", "phase", "reason", "message", "exitCode", "mode", "target", "params", "source", "requestedBy", "correlationId", "createdAt", "startedAt", "finishedAt", "outcome"} {
		if _, ok := execution[field]; !ok {
			t.Fatalf("schema execution missing %s", field)
		}
	}
}

func loadSchema(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "notification-v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func validateSchema(schema map[string]any, raw []byte) error {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	return checkSchema(schema, schema, value, "$")
}

func checkSchema(root, schema map[string]any, value any, path string) error {
	if ref, ok := schema["$ref"].(string); ok {
		resolved, err := resolveRef(root, ref)
		if err != nil {
			return err
		}
		return checkSchema(root, resolved, value, path)
	}
	if c, ok := schema["const"]; ok && value != c {
		return fmt.Errorf("%s: want %v", path, c)
	}
	if enum, ok := schema["enum"].([]any); ok {
		found := false
		for _, item := range enum {
			if item == value {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s: %v not in enum", path, value)
		}
	}
	switch schema["type"] {
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want object", path)
		}
		if required, ok := schema["required"].([]any); ok {
			for _, item := range required {
				name := item.(string)
				if _, exists := obj[name]; !exists {
					return fmt.Errorf("%s: missing %s", path, name)
				}
			}
		}
		props, _ := schema["properties"].(map[string]any)
		for name, child := range obj {
			prop, ok := props[name]
			if !ok {
				if extra, ok := schema["additionalProperties"].(map[string]any); ok {
					if err := checkSchema(root, extra, child, path+"."+name); err != nil {
						return err
					}
				}
				continue
			}
			if err := checkSchema(root, prop.(map[string]any), child, path+"."+name); err != nil {
				return err
			}
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s: want string", path)
		}
		if min, ok := schema["minLength"].(float64); ok && len(text) < int(min) {
			return fmt.Errorf("%s: too short", path)
		}
	case "integer":
		if _, ok := value.(float64); !ok {
			return fmt.Errorf("%s: want integer", path)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s: want boolean", path)
		}
	}
	if cond, ok := schema["if"].(map[string]any); ok {
		if checkSchema(root, cond, value, path) == nil {
			if then, ok := schema["then"].(map[string]any); ok {
				return checkSchema(root, then, value, path)
			}
		}
	}
	return nil
}

func resolveRef(root map[string]any, ref string) (map[string]any, error) {
	if len(ref) < 3 || ref[:2] != "#/" {
		return nil, fmt.Errorf("unsupported ref %s", ref)
	}
	cur := any(root)
	for _, part := range splitRef(ref[2:]) {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("bad ref %s", ref)
		}
		cur = obj[part]
	}
	out, ok := cur.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("bad ref %s", ref)
	}
	return out, nil
}

func splitRef(ref string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(ref); i++ {
		if ref[i] == '/' {
			parts = append(parts, ref[start:i])
			start = i + 1
		}
	}
	return append(parts, ref[start:])
}

func phaseExec(phase, reason string, exit *int32) *v1alpha1.RunbookExecution {
	exec := finishedExec("ex-"+phase, false)
	exec.Status.Phase = phase
	exec.Status.Reason = reason
	exec.Status.ExitCode = exit
	return exec
}

func rejectedExec() *v1alpha1.RunbookExecution {
	exec := finishedExec("ex-rejected", false)
	exec.Status.Phase = v1alpha1.PhaseRejected
	exec.Status.Reason = "LimitReached"
	exec.Status.Resolved = nil
	exec.Status.StartedAt = nil
	exec.Spec.Params = map[string]v1alpha1.ParamValue{"RB_NAME": "api"}
	return exec
}

func pausedRB(paused bool, reason string) *v1alpha1.Runbook {
	rb := sampleRB()
	status := metav1.ConditionFalse
	if paused {
		status = metav1.ConditionTrue
	}
	rb.Status.Conditions = []metav1.Condition{{
		Type:               v1alpha1.ConditionPaused,
		Status:             status,
		Reason:             reason,
		Message:            "paused",
		LastTransitionTime: metav1.Now(),
	}}
	return rb
}
