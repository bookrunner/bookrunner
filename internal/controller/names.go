package controller

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	defaultRunbooksNamespace   = "runbooks"
	defaultControllerNamespace = "bookrunner-system"
)

var (
	// NamespaceRunbooks is the only namespace the controller watches and writes
	// executions, Jobs and Leases in. Set it once at startup with Configure.
	NamespaceRunbooks = defaultRunbooksNamespace
	// controllerNamespace holds the controller's leader election Lease.
	controllerNamespace = defaultControllerNamespace
)

// Configure sets the runbooks namespace and the controller's own namespace.
// Empty values keep the defaults. Call it before ManagerOptions and Setup.
func Configure(runbooksNamespace, systemNamespace string) {
	if runbooksNamespace != "" {
		NamespaceRunbooks = runbooksNamespace
	}
	if systemNamespace != "" {
		controllerNamespace = systemNamespace
	}
}

const (
	labelManagedBy   = "app.kubernetes.io/managed-by"
	labelExecution   = "bookrunner.github.io/execution"
	labelRunbook     = "bookrunner.github.io/runbook"
	managedByValue   = "bookrunner"
	finalizerCleanup = "bookrunner.github.io/cleanup"
	leaseAnnotation  = "bookrunner.github.io/execution"

	annotationImagePull     = "bookrunner.github.io/image-pull-error"
	annotationJobNamed      = "bookrunner.github.io/job-named-at"
	annotationAccessStarted = "bookrunner.github.io/access-started-at"
	annotationPendingResult = "bookrunner.github.io/pending-result"

	reasonReady                 = "Ready"
	reasonInvalidPattern        = "InvalidPattern"
	reasonUnknownPlaceholder    = "UnknownPlaceholder"
	reasonClusterRoleNotFound   = "ClusterRoleNotFound"
	reasonClusterRoleNotAllowed = "ClusterRoleNotAllowed"
	reasonRetentionTooShort     = "RetentionTooShort"

	reasonPreparingAccess   = "PreparingAccess"
	reasonStarting          = "Starting"
	reasonJobCreated        = "JobCreated"
	reasonCompleted         = "Completed"
	reasonNothingToDo       = "NothingToDo"
	reasonScriptFailed      = "ScriptFailed"
	reasonTimeout           = "Timeout"
	reasonImagePullFailed   = "ImagePullFailed"
	reasonPodNotStarted     = "PodNotStarted"
	reasonJobCreationFailed = "JobCreationFailed"
	reasonJobMissing        = "JobMissing"
	reasonAccessSetupFailed = "AccessSetupFailed"

	readyCondition = "Ready"
	scriptKey      = "script.sh"
	scriptMount    = "/runbook"
	containerName  = "script"

	defaultRetention  = 168 * time.Hour
	jobMissingGrace   = 60 * time.Second
	defaultAccessWait = 30 * time.Second
	defaultSweepEvery = 10 * time.Minute
	defaultJobTimeout = "5m"
	indexRunbookRef   = "spec.runbookRef"
	leaderElectionID  = "bookrunner-controller"
)

var defaultProtectedNamespaces = []string{
	"kube-*",
	"openshift",
	"openshift-*",
	"argocd",
	"runbooks",
	"bookrunner-system",
}

func defaultJobResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("50m"),
			corev1.ResourceMemory: resource.MustParse("64Mi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("256Mi"),
		},
	}
}

func objectName(uid string) string {
	return "rbx-" + uid
}
