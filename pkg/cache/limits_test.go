package cache_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGit writes an executable shell script standing in for git. The last
// argument of `git clone ... <url> <dir>` is the target directory.
func fakeGit(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake git")
	}
	path := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\nfor last; do :; done\n" + body + "\n"
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

func TestClone_SizeLimit(t *testing.T) {
	defer cache.SetGitCommand(fakeGit(t, `mkdir -p "$last"; while :; do head -c 1048576 /dev/zero >> "$last/big"; done`))()
	old := cache.MaxPackageBytes
	cache.MaxPackageBytes = 4 << 20
	defer func() { cache.MaxPackageBytes = old }()

	ref, err := cache.ParsePackageURL("https://github.com/o/r@v1")
	require.NoError(t, err)
	start := time.Now()
	err = cache.RealClone(ref, t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "larger than")
	assert.Less(t, time.Since(start), 20*time.Second)
}

func TestClone_Timeout(t *testing.T) {
	defer cache.SetGitCommand(fakeGit(t, `sleep 30`))()
	old := cache.CloneTimeout
	cache.CloneTimeout = 200 * time.Millisecond
	defer func() { cache.CloneTimeout = old }()

	ref, err := cache.ParsePackageURL("https://github.com/o/r@v1")
	require.NoError(t, err)
	start := time.Now()
	err = cache.RealClone(ref, t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not finish within")
	assert.Less(t, time.Since(start), 10*time.Second)
}
