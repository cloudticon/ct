package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/packages"
	"github.com/evanw/esbuild/pkg/api"
)

type Transpiler struct {
	projectDir string
	// RefreshPackages re-downloads every imported package once instead of
	// trusting the cache; branch versions like @master otherwise stay at
	// whatever was fetched first.
	RefreshPackages bool
	// Cache is where imported packages are downloaded to; nil means
	// cache.Default() ($CT_CACHE_DIR or ~/.ct/cache).
	Cache *cache.Cache
	// Resolve, when set, maps a package URL to its directory instead of the
	// cache (e.g. lock.Resolver for ct.lock pins and vendored packages).
	// Errors that are diag.List keep their code and hint.
	Resolve func(url string) (string, error)
	// Root is the directory the project's imports are confined to; empty
	// means the project directory. A remote source rendered from a
	// sub-path sets it to the repository, which is its package.
	Root string

	mu        sync.Mutex
	refreshed map[string]bool
	// roots are the real paths of the directories a bundle may read from:
	// the project and every package resolved so far. Files may import only
	// within their own root.
	roots map[string]bool
	// inputs are the real paths of the files the last Bundle loaded.
	inputs map[string]bool
	// requests are the package imports of the last Bundle, with Importer
	// still the importing file's path (see bundleConflicts).
	requests []packages.Request
}

// MarkFresh records that a package URL was already re-downloaded in this run
// (e.g. the remote source being rendered), so RefreshPackages doesn't delete
// it again while it is being bundled.
func (t *Transpiler) MarkFresh(url string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.refreshed == nil {
		t.refreshed = map[string]bool{}
	}
	t.refreshed[url] = true
}

func NewTranspiler(projectDir string) *Transpiler {
	if projectDir != "" {
		if abs, err := filepath.Abs(projectDir); err == nil {
			projectDir = abs
		}
	}
	return &Transpiler{projectDir: projectDir}
}

// Bundle bundles entryPoint and its imports into one IIFE script with an
// inline source map, so runtime errors point at .ct lines. Failures are
// returned as diag.List with file:line:column positions. A bundle that
// would load one package from two directories (two versions) fails with
// version-conflict.
func (t *Transpiler) Bundle(entryPoint string) (string, error) {
	absEntry, err := filepath.Abs(entryPoint)
	if err != nil {
		return "", diag.Errorf(diag.CodeImport, "resolving entry point %s: %v", entryPoint, err)
	}
	baseDir := t.projectDir
	if baseDir == "" {
		baseDir = filepath.Dir(absEntry)
	}
	t.resetRoots()
	t.resetRequests()
	if t.Root != "" {
		t.addRoot(t.Root)
	} else {
		t.addRoot(baseDir)
	}

	return t.build(t.buildOptions(absEntry, baseDir), entryPoint)
}

// build runs esbuild and checks the versions of the packages it loaded; name
// is what the bundle is of, for messages.
func (t *Transpiler) build(opts api.BuildOptions, name string) (string, error) {
	result := api.Build(opts)

	if len(result.Errors) > 0 {
		return "", t.bundleDiagnostics(result.Errors, opts.AbsWorkingDir)
	}
	if len(result.OutputFiles) == 0 {
		return "", diag.Errorf(diag.CodeSyntax, "esbuild produced no output for %s", name)
	}
	if conflicts := t.bundleConflicts(); len(conflicts) > 0 {
		return "", conflicts
	}
	return string(result.OutputFiles[0].Contents), nil
}

// Requests returns the package imports of the last Bundle (also of one that
// failed after resolving), sorted by URL, then importer: Importer is the
// path of the importing file (packages.NameImporters names it).
func (t *Transpiler) Requests() []packages.Request {
	t.mu.Lock()
	reqs := slices.Clone(t.requests)
	t.mu.Unlock()
	slices.SortFunc(reqs, func(a, b packages.Request) int {
		if c := strings.Compare(a.URL, b.URL); c != 0 {
			return c
		}
		return strings.Compare(a.Importer, b.Importer)
	})
	return reqs
}

func (t *Transpiler) resetRequests() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requests = nil
}

// recordRequest notes that importer (a file path) asked for url and got
// pkgDir. Importers are named by package only after the build
// (bundleConflicts): esbuild resolves in parallel, so the URLs that share a
// directory are known only once every import is resolved.
func (t *Transpiler) recordRequest(url, pkgDir, importer string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requests = append(t.requests, packages.Request{URL: url, Dir: pkgDir, Importer: importer})
}

