package cli

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/cloudticon/ct/pkg/packages"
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
// versions keep moving (each round can only raise them). A variable so a
// test can reach the bound with a small graph.
var maxSelectRounds = 10

// fetchedPin is a package fetched (or taken from the old lock) at its own
// version, and its directory.
type fetchedPin struct {
	pin lock.Package
	dir string
	// fromSelected: taken from an old pin selected to this version, which
	// only a seeded attempt may use.
	fromSelected bool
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
	// importers: url → who asked for it (packages.NameImporters) → the
	// last round that asked, so ct lock's conflicts name them.
	importers := map[string]map[string]int{}
	fetched := map[string]fetchedPin{}
	// Without --update, the first attempt bundles under the old lock's
	// selections. If it requests exactly the URLs the old lock pins, the
	// project did not change and the old pins come back as they are (no
	// network on a warm cache). Otherwise the seed is discarded and the
	// selection runs from scratch, as for a new lock.
	seeded := len(oldSelections(old)) > 0
	selected := oldSelections(old)

	for round := 1; ; round++ {
		pins := map[string]lock.Package{}
		tr := engine.NewTranspiler(absDir)
		tr.Resolve = func(url string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			requested[url] = true
			resolved, sel := url, ""
			if ref, err := cache.ParsePackageURL(url); err == nil {
				if v, ok := selected[ref.Module()]; ok && v != ref.Version {
					resolved, sel = ref.WithVersion(v).URL(), v
				}
			}
			fp, ok := fetched[resolved]
			if !ok {
				existing, fromSelected := ownPin(old, resolved), false
				if existing == nil && seeded {
					existing = oldPin(old, resolved)
					fromSelected = existing != nil
				}
				pin, dir, err := pinPackage(c, resolved, existing)
				if err != nil {
					return "", err
				}
				fp = fetchedPin{pin: pin, dir: dir, fromSelected: fromSelected}
				fetched[resolved] = fp
			}
			pins[url] = lock.Package{URL: url, Commit: fp.pin.Commit, Hash: fp.pin.Hash, Selected: sel}
			return fp.dir, nil
		}
		_, bundleErr := tr.Bundle(entry)
		recordImporters(importers, tr.Requests(), fetched, round)

		if seeded {
			seeded = false
			if sameURLs(requested, old) {
				if bundleErr != nil {
					return nil, bundleErr
				}
				return pins, nil
			}
			// The imports changed: start again without the seed, with a
			// full budget of rounds.
			clear(requested)
			clear(importers)
			maps.DeleteFunc(fetched, func(_ string, fp fetchedPin) bool { return fp.fromSelected })
			selected = map[string]string{}
			round = 0
			continue
		}

		next, err := lock.Select(selectRequests(requested, importers, round))
		if err != nil {
			return nil, err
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

// recordImporters notes, for every import of the round's bundle, who asked
// for it: the package version whose directory holds the importing file
// (named by the URL that was fetched into it) or the main package.
func recordImporters(importers map[string]map[string]int, reqs []packages.Request, fetched map[string]fetchedPin, round int) {
	dirURL := map[string]string{}
	for resolved, fp := range fetched {
		if u, ok := dirURL[fp.dir]; !ok || packages.CompareURLs(resolved, u) < 0 {
			dirURL[fp.dir] = resolved
		}
	}
	for _, r := range packages.NameImporters(reqs, dirURL) {
		if importers[r.URL] == nil {
			importers[r.URL] = map[string]int{}
		}
		importers[r.URL][r.Importer] = round
	}
}

// selectRequests lists every requested URL for lock.Select with who asked
// for it; an importer not seen in this round is Earlier. Sorted.
func selectRequests(requested map[string]bool, importers map[string]map[string]int, round int) []lock.Request {
	var out []lock.Request
	for _, url := range mapKeys(requested) {
		if len(importers[url]) == 0 {
			out = append(out, lock.Request{URL: url})
			continue
		}
		names := make([]string, 0, len(importers[url]))
		for name := range importers[url] {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			out = append(out, lock.Request{URL: url, Importer: name, Earlier: importers[url][name] < round})
		}
	}
	return out
}

// sameURLs reports whether requested holds exactly the URLs old pins.
func sameURLs(requested map[string]bool, old *lock.File) bool {
	if old == nil || len(requested) != len(old.Packages) {
		return false
	}
	for _, p := range old.Packages {
		if !requested[p.URL] {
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

// ownPin returns the old lock's pin of url when it holds url's own version
// (not a version url was unified to).
func ownPin(old *lock.File, url string) *lock.Package {
	if p := old.Find(url); p != nil && p.Selected == "" {
		return p
	}
	return nil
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

// oldSelections returns module → selected version of the old lock's pins.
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
			sel[ref.Module()] = p.Selected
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
	return lock.ForProject(absDir, c, f, lock.Options{Locked: opts.locked, Offline: opts.offline}), nil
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
