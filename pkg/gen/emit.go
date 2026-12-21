package gen

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

const indent = "  "

var identifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// Module returns a whole TypeScript module: header (written as given, one
// or more comment lines), the eslint marker, the import of resource and z
// from importPath and one resource() factory per kind, sorted by kind.
func Module(kinds []Kind, header, importPath string, resolve Resolver) []byte {
	if importPath == "" {
		importPath = "../../"
	}
	sorted := append([]Kind(nil), kinds...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Kind < sorted[j].Kind })

	e := emitter{resolve: resolve}
	var b strings.Builder
	b.WriteString(strings.TrimRight(header, "\n"))
	b.WriteString("\n/* eslint-disable */\n\n")
	b.WriteString("import { resource, z } from " + quote(importPath) + ";\n")
	for _, k := range sorted {
		b.WriteString("\n")
		e.kind(&b, k)
	}
	return []byte(b.String())
}

type emitter struct {
	resolve Resolver
}

func (e emitter) kind(b *strings.Builder, k Kind) {
	apiVersion := k.Version
	if k.Group != "" {
		apiVersion = k.Group + "/" + k.Version
	}
	b.WriteString("export const " + factoryName(k.Kind) + " = /* @__PURE__ */ resource(" +
		quote(apiVersion) + ", " + quote(k.Kind) + ", {\n")
	b.WriteString(indent + "scope: " + quote(k.Scope) + ",\n")
	if len(k.ShortNames) > 0 {
		b.WriteString(indent + "shortNames: " + stringList(k.ShortNames) + ",\n")
	}
	if k.Spec != nil || k.TopLevel == nil {
		b.WriteString(indent + "spec: " + e.shape(k.Spec, nil, 2) + ",\n")
	}
	if k.TopLevel != nil {
		b.WriteString(indent + "topLevel: " + e.shape(k.TopLevel, nil, 2) + ",\n")
	}
	if k.Status != nil {
		b.WriteString(indent + "status: " + e.shape(k.Status, nil, 2) + ",\n")
	}
	b.WriteString("});\n")
}

// shape writes the properties of s as an object literal whose fields are
// indented depth levels; "{}" when s has none.
func (e emitter) shape(s *Schema, path []string, depth int) string {
	if s == nil {
		return "{}"
	}
	s, path, ok := e.expand(s, path)
	if !ok || len(s.Properties) == 0 {
		return "{}"
	}
	return "{\n" + e.fields(s, path, depth) + strings.Repeat(indent, depth-1) + "}"
}

// fields writes one line per property of s, sorted by name, each ending in
// ",\n"; a property not in required is optional.
func (e emitter) fields(s *Schema, path []string, depth int) string {
	required := map[string]bool{}
	for _, name := range s.Required {
		required[name] = true
	}
	names := make([]string, 0, len(s.Properties))
	for name := range s.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		expr := e.zod(s.Properties[name], path, depth)
		if !required[name] {
			expr += ".optional()"
		}
		b.WriteString(strings.Repeat(indent, depth) + key(name) + ": " + expr + ",\n")
	}
	return b.String()
}

// zod returns the z expression for s on a line indented depth levels.
func (e emitter) zod(s *Schema, path []string, depth int) string {
	s, path, ok := e.expand(s, path)
	if !ok {
		return "z.unknown()"
	}
	if s.IntOrString || s.Format == "int-or-string" || stringOrNumber(s.OneOf) {
		return "z.intOrString()"
	}
	if s.PreserveUnknown {
		return "z.unknown()"
	}
	if values, ok := stringEnum(s.Enum); ok {
		return "z.enum(" + stringList(values) + ")"
	}
	switch s.Type {
	case "string":
		return "z.string()"
	case "integer", "number":
		return "z.number()"
	case "boolean":
		return "z.boolean()"
	case "array":
		return e.array(s, path, depth)
	case "object", "":
		switch {
		case len(s.Properties) > 0:
			return "z.object({\n" + e.fields(s, path, depth+1) + strings.Repeat(indent, depth) + "})"
		case s.AdditionalProperties != nil:
			return "z.record(" + e.zod(s.AdditionalProperties, path, depth) + ")"
		case s.Items != nil && s.Type == "":
			return e.array(s, path, depth)
		case s.Type == "object":
			return "z.record(z.unknown())"
		}
	}
	return "z.unknown()"
}

func (e emitter) array(s *Schema, path []string, depth int) string {
	if s.Items == nil {
		return "z.array(z.unknown())"
	}
	return "z.array(" + e.zod(s.Items, path, depth) + ")"
}

