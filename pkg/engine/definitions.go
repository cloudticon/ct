package engine

import (
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/file"
)

// definitions finds where the exports of a package are defined, from the
// bundle esbuild made of it:
//
//	(() => {
//	  // ../o/r@v1/lib.ct                 the file of the statements below it
//	  var lib_exports = {};
//	  __export(lib_exports, { web: () => web2 });
//	  var web2 = (a) => a;
//
//	  // <package>
//	  globalThis.__ct_package = lib_exports;
//	})();
//
// esbuild has already followed re-exports and aliases and renamed what
// collides, so each name leads to one top-level declaration. The comment gives
// its file and the source map its line. A line is reported only when both
// name the same file: esbuild leaves some code (the *_exports objects, JSON)
// unmapped, and the source map then answers with its neighbour.
//
// A member gets a line of its own only when it is certain which property it
// is; one that a call, a computed key or a later change may have put there is
// placed at its object.
type definitions struct {
	js     string
	base   int
	src    *file.File
	dir    string
	inputs map[string]bool

	decls map[string]declaration
	// namespaces are the *_exports objects: export name → local name.
	namespaces map[string]map[string]string
	// entry is the namespace of the package itself.
	entry string
	// changed are the object literals whose properties are not certain.
	changed map[*ast.ObjectLiteral]bool
	// reassigned are the names that may not hold the value they start with.
	reassigned map[string]bool
}

// declaration is a top-level name of the bundle.
type declaration struct {
	idx   file.Idx
	value ast.Expression
	// file is the path of the module as esbuild shows it, "" when unknown.
	file string
}

func newDefinitions(prg *ast.Program, js, dir string, inputs []string) *definitions {
	d := &definitions{
		js: js, base: prg.File.Base(), src: prg.File, dir: dir, inputs: map[string]bool{},
		decls: map[string]declaration{}, namespaces: map[string]map[string]string{},
		changed: map[*ast.ObjectLiteral]bool{}, reassigned: map[string]bool{},
	}
	for _, in := range inputs {
		d.inputs[in] = true
	}
	module := ""
	body := bundleBody(prg)
	for _, stmt := range body {
		if m := d.moduleComment(stmt.Idx0()); m != "" {
			module = m
		}
		d.read(stmt, module)
	}
	d.findChanged(body)
	return d
}

// bundleBody returns the statements inside the bundle's (() => { ... })().
func bundleBody(prg *ast.Program) []ast.Statement {
	for _, stmt := range prg.Body {
		es, ok := stmt.(*ast.ExpressionStatement)
		if !ok {
			continue
		}
		call, ok := es.Expression.(*ast.CallExpression)
		if !ok {
			continue
		}
		if fn, ok := call.Callee.(*ast.ArrowFunctionLiteral); ok {
			if block, ok := fn.Body.(*ast.BlockStatement); ok {
				return block.List
			}
		}
	}
	return nil
}

// moduleComment returns the path in the comment line right above the
// statement at idx, "" when there is none. esbuild drops the comments of the
// sources, so only its own are there; the path must still be a loaded file.
func (d *definitions) moduleComment(idx file.Idx) string {
	at := int(idx) - d.base
	if at < 0 || at > len(d.js) {
		return ""
	}
	line := strings.LastIndexByte(d.js[:at], '\n')
	if line < 0 {
		return ""
	}
	above := d.js[strings.LastIndexByte(d.js[:line], '\n')+1 : line]
	name, ok := strings.CutPrefix(strings.TrimSpace(above), "// ")
	if !ok || (name != packageEntry && !d.inputs[realPath(d.abs(name))]) {
		return ""
	}
	return name
}

// abs is the absolute path of a module path, which is relative to dir.
func (d *definitions) abs(name string) string {
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	return filepath.Join(d.dir, filepath.FromSlash(name))
}

func (d *definitions) read(stmt ast.Statement, module string) {
	switch s := stmt.(type) {
	case *ast.VariableStatement:
		d.declare(s.List, module)
	case *ast.LexicalDeclaration:
		d.declare(s.List, module)
	case *ast.FunctionDeclaration:
		if n := s.Function.Name; n != nil {
			d.decls[n.Name.String()] = declaration{idx: n.Idx, value: s.Function, file: module}
		}
	case *ast.ExpressionStatement:
		switch e := s.Expression.(type) {
		case *ast.CallExpression:
			d.readNamespace(e)
		case *ast.AssignExpression:
			left, ok := e.Left.(*ast.DotExpression)
			right, isIdent := e.Right.(*ast.Identifier)
			if ok && isIdent && left.Identifier.Name.String() == packageGlobal {
				d.entry = right.Name.String()
			}
		}
	}
}

