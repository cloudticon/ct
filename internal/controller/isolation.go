package controller

import (
	"context"
	"fmt"
	"sort"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/cloudticon/ct/api/v1alpha1"
)

// isolationBreaches lists the NetworkPolicies in rel's namespace, other than
// the isolation policy, that select rel's render pods and allow them any
// traffic. NetworkPolicies are additive, so any such policy opens the render
// pods. The list is read live (NetworkPolicies are not cached) and sorted.
func (r *Reconciler) isolationBreaches(ctx context.Context, rel *v1alpha1.CtRelease) ([]string, error) {
	var list networkingv1.NetworkPolicyList
	if err := r.Client.List(ctx, &list, client.InNamespace(rel.Namespace)); err != nil {
		return nil, fmt.Errorf("list NetworkPolicies: %w", err)
	}
	pod := labels.Set(renderPodLabels(rel))
	var out []string
	for i := range list.Items {
		np := &list.Items[i]
		if np.Name == NetworkPolicyName {
			continue
		}
		sel, err := metav1.LabelSelectorAsSelector(&np.Spec.PodSelector)
		if err != nil || !sel.Matches(pod) {
			continue
		}
		var allows []string
		if allowsIngress(np) {
			allows = append(allows, "ingress")
		}
		if allowsEgress(np) {
			allows = append(allows, "egress")
		}
		switch len(allows) {
		case 1:
			out = append(out, fmt.Sprintf("NetworkPolicy %s allows %s", np.Name, allows[0]))
		case 2:
			out = append(out, fmt.Sprintf("NetworkPolicy %s allows ingress and egress", np.Name))
		}
	}
	sort.Strings(out)
	return out, nil
}

// policyTypes are the effective policy types: without spec.policyTypes,
// Ingress always and Egress when the policy has egress rules.
func policyTypes(np *networkingv1.NetworkPolicy) (ingress, egress bool) {
	if len(np.Spec.PolicyTypes) == 0 {
		return true, len(np.Spec.Egress) > 0
	}
	for _, t := range np.Spec.PolicyTypes {
		switch t {
		case networkingv1.PolicyTypeIngress:
			ingress = true
		case networkingv1.PolicyTypeEgress:
			egress = true
		}
	}
	return ingress, egress
}

func allowsIngress(np *networkingv1.NetworkPolicy) bool {
	in, _ := policyTypes(np)
	return in && len(np.Spec.Ingress) > 0
}

func allowsEgress(np *networkingv1.NetworkPolicy) bool {
	_, eg := policyTypes(np)
	return eg && len(np.Spec.Egress) > 0
}

// isolationMessage explains IsolationBroken.
func isolationMessage(breaches []string) string {
	return "render pods would not be isolated: " + joinCapped(breaches, "; ", maxMessageBytes-100) +
		"; exclude the label " + LabelRender + " from its podSelector"
}
