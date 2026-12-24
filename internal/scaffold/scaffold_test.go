package scaffold_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cloudticon/ct/internal/scaffold"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInit_CreatesDirectoryStructure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")

	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

func TestInit_CreatesStarterFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")

	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	for _, name := range []string{"main.ct", "values.json", "AGENTS.md", "CLAUDE.md", ".gitattributes"} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		require.NoError(t, err, "file should exist: %s", name)
		assert.False(t, info.IsDir())
	}
}

func TestInit_MainCtContainsImports(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")

	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	content, err := os.ReadFile(filepath.Join(dir, "main.ct"))
	require.NoError(t, err)

	s := string(content)
	assert.Contains(t, s, `from "github.com/cloudticon/k8s-factories@v1.1.0"`)
	assert.Contains(t, s, "app.web(")
}

func TestInit_ValuesJsonHasDefaults(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")

	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	content, err := os.ReadFile(filepath.Join(dir, "values.json"))
	require.NoError(t, err)

	s := string(content)
	assert.Contains(t, s, `"image"`)
	assert.Contains(t, s, `"replicas"`)
}

func TestInit_RefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte("// my work"), 0o644))

	_, err := scaffold.Init(dir, scaffold.Options{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "main.ct already exist(s)")
	content, _ := os.ReadFile(filepath.Join(dir, "main.ct"))
	assert.Equal(t, "// my work", string(content))
	assert.NoFileExists(t, filepath.Join(dir, "values.json"), "nothing is written when refusing")
}

func TestInit_ForceOverwrites(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte("// old"), 0o644))

	written, err := scaffold.Init(dir, scaffold.Options{Force: true})

	require.NoError(t, err)
	assert.Equal(t, []string{"main.ct", "values.json", "AGENTS.md", "CLAUDE.md", ".gitattributes"}, written)
	content, _ := os.ReadFile(filepath.Join(dir, "main.ct"))
	assert.Contains(t, string(content), "app.web(")
}

func TestInit_DoesNotCreateLegacyFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")

	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	for _, name := range []string{"tsconfig.json", ".gitignore", "ct.ts", "values.ts"} {
		path := filepath.Join(dir, name)
		_, err := os.Stat(path)
		assert.True(t, os.IsNotExist(err), "legacy file should not exist: %s", name)
	}

	_, err = os.Stat(filepath.Join(dir, ".ctts"))
	assert.True(t, os.IsNotExist(err), ".ctts directory should not exist")
}

func TestInit_KeepsAnExistingAgentsMd(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# repo rules"), 0o644))

	written, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err, "an existing AGENTS.md doesn't block init")
	assert.Equal(t, []string{"main.ct", "values.json", "CLAUDE.md", ".gitattributes"}, written)

	_, err = scaffold.Init(dir, scaffold.Options{Force: true})
	require.NoError(t, err)
	content, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	assert.Equal(t, "# repo rules", string(content), "--force never overwrites AGENTS.md")
}

// A branch moves under a new project, so nothing ct init writes may name one.
func TestInit_NoFileImportsABranch(t *testing.T) {
	dir := t.TempDir()
	written, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	for _, name := range written {
		content, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		assert.NotContains(t, string(content), "@master", "%s", name)
	}
}

// Reading a Values key that no values file declares fails the render, so the
// starter main.ct may only read keys its values.json declares.
func TestInit_MainCtReadsOnlyDeclaredValues(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	mainCt, err := os.ReadFile(filepath.Join(dir, "main.ct"))
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, "values.json"))
	require.NoError(t, err)
	var values map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &values))

	reads := regexp.MustCompile(`Values\.(\w+)`).FindAllStringSubmatch(string(mainCt), -1)
	require.NotEmpty(t, reads)
	for _, m := range reads {
		assert.Contains(t, values, m[1], "main.ct reads Values.%s, which values.json does not declare", m[1])
	}
}

func TestInit_ClaudeMdOnlyImportsAgentsMd(t *testing.T) {
	dir := t.TempDir()
	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	content, err := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	require.NoError(t, err)
	assert.Equal(t, "@AGENTS.md\n", string(content))
}

func TestInit_KeepsAnExistingClaudeMd(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("# my claude rules"), 0o644))

	for _, force := range []bool{false, true} {
		written, err := scaffold.Init(dir, scaffold.Options{Force: force})
		require.NoError(t, err)
		assert.NotContains(t, written, "CLAUDE.md")
		content, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
		assert.Equal(t, "# my claude rules", string(content), "force=%v", force)
	}
}

func TestInit_AgentsMdCoversTheWorkLoop(t *testing.T) {
	dir := t.TempDir()
	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	require.NoError(t, err)
	agents := string(raw)

	for _, want := range []string{
		"## Work loop", "ct check", "~/.ct/cache/", "ct explain",
		"## Exit codes", "## Diagnostic codes",
		"unknown-values-key", "null", "Release.name", "Release.namespace",
		"--context", "--validate=false",
	} {
		assert.Contains(t, agents, want)
	}
}

// The generated AGENTS.md is what agents writing main.ct read: it must list
// every stable diagnostic code.
func TestAgentsMd_ListsEveryDiagnosticCode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	require.NoError(t, err)
	agents := strings.Join(strings.Fields(string(data)), " ")
	for _, code := range []string{
		"error", "syntax", "import", "async-not-supported", "runtime", "timeout",
		"duplicate-resource", "invalid-resource", "unknown-kind", "unknown-field",
		"invalid-value", "missing-field", "namespace-not-found", "forbidden",
		"invalid-input", "values", "unknown-values-key", "usage",
		"memory-limit", "import-outside-package", "lock-mismatch",
		"package-hash-mismatch", "ct-version-mismatch", "version-conflict", "invalid-release",
		"secret-data", "empty-render", "not-owned", "field-conflict", "release-locked",
		"render-output-too-large",
	} {
		assert.True(t, strings.Contains(agents, "`"+code+"`"), "AGENTS.md does not list %s", code)
	}
}

func TestInit_WritesGitattributes(t *testing.T) {
	dir := t.TempDir()

	_, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)

	content, err := os.ReadFile(filepath.Join(dir, ".gitattributes"))
	require.NoError(t, err)
	assert.Equal(t, "*.ct linguist-language=TypeScript\n", string(content))
}

func TestInit_KeepsAnExistingGitattributes(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("* text=auto\n"), 0o644))

	written, err := scaffold.Init(dir, scaffold.Options{})
	require.NoError(t, err)
	assert.NotContains(t, written, ".gitattributes")

	_, err = scaffold.Init(dir, scaffold.Options{Force: true})
	require.NoError(t, err)
	content, _ := os.ReadFile(filepath.Join(dir, ".gitattributes"))
	assert.Equal(t, "* text=auto\n", string(content), "--force never overwrites .gitattributes")
}
