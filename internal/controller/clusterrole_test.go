package controller

import (
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

func TestClusterRoleAllowed(t *testing.T) {
	ok := &rbacv1.ClusterRole{Rules: []rbacv1.PolicyRule{{
		APIGroups: []string{""},
		Resources: []string{"pods"},
		Verbs:     []string{"get", "list"},
	}}}
	if err := clusterRoleAllowed(ok); err != nil {
		t.Fatal(err)
	}

	cases := []rbacv1.PolicyRule{
		{APIGroups: []string{"*"}, Resources: []string{"pods"}, Verbs: []string{"get"}},
		{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}},
		{APIGroups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"roles"}, Verbs: []string{"bind"}},
		{APIGroups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"rolebindings"}, Verbs: []string{"create"}},
		{APIGroups: []string{""}, Resources: []string{"serviceaccounts/token"}, Verbs: []string{"create"}},
	}
	for _, rule := range cases {
		role := &rbacv1.ClusterRole{Rules: []rbacv1.PolicyRule{rule}}
		if err := clusterRoleAllowed(role); err == nil {
			t.Errorf("expected rejection for %#v", rule)
		}
	}
}
