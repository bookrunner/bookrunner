package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	ModeDryRun = "DryRun"
	ModeAuto   = "Auto"

	// AnnotationResumeRequest asks the controller to resume a paused runbook.
	AnnotationResumeRequest = "bookrunner.github.io/resume-request"
	// ConditionPaused is True while the runbook is paused after failures.
	ConditionPaused = "Paused"

	// LabelAlertFingerprint marks an execution created from an Alertmanager alert.
	LabelAlertFingerprint = "bookrunner.github.io/alert-fingerprint"
	// AnnotationAlertStartsAt is the alert start time, as Alertmanager sent it.
	AnnotationAlertStartsAt = "bookrunner.github.io/alert-starts-at"
	// AnnotationAlertResolvedAt is the alert end time, written once by the trigger service.
	AnnotationAlertResolvedAt = "bookrunner.github.io/alert-resolved-at"

	OutcomeResolved        = "Resolved"
	OutcomeNotResolved     = "NotResolved"
	OutcomeAlreadyResolved = "AlreadyResolved"
)

// Runbook is a reusable, reviewed action.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=runbooks,scope=Namespaced,shortName=rb,singular=runbook
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.policy.mode`
// +kubebuilder:printcolumn:name="Suspended",type=boolean,JSONPath=`.spec.suspended`
// +kubebuilder:printcolumn:name="Owner",type=string,JSONPath=`.spec.owner`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 63",message="the name must be at most 63 characters, because it is used as a label value"
type Runbook struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   RunbookSpec   `json:"spec"`
	Status RunbookStatus `json:"status,omitempty"`
}

// RunbookList contains a list of Runbook.
//
// +kubebuilder:object:root=true
type RunbookList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Runbook `json:"items"`
}

// RunbookSpec defines what may run and under which rules.
//
// +kubebuilder:validation:XValidation:rule="(has(self.policy.mode) && self.policy.mode == 'Auto') || self.job.script.contains('RB_DRY_RUN')",message="in DryRun mode the script must handle RB_DRY_RUN; add that to the script, or set policy.mode to Auto"
type RunbookSpec struct {
	// Description says what the runbook does.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description"`

	// Job describes the Job created for each execution.
	Job RunbookJob `json:"job"`

	// Owner is the team responsible for the runbook.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Owner string `json:"owner"`

	// Params are the only parameters an execution may set. They are passed to
	// the Job as environment variables.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Params []Param `json:"params,omitempty"`

	// Policy holds the rules that may differ between clusters.
	Policy Policy `json:"policy"`

	// Suspended stops new Jobs. Executions that are still waiting are rejected.
	// Leave it out of Git for active runbooks, so that a GitOps tool
	// should not revert it when it is set on the cluster.
	//
	// +optional
	Suspended bool `json:"suspended,omitempty"`

	// Target is the object the runbook acts on. It is used for scope checks,
	// locking and limits. Its fields may contain $(RB_NAME), which is
	// replaced by the value of that declared parameter, for example
	// "$(RB_NAMESPACE)" or "$(RB_APP)-worker".
	Target Target `json:"target"`
}