func (d *definitions) declare(list []*ast.Binding, module string) {
	for _, b := range list {
		d.declareTarget(b.Target, b.Initializer, module)
	}
}

// declareTarget records the names a binding declares; the names inside a
// destructuring pattern have a position but no value of their own.
func (d *definitions) declareTarget(target, value ast.Expression, module string) {
	switch t := target.(type) {
	case *ast.Identifier:
		d.decls[t.Name.String()] = declaration{idx: t.Idx, value: value, file: module}
	case *ast.AssignExpression: // a default value inside a pattern
		d.declareTarget(t.Left, nil, module)
	case *ast.ArrayPattern:
		for _, e := range t.Elements {
			d.declareTarget(e, nil, module)
		}
		d.declareTarget(t.Rest, nil, module)
	case *ast.ObjectPattern:
		for _, p := range t.Properties {
			switch p := p.(type) {
			case *ast.PropertyShort:
				d.declareTarget(&p.Name, nil, module)
			case *ast.PropertyKeyed:
				d.declareTarget(p.Value, nil, module)
			}
		}
		d.declareTarget(t.Rest, nil, module)
	}
}

// readNamespace records __export(x_exports, { name: () => local, ... }).
func (d *definitions) readNamespace(call *ast.CallExpression) {
	callee, ok := call.Callee.(*ast.Identifier)
	if !ok || !strings.HasPrefix(callee.Name.String(), "__export") || len(call.ArgumentList) != 2 {
		return
	}
	target, ok := call.ArgumentList[0].(*ast.Identifier)
	names, isObject := call.ArgumentList[1].(*ast.ObjectLiteral)
	if !ok || !isObject {
		return
	}
	exports := map[string]string{}
	for _, p := range names.Value {
		keyed, ok := p.(*ast.PropertyKeyed)
		if !ok {
			continue
		}
		key, _, _ := propertyKey(keyed)
		exports[key] = "" // known, until its declaration is found
		getter, ok := keyed.Value.(*ast.ArrowFunctionLiteral)
		if !ok {
			continue
		}
		if body, ok := getter.Body.(*ast.ExpressionBody); ok {
			if local, ok := body.Expression.(*ast.Identifier); ok {
				exports[key] = local.Name.String()
			}
		}
	}
	d.namespaces[target.Name.String()] = exports
}

// propertyKey returns the name of a property of an object literal and where
// it stands; ok is false when the name is not known: for spreads, computed keys
// and numbers like 1e3, whose name is not how they are written.
func propertyKey(p ast.Property) (name string, idx file.Idx, ok bool) {
	switch p := p.(type) {
	case *ast.PropertyShort:
		return p.Name.Name.String(), p.Name.Idx, true
	case *ast.PropertyKeyed:
		if p.Computed {
			return "", 0, false
		}
		switch k := p.Key.(type) {
		case *ast.StringLiteral:
			return k.Value.String(), k.Idx, true
		case *ast.Identifier:
			return k.Name.String(), k.Idx, true
		case *ast.NumberLiteral:
			n, err := strconv.Atoi(k.Literal)
			return k.Literal, k.Idx, err == nil && strconv.Itoa(n) == k.Literal
		}
	}
	return "", 0, false
}

// place is a position in the sources. Line is 0 when only the file is known.
type place struct {
	file string
	line int
}

// locate fills in File and Line of the exports and their members.
func (d *definitions) locate(exports []PackageExport) {
	names := d.namespaces[d.entry]
	for i := range exports {
		e := &exports[i]
		d.locateLocal(e, names[e.Name], place{})
	}
}

// locateLocal places an export held by the top-level name local, or at
// fallback when there is no such declaration.
func (d *definitions) locateLocal(e *PackageExport, local string, fallback place) {
	decl, ok := d.decls[local]
	if !ok {
		d.locateValue(e, nil, "", fallback)
		return
	}
	if names, ok := d.namespaces[local]; ok {
		// `export * as ns`: a whole file, so no line.
		at := place{}
		if decl.file != "" {
			at.file = d.abs(decl.file)
		}
		e.File, e.Line = at.file, at.line
		for i := range e.Members {
			m := &e.Members[i]
			d.locateLocal(m, names[strings.TrimPrefix(m.Name, e.Name+".")], at)
		}
		return
	}
	value := decl.value
	if d.reassigned[local] {
		value = nil
	}
	d.locateValue(e, value, decl.file, d.place(decl.idx, decl.file))
}

