package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/packages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTypesCmd_GeneratesFiles(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "values.json"), []byte(`{
  "image": "nginx:1.25",
  "replicas": 3,
  "debug": false
}`), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`const x = 1;`), 0644))

	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir})
	require.NoError(t, cmd.Execute())

	data, err := os.ReadFile(filepath.Join(outDir, "values.d.ts"))
	require.NoError(t, err)
	content := string(data)
	assert.Contains(t, content, "interface CtValues")
	assert.Contains(t, content, "image: string")
	assert.Contains(t, content, "replicas: number")
	assert.Contains(t, content, "debug: boolean")

	data, err = os.ReadFile(filepath.Join(outDir, "globals.d.ts"))
	require.NoError(t, err)
	content = string(data)
	assert.Contains(t, content, "declare const Values: CtValues")
	assert.Contains(t, content, "declare const Release")
	assert.Contains(t, content, "readonly name: string")
	assert.Contains(t, content, "readonly namespace: string")
	assert.Contains(t, content, "declare function hashedName(name: string, data?: Record<string, string>, binaryData?: Record<string, string>): string;")
	assert.NotContains(t, content, "getStatus")
}

func TestTypesCmd_WithOperatorFlag(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "values.json"), []byte(`{}`), 0644))

	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir, "--operator"})
	require.NoError(t, cmd.Execute())

	data, err := os.ReadFile(filepath.Join(outDir, "globals.d.ts"))
	require.NoError(t, err)
	content := string(data)
	assert.Contains(t, content, "declare const Values: CtValues")
	assert.Contains(t, content, "declare const Release")
	assert.Contains(t, content, "declare function getStatus")
	assert.Contains(t, content, "declare function setStatus")
	assert.Contains(t, content, "declare function fetch")
	assert.Contains(t, content, "declare const log")
	assert.Contains(t, content, "declare const Env")
}

func TestTypesCmd_EmptyValues(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")

	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir})
	require.NoError(t, cmd.Execute())

	data, err := os.ReadFile(filepath.Join(outDir, "values.d.ts"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "interface CtValues {}")
}

func TestTypesCmd_NestedValues(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "values.json"), []byte(`{
  "app": {
    "name": "web",
    "port": 8080
  }
}`), 0644))

	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir})
	require.NoError(t, cmd.Execute())

	data, err := os.ReadFile(filepath.Join(outDir, "values.d.ts"))
	require.NoError(t, err)
	content := string(data)
	assert.Contains(t, content, "app: {")
	assert.Contains(t, content, "name: string")
	assert.Contains(t, content, "port: number")
}

func TestTypesCmd_YAMLValues(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "values.yaml"), []byte("image: nginx\nreplicas: 3\n"), 0644))

	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir})
	require.NoError(t, cmd.Execute())

	data, err := os.ReadFile(filepath.Join(outDir, "values.d.ts"))
	require.NoError(t, err)
	content := string(data)
	assert.Contains(t, content, "image: string")
	assert.Contains(t, content, "replicas: number")
}

func TestTypesCmd_DefaultOutputDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	dir := t.TempDir()

	var buf bytes.Buffer
	cmd := newTypesCmd()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{dir})
	require.NoError(t, cmd.Execute())

	outputPath := strings.TrimSpace(buf.String())
	assert.Contains(t, outputPath, filepath.Join(home, ".ct", "types"))

	_, err := os.Stat(filepath.Join(outputPath, "values.d.ts"))
	assert.NoError(t, err)
	_, err = os.Stat(filepath.Join(outputPath, "globals.d.ts"))
	assert.NoError(t, err)
}

func TestTypesCmd_ArrayValues(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "values.json"), []byte(`{
  "tags": ["web", "prod"],
  "ports": [80, 443],
  "empty": []
}`), 0644))

	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir})
	require.NoError(t, cmd.Execute())

	data, err := os.ReadFile(filepath.Join(outDir, "values.d.ts"))
	require.NoError(t, err)
	content := string(data)
	assert.Contains(t, content, "tags: string[]")
	assert.Contains(t, content, "ports: number[]")
	assert.Contains(t, content, "empty: any[]")
}

func TestTypesCmd_FindsOperatorCt(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "operator.ct"), []byte(`const x = 1;`), 0644))

	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir})
	require.NoError(t, cmd.Execute())

	_, err := os.Stat(filepath.Join(outDir, "globals.d.ts"))
	assert.NoError(t, err)
}

