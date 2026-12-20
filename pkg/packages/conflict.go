package packages

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"golang.org/x/mod/semver"
)

// MainPackage is the Importer of the project's own imports.
const MainPackage = "main package"

// Request is one package import of a render: the URL asked for, the
// directory it resolved to, and who asked (a package's display name such as
// github.com/o/r@v1, or MainPackage).
type Request struct {
	URL      string
	Dir      string
	Importer string
}

// Conflicts returns one version-conflict diagnostic per package (module)
// whose requests resolved to more than one directory, i.e. a render that
// would load two versions of one package. Requests that differ in version
// but share a directory (pinned by ct.lock to one commit) are not a
// conflict. The result is sorted by module.
func Conflicts(reqs []Request) diag.List {
	type moduleReqs struct {
		dirs      map[string]bool
		importers map[string][]string // version -> importers
	}
	modules := map[string]*moduleReqs{}
	for _, r := range reqs {
		ref, err := cache.ParsePackageURL(r.URL)
		if err != nil {
			continue
		}
		m := modules[ref.Module()]
		if m == nil {
			m = &moduleReqs{dirs: map[string]bool{}, importers: map[string][]string{}}
			modules[ref.Module()] = m
		}
		m.dirs[r.Dir] = true
		m.importers[ref.Version] = append(m.importers[ref.Version], r.Importer)
	}

	var list diag.List
	for _, module := range sortedKeys(modules) {
		m := modules[module]
		if len(m.dirs) < 2 {
			continue
		}
		versions := sortedKeys(m.importers)
		slices.SortFunc(versions, compareVersions)
		parts := make([]string, len(versions))
		for i, v := range versions {
			importers := slices.Clone(m.importers[v])
			slices.Sort(importers)
			parts[i] = fmt.Sprintf("%s (by %s)", displayVersion(v), importers[0])
		}
		list = append(list, diag.Diagnostic{
			Code:    diag.CodeVersionConflict,
			Message: fmt.Sprintf("package %s is imported at %d versions: %s", module, len(versions), strings.Join(parts, ", ")),
			Hint:    "run `ct lock` to select one version for the whole project, or import the same version everywhere",
		})
	}
	return list
}

// compareVersions orders semver versions by precedence, then everything
// else (branches, commits) by string after them.
func compareVersions(a, b string) int {
	av, bv := semver.IsValid(a), semver.IsValid(b)
	switch {
	case av && bv:
		if c := semver.Compare(a, b); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	case av:
		return -1
	case bv:
		return 1
	}
	return strings.Compare(a, b)
}

// CompareURLs orders package URLs by version (as in a version-conflict
// diagnostic), then by the URL itself. URLs that do not parse sort last.
func CompareURLs(a, b string) int {
	ra, errA := cache.ParsePackageURL(a)
	rb, errB := cache.ParsePackageURL(b)
	switch {
	case errA != nil && errB != nil:
		return strings.Compare(a, b)
	case errA != nil:
		return 1
	case errB != nil:
		return -1
	}
	if c := compareVersions(ra.Version, rb.Version); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func displayVersion(v string) string {
	if v == "" {
		return "(no version)"
	}
	return v
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, cmp.Compare)
	return keys
}

// NameImporters returns reqs with each Importer (a file path) replaced by
// the package whose directory holds that file — the innermost directory of
// dirURL (directory → package URL), named by its display name — or
// MainPackage. ct lock and a render's version-conflict name importers alike.
func NameImporters(reqs []Request, dirURL map[string]string) []Request {
	out := slices.Clone(reqs)
	for i, r := range out {
		by, byDir := MainPackage, ""
		for dir, u := range dirURL {
			rel, err := filepath.Rel(dir, r.Importer)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				continue
			}
			if len(dir) > len(byDir) || (len(dir) == len(byDir) && dir < byDir) {
				by, byDir = u, dir
			}
		}
		if ref, err := cache.ParsePackageURL(by); err == nil {
			by = ref.Display()
		}
		out[i].Importer = by
	}
	return out
}
