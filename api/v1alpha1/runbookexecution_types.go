package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	PhasePending   = "Pending"
	PhaseRunning   = "Running"
	PhaseSucceeded = "Succeeded"
	PhaseSkipped   = "Skipped"
	PhaseFailed    = "Failed"
	PhaseRejected  = "Rejected"
	PhaseExpired   = "Expired"
)

// RunbookExecution is one request to run a Runbook, and its result.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=runbookexecutions,scope=Namespaced,shortName=rbx,singular=runbookexecution
// +kubebuilder:printcolumn:name="Runbook",type=string,JSONPath=`.spec.runbookRef`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.reason`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.status.resolved.mode`
// +kubebuilder:printcolumn:name="Outcome",type=string,JSONPath=`.status.outcome.result`
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.trigger.source`
// +kubebuilder:printcolumn:name="Requested By",type=string,JSONPath=`.spec.trigger.requestedBy`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 63",message="the name must be at most 63 characters, because it is used as a label value"
type RunbookExecution struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   RunbookExecutionSpec   `json:"spec"`
	Status RunbookExecutionStatus `json:"status,omitempty"`
}

// RunbookExecutionList contains a list of RunbookExecution.
//
// +kubebuilder:object:root=true
type RunbookExecutionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []RunbookExecution `json:"items"`
}

// RunbookExecutionSpec is one request to run a runbook, at most once.
//
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable; create a new RunbookExecution instead"
type RunbookExecutionSpec struct {
	// RunbookRef is the name of a Runbook in the same namespace.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	RunbookRef string `json:"runbookRef"`

	// Params sets parameters declared by the runbook. Undeclared parameters
	// cause the execution to be rejected.
	//
	// +optional
	// +kubebuilder:validation:MaxProperties=32
	Params map[string]ParamValue `json:"params,omitempty"`

	// StartBefore can shorten, but not extend, the runbook's startWithin.
	//
	// +optional
	StartBefore *metav1.Time `json:"startBefore,omitempty"`

	// Trigger records who or what asked for this execution.
	Trigger Trigger `json:"trigger"`
}

// ParamValue is a parameter value.
//
// +kubebuilder:validation:MaxLength=1024
type ParamValue string

// Trigger records who or what asked for this execution.
type Trigger struct {
	// RequestedBy is the Kubernetes user name of the client. An admission
	// policy ensures that it matches the authenticated user.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	RequestedBy string `json:"requestedBy"`

	// Source is the kind of client, for example alertmanager, manual or schedule.
	//
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	Source string `json:"source"`

	// CorrelationID links the execution to its origin, for example an alert
	// fingerprint or a ticket number.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	CorrelationID string `json:"correlationId,omitempty"`

	// Reason is a short explanation for people.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Reason string `json:"reason,omitempty"`
}

// RunbookExecutionStatus is written only by the executor.
type RunbookExecutionStatus struct {
	// Phase is empty until the executor has seen the execution.
	//
	// +optional
	// +kubebuilder:validation:Enum=Pending;Running;Succeeded;Skipped;Failed;Rejected;Expired
	Phase string `json:"phase,omitempty"`

	// Reason is a machine-readable explanation of the phase.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Reason string `json:"reason,omitempty"`

	// Message is an explanation for people.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=4096
	Message string `json:"message,omitempty"`

	// JobName is written before the Job is created. If it is set and the Job does
	// not exist, the Job is never created again.
	//
	// +optional
	JobName string `json:"jobName,omitempty"`

	// ExitCode of the script. Unset if the script never finished.
	//
	// +optional
	ExitCode *int32 `json:"exitCode,omitempty"`

	// StartedAt is when the script started. Every execution with this field set
	// counts towards the limit, whatever its result. Unset means the
	// script never ran.
	//
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// FinishedAt is when the execution reached a final phase.
	//
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// Resolved records what was used for this execution. It is written once,
	// immediately before the Job is created.
	//
	// +optional
	Resolved *Resolved `json:"resolved,omitempty"`

	// Outcome records whether the alert cleared after an alert-triggered run.
	// It is written once and never changed.
	//
	// +optional
	Outcome *Outcome `json:"outcome,omitempty"`

	// Notifications records, by receiver, which events were sent or dropped.
	//
	// +optional
	Notifications map[string]ExecutionNotification `json:"notifications,omitempty"`
}

// ExecutionNotification is the delivery record of one receiver.
type ExecutionNotification struct {
	// Finished is Sent or Dropped.
	//
	// +optional
	// +kubebuilder:validation:Enum=Sent;Dropped
	Finished string `json:"finished,omitempty"`

	// Outcome is Sent or Dropped.
	//
	// +optional
	// +kubebuilder:validation:Enum=Sent;Dropped
	Outcome string `json:"outcome,omitempty"`
}

// Outcome is whether the alert cleared in time after a run.
type Outcome struct {
	// Result is Resolved, NotResolved or AlreadyResolved.
	//
	// +kubebuilder:validation:Enum=Resolved;NotResolved;AlreadyResolved
	Result string `json:"result"`

	// AlertResolvedAt is the alert end time, cut to whole seconds.
	//
	// +optional
	AlertResolvedAt *metav1.Time `json:"alertResolvedAt,omitempty"`

	// DecidedAt is when the controller wrote the outcome.
	DecidedAt metav1.Time `json:"decidedAt"`
}

// Resolved records what was used for this execution.
type Resolved struct {
	// RunbookGeneration is the generation of the Runbook that was used.
	RunbookGeneration int64 `json:"runbookGeneration"`

	// Mode that applied to this execution.
	//
	// +kubebuilder:validation:Enum=DryRun;Auto
	Mode string `json:"mode"`

	// Target after parameters were filled in.
	Target Target `json:"target"`

	// Params are the values passed to the script, including defaults. Left out if
	// the runbook has no parameters.
	//
	// +optional
	Params map[string]ParamValue `json:"params,omitempty"`

	// Image is the image reference from the runbook.
	Image string `json:"image"`

	// ImageID is the image reported by the container runtime, including its digest.
	//
	// +optional
	ImageID string `json:"imageID,omitempty"`

	// ClusterRoleName is the role that was bound in the target namespace.
	ClusterRoleName string `json:"clusterRoleName"`

	// Timeout that applied to the Job.
	Timeout string `json:"timeout"`

	// ScriptHash is the SHA-256 hash of the script. The script itself is in the
	// ConfigMap that belongs to this execution, for as long as the execution exists.
	//
	// +kubebuilder:validation:Pattern=`^sha256:[a-f0-9]{64}$`
	ScriptHash string `json:"scriptHash"`

	// ResolveWithin is copied from the Runbook when the run starts.
	//
	// +optional
	ResolveWithin string `json:"resolveWithin,omitempty"`
}
