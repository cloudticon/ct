package cli

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/spf13/cobra"
)

func newVendorCmd() *cobra.Command {
	var out string
	var offline bool
	cmd := &cobra.Command{
		Use:   "vendor [dir]",
		Short: "Copy the packages pinned in ct.lock into vendor/, optionally with the package itself",
		Long: "Checks that ct.lock pins exactly what main.ct imports (as --locked does) and copies every pinned\n" +
			"package into vendor/<host>/<owner>/<repo>@<version>/. A package with a vendor/ directory renders\n" +
			"from it alone, without network. With -o the package's own files (main.ct and what it imports,\n" +
			"the values files and ct.lock; not the rest of the directory) are copied to the output directory\n" +
			"first, e.g. into a GitOps repository; ct owns that directory and replaces it.",
		Example: "ct vendor\nct vendor . -o ../gitops/vendor/github.com/acme/app",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			return runVendor(cmd, dir, out, offline)
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "copy the package and its dependencies to this directory (default: vendor/ in place)")
	cmd.Flags().BoolVar(&offline, "offline", false, "never download packages: use the package cache only")
	return cmd
}

func init() {
	rootCmd.AddCommand(newVendorCmd())
}

func runVendor(cmd *cobra.Command, dir, out string, offline bool) error {
	entry := filepath.Join(dir, "main.ct")
	if _, err := os.Stat(entry); err != nil {
		return usageError(cmd, fmt.Errorf("entry point not found: %s", entry))
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	deps, inputs, err := lockedPackages(absDir, entry, offline)
	if err != nil {
		return err
	}

	if out == "" {
		vendorDir := filepath.Join(absDir, lock.VendorDir)
		if err := checkVendorDir(vendorDir); err != nil {
			return err
		}
		if err := replaceDir(vendorDir, func(tmp string) error {
			return copyDeps(deps, tmp)
		}); err != nil {
			return err
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "vendored %d package(s) into %s\n", len(deps), filepath.Join(dir, lock.VendorDir))
		return nil
	}

	absOut, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	if within(absOut, absDir) || within(absDir, absOut) {
		return usageError(cmd, fmt.Errorf("-o %s contains or is inside the package directory %s; choose a directory outside it, or leave -o out to vendor in place", out, dir))
	}
	if err := checkOwnedOutput(absOut); err != nil {
		return err
	}
	if err := replaceDir(absOut, func(tmp string) error {
		return writePackage(absDir, tmp, deps, inputs)
	}); err != nil {
		return err
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "vendored the package and %d dependency(ies) into %s\n", len(deps), out)
	return nil
}

// collectPackage writes the package in absDir to dst, an existing empty
// directory the caller owns: the files renders read, its pinned dependencies
// under vendor/ and the .ct-vendored marker. It checks the lock and the ct
// version as ct vendor does.
func collectPackage(absDir, dst string, offline bool) error {
	deps, inputs, err := lockedPackages(absDir, filepath.Join(absDir, "main.ct"), offline)
	if err != nil {
		return err
	}
	return writePackage(absDir, dst, deps, inputs)
}

// writePackage is collectPackage for a lock already resolved by
// lockedPackages (ct vendor needs the dependency count).
func writePackage(absDir, dst string, deps []vendoredDep, inputs []string) error {
	// Only what renders read travels into a GitOps repository, so a
	// package can sit at the root of an application repository.
	files, err := packageFiles(absDir, inputs)
	if err != nil {
		return err
	}
	if err := copyFiles(absDir, dst, files); err != nil {
		return err
	}
	if err := copyDeps(deps, filepath.Join(dst, lock.VendorDir)); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dst, lock.VendoredMarker), []byte(vendorHeader), 0o644)
}

// vendoredDep is a pinned package and where its verified files are.
type vendoredDep struct {
	key string // vendor/ sub-directory: the cache key
	dir string
}

// lockedPackages bundles the package against its ct.lock as --locked would,
// from the cache (ignoring any vendor/), and returns every pinned package and
// the files the bundle read.
func lockedPackages(absDir, entry string, offline bool) ([]vendoredDep, []string, error) {
	f, err := lock.Read(absDir)
	if err != nil {
		return nil, nil, err
	}
	if f == nil {
		return nil, nil, diag.List{{
			Code:    diag.CodeLockMismatch,
			Message: fmt.Sprintf("%s not found in %s", lock.FileName, absDir),
			Hint:    "run `ct lock` first",
		}}
	}
	if err := lock.CheckVersion(f, version); err != nil {
		return nil, nil, err
	}
	c, err := newPackageCache()
	if err != nil {
		return nil, nil, err
	}
	r := lock.NewResolver(absDir, c, f, lock.Options{Locked: true, Offline: offline, IgnoreVendor: true})
	tr := engine.NewTranspiler(absDir)
	tr.Resolve = r.Resolve
	if _, err := tr.Bundle(entry); err != nil {
		return nil, nil, err
	}
	if err := checkUnusedPins(r, templateOpts{locked: true}); err != nil {
		return nil, nil, err
	}
	var deps []vendoredDep
	seen := map[string]bool{}
	for url, dir := range r.Resolved() {
		// Every pin of one selected version resolves to the same copy.
		if pin := f.Find(url); pin != nil {
			url = pin.ResolvedURL()
		}
		ref, err := cache.ParsePackageURL(url)
		if err != nil {
			return nil, nil, err
		}
		if seen[ref.CacheKey()] {
			continue
		}
		seen[ref.CacheKey()] = true
		deps = append(deps, vendoredDep{key: ref.CacheKey(), dir: dir})
	}
	sort.Slice(deps, func(i, j int) bool { return deps[i].key < deps[j].key })
	return deps, tr.Inputs(), nil
}