// locateValue places an export at `at` and its members where the object
// literal it is made of defines them; a member that is not certain to come
// from there is placed at the object.
func (d *definitions) locateValue(e *PackageExport, value ast.Expression, module string, at place) {
	e.File, e.Line = at.file, at.line
	for i := range e.Members {
		m := &e.Members[i]
		key := strings.TrimPrefix(m.Name, e.Name+".")
		d.locateMember(m, key, value, module, at, 0)
	}
}

// maxAliases bounds how many names and spreads are followed to an object.
const maxAliases = 10

func (d *definitions) locateMember(m *PackageExport, key string, value ast.Expression, module string, fallback place, depth int) {
	object, module, names := d.objectLiteral(value, module)
	if names != nil {
		d.locateLocal(m, names[key], fallback)
		return
	}
	if object != nil && depth < maxAliases {
		// The last property wins, as it does at runtime.
		for i := len(object.Value) - 1; i >= 0; i-- {
			prop := object.Value[i]
			if spread, ok := prop.(*ast.SpreadElement); ok {
				has, certain := d.hasKey(spread.Expression, key, depth+1)
				if !certain {
					break
				}
				if has {
					d.locateMember(m, key, spread.Expression, module, fallback, depth+1)
					return
				}
				continue
			}
			name, idx, ok := propertyKey(prop)
			if !ok {
				break
			}
			if name != key {
				continue
			}
			at := d.place(idx, module)
			if at.line == 0 {
				at = fallback
			}
			var held ast.Expression
			switch p := prop.(type) {
			case *ast.PropertyShort:
				held = &p.Name
			case *ast.PropertyKeyed:
				held = p.Value
			}
			if id, ok := held.(*ast.Identifier); ok {
				d.locateLocal(m, id.Name.String(), at)
			} else {
				d.locateValue(m, held, module, at)
			}
			return
		}
	}
	d.locateValue(m, nil, module, fallback)
}

// hasKey reports whether value is an object with key, when that is certain.
func (d *definitions) hasKey(value ast.Expression, key string, depth int) (has, certain bool) {
	object, _, names := d.objectLiteral(value, "")
	if names != nil {
		_, has = names[key]
		return has, true
	}
	if object == nil || depth >= maxAliases {
		return false, false
	}
	// From the last property, as in locateMember.
	for i := len(object.Value) - 1; i >= 0; i-- {
		if spread, ok := object.Value[i].(*ast.SpreadElement); ok {
			if has, certain = d.hasKey(spread.Expression, key, depth+1); has || !certain {
				return has, certain
			}
			continue
		}
		name, _, ok := propertyKey(object.Value[i])
		if !ok || name == key {
			return ok, ok
		}
	}
	return false, true
}

// objectLiteral is resolve without the names and literals that change later.
func (d *definitions) objectLiteral(value ast.Expression, module string) (*ast.ObjectLiteral, string, map[string]string) {
	object, module, names := d.resolve(value, module, true)
	if d.changed[object] {
		return nil, "", nil
	}
	return object, module, names
}

// resolve follows top-level names from value to an object literal, with
// the module it is in, or to a namespace; with certain, not through names that
// are assigned again.
func (d *definitions) resolve(value ast.Expression, module string, certain bool) (*ast.ObjectLiteral, string, map[string]string) {
	for range maxAliases {
		switch v := value.(type) {
		case *ast.ObjectLiteral:
			return v, module, nil
		case *ast.Identifier:
			if names, ok := d.namespaces[v.Name.String()]; ok {
				return nil, "", names
			}
			decl, ok := d.decls[v.Name.String()]
			if !ok || certain && d.reassigned[v.Name.String()] {
				return nil, "", nil
			}
			value, module = decl.value, decl.file
		default:
			return nil, "", nil
		}
	}
	return nil, "", nil
}

// place maps a position in the bundle to the sources.
func (d *definitions) place(idx file.Idx, module string) place {
	if module == "" {
		return place{}
	}
	at := place{file: d.abs(module)}
	pos := d.src.Position(int(idx) - d.base)
	if unescaped(pos.Filename) == unescaped(filepath.ToSlash(module)) {
		at.line = pos.Line
	}
	return at
}

// unescaped undoes percent-encoding, for comparing only: source maps encode
// paths, the parser decodes some of it, and cache directories have a %2F of
// their own (release%2F0.1.0).
func unescaped(name string) string {
	if raw, err := url.PathUnescape(name); err == nil {
		name = raw
	}
	return path.Clean(name)
}
