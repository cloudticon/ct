package controller

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/cloudticon/ct/pkg/rendercontract"
)

// ScopeFunc tells whether a kind is namespaced (the discovery API in the
// controller, a table in tests).
type ScopeFunc func(gvk schema.GroupVersionKind) (namespaced bool, err error)

// PolicyError lists every way the render output violates the policy, sorted.
type PolicyError struct {
	Violations []string
}

// Error lists the violations, capped at maxMessageBytes: the output is
// untrusted and the message goes to the CtRelease status.
func (e *PolicyError) Error() string { return joinCapped(e.Violations, "; ", maxMessageBytes) }

// artifactFileName is the shape of a file name the controller publishes: one
// path segment, no leading dot, ending in .yaml. The underscore is allowed
// because ct render writes it for characters a Kubernetes name may hold but
// a file name should not (system:auth -> system_auth).
var artifactFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.yaml$`)

// kustomizationFile tells whether name is a kustomization file of the
// payload. The controller never publishes one: it writes its own.
func kustomizationFile(name string) bool {
	switch name {
	case "kustomization.yaml", "kustomization.yml", "Kustomization":
		return true
	}
	return false
}

// artifactFiles returns the files to publish: the payload's object files
// without any kustomization file of the payload, plus the controller's own
// kustomization.yaml that lists exactly those files. Sorted by name.
func artifactFiles(files []rendercontract.File) []rendercontract.File {
	var out []rendercontract.File
	var names []string
	for _, f := range files {
		if kustomizationFile(f.Name) {
			continue
		}
		out = append(out, f)
		names = append(names, f.Name)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n")
	if len(names) == 0 {
		b.WriteString("resources: []\n")
	} else {
		b.WriteString("resources:\n")
		for _, n := range names {
			b.WriteString("  - " + n + "\n")
		}
	}
	out = append(out, rendercontract.File{Name: "kustomization.yaml", Content: b.String()})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// checkPolicy rejects output that would leave the CtRelease's namespace or
// carry Secret data, a file that does not hold exactly one object, and a
// file name that is not a single safe segment ending in .yaml or that
// appears twice. Kustomization
// files of the payload are not checked: they are never published (see
// artifactFiles). Violations come back as *PolicyError; a ScopeFunc error
// other than "no match" is returned wrapped (not a *PolicyError) because it
// is transient.
func checkPolicy(files []rendercontract.File, namespace string, scope ScopeFunc) error {
	var violations []string
	seen := map[string]bool{}
	for _, f := range files {
		if kustomizationFile(f.Name) {
			continue
		}
		if !artifactFileName.MatchString(f.Name) {
			violations = append(violations, fmt.Sprintf("%q: invalid file name (want one path segment matching %s)", truncate(f.Name, maxFieldBytes), artifactFileName))
			continue
		}
		if seen[f.Name] {
			violations = append(violations, fmt.Sprintf("%q: duplicate file name", f.Name))
			continue
		}
		seen[f.Name] = true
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

// checkFile checks every document of one file; a file must hold exactly
// one object.
func checkFile(f rendercontract.File, namespace string, scope ScopeFunc) ([]string, error) {
	dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(f.Content), 4096)
	var out []string
	objects := 0
	for {
		var obj map[string]any
		err := dec.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return append(out, fmt.Sprintf("%s: not valid YAML: %v", f.Name, err)), nil
		}
		if obj == nil {
			continue // an empty document
		}
		objects++
		v, err := checkObject(f.Name, obj, namespace, scope)
		if err != nil {
			return nil, err
		}
		out = append(out, v...)
	}
	if objects != 1 {
		out = append(out, fmt.Sprintf("%s: holds %d objects, want exactly one", f.Name, objects))
	}
	return out, nil
}

func checkObject(file string, obj map[string]any, namespace string, scope ScopeFunc) ([]string, error) {
	u := unstructured.Unstructured{Object: obj}
	if u.GetAPIVersion() == "" || u.GetKind() == "" {
		return []string{fmt.Sprintf("%s: missing apiVersion or kind", file)}, nil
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
