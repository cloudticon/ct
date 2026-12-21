package controller

import (
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cloudticon/ct/api/v1alpha1"
)

func testRelease() *v1alpha1.CtRelease {
	return &v1alpha1.CtRelease{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme", Namespace: "apps", UID: types.UID("uid-1"), Generation: 7},
		Spec:       v1alpha1.CtReleaseSpec{Image: "ghcr.io/krs2k/meetme-ct:abc"},
	}
}

func TestRenderJobSecurity(t *testing.T) {
	rel := testRelease()
	rel.Spec.Timeout = &metav1.Duration{Duration: 90 * time.Second}
	job := renderJob(rel, rel.Spec.Image, rel.Spec.Image, "meetme-values-1", "1")
	spec := job.Spec
	pod := spec.Template.Spec

	if spec.BackoffLimit == nil || *spec.BackoffLimit != 0 {
		t.Errorf("backoffLimit = %v, want 0", spec.BackoffLimit)
	}
	if spec.ActiveDeadlineSeconds == nil || *spec.ActiveDeadlineSeconds != 90 {
		t.Errorf("activeDeadlineSeconds = %v, want 90", spec.ActiveDeadlineSeconds)
	}
	if spec.TTLSecondsAfterFinished == nil || *spec.TTLSecondsAfterFinished != 300 {
		t.Errorf("ttlSecondsAfterFinished = %v, want 300", spec.TTLSecondsAfterFinished)
	}
	if pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restartPolicy = %q", pod.RestartPolicy)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("automountServiceAccountToken must be false")
	}
	if pod.EnableServiceLinks == nil || *pod.EnableServiceLinks {
		t.Error("enableServiceLinks must be false")
	}
	psc := pod.SecurityContext
	if psc == nil {
		t.Fatal("pod securityContext is nil")
	}
	if psc.RunAsNonRoot == nil || !*psc.RunAsNonRoot {
		t.Error("runAsNonRoot must be true")
	}
	if psc.RunAsUser == nil || *psc.RunAsUser != 65532 {
		t.Errorf("runAsUser = %v", psc.RunAsUser)
	}
	if psc.RunAsGroup == nil || *psc.RunAsGroup != 65532 {
		t.Errorf("runAsGroup = %v", psc.RunAsGroup)
	}
	if psc.SeccompProfile == nil || psc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("seccompProfile = %v", psc.SeccompProfile)
	}

	if len(pod.Containers) != 1 {
		t.Fatalf("containers = %d, want 1", len(pod.Containers))
	}
	c := pod.Containers[0]
	if c.Name != "render" || c.Image != rel.Spec.Image {
		t.Errorf("container = %q image %q", c.Name, c.Image)
	}
	if c.ImagePullPolicy != corev1.PullIfNotPresent {
		t.Errorf("imagePullPolicy = %q", c.ImagePullPolicy)
	}
	if len(c.Command) != 0 {
		t.Errorf("command must be unset, got %v", c.Command)
	}
	sc := c.SecurityContext
	if sc == nil {
		t.Fatal("container securityContext is nil")
	}
	if sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
		t.Error("readOnlyRootFilesystem must be true")
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Error("allowPrivilegeEscalation must be false")
	}
	if sc.Capabilities == nil || !reflect.DeepEqual(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) {
		t.Errorf("capabilities = %v", sc.Capabilities)
	}
	lim := c.Resources.Limits
	for name, want := range map[corev1.ResourceName]string{
		corev1.ResourceCPU:              "1",
		corev1.ResourceMemory:           "512Mi",
		corev1.ResourceEphemeralStorage: "16Mi",
	} {
		w := resource.MustParse(want)
		if got := lim[name]; got.Cmp(w) != 0 {
			t.Errorf("limit %s = %s, want %s", name, got.String(), want)
		}
	}
	req := c.Resources.Requests
	if got := req[corev1.ResourceCPU]; got.Cmp(resource.MustParse("100m")) != 0 {
		t.Errorf("request cpu = %s", got.String())
	}
	if got := req[corev1.ResourceMemory]; got.Cmp(resource.MustParse("128Mi")) != 0 {
		t.Errorf("request memory = %s", got.String())
	}

	if len(c.VolumeMounts) != 1 || c.VolumeMounts[0].MountPath != "/ct/values" || !c.VolumeMounts[0].ReadOnly {
		t.Errorf("volumeMounts = %v", c.VolumeMounts)
	}
	if len(pod.Volumes) != 1 || pod.Volumes[0].ConfigMap == nil || pod.Volumes[0].ConfigMap.Name != "meetme-values-1" {
		t.Errorf("volumes = %v", pod.Volumes)
	}
	if pod.Volumes[0].Name != c.VolumeMounts[0].Name {
		t.Error("volume and mount names differ")
	}

	labels := spec.Template.Labels
	if labels[LabelRender] != "true" || labels[LabelRelease] != "meetme" || labels["app.kubernetes.io/managed-by"] != "ct-controller" {
		t.Errorf("pod labels = %v", labels)
	}
	if job.Labels[LabelRender] != "true" || job.Labels[LabelRelease] != "meetme" {
		t.Errorf("job labels = %v", job.Labels)
	}
	if job.Namespace != "apps" || job.Name != "meetme-render-1" {
		t.Errorf("job = %s/%s", job.Namespace, job.Name)
	}
	assertControllerRef(t, job.OwnerReferences, rel)
}