const vendorHeader = "# Generated by ct vendor. Do not edit.\n"

func copyDeps(deps []vendoredDep, vendorDir string) error {
	if err := os.MkdirAll(vendorDir, 0o755); err != nil {
		return err
	}
	marker := vendorHeader
	for _, d := range deps {
		if err := copyTree(d.dir, filepath.Join(vendorDir, d.key)); err != nil {
			return err
		}
		marker += filepath.ToSlash(d.key) + "\n"
	}
	return os.WriteFile(filepath.Join(vendorDir, lock.VendorMarker), []byte(marker), 0o644)
}

// checkVendorDir refuses to replace a vendor/ directory ct did not write
// (e.g. Go modules).
func checkVendorDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) || (err == nil && len(entries) == 0) || lock.IsVendorDir(dir) {
		return nil
	}
	if err != nil {
		return err
	}
	return diag.List{{
		Code:    diag.CodeUsage,
		Message: fmt.Sprintf("%s exists and was not written by ct vendor (no %s); refusing to replace it", dir, lock.VendorMarker),
		Hint:    "move it away, or vendor into another directory with -o",
	}}
}

// within reports whether p is root or inside it.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// checkOwnedOutput refuses to replace a directory ct did not write: it must
// be absent, empty, or an earlier output of ct vendor -o.
func checkOwnedOutput(dir string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) || (err == nil && len(entries) == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, lock.VendoredMarker)); err == nil {
		return nil
	}
	return diag.List{{
		Code:    diag.CodeUsage,
		Message: fmt.Sprintf("%s is not empty and was not written by ct vendor (no %s); ct vendor replaces its output directory and will not touch this one", dir, lock.VendoredMarker),
		Hint:    "choose an empty or new directory, or one ct vendor wrote before",
	}}
}

// replaceDir builds the new content of dir in a temporary sibling and swaps
// it in, so a failure leaves the old content as it was.
func replaceDir(dir string, fill func(tmp string) error) error {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".ct-tmp-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := fill(tmp); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	old := tmp + ".old"
	if err := os.Rename(dir, old); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.Rename(old, dir)
		return err
	}
	return os.RemoveAll(old)
}

// packageFiles lists, relative to dir and sorted, the files a package is made
// of: what the bundle read inside dir (main.ct and its local imports, not the
// vendored or cached packages), the values files at the top (values.json,
// values.yaml, values.yml and values-*.json|yaml|yml, which a Release or
// `ct check` may layer) and ct.lock.
func packageFiles(dir string, inputs []string) ([]string, error) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{lock.FileName: true}
	for _, in := range inputs {
		rel, err := filepath.Rel(real, in)
		if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
			continue
		}
		slash := filepath.ToSlash(rel)
		if strings.HasPrefix(slash, lock.VendorDir+"/") {
			continue
		}
		set[slash] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() && isValuesFile(e.Name()) {
			set[e.Name()] = true
		}
	}
	files := make([]string, 0, len(set))
	for f := range set {
		files = append(files, f)
	}
	sort.Strings(files)
	return files, nil
}

func isValuesFile(name string) bool {
	ext := filepath.Ext(name)
	if ext != ".json" && ext != ".yaml" && ext != ".yml" {
		return false
	}
	base := strings.TrimSuffix(name, ext)
	return base == "values" || (strings.HasPrefix(base, "values-") && len(base) > len("values-"))
}

// copyFiles copies the given files (slash paths relative to src) to dst.
// A symlink is an error: a package must be plain files.
func copyFiles(src, dst string, files []string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		path := filepath.Join(src, filepath.FromSlash(f))
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; packages must contain only regular files", path)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		target := filepath.Join(dst, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := copyFile(path, target); err != nil {
			return err
		}
	}
	return nil
}

// copyTree copies the regular files under src to dst, leaving out .git.
// A symlink is an error.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		if filepath.ToSlash(rel) == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a symlink; packages must contain only regular files", filepath.Join(src, rel))
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file", filepath.Join(src, rel))
		}
		return copyFile(path, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