// RunbookJob describes the Job created for each execution.
type RunbookJob struct {
	// ClusterRoleName is the ClusterRole with the permissions the script needs.
	// For each execution, the controller creates a temporary service account and
	// binds it to this role in the target namespace only.
	//
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^rb-[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	ClusterRoleName string `json:"clusterRoleName"`

	// Image must contain bash and the tools the script uses. Pin it by digest, except in development.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Image string `json:"image"`

	// ImagePullSecrets must exist in the runbook's namespace. Private images
	// need them here, because the temporary service account has none.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// Script is run with bash. Exit code 0 means success, 10 means nothing to
	// do, and anything else means failed. If RB_DRY_RUN is "true", it must not
	// change anything. Text written to
	// /dev/termination-log becomes the execution's status message.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	Script string `json:"script"`

	// Timeout becomes the Job's activeDeadlineSeconds.
	//
	// +optional
	// +kubebuilder:default="5m"
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^([0-9]+(s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s')",message="must be greater than zero"
	Timeout string `json:"timeout,omitempty"`
}

// Param declares one parameter.
//
// +kubebuilder:validation:XValidation:rule="!(has(self.required) && self.required && has(self.default))",message="a required parameter cannot have a default"
// +kubebuilder:validation:XValidation:rule="!(self.name in ['RB_EXECUTION_NAME', 'RB_CORRELATION_ID', 'RB_DRY_RUN'])",message="this name is reserved for the executor"
type Param struct {
	// Default is used when an execution does not set this parameter.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Default *string `json:"default,omitempty"`

	// Name of the environment variable. The RB_ prefix prevents a parameter
	// from overriding variables such as PATH.
	//
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^RB_[A-Z0-9_]+$`
	Name string `json:"name"`

	// Pattern is an RE2 expression that the entire value must match.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Pattern string `json:"pattern"`

	// Required rejects executions that do not set this parameter.
	//
	// +optional
	Required bool `json:"required,omitempty"`
}

// Policy holds the rules that may differ between clusters.
type Policy struct {
	// AllowedRequesters lists the Kubernetes user names that may run this
	// runbook, for example system:serviceaccount:alerting:alert-receiver.
	//
	// +listType=set
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	AllowedRequesters []Requester `json:"allowedRequesters"`

	// Limit caps the number of runs on the same target within a time window.
	// Executions over the limit are rejected. A count of 1 acts as a cooldown.
	//
	// +optional
	// +kubebuilder:default={count: 3, window: "24h"}
	Limit Limit `json:"limit,omitempty"`

	// TotalLimit caps the number of runs of this runbook across all targets.
	//
	// +optional
	// +kubebuilder:default={count: 20, window: "1h"}
	TotalLimit Limit `json:"totalLimit,omitempty"`

	// MaxConcurrent caps how many executions of this runbook may be active at once.
	//
	// +optional
	// +kubebuilder:default=5
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	MaxConcurrent int32 `json:"maxConcurrent,omitempty"`

	// PauseAfterFailures pauses the runbook after this many consecutive failures.
	// 0 turns pausing off. It is a pointer so that a Go client can store 0.
	//
	// +optional
	// +kubebuilder:default=3
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=20
	PauseAfterFailures *int32 `json:"pauseAfterFailures,omitempty"`

	// Mode is DryRun or Auto. DryRun relies on the script, see RB_DRY_RUN.
	//
	// +optional
	// +kubebuilder:default=DryRun
	// +kubebuilder:validation:Enum=DryRun;Auto
	Mode string `json:"mode,omitempty"`

	// Scope limits which targets the runbook may act on.
	Scope Scope `json:"scope"`

	// StartWithin is how long after its creation an execution may still start.
	// After that it expires.
	//
	// +optional
	// +kubebuilder:default="30m"
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^([0-9]+(s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s')",message="must be greater than zero"
	StartWithin string `json:"startWithin,omitempty"`

	// ResolveWithin is how long after a run ends the alert may still clear
	// for the outcome to be Resolved.
	//
	// +optional
	// +kubebuilder:default="15m"
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^([0-9]+(s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s')",message="must be greater than zero"
	ResolveWithin string `json:"resolveWithin,omitempty"`
}

// Limit caps the number of runs on the same target within a time window.
type Limit struct {
	// Count is the maximum number of runs within Window.
	//
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	Count int32 `json:"count"`

	// Window is the period over which runs are counted, looking back from now.
	// It must not be longer than the controller's execution retention.
	//
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:Pattern=`^([0-9]+(s|m|h))+$`
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s')",message="must be greater than zero"
	Window string `json:"window"`
}

// Scope limits which targets the runbook may act on.
type Scope struct {
	// IncludedNamespaces lists where the runbook may run. Use ["*"] for all.
	//
	// +listType=set
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=256
	IncludedNamespaces []NamePattern `json:"includedNamespaces"`

	// ExcludedNamespaces always wins over the include rules.
	//
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	ExcludedNamespaces []NamePattern `json:"excludedNamespaces,omitempty"`

	// IncludedResources restricts targets by kind and name. If it is not set,
	// every resource in the included namespaces matches.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=256
	IncludedResources []ResourceMatch `json:"includedResources,omitempty"`

	// ExcludedResources always wins over the include rules.
	//
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=256
	ExcludedResources []ResourceMatch `json:"excludedResources,omitempty"`

	// NamespaceSelector also requires the target namespace to have matching labels.
	//
	// +optional
	NamespaceSelector *metav1.LabelSelector `json:"namespaceSelector,omitempty"`
}

// ResourceMatch matches a target. Fields that are left out match anything.
type ResourceMatch struct {
	// Kind is matched exactly.
	//
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[A-Z][A-Za-z0-9]*$`
	Kind string `json:"kind"`

	// Name may contain "*".
	//
	// +optional
	Name NamePattern `json:"name,omitempty"`

	// Namespace may contain "*".
	//
	// +optional
	Namespace NamePattern `json:"namespace,omitempty"`
}

// Target is the object the runbook acts on.
type Target struct {
	// Kind of the target, for example Deployment.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Kind string `json:"kind"`

	// Name of the target. Use the workload rather than the pod, because pod
	// names change and would bypass the lock and limit.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Namespace of the target. The script gets permissions only in this
	// namespace. Cluster-scoped targets such as nodes are not supported yet.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Namespace string `json:"namespace"`
}

// RunbookStatus is written by the executor.
type RunbookStatus struct {
	// Conditions includes Ready, which is False when the runbook cannot be
	// used, for example because a parameter pattern does not compile.
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation the conditions refer to.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// FailuresCountedSince ignores finished executions at or before this time
	// when deciding whether to pause the runbook.
	//
	// +optional
	FailuresCountedSince *metav1.Time `json:"failuresCountedSince,omitempty"`

	// LastResumeRequest is the last processed value of the resume-request annotation.
	//
	// +optional
	LastResumeRequest string `json:"lastResumeRequest,omitempty"`

	// Notifications records, by receiver, which pause events were sent or dropped.
	//
	// +optional
	Notifications map[string]RunbookNotification `json:"notifications,omitempty"`
}

// RunbookNotification is the delivery record of one receiver.
type RunbookNotification struct {
	// Paused is the last pause event recorded for this receiver.
	//
	// +optional
	Paused *NotificationRecord `json:"paused,omitempty"`

	// Resumed is the last resume event recorded for this receiver.
	//
	// +optional
	Resumed *NotificationRecord `json:"resumed,omitempty"`
}

// NotificationRecord is one sent or dropped Runbook event.
type NotificationRecord struct {
	// TransitionTime is the Paused condition time of this event.
	TransitionTime metav1.Time `json:"transitionTime"`

	// Result is Sent or Dropped.
	//
	// +kubebuilder:validation:Enum=Sent;Dropped
	Result string `json:"result"`
}

// Requester is a Kubernetes user name that may run a runbook.
//
// +kubebuilder:validation:MinLength=1
// +kubebuilder:validation:MaxLength=512
type Requester string

// NamePattern matches Kubernetes names. "*" matches any number of characters.
//
// +kubebuilder:validation:MinLength=1
// +kubebuilder:validation:MaxLength=253
// +kubebuilder:validation:Pattern=`^[a-z0-9*.-]+$`
type NamePattern string
