package ui

import "github.com/bookrunner/bookrunner/api/v1alpha1"

var sentences = map[string]string{
	"": "This run has not been seen by the controller yet.",

	v1alpha1.PhasePending:   "This run is waiting to start.",
	v1alpha1.PhaseRunning:   "This run is in progress.",
	v1alpha1.PhaseSucceeded: "This run finished successfully.",
	v1alpha1.PhaseSkipped:   "This run finished and had nothing to do.",
	v1alpha1.PhaseFailed:    "This run failed.",
	v1alpha1.PhaseRejected:  "This run was not started.",
	v1alpha1.PhaseExpired:   "This run expired before it started.",

	v1alpha1.OutcomeResolved:        "The alert cleared after this run.",
	v1alpha1.OutcomeNotResolved:     "The alert did not clear after this run.",
	v1alpha1.OutcomeAlreadyResolved: "The alert had already cleared before this run.",

	v1alpha1.ReasonWaitingForRunbook:   "The runbook is still being checked, so this run is waiting.",
	v1alpha1.ReasonWaitingForCapacity:  "Too many runs are already active, so this one is waiting.",
	v1alpha1.ReasonWaitingForLock:      "Another run is working on the same target. This one starts when it is done.",
	v1alpha1.ReasonPreparingAccess:     "Temporary access is being prepared for this run.",
	v1alpha1.ReasonStarting:            "The Job for this run is being created.",
	v1alpha1.ReasonJobCreated:          "The Job for this run was created.",
	v1alpha1.ReasonCompleted:           "The script finished successfully.",
	v1alpha1.ReasonNothingToDo:         "The script reported that there was nothing to do.",
	v1alpha1.ReasonScriptFailed:        "The script failed.",
	v1alpha1.ReasonTimeout:             "The run took longer than its timeout.",
	v1alpha1.ReasonImagePullFailed:     "The image could not be pulled.",
	v1alpha1.ReasonPodNotStarted:       "The script never started.",
	v1alpha1.ReasonAccessSetupFailed:   "Temporary access could not be prepared.",
	v1alpha1.ReasonJobCreationFailed:   "The Job could not be created.",
	v1alpha1.ReasonJobMissing:          "The Job disappeared before the run finished.",
	v1alpha1.ReasonRunbookNotFound:     "The runbook was not found.",
	v1alpha1.ReasonRunbookNotReady:     "The runbook is not ready.",
	v1alpha1.ReasonSuspended:           "The runbook is suspended.",
	v1alpha1.ReasonRunbookPaused:       "The runbook is paused after failures.",
	v1alpha1.ReasonRequesterNotAllowed: "This requester may not start this runbook.",
	v1alpha1.ReasonInvalidParams:       "The parameters or the target are not valid.",
	v1alpha1.ReasonOutOfScope:          "This runbook may not act on this target.",
	v1alpha1.ReasonLimitReached:        "This runbook has already run enough times on this target.",
	v1alpha1.ReasonTotalLimitReached:   "This runbook has started too many runs recently, so this one was not started.",
	v1alpha1.ReasonStartDeadline:       "The start deadline passed before this run began.",
	v1alpha1.ReasonAlertResolved:       "The alert cleared before the run started, so nothing was done.",

	v1alpha1.ReasonReady:                 "The runbook can be used.",
	v1alpha1.ReasonInvalidPattern:        "A parameter pattern is not valid.",
	v1alpha1.ReasonUnknownPlaceholder:    "The target uses a parameter that is not declared.",
	v1alpha1.ReasonClusterRoleNotFound:   "The ClusterRole was not found.",
	v1alpha1.ReasonClusterRoleNotAllowed: "The ClusterRole is not allowed.",
	v1alpha1.ReasonRetentionTooShort:     "A time window is longer than the stored history.",

	v1alpha1.ReasonConsecutiveFailures: "Paused after failures in a row.",
	v1alpha1.ReasonSpecChanged:         "Resumed because the runbook was changed.",
	v1alpha1.ReasonResumed:             "Resumed on request.",
	v1alpha1.ReasonNotPaused:           "The runbook is not paused.",
}

// Sentence returns the plain words for a known value, or the value itself.
func Sentence(value string) string {
	if text, ok := sentences[value]; ok {
		return text
	}
	return value
}

func listedValues() []string {
	out := make([]string, 0, len(v1alpha1.Phases)+len(v1alpha1.ExecutionReasons)+len(v1alpha1.ReadyReasons)+len(v1alpha1.PausedReasons)+len(v1alpha1.Outcomes))
	out = append(out, v1alpha1.Phases...)
	out = append(out, v1alpha1.ExecutionReasons...)
	out = append(out, v1alpha1.ReadyReasons...)
	out = append(out, v1alpha1.PausedReasons...)
	out = append(out, v1alpha1.Outcomes...)
	return out
}
