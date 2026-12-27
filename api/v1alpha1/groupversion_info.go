// Package v1alpha1 contains the Bookrunner API types.
//
// +kubebuilder:object:generate=true
// +groupName=bookrunner.github.io
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	Group   = "bookrunner.github.io"
	Version = "v1alpha1"
)

var (
	// GroupVersion is the API group and version for this package.
	GroupVersion = schema.GroupVersion{Group: Group, Version: Version}

	// SchemeBuilder registers the types with a runtime.Scheme.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)

	// AddToScheme adds the types in this package to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(GroupVersion,
		&Runbook{},
		&RunbookList{},
		&RunbookExecution{},
		&RunbookExecutionList{},
	)
	metav1.AddToGroupVersion(scheme, GroupVersion)
	return nil
}
