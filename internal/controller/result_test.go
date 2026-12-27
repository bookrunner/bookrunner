package controller

import (
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPhaseForExit(t *testing.T) {
	if phase, reason := phaseForExit(0); phase != "Succeeded" || reason != reasonCompleted {
		t.Fatalf("0 -> %s/%s", phase, reason)
	}
	if phase, reason := phaseForExit(10); phase != "Skipped" || reason != reasonNothingToDo {
		t.Fatalf("10 -> %s/%s", phase, reason)
	}
	if phase, reason := phaseForExit(1); phase != "Failed" || reason != reasonScriptFailed {
		t.Fatalf("1 -> %s/%s", phase, reason)
	}
}

func TestInspectJobReadsExitCodeAndImagePull(t *testing.T) {
	pod := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name:    containerName,
		ImageID: "img",
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			ExitCode:  10,
			Message:   "nothing to do",
			StartedAt: metav1.Now(),
		}},
	}}}}
	got := inspectJob(&batchv1.Job{}, pod)
	if !got.finished || got.exitCode == nil || *got.exitCode != 10 || got.message != "nothing to do" {
		t.Fatalf("got %+v", got)
	}

	pull := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name:  containerName,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
	}}}}
	if !inspectJob(&batchv1.Job{}, pull).imagePull {
		t.Fatal("expected image pull")
	}

	deadline := &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{
		Type:   batchv1.JobFailureTarget,
		Status: corev1.ConditionTrue,
		Reason: "DeadlineExceeded",
	}}}}
	killed := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name: containerName,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			ExitCode:  137,
			StartedAt: metav1.Now(),
		}},
	}}}}
	got = inspectJob(deadline, killed)
	if !got.deadline || !got.started || got.exitCode == nil || *got.exitCode != 137 {
		t.Fatalf("deadline kill = %+v", got)
	}

	backoff := &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{
		Type:   batchv1.JobFailed,
		Status: corev1.ConditionTrue,
		Reason: "BackoffLimitExceeded",
	}}}}
	got = inspectJob(backoff, nil)
	if !got.jobFailed || got.failReason != "BackoffLimitExceeded" || got.deadline {
		t.Fatalf("backoff = %+v", got)
	}
}