func TestTypesCmd_WithDevFlag_GeneratesDevDts(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "output")

	mainCt := `
__ct_resources.push({
  apiVersion: "apps/v1",
  kind: "Deployment",
  metadata: { name: "remix" },
  spec: {
    selector: {
      matchLabels: { app: "remix" }
    }
  }
});
__ct_resources.push({
  apiVersion: "v1",
  kind: "Service",
  metadata: { name: "remix-svc" },
  spec: { selector: { app: "remix" } }
});
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(mainCt), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("ZETA=1\nALPHA=2\n"), 0o644))

	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir, "--dev"})
	require.NoError(t, cmd.Execute())

	data, err := os.ReadFile(filepath.Join(outDir, "dev.d.ts"))
	require.NoError(t, err)
	content := string(data)

	assert.Contains(t, content, `/// <reference path="./values.d.ts" />`)
	assert.Contains(t, content, `type CtResource = "remix";`)
	assert.Contains(t, content, `type CtEnvKey = "ALPHA" | "ZETA";`)
	assert.Contains(t, content, "interface DevConfig")
	assert.Contains(t, content, "  workingDir?: string;")
	assert.Contains(t, content, "  image?: string;")
	assert.Contains(t, content, "declare function dev(name: CtResource, config: DevConfig): void;")
	assert.Contains(t, content, "declare function env(name: CtEnvKey, defaultValue: number): number;")
}

func TestProjectHash(t *testing.T) {
	h1 := projectHash("/home/user/project1")
	h2 := projectHash("/home/user/project2")
	assert.Len(t, h1, 12)
	assert.Len(t, h2, 12)
	assert.NotEqual(t, h1, h2)

	h1Again := projectHash("/home/user/project1")
	assert.Equal(t, h1, h1Again)
}

func TestFindEntryPoint(t *testing.T) {
	t.Run("main.ct", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(""), 0644))
		assert.Equal(t, filepath.Join(dir, "main.ct"), findEntryPoint(dir))
	})

	t.Run("operator.ct", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "operator.ct"), []byte(""), 0644))
		assert.Equal(t, filepath.Join(dir, "operator.ct"), findEntryPoint(dir))
	})

	t.Run("main.ct_preferred_over_operator.ct", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(""), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "operator.ct"), []byte(""), 0644))
		assert.Equal(t, filepath.Join(dir, "main.ct"), findEntryPoint(dir))
	})

	t.Run("no_entry_point", func(t *testing.T) {
		dir := t.TempDir()
		assert.Empty(t, findEntryPoint(dir))
	})
}

func TestImportToURL(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantURL string
		wantOK  bool
	}{
		{"https_url", "https://github.com/cloudticon/k8s@master", "https://github.com/cloudticon/k8s@master", true},
		{"git_package", "github.com/cloudticon/k8s", "https://github.com/cloudticon/k8s", true},
		{"git_package_with_version", "github.com/cloudticon/k8s@v1.0.0", "https://github.com/cloudticon/k8s@v1.0.0", true},
		{"relative_import", "./helper", "", false},
		{"bare_import", "lodash", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url, ok := packages.ImportURL(tt.input)
			assert.Equal(t, tt.wantOK, ok)
			if ok {
				assert.Equal(t, tt.wantURL, url)
			}
		})
	}
}

func TestRenderWorkloadNames_UsesDevReleaseName(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`
__ct_resources.push({
  apiVersion: "apps/v1",
  kind: "Deployment",
  metadata: { name: Release.name + "-web" },
  spec: { selector: { matchLabels: { app: "web" } } },
});
`), 0o644))

	assert.Equal(t, []string{"dev-web"}, renderWorkloadNames(dir, nil))
}

// A project whose ct.lock selected one version of k8s: unlocked, its
// bundle fails with version-conflict, so dev.d.ts must be rendered with
// the lock or it silently loses the workload names.
func TestTypesCmd_DevNamesFollowSelectedLock(t *testing.T) {
	useFakeRemote(t, selRemote())
	dir := writeProject(t, `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.35.0";
__ct_resources.push({
  apiVersion: "apps/v1",
  kind: "Deployment",
  metadata: { name: "web-" + fv.replace(/\./g, "-") + "-" + v.replace(/\./g, "-") },
  spec: { selector: { matchLabels: { app: "web" } } },
});
`, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	// The by-version cache holds every version too, so a bundle that
	// ignores ct.lock fails with version-conflict rather than downloading.
	c, err := newPackageCache()
	require.NoError(t, err)
	t.Setenv("CT_CACHE_DIR", c.Dir)
	for _, url := range []string{"https://github.com/acme/factories@v1.0.0", "https://github.com/acme/k8s@v1.33.2", "https://github.com/acme/k8s@v1.35.0"} {
		_, err := c.Resolve(url)
		require.NoError(t, err)
	}

	outDir := filepath.Join(t.TempDir(), "types")
	cmd := newTypesCmd()
	cmd.SetArgs([]string{dir, "--output", outDir, "--dev"})
	require.NoError(t, cmd.Execute())
	data, err := os.ReadFile(filepath.Join(outDir, "dev.d.ts"))
	require.NoError(t, err)
	assert.Contains(t, string(data), `type CtResource = "web-1-35-0-1-35-0";`)
}
