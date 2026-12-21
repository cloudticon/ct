package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/cloudticon/ct/api/v1alpha1"
)

// kustomizationSource returns the CtRelease a Kustomization applies: the
// ExternalArtifact named in spec.sourceRef (its namespace defaults to the
// Kustomization's), which has the CtRelease's name and namespace.
func kustomizationSource(u *unstructured.Unstructured) (types.NamespacedName, bool) {
	kind, _, _ := unstructured.NestedString(u.Object, "spec", "sourceRef", "kind")
	name, _, _ := unstructured.NestedString(u.Object, "spec", "sourceRef", "name")
	if kind != ExternalArtifactGVK.Kind || name == "" {
		return types.NamespacedName{}, false
	}
	ns, _, _ := unstructured.NestedString(u.Object, "spec", "sourceRef", "namespace")
	if ns == "" {
		ns = u.GetNamespace()
	}
	return types.NamespacedName{Namespace: ns, Name: name}, true
}

// kustomizationToRelease maps a Kustomization event to the CtRelease whose
// ExternalArtifact it applies.
func kustomizationToRelease(_ context.Context, obj client.Object) []reconcile.Request {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	key, ok := kustomizationSource(u)
	if !ok {
		return nil
	}
	return []reconcile.Request{{NamespacedName: key}}
}

// kustomizationsFor lists the Kustomizations in rel's namespace that apply
// its ExternalArtifact, sorted by name. Without the Flux CRDs there are none.
func (r *Reconciler) kustomizationsFor(ctx context.Context, rel *v1alpha1.CtRelease) ([]unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(KustomizationGVK.GroupVersion().WithKind(KustomizationGVK.Kind + "List"))
	if err := r.Client.List(ctx, list, client.InNamespace(rel.Namespace)); err != nil {
		if meta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list Kustomizations: %w", err)
	}
	want := client.ObjectKeyFromObject(rel)
	var out []unstructured.Unstructured
	for _, k := range list.Items {
		if key, ok := kustomizationSource(&k); ok && key == want {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetName() < out[j].GetName() })
	return out, nil
}

// updateApplied sets the Applied condition from the Kustomizations that apply
// rel's artifact.
func (r *Reconciler) updateApplied(ctx context.Context, rel *v1alpha1.CtRelease) error {
	ks, err := r.kustomizationsFor(ctx, rel)
	if err != nil {
		return err
	}
	status, reason, message := appliedState(rel, ks)
	r.setCondition(rel, v1alpha1.ConditionApplied, status, reason, message)
	return nil
}

// appliedState is Applied=True when every Kustomization applied the current
// artifact revision, ApplyFailed when one that did not reports Ready=False,
// ApplyPending otherwise and NoKustomization when none applies it.
func appliedState(rel *v1alpha1.CtRelease, ks []unstructured.Unstructured) (metav1.ConditionStatus, string, string) {
	if len(ks) == 0 {
		return metav1.ConditionFalse, v1alpha1.ReasonNoKustomization,
			fmt.Sprintf("no Kustomization in %s references ExternalArtifact %s", rel.Namespace, rel.Name)
	}
	revision := ""
	if rel.Status.Artifact != nil {
		revision = rel.Status.Artifact.Revision
	}
	var applied []string
	failed, pending := "", ""
	for i := range ks {
		k := &ks[i]
		id := k.GetNamespace() + "/" + k.GetName()
		last, _, _ := unstructured.NestedString(k.Object, "status", "lastAppliedRevision")
		if revision != "" && last == revision {
			applied = append(applied, id)
			continue
		}
		if ready, ok := readyCondition(k); ok && ready.Status == metav1.ConditionFalse {
			if failed == "" {
				failed = fmt.Sprintf("Kustomization %s: %s", id, ready.Message)
			}
			continue
		}
		if pending == "" {
			if revision == "" {
				pending = fmt.Sprintf("Kustomization %s is waiting for an artifact", id)
			} else {
				pending = fmt.Sprintf("Kustomization %s has not applied %s yet", id, revision)
			}
		}
	}
	switch {
	case failed != "":
		return metav1.ConditionFalse, v1alpha1.ReasonApplyFailed, failed
	case pending != "":
		return metav1.ConditionFalse, v1alpha1.ReasonApplyPending, pending
	}
	return metav1.ConditionTrue, v1alpha1.ReasonApplied,
		fmt.Sprintf("Kustomization %s applied %s", strings.Join(applied, ", "), revision)
}

func readyCondition(u *unstructured.Unstructured) (metav1.Condition, bool) {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if !ok || m["type"] != "Ready" {
			continue
		}
		status, _ := m["status"].(string)
		message, _ := m["message"].(string)
		return metav1.Condition{Type: "Ready", Status: metav1.ConditionStatus(status), Message: message}, true
	}
	return metav1.Condition{}, false
}

// setReady sets Ready=True when Rendered and Applied are True for the
// current generation; otherwise Ready mirrors the first of them that is not.
func (r *Reconciler) setReady(rel *v1alpha1.CtRelease) {
	rendered := meta.FindStatusCondition(rel.Status.Conditions, v1alpha1.ConditionRendered)
	applied := meta.FindStatusCondition(rel.Status.Conditions, v1alpha1.ConditionApplied)
	if applied != nil && applied.ObservedGeneration != rel.Generation {
		applied = nil
	}
	switch {
	case rendered == nil:
		r.setCondition(rel, v1alpha1.ConditionReady, metav1.ConditionUnknown, v1alpha1.ReasonProgressing, "waiting for the first render")
	case rendered.ObservedGeneration != rel.Generation:
		r.setCondition(rel, v1alpha1.ConditionReady, metav1.ConditionUnknown, v1alpha1.ReasonProgressing,
			fmt.Sprintf("waiting for the render of generation %d", rel.Generation))
	case rendered.Status != metav1.ConditionTrue:
		status := metav1.ConditionFalse
		if rendered.Status == metav1.ConditionUnknown {
			status = metav1.ConditionUnknown
		}
		r.setCondition(rel, v1alpha1.ConditionReady, status, rendered.Reason, rendered.Message)
	case applied == nil || applied.Status != metav1.ConditionTrue:
		reason, message := v1alpha1.ReasonApplyPending, "waiting for Flux to apply the artifact"
		if applied != nil {
			reason, message = applied.Reason, applied.Message
		}
		r.setCondition(rel, v1alpha1.ConditionReady, metav1.ConditionFalse, reason, message)
	default:
		r.setCondition(rel, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonApplied, "rendered and applied "+rel.Status.Artifact.Revision)
	}
}
