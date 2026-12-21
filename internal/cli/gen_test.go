package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	genCRDFixtures  = "../../pkg/gen/testdata/crd"
	genKubeFixtures = "../../pkg/gen/testdata/kube"
	certManagerCRD  = "certificates.cert-manager.io.yaml"
)

// runGen runs `ct gen <args>` and returns its error.
func runGen(t *testing.T, args ...string) error {
	t.Helper()
	cmd := newGenCmd()
	cmd.SetArgs(args)
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	return cmd.Execute()
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

// listFiles returns the files under dir, relative and sorted.
func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	sort.Strings(files)
	return files
}

// useTLSServer serves files over https for the duration of the test, makes
// gen's HTTP client trust it and returns its URL.
func useTLSServer(t *testing.T, files map[string][]byte) string {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	orig := genHTTPClient
	genHTTPClient = srv.Client()
	t.Cleanup(func() { genHTTPClient = orig })
	return srv.URL
}

func useKubeServer(t *testing.T, version string) {
	t.Helper()
	prefix := "/kubernetes/kubernetes/" + version + "/api/openapi-spec/v3/"
	url := useTLSServer(t, map[string][]byte{
		prefix + "api__v1_openapi.json":        readFixture(t, filepath.Join(genKubeFixtures, "api__v1_openapi.json")),
		prefix + "apis__apps__v1_openapi.json": readFixture(t, filepath.Join(genKubeFixtures, "apis__apps__v1_openapi.json")),
	})
	orig := kubeSourceBase
	kubeSourceBase = url + "/kubernetes/kubernetes"
	t.Cleanup(func() { kubeSourceBase = orig })
}

func TestGenCRD_WritesGroupFiles(t *testing.T) {
	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "crd", filepath.Join(genCRDFixtures, certManagerCRD), "-o", out))

	assert.Equal(t, []string{"cert-manager-io/v1.ts"}, listFiles(t, out))
	want := readFixture(t, filepath.Join(genCRDFixtures, "golden", "certificates.cert-manager.io", "cert-manager-io", "v1.ts"))
	got := readFixture(t, filepath.Join(out, "cert-manager-io", "v1.ts"))
	assert.Equal(t, string(want), string(got))

	// a second run gives the same bytes
	require.NoError(t, runGen(t, "crd", filepath.Join(genCRDFixtures, certManagerCRD), "-o", out))
	assert.Equal(t, string(want), string(readFixture(t, filepath.Join(out, "cert-manager-io", "v1.ts"))))
}

func TestGenCRD_DefaultOutput(t *testing.T) {
	src, err := filepath.Abs(filepath.Join(genCRDFixtures, certManagerCRD))
	require.NoError(t, err)
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, runGen(t, "crd", src))
	got := string(readFixture(t, filepath.Join(dir, "resources", "cert-manager-io", "v1.ts")))
	assert.Contains(t, got, `import { resource, z } from "../../";`)
}

func TestGenCRD_Import(t *testing.T) {
	out := filepath.Join(t.TempDir(), "res")
	require.NoError(t, runGen(t, "crd", filepath.Join(genCRDFixtures, "sample-crd.yaml"), "-o", out, "--import", "github.com/cloudticon/k8s@v1.37.0"))
	files := listFiles(t, out)
	require.Len(t, files, 1)
	got := string(readFixture(t, filepath.Join(out, files[0])))
	assert.Contains(t, got, `import { resource, z } from "github.com/cloudticon/k8s@v1.37.0";`)
}

