package validate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/manifest"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// A schema registered by a resource factory (`__ct_registerSchema`) is
// `{spec?, topLevel?, status?}`, each part an OpenAPI v3 object as
// cloudticon/k8s's toOpenAPI writes it. Custom resources are checked against
// the subset of structural schemas listed below; everything else in a schema
// (formats, patterns, lengths, CEL rules) is left to the API server.
//
// Schemas and objects are goja exports, so values are checked defensively: a
// schema part of an unexpected type is ignored, never trusted or panicked on.

// rootFieldsNotChecked are the top-level fields a schema never covers.
var rootFieldsNotChecked = map[string]bool{
	"apiVersion": true, "kind": true, "metadata": true, "spec": true, "status": true,
}

// problem is one schema violation, already in diagnostic terms.
type problem struct {
	code, path, message, hint string
}

func (p problem) diagnostic(res manifest.Resource) diag.Diagnostic {
	return diag.Diagnostic{
		Code:     p.code,
		Message:  p.message,
		Resource: manifest.Ref(res),
		Path:     p.path,
		Hint:     p.hint,
	}
}

type schemaChecker struct {
	what     string // e.g. `example.com/v1 Widget`, for hints
	problems []problem
}

// checkSchema checks spec against schema.spec and the other top-level fields
// against schema.topLevel. Problems come in path order: object keys sorted,
// array items by index.
func checkSchema(res manifest.Resource, schema map[string]any) []problem {
	apiVersion, _ := res["apiVersion"].(string)
	kind, _ := res["kind"].(string)
	c := &schemaChecker{what: apiVersion + " " + kind}

	spec, _ := schema["spec"].(map[string]any)
	top, _ := schema["topLevel"].(map[string]any)
	o := objectSchemaOf(top)

	names := map[string]bool{}
	if spec != nil && res["spec"] != nil {
		names["spec"] = true
	}
	if top != nil && !o.acceptsAnything() {
		for k, v := range res {
			if !rootFieldsNotChecked[k] && v != nil {
				names[k] = true
			}
		}
		for k := range o.required {
			if !rootFieldsNotChecked[k] {
				names[k] = true
			}
		}
	}
	for _, name := range sortedSet(names) {
		if name == "spec" {
			c.value(res["spec"], spec, field.NewPath("spec"))
			continue
		}
		c.member(map[string]any(res), name, o, nil)
	}
	return c.problems
}

// objectSchema is the part of a schema that governs an object's keys.
type objectSchema struct {
	properties map[string]any
	required   map[string]bool
	additional map[string]any // schema of keys not in properties
	open       bool           // keys not in properties are allowed
}

func objectSchemaOf(s map[string]any) objectSchema {
	o := objectSchema{required: map[string]bool{}}
	o.properties, _ = s["properties"].(map[string]any)
	if list, ok := s["required"].([]any); ok {
		for _, item := range list {
			if name, ok := item.(string); ok {
				o.required[name] = true
			}
		}
	}
	switch add := s["additionalProperties"].(type) {
	case map[string]any:
		o.additional = add
	case bool:
		o.open = add
	}
	o.open = o.open || truthy(s["x-kubernetes-preserve-unknown-fields"])
	return o
}

// acceptsAnything: an object without properties and without a schema for
// other keys (`{type: object}`, e.g. a hand-written `spec: {} as any`).
func (o objectSchema) acceptsAnything() bool {
	return len(o.properties) == 0 && o.additional == nil
}

func (c *schemaChecker) add(code string, path *field.Path, message, hint string) {
	c.problems = append(c.problems, problem{code: code, path: path.String(), message: message, hint: hint})
}

// value checks one value against its schema. nil counts as absent: ct drops
// nulls when rendering.
func (c *schemaChecker) value(v any, s map[string]any, path *field.Path) {
	if v == nil || s == nil || truthy(s["x-kubernetes-preserve-unknown-fields"]) {
		return
	}
	if truthy(s["x-kubernetes-int-or-string"]) {
		if _, isString := v.(string); !isString && !isNumber(v) {
			c.wrongType(v, "a string or a number", path)
			return
		}
		c.enum(v, s, path)
		return
	}
	typ, _ := s["type"].(string)
	switch typ {
	case "object":
		o := objectSchemaOf(s)
		if o.acceptsAnything() {
			return
		}
		m, ok := v.(map[string]any)
		if !ok {
			c.wrongType(v, "an object", path)
			return
		}
		c.object(m, o, path)
	case "array":
		list, ok := v.([]any)
		if !ok {
			c.wrongType(v, "an array", path)
			return
		}
		if items, ok := s["items"].(map[string]any); ok {
			for i, item := range list {
				c.value(item, items, path.Index(i))
			}
		}
	case "string":
		if _, ok := v.(string); !ok {
			c.wrongType(v, "a string", path)
			return
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			c.wrongType(v, "a boolean", path)
			return
		}
	case "integer", "number":
		// z.number() emits integer for every number, so both take any number.
		if !isNumber(v) {
			c.wrongType(v, "a number", path)
			return
		}
	}
	c.enum(v, s, path)
}

