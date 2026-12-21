package v1alpha1

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Condition types of CtRelease.
const (
	ConditionRendered = "Rendered"
	ConditionApplied  = "Applied"
	ConditionReady    = "Ready"
)

// Condition reasons of CtRelease.
const (
	ReasonRendered            = "Rendered"
	ReasonRenderFailed        = "RenderFailed"
	ReasonImagePullFailed     = "ImagePullFailed"
	ReasonContractUnsupported = "ContractUnsupported"
	ReasonOutputInvalid       = "OutputInvalid"
	ReasonPolicyViolation     = "PolicyViolation"
	ReasonTimeout             = "Timeout"
	ReasonApplied             = "Applied"
	ReasonApplyFailed         = "ApplyFailed"
	ReasonApplyPending        = "ApplyPending"
	ReasonNoKustomization     = "NoKustomization"
	ReasonProgressing         = "Progressing"
	ReasonIsolationBroken     = "IsolationBroken"
)

const (
	// DefaultTimeout is the render timeout when spec.timeout is unset.
	DefaultTimeout = 2 * time.Minute
	// MaxTimeout is the largest render timeout; longer values are clamped.
	MaxTimeout = 10 * time.Minute
)

// CtReleaseSpec describes the package image to render and how.
type CtReleaseSpec struct {
	// Image is the package image to render, a tag or a digest reference.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// PullSecretRef names a kubernetes.io/dockerconfigjson Secret in the
	// namespace of the CtRelease used to pull Image.
	// +optional
	PullSecretRef *corev1.LocalObjectReference `json:"pullSecretRef,omitempty"`

	// ReleaseName is the release name passed to the render; it defaults to
	// metadata.name.
	// +optional
	ReleaseName string `json:"releaseName,omitempty"`

	// Values is an arbitrary object merged over the values baked into the
	// image. They are visible in the resource and must not be secrets.
	// +optional
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	Values *apiextensionsv1.JSON `json:"values,omitempty"`

	// Timeout bounds one render (default 2m, at most 10m), for example "90s".
	// +optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ms|s|m|h))+$`
	Timeout *metav1.Duration `json:"timeout,omitempty"`

	// Suspend stops reconciliation while true.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
}

// ArtifactRef identifies the published artifact of a CtRelease.
type ArtifactRef struct {
	Revision string `json:"revision,omitempty"`
	Digest   string `json:"digest,omitempty"`
}

// Diagnostic is one ct diagnostic reported by a failed render.
type Diagnostic struct {
	Code    string `json:"code,omitempty"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Message string `json:"message,omitempty"`
}

// CtReleaseStatus is the observed state of a CtRelease.
type CtReleaseStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// LastAttemptedImage is the image of the latest render attempt.
	// +optional
	LastAttemptedImage string `json:"lastAttemptedImage,omitempty"`

	// LastRenderedImage is the digest reference (imageID) of the image that
	// last rendered successfully.
	// +optional
	LastRenderedImage string `json:"lastRenderedImage,omitempty"`

	// CT is the ct version that rendered the package.
	// +optional
	CT string `json:"ct,omitempty"`

	// +optional
	Artifact *ArtifactRef `json:"artifact,omitempty"`

	// Diagnostics holds the first 20 diagnostics of a failed render, sorted.
	// +optional
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

// CtRelease renders a ct package image and publishes the result as an
// ExternalArtifact in its own namespace.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=ctreleases
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Image",type="string",JSONPath=`.spec.image`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=`.metadata.creationTimestamp`
type CtRelease struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   CtReleaseSpec   `json:"spec,omitempty"`
	Status CtReleaseStatus `json:"status,omitempty"`
}

// CtReleaseList is a list of CtRelease.
//
// +kubebuilder:object:root=true
type CtReleaseList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []CtRelease `json:"items"`
}

func init() {
	SchemeBuilder.Register(&CtRelease{}, &CtReleaseList{})
}

// EffectiveReleaseName returns spec.releaseName, or metadata.name when unset.
func (r *CtRelease) EffectiveReleaseName() string {
	if r.Spec.ReleaseName != "" {
		return r.Spec.ReleaseName
	}
	return r.Name
}

// EffectiveTimeout returns spec.timeout, defaulting to DefaultTimeout and
// clamped to MaxTimeout. A non-positive timeout also gets the default.
func (r *CtRelease) EffectiveTimeout() time.Duration {
	t := DefaultTimeout
	if r.Spec.Timeout != nil && r.Spec.Timeout.Duration > 0 {
		t = r.Spec.Timeout.Duration
	}
	if t > MaxTimeout {
		t = MaxTimeout
	}
	return t
}
