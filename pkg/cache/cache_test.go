package cache_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePackageURL_Valid(t *testing.T) {
	tests := []struct {
		url     string
		host    string
		owner   string
		repo    string
		version string
	}{
		{
			url:     "https://github.com/cloudticon/k8s@4.17.21",
			host:    "github.com",
			owner:   "cloudticon",
			repo:    "k8s",
			version: "4.17.21",
		},
		{
			url:     "https://gitlab.com/org/lib@v1.0.0",
			host:    "gitlab.com",
			owner:   "org",
			repo:    "lib",
			version: "v1.0.0",
		},
		{
			url:     "https://github.com/someone/my-pkg@0.1.0-beta",
			host:    "github.com",
			owner:   "someone",
			repo:    "my-pkg",
			version: "0.1.0-beta",
		},
	}

	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			ref, err := cache.ParsePackageURL(tt.url)
			require.NoError(t, err)
			assert.Equal(t, tt.host, ref.Host)
			assert.Equal(t, tt.owner, ref.Owner)
			assert.Equal(t, tt.repo, ref.Repo)
			assert.Equal(t, tt.version, ref.Version)
		})
	}
}

func TestParsePackageURL_NoVersion(t *testing.T) {
	tests := []struct {
		url   string
		host  string
		owner string
		repo  string
	}{
		{
			url:   "https://github.com/cloudticon/k8s",
			host:  "github.com",
			owner: "cloudticon",
			repo:  "k8s",
		},
		{
			url:   "https://gitlab.com/org/lib",
			host:  "gitlab.com",
			owner: "org",
			repo:  "lib",
		},
	}

	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			ref, err := cache.ParsePackageURL(tt.url)
			require.NoError(t, err)
			assert.Equal(t, tt.host, ref.Host)
			assert.Equal(t, tt.owner, ref.Owner)
			assert.Equal(t, tt.repo, ref.Repo)
			assert.Equal(t, "", ref.Version)
		})
	}
}

func TestParsePackageURL_CustomHosts(t *testing.T) {
	vanity, err := cache.ParsePackageURL("https://custom.dev/mylib@v1")
	require.NoError(t, err)
	assert.Equal(t, "https://custom.dev/mylib.git", vanity.GitURL())
	assert.Equal(t, filepath.Join("custom.dev", "mylib@v1"), vanity.CacheKey())

	nested, err := cache.ParsePackageURL("https://git.example.com/group/team/repo@main")
	require.NoError(t, err)
	assert.Equal(t, "group/team", nested.Owner)
	assert.Equal(t, "repo", nested.Repo)
	assert.Equal(t, "https://git.example.com/group/team/repo.git", nested.GitURL())
}

func TestParsePackageURL_Dir(t *testing.T) {
	ref, err := cache.ParsePackageURL("https://github.com/cloudticon/crds/gateway-api@v1.2.1")
	require.NoError(t, err)
	assert.Equal(t, "cloudticon", ref.Owner)
	assert.Equal(t, "crds", ref.Repo)
	assert.Equal(t, "gateway-api", ref.Dir)
	assert.Equal(t, "gateway-api/v1.2.1", ref.GitRef())
	assert.Equal(t, "github.com/cloudticon/crds/gateway-api", ref.Module())
	assert.Equal(t, "github.com/cloudticon/crds/gateway-api@v1.2.1", ref.Display())
	assert.Equal(t, "https://github.com/cloudticon/crds.git", ref.GitURL())
	assert.Equal(t, filepath.Join("github.com", "cloudticon", "crds", "gateway-api@v1.2.1"), ref.CacheKey())

	nested, err := cache.ParsePackageURL("https://github.com/o/r/adapters/infisical@v0.3.0")
	require.NoError(t, err)
	assert.Equal(t, "adapters/infisical", nested.Dir)
	assert.Equal(t, "adapters/infisical/v0.3.0", nested.GitRef())
}

