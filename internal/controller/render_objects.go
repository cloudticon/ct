// Package controller holds the CtRelease controller: it builds the isolated
// render Jobs, reads their results and publishes artifacts.
package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/cloudticon/ct/api/v1alpha1"
	"github.com/cloudticon/ct/pkg/rendercontract"
)

// Labels, annotations and names of the objects built for a render.
const (
	// LabelRender marks render pods; the isolation NetworkPolicy selects it.
	LabelRender = "ct.cloudticon.com/render"
	// LabelRelease holds the CtRelease a render object belongs to: its name,
	// shortened with a hash when longer than 63 characters (releaseLabel).
	LabelRelease = "ct.cloudticon.com/ctrelease"
	// AnnotationGeneration holds the CtRelease generation a Job renders.
	AnnotationGeneration = "ct.cloudticon.com/generation"
	// NetworkPolicyName is the name of the isolation NetworkPolicy.
	NetworkPolicyName = "ct-render-isolation"

	labelManagedBy = "app.kubernetes.io/managed-by"
	managedBy      = "ct-controller"
	valuesKey      = "values.yaml"
	valuesVolume   = "values"
	renderUser     = int64(65532)
	jobTTLSeconds  = int32(300)
	maxNameLength  = 63
)

// releaseLabel is the value of the ct.cloudticon.com/ctrelease label for a
// CtRelease name: the name itself when it fits a label value (63
// characters), otherwise its first 52 characters, "-" and 10 hex digits of
// its sha256. Every object and selector uses it.
func releaseLabel(name string) string {
	if len(name) <= maxNameLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return name[:52] + "-" + hex.EncodeToString(sum[:])[:10]
}

// valuesData returns spec.values as YAML with sorted keys ("{}" when unset)
// and the hash of that YAML in the form sha256:<hex>. Numbers keep their
// text: the JSON is converted to YAML directly, without float64.
func valuesData(rel *v1alpha1.CtRelease) (string, string, error) {
	raw := []byte("{}")
	if rel.Spec.Values != nil && len(bytes.TrimSpace(rel.Spec.Values.Raw)) > 0 {
		raw = bytes.TrimSpace(rel.Spec.Values.Raw)
	}
	if !json.Valid(raw) {
		return "", "", fmt.Errorf("decode spec.values: invalid JSON")
	}
	if bytes.Equal(raw, []byte("null")) {
		raw = []byte("{}")
	}
	out, err := yaml.JSONToYAML(raw)
	if err != nil {
		return "", "", fmt.Errorf("encode spec.values: %w", err)
	}
	sum := sha256.Sum256(out)
	return string(out), "sha256:" + hex.EncodeToString(sum[:]), nil
}

func ownerRef(rel *v1alpha1.CtRelease) metav1.OwnerReference {
	return *metav1.NewControllerRef(rel, v1alpha1.GroupVersion.WithKind("CtRelease"))
}

// renderConfigMap holds the values file mounted into the render Job.
func renderConfigMap(rel *v1alpha1.CtRelease, name, data string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       rel.Namespace,
			Labels:          map[string]string{labelManagedBy: managedBy, LabelRelease: releaseLabel(rel.Name)},
			OwnerReferences: []metav1.OwnerReference{ownerRef(rel)},
		},
		Data: map[string]string{valuesKey: data},
	}
}

// jobName returns <release>-render-<attempt>, shortening the release part so
// the whole name stays within 63 characters and the attempt is preserved.
func jobName(release, attempt string) string {
	suffix := "-render-" + attempt
	if room := maxNameLength - len(suffix); len(release) > room {
		release = strings.TrimRight(release[:max(room, 0)], "-.")
	}
	return release + suffix
}

// renderPodLabels are the labels of a render Job and its pod.
func renderPodLabels(rel *v1alpha1.CtRelease) map[string]string {
	return map[string]string{
		labelManagedBy: managedBy,
		LabelRender:    "true",
		LabelRelease:   releaseLabel(rel.Name),
	}
}

// renderJob builds the isolated Job that renders image for rel. packageRef is
// the reference written to the ct.cloudticon.com/package annotation of the
// rendered objects: spec.image for a render of the spec, the reference of the
// original render for a restore (which pulls image, the pinned digest).
func renderJob(rel *v1alpha1.CtRelease, image, packageRef, cmName, attempt string) *batchv1.Job {
	labels := renderPodLabels(rel)
	podLabels := renderPodLabels(rel)

	var pullSecrets []corev1.LocalObjectReference
	if rel.Spec.PullSecretRef != nil {
		pullSecrets = []corev1.LocalObjectReference{{Name: rel.Spec.PullSecretRef.Name}}
	}
	args := rendercontract.Args{
		ReleaseName: rel.EffectiveReleaseName(),
		Namespace:   rel.Namespace,
		ValuesFile:  rendercontract.ValuesFile,
		PackageRef:  packageRef,
	}.Argv()

	backoff := int32(0)
	deadline := int64(rel.EffectiveTimeout().Seconds())
	ttl := jobTTLSeconds
	no, yes := false, true
	uid := renderUser

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:            jobName(rel.Name, attempt),
			Namespace:       rel.Namespace,
			Labels:          labels,
			Annotations:     map[string]string{AnnotationGeneration: strconv.FormatInt(rel.Generation, 10)},
			OwnerReferences: []metav1.OwnerReference{ownerRef(rel)},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			ActiveDeadlineSeconds:   &deadline,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: podLabels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: &no,
					EnableServiceLinks:           &no,
					ImagePullSecrets:             pullSecrets,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   &yes,
						RunAsUser:      &uid,
						RunAsGroup:     &uid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:            "render",
						Image:           image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Args:            args,
						SecurityContext: &corev1.SecurityContext{
							ReadOnlyRootFilesystem:   &yes,
							AllowPrivilegeEscalation: &no,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("100m"),
								corev1.ResourceMemory: resource.MustParse("128Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:              resource.MustParse("1"),
								corev1.ResourceMemory:           resource.MustParse("512Mi"),
								corev1.ResourceEphemeralStorage: resource.MustParse("16Mi"),
							},
						},
						VolumeMounts: []corev1.VolumeMount{{
							Name:      valuesVolume,
							MountPath: rendercontract.ValuesMountDir,
							ReadOnly:  true,
						}},
					}},
					Volumes: []corev1.Volume{{
						Name: valuesVolume,
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: cmName},
							},
						},
					}},
				},
			},
		},
	}
}

// isolationPolicy denies all ingress and egress traffic of render pods.
func isolationPolicy(namespace string) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      NetworkPolicyName,
			Namespace: namespace,
			Labels:    map[string]string{labelManagedBy: managedBy},
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{LabelRender: "true"}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
		},
	}
}

// packageRefOf returns the --package-ref argument of a render Job, "" when
// it has none.
func packageRefOf(job *batchv1.Job) string {
	if len(job.Spec.Template.Spec.Containers) == 0 {
		return ""
	}
	args := job.Spec.Template.Spec.Containers[0].Args
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--package-ref" {
			return args[i+1]
		}
	}
	return ""
}
