package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInitCmd_CreatesProjectStructure(t *testing.T) {
	dir := t.TempDir()
	projectDir := filepath.Join(dir, "myproject")

	cmd := newInitCmd()
	cmd.SetArgs([]string{"--dir", projectDir})
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)

	err := cmd.Execute()
	require.NoError(t, err)

	assert.Contains(t, buf.String(), "Initialized ct project")
	assert.FileExists(t, filepath.Join(projectDir, "main.ct"))
	assert.FileExists(t, filepath.Join(projectDir, "values.json"))
}

func TestInitCmd_DefaultDir(t *testing.T) {
	origDir, _ := os.Getwd()
	tmpDir := t.TempDir()
	require.NoError(t, os.Chdir(tmpDir))
	t.Cleanup(func() { os.Chdir(origDir) })

	cmd := newInitCmd()
	cmd.SetArgs([]string{})
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)

	err := cmd.Execute()
	require.NoError(t, err)

	assert.FileExists(t, filepath.Join(tmpDir, "main.ct"))
	assert.FileExists(t, filepath.Join(tmpDir, "values.json"))
}

func TestInitCmd_DoesNotOverwriteExistingProject(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "values.json"), []byte(`{"mine":true}`), 0o644))

	cmd := newInitCmd()
	cmd.SetArgs([]string{"--dir", dir})
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))

	err := cmd.Execute()
	require.Error(t, err)
	content, _ := os.ReadFile(filepath.Join(dir, "values.json"))
	assert.Equal(t, `{"mine":true}`, string(content))
}

func TestInitCmd_DirectoryArgument(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "myproject")

	cmd := newInitCmd()
	cmd.SetArgs([]string{projectDir})
	cmd.SetOut(new(bytes.Buffer))

	require.NoError(t, cmd.Execute())
	assert.FileExists(t, filepath.Join(projectDir, "main.ct"))
}

func TestInitCmd_ReportsFilesAndNextStep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "p")
	cmd := newInitCmd()
	cmd.SetArgs([]string{dir})
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	require.NoError(t, cmd.Execute())

	assert.Contains(t, buf.String(), "main.ct, values.json, AGENTS.md, CLAUDE.md, .gitattributes")
	assert.Contains(t, buf.String(), "Next: ct check "+dir)
}

// requireFactoriesRepo skips the test when the factory library cannot be
// reached. In CI (CI is set) that is a failure, so the check is never lost.
// It asks only for the repository: a missing tag fails the render instead.
func requireFactoriesRepo(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "https://github.com/cloudticon/k8s-factories", "HEAD")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err == nil {
		return
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("cloudticon/k8s-factories is unreachable: %v\n%s", err, out)
	}
	t.Skipf("cloudticon/k8s-factories is unreachable: %v\n%s", err, out)
}

// The starter project must render as written. It uses the published library,
// not a copy: the template breaks when the library changes its exports.
func TestInitCmd_ProjectRendersWithPublishedFactories(t *testing.T) {
	requireFactoriesRepo(t)
	t.Setenv("CT_CACHE_DIR", t.TempDir())
	dir := filepath.Join(t.TempDir(), "myproject")

	cmd := newInitCmd()
	cmd.SetArgs([]string{dir})
	cmd.SetOut(new(bytes.Buffer))
	require.NoError(t, cmd.Execute())

	raw, err := os.ReadFile(filepath.Join(dir, "values.json"))
	require.NoError(t, err)
	var values struct{ Name string }
	require.NoError(t, json.Unmarshal(raw, &values))
	require.NotEmpty(t, values.Name)

	stdout, _, err := runTemplateE2E(t, "demo", dir)
	require.NoError(t, err)

	names := map[string]interface{}{}
	for _, doc := range splitYAMLDocs(t, stdout) {
		names[doc["kind"].(string)] = asMap(t, doc["metadata"])["name"]
	}
	assert.Equal(t, values.Name, names["Deployment"])
	assert.Equal(t, values.Name, names["Service"])
}
