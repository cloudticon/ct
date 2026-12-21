package cli

import (
	"archive/tar"
	"bytes"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func allowBuildPlatform(t *testing.T) {
	t.Helper()
	orig := buildPlatformCheck
	buildPlatformCheck = func() error { return nil }
	t.Cleanup(func() { buildPlatformCheck = orig })
}

func runBuildCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	allowBuildPlatform(t)
	cmd := newBuildCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&discard{})
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

// buildProject is a locked package without imports (no network needed).
func buildProject(t *testing.T) string {
	t.Helper()
	dir := writeProject(t, `__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "x" } });`+"\n", nil)
	require.NoError(t, (&lock.File{CT: version}).Write(dir))
	return dir
}

func TestBuildCommandOutputTarball(t *testing.T) {
	dir := buildProject(t)
	out := filepath.Join(t.TempDir(), "out.tar")
	stdout, err := runBuildCmd(t, dir, "--image", "example.test/p", "--tag", "t1", "--set", "image=app:1", "--output", out)
	require.NoError(t, err)
	assert.Regexp(t, `^example\.test/p@sha256:[0-9a-f]{64}\n$`, stdout)

	img, err := tarball.ImageFromPath(out, nil)
	require.NoError(t, err)
	layers, err := img.Layers()
	require.NoError(t, err)
	require.Len(t, layers, 1)
	rc, err := layers[0].Uncompressed()
	require.NoError(t, err)
	defer rc.Close()
	tr := tar.NewReader(rc)
	var values string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		if h.Name == "ct/build-values.json" {
			b, _ := io.ReadAll(tr)
			values = string(b)
		}
	}
	assert.Equal(t, "{\"image\":\"app:1\"}\n", values)
	again, err := runBuildCmd(t, dir, "--image", "example.test/p", "--tag", "t1", "--set", "image=app:1", "--output", filepath.Join(t.TempDir(), "b.tar"))
	require.NoError(t, err)
	assert.Equal(t, stdout, again)
	other, err := runBuildCmd(t, dir, "--image", "example.test/p", "--tag", "t1", "--set", "image=app:2", "--output", filepath.Join(t.TempDir(), "c.tar"))
	require.NoError(t, err)
	assert.NotEqual(t, stdout, other)
}

func TestBuildRequiresLock(t *testing.T) {
	dir := writeProject(t, "export {}\n", nil)
	_, err := runBuildCmd(t, dir, "--image", "example.test/p", "--tag", "t", "--output", filepath.Join(t.TempDir(), "o.tar"))
	assert.Equal(t, diag.CodeLockMismatch, diagCode(t, err))
}

func TestBuildVersionMismatch(t *testing.T) {
	dir := writeProject(t, "export {}\n", nil)
	require.NoError(t, (&lock.File{CT: "v9.9.9-other"}).Write(dir))
	_, err := runBuildCmd(t, dir, "--image", "example.test/p", "--tag", "t", "--output", filepath.Join(t.TempDir(), "o.tar"))
	assert.Equal(t, diag.CodeCTVersionMismatch, diagCode(t, err))
}

func TestBuildNeedsDestination(t *testing.T) {
	dir := buildProject(t)
	_, err := runBuildCmd(t, dir, "--image", "example.test/p", "--tag", "t")
	assert.Equal(t, ExitCodeUsage, ExitCode(err))
}

func TestBuildRefusesOtherPlatform(t *testing.T) {
	dir := buildProject(t)
	cmd := newBuildCmd()
	cmd.SetOut(&discard{})
	cmd.SetErr(&discard{})
	orig := buildPlatformCheck
	buildPlatformCheck = func() error { return assert.AnError }
	defer func() { buildPlatformCheck = orig }()
	cmd.SetArgs([]string{dir, "--image", "example.test/p", "--tag", "t", "--output", filepath.Join(t.TempDir(), "o.tar")})
	assert.ErrorIs(t, cmd.Execute(), assert.AnError)
}

func TestBuildPushToRegistry(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	dir := buildProject(t)

	stdout, err := runBuildCmd(t, dir, "--image", host+"/acme/pkg", "--tag", "v1", "--tag", "latest", "--push")
	require.NoError(t, err)
	stdout = strings.TrimSpace(stdout)
	for _, tag := range []string{"v1", "latest"} {
		ref, err := name.ParseReference(host + "/acme/pkg:" + tag)
		require.NoError(t, err)
		desc, err := remote.Head(ref)
		require.NoError(t, err)
		assert.Equal(t, host+"/acme/pkg@"+desc.Digest.String(), stdout)
	}
}
