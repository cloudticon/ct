package lock

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
)

// VendorDir is where `ct vendor` puts a package's dependencies, inside the
// package.
const VendorDir = "vendor"

// VendorMarker is the file `ct vendor` writes into vendor/: only a vendor
// directory holding it switches a project to vendored resolution, and only
// such a directory is replaced by `ct vendor` (a Go vendor/ is left alone).
const VendorMarker = ".ct-vendor"

// VendoredMarker is the file `ct vendor -o` writes at the root of its
// output, marking the directory as one ct may replace.
const VendoredMarker = ".ct-vendored"

// IsVendorDir reports whether dir is a vendor directory ct wrote.
func IsVendorDir(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, VendorMarker))
	return err == nil && !info.IsDir()
}

// Options select how strictly imports must follow ct.lock.
type Options struct {
	// Locked: every import must be pinned in ct.lock (and, checked by the
	// caller after bundling, every pin must be used).
	Locked bool
	// Offline: never download; use vendored packages or the cache only.
	Offline bool
	// IgnoreVendor resolves from the cache even when the project has a
	// vendor/ directory (what `ct vendor` does to refill it).
	IgnoreVendor bool
}

// Resolver maps package URLs to directories for the bundler:
//
//   - a project with a vendor/ directory resolves only from it, and every
//     import needs a pin whose hash the vendored copy must match;
//   - otherwise a pinned import resolves to its commit in the cache
//     (downloaded unless Offline), hash checked;
//   - an unpinned import fails with Locked, comes from the cache only with
//     Offline, and is resolved by its version otherwise.
type Resolver struct {
	projectDir string
	cache      *cache.Cache
	file       *File
	opts       Options

	mu       sync.Mutex
	resolved map[string]string
	verified map[string]bool
}

// NewResolver returns a resolver for the project in projectDir; f may be nil.
func NewResolver(projectDir string, c *cache.Cache, f *File, opts Options) *Resolver {
	return &Resolver{projectDir: projectDir, cache: c, file: f, opts: opts,
		resolved: map[string]string{}, verified: map[string]bool{}}
}

// Vendored reports whether the project resolves from its vendor directory.
func (r *Resolver) Vendored() bool {
	if r.opts.IgnoreVendor {
		return false
	}
	return IsVendorDir(filepath.Join(r.projectDir, VendorDir))
}

// Resolve returns the directory of the package at url. Errors are diag.List.
func (r *Resolver) Resolve(url string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if dir, ok := r.resolved[url]; ok {
		return dir, nil
	}
	dir, err := r.resolve(url)
	if err != nil {
		return "", err
	}
	r.resolved[url] = dir
	return dir, nil
}

func (r *Resolver) resolve(url string) (string, error) {
	display := displayURL(url)
	pin := r.file.Find(url)

	if r.Vendored() {
		if pin == nil {
			return "", fail(diag.CodeLockMismatch, fmt.Sprintf("package %s is not pinned in %s", display, FileName),
				"the project is vendored: add the import with `ct lock`, then `ct vendor`")
		}
		// A selected pin shares the vendored copy of its selected version.
		ref, err := cache.ParsePackageURL(pin.ResolvedURL())
		if err != nil {
			return "", fail(diag.CodeImport, err.Error(), "")
		}
		dir := filepath.Join(r.projectDir, VendorDir, ref.CacheKey())
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return "", fail(diag.CodeLockMismatch, fmt.Sprintf("package %s is not vendored", display),
				"run `ct vendor` to copy the locked packages into vendor/")
		}
		return dir, r.verify(url, dir, pin)
	}

	if pin != nil {
		if r.cache == nil {
			return "", fail(diag.CodeImport, fmt.Sprintf("package %s: no package cache", display), "set CT_CACHE_DIR")
		}
		// A selected pin holds its selected version's commit: fetch that
		// version (an older tag need not reach the commit).
		dir, err := r.cache.ResolveCommit(pin.ResolvedURL(), pin.Commit, !r.opts.Offline)
		if err != nil {
			hint := ""
			if r.opts.Offline {
				hint = "run `ct vendor`, or render once without --offline to fill the cache"
			}
			return "", fail(diag.CodeImport, err.Error(), hint)
		}
		return dir, r.verify(url, dir, pin)
	}

	if r.opts.Locked {
		hint := "run `ct lock` to pin it"
		if r.file == nil {
			hint = "the project has no " + FileName + "; run `ct lock` to create it"
		}
		return "", fail(diag.CodeLockMismatch, fmt.Sprintf("package %s is not pinned in %s", display, FileName), hint)
	}
	if r.cache == nil {
		return "", fail(diag.CodeImport, fmt.Sprintf("package %s: no package cache", display), "set CT_CACHE_DIR")
	}
	if r.opts.Offline {
		if dir, ok := r.cache.Lookup(url); ok {
			return dir, nil
		}
		return "", fail(diag.CodeImport, fmt.Sprintf("package %s is not available offline", display),
			"run `ct vendor`, or render once without --offline to fill the cache")
	}
	dir, err := r.cache.Resolve(url)
	if err != nil {
		return "", err
	}
	return dir, nil
}

func (r *Resolver) verify(url, dir string, pin *Package) error {
	if r.verified[url] {
		return nil
	}
	got, err := HashDir(dir)
	if err != nil {
		return fail(diag.CodePackageHashMismatch, err.Error(), "")
	}
	if got != pin.Hash {
		return fail(diag.CodePackageHashMismatch,
			fmt.Sprintf("package %s does not match %s (hash %s, pinned %s)", displayURL(url), FileName, got, pin.Hash),
			"the package's files changed after it was locked; restore them (`ct vendor` again) or re-pin with `ct lock`")
	}
	r.verified[url] = true
	return nil
}

// Unused returns the pinned URLs nothing resolved, sorted.
func (r *Resolver) Unused() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	if r.file != nil {
		for _, p := range r.file.Packages {
			if _, ok := r.resolved[p.URL]; !ok {
				out = append(out, p.URL)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Resolved returns url → directory for every package resolved so far.
func (r *Resolver) Resolved() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(r.resolved))
	for k, v := range r.resolved {
		out[k] = v
	}
	return out
}

func fail(code, msg, hint string) error {
	return diag.List{{Code: code, Message: msg, Hint: hint}}
}

func displayURL(url string) string {
	if len(url) > len("https://") && url[:len("https://")] == "https://" {
		return url[len("https://"):]
	}
	return url
}

// ForProject returns the resolver of a render of the project in projectDir
// that follows f (nil when the project has no lock) and opts, or nil when
// nothing applies: no lock, no ct vendor directory, neither Locked nor
// Offline. With nil, the bundler keeps resolving every import by its version.
func ForProject(projectDir string, c *cache.Cache, f *File, opts Options) *Resolver {
	r := NewResolver(projectDir, c, f, opts)
	if f == nil && !opts.Locked && !opts.Offline && !r.Vendored() {
		return nil
	}
	return r
}

// ProjectResolve returns the package resolution of a plain render of the
// project in projectDir (no --locked, no --offline): by its ct.lock pins and
// vendor directory, so a project `ct lock` selected one version for renders
// the same everywhere. It returns nil when the project has neither.
func ProjectResolve(projectDir string, c *cache.Cache) (func(url string) (string, error), error) {
	f, err := Read(projectDir)
	if err != nil {
		return nil, err
	}
	r := ForProject(projectDir, c, f, Options{})
	if r == nil {
		return nil, nil
	}
	return r.Resolve, nil
}