func assertControllerRef(t *testing.T, refs []metav1.OwnerReference, rel *v1alpha1.CtRelease) {
	t.Helper()
	if len(refs) != 1 {
		t.Fatalf("ownerReferences = %v", refs)
	}
	r := refs[0]
	if r.Kind != "CtRelease" || r.Name != rel.Name || r.UID != rel.UID ||
		r.APIVersion != "ct.cloudticon.com/v1alpha1" ||
		r.Controller == nil || !*r.Controller || r.BlockOwnerDeletion == nil || !*r.BlockOwnerDeletion {
		t.Errorf("ownerReference = %+v", r)
	}
}

func TestRenderJobGenerationAnnotation(t *testing.T) {
	rel := testRelease()
	job := renderJob(rel, rel.Spec.Image, rel.Spec.Image, "cm", "1")
	if got := job.Annotations[AnnotationGeneration]; got != "7" {
		t.Errorf("annotation %s = %q, want 7", AnnotationGeneration, got)
	}
	if AnnotationGeneration != "ct.cloudticon.com/generation" {
		t.Errorf("AnnotationGeneration = %q", AnnotationGeneration)
	}
}

func TestRenderJobArgs(t *testing.T) {
	rel := testRelease()
	rel.Spec.ReleaseName = "custom"
	image := "ghcr.io/krs2k/meetme-ct@sha256:abcd"
	job := renderJob(rel, image, image, "cm", "2")
	want := []string{
		"--contract", "1", "--release-name", "custom", "--namespace", "apps",
		"--values", "/ct/values/values.yaml", "--package-ref", image,
	}
	got := job.Spec.Template.Spec.Containers[0].Args
	if !reflect.DeepEqual(got, want) {
		t.Errorf("args = %v, want %v", got, want)
	}
	if job.Spec.Template.Spec.Containers[0].Image != image {
		t.Errorf("image = %q", job.Spec.Template.Spec.Containers[0].Image)
	}
}

func TestRenderJobDefaultReleaseName(t *testing.T) {
	rel := testRelease()
	job := renderJob(rel, rel.Spec.Image, rel.Spec.Image, "cm", "1")
	args := job.Spec.Template.Spec.Containers[0].Args
	if args[3] != "meetme" {
		t.Errorf("release name arg = %q, want meetme", args[3])
	}
	if got := *job.Spec.ActiveDeadlineSeconds; got != 120 {
		t.Errorf("default activeDeadlineSeconds = %d, want 120", got)
	}
}

func TestRenderJobNoPullSecret(t *testing.T) {
	rel := testRelease()
	job := renderJob(rel, rel.Spec.Image, rel.Spec.Image, "cm", "1")
	if n := len(job.Spec.Template.Spec.ImagePullSecrets); n != 0 {
		t.Errorf("imagePullSecrets = %d, want 0", n)
	}
	rel.Spec.PullSecretRef = &corev1.LocalObjectReference{Name: "ghcr-pull"}
	job = renderJob(rel, rel.Spec.Image, rel.Spec.Image, "cm", "1")
	got := job.Spec.Template.Spec.ImagePullSecrets
	if len(got) != 1 || got[0].Name != "ghcr-pull" {
		t.Errorf("imagePullSecrets = %v", got)
	}
}

