package lock_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRead_Absent(t *testing.T) {
	f, err := lock.Read(t.TempDir())
	require.NoError(t, err)
	assert.Nil(t, f)
}

func TestWrite_SortedAndByteStable(t *testing.T) {
	dir := t.TempDir()
	f := &lock.File{CT: "v0.1.0-beta.13", Packages: []lock.Package{
		{URL: "https://github.com/z/z@v1", Commit: "bbb", Hash: "sha256:2"},
		{URL: "https://github.com/a/a@v1", Commit: "aaa", Hash: "sha256:1"},
	}}
	require.NoError(t, f.Write(dir))
	first, err := os.ReadFile(filepath.Join(dir, lock.FileName))
	require.NoError(t, err)
	assert.Equal(t, `{
  "lockVersion": 1,
  "ct": "v0.1.0-beta.13",
  "packages": [
    {
      "url": "https://github.com/a/a@v1",
      "commit": "aaa",
      "hash": "sha256:1"
    },
    {
      "url": "https://github.com/z/z@v1",
      "commit": "bbb",
      "hash": "sha256:2"
    }
  ]
}
`, string(first))

	read, err := lock.Read(dir)
	require.NoError(t, err)
	require.NoError(t, read.Write(dir))
	second, err := os.ReadFile(filepath.Join(dir, lock.FileName))
	require.NoError(t, err)
	assert.Equal(t, string(first), string(second))
	assert.Equal(t, "aaa", read.Find("https://github.com/a/a@v1").Commit)
	assert.Nil(t, read.Find("https://github.com/x/x@v1"))
}

func TestRead_Invalid(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, lock.FileName), []byte(`{"lockVersion": 7}`), 0o644))
	_, err := lock.Read(dir)
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeLockMismatch, list[0].Code)
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
}

func TestHashDir(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeFiles(t, a, map[string]string{"index.ts": "x", "lib/y.ts": "y"})
	writeFiles(t, b, map[string]string{"lib/y.ts": "y", "index.ts": "x", ".git/HEAD": "ignored"})
	require.NoError(t, os.Chtimes(filepath.Join(b, "index.ts"), time.Unix(1, 0), time.Unix(1, 0)))

	ha, err := lock.HashDir(a)
	require.NoError(t, err)
	hb, err := lock.HashDir(b)
	require.NoError(t, err)
	assert.Equal(t, ha, hb)
	assert.Regexp(t, `^sha256:[0-9a-f]{64}$`, ha)

	writeFiles(t, b, map[string]string{"index.ts": "changed"})
	hc, _ := lock.HashDir(b)
	assert.NotEqual(t, ha, hc)

	c := t.TempDir()
	writeFiles(t, c, map[string]string{"index2.ts": "x", "lib/y.ts": "y"})
	hd, _ := lock.HashDir(c)
	assert.NotEqual(t, ha, hd)

	hs, err := lock.HashDir(a, "lib")
	require.NoError(t, err)
	assert.NotEqual(t, ha, hs)
}

func TestHashDir_RejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"index.ts": "x"})
	require.NoError(t, os.Symlink("index.ts", filepath.Join(dir, "link.ts")))
	_, err := lock.HashDir(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "symlink")
}

func TestCheckVersion(t *testing.T) {
	require.NoError(t, lock.CheckVersion(&lock.File{CT: "v1"}, "v1"))
	err := lock.CheckVersion(&lock.File{CT: "v1"}, "v2")
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeCTVersionMismatch, list[0].Code)
	assert.Contains(t, list[0].Message, "v1")
	assert.Contains(t, list[0].Message, "v2")
	assert.Contains(t, list[0].Hint, "ct lock")
}

// A pin with "selected" needs a ct that knows the field: such a lock is
// lockVersion 2; a lock without selection stays lockVersion 1.
func TestWrite_LockVersion2OnlyWithSelection(t *testing.T) {
	dir := t.TempDir()
	f := &lock.File{CT: "v0.1.0-beta.13", Packages: []lock.Package{
		{URL: "https://github.com/o/k8s@v1.33.2", Commit: "bbb", Hash: "sha256:2", Selected: "v1.35.0"},
		{URL: "https://github.com/o/k8s@v1.35.0", Commit: "bbb", Hash: "sha256:2"},
	}}
	require.NoError(t, f.Write(dir))
	first, err := os.ReadFile(filepath.Join(dir, lock.FileName))
	require.NoError(t, err)
	assert.Equal(t, `{
  "lockVersion": 2,
  "ct": "v0.1.0-beta.13",
  "packages": [
    {
      "url": "https://github.com/o/k8s@v1.33.2",
      "commit": "bbb",
      "hash": "sha256:2",
      "selected": "v1.35.0"
    },
    {
      "url": "https://github.com/o/k8s@v1.35.0",
      "commit": "bbb",
      "hash": "sha256:2"
    }
  ]
}
`, string(first))

	read, err := lock.Read(dir)
	require.NoError(t, err)
	assert.Equal(t, 2, read.LockVersion)
	assert.Equal(t, "v1.35.0", read.Find("https://github.com/o/k8s@v1.33.2").Selected)

	// Dropping the selection goes back to lockVersion 1.
	read.Packages = read.Packages[1:]
	require.NoError(t, read.Write(dir))
	again, err := lock.Read(dir)
	require.NoError(t, err)
	assert.Equal(t, 1, again.LockVersion)
}

func TestRead_LockVersions(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"v1", `{"lockVersion": 1, "ct": "x", "packages": [{"url": "https://github.com/o/r@v1", "commit": "c", "hash": "h"}]}`},
		{"v2", `{"lockVersion": 2, "ct": "x", "packages": [{"url": "https://github.com/o/r@v1", "commit": "c", "hash": "h", "selected": "v2"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, lock.FileName), []byte(tc.body), 0o644))
			f, err := lock.Read(dir)
			require.NoError(t, err)
			require.Len(t, f.Packages, 1)
		})
	}
}

// A lock from a newer ct is refused by its version, not by the first field
// this ct does not know.
func TestRead_NewerLockVersionNamesTheVersion(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, lock.FileName),
		[]byte(`{"lockVersion": 3, "ct": "x", "packages": [{"url": "u", "commit": "c", "hash": "h", "future": true}]}`), 0o644))
	_, err := lock.Read(dir)
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeLockMismatch, list[0].Code)
	assert.Contains(t, list[0].Message, "unsupported lockVersion 3")
}
