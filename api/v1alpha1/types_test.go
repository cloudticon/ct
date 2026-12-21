package v1alpha1

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"
)

func TestEffectiveDefaults(t *testing.T) {
	dur := func(d time.Duration) *metav1.Duration { return &metav1.Duration{Duration: d} }
	tests := []struct {
		name        string
		spec        CtReleaseSpec
		wantRelease string
		wantTimeout time.Duration
	}{
		{"empty", CtReleaseSpec{}, "app", 2 * time.Minute},
		{"explicit", CtReleaseSpec{ReleaseName: "other", Timeout: dur(90 * time.Second)}, "other", 90 * time.Second},
		{"clamped", CtReleaseSpec{Timeout: dur(20 * time.Minute)}, "app", 10 * time.Minute},
		{"max", CtReleaseSpec{Timeout: dur(10 * time.Minute)}, "app", 10 * time.Minute},
		{"non-positive", CtReleaseSpec{Timeout: dur(0)}, "app", 2 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &CtRelease{ObjectMeta: metav1.ObjectMeta{Name: "app"}, Spec: tt.spec}
			require.Equal(t, tt.wantRelease, r.EffectiveReleaseName())
			require.Equal(t, tt.wantTimeout, r.EffectiveTimeout())
		})
	}
}

func TestAddToScheme(t *testing.T) {
	s := runtime.NewScheme()
	require.NoError(t, AddToScheme(s))
	for _, obj := range []runtime.Object{&CtRelease{}, &CtReleaseList{}} {
		gvks, _, err := s.ObjectKinds(obj)
		require.NoError(t, err)
		require.Len(t, gvks, 1)
		require.Equal(t, "ct.cloudticon.com", gvks[0].Group)
		require.Equal(t, "v1alpha1", gvks[0].Version)
	}
}

func TestDeepCopy(t *testing.T) {
	orig := &CtRelease{
		Spec: CtReleaseSpec{Image: "img", Values: &apiextensionsv1.JSON{Raw: []byte(`{"a":1}`)}},
		Status: CtReleaseStatus{
			Conditions:  []metav1.Condition{{Type: ConditionReady, Status: metav1.ConditionTrue}},
			Artifact:    &ArtifactRef{Revision: "r"},
			Diagnostics: []Diagnostic{{Code: "c"}},
		},
	}
	cp := orig.DeepCopy()
	cp.Spec.Values.Raw[2] = 'b'
	cp.Status.Conditions[0].Type = "Changed"
	cp.Status.Artifact.Revision = "x"
	cp.Status.Diagnostics[0].Code = "y"
	require.Equal(t, `{"a":1}`, string(orig.Spec.Values.Raw))
	require.Equal(t, ConditionReady, orig.Status.Conditions[0].Type)
	require.Equal(t, "r", orig.Status.Artifact.Revision)
	require.Equal(t, "c", orig.Status.Diagnostics[0].Code)
}

func TestCRDMatchesTypes(t *testing.T) {
	data, err := os.ReadFile("../../deploy/controller/crd.yaml")
	require.NoError(t, err)
	var crd apiextensionsv1.CustomResourceDefinition
	require.NoError(t, yaml.UnmarshalStrict(data, &crd))

	require.Equal(t, "ctreleases.ct.cloudticon.com", crd.Name)
	require.Equal(t, Group, crd.Spec.Group)
	require.Equal(t, "CtRelease", crd.Spec.Names.Kind)
	require.Equal(t, "CtReleaseList", crd.Spec.Names.ListKind)
	require.Equal(t, apiextensionsv1.NamespaceScoped, crd.Spec.Scope)
	require.Len(t, crd.Spec.Versions, 1)

	v := crd.Spec.Versions[0]
	require.Equal(t, GroupVersion.Version, v.Name)
	require.True(t, v.Served)
	require.True(t, v.Storage)
	require.NotNil(t, v.Subresources)
	require.NotNil(t, v.Subresources.Status)

	var cols []string
	for _, c := range v.AdditionalPrinterColumns {
		cols = append(cols, c.Name+"="+c.JSONPath)
	}
	require.Equal(t, []string{
		`Ready=.status.conditions[?(@.type=="Ready")].status`,
		"Image=.spec.image",
		"Age=.metadata.creationTimestamp",
	}, cols)

	spec := v.Schema.OpenAPIV3Schema.Properties["spec"]
	require.Equal(t, []string{"image"}, spec.Required)
	image := spec.Properties["image"]
	require.NotNil(t, image.MinLength)
	require.EqualValues(t, 1, *image.MinLength)
	values := spec.Properties["values"]
	require.NotNil(t, values.XPreserveUnknownFields)
	require.True(t, *values.XPreserveUnknownFields)
	timeout := spec.Properties["timeout"]
	require.Equal(t, "string", timeout.Type)
	require.Equal(t, `^([0-9]+(\.[0-9]+)?(ms|s|m|h))+$`, timeout.Pattern)

	// Every json field of the types must exist in the schema.
	for _, f := range []string{"image", "pullSecretRef", "releaseName", "values", "timeout", "suspend"} {
		require.Contains(t, spec.Properties, f)
	}
	status := v.Schema.OpenAPIV3Schema.Properties["status"]
	for _, f := range []string{"observedGeneration", "conditions", "lastAttemptedImage", "lastRenderedImage", "ct", "artifact", "diagnostics"} {
		require.Contains(t, status.Properties, f)
	}
}
