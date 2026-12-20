package gen

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readKube(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "kube", name))
	require.NoError(t, err)
	return data
}

// kubeModule renders the module of one group-version of a trimmed fixture
// and compares it with its golden file.
func kubeModule(t *testing.T, file, group, version, golden string) (string, []Kind) {
	t.Helper()
	data := readKube(t, file)
	kinds, resolve, err := KubeKinds(data, group, version)
	require.NoError(t, err)
	got := Module(kinds, KubeHeader("v1.37.4", file, data), "", resolve)
	path := filepath.Join("testdata", "kube", "golden", golden)
	if *update {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, got, 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "missing golden file; run go test ./pkg/gen -update")
	assert.Equal(t, string(want), string(got), path)
	return string(got), kinds
}

func kindNames(kinds []Kind) []string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = k.Kind
	}
	return names
}

func TestKubeKinds_AppsV1(t *testing.T) {
	out, kinds := kubeModule(t, "apis__apps__v1_openapi.json", "apps", "v1", "apps/v1.ts")
	assert.Equal(t, []string{"Deployment"}, kindNames(kinds))
	assert.Equal(t, "Namespaced", kinds[0].Scope)
	assert.Contains(t, out, `export const deployment = /* @__PURE__ */ resource("apps/v1", "Deployment", {`)
	assert.Contains(t, out, `scope: "Namespaced"`)
	// selector is required in DeploymentSpec, so it is not optional
	assert.Contains(t, out, "\n    selector: z.object({")
	assert.Contains(t, out, "\n    }),\n    strategy: z.object({")
	// template is expanded through $ref (PodTemplateSpec -> PodSpec)
	assert.Contains(t, out, "template: z.object({")
	assert.Contains(t, out, "containers: z.array(")
	// IntOrString components are int-or-string
	assert.Contains(t, out, "maxSurge: z.intOrString().optional()")
	assert.Contains(t, out, "port: z.intOrString(),") // probe ports
	// Quantity is oneOf string|number
	assert.Contains(t, out, "limits: z.record(z.intOrString()).optional()")
	assert.Contains(t, out, "divisor: z.intOrString().optional()")
	assert.NotContains(t, out, ".default(")
	// the kind's own metadata is dropped; the pod template keeps its own
	assert.NotContains(t, out, "\n  metadata:")
	assert.Contains(t, out, "\n      metadata: z.object({")
}

func TestKubeKinds_CoreV1(t *testing.T) {
	out, kinds := kubeModule(t, "api__v1_openapi.json", "", "v1", "core/v1.ts")
	assert.Equal(t, []string{"ConfigMap", "Namespace"}, kindNames(kinds))
	assert.Contains(t, out, `export const configMap = /* @__PURE__ */ resource("v1", "ConfigMap", {`)
	assert.Contains(t, out, `export const namespace = /* @__PURE__ */ resource("v1", "Namespace", {`)
	assert.NotContains(t, out, "Binding")

	cm := kinds[0]
	assert.Equal(t, "Namespaced", cm.Scope)
	assert.Nil(t, cm.Spec)
	require.NotNil(t, cm.TopLevel)
	assert.ElementsMatch(t, []string{"binaryData", "data", "immutable"}, keys(cm.TopLevel.Properties))

	ns := kinds[1]
	assert.Equal(t, "Cluster", ns.Scope)
	assert.NotNil(t, ns.Spec)
	assert.NotNil(t, ns.Status)

	cmBlock := out[strings.Index(out, "export const configMap"):strings.Index(out, "export const namespace")]
	assert.Contains(t, cmBlock, "topLevel:")
	assert.NotContains(t, cmBlock, "spec:")
	assert.Contains(t, out[strings.Index(out, "export const namespace"):], `scope: "Cluster"`)
}

func TestKubeKinds_WrongGroupVersion(t *testing.T) {
	for _, gv := range [][2]string{{"batch", "v1"}, {"apps", "v1beta1"}, {"", "v1"}} {
		kinds, _, err := KubeKinds(readKube(t, "apis__apps__v1_openapi.json"), gv[0], gv[1])
		require.NoError(t, err)
		assert.Empty(t, kinds, gv)
	}
	kinds, _, err := KubeKinds(readKube(t, "api__v1_openapi.json"), "apps", "v1")
	require.NoError(t, err)
	assert.Empty(t, kinds)
}

