package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
)

// newPackageCache returns the package cache commands use; tests replace it.
var newPackageCache = cache.Default

func newLockCmd() *cobra.Command {
	var update bool
	cmd := &cobra.Command{
		Use:   "lock [dir]",
		Short: "Pin every imported package to a commit and content hash in ct.lock",
		Long: "Bundles main.ct, resolves every package it imports (also through other packages) and writes\n" +
			"ct.lock with the commit and content hash of each, and the version of this ct. A package imported\n" +
			"at several versions is pinned to the highest semver version everywhere (\"selected\"). Pins already in\n" +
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

	pins, err := lockPins(c, entry, absDir, old)
	if err != nil {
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

// maxSelectRounds bounds how often lockPins re-bundles while the selected
// versions keep moving (each round can only raise them).
const maxSelectRounds = 10

// fetchedPin is a package fetched (or taken from the old lock) at its own
// version, and its directory.
type fetchedPin struct {
	pin lock.Package
	dir string
}

// lockPins bundles entry and pins every package URL it imports. When one
// package (module) is imported at several versions, every URL of it is
// pinned to the highest one (lock.Select): the pin keeps the requested URL,
// records the version in Selected and holds that version's commit and hash,
// so every import of the package loads one directory. Selecting a version
// can bring in new imports, so it bundles again until the selection is
// stable; requested URLs accumulate across rounds, so selections only rise.
// Every resolved URL is fetched at most once.
func lockPins(c *cache.Cache, entry, absDir string, old *lock.File) (map[string]lock.Package, error) {
	var mu sync.Mutex
	requested := map[string]bool{}
	fetched := map[string]fetchedPin{}
	// Without --update, the first attempt starts from the old lock's
	// selections, so its pins are kept and a warm cache needs no network.
	seedURLs := oldSelections(old)
	seeded := len(seedURLs) > 0
	selected := map[string]string{}
	for m, u := range seedURLs {
		selected[m] = mustVersion(u)
	}

	for round := 1; ; round++ {
		pins := map[string]lock.Package{}
		deselected := map[string]bool{} // modules with a URL resolved to another version
		tr := engine.NewTranspiler(absDir)
		tr.Resolve = func(url string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			requested[url] = true
			resolved, sel := url, ""
			if ref, err := cache.ParsePackageURL(url); err == nil {
				if v, ok := selected[ref.Module()]; ok && v != ref.Version {
					resolved, sel = ref.WithVersion(v).URL(), v
					deselected[ref.Module()] = true
				}
			}
			fp, ok := fetched[resolved]
			if !ok {
				pin, dir, err := pinPackage(c, resolved, oldPin(old, resolved))
				if err != nil {
					return "", err
				}
				fp = fetchedPin{pin: pin, dir: dir}
				fetched[resolved] = fp
			}
			pins[url] = lock.Package{URL: url, Commit: fp.pin.Commit, Hash: fp.pin.Hash, Selected: sel}
			return fp.dir, nil
		}
		_, bundleErr := tr.Bundle(entry)

		if seeded {
			// Under the seed, deselected versions are never loaded, so what
			// they imported is known only from the old lock: a selection of
			// module M still counts as requested while a URL of another
			// module is deselected (it may be the one that asked for it).
			for m, u := range seedURLs {
				for d := range deselected {
					if d != m {
						requested[u] = true
						break
					}
				}
			}
		}
		next, err := lock.Select(mapKeys(requested))
		if err != nil {
			return nil, err
		}
		if seeded {
			seeded = false
			if !covers(next, selected) {
				// The imports changed and the seed does not hold; requests
				// made under it may come from versions no longer selected.
				// Start again without it, with a full budget of rounds.
				clear(requested)
				selected = map[string]string{}
				round = 0
				continue
			}
		}
		moving := changedModules(selected, next)
		if len(moving) == 0 {
			if bundleErr != nil {
				return nil, bundleErr
			}
			return pins, nil
		}
		// Before the selection is stable, two versions of a package are
		// expected; anything else is a real failure.
		if bundleErr != nil && !onlyVersionConflicts(bundleErr) {
			return nil, bundleErr
		}
		if round == maxSelectRounds {
			return nil, fmt.Errorf("selecting package versions did not settle after %d rounds; still moving: %s",
				maxSelectRounds, strings.Join(moving, ", "))
		}
		selected = next
	}
}

// covers reports whether next selects every module of seed at the seed's
// version or higher.
func covers(next, seed map[string]string) bool {
	for m, v := range seed {
		n, ok := next[m]
		if !ok || semver.Compare(n, v) < 0 {
			return false
		}
	}
	return true
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// mustVersion returns the version of a URL from oldSelections (which only
// returns URLs that parse).
func mustVersion(url string) string {
	ref, _ := cache.ParsePackageURL(url)
	return ref.Version
}

// oldPin returns the old lock's pin whose content is url's version: its own
// pin, or a pin selected to that version, as a pin of url.
func oldPin(old *lock.File, url string) *lock.Package {
	if old == nil {
		return nil
	}
	for _, p := range old.Packages {
		if p.ResolvedURL() == url {
			return &lock.Package{URL: url, Commit: p.Commit, Hash: p.Hash}
		}
	}
	return nil
}

// oldSelections returns module → URL of the selected version for the old
// lock's selected pins.
func oldSelections(old *lock.File) map[string]string {
	sel := map[string]string{}
	if old == nil {
		return sel
	}
	for _, p := range old.Packages {
		if p.Selected == "" {
			continue
		}
		if ref, err := cache.ParsePackageURL(p.URL); err == nil {
			sel[ref.Module()] = p.ResolvedURL()
		}
	}
	return sel
}

// changedModules returns the modules whose selected version differs between
// a and b, sorted.
func changedModules(a, b map[string]string) []string {
	var out []string
	for m, v := range b {
		if a[m] != v {
			out = append(out, m)
		}
	}
	for m := range a {
		if _, ok := b[m]; !ok {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

func onlyVersionConflicts(err error) bool {
	var list diag.List
	if !errors.As(err, &list) || len(list) == 0 {
		return false
	}
	for _, d := range list {
		if d.Code != diag.CodeVersionConflict {
			return false
		}
	}
	return true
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
