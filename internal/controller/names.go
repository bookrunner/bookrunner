package controller

import (
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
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

	reasonReady                 = v1alpha1.ReasonReady
	reasonInvalidPattern        = v1alpha1.ReasonInvalidPattern
	reasonUnknownPlaceholder    = v1alpha1.ReasonUnknownPlaceholder
	reasonClusterRoleNotFound   = v1alpha1.ReasonClusterRoleNotFound
	reasonClusterRoleNotAllowed = v1alpha1.ReasonClusterRoleNotAllowed
	reasonRetentionTooShort     = v1alpha1.ReasonRetentionTooShort

	reasonPreparingAccess   = v1alpha1.ReasonPreparingAccess
	reasonStarting          = v1alpha1.ReasonStarting
	reasonJobCreated        = v1alpha1.ReasonJobCreated
	reasonCompleted         = v1alpha1.ReasonCompleted
	reasonNothingToDo       = v1alpha1.ReasonNothingToDo
	reasonScriptFailed      = v1alpha1.ReasonScriptFailed
	reasonTimeout           = v1alpha1.ReasonTimeout
	reasonImagePullFailed   = v1alpha1.ReasonImagePullFailed
	reasonPodNotStarted     = v1alpha1.ReasonPodNotStarted
	reasonJobCreationFailed = v1alpha1.ReasonJobCreationFailed
	reasonJobMissing        = v1alpha1.ReasonJobMissing
	reasonAccessSetupFailed = v1alpha1.ReasonAccessSetupFailed

	readyCondition = v1alpha1.ConditionReady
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
