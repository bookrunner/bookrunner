package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func scriptHash(script string) string {
	sum := sha256.Sum256([]byte(script))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func executionLabels(exec *v1alpha1.RunbookExecution) map[string]string {
	return map[string]string{
		labelManagedBy: managedByValue,
		labelExecution: exec.Name,
		labelRunbook:   exec.Spec.RunbookRef,
	}
}

func ownerRef(exec *v1alpha1.RunbookExecution) metav1.OwnerReference {
	controller := true
	return metav1.OwnerReference{
		APIVersion: v1alpha1.GroupVersion.String(),
		Kind:       "RunbookExecution",
		Name:       exec.Name,
		UID:        exec.UID,
		Controller: &controller,
	}
}

func buildConfigMap(exec *v1alpha1.RunbookExecution, script string) *corev1.ConfigMap {
	immutable := true
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:            objectName(string(exec.UID)),
			Namespace:       exec.Namespace,
			Labels:          executionLabels(exec),
			OwnerReferences: []metav1.OwnerReference{ownerRef(exec)},
		},
		Immutable: &immutable,
		Data:      map[string]string{scriptKey: script},
	}
}

func buildJob(exec *v1alpha1.RunbookExecution, rb *v1alpha1.Runbook, params map[string]string, resources corev1.ResourceRequirements) (*batchv1.Job, error) {
	timeout := rb.Spec.Job.Timeout
	if timeout == "" {
		timeout = defaultJobTimeout
	}
	deadline, err := time.ParseDuration(timeout)
	if err != nil {
		return nil, fmt.Errorf("job timeout is invalid: %w", err)
	}
	seconds := int64(deadline.Seconds())
	backoff := int32(0)
	completions := int32(1)
	parallelism := int32(1)
	mode := rb.Spec.Policy.Mode
	if mode == "" {
		mode = v1alpha1.ModeDryRun
	}
	dryRun := "false"
	if mode == v1alpha1.ModeDryRun {
		dryRun = "true"
	}

	env := []corev1.EnvVar{
		{Name: "HOME", Value: "/tmp"},
		{Name: "RB_EXECUTION_NAME", Value: escapeEnv(exec.Name)},
		{Name: "RB_CORRELATION_ID", Value: escapeEnv(exec.Spec.Trigger.CorrelationID)},
		{Name: "RB_DRY_RUN", Value: dryRun},
	}
	for _, param := range rb.Spec.Params {
		value, ok := params[param.Name]
		if !ok {
			continue
		}
		env = append(env, corev1.EnvVar{Name: param.Name, Value: escapeEnv(value)})
	}

	allowPrivilegeEscalation := false
	runAsNonRoot := true
	readOnlyRoot := true
	name := objectName(string(exec.UID))
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       exec.Namespace,
			Labels:          executionLabels(exec),
			OwnerReferences: []metav1.OwnerReference{ownerRef(exec)},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:          &backoff,
			Completions:           &completions,
			Parallelism:           &parallelism,
			ActiveDeadlineSeconds: &seconds,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: executionLabels(exec)},
				Spec: corev1.PodSpec{
					ServiceAccountName: name,
					RestartPolicy:      corev1.RestartPolicyNever,
					ImagePullSecrets:   rb.Spec.Job.ImagePullSecrets,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &runAsNonRoot,
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Containers: []corev1.Container{{
						Name:                     containerName,
						Image:                    rb.Spec.Job.Image,
						Command:                  []string{"bash", scriptMount + "/script.sh"},
						Env:                      env,
						Resources:                resources,
						TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &allowPrivilegeEscalation,
							ReadOnlyRootFilesystem:   &readOnlyRoot,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "script", MountPath: scriptMount, ReadOnly: true},
							{Name: "tmp", MountPath: "/tmp"},
						},
					}},
					Volumes: []corev1.Volume{
						{
							Name: "script",
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{Name: name},
								},
							},
						},
						{
							Name: "tmp",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
	}, nil
}

func escapeEnv(value string) string {
	return strings.ReplaceAll(value, "$", "$$")
}

func jobTimeout(rb *v1alpha1.Runbook) string {
	if rb.Spec.Job.Timeout == "" {
		return defaultJobTimeout
	}
	return rb.Spec.Job.Timeout
}

func runbookMode(rb *v1alpha1.Runbook) string {
	if rb.Spec.Policy.Mode == "" {
		return v1alpha1.ModeDryRun
	}
	return rb.Spec.Policy.Mode
}
