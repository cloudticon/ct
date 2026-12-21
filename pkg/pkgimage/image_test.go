package pkgimage

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fixture(t *testing.T) Spec {
	t.Helper()
	dir := t.TempDir()
	pkg := filepath.Join(dir, "package")
	for name, body := range map[string]string{
		"main.ct":                       "export {}\n",
		"ct.lock":                       "ct: dev\n",
		"vendor/github.com/a/b@v1/x.ts": "export const x = 1;\n",
		".ct-vendored":                  "",
	} {
		p := filepath.Join(pkg, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	}
	bin := filepath.Join(dir, "ct")
	require.NoError(t, os.WriteFile(bin, []byte("#!fake ct binary"), 0o700))
	return Spec{PackageDir: pkg, CTBinary: bin, BuildValues: map[string]interface{}{"b": 1, "a": "x"}, CTVersion: "v0.1.0-beta.9", Source: "https://example.com/r", Revision: "abc"}
}

func TestBuildReproducible(t *testing.T) {
	s := fixture(t)
	a, err := Build(s)
	require.NoError(t, err)
	b, err := Build(s)
	require.NoError(t, err)
	da, _ := a.Digest()
	db, _ := b.Digest()
	assert.Equal(t, da, db)

	s.BuildValues = map[string]interface{}{"a": "y"}
	c, err := Build(s)
	require.NoError(t, err)
	dc, _ := c.Digest()
	assert.NotEqual(t, da, dc)
}

func TestBuildLayout(t *testing.T) {
	s := fixture(t)
	img, err := Build(s)
	require.NoError(t, err)

	layers, err := img.Layers()
	require.NoError(t, err)
	require.Len(t, layers, 1)
	rc, err := layers[0].Uncompressed()
	require.NoError(t, err)
	defer rc.Close()

	type info struct {
		mode     int64
		uid, gid int
		mtime    int64
		body     string
	}
	got := map[string]info{}
	var order []string
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		body, _ := io.ReadAll(tr)
		got[h.Name] = info{h.Mode, h.Uid, h.Gid, h.ModTime.Unix(), string(body)}
		order = append(order, h.Name)
	}
	assert.Equal(t, []string{
		"ct/", "ct/build-values.json", "ct/contract.json", "ct/ct", "ct/package/",
		"ct/package/.ct-vendored", "ct/package/ct.lock", "ct/package/main.ct", "ct/package/vendor/",
		"ct/package/vendor/github.com/", "ct/package/vendor/github.com/a/",
		"ct/package/vendor/github.com/a/b@v1/", "ct/package/vendor/github.com/a/b@v1/x.ts",
	}, order)
	for name, i := range got {
		assert.Equal(t, 65532, i.uid, name)
		assert.Equal(t, 65532, i.gid, name)
		assert.Zero(t, i.mtime, name)
		switch {
		case name == "ct/ct":
			assert.EqualValues(t, 0o755, i.mode, name)
		case name[len(name)-1] == '/':
			assert.EqualValues(t, 0o755, i.mode, name)
		default:
			assert.EqualValues(t, 0o644, i.mode, name)
		}
	}
	assert.Equal(t, "{\"a\":\"x\",\"b\":1}\n", got["ct/build-values.json"].body)
	assert.Equal(t, "{\"contract\":1,\"ct\":\"v0.1.0-beta.9\"}\n", got["ct/contract.json"].body)
	assert.Equal(t, "#!fake ct binary", got["ct/ct"].body)

	cfg, err := img.ConfigFile()
	require.NoError(t, err)
	assert.Equal(t, []string{"/ct/ct", "contract", "render"}, cfg.Config.Entrypoint)
	assert.Equal(t, "65532:65532", cfg.Config.User)
	assert.Equal(t, "/ct", cfg.Config.WorkingDir)
	assert.Equal(t, "linux", cfg.OS)
	assert.Equal(t, "amd64", cfg.Architecture)
	assert.True(t, cfg.Created.IsZero())
	assert.Empty(t, cfg.History)
	assert.Equal(t, map[string]string{
		"org.opencontainers.image.source":   "https://example.com/r",
		"org.opencontainers.image.revision": "abc",
		"ct.cloudticon.com/contract":        "1",
		"ct.cloudticon.com/version":         "v0.1.0-beta.9",
	}, cfg.Config.Labels)
}

func TestBuildEmptyValues(t *testing.T) {
	s := fixture(t)
	s.BuildValues = nil
	s.Source, s.Revision = "", ""
	img, err := Build(s)
	require.NoError(t, err)
	cfg, _ := img.ConfigFile()
	assert.Len(t, cfg.Config.Labels, 2)
}
