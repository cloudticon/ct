package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/evanw/esbuild/pkg/api"
)

// Import confinement: a bundle reads only files inside the project and the
// packages it imports, and each file imports only within its own package.
// Without this, `import x from "../secrets.json"` or a symlink to a host
// file would end up in rendered manifests, which matters when CI renders
// code from other repositories while holding a write token.

// loadableExtensions are the only file types a .ct project can import.
var loadableExtensions = map[string]bool{".ts": true, ".ct": true, ".tsx": true, ".js": true, ".json": true}

// confineMarker tags the resolve calls the confine plugin makes itself, so it
// does not intercept them again.
type confineMarker struct{}

const confineHint = "imports stay inside their package: the project directory, or the imported package's own files; move the file into it"

func (t *Transpiler) resetRoots() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.roots = map[string]bool{}
	t.inputs = map[string]bool{}
}

// Inputs returns the real paths of every file the last Bundle read, sorted.
func (t *Transpiler) Inputs() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]string, 0, len(t.inputs))
	for p := range t.inputs {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (t *Transpiler) recordInput(p string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.inputs == nil {
		t.inputs = map[string]bool{}
	}
	t.inputs[p] = true
}

func (t *Transpiler) addRoot(dir string) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		real = dir
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.roots == nil {
		t.roots = map[string]bool{}
	}
	t.roots[filepath.Clean(real)] = true
}

// rootOf returns the innermost root containing the real path p, or "".
func (t *Transpiler) rootOf(p string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	best := ""
	for root := range t.roots {
		if within(root, p) && len(root) > len(best) {
			best = root
		}
	}
	return best
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func realPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	return filepath.Clean(p)
}

func confineError(text string) api.OnResolveResult {
	return api.OnResolveResult{Errors: []api.Message{{
		Text:   text,
		Detail: diag.Diagnostic{Code: diag.CodeImportOutsidePackage, Hint: confineHint},
	}}}
}

func (t *Transpiler) confinePlugin() api.Plugin {
	return api.Plugin{
		Name: "confine",
		Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `^(/|[A-Za-z]:[\\/])`},
				func(args api.OnResolveArgs) (api.OnResolveResult, error) {
					if args.Kind == api.ResolveEntryPoint {
						return api.OnResolveResult{}, nil
					}
					return confineError(fmt.Sprintf("absolute import path %q is not allowed", args.Path)), nil
				})

			build.OnResolve(api.OnResolveOptions{Filter: `^\.\.?(/|$)`},
				func(args api.OnResolveArgs) (api.OnResolveResult, error) {
					if _, again := args.PluginData.(confineMarker); again {
						return api.OnResolveResult{}, nil
					}
					res := build.Resolve(args.Path, api.ResolveOptions{
						Importer:   args.Importer,
						ResolveDir: args.ResolveDir,
						Kind:       args.Kind,
						PluginData: confineMarker{},
					})
					if len(res.Errors) > 0 {
						return api.OnResolveResult{Errors: res.Errors}, nil
					}
					if res.Namespace == "file" && args.Importer != "" {
						from := t.rootOf(realPath(args.Importer))
						to := t.rootOf(realPath(res.Path))
						if from == "" || to != from {
							return confineError(fmt.Sprintf("import %q leaves the package", args.Path)), nil
						}
					}
					return api.OnResolveResult{
						Path:       res.Path,
						Namespace:  res.Namespace,
						External:   res.External,
						PluginData: res.PluginData,
					}, nil
				})

			build.OnLoad(api.OnLoadOptions{Filter: `.*`},
				func(args api.OnLoadArgs) (api.OnLoadResult, error) {
					if args.Namespace != "file" {
						return api.OnLoadResult{}, nil
					}
					fail := func(text string) (api.OnLoadResult, error) {
						return api.OnLoadResult{Errors: []api.Message{{
							Text:   text,
							Detail: diag.Diagnostic{Code: diag.CodeImportOutsidePackage, Hint: confineHint},
						}}}, nil
					}
					name := filepath.Base(args.Path)
					if !loadableExtensions[strings.ToLower(filepath.Ext(args.Path))] {
						return fail(fmt.Sprintf("cannot import %q: only .ts, .ct, .tsx, .js and .json files can be imported", name))
					}
					real := realPath(args.Path)
					if t.rootOf(real) == "" {
						return fail(fmt.Sprintf("%q resolves outside the package", name))
					}
					if info, err := os.Lstat(real); err != nil || !info.Mode().IsRegular() {
						return fail(fmt.Sprintf("%q is not a regular file", name))
					}
					t.recordInput(real)
					return api.OnLoadResult{}, nil
				})
		},
	}
}