func TestPackageRef_GitRef_BranchIsNotPrefixed(t *testing.T) {
	ref, err := cache.ParsePackageURL("https://github.com/o/r/dir@main")
	require.NoError(t, err)
	assert.Equal(t, "main", ref.GitRef())
	whole, err := cache.ParsePackageURL("https://github.com/o/r@v1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "v1.0.0", whole.GitRef())
}

func TestPackageRef_WithVersion(t *testing.T) {
	ref, err := cache.ParsePackageURL("https://github.com/o/r/dir@v1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/o/r/dir@v1.2.0", ref.WithVersion("v1.2.0").URL())
	assert.Equal(t, "v1.0.0", ref.Version, "original unchanged")
}

func TestParsePackageURL_Invalid(t *testing.T) {
	tests := []string{
		"github.com/owner/repo",
		"https://github.com/owner",
		"https://github.com/owner/repo/../x@v1",
		"https://github.com/owner/repo/dir",
		"https://custom.dev//x",
		"http://github.com/owner/repo@v1",
		"",
		"not-a-url",
	}

	for _, url := range tests {
		t.Run(url, func(t *testing.T) {
			_, err := cache.ParsePackageURL(url)
			assert.Error(t, err)
		})
	}
}

func TestPackageRef_CacheKey(t *testing.T) {
	ref := &cache.PackageRef{
		Host: "github.com", Owner: "cloudticon", Repo: "k8s", Version: "4.17.21",
	}
	assert.Equal(t, "github.com/cloudticon/k8s@4.17.21", ref.CacheKey())
}

func TestPackageRef_CacheKey_DefaultVersion(t *testing.T) {
	ref := &cache.PackageRef{
		Host: "github.com", Owner: "cloudticon", Repo: "k8s", Version: "",
	}
	assert.Equal(t, "github.com/cloudticon/k8s@_default", ref.CacheKey())
}

func TestPackageRef_GitURL(t *testing.T) {
	ref := &cache.PackageRef{
		Host: "github.com", Owner: "cloudticon", Repo: "k8s", Version: "4.17.21",
	}
	assert.Equal(t, "https://github.com/cloudticon/k8s.git", ref.GitURL())
}

func TestCacheDir_ReturnsPath(t *testing.T) {
	dir, err := cache.CacheDir()
	require.NoError(t, err)
	assert.Contains(t, dir, ".ct")
	assert.Contains(t, dir, "cache")
}

func stubClone(t *testing.T, fn func(ref *cache.PackageRef, dir string) error) *int {
	t.Helper()
	calls := 0
	restore := cache.SetCloneFunc(func(ref *cache.PackageRef, dir string) error {
		calls++
		return fn(ref, dir)
	})
	t.Cleanup(restore)
	return &calls
}

func TestResolve_DownloadsOnceAndStripsGitDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	calls := stubClone(t, func(ref *cache.PackageRef, dir string) error {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".github"), 0o755))
		return os.WriteFile(filepath.Join(dir, "index.ts"), []byte("export {}"), 0o644)
	})

	dir, err := cache.Resolve("https://github.com/acme/lib@v1")
	require.NoError(t, err)
	again, err := cache.Resolve("https://github.com/acme/lib@v1")
	require.NoError(t, err)

	assert.Equal(t, dir, again)
	assert.Equal(t, 1, *calls, "second resolve is served from cache")
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
	assert.NoDirExists(t, filepath.Join(dir, ".git"))
	assert.DirExists(t, filepath.Join(dir, ".github"))
}

func TestResolve_FailedCloneLeavesNoCacheEntry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubClone(t, func(ref *cache.PackageRef, dir string) error {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "partial.ts"), []byte("x"), 0o644))
		return errors.New("network down")
	})

	_, err := cache.Resolve("https://github.com/acme/lib@v1")
	require.Error(t, err)

	cacheDir, _ := cache.CacheDir()
	entries, _ := os.ReadDir(filepath.Join(cacheDir, "github.com", "acme"))
	assert.Empty(t, entries, "no half-downloaded package and no temp dir left behind")
}

func TestResolve_ReplacesEmptyLeftoverDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cacheDir, _ := cache.CacheDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cacheDir, "github.com", "acme", "lib@v1"), 0o755))
	stubClone(t, func(ref *cache.PackageRef, dir string) error {
		return os.WriteFile(filepath.Join(dir, "index.ts"), []byte("export {}"), 0o644)
	})

	dir, err := cache.Resolve("https://github.com/acme/lib@v1")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
}

func TestInvalidate_ForcesRedownload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	calls := stubClone(t, func(ref *cache.PackageRef, dir string) error {
		return os.WriteFile(filepath.Join(dir, "index.ts"), []byte("export {}"), 0o644)
	})

	_, err := cache.Resolve("https://github.com/acme/lib@main")
	require.NoError(t, err)
	require.NoError(t, cache.Invalidate("https://github.com/acme/lib@main"))
	_, err = cache.Resolve("https://github.com/acme/lib@main")
	require.NoError(t, err)

	assert.Equal(t, 2, *calls)
}

func TestParsePackageURL_RejectsPathTraversal(t *testing.T) {
	for _, url := range []string{
		"https://github.com/o/r@x/../../../../tmp/victim",
		"https://github.com/o/r@..",
		"https://github.com/../r@v1",
		"https://custom.dev/../../etc@v1",
		"https://custom.dev/./x@v1",
		"https://../x/y@v1",
		"https://github.com/o/r@-upload-pack=evil",
		"https://github.com/o/r@v1/",
	} {
		_, err := cache.ParsePackageURL(url)
		assert.Error(t, err, url)
	}
}

func TestInvalidate_NeverLeavesTheCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	victim := filepath.Join(home, "victim")
	require.NoError(t, os.MkdirAll(victim, 0o755))

	err := cache.Invalidate("https://github.com/o/r@x/../../../../../victim")

	require.Error(t, err)
	assert.DirExists(t, victim)
}

func TestCacheKey_BranchWithSlashIsOneDirectory(t *testing.T) {
	ref, err := cache.ParsePackageURL("https://github.com/o/r@feature/new-ui")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("github.com", "o", "r@feature%2Fnew-ui"), ref.CacheKey())
}

func TestCloneFailureReason_OneLine(t *testing.T) {
	ref := &cache.PackageRef{Host: "github.com", Owner: "acme", Repo: "lib", Version: "v9"}
	dir := "/home/u/.ct/cache/github.com/acme/.download-123"
	cases := map[string]struct {
		out  string
		want string
	}{
		"version":  {"Cloning into '" + dir + "'...\nwarning: Could not find remote branch v9 to clone.\nfatal: Remote branch v9 not found in upstream origin\n", `version "v9" not found`},
		"repo":     {"Cloning into '" + dir + "'...\nremote: Repository not found.\nfatal: repository 'https://github.com/acme/lib.git/' not found\n", "repository not found"},
		"access":   {"Cloning into '" + dir + "'...\nfatal: could not read Username for 'https://github.com': terminal prompts disabled\n", "not found or access denied"},
		"ssh host": {"Cloning into '" + dir + "'...\nssh: connect to host github.com port 22: Connection refused\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.\n", "host github.com is unreachable"},
		"ssh repo": {"Cloning into '" + dir + "'...\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.\n", "not found or access denied"},
		"local":    {"fatal: '/srv/lib.git' does not appear to be a git repository\n", "not found or access denied"},
		"other":    {"Cloning into '" + dir + "'...\nfatal: unable to access '" + dir + "': weird\n", "unable to access 'the cache': weird"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := cache.CloneFailureReason(ref, dir, tc.out, errors.New("exit status 128"))
			assert.Contains(t, got, tc.want)
			assert.NotContains(t, got, "\n")
			assert.NotContains(t, got, ".download-")
		})
	}
}

func TestResolve_ErrorNamesPackage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubClone(t, func(ref *cache.PackageRef, dir string) error { return errors.New("repository not found") })

	_, err := cache.Resolve("https://github.com/acme/lib@v1")
	require.EqualError(t, err, "cannot download package github.com/acme/lib@v1: repository not found")
}