func TestKubeKinds_Resolver(t *testing.T) {
	_, resolve, err := KubeKinds(readKube(t, "apis__apps__v1_openapi.json"), "apps", "v1")
	require.NoError(t, err)
	s, ok := resolve("#/components/schemas/io.k8s.apimachinery.pkg.util.intstr.IntOrString")
	require.True(t, ok)
	assert.Equal(t, "int-or-string", s.Format)
	_, ok = resolve("#/components/schemas/does.not.Exist")
	assert.False(t, ok)
	_, ok = resolve("#/definitions/io.k8s.api.apps.v1.Deployment")
	assert.False(t, ok)
}

func TestKubeKinds_Deterministic(t *testing.T) {
	data := readKube(t, "apis__apps__v1_openapi.json")
	var first []byte
	for i := 0; i < 5; i++ {
		kinds, resolve, err := KubeKinds(data, "apps", "v1")
		require.NoError(t, err)
		got := Module(kinds, KubeHeader("v1.37.4", "apis__apps__v1_openapi.json", data), "", resolve)
		if first == nil {
			first = got
			continue
		}
		assert.Equal(t, string(first), string(got))
	}
}

func TestKubeKinds_SortedAndErrors(t *testing.T) {
	src := `{"paths":{
		"/apis/x.io/v1/zebras":{"get":{"x-kubernetes-action":"list","x-kubernetes-group-version-kind":{"group":"x.io","version":"v1","kind":"Zebra"}},"parameters":[]},
		"/apis/x.io/v1/namespaces/{namespace}/apples":{"get":{"x-kubernetes-action":"list","x-kubernetes-group-version-kind":{"group":"x.io","version":"v1","kind":"Apple"}}},
		"/apis/x.io/v1/apples":{"get":{"x-kubernetes-action":"list","x-kubernetes-group-version-kind":{"group":"x.io","version":"v1","kind":"Apple"}}}},
		"components":{"schemas":{
		"io.x.v1.Zebra":{"type":"object","x-kubernetes-group-version-kind":[{"group":"x.io","version":"v1","kind":"Zebra"}],"properties":{"spec":{"type":"object"}}},
		"io.x.v1.AppleList":{"type":"object","x-kubernetes-group-version-kind":[{"group":"x.io","version":"v1","kind":"Apple"}]},
		"io.x.v1.Apple":{"type":"object","x-kubernetes-group-version-kind":[{"group":"x.io","version":"v1","kind":"Apple"}],"properties":{"size":{"type":"integer"}}}}}}`
	kinds, _, err := KubeKinds([]byte(src), "x.io", "v1")
	require.NoError(t, err)
	assert.Equal(t, []string{"Apple", "Zebra"}, kindNames(kinds))
	assert.Equal(t, "Namespaced", kinds[0].Scope)
	assert.Equal(t, "Cluster", kinds[1].Scope)
	require.NotNil(t, kinds[0].TopLevel)
	assert.Contains(t, kinds[0].TopLevel.Properties, "size")

	_, _, err = KubeKinds([]byte("not json"), "x.io", "v1")
	assert.Error(t, err)

	// a list operation whose kind has no schema is an error naming the kind
	missing := `{"paths":{"/apis/x.io/v1/pears":{"get":{"x-kubernetes-action":"list","x-kubernetes-group-version-kind":{"group":"x.io","version":"v1","kind":"Pear"}}}},"components":{"schemas":{}}}`
	_, _, err = KubeKinds([]byte(missing), "x.io", "v1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Pear")
}

func TestKubeHeader(t *testing.T) {
	sum := sha256.Sum256([]byte("x"))
	assert.Equal(t,
		"// Generated by ct gen kube v1.37.4 from kubernetes api/openapi-spec/v3/apis__apps__v1_openapi.json (sha256:"+hex.EncodeToString(sum[:])+"). Do not edit.",
		KubeHeader("v1.37.4", "apis__apps__v1_openapi.json", []byte("x")))
}
