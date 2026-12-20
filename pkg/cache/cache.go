package cache

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

type PackageRef struct {
	Host    string
	Owner   string
	Repo    string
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
	if IsWellKnownHost(m[1]) && len(segments) != 2 {
		return nil, invalid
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
	return filepath.Join(r.Host, r.Owner, r.Repo+"@"+version)
}

// Cache is a package cache rooted at Dir. The zero value is not usable;
// use Default or set Dir.
type Cache struct {
	Dir string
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
// scheme: github.com/owner/repo@version.
func (r *PackageRef) Display() string {
	s := path.Join(r.Host, r.Owner, r.Repo)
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

	if err := download(ref, pkgDir); err != nil {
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

// cloneFn fetches a package into an empty directory. Tests replace it.
var cloneFn = func(ref *PackageRef, dir string) error {
	args := []string{"clone", "--depth", "1"}
	if ref.Version != "" {
		args = append(args, "--branch", ref.Version)
	}
	args = append(args, ref.GitURL(), dir)

	cmd := exec.Command("git", args...)
	// Fail instead of waiting for a credential prompt nobody may answer
	// (CI, AI agents); credential helpers still work.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New(cloneFailureReason(ref, dir, string(out), err))
	}
	return nil
}

// cloneFailureReason turns git's multi-line output (which names temporary
// directories) into a one-line cause: no such repository, no such version or
// no access.
func cloneFailureReason(ref *PackageRef, dir, out string, err error) string {
	low := strings.ToLower(out)
	switch {
	case strings.Contains(low, "remote branch") && strings.Contains(low, "not found"):
		return fmt.Sprintf("version %q not found: the repository exists but has no tag or branch with that name", ref.Version)
	case strings.Contains(low, "could not resolve host"):
		return fmt.Sprintf("host %s is unreachable", ref.Host)
	case strings.Contains(low, "authentication failed"),
		strings.Contains(low, "could not read username"),
		strings.Contains(low, "permission denied"),
		strings.Contains(low, "access denied"),
		strings.Contains(low, "error: 403"):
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
	last = strings.ReplaceAll(last, dir, "the cache")
	return strings.Join(strings.Fields(last), " ")
}

// download clones into a temporary sibling of destDir and renames it into
// place, so an interrupted or failed clone never leaves a half-filled cache
// entry that later runs would trust.
func download(ref *PackageRef, destDir string) error {
	parent := filepath.Dir(destDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("creating cache directory: %w", err)
	}
	tmpDir, err := os.MkdirTemp(parent, ".download-*")
	if err != nil {
		return fmt.Errorf("creating temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if err := cloneFn(ref, tmpDir); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(tmpDir, ".git")); err != nil {
		return fmt.Errorf("removing .git: %w", err)
	}

	// An empty directory left behind by an older ct would block the rename.
	if !dirHasFiles(destDir) {
		_ = os.Remove(destDir)
	}
	if err := os.Rename(tmpDir, destDir); err != nil {
		if dirHasFiles(destDir) {
			return nil // a concurrent ct run finished the same download first
		}
		return fmt.Errorf("installing %s into cache: %w", ref.GitURL(), err)
	}
	return nil
}

func dirHasFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}
