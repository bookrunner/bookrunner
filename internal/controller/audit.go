package controller

import (
	"encoding/json"
	"os"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

type auditEntry struct {
	Audit             bool              `json:"audit"`
	Event             string            `json:"event"`
	Time              string            `json:"time"`
	Execution         string            `json:"execution,omitempty"`
	ExecutionUID      string            `json:"executionUID,omitempty"`
	Runbook           string            `json:"runbook,omitempty"`
	RunbookGeneration int64             `json:"runbookGeneration,omitempty"`
	Mode              string            `json:"mode,omitempty"`
	TargetNamespace   string            `json:"targetNamespace,omitempty"`
	TargetKind        string            `json:"targetKind,omitempty"`
	TargetName        string            `json:"targetName,omitempty"`
	Params            map[string]string `json:"params,omitempty"`
	Source            string            `json:"source,omitempty"`
	RequestedBy       string            `json:"requestedBy,omitempty"`
	CorrelationID     string            `json:"correlationId,omitempty"`
	Phase             string            `json:"phase,omitempty"`
	Reason            string            `json:"reason,omitempty"`
	Message           string            `json:"message,omitempty"`
	JobName           string            `json:"jobName,omitempty"`
	Image             string            `json:"image,omitempty"`
	ScriptHash        string            `json:"scriptHash,omitempty"`
	ExitCode          *int32            `json:"exitCode,omitempty"`
	Outcome           string            `json:"outcome,omitempty"`
	AlertResolvedAt   string            `json:"alertResolvedAt,omitempty"`
}

func writeAudit(exec *v1alpha1.RunbookExecution) {
	entry := auditEntry{
		Audit:         true,
		Event:         "phase",
		Time:          time.Now().UTC().Format(time.RFC3339Nano),
		Execution:     exec.Name,
		ExecutionUID:  string(exec.UID),
		Runbook:       exec.Spec.RunbookRef,
		Source:        exec.Spec.Trigger.Source,
		RequestedBy:   exec.Spec.Trigger.RequestedBy,
		CorrelationID: exec.Spec.Trigger.CorrelationID,
		Phase:         exec.Status.Phase,
		Reason:        exec.Status.Reason,
		Message:       exec.Status.Message,
		JobName:       exec.Status.JobName,
		ExitCode:      exec.Status.ExitCode,
	}
	if exec.Status.Resolved != nil {
		entry.RunbookGeneration = exec.Status.Resolved.RunbookGeneration
		entry.Mode = exec.Status.Resolved.Mode
		entry.TargetNamespace = exec.Status.Resolved.Target.Namespace
		entry.TargetKind = exec.Status.Resolved.Target.Kind
		entry.TargetName = exec.Status.Resolved.Target.Name
		entry.Image = exec.Status.Resolved.Image
		entry.ScriptHash = exec.Status.Resolved.ScriptHash
		if len(exec.Status.Resolved.Params) > 0 {
			entry.Params = map[string]string{}
			for k, v := range exec.Status.Resolved.Params {
				entry.Params[k] = string(v)
			}
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(entry)
}

func writeOutcomeAudit(exec *v1alpha1.RunbookExecution) {
	entry := auditEntry{
		Audit:         true,
		Event:         "outcome",
		Time:          time.Now().UTC().Format(time.RFC3339Nano),
		Execution:     exec.Name,
		ExecutionUID:  string(exec.UID),
		Runbook:       exec.Spec.RunbookRef,
		Source:        exec.Spec.Trigger.Source,
		RequestedBy:   exec.Spec.Trigger.RequestedBy,
		CorrelationID: exec.Spec.Trigger.CorrelationID,
		Phase:         exec.Status.Phase,
		Reason:        exec.Status.Reason,
		Message:       exec.Status.Message,
		JobName:       exec.Status.JobName,
		ExitCode:      exec.Status.ExitCode,
	}
	if exec.Status.Resolved != nil {
		entry.RunbookGeneration = exec.Status.Resolved.RunbookGeneration
		entry.Mode = exec.Status.Resolved.Mode
		entry.TargetNamespace = exec.Status.Resolved.Target.Namespace
		entry.TargetKind = exec.Status.Resolved.Target.Kind
		entry.TargetName = exec.Status.Resolved.Target.Name
		entry.Image = exec.Status.Resolved.Image
		entry.ScriptHash = exec.Status.Resolved.ScriptHash
	}
	if exec.Status.Outcome != nil {
		entry.Outcome = exec.Status.Outcome.Result
		if exec.Status.Outcome.AlertResolvedAt != nil {
			entry.AlertResolvedAt = exec.Status.Outcome.AlertResolvedAt.UTC().Format(time.RFC3339)
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(entry)
}

func writeRunbookAudit(rb *v1alpha1.Runbook, event, reason, message string) {
	entry := auditEntry{
		Audit:             true,
		Event:             event,
		Time:              time.Now().UTC().Format(time.RFC3339Nano),
		Runbook:           rb.Name,
		RunbookGeneration: rb.Generation,
		Reason:            reason,
		Message:           message,
	}
	_ = json.NewEncoder(os.Stdout).Encode(entry)
}
