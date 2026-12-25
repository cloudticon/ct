package packages_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/packages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func initBareRepo(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "remote.git")
	run(t, "git", "init", "--bare", bare)

	work := filepath.Join(t.TempDir(), "work")
	run(t, "git", "clone", bare, work)
	run(t, "git", "-C", work, "config", "user.email", "test@test.com")
	run(t, "git", "-C", work, "config", "user.name", "test")

	require.NoError(t, os.WriteFile(filepath.Join(work, "index.ts"), []byte(`export const x = 1;`), 0o644))
	run(t, "git", "-C", work, "add", ".")
	run(t, "git", "-C", work, "commit", "-m", "initial")
	run(t, "git", "-C", work, "push", "origin", "HEAD")
	run(t, "git", "-C", work, "tag", "v1.0.0")
	run(t, "git", "-C", work, "push", "origin", "v1.0.0")

	return bare
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "command %s %v failed: %s", name, args, string(out))
	return strings.TrimSpace(string(out))
}

func TestClone_DefaultBranch(t *testing.T) {
	bare := initBareRepo(t)
	dest := filepath.Join(t.TempDir(), "pkg")

	git := packages.NewGitClient()
	sha, err := git.Clone(bare, "", dest)
	require.NoError(t, err)

	assert.Len(t, sha, 40)
	assert.FileExists(t, filepath.Join(dest, "index.ts"))
}

func TestClone_WithTag(t *testing.T) {
	bare := initBareRepo(t)
	dest := filepath.Join(t.TempDir(), "pkg")

	git := packages.NewGitClient()
	sha, err := git.Clone(bare, "v1.0.0", dest)
	require.NoError(t, err)

	assert.Len(t, sha, 40)
	assert.FileExists(t, filepath.Join(dest, "index.ts"))
}

func TestClone_InvalidURL(t *testing.T) {
	git := packages.NewGitClient()
	_, err := git.Clone("/nonexistent/repo.git", "", t.TempDir())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "git clone")
}

func TestFetchSHA_DefaultBranch(t *testing.T) {
	bare := initBareRepo(t)

	git := packages.NewGitClient()
	sha, err := git.FetchSHA(bare, "")
	require.NoError(t, err)
	assert.Len(t, sha, 40)
}

func TestFetchSHA_Tag(t *testing.T) {
	bare := initBareRepo(t)

	git := packages.NewGitClient()
	sha, err := git.FetchSHA(bare, "v1.0.0")
	require.NoError(t, err)
	assert.Len(t, sha, 40)
}

func TestFetchSHA_InvalidRef(t *testing.T) {
	bare := initBareRepo(t)

	git := packages.NewGitClient()
	_, err := git.FetchSHA(bare, "nonexistent-ref")
	assert.Error(t, err)
}

func assertOneLineGitError(t *testing.T, err error, dest string) {
	t.Helper()
	require.Error(t, err)
	msg := err.Error()
	assert.NotContains(t, msg, "\n")
	assert.NotContains(t, msg, "fatal:")
	assert.NotContains(t, msg, "Cloning into")
	if dest != "" {
		assert.NotContains(t, msg, dest)
	}
}

const noAccess = "repository not found or access denied"

func TestClone_MissingRepo_OneLine(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "missing.git")
	dest := filepath.Join(t.TempDir(), "pkg")

	_, err := packages.NewGitClient().Clone(repo, "v1.0.0", dest)

	assertOneLineGitError(t, err, dest)
	assert.EqualError(t, err, "git clone "+repo+": repository not found (check the owner and repository name)")
}

func TestFetchSHA_MissingRepo_OneLine(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "missing.git")

	_, err := packages.NewGitClient().FetchSHA(repo, "v1.0.0")

	assertOneLineGitError(t, err, "")
	assert.Contains(t, err.Error(), "git ls-remote "+repo+" v1.0.0: "+noAccess)
}

func TestClone_MissingVersion_OneLine(t *testing.T) {
	bare := initBareRepo(t)
	dest := filepath.Join(t.TempDir(), "pkg")

	_, err := packages.NewGitClient().Clone(bare, "v9.9.9", dest)

	assertOneLineGitError(t, err, dest)
	assert.EqualError(t, err, "git clone "+bare+`: version "v9.9.9" not found: the repository exists but has no tag or branch with that name`)
}