// expand follows $ref and merges allOf. path holds the refs being expanded
// above s; it comes back with the refs s itself went through, for its
// children. ok is false for a $ref cycle or a $ref that does not resolve.
func (e emitter) expand(s *Schema, path []string) (*Schema, []string, bool) {
	if s.Ref != "" {
		for _, ref := range path {
			if ref == s.Ref {
				return nil, path, false
			}
		}
		if e.resolve == nil {
			return nil, path, false
		}
		target, ok := e.resolve(s.Ref)
		if !ok || target == nil {
			return nil, path, false
		}
		return e.expand(target, append(path[:len(path):len(path)], s.Ref))
	}
	if len(s.AllOf) == 0 {
		return s, path, true
	}
	merged := *s
	merged.AllOf = nil
	merged.Properties = nil
	props := map[string]*Schema{}
	for name, p := range s.Properties {
		props[name] = p
	}
	merged.Required = append([]string(nil), s.Required...)
	childPath := path
	for _, item := range s.AllOf {
		part, partPath, ok := e.expand(item, path)
		if !ok {
			continue
		}
		for _, ref := range partPath[len(path):] {
			childPath = append(childPath[:len(childPath):len(childPath)], ref)
		}
		if merged.Type == "" {
			merged.Type = part.Type
		}
		if merged.Format == "" {
			merged.Format = part.Format
		}
		if merged.Enum == nil {
			merged.Enum = part.Enum
		}
		if merged.Items == nil {
			merged.Items = part.Items
		}
		if merged.AdditionalProperties == nil {
			merged.AdditionalProperties = part.AdditionalProperties
		}
		if merged.OneOf == nil {
			merged.OneOf = part.OneOf
		}
		for name, p := range part.Properties {
			if _, exists := props[name]; !exists {
				props[name] = p
			}
		}
		merged.Required = append(merged.Required, part.Required...)
		merged.IntOrString = merged.IntOrString || part.IntOrString
		merged.PreserveUnknown = merged.PreserveUnknown || part.PreserveUnknown
	}
	if len(props) > 0 {
		merged.Properties = props
	}
	return &merged, childPath, true
}

// stringOrNumber reports whether a oneOf is exactly one plain string branch
// and one plain number or integer branch, as Kubernetes writes Quantity.
// A branch is plain when it has a type (and maybe a format) and nothing else
// that constrains it.
func stringOrNumber(branches []*Schema) bool {
	if len(branches) != 2 {
		return false
	}
	str, num := 0, 0
	for _, b := range branches {
		if b == nil || b.Ref != "" || len(b.Enum) > 0 || len(b.Properties) > 0 || b.Items != nil ||
			b.AdditionalProperties != nil || len(b.AllOf) > 0 || len(b.OneOf) > 0 || b.IntOrString || b.PreserveUnknown {
			return false
		}
		switch b.Type {
		case "string":
			str++
		case "number", "integer":
			num++
		}
	}
	return str == 1 && num == 1
}

// stringEnum returns the string values of an enum in schema order, without
// nulls. ok is false when the enum is empty or holds a non-string value.
func stringEnum(values []any) ([]string, bool) {
	var out []string
	for _, v := range values {
		switch v := v.(type) {
		case nil:
		case string:
			out = append(out, v)
		default:
			return nil, false
		}
	}
	return out, len(out) > 0
}

func stringList(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = quote(v)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

// key writes a property name bare when it is a JS identifier, else as a
// JSON string.
func key(name string) string {
	if identifier.MatchString(name) {
		return name
	}
	return quote(name)
}

func quote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}

// factoryName turns a kind into its factory's name: the leading run of
// capitals is lowercased, except its last capital when a lowercase letter
// follows it (CSIDriver → csiDriver, ConfigMap → configMap, URL → url). A
// name that is a JavaScript reserved word gets a "_" suffix (Function →
// function_, Package → package_).
func factoryName(kind string) string {
	n := 0
	for n < len(kind) && kind[n] >= 'A' && kind[n] <= 'Z' {
		n++
	}
	if n > 1 && n < len(kind) && kind[n] >= 'a' && kind[n] <= 'z' {
		n--
	}
	name := strings.ToLower(kind[:n]) + kind[n:]
	if reservedWords[name] || importedNames[name] {
		name += "_"
	}
	return name
}

// importedNames are the bindings every generated module imports
// (`import { resource, z } from ...`); a factory with one of them would
// redeclare the import.
var importedNames = map[string]bool{"resource": true, "z": true}

// reservedWords are the names a factory cannot have: the ES2022 reserved
// words, including those reserved only in strict mode and in modules (the
// generated files are modules), plus arguments and eval.
var reservedWords = map[string]bool{
	"await": true, "break": true, "case": true, "catch": true, "class": true,
	"const": true, "continue": true, "debugger": true, "default": true,
	"delete": true, "do": true, "else": true, "enum": true, "export": true,
	"extends": true, "false": true, "finally": true, "for": true,
	"function": true, "if": true, "implements": true, "import": true,
	"in": true, "instanceof": true, "interface": true, "let": true,
	"new": true, "null": true, "package": true, "private": true,
	"protected": true, "public": true, "return": true, "static": true,
	"super": true, "switch": true, "this": true, "throw": true, "true": true,
	"try": true, "typeof": true, "var": true, "void": true, "while": true,
	"with": true, "yield": true, "arguments": true, "eval": true,
}
