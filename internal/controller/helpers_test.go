package controller

import (
	"github.com/bookrunner/bookrunner/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func sampleRunbook(name, mode, script string) *v1alpha1.Runbook {
	nameDefault := "demo"
	return &v1alpha1.Runbook{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: NamespaceRunbooks},
		Spec: v1alpha1.RunbookSpec{
			Description: "sample",
			Owner:       "bookrunner",
			Params: []v1alpha1.Param{
				{Name: "RB_NAMESPACE", Required: true, Pattern: "[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?"},
				{Name: "RB_NAME", Default: &nameDefault, Pattern: "[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?"},
			},
			Target: v1alpha1.Target{Namespace: "$(RB_NAMESPACE)", Kind: "Deployment", Name: "$(RB_NAME)"},
			Policy: v1alpha1.Policy{
				AllowedRequesters:  []v1alpha1.Requester{v1alpha1.Requester(testUser), "kubernetes-admin"},
				Scope:              v1alpha1.Scope{IncludedNamespaces: []v1alpha1.NamePattern{"*"}},
				Limit:              v1alpha1.Limit{Count: 100, Window: "1h"},
				TotalLimit:         v1alpha1.Limit{Count: 100, Window: "1h"},
				MaxConcurrent:      100,
				PauseAfterFailures: ptrInt32(0),
				StartWithin:        "30m",
				Mode:               mode,
			},
			Job: v1alpha1.RunbookJob{
				Image:           "example:dev",
				ClusterRoleName: "rb-sample",
				Timeout:         "1m",
				Script:          script,
			},
		},
	}
}

func sampleExecution(name, runbook string, params map[string]v1alpha1.ParamValue) *v1alpha1.RunbookExecution {
	return &v1alpha1.RunbookExecution{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: NamespaceRunbooks},
		Spec: v1alpha1.RunbookExecutionSpec{
			RunbookRef: runbook,
			Params:     params,
			Trigger: v1alpha1.Trigger{
				Source:      "manual",
				RequestedBy: testUser,
			},
		},
	}
}

func sampleRole() *rbacv1.ClusterRole {
	return &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "rb-sample"},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{""},
			Resources: []string{"pods"},
			Verbs:     []string{"get", "list"},
		}},
	}
}

func defaultParams() map[string]v1alpha1.ParamValue {
	return map[string]v1alpha1.ParamValue{"RB_NAMESPACE": "default"}
}

func ptrInt32(v int32) *int32 { return &v }

func envMapFromCore(vars []corev1.EnvVar) map[string]string {
	out := map[string]string{}
	for _, item := range vars {
		out[item.Name] = item.Value
	}
	return out
}
