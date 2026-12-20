package lock

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"golang.org/x/mod/semver"
)

// Request is one import ct lock saw while selecting versions.
type Request struct {
	URL string
	// Importer is who asked: a package's display name such as
	// github.com/o/r@v1, or "main package"; empty when unknown.
	Importer string
	// Earlier: the import was seen only in an earlier round of selection,
	// from a package version that is no longer selected.
	Earlier bool
}

// versionLike matches a version written without the leading v that semver
// (and so selection, and the <dir>/<version> tag of a directory package)
// needs, e.g. 1.2.1.
var versionLike = regexp.MustCompile(`^\d+\.\d+\.\d+`)

// versionImporters are who asked for one version of a package.
type versionImporters struct {
	current map[string]bool // seen in the last round
	earlier map[string]bool // seen only in earlier rounds
}

// Select returns module → selected version for every package (module) that
// the requested URLs import at more than one version: the highest semver
// version. A module requested at several versions of which any is not
// semver (a branch or a commit) cannot be ordered and fails with
// version-conflict, naming who asked for each version. URLs that do not
// parse are skipped (the bundler reports them). Diagnostics are sorted by
// module.
func Select(requested []Request) (map[string]string, error) {
	versions := map[string]map[string]*versionImporters{}
	for _, r := range requested {
		ref, err := cache.ParsePackageURL(r.URL)
		if err != nil {
			continue
		}
		m := ref.Module()
		if versions[m] == nil {
			versions[m] = map[string]*versionImporters{}
		}
		vi := versions[m][ref.Version]
		if vi == nil {
			vi = &versionImporters{current: map[string]bool{}, earlier: map[string]bool{}}
			versions[m][ref.Version] = vi
		}
		switch {
		case r.Importer == "":
		case r.Earlier:
			vi.earlier[r.Importer] = true
		default:
			vi.current[r.Importer] = true
		}
	}

	modules := make([]string, 0, len(versions))
	for m := range versions {
		modules = append(modules, m)
	}
	sort.Strings(modules)

	selected := map[string]string{}
	var list diag.List
	for _, m := range modules {
		if len(versions[m]) < 2 {
			continue
		}
		vs := make([]string, 0, len(versions[m]))
		semverOnly, unprefixed := true, ""
		for v := range versions[m] {
			vs = append(vs, v)
			semverOnly = semverOnly && semver.IsValid(v)
			if !semver.IsValid(v) && versionLike.MatchString(v) && (unprefixed == "" || v < unprefixed) {
				unprefixed = v
			}
		}
		sort.Strings(vs)
		if !semverOnly {
			shown := make([]string, len(vs))
			for i, v := range vs {
				shown[i] = displayVersion(v) + versions[m][v].by()
			}
			hint := fmt.Sprintf("use one version of %s everywhere: a branch and a tag are not compared", m)
			if unprefixed != "" {
				hint = fmt.Sprintf("use one version of %s everywhere, or import semver tags: tags must start with `v` (e.g. `v%s`, not `%s`) to be compared and to select the prefixed tag of a directory package", m, unprefixed, unprefixed)
			}
			list = append(list, diag.Diagnostic{
				Code:    diag.CodeVersionConflict,
				Message: fmt.Sprintf("package %s is imported at %d versions that cannot be ordered: %s", m, len(vs), strings.Join(shown, ", ")),
				Hint:    hint,
			})
			continue
		}
		best := vs[0]
		for _, v := range vs[1:] {
			if c := semver.Compare(v, best); c > 0 || (c == 0 && v > best) {
				best = v
			}
		}
		selected[m] = best
	}
	if len(list) > 0 {
		return nil, list
	}
	return selected, nil
}

// by names who asked for the version, as in a render's version-conflict:
// the lowest importer of the last round, else the lowest of an earlier one.
func (vi *versionImporters) by() string {
	if first := lowest(vi.current); first != "" {
		return " (by " + first + ")"
	}
	if first := lowest(vi.earlier); first != "" {
		return " (by a package version that was not selected: " + first + ")"
	}
	return ""
}

func lowest(set map[string]bool) string {
	first := ""
	for s := range set {
		if first == "" || s < first {
			first = s
		}
	}
	return first
}

func displayVersion(v string) string {
	if v == "" {
		return "(no version)"
	}
	return v
}