func TestGenCRD_Directory(t *testing.T) {
	src := filepath.Join(t.TempDir(), "crds")
	nested := filepath.Join(src, "nested")
	require.NoError(t, os.MkdirAll(nested, 0o755))
	cert := readFixture(t, filepath.Join(genCRDFixtures, certManagerCRD))
	require.NoError(t, os.WriteFile(filepath.Join(nested, certManagerCRD), cert, 0o644))
	sample := readFixture(t, filepath.Join(genCRDFixtures, "status-crd.yaml"))
	require.NoError(t, os.WriteFile(filepath.Join(src, "status-crd.yml"), sample, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "README.md"), []byte("not yaml"), 0o644))

	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "crd", src, "-o", out))

	files := listFiles(t, out)
	assert.Contains(t, files, "cert-manager-io/v1.ts")
	assert.Len(t, files, 2)
	// files in a directory are named by their path under it
	want := strings.SplitN(string(readFixture(t, filepath.Join(genCRDFixtures, "golden", "certificates.cert-manager.io", "cert-manager-io", "v1.ts"))), "\n", 2)
	got := strings.SplitN(string(readFixture(t, filepath.Join(out, "cert-manager-io", "v1.ts"))), "\n", 2)
	assert.Equal(t, strings.Replace(want[0], "from certificates", "from crds/nested/certificates", 1), got[0])
	assert.Equal(t, want[1], got[1])
	for _, f := range files {
		if f != "cert-manager-io/v1.ts" {
			assert.Contains(t, string(readFixture(t, filepath.Join(out, f))), "// Generated by ct gen crd from crds/status-crd.yml (sha256:")
		}
	}
}

func TestGenCRD_SharedGroupVersionListsSources(t *testing.T) {
	src := t.TempDir()
	one := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
spec:
  group: x.io
  names: {kind: Apple}
  scope: Namespaced
  versions:
    - name: v1
      served: true
      schema: {openAPIV3Schema: {type: object, properties: {spec: {type: object, properties: {size: {type: integer}}}}}}
`
	two := strings.ReplaceAll(one, "Apple", "Banana")
	src = filepath.Join(src, "crds")
	require.NoError(t, os.MkdirAll(src, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "b.yaml"), []byte(two), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "a.yaml"), []byte(one), 0o644))

	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "crd", src, "-o", out))
	got := string(readFixture(t, filepath.Join(out, "x-io", "v1.ts")))
	first := strings.SplitN(got, "\n", 2)[0]
	assert.Regexp(t, `^// Generated by ct gen crd from crds/a\.yaml \(sha256:[0-9a-f]{64}\), crds/b\.yaml \(sha256:[0-9a-f]{64}\)\. Do not edit\.$`, first)
	assert.Contains(t, got, "export const apple =")
	assert.Contains(t, got, "export const banana =")
}

func TestGenCRD_DuplicateKind(t *testing.T) {
	src := t.TempDir()
	cert := readFixture(t, filepath.Join(genCRDFixtures, certManagerCRD))
	require.NoError(t, os.WriteFile(filepath.Join(src, "a.yaml"), cert, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "b.yaml"), cert, 0o644))
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", src, "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Certificate")
	assert.Contains(t, err.Error(), "a.yaml")
	assert.Contains(t, err.Error(), "b.yaml")
	assert.Empty(t, listFiles(t, out))
}

