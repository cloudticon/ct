package engine

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/packages"
	"github.com/dop251/goja"
	"github.com/evanw/esbuild/pkg/api"
)

// Kinds of a package export.
const (
	// ExportFactory is a function that carries the schema of its input
	// (defineFactory of cloudticon/k8s).
	ExportFactory  = "factory"
	ExportFunction = "function"
	// ExportObject is an object with functions in it, e.g. `app` with app.web.
	ExportObject   = "object"
	ExportConstant = "constant"
)

// PackageInfo describes what a package exports at runtime. TypeScript types
// do not exist there, so they are not in it.
type PackageInfo struct {
	// Dir is the package's directory: in the cache or in vendor/.
	Dir     string
	Exports []PackageExport
}

// PackageExport is one export, or a member of an exported object.
type PackageExport struct {
	// Name is the full name, with dots for a member: "app.web".
	Name string `json:"name"`
	Kind string `json:"kind"`
	// File (absolute) and Line are where it is defined. Line is 0 when only
	// the file is known, File is "" when neither is.
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
	// Input is the type of a factory's argument and Options are its fields,
	// nested ones included, in the order of the schema. Nil for other kinds.
	Input   string          `json:"input,omitempty"`
	Options []FactoryOption `json:"options,omitzero"`
	// Members of an object, in its order.
	Members []PackageExport `json:"members,omitempty"`
}

// FactoryOption is one field of a factory's input. Name is a path: "[]"
// stands for the items of a list, "<key>" for the keys of a map.
type FactoryOption struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	// Default is JSON, nil when the schema has no default.
	Default     json.RawMessage `json:"default,omitempty"`
	Description string          `json:"description,omitempty"`
}

const (
	// packageEntry is the name of the virtual file that imports the package.
	packageEntry = "<package>"
	// packageGlobal is where that file leaves the package's exports.
	packageGlobal = "__ct_package"
)

// mappedPackageEntry is packageEntry as positions from the source map name it.
var mappedPackageEntry = url.PathEscape(packageEntry)

//go:embed pkginspect.js
var inspectScript string

// InspectPackage loads the package at address ("github.com/o/r@v1", with an
// optional sub-path) the way an import does, runs it with the globals and
// limits of a render and describes its exports. Errors are diag.List.
func (t *Transpiler) InspectPackage(address string) (*PackageInfo, error) {
	js, err := t.bundlePackage(address)
	if err != nil {
		return nil, err
	}
	run, err := runBundle(ExecuteOpts{JSCode: js, SourceDir: t.projectDir})
	if err != nil {
		return nil, err
	}
	defer run.stop()

	// Under the bundle's name, so its frames stay out of diagnostics.
	described, err := run.vm.RunScript(bundleName, inspectScript)
	if err != nil {
		return nil, runtimeDiagnostics(err, t.projectDir)
	}
	info := &PackageInfo{Dir: t.inspectedDir()}
	if err := json.Unmarshal([]byte(described.String()), &info.Exports); err != nil {
		return nil, fmt.Errorf("reading the exports of %s: %w", address, err)
	}

	prg, err := goja.Parse(bundleName, js)
	if err != nil {
		return nil, diag.Errorf(diag.CodeSyntax, "parsing bundle: %v", err)
	}
	newDefinitions(prg, js, t.projectDir, t.Inputs()).locate(info.Exports)
	return info, nil
}

// bundlePackage bundles a virtual entry file that imports the package and
// leaves its exports in packageGlobal.
func (t *Transpiler) bundlePackage(address string) (string, error) {
	quoted, err := json.Marshal(address)
	if err != nil {
		return "", err
	}
	t.resetRoots()
	t.resetRequests()
	opts := t.buildOptions("", t.projectDir)
	opts.EntryPoints = nil
	opts.Stdin = &api.StdinOptions{
		Contents:   fmt.Sprintf("import * as pkg from %s;\nglobalThis.%s = pkg;\n", quoted, packageGlobal),
		ResolveDir: t.projectDir,
		Sourcefile: packageEntry,
		Loader:     api.LoaderTS,
	}
	js, err := t.build(opts, address)
	if dir := t.inspectedDir(); err != nil && dir != "" {
		_, subPath := packages.SplitPackagePath(address)
		if packages.IsURLImport(address) {
			subPath = "" // the whole of it is the package's URL
		}
		if _, statErr := os.Stat(ResolveFilePath(dir, subPath)); statErr != nil {
			return "", diag.List{{
				Code:    diag.CodeImport,
				Message: fmt.Sprintf("nothing to import at %s", address),
				Hint:    fmt.Sprintf("%s has no index.ts or index.ct (or, for a sub-path, no file of that name)", filepath.Join(dir, subPath)),
			}}
		}
	}
	if list, ok := err.(diag.List); ok {
		// The user did not write the virtual file: no position in it.
		for i, d := range list {
			if d.File == packageEntry {
				list[i].File, list[i].Line, list[i].Column, list[i].LineText = "", 0, 0, ""
			}
		}
	}
	return js, err
}

// inspectedDir is the directory of the package the virtual entry file
// imported in the last bundle, "" when it did not resolve.
func (t *Transpiler) inspectedDir() string {
	for _, r := range t.Requests() {
		if r.Importer == filepath.Join(t.projectDir, packageEntry) {
			return r.Dir
		}
	}
	return ""
}

// Find returns the export with the given full name, e.g. "app.web".
func (p *PackageInfo) Find(name string) *PackageExport {
	return findExport(p.Exports, name)
}

func findExport(exports []PackageExport, name string) *PackageExport {
	for i := range exports {
		e := &exports[i]
		if e.Name == name {
			return e
		}
		if strings.HasPrefix(name, e.Name+".") {
			if m := findExport(e.Members, name); m != nil {
				return m
			}
		}
	}
	return nil
}

// UnknownExport is the diagnostic for a name the package at address does not
// export, with the closest full name and the names next to it.
func (p *PackageInfo) UnknownExport(address, name string) diag.Diagnostic {
	d := diag.Diagnostic{
		Code:    diag.CodeImport,
		Message: fmt.Sprintf("package %s has no export %q", address, name),
	}
	if len(p.Exports) == 0 {
		d.Hint = "the package exports nothing at runtime; TypeScript types are not listed"
		return d
	}
	all := exportNames(p.Exports, true)
	best := ""
	// "web" is more likely "app.web" than a short name with two other letters.
	for _, n := range all {
		if strings.HasSuffix(n, "."+name) {
			best = n
			break
		}
	}
	if best == "" {
		best = closestName(name, all)
	}
	if best != "" {
		d.Hint = fmt.Sprintf("did you mean %q? ", best)
	}
	label, known := "exports", p.Exports
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		if parent := p.Find(name[:i]); parent != nil && len(parent.Members) > 0 {
			label, known = "members of "+parent.Name, parent.Members
		}
	}
	d.Hint += label + ": " + strings.Join(exportNames(known, false), ", ")
	return d
}

func exportNames(exports []PackageExport, deep bool) []string {
	var names []string
	for _, e := range exports {
		names = append(names, e.Name)
		if deep {
			names = append(names, exportNames(e.Members, true)...)
		}
	}
	slices.Sort(names)
	return names
}
