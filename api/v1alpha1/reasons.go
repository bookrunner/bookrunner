package v1alpha1

// Execution reasons. The values are part of the API and must not change.
const (
	ReasonWaitingForRunbook   = "WaitingForRunbook"
	ReasonWaitingForCapacity  = "WaitingForCapacity"
	ReasonWaitingForLock      = "WaitingForLock"
	ReasonPreparingAccess     = "PreparingAccess"
	ReasonStarting            = "Starting"
	ReasonJobCreated          = "JobCreated"
	ReasonCompleted           = "Completed"
	ReasonNothingToDo         = "NothingToDo"
	ReasonScriptFailed        = "ScriptFailed"
	ReasonTimeout             = "Timeout"
	ReasonImagePullFailed     = "ImagePullFailed"
	ReasonPodNotStarted       = "PodNotStarted"
	ReasonAccessSetupFailed   = "AccessSetupFailed"
	ReasonJobCreationFailed   = "JobCreationFailed"
	ReasonJobMissing          = "JobMissing"
	ReasonRunbookNotFound     = "RunbookNotFound"
	ReasonRunbookNotReady     = "RunbookNotReady"
	ReasonSuspended           = "Suspended"
	ReasonRunbookPaused       = "RunbookPaused"
	ReasonRequesterNotAllowed = "RequesterNotAllowed"
	ReasonInvalidParams       = "InvalidParams"
	ReasonOutOfScope          = "OutOfScope"
	ReasonLimitReached        = "LimitReached"
	ReasonTotalLimitReached   = "TotalLimitReached"
	ReasonStartDeadline       = "StartDeadlinePassed"
	ReasonAlertResolved       = "AlertResolved"
)

// Ready condition reasons.
const (
	ReasonReady                 = "Ready"
	ReasonInvalidPattern        = "InvalidPattern"
	ReasonUnknownPlaceholder    = "UnknownPlaceholder"
	ReasonClusterRoleNotFound   = "ClusterRoleNotFound"
	ReasonClusterRoleNotAllowed = "ClusterRoleNotAllowed"
	ReasonRetentionTooShort     = "RetentionTooShort"
)

// Paused condition reasons.
const (
	ReasonConsecutiveFailures = "ConsecutiveFailures"
	ReasonSpecChanged         = "SpecChanged"
	ReasonResumed             = "Resumed"
	ReasonNotPaused           = "NotPaused"
)

// ConditionReady is the Ready condition type.
const ConditionReady = "Ready"

// Phases is every execution phase, including the empty phase of a new object.
var Phases = []string{
	"",
	PhasePending,
	PhaseRunning,
	PhaseSucceeded,
	PhaseSkipped,
	PhaseFailed,
	PhaseRejected,
	PhaseExpired,
}

// ExecutionReasons is every reason written on an execution.
var ExecutionReasons = []string{
	ReasonWaitingForRunbook,
	ReasonWaitingForCapacity,
	ReasonWaitingForLock,
	ReasonPreparingAccess,
	ReasonStarting,
	ReasonJobCreated,
	ReasonCompleted,
	ReasonNothingToDo,
	ReasonScriptFailed,
	ReasonTimeout,
	ReasonImagePullFailed,
	ReasonPodNotStarted,
	ReasonAccessSetupFailed,
	ReasonJobCreationFailed,
	ReasonJobMissing,
	ReasonRunbookNotFound,
	ReasonRunbookNotReady,
	ReasonSuspended,
	ReasonRunbookPaused,
	ReasonRequesterNotAllowed,
	ReasonInvalidParams,
	ReasonOutOfScope,
	ReasonLimitReached,
	ReasonTotalLimitReached,
	ReasonStartDeadline,
	ReasonAlertResolved,
}

// ReadyReasons is every reason of the Ready condition.
var ReadyReasons = []string{
	ReasonReady,
	ReasonInvalidPattern,
	ReasonUnknownPlaceholder,
	ReasonClusterRoleNotFound,
	ReasonClusterRoleNotAllowed,
	ReasonRetentionTooShort,
}

// PausedReasons is every reason of the Paused condition.
var PausedReasons = []string{
	ReasonConsecutiveFailures,
	ReasonSpecChanged,
	ReasonResumed,
	ReasonNotPaused,
}

// Outcomes is every outcome result.
var Outcomes = []string{
	OutcomeResolved,
	OutcomeNotResolved,
	OutcomeAlreadyResolved,
}