func TestFetchSHA_MissingVersion_OneLine(t *testing.T) {
	bare := initBareRepo(t)

	_, err := packages.NewGitClient().FetchSHA(bare, "v9.9.9")

	assertOneLineGitError(t, err, "")
	assert.EqualError(t, err, "git ls-remote "+bare+` v9.9.9: version "v9.9.9" not found: the repository exists but has no tag or branch with that name`)
}

func TestEmptyRepo_NoDefaultBranch_OneLine(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "empty.git")
	run(t, "git", "init", "--bare", bare)
	dest := filepath.Join(t.TempDir(), "pkg")
	git := packages.NewGitClient()

	_, err := git.FetchSHA(bare, "")
	assertOneLineGitError(t, err, "")
	assert.Contains(t, err.Error(), "default branch not found")
	assert.NotContains(t, err.Error(), `""`)

	_, err = git.Clone(bare, "", dest)
	assertOneLineGitError(t, err, dest)
	assert.Contains(t, err.Error(), "git clone "+bare+": ")
}

// The fake ssh fails the way ssh does when the server does not answer, so no
// network is needed.
func TestUnreachableSSHHost_NamesHost(t *testing.T) {
	ssh := filepath.Join(t.TempDir(), "ssh")
	require.NoError(t, os.WriteFile(ssh, []byte("#!/bin/sh\necho 'ssh: connect to host example.invalid port 22: Connection refused' >&2\nexit 255\n"), 0o755))
	t.Setenv("GIT_SSH_COMMAND", ssh)
	git := packages.NewGitClient()

	for _, url := range []string{"git@example.invalid:acme/lib.git", "ssh://git@example.invalid/acme/lib.git"} {
		_, err := git.FetchSHA(url, "v1")
		assert.EqualError(t, err, "git ls-remote "+url+" v1: host example.invalid is unreachable")

		_, err = git.Clone(url, "v1", filepath.Join(t.TempDir(), "pkg"))
		assert.EqualError(t, err, "git clone "+url+": host example.invalid is unreachable")
	}
}

func TestErrors_HideURLCredentials(t *testing.T) {
	t.Setenv("no_proxy", "*")
	t.Setenv("NO_PROXY", "*")
	git := packages.NewGitClient()

	// Port 1 on the loopback interface refuses the connection.
	for _, url := range []string{
		"http://user:s3cret@127.0.0.1:1/acme/lib.git",
		"http://s3cret@127.0.0.1:1/acme/lib.git",
		"http://user:s3'cret@127.0.0.1:1/acme/lib.git",
		`http://user:s3"cret@127.0.0.1:1/acme/lib.git`,
		"http://user:s3@cret@127.0.0.1:1/acme/lib.git",
	} {
		dest := filepath.Join(t.TempDir(), "pkg")
		_, cloneErr := git.Clone(url, "", dest)
		_, fetchErr := git.FetchSHA(url, "")
		for _, err := range []error{cloneErr, fetchErr} {
			assertOneLineGitError(t, err, dest)
			assert.NotContains(t, err.Error(), "cret")
			assert.Contains(t, err.Error(), "http://127.0.0.1:1/acme/lib.git")
		}
	}
}

func TestErrors_KeepAtSignInPath(t *testing.T) {
	t.Setenv("no_proxy", "*")
	t.Setenv("NO_PROXY", "*")
	git := packages.NewGitClient()
	const want = "http://127.0.0.1:1/a@v1.git"

	for _, url := range []string{want, "http://user:s3cret@127.0.0.1:1/a@v1.git"} {
		_, cloneErr := git.Clone(url, "", filepath.Join(t.TempDir(), "pkg"))
		_, fetchErr := git.FetchSHA(url, "v1")
		require.Error(t, cloneErr)
		require.Error(t, fetchErr)
		assert.Contains(t, cloneErr.Error(), "git clone "+want+": ")
		assert.Contains(t, fetchErr.Error(), "git ls-remote "+want+" v1: ")
		assert.NotContains(t, cloneErr.Error()+fetchErr.Error(), "s3cret")
	}
}

func TestClone_NonEmptyDestination_OneLine(t *testing.T) {
	bare := initBareRepo(t)
	dest := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dest, "file"), nil, 0o644))

	_, err := packages.NewGitClient().Clone(bare, "", dest)

	assertOneLineGitError(t, err, dest)
	assert.EqualError(t, err, "git clone "+bare+": destination path 'the destination directory' already exists and is not an empty directory.")
}
