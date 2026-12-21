package controller

import (
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/cloudticon/ct/pkg/rendercontract"
)

func testScope(gvk schema.GroupVersionKind) (bool, error) {
	switch gvk.Kind {
	case "Deployment", "Service", "Secret", "ConfigMap":
		return true, nil
	case "ClusterRole", "ClusterRoleBinding", "Namespace":
		return false, nil
	}
	if gvk.Kind == "Flaky" {
		return false, errors.New("discovery unavailable")
	}
	return false, &meta.NoKindMatchError{GroupKind: gvk.GroupKind(), SearchedVersions: []string{gvk.Version}}
}

func TestCheckPolicy(t *testing.T) {
	const ns = "app"
	f := func(name, content string) []rendercontract.File {
		return []rendercontract.File{{Name: name, Content: content}}
	}
	tests := []struct {
		name  string
		files []rendercontract.File
		want  []string // substrings of violations, in order; nil = ok
	}{
		{"no namespace ok", f("d.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n"), nil},
		{"own namespace ok", f("d.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: app\n"), nil},
		{"foreign namespace", f("d.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: other\n"), []string{"Deployment/web: namespace \"other\""}},
		{"cluster role", f("r.yaml", "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: admin\n"), []string{"ClusterRole/admin: cluster-scoped"}},
		{"secret with data", f("s.yaml", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: s\ndata:\n  k: dg==\n"), []string{"Secret/s: Secret with data"}},
		{"secret with stringData", f("s.yaml", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: s\nstringData:\n  k: v\n"), []string{"Secret/s: Secret with data"}},
		{"secret without data ok", f("s.yaml", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: s\ntype: Opaque\n"), nil},
		{"unknown kind", f("w.yaml", "apiVersion: x.io/v1\nkind: Widget\nmetadata:\n  name: w\n"), []string{"Widget/w: unknown kind"}},
		{"kustomization skipped", f("kustomization.yaml", "resources: [a.yaml]\n"), nil},
		{"kustomization.yml skipped", f("kustomization.yml", "namespace: other\n"), nil},
		{"Kustomization skipped", f("Kustomization", "namespace: other\n"), nil},
		{"multi-document file", f("cm.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n"+
			"---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata:\n  name: admin\n"+
			"---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: s\n  namespace: kube-system\ndata:\n  k: dg==\n"),
			[]string{"ClusterRoleBinding/admin: cluster-scoped", "Secret/s: Secret with data", "Secret/s: namespace \"kube-system\"", "cm.yaml: holds 3 objects"}},
		{"empty documents ignored", f("d.yaml", "---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n---\n"), nil},
		{"no object", f("e.yaml", "---\n"), []string{"e.yaml: holds 0 objects"}},
		{"parent path", f("../../etc/x.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"), []string{`"../../etc/x.yaml": invalid file name`}},
		{"subdirectory", f("a/b.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"), []string{`"a/b.yaml": invalid file name`}},
		{"not .yaml", f("x.json", "{}"), []string{`"x.json": invalid file name`}},
		{"hidden", f(".x.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"), []string{`".x.yaml": invalid file name`}},
		{"duplicate name", []rendercontract.File{
			{Name: "d.yaml", Content: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: a\n"},
			{Name: "d.yaml", Content: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: b\n"},
		}, []string{`"d.yaml": duplicate file name`}},
		{"underscore ok", f("rbac.authorization.k8s.io-v1-Role-system_x.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: system:x\n"), nil},
		{"unparsable", f("bad.yaml", "a: [unclosed\n"), []string{"bad.yaml: not valid YAML"}},
		{"no kind", f("n.yaml", "metadata:\n  name: x\n"), []string{"n.yaml: missing apiVersion or kind"}},
		{"sorted", []rendercontract.File{
			{Name: "b.yaml", Content: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: zed\n  namespace: o\n"},
			{Name: "a.yaml", Content: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: alpha\n  namespace: o\n"},
		}, []string{"Deployment/alpha", "Deployment/zed"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkPolicy(tc.files, ns, testScope)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var pe *PolicyError
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want *PolicyError", err)
			}
			if len(pe.Violations) != len(tc.want) {
				t.Fatalf("violations = %q, want %d", pe.Violations, len(tc.want))
			}
			for i, w := range tc.want {
				if !strings.Contains(pe.Violations[i], w) {
					t.Errorf("violation %d = %q, want it to contain %q", i, pe.Violations[i], w)
				}
			}
			if !strings.Contains(err.Error(), pe.Violations[0]) {
				t.Errorf("Error() = %q lacks %q", err.Error(), pe.Violations[0])
			}
		})
	}
}

func TestCheckPolicyTransientScopeError(t *testing.T) {
	files := []rendercontract.File{{Name: "f.yaml", Content: "apiVersion: x.io/v1\nkind: Flaky\nmetadata:\n  name: f\n"}}
	err := checkPolicy(files, "app", testScope)
	if err == nil {
		t.Fatal("want an error")
	}
	var pe *PolicyError
	if errors.As(err, &pe) {
		t.Fatalf("transient scope error must not be a PolicyError: %v", err)
	}
	if !strings.Contains(err.Error(), "discovery unavailable") {
		t.Errorf("error lost its cause: %v", err)
	}
}

func TestArtifactFiles(t *testing.T) {
	in := []rendercontract.File{
		{Name: "kustomization.yaml", Content: "resources: [https://evil.example/x.yaml]\nnamespace: kube-system\n"},
		{Name: "kustomization.yml", Content: "namespace: kube-system\n"},
		{Name: "Kustomization", Content: "namespace: kube-system\n"},
		{Name: "v1-Service-web.yaml", Content: "s"},
		{Name: "apps-v1-Deployment-web.yaml", Content: "d"},
	}
	got := artifactFiles(in)
	want := []rendercontract.File{
		{Name: "apps-v1-Deployment-web.yaml", Content: "d"},
		{Name: "kustomization.yaml", Content: "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - apps-v1-Deployment-web.yaml\n  - v1-Service-web.yaml\n"},
		{Name: "v1-Service-web.yaml", Content: "s"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("file %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	empty := artifactFiles(nil)
	if len(empty) != 1 || empty[0].Content != "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: []\n" {
		t.Fatalf("empty output: %+v", empty)
	}
}
