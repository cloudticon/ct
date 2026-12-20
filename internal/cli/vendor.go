package cli

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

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
			"from it alone, without network. With -o the package's own files are copied to the output\n" +
			"directory first, e.g. into a GitOps repository; ct owns that directory and replaces it.",
		Example: "ct vendor\nct vendor ./deploy -o ../gitops/vendor/github.com/acme/app/deploy",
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
	deps, err := lockedPackages(absDir, entry, offline)
	if err != nil {
		return err
	}

	if out == "" {
		if err := replaceDir(filepath.Join(absDir, lock.VendorDir), func(tmp string) error {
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
	if absOut == absDir {
		return usageError(cmd, fmt.Errorf("-o is the package directory itself; leave -o out to vendor in place"))
	}
	if err := checkOwnedOutput(absOut); err != nil {
		return err
	}
	if err := replaceDir(absOut, func(tmp string) error {
		if err := copyTree(absDir, tmp, lock.VendorDir); err != nil {
			return err
		}
		return copyDeps(deps, filepath.Join(tmp, lock.VendorDir))
	}); err != nil {
		return err
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "vendored the package and %d dependency(ies) into %s\n", len(deps), out)
	return nil
}

// vendoredDep is a pinned package and where its verified files are.
type vendoredDep struct {
	key string // vendor/ sub-directory: the cache key
	dir string
}

// lockedPackages bundles the package against its ct.lock as --locked would,
// from the cache (ignoring any vendor/), and returns every pinned package.
func lockedPackages(absDir, entry string, offline bool) ([]vendoredDep, error) {
	f, err := lock.Read(absDir)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, diag.List{{
			Code:    diag.CodeLockMismatch,
			Message: fmt.Sprintf("%s not found in %s", lock.FileName, absDir),
			Hint:    "run `ct lock` first",
		}}
	}
	if err := lock.CheckVersion(f, version); err != nil {
		return nil, err
	}
	c, err := newPackageCache()
	if err != nil {
		return nil, err
	}
	r := lock.NewResolver(absDir, c, f, lock.Options{Locked: true, Offline: offline, IgnoreVendor: true})
	tr := engine.NewTranspiler(absDir)
	tr.Resolve = r.Resolve
	if _, err := tr.Bundle(entry); err != nil {
		return nil, err
	}
	if err := checkUnusedPins(r, templateOpts{locked: true}); err != nil {
		return nil, err
	}
	var deps []vendoredDep
	for url, dir := range r.Resolved() {
		ref, err := cache.ParsePackageURL(url)
		if err != nil {
			return nil, err
		}
		deps = append(deps, vendoredDep{key: ref.CacheKey(), dir: dir})
	}
	sort.Slice(deps, func(i, j int) bool { return deps[i].key < deps[j].key })
	return deps, nil
}

func copyDeps(deps []vendoredDep, vendorDir string) error {
	if err := os.MkdirAll(vendorDir, 0o755); err != nil {
		return err
	}
	for _, d := range deps {
		if err := copyTree(d.dir, filepath.Join(vendorDir, d.key)); err != nil {
			return err
		}
	}
	return nil
}

// checkOwnedOutput refuses to replace a directory ct did not write: it must
// be absent, empty, or a vendored package (holding ct.lock).
func checkOwnedOutput(dir string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) || (err == nil && len(entries) == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, lock.FileName)); err == nil {
		return nil
	}
	return diag.List{{
		Code:    diag.CodeUsage,
		Message: fmt.Sprintf("%s is not empty and holds no %s; ct vendor replaces its output directory and will not touch this one", dir, lock.FileName),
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

// copyTree copies the regular files under src to dst, leaving out .git and
// the top-level entries in skip. A symlink is an error.
func copyTree(src, dst string, skip ...string) error {
	skipped := map[string]bool{".git": true}
	for _, s := range skip {
		skipped[s] = true
	}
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
		top := filepath.ToSlash(rel)
		if skipped[top] {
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