func (c *schemaChecker) object(m map[string]any, o objectSchema, path *field.Path) {
	names := map[string]bool{}
	for k, v := range m {
		if v != nil {
			names[k] = true
		}
	}
	for k := range o.required {
		names[k] = true
	}
	for _, name := range sortedSet(names) {
		c.member(m, name, o, path)
	}
}

// member checks the key name of object m; parent is nil at the object root.
func (c *schemaChecker) member(m map[string]any, name string, o objectSchema, parent *field.Path) {
	path := field.NewPath(name)
	if parent != nil {
		path = parent.Child(name)
	}
	v := m[name]
	if v == nil {
		if o.required[name] {
			c.add(diag.CodeMissingField, path, fmt.Sprintf("missing required field %q", name),
				fmt.Sprintf("the schema of %s requires %s; set it in the factory call", c.what, path))
		}
		return
	}
	if ps, ok := o.properties[name]; ok {
		s, _ := ps.(map[string]any)
		c.value(v, s, path)
		return
	}
	switch {
	case o.additional != nil:
		if parent != nil {
			path = parent.Key(name)
		}
		c.value(v, o.additional, path)
	case o.open:
	default:
		c.add(diag.CodeUnknownField, path, fmt.Sprintf("unknown field %q", name),
			"check the field name and nesting; the schema of "+c.what+" has "+fieldList(o.properties)+" there; if the CRD is newer than its package, pass --validate=false")
	}
}

func (c *schemaChecker) wrongType(v any, want string, path *field.Path) {
	hint := "the schema of " + c.what + " wants " + want + " at " + path.String()
	if want == "a string" {
		hint = "convert it in code with String(...), quote it in the values file, or pass it with --set-string"
	}
	c.add(diag.CodeInvalidValue, path, fmt.Sprintf("expected %s, got %s", want, valueTypeName(v)), hint)
}

func (c *schemaChecker) enum(v any, s map[string]any, path *field.Path) {
	allowed, ok := s["enum"].([]any)
	if !ok || len(allowed) == 0 {
		return
	}
	for _, a := range allowed {
		if sameValue(v, a) {
			return
		}
	}
	values := make([]string, len(allowed))
	for i, a := range allowed {
		values[i] = formatValue(a)
	}
	c.add(diag.CodeInvalidValue, path,
		fmt.Sprintf("unsupported value %s: supported values: %s", formatValue(v), strings.Join(values, ", ")),
		"use one of the supported values")
}

// fieldList names up to 12 properties, sorted, for a hint.
func fieldList(props map[string]any) string {
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	more := ""
	if len(names) > 12 {
		more = fmt.Sprintf(" and %d more", len(names)-12)
		names = names[:12]
	}
	return strings.Join(names, ", ") + more
}

func sortedSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func truthy(v any) bool {
	b, _ := v.(bool)
	return b
}

func isNumber(v any) bool {
	_, ok := toFloat(v)
	return ok
}

// toFloat reads any Go numeric type a goja export or JSON decode yields.
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func sameValue(a, b any) bool {
	if fa, ok := toFloat(a); ok {
		fb, ok := toFloat(b)
		return ok && fa == fb
	}
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	}
	return reflect.DeepEqual(a, b)
}

func formatValue(v any) string {
	if f, ok := toFloat(v); ok {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	switch val := v.(type) {
	case string:
		return strconv.Quote(val)
	case bool:
		return strconv.FormatBool(val)
	}
	return valueTypeName(v)
}

func valueTypeName(v any) string {
	switch {
	case v == nil:
		return "null"
	case isNumber(v):
		return "a number"
	}
	switch v.(type) {
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", v)
}
