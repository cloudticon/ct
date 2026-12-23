package cache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/mod/semver"
)

type PackageRef struct {
	Host  string
	Owner string
	Repo  string
	// Dir is the slash-separated directory inside the repository that is
	// the package; "" for a whole repository.
	Dir     string
	Version string
}

var packageURLRegex = regexp.MustCompile(`^https://([^/@]+)/([^@]+)(?:@(.+))?$`)

// IsWellKnownHost reports hosts whose packages are always host/owner/repo.
// Other hosts may use vanity paths (host/repo) or nested groups
// (host/group/subgroup/repo).
func IsWellKnownHost(host string) bool {
	switch host {
	case "github.com", "gitlab.com", "bitbucket.org":
		return true
	}
	return false
}

var (
	hostRe    = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*(:[0-9]+)?$`)
	segmentRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	versionRe = regexp.MustCompile(`^[A-Za-z0-9_.+-]+(/[A-Za-z0-9_.+-]+)*$`)
)

func ParsePackageURL(rawURL string) (*PackageRef, error) {
	invalid := fmt.Errorf("invalid package URL: %s (expected https://host/owner/repo[@version])", rawURL)
	m := packageURLRegex.FindStringSubmatch(rawURL)
	if m == nil || !hostRe.MatchString(m[1]) {
		return nil, invalid
	}
	segments := strings.Split(m[2], "/")
	for _, s := range segments {
		if !segmentRe.MatchString(s) || s == "." || s == ".." {
			return nil, invalid
		}
	}
	if IsWellKnownHost(m[1]) && len(segments) < 2 {
		return nil, invalid
	}
	// A directory package (host/owner/repo/dir@version) needs a version:
	// without one the tag cannot be told from the repository's own.
	dir := ""
	if IsWellKnownHost(m[1]) && len(segments) > 2 {
		if m[3] == "" {
			return nil, invalid
		}
		dir = strings.Join(segments[2:], "/")
		segments = segments[:2]
	}
	// Versions are git refs: they may contain '/' (feature/x) but never '..'
	// or a leading '-', which would also let them escape the cache directory
	// or pass for a git option.
	if v := m[3]; v != "" && (!versionRe.MatchString(v) || strings.Contains(v, "..") || strings.HasPrefix(v, "-")) {
		return nil, fmt.Errorf("invalid version %q in package URL %s", v, rawURL)
	}
	last := len(segments) - 1
	return &PackageRef{
		Host:    m[1],
		Owner:   strings.Join(segments[:last], "/"),
		Repo:    segments[last],
		Dir:     dir,
		Version: m[3],
	}, nil
}

func (r *PackageRef) CacheKey() string {
	version := r.Version
	if version == "" {
		version = "_default"
	}
	// Keep branch names like feature/x in one directory.
	version = strings.ReplaceAll(version, "/", "%2F")
	return filepath.Join(r.Host, r.Owner, r.repoDir()+"@"+version)
}

// repoDir is the repository name followed by the package directory.
func (r *PackageRef) repoDir() string {
	return path.Join(r.Repo, r.Dir)
}

// GitRef is the ref to clone: the tag <dir>/<version> for a directory
// package at a semver version (Go modules style), else the version itself
// (a branch or commit, or "" for the default branch).
func (r *PackageRef) GitRef() string {
	if r.Dir != "" && semver.IsValid(r.Version) {
		return r.Dir + "/" + r.Version
	}
	return r.Version
}

// Module is the package address without a version: host/owner/repo[/dir].
func (r *PackageRef) Module() string {
	return path.Join(r.Host, r.Owner, r.repoDir())
}

// WithVersion returns a copy of the ref at another version.
func (r *PackageRef) WithVersion(v string) *PackageRef {
	c := *r
	c.Version = v
	return &c
}

// URL is the package address as an import URL.
func (r *PackageRef) URL() string {
	return "https://" + r.Display()
}

// Cache is a package cache rooted at Dir. The zero value is not usable;
// use Default or set Dir.
type Cache struct {
	Dir string
	// Fetcher downloads a package into an empty directory: the commit
	// given, or the ref's version when commit is "". It returns the commit
	// it fetched. nil means git.
	Fetcher func(ref *PackageRef, commit, dir string) (string, error)
}

// Default is the cache in $CT_CACHE_DIR, or ~/.ct/cache when that is unset.
// The environment is read on every call, so tests and callers can change it.
func Default() (*Cache, error) {
	if dir := os.Getenv("CT_CACHE_DIR"); dir != "" {
		return &Cache{Dir: dir}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil, fmt.Errorf("no package cache directory: set CT_CACHE_DIR (the home directory is unknown)")
	}
	return &Cache{Dir: filepath.Join(home, ".ct", "cache")}, nil
}

// PackageDir is where a package lives in the cache. It refuses paths that
// would land outside the cache directory.
func (c *Cache) PackageDir(ref *PackageRef) (string, error) {
	return c.keyDir(ref, ref.CacheKey())
}

func (c *Cache) keyDir(ref *PackageRef, key string) (string, error) {
	if c == nil || c.Dir == "" {
		return "", errors.New("package cache directory is not set")
	}
	cacheBase := c.Dir
	dir := filepath.Join(cacheBase, key)
	if rel, err := filepath.Rel(cacheBase, dir); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("package %s resolves outside the cache directory", ref.GitURL())
	}
	return dir, nil
}

// Display is the package address as users write it in imports, without the
// scheme: github.com/owner/repo[/dir]@version.
func (r *PackageRef) Display() string {
	s := r.Module()
	if r.Version != "" {
		s += "@" + r.Version
	}
	return s
}

func (r *PackageRef) GitURL() string {
	return "https://" + path.Join(r.Host, r.Owner, r.Repo) + ".git"
}

// CacheDir is the directory of the default cache.
func CacheDir() (string, error) {
	c, err := Default()
	if err != nil {
		return "", err
	}
	return c.Dir, nil
}

// Resolve resolves a package in the default cache.
func Resolve(rawURL string) (string, error) {
	c, err := Default()
	if err != nil {
		return "", err
	}
	return c.Resolve(rawURL)
}

// Invalidate removes a package from the default cache.
func Invalidate(rawURL string) error {
	c, err := Default()
	if err != nil {
		return err
	}
	return c.Invalidate(rawURL)
}

// Resolve returns the local directory for a cached package.
// If the package is not cached, it is downloaded first.
func (c *Cache) Resolve(rawURL string) (string, error) {
	ref, err := ParsePackageURL(rawURL)
	if err != nil {
		return "", err
	}

	pkgDir, err := c.PackageDir(ref)
	if err != nil {
		return "", err
	}

	if dirHasFiles(pkgDir) {
		return pkgDir, nil
	}

	fetch := c.Fetcher
	if fetch == nil {
		fetch = cloneOnly
	}
	err = c.install(ref, func(tmp string) (string, error) {
		_, err := fetch(ref, "", tmp)
		return pkgDir, err
	})
	if err != nil {
		return "", fmt.Errorf("cannot download package %s: %w", ref.Display(), err)
	}

	return pkgDir, nil
}

// Invalidate removes cached package directory for the provided package URL.
func (c *Cache) Invalidate(rawURL string) error {
	ref, err := ParsePackageURL(rawURL)
	if err != nil {
		return err
	}

	pkgDir, err := c.PackageDir(ref)
	if err != nil {
		return err
	}
	return os.RemoveAll(pkgDir)
}

// Limits on downloading one package: a hung or huge clone fails instead of
// blocking a render or filling the disk.
var (
	CloneTimeout          = 2 * time.Minute
	MaxPackageBytes int64 = 256 << 20
	// gitCommand is the git binary; tests replace it with a fake.
	gitCommand = "git"
)

const sizeCheckInterval = 200 * time.Millisecond

// cloneFn fetches a package into an empty directory. Tests replace it.
var cloneFn = func(ref *PackageRef, dir string) error {
	args := []string{"clone", "--depth", "1"}
	if gitRef := ref.GitRef(); gitRef != "" {
		args = append(args, "--branch", gitRef)
	}
	args = append(args, ref.GitURL(), dir)
	out, err := runGit(dir, args...)
	if err != nil {
		var limit *limitError
		if errors.As(err, &limit) {
			return limit
		}
		return errors.New(cloneFailureReason(ref, dir, out, err))
	}
	return nil
}

// limitError is a git run stopped by CloneTimeout or MaxPackageBytes.
type limitError struct{ msg string }

func (e *limitError) Error() string { return e.msg }

// runGit runs git with CloneTimeout and stops it once watchDir grows past
// MaxPackageBytes. It returns git's combined output.
func runGit(watchDir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), CloneTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, gitCommand, args...)
	// Fail instead of waiting for a credential prompt nobody may answer
	// (CI, AI agents); credential helpers still work.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	// A killed git may leave children holding the output pipe open.
	cmd.WaitDelay = time.Second

	var tooLarge atomic.Bool
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(sizeCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if dirSize(watchDir) > MaxPackageBytes {
					tooLarge.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	out, err := cmd.CombinedOutput()
	close(done)
	switch {
	case tooLarge.Load() || (err == nil && dirSize(watchDir) > MaxPackageBytes):
		return string(out), &limitError{fmt.Sprintf("package is larger than %d MiB", MaxPackageBytes>>20)}
	case ctx.Err() == context.DeadlineExceeded:
		return string(out), &limitError{fmt.Sprintf("git did not finish within %v", CloneTimeout)}
	}
	return string(out), err
}

// dirSize sums the sizes of the regular files under dir.
func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// cloneFailureReason is GitFailureReason for a package of the cache.
func cloneFailureReason(ref *PackageRef, dir, out string, err error) string {
	return GitFailureReason(ref.Host, ref.GitRef(), dir, out, err)
}

// GitFailureReason turns git's multi-line output (which names temporary
// directories) into a one-line cause: unreachable host, no such repository,
// no such version or no access. host and version are the ones git was asked
// for; dir is the directory git wrote to, "" when it wrote to none.
func GitFailureReason(host, version, dir, out string, err error) string {
	low := strings.ToLower(out)
	switch {
	case strings.Contains(low, "remote branch") && strings.Contains(low, "not found"):
		return VersionNotFoundReason(version)
	case strings.Contains(low, "could not resolve host"),
		strings.Contains(low, "ssh: connect to host"):
		return fmt.Sprintf("host %s is unreachable", host)
	case strings.Contains(low, "authentication failed"),
		strings.Contains(low, "could not read username"),
		strings.Contains(low, "permission denied"),
		strings.Contains(low, "access denied"),
		strings.Contains(low, "error: 403"),
		strings.Contains(low, "does not appear to be a git repository"),
		strings.Contains(low, "could not read from remote repository"):
		return "repository not found or access denied (check the name; private repositories need git credentials for https, e.g. `gh auth setup-git`)"
	case strings.Contains(low, "not found"), strings.Contains(low, "does not exist"):
		return "repository not found (check the owner and repository name)"
	}
	last := ""
	for _, line := range strings.Split(out, "\n") {
		if l := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "fatal:")); l != "" {
			last = l
		}
	}
	if last == "" {
		last = err.Error()
	}
	if dir != "" {
		last = strings.ReplaceAll(last, dir, "the cache")
	}
	return strings.Join(strings.Fields(last), " ")
}

// VersionNotFoundReason is the cause reported when a repository has no tag or
// branch named version; "" stands for the default branch.
func VersionNotFoundReason(version string) string {
	if version == "" {
		return "default branch not found: the repository exists but has no commits on it"
	}
	return fmt.Sprintf("version %q not found: the repository exists but has no tag or branch with that name", version)
}

func dirHasFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func (c *Cache) commitDir(ref *PackageRef, commit string) (string, error) {
	if !commitRe.MatchString(commit) {
		return "", fmt.Errorf("invalid commit %q for %s", commit, ref.Display())
	}
	return c.keyDir(ref, filepath.Join(ref.Host, ref.Owner, ref.repoDir()+"@"+commit))
}

func (c *Cache) fetcher() func(*PackageRef, string, string) (string, error) {
	if c.Fetcher != nil {
		return c.Fetcher
	}
	return gitFetch
}

// Fetch downloads the package's version afresh and stores it under the
// commit it resolved to (host/owner/repo@<commit>), which never changes
// afterwards. It returns that directory and the commit.
func (c *Cache) Fetch(rawURL string) (dir, commit string, err error) {
	ref, err := ParsePackageURL(rawURL)
	if err != nil {
		return "", "", err
	}
	err = c.install(ref, func(tmp string) (string, error) {
		got, err := c.fetcher()(ref, "", tmp)
		if err != nil {
			return "", err
		}
		commit = got
		return c.commitDir(ref, got)
	})
	if err != nil {
		return "", "", fmt.Errorf("cannot download package %s: %w", ref.Display(), err)
	}
	dir, err = c.commitDir(ref, commit)
	return dir, commit, err
}

// ResolveCommit returns the directory of the package at commit, downloading
// that commit first when it is not cached and download is true.
func (c *Cache) ResolveCommit(rawURL, commit string, download bool) (string, error) {
	ref, err := ParsePackageURL(rawURL)
	if err != nil {
		return "", err
	}
	dir, err := c.commitDir(ref, commit)
	if err != nil {
		return "", err
	}
	if dirHasFiles(dir) {
		return dir, nil
	}
	if !download {
		return "", fmt.Errorf("package %s at commit %s is not in the cache", ref.Display(), commit)
	}
	err = c.install(ref, func(tmp string) (string, error) {
		got, err := c.fetcher()(ref, commit, tmp)
		if err != nil {
			return "", err
		}
		if got != commit {
			return "", fmt.Errorf("asked for commit %s, got %s", commit, got)
		}
		return dir, nil
	})
	if err != nil {
		return "", fmt.Errorf("cannot download package %s at commit %s: %w", ref.Display(), commit, err)
	}
	return dir, nil
}

// Lookup returns the cached directory of the package's version without
// touching the network.
func (c *Cache) Lookup(rawURL string) (string, bool) {
	ref, err := ParsePackageURL(rawURL)
	if err != nil {
		return "", false
	}
	dir, err := c.PackageDir(ref)
	if err != nil || !dirHasFiles(dir) {
		return "", false
	}
	return dir, true
}

// install fills a temporary directory with fill, which returns the final
// directory, and renames it into place; an existing complete entry wins.
func (c *Cache) install(ref *PackageRef, fill func(tmp string) (string, error)) error {
	if c == nil || c.Dir == "" {
		return errors.New("package cache directory is not set")
	}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return fmt.Errorf("creating cache directory: %w", err)
	}
	tmpDir, err := os.MkdirTemp(c.Dir, ".download-*")
	if err != nil {
		return fmt.Errorf("creating temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	dest, err := fill(tmpDir)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(tmpDir, ".git")); err != nil {
		return fmt.Errorf("removing .git: %w", err)
	}
	if dirHasFiles(dest) {
		return nil
	}
	src := tmpDir
	if ref.Dir != "" {
		src = filepath.Join(tmpDir, filepath.FromSlash(ref.Dir))
		if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
			return fmt.Errorf("directory %q not found in %s at %s", ref.Dir, ref.GitURL(), ref.GitRef())
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	_ = os.Remove(dest)
	if err := os.Rename(src, dest); err != nil && !dirHasFiles(dest) {
		return fmt.Errorf("installing %s into cache: %w", ref.Display(), err)
	}
	return nil
}

// cloneOnly clones the package's ref into dir without reading the commit.
func cloneOnly(ref *PackageRef, _, dir string) (string, error) {
	return "", cloneFn(ref, dir)
}

// gitFetch is the git implementation of Cache.Fetcher.
func gitFetch(ref *PackageRef, commit, dir string) (string, error) {
	if commit == "" {
		if err := cloneFn(ref, dir); err != nil {
			return "", err
		}
	} else {
		steps := [][]string{
			{"init", "-q", dir},
			{"-C", dir, "fetch", "-q", "--depth", "1", ref.GitURL(), commit},
			{"-C", dir, "checkout", "-q", "--detach", "FETCH_HEAD"},
		}
		for _, args := range steps {
			if out, err := runGit(dir, args...); err != nil {
				var limit *limitError
				if errors.As(err, &limit) {
					return "", limit
				}
				return "", errors.New(cloneFailureReason(ref, dir, out, err))
			}
		}
	}
	out, err := runGit(dir, "-C", dir, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("reading the commit of %s: %v", ref.Display(), err)
	}
	return strings.TrimSpace(out), nil
}
