package cache_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefault_UsesCTCacheDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CT_CACHE_DIR", dir)
	t.Setenv("HOME", "")

	c, err := cache.Default()
	require.NoError(t, err)
	assert.Equal(t, dir, c.Dir)
}

func TestDefault_NoHomeNoEnv(t *testing.T) {
	t.Setenv("CT_CACHE_DIR", "")
	t.Setenv("HOME", "")

	_, err := cache.Default()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "CT_CACHE_DIR")
}

func TestCache_ResolveUsesDir(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("CT_CACHE_DIR", "")
	restore := cache.SetCloneFunc(func(ref *cache.PackageRef, dir string) error {
		return os.WriteFile(filepath.Join(dir, "index.ts"), []byte("export const x = 1"), 0o644)
	})
	defer restore()

	c := &cache.Cache{Dir: t.TempDir()}
	got, err := c.Resolve("https://github.com/o/r@v1")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(c.Dir, "github.com", "o", "r@v1"), got)
	assert.FileExists(t, filepath.Join(got, "index.ts"))
}
