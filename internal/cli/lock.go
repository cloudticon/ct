package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/spf13/cobra"
)

// newPackageCache returns the package cache commands use; tests replace it.
var newPackageCache = cache.Default

func newLockCmd() *cobra.Command {
	var update bool
	cmd := &cobra.Command{
		Use:   "lock [dir]",
		Short: "Pin every imported package to a commit and content hash in ct.lock",
		Long: "Bundles main.ct, resolves every package it imports (also through other packages) and writes\n" +
			"ct.lock with the commit and content hash of each, and the version of this ct. Pins already in\n" +
			"ct.lock are kept; --update re-resolves every version (moves branch pins like @master).",
		Example: "ct lock\nct lock ./deploy --update",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			return runLock(cmd, dir, update)
		},
	}
	cmd.Flags().BoolVar(&update, "update", false, "re-resolve every package version instead of keeping existing pins")
	return cmd
}

func init() {
	rootCmd.AddCommand(newLockCmd())
}

func runLock(cmd *cobra.Command, dir string, update bool) error {
	entry := filepath.Join(dir, "main.ct")
	if _, err := os.Stat(entry); err != nil {
		return usageError(cmd, fmt.Errorf("entry point not found: %s", entry))
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	var old *lock.File
	if !update {
		if old, err = lock.Read(absDir); err != nil {
			return err
		}
	}
	c, err := newPackageCache()
	if err != nil {
		return err
	}

	var mu sync.Mutex
	pins := map[string]lock.Package{}
	tr := engine.NewTranspiler(absDir)
	tr.Resolve = func(url string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if pin, ok := pins[url]; ok {
			return c.ResolveCommit(url, pin.Commit, true)
		}
		pin, dir, err := pinPackage(c, url, old.Find(url))
		if err != nil {
			return "", err
		}
		pins[url] = pin
		return dir, nil
	}
	if _, err := tr.Bundle(entry); err != nil {
		return err
	}

	f := &lock.File{CT: version}
	for _, p := range pins {
		f.Packages = append(f.Packages, p)
	}
	if err := f.Write(absDir); err != nil {
		return fmt.Errorf("writing %s: %w", lock.FileName, err)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "wrote %s with %d package(s)\n", filepath.Join(dir, lock.FileName), len(f.Packages))
	return nil
}

// pinPackage returns the pin for url: the existing one (its content checked
// against its hash) or a fresh fetch of the url's version.
func pinPackage(c *cache.Cache, url string, existing *lock.Package) (lock.Package, string, error) {
	if existing != nil {
		dir, err := c.ResolveCommit(url, existing.Commit, true)
		if err != nil {
			return lock.Package{}, "", err
		}
		hash, err := lock.HashDir(dir)
		if err != nil {
			return lock.Package{}, "", err
		}
		if hash != existing.Hash {
			return lock.Package{}, "", diag.List{{
				Code:    diag.CodePackageHashMismatch,
				Message: fmt.Sprintf("package %s at commit %s does not match its pinned hash", url, existing.Commit),
				Hint:    "run `ct lock --update` to pin the package's current content",
			}}
		}
		return *existing, dir, nil
	}
	dir, commit, err := c.Fetch(url)
	if err != nil {
		return lock.Package{}, "", err
	}
	hash, err := lock.HashDir(dir)
	if err != nil {
		return lock.Package{}, "", err
	}
	return lock.Package{URL: url, Commit: commit, Hash: hash}, dir, nil
}

// lockResolver prepares the package resolution of a render of the project in
// absDir according to ct.lock and the --locked/--offline flags. It returns a
// nil resolver when none of them applies (no lock, no vendor/, no flags),
// so the transpiler keeps resolving by version, --no-cache included.
func lockResolver(absDir string, opts templateOpts) (*lock.Resolver, error) {
	f, err := lock.Read(absDir)
	if err != nil {
		return nil, err
	}
	if opts.locked {
		if f == nil {
			return nil, diag.List{{
				Code:    diag.CodeLockMismatch,
				Message: fmt.Sprintf("--locked: %s not found in %s", lock.FileName, absDir),
				Hint:    "run `ct lock` to create it",
			}}
		}
		if err := lock.CheckVersion(f, version); err != nil {
			return nil, err
		}
	}
	c, _ := newPackageCache() // a vendored project needs no cache
	r := lock.NewResolver(absDir, c, f, lock.Options{Locked: opts.locked, Offline: opts.offline})
	if f == nil && !opts.locked && !opts.offline && !r.Vendored() {
		return nil, nil
	}
	return r, nil
}

// checkUnusedPins fails a --locked render whose ct.lock pins packages that
// nothing imports: the lock is stale and `ct lock` would change it.
func checkUnusedPins(r *lock.Resolver, opts templateOpts) error {
	if r == nil || !opts.locked {
		return nil
	}
	unused := r.Unused()
	if len(unused) == 0 {
		return nil
	}
	var list diag.List
	for _, u := range unused {
		list = append(list, diag.Diagnostic{
			Code:    diag.CodeLockMismatch,
			Message: fmt.Sprintf("%s pins %s, which nothing imports", lock.FileName, u),
			Hint:    "run `ct lock` to drop it",
		})
	}
	return list
}
