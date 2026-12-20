package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentMapperProbe(t *testing.T) {
	cmd := newContentMapperCmd()
	cmd.SetArgs([]string{"--probe"})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	require.NoError(t, cmd.Execute())
	assert.Equal(t, "content-mapper 1\n", out.String())
	assert.Empty(t, errOut.String())
}

func TestContentMapper_IsHiddenAndTakesNoArgs(t *testing.T) {
	cmd := newContentMapperCmd()
	assert.True(t, cmd.Hidden)

	cmd.SetArgs([]string{"extra"})
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	assert.Error(t, cmd.Execute())
}

func TestContentMapper_ServesInitializeAndStopsOnEOF(t *testing.T) {
	t.Setenv("CT_CACHE_DIR", t.TempDir())
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	in := strings.NewReader(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body))
	var out bytes.Buffer

	cmd := newContentMapperCmd()
	cmd.SetIn(in)
	cmd.SetOut(&out)
	cmd.SetErr(new(bytes.Buffer))
	cmd.SetArgs(nil)

	require.NoError(t, cmd.ExecuteContext(context.Background()))
	assert.Contains(t, out.String(), "Content-Length:")
	assert.Contains(t, out.String(), `"positionEncoding":"utf-8"`)
}

func TestContentMapperRenderNames_ResolvesThroughGivenResolver(t *testing.T) {
	t.Setenv("CT_CACHE_DIR", t.TempDir()) // an empty cache: nothing to find there
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`import { kind } from "github.com/acme/lib@main";
__ct_resources.push({
  apiVersion: "apps/v1",
  kind: kind,
  metadata: { name: Release.name + "-web" },
  spec: { selector: { matchLabels: { app: "web" } } },
});
`), 0o644))
	pkg := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(pkg, "index.ts"), []byte(`export const kind = "Deployment";`), 0o644))

	var asked []string
	names := contentMapperRenderNames(dir, func(url string) (string, error) {
		asked = append(asked, url)
		return pkg, nil
	})
	assert.Equal(t, []string{"dev-web"}, names)
	assert.Equal(t, []string{"https://github.com/acme/lib@main"}, asked)
}

func TestContentMapperRenderNames_MissingPackageGivesNoNames(t *testing.T) {
	t.Setenv("CT_CACHE_DIR", t.TempDir())
	// Should anything try git, it fails at once instead of going online.
	t.Setenv("GIT_ALLOW_PROTOCOL", "none")
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`import { kind } from "github.com/acme/lib@main";
__ct_resources.push({ apiVersion: "apps/v1", kind: kind, metadata: { name: "web" } });
`), 0o644))

	start := time.Now()
	names := contentMapperRenderNames(dir, func(url string) (string, error) {
		return "", errors.New(url + " is not available offline")
	})
	assert.Nil(t, names)
	assert.Less(t, time.Since(start), 30*time.Second)
	entries, err := os.ReadDir(os.Getenv("CT_CACHE_DIR"))
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing downloaded into the cache")
}
