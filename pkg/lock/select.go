package lock

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"golang.org/x/mod/semver"
)

// Select returns module → selected version for every package (module) that
// the requested URLs import at more than one version: the highest semver
// version. A module requested at several versions of which any is not
// semver (a branch or a commit) cannot be ordered and fails with
// version-conflict. URLs that do not parse are skipped (the bundler reports
// them). Diagnostics are sorted by module.
func Select(requested []string) (map[string]string, error) {
	versions := map[string]map[string]bool{}
	for _, u := range requested {
		ref, err := cache.ParsePackageURL(u)
		if err != nil {
			continue
		}
		m := ref.Module()
		if versions[m] == nil {
			versions[m] = map[string]bool{}
		}
		versions[m][ref.Version] = true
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
		semverOnly := true
		for v := range versions[m] {
			vs = append(vs, v)
			semverOnly = semverOnly && semver.IsValid(v)
		}
		sort.Strings(vs)
		if !semverOnly {
			shown := make([]string, len(vs))
			for i, v := range vs {
				shown[i] = displayVersion(v)
			}
			list = append(list, diag.Diagnostic{
				Code:    diag.CodeVersionConflict,
				Message: fmt.Sprintf("package %s is imported at %d versions that cannot be ordered: %s", m, len(vs), strings.Join(shown, ", ")),
				Hint:    fmt.Sprintf("use one version of %s everywhere: a branch and a tag are not compared", m),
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

func displayVersion(v string) string {
	if v == "" {
		return "(no version)"
	}
	return v
}
