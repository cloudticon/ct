package controller

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	"github.com/cloudticon/ct/pkg/rendercontract"
)

// ScopeFunc tells whether a kind is namespaced (the discovery API in the
// controller, a table in tests).
type ScopeFunc func(gvk schema.GroupVersionKind) (namespaced bool, err error)

// PolicyError lists every way the render output violates the policy, sorted.
type PolicyError struct {
	Violations []string
}

func (e *PolicyError) Error() string { return strings.Join(e.Violations, "; ") }

// checkPolicy rejects output that would leave the CtRelease's namespace or
// carry Secret data. kustomization.yaml is skipped. Violations come back as
// *PolicyError; a ScopeFunc error other than "no match" is returned wrapped
// (not a *PolicyError) because it is transient.
func checkPolicy(files []rendercontract.File, namespace string, scope ScopeFunc) error {
	var violations []string
	for _, f := range files {
		if path.Base(f.Name) == "kustomization.yaml" {
			continue
		}
		v, err := checkFile(f, namespace, scope)
		if err != nil {
			return err
		}
		violations = append(violations, v...)
	}
	if len(violations) == 0 {
		return nil
	}
	sort.Strings(violations)
	return &PolicyError{Violations: violations}
}

func checkFile(f rendercontract.File, namespace string, scope ScopeFunc) ([]string, error) {
	var obj map[string]any
	if err := yaml.Unmarshal([]byte(f.Content), &obj); err != nil {
		return []string{fmt.Sprintf("%s: not valid YAML: %v", f.Name, err)}, nil
	}
	u := unstructured.Unstructured{Object: obj}
	if u.GetAPIVersion() == "" || u.GetKind() == "" {
		return []string{fmt.Sprintf("%s: missing apiVersion or kind", f.Name)}, nil
	}
	id := u.GetKind() + "/" + u.GetName()
	gvk := u.GroupVersionKind()
	var out []string

	if ns := u.GetNamespace(); ns != "" && ns != namespace {
		out = append(out, fmt.Sprintf("%s: namespace %q is not %q", id, ns, namespace))
	}
	namespaced, err := scope(gvk)
	switch {
	case err != nil && meta.IsNoMatchError(err):
		out = append(out, fmt.Sprintf("%s: unknown kind %s: %v", id, gvk.String(), err))
	case err != nil:
		// Not a verdict about the output (discovery failed): let the caller retry.
		return nil, fmt.Errorf("resolve scope of %s %s: %w", gvk.String(), id, err)
	case !namespaced:
		out = append(out, fmt.Sprintf("%s: cluster-scoped objects are not allowed", id))
	}
	if gvk.Group == "" && gvk.Kind == "Secret" {
		if nonEmpty(obj["data"]) || nonEmpty(obj["stringData"]) {
			out = append(out, fmt.Sprintf("%s: Secret with data is not allowed", id))
		}
	}
	return out, nil
}

func nonEmpty(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}