func TestGenCRD_FileWithoutCRDNamesFile(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "plain.yaml")
	require.NoError(t, os.WriteFile(bad, []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n"), 0o644))
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", filepath.Join(genCRDFixtures, certManagerCRD), bad, "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plain.yaml")
	assert.Contains(t, err.Error(), "no CustomResourceDefinition")
	assert.Equal(t, ExitCodeError, ExitCode(err))
	assert.Empty(t, listFiles(t, out), "nothing is written when a source fails")
}

func TestGenCRD_MissingPath(t *testing.T) {
	err := runGen(t, "crd", filepath.Join(t.TempDir(), "nope.yaml"), "-o", filepath.Join(t.TempDir(), "resources"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nope.yaml")
}

func TestGenCRD_KeepsOtherFiles(t *testing.T) {
	out := filepath.Join(t.TempDir(), "resources")
	other := filepath.Join(out, "other", "v1.ts")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o755))
	require.NoError(t, os.WriteFile(other, []byte("keep"), 0o644))
	stale := filepath.Join(out, "cert-manager-io", "v1.ts")
	require.NoError(t, os.MkdirAll(filepath.Dir(stale), 0o755))
	require.NoError(t, os.WriteFile(stale, []byte("old"), 0o644))

	require.NoError(t, runGen(t, "crd", filepath.Join(genCRDFixtures, certManagerCRD), "-o", out))
	assert.Equal(t, "keep", string(readFixture(t, other)))
	assert.NotEqual(t, "old", string(readFixture(t, stale)))
}

func TestGenCRD_URL(t *testing.T) {
	cert := readFixture(t, filepath.Join(genCRDFixtures, certManagerCRD))
	url := useTLSServer(t, map[string][]byte{"/crds/certificates.yaml": cert})

	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "crd", url+"/crds/certificates.yaml", "-o", out))
	got := string(readFixture(t, filepath.Join(out, "cert-manager-io", "v1.ts")))
	assert.True(t, strings.HasPrefix(got, "// Generated by ct gen crd from "+url+"/crds/certificates.yaml (sha256:46c9e42428f150e724d13822e59e997d9006479e56656bf1cd832c7eb56a9af2). Do not edit.\n"), got[:200])

	// the rest equals the file-based golden
	want := string(readFixture(t, filepath.Join(genCRDFixtures, "golden", "certificates.cert-manager.io", "cert-manager-io", "v1.ts")))
	assert.Equal(t, strings.SplitN(want, "\n", 2)[1], strings.SplitN(got, "\n", 2)[1])
}

func TestGenCRD_URLNotFound(t *testing.T) {
	url := useTLSServer(t, map[string][]byte{})
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", url+"/missing.yaml", "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), url+"/missing.yaml")
	assert.Contains(t, err.Error(), "404")
	assert.Equal(t, ExitCodeError, ExitCode(err))
}

func TestGen_DownloadTooLarge(t *testing.T) {
	url := useTLSServer(t, map[string][]byte{"/big.yaml": bytes.Repeat([]byte("a"), 101)})
	orig := maxDownloadBytes
	maxDownloadBytes = 100
	t.Cleanup(func() { maxDownloadBytes = orig })
	err := runGen(t, "crd", url+"/big.yaml", "-o", filepath.Join(t.TempDir(), "resources"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), url+"/big.yaml")
	assert.Contains(t, err.Error(), "larger than")
}

func TestGen_HTTPRefused(t *testing.T) {
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", "http://example.com/crd.yaml", "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "https")
	assert.Equal(t, ExitCodeUsage, ExitCode(err))
	assert.Empty(t, listFiles(t, out))
}

func TestGenCRD_RequiresSource(t *testing.T) {
	err := runGen(t, "crd")
	require.Error(t, err)
	assert.Equal(t, ExitCodeUsage, ExitCode(err))
}

func TestGenKube_FromServer(t *testing.T) {
	useKubeServer(t, "v1.37.4")
	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "kube", "v1.37.4", "-o", out, "--group-versions", "v1,apps/v1"))

	assert.Equal(t, []string{"apps/v1.ts", "core/v1.ts"}, listFiles(t, out))
	for _, f := range []string{"apps/v1.ts", "core/v1.ts"} {
		want := readFixture(t, filepath.Join(genKubeFixtures, "golden", f))
		assert.Equal(t, string(want), string(readFixture(t, filepath.Join(out, f))), f)
	}
	assert.True(t, strings.HasPrefix(string(readFixture(t, filepath.Join(out, "apps/v1.ts"))),
		"// Generated by ct gen kube v1.37.4 from kubernetes api/openapi-spec/v3/apis__apps__v1_openapi.json (sha256:"))
}

func TestGenKube_OnlyRequestedGroupVersions(t *testing.T) {
	useKubeServer(t, "v1.37.4")
	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "kube", "v1.37.4", "-o", out, "--group-versions", "apps/v1"))
	assert.Equal(t, []string{"apps/v1.ts"}, listFiles(t, out))
}