func TestRenderJobNameLength(t *testing.T) {
	rel := testRelease()
	rel.Name = strings.Repeat("a", 60)
	job := renderJob(rel, rel.Spec.Image, rel.Spec.Image, "cm", "12")
	if len(job.Name) > 63 {
		t.Errorf("job name length = %d (%s)", len(job.Name), job.Name)
	}
	if !strings.HasSuffix(job.Name, "-render-12") {
		t.Errorf("job name %q lost its attempt suffix", job.Name)
	}
	if got := job.Labels[LabelRelease]; len(got) != 60 {
		t.Errorf("release label = %q", got)
	}
	// Different attempts stay distinct after truncation.
	other := renderJob(rel, rel.Spec.Image, rel.Spec.Image, "cm", "13")
	if other.Name == job.Name {
		t.Error("attempts collide after truncation")
	}
}

func TestRenderConfigMap(t *testing.T) {
	rel := testRelease()
	cm := renderConfigMap(rel, "meetme-values-1", "a: 1\n")
	if cm.Name != "meetme-values-1" || cm.Namespace != "apps" {
		t.Errorf("configmap = %s/%s", cm.Namespace, cm.Name)
	}
	if cm.Data["values.yaml"] != "a: 1\n" {
		t.Errorf("data = %v", cm.Data)
	}
	assertControllerRef(t, cm.OwnerReferences, rel)
}

func TestValuesDataDeterministic(t *testing.T) {
	a := testRelease()
	a.Spec.Values = &apiextensionsv1.JSON{Raw: []byte(`{"b":2,"a":{"y":1,"x":[3,1]},"c":"z"}`)}
	b := testRelease()
	b.Spec.Values = &apiextensionsv1.JSON{Raw: []byte(`{"c":"z","a":{"x":[3,1],"y":1},"b":2}`)}
	ya, ha, err := valuesData(a)
	if err != nil {
		t.Fatal(err)
	}
	yb, hb, err := valuesData(b)
	if err != nil {
		t.Fatal(err)
	}
	if ya != yb || ha != hb {
		t.Errorf("not deterministic:\n%s\n%s", ya, yb)
	}
	if !strings.HasPrefix(ha, "sha256:") || len(ha) != len("sha256:")+64 {
		t.Errorf("hash = %q", ha)
	}
	if want := "a:\n  x:\n  - 3\n  - 1\n  \"y\": 1\nb: 2\nc: z\n"; ya != want {
		t.Errorf("yaml = %q, want %q", ya, want)
	}
	b.Spec.Values = &apiextensionsv1.JSON{Raw: []byte(`{"a":1}`)}
	_, hc, _ := valuesData(b)
	if hc == ha {
		t.Error("different values gave the same hash")
	}
}

func TestValuesDataKeepsNumbers(t *testing.T) {
	rel := testRelease()
	rel.Spec.Values = &apiextensionsv1.JSON{Raw: []byte(`{"z":1.5,"big":9007199254740993,"neg":-9007199254740993,"f":0.1,"i":42}`)}
	y, _, err := valuesData(rel)
	if err != nil {
		t.Fatal(err)
	}
	if want := "big: 9007199254740993\nf: 0.1\ni: 42\nneg: -9007199254740993\nz: 1.5\n"; y != want {
		t.Fatalf("yaml = %q, want %q", y, want)
	}
}

func TestValuesDataEmpty(t *testing.T) {
	for name, v := range map[string]*apiextensionsv1.JSON{
		"nil":   nil,
		"empty": {},
		"null":  {Raw: []byte("null")},
		"{}":    {Raw: []byte("{}")},
	} {
		rel := testRelease()
		rel.Spec.Values = v
		y, h, err := valuesData(rel)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if y != "{}\n" {
			t.Errorf("%s: yaml = %q, want {}", name, y)
		}
		if !strings.HasPrefix(h, "sha256:") {
			t.Errorf("%s: hash = %q", name, h)
		}
	}
}

func TestValuesDataInvalid(t *testing.T) {
	rel := testRelease()
	rel.Spec.Values = &apiextensionsv1.JSON{Raw: []byte(`{nope`)}
	if _, _, err := valuesData(rel); err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestIsolationPolicy(t *testing.T) {
	np := isolationPolicy("apps")
	if np.Name != NetworkPolicyName || np.Namespace != "apps" {
		t.Errorf("policy = %s/%s", np.Namespace, np.Name)
	}
	if got := np.Spec.PodSelector.MatchLabels; !reflect.DeepEqual(got, map[string]string{LabelRender: "true"}) {
		t.Errorf("podSelector = %v", got)
	}
	want := []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}
	if !reflect.DeepEqual(np.Spec.PolicyTypes, want) {
		t.Errorf("policyTypes = %v", np.Spec.PolicyTypes)
	}
	if len(np.Spec.Ingress) != 0 || len(np.Spec.Egress) != 0 {
		t.Error("policy must have no rules")
	}
}