// bundleConflicts names each recorded importer by the package whose
// directory holds it (the innermost one) or packages.MainPackage, and
// returns the version conflicts. When several URLs resolved to one
// directory, the package is named by the lowest of them (packages.CompareURLs),
// so the names do not depend on the order esbuild resolved them in.
func (t *Transpiler) bundleConflicts() diag.List {
	t.mu.Lock()
	reqs := slices.Clone(t.requests)
	t.mu.Unlock()

	dirURL := map[string]string{}
	for _, r := range reqs {
		if u, ok := dirURL[r.Dir]; !ok || packages.CompareURLs(r.URL, u) < 0 {
			dirURL[r.Dir] = r.URL
		}
	}
	return packages.Conflicts(packages.NameImporters(reqs, dirURL))
}

func (t *Transpiler) buildOptions(entry, baseDir string) api.BuildOptions {
	return api.BuildOptions{
		EntryPoints:       []string{entry},
		AbsWorkingDir:     baseDir,
		Bundle:            true,
		Format:            api.FormatIIFE,
		Platform:          api.PlatformNeutral,
		Write:             false,
		Sourcemap:         api.SourceMapInline,
		SourcesContent:    api.SourcesContentExclude,
		ResolveExtensions: []string{".ts", ".ct", ".tsx", ".js", ".json"},
		Loader: map[string]api.Loader{
			".ts": api.LoaderTS,
			".ct": api.LoaderTS,
		},
		// A non-empty raw tsconfig stops esbuild from reading tsconfig.json
		// files in the project's parent directories.
		TsconfigRaw: "{}",
		Plugins:     []api.Plugin{t.confinePlugin(), asyncDetectPlugin(), t.urlResolverPlugin()},
	}
}

// asyncFeaturesOff makes esbuild's parser reject every async construct with
// a precise location. Generators are turned off too, otherwise esbuild would
// quietly lower async functions to generators instead of failing.
var asyncFeaturesOff = map[string]bool{
	"async-await":     false,
	"async-generator": false,
	"for-await":       false,
	"top-level-await": false,
	"generator":       false,
}

const asyncMessage = "async/await is not supported: .ct code runs synchronously"

// asyncDetectPlugin rejects async/await in .ct/.ts files. It parses each file
// instead of grepping, so comments, strings and names like "async-worker"
// don't trip it.
func asyncDetectPlugin() api.Plugin {
	return api.Plugin{
		Name: "async-detect",
		Setup: func(build api.PluginBuild) {
			build.OnLoad(api.OnLoadOptions{Filter: `\.(ct|ts)$`},
				func(args api.OnLoadArgs) (api.OnLoadResult, error) {
					data, err := os.ReadFile(args.Path)
					if err != nil {
						return api.OnLoadResult{}, nil
					}
					contents := string(data)

					check := api.Transform(contents, api.TransformOptions{
						Loader:     api.LoaderTS,
						Sourcefile: args.Path,
						Supported:  asyncFeaturesOff,
					})
					var errs []api.Message
					for _, m := range check.Errors {
						if isAsyncError(m.Text) {
							errs = append(errs, api.Message{Text: asyncMessage, Location: m.Location})
						}
					}
					if len(errs) > 0 {
						return api.OnLoadResult{Errors: errs}, nil
					}
					return api.OnLoadResult{Contents: &contents, Loader: api.LoaderTS}, nil
				})
		},
	}
}

// isAsyncError matches esbuild's messages for async constructs it was told
// not to support. Other errors (plain syntax errors) are left to the main
// build, which reports them as they are.
func isAsyncError(text string) bool {
	return strings.HasPrefix(text, "Transforming async") ||
		strings.HasPrefix(text, "Transforming for-await") ||
		strings.HasPrefix(text, "Top-level await")
}