func TestGenKube_Source(t *testing.T) {
	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "kube", "v1.37.4", "-o", out, "--source", genKubeFixtures, "--group-versions", "v1,apps/v1", "--import", "../../"))
	assert.Equal(t, []string{"apps/v1.ts", "core/v1.ts"}, listFiles(t, out))
	want := readFixture(t, filepath.Join(genKubeFixtures, "golden", "core", "v1.ts"))
	assert.Equal(t, string(want), string(readFixture(t, filepath.Join(out, "core", "v1.ts"))))
}

func TestGenKube_SourceMissingFile(t *testing.T) {
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "kube", "v1.37.4", "-o", out, "--source", genKubeFixtures, "--group-versions", "v1,batch/v1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "apis__batch__v1_openapi.json")
	assert.Contains(t, err.Error(), "v1.37.4")
	assert.Empty(t, listFiles(t, out))
}

func TestGenKube_404(t *testing.T) {
	useKubeServer(t, "v1.37.4")
	out := filepath.Join(t.TempDir(), "resources")
	// the default group-versions include batch/v1, which the server lacks
	err := runGen(t, "kube", "v1.37.4", "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), kubeSourceBase+"/v1.37.4/api/openapi-spec/v3/apis__batch__v1_openapi.json")
	assert.Contains(t, err.Error(), "v1.37.4")
	assert.Contains(t, err.Error(), "404")
	assert.Equal(t, ExitCodeError, ExitCode(err))
	assert.Empty(t, listFiles(t, out), "nothing is written when a download fails")
}

func TestGenKube_BadVersion(t *testing.T) {
	for _, v := range []string{"1.37", "v1.37", "v2.0.0", "1.37.4"} {
		err := runGen(t, "kube", v, "-o", filepath.Join(t.TempDir(), "resources"))
		require.Error(t, err, v)
		assert.Equal(t, ExitCodeUsage, ExitCode(err), v)
		var list diag.List
		require.ErrorAs(t, err, &list)
		assert.Equal(t, diag.CodeUsage, list[0].Code)
	}
}

func TestGenKube_BadGroupVersion(t *testing.T) {
	for _, gv := range []string{"", "a/b/c", "apps/", "/v1"} {
		err := runGen(t, "kube", "v1.37.4", "--source", genKubeFixtures, "--group-versions", gv)
		require.Error(t, err, gv)
		assert.Equal(t, ExitCodeUsage, ExitCode(err), gv)
	}
}

func TestKubeFile(t *testing.T) {
	cases := map[string]string{
		"v1":                           "api__v1_openapi.json",
		"apps/v1":                      "apis__apps__v1_openapi.json",
		"networking.k8s.io/v1":         "apis__networking.k8s.io__v1_openapi.json",
		"rbac.authorization.k8s.io/v1": "apis__rbac.authorization.k8s.io__v1_openapi.json",
		"autoscaling/v2":               "apis__autoscaling__v2_openapi.json",
	}
	for gv, want := range cases {
		group, ver, err := parseGroupVersion(gv)
		require.NoError(t, err, gv)
		assert.Equal(t, want, kubeFile(group, ver), gv)
	}
}

func TestGen_Bundles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.ts"), readFixture(t, filepath.Join("testdata", "gen", "index.ts")), 0o644))
	require.NoError(t, runGen(t, "kube", "v1.37.4", "-o", filepath.Join(dir, "resources"), "--source", genKubeFixtures, "--group-versions", "v1,apps/v1"))

	mainCt := `import { deployment } from "./resources/apps/v1";
import { configMap } from "./resources/core/v1";

configMap({ name: "app-config", data: { MODE: "prod" } });
deployment({
  name: "app",
  replicas: 2,
  selector: { matchLabels: { app: "app" } },
  strategy: { type: "RollingUpdate", rollingUpdate: { maxSurge: "25%", maxUnavailable: 1 } },
  template: {
    metadata: { labels: { app: "app" } },
    spec: { containers: [{ name: "app", image: "nginx:1.27" }] },
  },
});
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(mainCt), 0o644))

	resources, err := renderResources(dir, templateOpts{releaseName: "gen-test", namespace: "default"})
	require.NoError(t, err)
	kinds := map[string]map[string]any{}
	for _, r := range resources {
		kinds[r["kind"].(string)] = r
	}
	require.Contains(t, kinds, "Deployment")
	require.Contains(t, kinds, "ConfigMap")
	assert.Equal(t, "apps/v1", kinds["Deployment"]["apiVersion"])
	assert.Equal(t, map[string]any{"MODE": "prod"}, kinds["ConfigMap"]["data"])
	spec := kinds["Deployment"]["spec"].(map[string]any)
	ru := spec["strategy"].(map[string]any)["rollingUpdate"].(map[string]any)
	assert.Equal(t, "25%", ru["maxSurge"])
}

func TestGenCRD_PathTraversalRejected(t *testing.T) {
	root := t.TempDir()
	evil := filepath.Join(root, "src", "evil.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(evil), 0o755))
	require.NoError(t, os.WriteFile(evil, []byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
spec:
  group: x.io
  names: {kind: Apple}
  scope: Namespaced
  versions:
    - name: ../../evil
      served: true
      schema: {openAPIV3Schema: {type: object}}
`), 0o644))
	out := filepath.Join(root, "out", "resources")
	err := runGen(t, "crd", evil, "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "evil.yaml")
	assert.Equal(t, ExitCodeError, ExitCode(err))
	assert.Equal(t, []string{"src/evil.yaml"}, listFiles(t, root), "nothing written anywhere")
}

