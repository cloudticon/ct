package manifests

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// installOrder is the order of the files in the release manifest.
var installOrder = []string{"crd", "namespace", "rbac", "service", "networkpolicy", "deployment"}

func readDocs(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	var docs []string
	for _, d := range bytes.Split(data, []byte("\n---")) {
		if len(bytes.TrimSpace(d)) > 0 {
			docs = append(docs, string(d))
		}
	}
	return docs
}

func decode(t *testing.T, file, kind string, into any) {
	t.Helper()
	for _, d := range readDocs(t, file) {
		var tm struct{ Kind string }
		if err := yaml.Unmarshal([]byte(d), &tm); err != nil {
			t.Fatal(err)
		}
		if tm.Kind == kind {
			if err := yaml.UnmarshalStrict([]byte(d), into); err != nil {
				t.Fatalf("%s %s: %v", file, kind, err)
			}
			return
		}
	}
	t.Fatalf("%s.yaml has no %s", file, kind)
}

func TestManifestsParse(t *testing.T) {
	for _, f := range installOrder {
		for _, d := range readDocs(t, f) {
			var obj map[string]any
			if err := yaml.Unmarshal([]byte(d), &obj); err != nil {
				t.Fatalf("%s.yaml: %v", f, err)
			}
			if obj["apiVersion"] == nil || obj["kind"] == nil {
				t.Fatalf("%s.yaml: document without apiVersion/kind", f)
			}
		}
	}
	data, err := os.ReadFile("kustomization.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var k struct{ Resources []string }
	if err := yaml.Unmarshal(data, &k); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, f := range installOrder {
		want = append(want, f+".yaml")
	}
	if !reflect.DeepEqual(k.Resources, want) {
		t.Fatalf("kustomization resources = %v, want %v", k.Resources, want)
	}
}

func ruleSet(rules []rbacv1.PolicyRule) []string {
	var out []string
	for _, r := range rules {
		verbs := append([]string(nil), r.Verbs...)
		sort.Strings(verbs)
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				out = append(out, fmt.Sprintf("%s/%s: %s", g, res, strings.Join(verbs, ",")))
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestManifestsRBAC(t *testing.T) {
	var cr rbacv1.ClusterRole
	decode(t, "rbac", "ClusterRole", &cr)
	got := ruleSet(cr.Rules)
	want := []string{
		"/configmaps: create,delete,get,update",
		"/events: create,patch",
		"/pods: get,list,watch",
		"/pods/log: get",
		"batch/jobs: create,delete,get,list,watch",
		"ct.cloudticon.com/ctreleases: get,list,update,watch",
		"ct.cloudticon.com/ctreleases/status: get,update",
		"kustomize.toolkit.fluxcd.io/kustomizations: get,list,watch",
		"networking.k8s.io/networkpolicies: create,get,list,update",
		"source.toolkit.fluxcd.io/externalartifacts: create,get,list,update,watch",
		"source.toolkit.fluxcd.io/externalartifacts/status: get,update",
	}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ClusterRole rules:\n got %s\nwant %s", strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
	for _, r := range cr.Rules {
		for _, res := range r.Resources {
			if strings.Contains(res, "secrets") || res == "*" {
				t.Fatalf("rule grants %q", res)
			}
		}
		for _, v := range r.Verbs {
			if v == "*" {
				t.Fatalf("rule uses a wildcard verb: %+v", r)
			}
		}
	}

	// ConfigMaps and NetworkPolicies are read live: no watch, and no list of
	// ConfigMaps (NetworkPolicies are listed live for the isolation check).
	for _, r := range cr.Rules {
		for _, res := range r.Resources {
			if res == "configmaps" || res == "networkpolicies" {
				for _, v := range r.Verbs {
					if v == "watch" || (v == "list" && res == "configmaps") {
						t.Fatalf("%s must not have %s", res, v)
					}
				}
			}
		}
	}

	var role rbacv1.Role
	decode(t, "rbac", "Role", &role)
	if role.Namespace != "ct-system" {
		t.Fatalf("leader election Role namespace = %q", role.Namespace)
	}
	if got, want := ruleSet(role.Rules), []string{"coordination.k8s.io/leases: create,get,update"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("leader election rules = %v, want %v", got, want)
	}
}

func TestManifestsSecurity(t *testing.T) {
	var d appsv1.Deployment
	decode(t, "deployment", "Deployment", &d)
	if d.Namespace != "ct-system" || *d.Spec.Replicas != 1 {
		t.Fatalf("namespace %q replicas %d", d.Namespace, *d.Spec.Replicas)
	}
	ps := d.Spec.Template.Spec
	if ps.SecurityContext == nil || ps.SecurityContext.RunAsNonRoot == nil || !*ps.SecurityContext.RunAsNonRoot ||
		*ps.SecurityContext.RunAsUser != 65532 || *ps.SecurityContext.RunAsGroup != 65532 ||
		ps.SecurityContext.SeccompProfile == nil || ps.SecurityContext.SeccompProfile.Type != "RuntimeDefault" {
		t.Fatalf("pod security context = %+v", ps.SecurityContext)
	}
	if len(ps.Containers) != 1 {
		t.Fatalf("%d containers", len(ps.Containers))
	}
	sc := ps.Containers[0].SecurityContext
	if sc == nil || sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem ||
		sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation ||
		sc.Capabilities == nil || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
		t.Fatalf("container security context = %+v", sc)
	}
	if !strings.HasPrefix(ps.Containers[0].Image, "ghcr.io/cloudticon/ct-controller:") {
		t.Fatalf("image = %q", ps.Containers[0].Image)
	}
	var data bool
	for _, v := range ps.Volumes {
		if v.Name == "data" && v.EmptyDir != nil {
			data = true
		}
	}
	if !data {
		t.Fatal("no emptyDir volume data")
	}
	if ps.Containers[0].VolumeMounts[0].MountPath != "/data" {
		t.Fatalf("mounts = %+v", ps.Containers[0].VolumeMounts)
	}
}

func TestManifestsNetworkPolicy(t *testing.T) {
	var np networkingv1.NetworkPolicy
	decode(t, "networkpolicy", "NetworkPolicy", &np)
	if np.Namespace != "ct-system" || len(np.Spec.Ingress) != 1 {
		t.Fatalf("policy = %+v", np.Spec)
	}
	in := np.Spec.Ingress[0]
	if len(in.From) != 1 || in.From[0].NamespaceSelector == nil ||
		in.From[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "flux-system" ||
		in.From[0].PodSelector != nil {
		t.Fatalf("ingress from = %+v", in.From)
	}
	if len(in.Ports) != 1 || in.Ports[0].Port.IntValue() != 9090 {
		t.Fatalf("ingress ports = %+v", in.Ports)
	}
	var d appsv1.Deployment
	decode(t, "deployment", "Deployment", &d)
	for k, v := range np.Spec.PodSelector.MatchLabels {
		if d.Spec.Template.Labels[k] != v {
			t.Fatalf("policy selector %s=%s does not match the Deployment pods", k, v)
		}
	}
}
