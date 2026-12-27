package controller

import (
	"fmt"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
)

func clusterRoleAllowed(role *rbacv1.ClusterRole) error {
	for _, rule := range role.Rules {
		if containsStar(rule.APIGroups) || containsStar(rule.Resources) || containsStar(rule.Verbs) {
			return fmt.Errorf("ClusterRole %s uses a wildcard", role.Name)
		}
		if containsFold(rule.Resources, "secrets") {
			return fmt.Errorf("ClusterRole %s grants access to Secrets", role.Name)
		}
		if containsFold(rule.Verbs, "bind") || containsFold(rule.Verbs, "escalate") || containsFold(rule.Verbs, "impersonate") {
			return fmt.Errorf("ClusterRole %s grants bind, escalate or impersonate", role.Name)
		}
		if changesProtectedRBAC(rule) {
			return fmt.Errorf("ClusterRole %s can change Roles, RoleBindings or service accounts", role.Name)
		}
	}
	return nil
}

func changesProtectedRBAC(rule rbacv1.PolicyRule) bool {
	if !hasWriteVerb(rule.Verbs) {
		return false
	}
	for _, resource := range rule.Resources {
		switch strings.ToLower(resource) {
		case "roles", "rolebindings", "serviceaccounts", "serviceaccounts/token":
			return true
		}
	}
	return false
}

func hasWriteVerb(verbs []string) bool {
	for _, verb := range verbs {
		switch strings.ToLower(verb) {
		case "create", "update", "patch", "delete", "deletecollection", "*":
			return true
		}
	}
	return false
}

func containsStar(values []string) bool {
	for _, value := range values {
		if value == "*" {
			return true
		}
	}
	return false
}

func containsFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(value, want) {
			return true
		}
	}
	return false
}
