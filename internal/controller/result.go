package controller

import (
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

type jobOutcome struct {
	started    bool
	finished   bool
	imagePull  bool
	deadline   bool
	jobFailed  bool
	failReason string
	exitCode   *int32
	message    string
	imageID    string
}

func inspectJob(job *batchv1.Job, pod *corev1.Pod) jobOutcome {
	var out jobOutcome
	if job != nil {
		for _, cond := range job.Status.Conditions {
			if (cond.Type == batchv1.JobFailed || cond.Type == batchv1.JobFailureTarget) && cond.Status == corev1.ConditionTrue {
				out.jobFailed = true
				if cond.Reason != "" {
					out.failReason = cond.Reason
				}
				if cond.Reason == "DeadlineExceeded" {
					out.deadline = true
				}
			}
		}
	}
	if pod == nil {
		return out
	}
	status := containerStatus(pod)
	if status == nil {
		if podWaitingImagePull(pod) {
			out.imagePull = true
		}
		return out
	}
	if status.ImageID != "" {
		out.imageID = status.ImageID
	}
	if status.State.Waiting != nil && imagePullReason(status.State.Waiting.Reason) {
		out.imagePull = true
	}
	if status.State.Running != nil || (status.State.Terminated != nil && !status.State.Terminated.StartedAt.IsZero()) {
		out.started = true
	}
	if status.State.Terminated != nil {
		out.started = true
		out.finished = true
		code := status.State.Terminated.ExitCode
		out.exitCode = &code
		out.message = trimMessage(status.State.Terminated.Message)
	}
	return out
}

func containerStatus(pod *corev1.Pod) *corev1.ContainerStatus {
	for i := range pod.Status.ContainerStatuses {
		if pod.Status.ContainerStatuses[i].Name == containerName {
			return &pod.Status.ContainerStatuses[i]
		}
	}
	if len(pod.Status.ContainerStatuses) == 1 {
		return &pod.Status.ContainerStatuses[0]
	}
	return nil
}

func podWaitingImagePull(pod *corev1.Pod) bool {
	for _, status := range pod.Status.ContainerStatuses {
		if status.State.Waiting != nil && imagePullReason(status.State.Waiting.Reason) {
			return true
		}
	}
	return false
}

func imagePullReason(reason string) bool {
	switch reason {
	case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull":
		return true
	default:
		return false
	}
}

func trimMessage(message string) string {
	message = strings.TrimSpace(message)
	if len(message) > 4096 {
		return message[:4096]
	}
	return message
}

func phaseForExit(code int32) (phase, reason string) {
	switch code {
	case 0:
		return "Succeeded", reasonCompleted
	case 10:
		return "Skipped", reasonNothingToDo
	default:
		return "Failed", reasonScriptFailed
	}
}
