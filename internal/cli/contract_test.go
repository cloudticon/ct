package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/cloudticon/ct/pkg/rendercontract"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// contractRoot lays out an image root: <root>/package collected from a
// package with the given files, plus optional build-values.json.
func contractRoot(t *testing.T, pkg map[string]string, buildValues *string) string {
	t.Helper()
	src := t.TempDir()
	for name, body := range pkg {
		p := filepath.Join(src, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	require.NoError(t, (&lock.File{CT: version}).Write(src))
	root := t.TempDir()
	require.NoError(t, collectPackage(src, filepath.Join(root, "package"), true))
	if buildValues != nil {
		require.NoError(t, os.WriteFile(filepath.Join(root, "build-values.json"), []byte(*buildValues), 0o644))
	}
	return root
}

// runContract runs ct contract render and returns stdout and the exit code.
func runContract(t *testing.T, root string, extra ...string) (string, int) {
	t.Helper()
	cmd := newContractCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&discard{})
	args := append([]string{"render", "--root", root, "--release-name", "api", "--namespace", "shop"}, extra...)
	cmd.SetArgs(args)
	err := cmd.Execute()
	if err == nil {
		return out.String(), 0
	}
	return out.String(), ExitCode(err)
}

func decodeContract(t *testing.T, stdout string) rendercontract.Payload {
	t.Helper()
	p, err := rendercontract.Decode([]byte(stdout))
	require.NoError(t, err)
	return p
}

func writeFile(t *testing.T, path, body string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	return path
}

func TestContractRenderOK(t *testing.T) {
	root := contractRoot(t, map[string]string{"main.ct": renderPkgMain, "values.json": `{"replicas": 2}`}, nil)
	out, code := runContract(t, root, "--contract", "1", "--package-ref", "ghcr.io/acme/api:1.0.0")
	require.Equal(t, 0, code)
	p := decodeContract(t, out)
	assert.True(t, p.OK)
	assert.Equal(t, rendercontract.Version, p.Contract)
	assert.Equal(t, version, p.CT)
	assert.Empty(t, p.Diagnostics)

	got := map[string]string{}
	for _, f := range p.Files {
		got[f.Name] = f.Content
	}
	golden := filepath.Join("testdata", "contract", "ok")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		for name, content := range got {
			require.NoError(t, os.WriteFile(filepath.Join(golden, name), []byte(content), 0o644))
		}
	}
	entries, err := os.ReadDir(golden)
	require.NoError(t, err)
	require.Len(t, got, len(entries))
	for _, e := range entries {
		want, err := os.ReadFile(filepath.Join(golden, e.Name()))
		require.NoError(t, err)
		assert.Equal(t, string(want), got[e.Name()], e.Name())
	}
	for name, content := range got {
		if name != "kustomization.yaml" {
			assert.Contains(t, content, "ct.cloudticon.com/package: ghcr.io/acme/api:1.0.0")
		}
	}
}

func TestContractRenderValuesOrder(t *testing.T) {
	main := `__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "cfg" },
  data: { image: Values.image, x: String(Values.x) } });`
	build := `{"image":"b"}`
	root := contractRoot(t, map[string]string{"main.ct": main, "values.json": `{"image":"a","x":1}`}, &build)
	values := writeFile(t, filepath.Join(t.TempDir(), "values.yaml"), "x: 2\n")
	out, code := runContract(t, root, "--contract", "1", "--values", values)
	require.Equal(t, 0, code)
	p := decodeContract(t, out)
	require.True(t, p.OK, "%v", p.Diagnostics)
	var cm string
	for _, f := range p.Files {
		if strings.Contains(f.Name, "ConfigMap") {
			cm = f.Content
		}
	}
	assert.Contains(t, cm, "image: b")
	assert.Contains(t, cm, `x: "2"`)
}

func TestContractRenderNoValues(t *testing.T) {
	main := `__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "cfg" }, data: { a: "b" } });`
	cases := map[string]*string{"no build-values": nil, "empty build-values": ptr(""), "{} build-values": ptr("{}")}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			root := contractRoot(t, map[string]string{"main.ct": main}, build)
			out, code := runContract(t, root, "--contract", "1", "--values", filepath.Join(t.TempDir(), "missing.yaml"))
			require.Equal(t, 0, code)
			assert.True(t, decodeContract(t, out).OK)
		})
	}
}

func ptr(s string) *string { return &s }

func TestContractRenderDiagnostics(t *testing.T) {
	main := `__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "cfg" }, bogus: 1 });`
	root := contractRoot(t, map[string]string{"main.ct": main}, nil)
	out, code := runContract(t, root, "--contract", "1")
	require.Equal(t, 1, code)
	p := decodeContract(t, out)
	assert.False(t, p.OK)
	assert.Empty(t, p.Files)
	require.NotEmpty(t, p.Diagnostics)
	assert.Equal(t, "main.ct", p.Diagnostics[0].File)
	assert.Greater(t, p.Diagnostics[0].Line, 0)
}

func TestContractRenderTooLarge(t *testing.T) {
	// Incompressible data: random-looking, built deterministically.
	main := `let s = 1, out = [];
for (let i = 0; i < 2500000; i++) { s = (s * 1103515245 + 12345) % 2147483648;
  out.push(String.fromCharCode(33 + (s >> 4) % 90, 33 + (s >> 11) % 90, 33 + (s >> 18) % 90)); }
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "big" }, data: { blob: out.join("") } });`
	root := contractRoot(t, map[string]string{"main.ct": main}, nil)
	out, code := runContract(t, root, "--contract", "1")
	require.Equal(t, 1, code)
	p := decodeContract(t, out)
	assert.False(t, p.OK)
	require.Len(t, p.Diagnostics, 1)
	assert.Equal(t, diag.CodeRenderOutputTooLarge, p.Diagnostics[0].Code)
	assert.Contains(t, p.Diagnostics[0].Message, "4194304")
}

func TestContractRenderUnknownContract(t *testing.T) {
	root := contractRoot(t, map[string]string{"main.ct": "// empty\n"}, nil)
	out, code := runContract(t, root, "--contract", "2")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
}

func TestContractRenderDeterministic(t *testing.T) {
	root := contractRoot(t, map[string]string{"main.ct": renderPkgMain, "values.json": `{"replicas": 2}`}, nil)
	a, codeA := runContract(t, root, "--contract", "1", "--package-ref", "r")
	b, codeB := runContract(t, root, "--contract", "1", "--package-ref", "r")
	require.Equal(t, 0, codeA)
	require.Equal(t, 0, codeB)
	assert.Equal(t, a, b)
}
