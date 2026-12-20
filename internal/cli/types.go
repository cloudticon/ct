package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/cloudticon/ct/internal/dev"
	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/dts"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/cloudticon/ct/pkg/packages"
	"github.com/spf13/cobra"
)

type typesOpts struct {
	output   string
	operator bool
	dev      bool
}

func newTypesCmd() *cobra.Command {
	var opts typesOpts

	cmd := &cobra.Command{
		Use:     "types [dir]",
		Short:   "Generate TypeScript type definitions for a ct project",
		Long:    "Generates globals.d.ts and values.d.ts for IDE support. Outputs the directory path containing the generated files.",
		Example: "ct types .",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) > 0 {
				dir = args[0]
			}
			return runTypes(cmd, dir, opts)
		},
	}

	cmd.Flags().StringVar(&opts.output, "output", "", "output directory (default ~/.ct/types/<project-hash>)")
	cmd.Flags().BoolVar(&opts.operator, "operator", false, "include operator globals (getStatus, setStatus, fetch, log, Env)")
	cmd.Flags().BoolVar(&opts.dev, "dev", false, "generate dev.d.ts for dev.ct IDE support")

	return cmd
}

func init() {
	rootCmd.AddCommand(newTypesCmd())
}

func runTypes(cmd *cobra.Command, dir string, opts typesOpts) error {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolving directory: %w", err)
	}

	// A project with ct.lock or vendor/ resolves its packages by them, as
	// ct template does: unlocked, a project whose lock selected one version
	// of a package does not bundle, and dev.d.ts would lose its names.
	c, _ := newPackageCache() // a vendored project needs no cache
	resolve, err := lock.ProjectResolve(absDir, c)
	if err != nil {
		return err
	}

	if entryPoint := findEntryPoint(absDir); entryPoint != "" {
		if err := resolveURLImports(entryPoint, resolve); err != nil {
			return fmt.Errorf("resolving imports: %w", err)
		}
	}

	outDir := opts.output
	if outDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolving home directory: %w", err)
		}
		outDir = filepath.Join(home, ".ct", "types", projectHash(absDir))
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("creating output directory: %w", err)
	}

	values, err := engine.LoadValues(engine.ValuesOpts{Files: resolveValuesFiles(absDir, nil)})
	if err != nil {
		return fmt.Errorf("loading values: %w", err)
	}

	if err := os.WriteFile(filepath.Join(outDir, "values.d.ts"), []byte(dts.Values(values)), 0o644); err != nil {
		return fmt.Errorf("writing values.d.ts: %w", err)
	}

	if err := os.WriteFile(filepath.Join(outDir, "globals.d.ts"), []byte(dts.Globals(opts.operator)), 0o644); err != nil {
		return fmt.Errorf("writing globals.d.ts: %w", err)
	}

	if opts.dev {
		resourceNames := renderWorkloadNames(absDir, resolve)
		envKeys := collectEnvKeys(absDir)
		if err := os.WriteFile(filepath.Join(outDir, "dev.d.ts"), []byte(dts.Dev(resourceNames, envKeys)), 0o644); err != nil {
			return fmt.Errorf("writing dev.d.ts: %w", err)
		}
	}

	fmt.Fprintln(cmd.OutOrStdout(), outDir)
	return nil
}

func findEntryPoint(dir string) string {
	for _, name := range []string{"main.ct", "operator.ct"} {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// resolveURLImports downloads the packages entryPath imports directly, with
// resolve when set (ct.lock pins), else by version into the cache.
func resolveURLImports(entryPath string, resolve func(url string) (string, error)) error {
	imports, err := packages.ParseImports(entryPath)
	if err != nil {
		return err
	}

	for _, imp := range imports {
		rawURL, ok := packages.ImportURL(imp.Path)
		if !ok {
			continue
		}
		if resolve == nil {
			resolve = cache.Resolve
		}
		if _, err := resolve(rawURL); err != nil {
			return fmt.Errorf("resolving %s: %w", imp.Path, err)
		}
	}
	return nil
}

func projectHash(absPath string) string {
	h := sha256.Sum256([]byte(absPath))
	return hex.EncodeToString(h[:])[:12]
}

// renderWorkloadNames renders the project in dir as ct dev does and returns
// its unique workload names, nil when it does not render. resolve, when set,
// maps every package URL to its directory instead of the package cache.
func renderWorkloadNames(dir string, resolve func(url string) (string, error)) []string {
	entryPoint := filepath.Join(dir, "main.ct")
	if _, err := os.Stat(entryPoint); err != nil {
		return nil
	}

	tr := engine.NewTranspiler(dir)
	tr.Resolve = resolve
	js, err := tr.Bundle(entryPoint)
	if err != nil {
		return nil
	}

	values, err := engine.LoadValues(engine.ValuesOpts{Files: resolveValuesFiles(dir, nil)})
	if err != nil {
		return nil
	}

	resources, err := engine.Execute(engine.ExecuteOpts{
		JSCode: js,
		Values: values,
		// ct dev's default --name, so names built from Release.name match
		// what ct dev renders.
		ReleaseName: "dev",
		Timeout:     renderTimeout,
	})
	if err != nil {
		return nil
	}

	return dev.UniqueWorkloadNames(resources)
}

func collectEnvKeys(dir string) []string {
	envPath := filepath.Join(dir, ".env")
	env, err := engine.LoadEnvFile(envPath)
	if err != nil {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
