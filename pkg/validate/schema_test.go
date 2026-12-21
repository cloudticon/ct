package validate_test

import (
	"encoding/json"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/manifest"
	"github.com/cloudticon/ct/pkg/validate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const widgetKey = "example.com/v1/Widget"

// schemaOf parses a registered schema the way tests can write it; JSON gives
// float64 numbers and []any lists, as goja exports may.
func schemaOf(t *testing.T, js string) map[string]any {
	t.Helper()
	var s map[string]any
	require.NoError(t, json.Unmarshal([]byte(js), &s), js)
	return s
}

func widget(t *testing.T, rest string) manifest.Resource {
	t.Helper()
	js := `{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": {"name": "w"}`
	if rest != "" {
		js += ", " + rest
	}
	return obj(t, js+"}")
}

func TestSchema_Rejects(t *testing.T) {
	cases := []struct {
		name   string
		schema string
		res    string
		wants  []want
	}{
		{
			"unknown spec field",
			`{"spec": {"type": "object", "properties": {"color": {"type": "string"}}}}`,
			`"spec": {"colour": "red"}`,
			[]want{{diag.CodeUnknownField, "spec.colour", `unknown field "colour"`}},
		},
		{
			"missing required field",
			`{"spec": {"type": "object", "properties": {"size": {"type": "integer"}, "color": {"type": "string"}}, "required": ["size"]}}`,
			`"spec": {"color": "red"}`,
			[]want{{diag.CodeMissingField, "spec.size", `"size"`}},
		},
		{
			"required field given null",
			`{"spec": {"type": "object", "properties": {"size": {"type": "integer"}}, "required": ["size"]}}`,
			`"spec": {"size": null}`,
			[]want{{diag.CodeMissingField, "spec.size", `"size"`}},
		},
		{
			"string where integer",
			`{"spec": {"type": "object", "properties": {"size": {"type": "integer"}}}}`,
			`"spec": {"size": "3"}`,
			[]want{{diag.CodeInvalidValue, "spec.size", "expected a number, got a string"}},
		},
		{
			"value outside enum",
			`{"spec": {"type": "object", "properties": {"mode": {"type": "string", "enum": ["Fast", "Slow"]}}}}`,
			`"spec": {"mode": "Medium"}`,
			[]want{{diag.CodeInvalidValue, "spec.mode", `"Fast", "Slow"`}},
		},
		{
			"nested array item",
			`{"spec": {"type": "object", "properties": {"rules": {"type": "array", "items": {"type": "object", "properties": {
				"backendRefs": {"type": "array", "items": {"type": "object", "properties": {"port": {"type": "integer"}, "name": {"type": "string"}}}}}}}}}}`,
			`"spec": {"rules": [{"backendRefs": [{"port": 80}]}, {"backendRefs": [{"port": "http"}]}]}`,
			[]want{{diag.CodeInvalidValue, "spec.rules[1].backendRefs[0].port", "expected a number, got a string"}},
		},
		{
			"topLevel unknown field",
			`{"topLevel": {"type": "object", "properties": {"data": {"type": "object", "additionalProperties": {"type": "string"}}}}}`,
			`"data": {"a": "b"}, "data2": {"a": "b"}`,
			[]want{{diag.CodeUnknownField, "data2", `unknown field "data2"`}},
		},
		{
			"int-or-string rejects a boolean",
			`{"spec": {"type": "object", "properties": {"maxSurge": {"x-kubernetes-int-or-string": true}}}}`,
			`"spec": {"maxSurge": true}`,
			[]want{{diag.CodeInvalidValue, "spec.maxSurge", "expected a string or a number, got a boolean"}},
		},
		{
			"additionalProperties checked per value",
			`{"spec": {"type": "object", "properties": {"labels": {"type": "object", "additionalProperties": {"type": "string"}}}}}`,
			`"spec": {"labels": {"a": "x", "b": 1, "c": true}}`,
			[]want{
				{diag.CodeInvalidValue, "spec.labels[b]", "expected a string, got a number"},
				{diag.CodeInvalidValue, "spec.labels[c]", "expected a string, got a boolean"},
			},
		},
		{
			"object expected",
			`{"spec": {"type": "object", "properties": {"tls": {"type": "object", "properties": {"mode": {"type": "string"}}}}}}`,
			`"spec": {"tls": "on"}`,
			[]want{{diag.CodeInvalidValue, "spec.tls", "expected an object, got a string"}},
		},
		{
			"array expected",
			`{"spec": {"type": "object", "properties": {"hosts": {"type": "array", "items": {"type": "string"}}}}}`,
			`"spec": {"hosts": "a.example.com"}`,
			[]want{{diag.CodeInvalidValue, "spec.hosts", "expected an array, got a string"}},
		},
		{
			"topLevel required and additionalProperties at the root",
			`{"topLevel": {"type": "object", "properties": {"data": {"type": "string"}}, "additionalProperties": {"type": "integer"}, "required": ["data"]}}`,
			`"extra": "x"`,
			[]want{
				{diag.CodeMissingField, "data", `"data"`},
				{diag.CodeInvalidValue, "extra", "expected a number, got a string"},
			},
		},
		{
			"several problems in path order",
			`{"spec": {"type": "object", "properties": {"a": {"type": "string"}, "c": {"type": "boolean"}, "list": {"type": "array", "items": {"type": "integer"}}}, "required": ["c"]}}`,
			`"spec": {"b": 1, "a": 2, "list": [1, "x", 3, "y", 5, 6, 7, 8, 9, 10, "z"]}`,
			[]want{
				{diag.CodeInvalidValue, "spec.a", "expected a string"},
				{diag.CodeUnknownField, "spec.b", `unknown field "b"`},
				{diag.CodeMissingField, "spec.c", `"c"`},
				{diag.CodeInvalidValue, "spec.list[1]", "expected a number"},
				{diag.CodeInvalidValue, "spec.list[3]", "expected a number"},
				{diag.CodeInvalidValue, "spec.list[10]", "expected a number"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schemas := map[string]map[string]any{widgetKey: schemaOf(t, tc.schema)}
			got := validate.Resources([]manifest.Resource{widget(t, tc.res)}, nil, schemas)
			assertDiagnostics(t, got, tc.wants...)
			for _, d := range got {
				assert.Equal(t, `Widget "w"`, d.Resource)
				assert.NotEmpty(t, d.Hint, "hint of %s", d)
			}
		})
	}
}

func TestSchema_Accepts(t *testing.T) {
	cases := []struct {
		name   string
		schema string
		res    string
	}{
		{
			"object without properties accepts anything",
			`{"spec": {"type": "object"}}`,
			`"spec": {"anything": {"deep": 1}}`,
		},
		{
			"object with empty properties accepts anything",
			`{"spec": {"type": "object", "properties": {}}}`,
			`"spec": {"anything": {"deep": [1, "x"]}}`,
		},
		{
			"preserve-unknown subtree",
			`{"spec": {"type": "object", "properties": {"values": {"type": "object", "x-kubernetes-preserve-unknown-fields": true, "properties": {"a": {"type": "string"}}}}}}`,
			`"spec": {"values": {"a": 1, "b": {"c": [true]}}}`,
		},
		{
			"preserve-unknown object keeps unknown keys",
			`{"spec": {"type": "object", "x-kubernetes-preserve-unknown-fields": true, "properties": {"a": {"type": "string"}}}}`,
			`"spec": {"a": "x", "extra": 1}`,
		},
		{
			"additionalProperties true allows unknown keys",
			`{"spec": {"type": "object", "properties": {"a": {"type": "string"}}, "additionalProperties": true}}`,
			`"spec": {"a": "x", "extra": 1}`,
		},
		{
			"int-or-string accepts a string and a number",
			`{"spec": {"type": "object", "properties": {"maxSurge": {"x-kubernetes-int-or-string": true}, "maxUnavailable": {"x-kubernetes-int-or-string": true}}}}`,
			`"spec": {"maxSurge": "50%", "maxUnavailable": 3}`,
		},
		{
			"quantity as int-or-string",
			`{"spec": {"type": "object", "properties": {"cpu": {"x-kubernetes-int-or-string": true}, "memory": {"x-kubernetes-int-or-string": true}}}}`,
			`"spec": {"cpu": "500m", "memory": 1}`,
		},
		{
			"integer accepts any number",
			`{"spec": {"type": "object", "properties": {"ratio": {"type": "integer"}, "weight": {"type": "number"}}}}`,
			`"spec": {"ratio": 1.5, "weight": 2}`,
		},
		{
			"null counts as absent",
			`{"spec": {"type": "object", "properties": {"className": {"type": "string"}, "size": {"type": "integer"}}}}`,
			`"spec": {"className": null, "size": null, "gone": null}`,
		},
		{
			"enum hit",
			`{"spec": {"type": "object", "properties": {"mode": {"type": "string", "enum": ["Fast", "Slow"]}, "n": {"type": "integer", "enum": [1, 2]}}}}`,
			`"spec": {"mode": "Slow", "n": 2}`,
		},
		{
			"metadata, status, apiVersion and kind are not checked",
			`{"spec": {"type": "object", "properties": {"a": {"type": "string"}}}, "topLevel": {"type": "object", "properties": {"data": {"type": "string"}}}, "status": {"type": "object", "properties": {"ok": {"type": "boolean"}}}}`,
			`"spec": {"a": "x"}, "data": "y", "status": {"ok": "nope", "other": 1}`,
		},
		{
			"missing spec is not checked",
			`{"spec": {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"]}}`,
			``,
		},
		{
			"schema without type",
			`{"spec": {"type": "object", "properties": {"anything": {}, "described": {"description": "x"}}}}`,
			`"spec": {"anything": {"a": 1}, "described": [1]}`,
		},
		{
			"unknown schema value types are ignored",
			`{"spec": {"type": "object", "properties": {"a": {"type": 7, "enum": "x", "items": 3}, "b": "nonsense"}, "required": "a", "additionalProperties": "x"}}`,
			`"spec": {"a": 1, "b": 2}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schemas := map[string]map[string]any{widgetKey: schemaOf(t, tc.schema)}
			assert.Empty(t, validate.Resources([]manifest.Resource{widget(t, tc.res)}, nil, schemas))
		})
	}
}

// Registered schemas and rendered objects come from goja exports: numbers of
// several Go types, nested []any and map[string]any.
func TestSchema_GojaValueTypes(t *testing.T) {
	schemas := map[string]map[string]any{widgetKey: {
		"spec": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"replicas": map[string]any{"type": "integer", "enum": []any{int64(1), int64(3)}},
				"ratio":    map[string]any{"type": "number"},
				"name":     map[string]any{"type": "string"},
			},
			"required": []any{"name"},
		},
	}}
	ok := manifest.Resource{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]interface{}{"name": "w"},
		"spec":     map[string]interface{}{"replicas": float64(3), "ratio": int32(2), "name": "x"},
	}
	assert.Empty(t, validate.Resources([]manifest.Resource{ok}, nil, schemas))

	bad := manifest.Resource{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]interface{}{"name": "w"},
		"spec":     map[string]interface{}{"replicas": int(2), "ratio": uint8(1)},
	}
	assertDiagnostics(t, validate.Resources([]manifest.Resource{bad}, nil, schemas),
		want{diag.CodeMissingField, "spec.name", `"name"`},
		want{diag.CodeInvalidValue, "spec.replicas", "1, 3"},
	)
}

func TestSchema_WithoutSchemaOnlyMetadata(t *testing.T) {
	res := widget(t, `"spec": {"anything": {"goes": true}}`)
	assert.Empty(t, validate.Resources([]manifest.Resource{res}, nil, nil))
	other := map[string]map[string]any{"example.com/v1/Gadget": schemaOf(t, `{"spec": {"type": "object", "properties": {"a": {"type": "string"}}}}`)}
	assert.Empty(t, validate.Resources([]manifest.Resource{res}, nil, other))

	// Metadata checks still run next to schema checks.
	bad := obj(t, `{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": {"name": "Bad_Name"}, "spec": {"x": 1}}`)
	schemas := map[string]map[string]any{widgetKey: schemaOf(t, `{"spec": {"type": "object", "properties": {"a": {"type": "string"}}}}`)}
	got := validate.Resources([]manifest.Resource{bad}, nil, schemas)
	require.Len(t, got, 2, "got: %v", got)
	assert.Equal(t, "metadata.name", got[0].Path)
	assert.Equal(t, "spec.x", got[1].Path)
}

func TestSchema_BuiltinKindsIgnoreSchemas(t *testing.T) {
	// A schema registered for a built-in kind changes nothing: built-in kinds
	// keep strict decoding.
	schemas := map[string]map[string]any{"v1/ConfigMap": schemaOf(t, `{"topLevel": {"type": "object", "properties": {}}, "spec": {"type": "object", "properties": {"x": {"type": "string"}}}}`)}
	res := obj(t, `{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "c"}, "data": {"a": "b"}, "spec": {}}`)
	assert.Equal(t,
		validate.Resources([]manifest.Resource{res}, nil, nil),
		validate.Resources([]manifest.Resource{res}, nil, schemas))
	assertDiagnostics(t, validate.Resources([]manifest.Resource{res}, nil, schemas),
		want{diag.CodeUnknownField, "spec", "unknown field"})
}

func TestSchema_PointsAtOrigin(t *testing.T) {
	resources := []manifest.Resource{
		widget(t, `"spec": {"a": "x"}`),
		widget(t, `"spec": {"colour": "red"}`),
	}
	origins := [][]diag.Frame{
		{{File: "main.ct", Line: 3, Column: 1}},
		{{File: "lib/w.ct", Line: 2, Column: 3}, {File: "main.ct", Line: 7, Column: 1}},
	}
	schemas := map[string]map[string]any{widgetKey: schemaOf(t, `{"spec": {"type": "object", "properties": {"a": {"type": "string"}}}}`)}

	got := validate.Resources(resources, func(i int) []diag.Frame { return origins[i] }, schemas)

	require.Len(t, got, 1)
	assert.Equal(t, "lib/w.ct", got[0].File)
	assert.Equal(t, 2, got[0].Line)
	assert.Equal(t, []diag.Frame{{File: "main.ct", Line: 7, Column: 1}}, got[0].Stack)
	assert.Equal(t, "spec.colour", got[0].Path)
}

func TestSchema_Deterministic(t *testing.T) {
	schemas := map[string]map[string]any{widgetKey: schemaOf(t, `{
		"spec": {"type": "object", "properties": {
			"a": {"type": "string"}, "b": {"type": "string"}, "c": {"type": "string"}, "d": {"type": "string"},
			"m": {"type": "object", "additionalProperties": {"type": "integer"}}
		}, "required": ["a", "b", "c", "d", "e", "f"]},
		"topLevel": {"type": "object", "properties": {"data": {"type": "string"}}, "required": ["data", "extra"]}}`)}
	res := widget(t, `"spec": {"z": 1, "y": 2, "x": 3, "w": 4, "m": {"k1": "a", "k2": "b", "k3": "c", "k4": "d"}}, "q": 1, "r": 2, "s": 3`)

	first := validate.Resources([]manifest.Resource{res}, nil, schemas)
	require.NotEmpty(t, first)
	for i := 0; i < 20; i++ {
		assert.Equal(t, first, validate.Resources([]manifest.Resource{res}, nil, schemas))
	}
}

func TestSchema_DoesNotMutateInput(t *testing.T) {
	res := widget(t, `"spec": {"colour": "red", "n": null}`)
	before, _ := json.Marshal(res)
	schemas := map[string]map[string]any{widgetKey: schemaOf(t, `{"spec": {"type": "object", "properties": {"a": {"type": "string"}}}}`)}

	validate.Resources([]manifest.Resource{res}, nil, schemas)

	after, _ := json.Marshal(res)
	assert.JSONEq(t, string(before), string(after))
}

func TestSchema_ConflictingSchemaOnlyMetadata(t *testing.T) {
	// A nil schema marks a kind whose factories registered different ones.
	res := widget(t, `"spec": {"anything": {"goes": true}}`)
	assert.Empty(t, validate.Resources([]manifest.Resource{res}, nil, map[string]map[string]any{widgetKey: nil}))
	bad := obj(t, `{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": {"name": "Bad_Name"}, "spec": {"x": 1}}`)
	got := validate.Resources([]manifest.Resource{bad}, nil, map[string]map[string]any{widgetKey: nil})
	require.Len(t, got, 1, "got: %v", got)
	assert.Equal(t, "metadata.name", got[0].Path)
}

func TestBuiltinAPIVersion(t *testing.T) {
	for apiVersion, want := range map[string]bool{
		"v1": true, "core/v1": true, "apps/v1": true, "networking.k8s.io/v1": true,
		"rbac.authorization.k8s.io/v1": true, "batch/v1": true,
		"example.io/v1": false, "gateway.networking.k8s.io/v1": false, "cert-manager.io/v1": false,
	} {
		assert.Equal(t, want, validate.BuiltinAPIVersion(apiVersion), apiVersion)
	}
}