func TestGenCRD_URLPathTraversalRejected(t *testing.T) {
	url := useTLSServer(t, map[string][]byte{"/evil.yaml": []byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
spec:
  group: ../../x
  names: {kind: Apple}
  versions:
    - name: v1
      served: true
      schema: {openAPIV3Schema: {type: object}}
`)})
	root := t.TempDir()
	err := runGen(t, "crd", url+"/evil.yaml", "-o", filepath.Join(root, "resources"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), url+"/evil.yaml")
	assert.Empty(t, listFiles(t, root))
}

func TestGenCRD_DirectorySkipsNonCRDFiles(t *testing.T) {
	src := filepath.Join(t.TempDir(), "crds")
	require.NoError(t, os.MkdirAll(src, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "kustomization.yaml"), []byte("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [crd.yaml]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "crd.yaml"), readFixture(t, filepath.Join(genCRDFixtures, certManagerCRD)), 0o644))
	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "crd", src, "-o", out))
	got := string(readFixture(t, filepath.Join(out, "cert-manager-io", "v1.ts")))
	first := strings.SplitN(got, "\n", 2)[0]
	assert.Regexp(t, `^// Generated by ct gen crd from crds/crd\.yaml \(sha256:[0-9a-f]{64}\)\. Do not edit\.$`, first)
}

func TestGenCRD_DirectoryWithoutCRD(t *testing.T) {
	src := filepath.Join(t.TempDir(), "manifests")
	require.NoError(t, os.MkdirAll(src, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "cm.yaml"), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n"), 0o644))
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", src, "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), src)
	assert.Contains(t, err.Error(), "no CustomResourceDefinition")
	assert.Equal(t, ExitCodeError, ExitCode(err))
	assert.Empty(t, listFiles(t, out))
}

func TestGenCRD_DirectoryInvalidYAMLStillFails(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "crd.yaml"), readFixture(t, filepath.Join(genCRDFixtures, certManagerCRD)), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "broken.yaml"), []byte("a: [\n"), 0o644))
	err := runGen(t, "crd", src, "-o", filepath.Join(t.TempDir(), "resources"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broken.yaml")
}

func TestGenCRD_NothingToWrite(t *testing.T) {
	src := filepath.Join(t.TempDir(), "unserved.yaml")
	require.NoError(t, os.WriteFile(src, []byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
spec:
  group: x.io
  names: {kind: Apple}
  versions:
    - name: v1
      served: false
      schema: {openAPIV3Schema: {type: object}}
    - name: v2
      served: true
`), 0o644))
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", src, "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no served version with openAPIV3Schema in unserved.yaml")
	assert.Equal(t, ExitCodeError, ExitCode(err))
}

func TestGenKube_UnsafeGroupVersion(t *testing.T) {
	for _, gv := range []string{"../x/v1", "apps/../v1", "Apps/v1", "apps/v1/x", ".."} {
		err := runGen(t, "kube", "v1.37.4", "--source", genKubeFixtures, "--group-versions", gv, "-o", filepath.Join(t.TempDir(), "resources"))
		require.Error(t, err, gv)
		assert.Equal(t, ExitCodeUsage, ExitCode(err), gv)
	}
}

func crdYAML(group, kind string) string {
	return `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
spec:
  group: ` + group + `
  names: {kind: ` + kind + `}
  scope: Namespaced
  versions:
    - name: v1
      served: true
      schema: {openAPIV3Schema: {type: object}}
`
}

func TestGenCRD_OutputPathCollision(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "a.yaml"), []byte(crdYAML("foo.io", "Apple")), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "b.yaml"), []byte(crdYAML("foo-io", "Banana")), 0o644))
	for i := 0; i < 5; i++ {
		out := filepath.Join(t.TempDir(), "resources")
		err := runGen(t, "crd", src, "-o", out)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "foo.io/v1")
		assert.Contains(t, err.Error(), "foo-io/v1")
		assert.Contains(t, err.Error(), filepath.Join("foo-io", "v1.ts"))
		assert.Equal(t, ExitCodeError, ExitCode(err))
		assert.Empty(t, listFiles(t, out), "nothing is written")
	}
}

func TestGenCRD_DuplicateFactoryNameAcrossFiles(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "a.yaml"), []byte(crdYAML("x.io", "URL")), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "b.yaml"), []byte(crdYAML("x.io", "Url")), 0o644))
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", src, "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "URL")
	assert.Contains(t, err.Error(), "Url")
	assert.Contains(t, err.Error(), `"url"`)
	assert.Empty(t, listFiles(t, out))
}

func TestGenCRD_ControlCharacterInName(t *testing.T) {
	// an explicit argument is a usage error
	dir := t.TempDir()
	bad := filepath.Join(dir, "a\nb.yaml")
	require.NoError(t, os.WriteFile(bad, []byte(crdYAML("x.io", "Apple")), 0o644))
	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", bad, "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "control character")
	assert.Equal(t, ExitCodeUsage, ExitCode(err))
	assert.Empty(t, listFiles(t, out))

	err = runGen(t, "crd", "https://example.com/a\x1b[2Jb.yaml", "-o", out)
	require.Error(t, err)
	assert.Equal(t, ExitCodeUsage, ExitCode(err))

	// a file found in a directory is an error
	err = runGen(t, "crd", dir, "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "control character")
	assert.Equal(t, ExitCodeError, ExitCode(err))
	assert.Empty(t, listFiles(t, out))
}

func TestGenCRD_LineSeparatorControlCharacter(t *testing.T) {
	for _, sep := range []string{"\u2028", "\u2029"} {
		dir := t.TempDir()
		bad := filepath.Join(dir, "a"+sep+"b.yaml")
		require.NoError(t, os.WriteFile(bad, []byte(crdYAML("x.io", "Apple")), 0o644))
		out := filepath.Join(t.TempDir(), "resources")
		err := runGen(t, "crd", bad, "-o", out)
		require.Error(t, err)
		assert.Equal(t, ExitCodeUsage, ExitCode(err))
		assert.Empty(t, listFiles(t, out))

		err = runGen(t, "crd", "https://example.com/a"+sep+"b.yaml", "-o", out)
		require.Error(t, err)
		assert.Equal(t, ExitCodeUsage, ExitCode(err))

		err = runGen(t, "crd", dir, "-o", out)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "control character")
		assert.Equal(t, ExitCodeError, ExitCode(err))
		assert.Empty(t, listFiles(t, out))
	}
}

func TestGenCRD_RedirectToHTTPRefused(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(readFixture(t, filepath.Join(genCRDFixtures, certManagerCRD)))
	}))
	t.Cleanup(plain.Close)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/crd.yaml", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	orig := genHTTPClient
	genHTTPClient = srv.Client()
	t.Cleanup(func() { genHTTPClient = orig })

	out := filepath.Join(t.TempDir(), "resources")
	err := runGen(t, "crd", srv.URL+"/crd.yaml", "-o", out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect")
	assert.Contains(t, err.Error(), "https")
	assert.Equal(t, ExitCodeError, ExitCode(err))
	assert.Empty(t, listFiles(t, out))
}

func TestGenCRD_URLWithUserinfoRefused(t *testing.T) {
	out := filepath.Join(t.TempDir(), "resources")
	for _, u := range []string{"https://user:pass@example.com/crd.yaml", "https://token@example.com/crd.yaml"} {
		err := runGen(t, "crd", u, "-o", out)
		require.Error(t, err, u)
		assert.Contains(t, err.Error(), "user", u)
		assert.NotContains(t, err.Error(), "pass", u)
		assert.Equal(t, ExitCodeUsage, ExitCode(err), u)
	}
	assert.Empty(t, listFiles(t, out))
}

func TestGenCRD_DirectoryNamesRelativePaths(t *testing.T) {
	src := filepath.Join(t.TempDir(), "crds")
	for _, sub := range []string{"a", "b"} {
		require.NoError(t, os.MkdirAll(filepath.Join(src, sub), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(src, "a", "crd.yaml"), []byte(crdYAML("x.io", "Apple")), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "b", "crd.yaml"), []byte(crdYAML("x.io", "Banana")), 0o644))

	out := filepath.Join(t.TempDir(), "resources")
	require.NoError(t, runGen(t, "crd", src, "-o", out))
	first := strings.SplitN(string(readFixture(t, filepath.Join(out, "x-io", "v1.ts"))), "\n", 2)[0]
	assert.Regexp(t, `^// Generated by ct gen crd from crds/a/crd\.yaml \(sha256:[0-9a-f]{64}\), crds/b/crd\.yaml \(sha256:[0-9a-f]{64}\)\. Do not edit\.$`, first)

	// errors name the same relative path
	require.NoError(t, os.WriteFile(filepath.Join(src, "b", "crd.yaml"), []byte(crdYAML("x.io", "Apple")), 0o644))
	err := runGen(t, "crd", src, "-o", filepath.Join(t.TempDir(), "resources"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crds/a/crd.yaml")
	assert.Contains(t, err.Error(), "crds/b/crd.yaml")

	// "." names files by their path alone
	t.Chdir(src)
	out = filepath.Join(t.TempDir(), "resources")
	require.NoError(t, os.WriteFile(filepath.Join(src, "b", "crd.yaml"), []byte(crdYAML("x.io", "Banana")), 0o644))
	require.NoError(t, runGen(t, "crd", ".", "-o", out))
	first = strings.SplitN(string(readFixture(t, filepath.Join(out, "x-io", "v1.ts"))), "\n", 2)[0]
	assert.Regexp(t, `^// Generated by ct gen crd from a/crd\.yaml \(sha256:[0-9a-f]{64}\), b/crd\.yaml \(sha256:[0-9a-f]{64}\)\. Do not edit\.$`, first)
}