func (t *Transpiler) urlResolverPlugin() api.Plugin {
	// esbuild resolves imports in parallel. When refreshing, invalidate and
	// re-download under one lock so no resolver hands out a directory that
	// another one is deleting.
	resolve := func(url string) (string, error) {
		if t.Resolve != nil {
			return t.Resolve(url)
		}
		c, err := t.packageCache()
		if err != nil {
			return "", err
		}
		if !t.RefreshPackages {
			return c.Resolve(url)
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.refreshed == nil {
			t.refreshed = map[string]bool{}
		}
		if !t.refreshed[url] {
			t.refreshed[url] = true
			if err := c.Invalidate(url); err != nil {
				return "", err
			}
		}
		return c.Resolve(url)
	}

	return api.Plugin{
		Name: "url-resolver",
		Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `^https://`},
				func(args api.OnResolveArgs) (api.OnResolveResult, error) {
					pkgDir, err := resolve(args.Path)
					if err != nil {
						return resolveFailure(err)
					}
					t.addRoot(pkgDir)
					t.recordRequest(args.Path, pkgDir, args.Importer)
					return api.OnResolveResult{
						Path: ResolveFilePath(pkgDir, ""),
					}, nil
				})

			build.OnResolve(api.OnResolveOptions{Filter: `^[a-zA-Z0-9]`},
				func(args api.OnResolveArgs) (api.OnResolveResult, error) {
					// On Windows the entry point (C:\...) starts with a letter.
					if args.Kind == api.ResolveEntryPoint || filepath.IsAbs(args.Path) {
						return api.OnResolveResult{}, nil
					}
					url, ok := packages.ImportURL(args.Path)
					if !ok {
						// No npm and no node_modules lookup, in the project
						// or above it.
						return api.OnResolveResult{Errors: []api.Message{{
							Text:   fmt.Sprintf("Could not resolve %q", args.Path),
							Detail: diag.Diagnostic{Code: diag.CodeImport, Hint: npmHint},
						}}}, nil
					}
					_, subPath := packages.SplitPackagePath(args.Path)
					if slices.Contains(strings.Split(strings.ReplaceAll(subPath, `\`, "/"), "/"), "..") {
						return api.OnResolveResult{}, fmt.Errorf("import %q leaves its package", args.Path)
					}

					pkgDir, err := resolve(url)
					if err != nil {
						return resolveFailure(err)
					}
					t.addRoot(pkgDir)
					t.recordRequest(url, pkgDir, args.Importer)

					return api.OnResolveResult{
						Path: ResolveFilePath(pkgDir, subPath),
					}, nil
				})
		},
	}
}

// resolveFailure reports a resolver error at the import; a diag.List keeps
// its code and hint.
func resolveFailure(err error) (api.OnResolveResult, error) {
	var list diag.List
	if !errors.As(err, &list) || len(list) == 0 {
		return api.OnResolveResult{}, err
	}
	msgs := make([]api.Message, len(list))
	for i, d := range list {
		msgs[i] = api.Message{Text: d.Message, Detail: diag.Diagnostic{Code: d.Code, Hint: d.Hint}}
	}
	return api.OnResolveResult{Errors: msgs}, nil
}

func (t *Transpiler) packageCache() (*cache.Cache, error) {
	if t.Cache != nil {
		return t.Cache, nil
	}
	return cache.Default()
}

var entryExtensions = [...]string{".ts", ".ct"}

// ResolveFilePath returns the file an import of subPath inside pkgDir loads:
// subPath.ts, subPath.ct, subPath/index.ts, subPath/index.ct, the first that
// exists (pkgDir/index.* when subPath is ""). When none exists it returns
// the index.ts path, which the bundler then reports as missing.
func ResolveFilePath(pkgDir, subPath string) string {
	if subPath == "" {
		return resolveIndex(pkgDir)
	}
	for _, ext := range entryExtensions {
		f := filepath.Join(pkgDir, subPath+ext)
		if _, err := os.Stat(f); err == nil {
			return f
		}
	}
	return resolveIndex(filepath.Join(pkgDir, subPath))
}

func resolveIndex(dir string) string {
	for _, ext := range entryExtensions {
		f := filepath.Join(dir, "index"+ext)
		if _, err := os.Stat(f); err == nil {
			return f
		}
	}
	return filepath.Join(dir, "index.ts")
}

func (t *Transpiler) bundleDiagnostics(msgs []api.Message, baseDir string) diag.List {
	list := make(diag.List, 0, len(msgs))
	for _, m := range msgs {
		d := diag.Diagnostic{Code: diag.CodeSyntax, Message: m.Text}
		detail, hasDetail := m.Detail.(diag.Diagnostic)
		switch {
		case hasDetail:
			d.Code, d.Hint = detail.Code, detail.Hint
			if detail.File != "" {
				d.File = detail.File
			}
		case m.Text == asyncMessage:
			d.Code = diag.CodeAsync
			d.Hint = "rendering is synchronous; call functions directly and drop async/await"
		case m.PluginName == "url-resolver":
			d.Code = diag.CodeImport
			d.Hint = "package addresses look like github.com/<owner>/<repo>@<tag-or-branch>"
		case noExportRe.MatchString(m.Text):
			d = t.missingExportDiagnostic(m.Text, baseDir)
		case strings.HasPrefix(m.Text, "Could not resolve"):
			d.Code = diag.CodeImport
			d.Hint = importHint(m.Text)
		}
		if loc := m.Location; loc != nil {
			d.File = DisplayPath(loc.File, baseDir)
			d.Line = loc.Line
			d.Column = loc.Column + 1
			d.LineText = loc.LineText
		}
		list = append(list, d)
	}
	return list
}

func importHint(text string) string {
	spec := text
	if i := strings.IndexByte(text, '"'); i >= 0 {
		spec = strings.Trim(text[i:], `"`)
		if j := strings.IndexByte(spec, '"'); j >= 0 {
			spec = spec[:j]
		}
	}
	if strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") {
		return "paths are relative to the importing file; .ts and .ct extensions are added automatically"
	}
	return npmHint
}

const npmHint = "ct doesn't use npm; import packages by URL, e.g. github.com/cloudticon/k8s@master"

// DisplayPath shortens a source path for messages: files in the project
// become relative ("lib/app.ct"), files from the package cache become their
// import path ("github.com/cloudticon/k8s@master/resource.ts").
func DisplayPath(path, baseDir string) string {
	if path == "" {
		return path
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(baseDir, path)
	}
	// The project first: a remote source is itself inside the cache.
	if baseDir != "" {
		if rel, err := filepath.Rel(baseDir, abs); err == nil && !strings.HasPrefix(rel, "..") {
			rel = filepath.ToSlash(rel)
			// A vendored package shows as its import path, like a cached one.
			if rest, ok := strings.CutPrefix(rel, "vendor/"); ok && looksLikePackagePath(rest) {
				return rest
			}
			return rel
		}
	}
	if cacheDir, err := cache.CacheDir(); err == nil {
		if rel, err := filepath.Rel(cacheDir, abs); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return abs
}

// looksLikePackagePath matches host.tld/.../name@version/...
func looksLikePackagePath(p string) bool {
	host, rest, ok := strings.Cut(p, "/")
	return ok && strings.Contains(host, ".") && strings.Contains(rest, "@")
}

var noExportRe = regexp.MustCompile(`^No matching export in "(.*)" for import "(.*)"$`)

// missingExportDiagnostic rewrites esbuild's "No matching export" (which
// names the file in the cache and carries the code "syntax") into an import
// diagnostic that names the package, suggests the closest export and lists
// what the module exports.
func (t *Transpiler) missingExportDiagnostic(text, baseDir string) diag.Diagnostic {
	m := noExportRe.FindStringSubmatch(text)
	file, name := m[1], m[2]
	if !filepath.IsAbs(file) {
		file = filepath.Join(baseDir, file)
	}
	where := DisplayPath(file, baseDir)
	inCache := false
	if cacheDir, err := cache.CacheDir(); err == nil {
		if rel, err := filepath.Rel(cacheDir, file); err == nil && !strings.HasPrefix(rel, "..") {
			inCache = true
		}
	}
	if inCache {
		where = packageAddress(where)
	}

	d := diag.Diagnostic{Code: diag.CodeImport}
	if inCache {
		d.Message = fmt.Sprintf("package %s has no export %q", where, name)
	} else {
		d.Message = fmt.Sprintf("%s has no export %q", where, name)
	}
	exports := t.moduleExports(file)
	if len(exports) == 0 {
		d.Hint = "the module exports nothing by that name; check the import against the package's index file"
		return d
	}
	if best := closestName(name, exports); best != "" {
		d.Hint = fmt.Sprintf("did you mean %q? ", best)
	}
	d.Hint += "exports: " + strings.Join(exports, ", ")
	return d
}

// packageAddress cuts a cache-relative path down to the package:
// "github.com/o/r@v1/lib/x.ts" becomes "github.com/o/r@v1".
func packageAddress(rel string) string {
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		if strings.Contains(p, "@") {
			return strings.Join(parts[:i+1], "/")
		}
	}
	return rel
}

// moduleExports lists the names a module exports (following re-exports) by
// bundling it once more as an ES module and reading esbuild's metafile.
func (t *Transpiler) moduleExports(file string) []string {
	res := api.Build(api.BuildOptions{
		EntryPoints:       []string{file},
		AbsWorkingDir:     filepath.Dir(file),
		Bundle:            true,
		Format:            api.FormatESModule,
		Platform:          api.PlatformNeutral,
		Write:             false,
		Metafile:          true,
		LogLevel:          api.LogLevelSilent,
		ResolveExtensions: []string{".ts", ".ct", ".tsx", ".js", ".json"},
		Loader:            map[string]api.Loader{".ts": api.LoaderTS, ".ct": api.LoaderTS},
		Plugins:           []api.Plugin{t.urlResolverPlugin()},
	})
	if res.Metafile == "" {
		return nil
	}
	var meta struct {
		Outputs map[string]struct {
			Exports []string `json:"exports"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal([]byte(res.Metafile), &meta); err != nil {
		return nil
	}
	var names []string
	for _, out := range meta.Outputs {
		names = append(names, out.Exports...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// closestName returns the candidate nearest to name, or "" when nothing is
// close enough to be a likely typo.
func closestName(name string, candidates []string) string {
	best, bestDist := "", 1<<30
	lower := strings.ToLower(name)
	for _, c := range candidates {
		dist := levenshtein(lower, strings.ToLower(c))
		if dist < bestDist {
			best, bestDist = c, dist
		}
	}
	limit := max(len(name)/3, 2)
	if bestDist > limit {
		return ""
	}
	return best
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}
