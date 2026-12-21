// Package v1alpha1 contains the API types of the ct.cloudticon.com group.
//
// Regenerate zz_generated.deepcopy.go and deploy/controller/crd.yaml after
// changing the types with:
//
//	go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.20.1 \
//	  object paths=./api/... \
//	  crd paths=./api/... output:crd:dir=deploy/controller
//
// controller-gen writes deploy/controller/ct.cloudticon.com_ctreleases.yaml;
// rename it to crd.yaml. controller-tools is a build-time tool only and is not
// a dependency of go.mod.
//
// +kubebuilder:object:generate=true
// +groupName=ct.cloudticon.com
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

// Group is the API group of CtRelease. The Release file read by `ct render`
// is a different kind in the same group.
const Group = "ct.cloudticon.com"

var (
	// GroupVersion is the group and version of the types in this package.
	GroupVersion = schema.GroupVersion{Group: Group, Version: "v1alpha1"}

	// SchemeBuilder collects the functions that register the types.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types of this package to a runtime.Scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
