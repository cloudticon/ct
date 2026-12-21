package engine_test

import (
	"sort"
	"testing"

	"github.com/cloudticon/ct/pkg/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRender_SchemaRegistered(t *testing.T) {
	js := `
		globalThis.__ct_registerSchema("example.io/v1", "Widget", {
			spec: { type: "object", properties: { size: { type: "integer" } }, required: ["size"] },
		});
		globalThis.__ct_resources.push({
			apiVersion: "example.io/v1", kind: "Widget",
			metadata: { name: "w", namespace: "ns" }, spec: { size: 1 },
		});
	`
	res, err := engine.Render(engine.ExecuteOpts{JSCode: js})
	require.NoError(t, err)
	assert.Equal(t, map[string]map[string]any{
		"example.io/v1/Widget": {
			"spec": map[string]any{
				"type":       "object",
				"properties": map[string]any{"size": map[string]any{"type": "integer"}},
				"required":   []any{"size"},
			},
		},
	}, res.Schemas)
	assert.Len(t, res.Resources, 1)
}

func TestRender_SchemaFirstRegistrationWins(t *testing.T) {
	js := `
		__ct_registerSchema("example.io/v1", "Widget", { spec: { type: "string" } });
		__ct_registerSchema("example.io/v1", "Widget", { spec: { type: "string" } });
		__ct_registerSchema("example.io/v1", "Gadget", { spec: { type: "boolean" } });
	`
	res, err := engine.Render(engine.ExecuteOpts{JSCode: js})
	require.NoError(t, err)
	require.Len(t, res.Schemas, 2)
	assert.Equal(t, map[string]any{"spec": map[string]any{"type": "string"}}, res.Schemas["example.io/v1/Widget"])
	assert.Equal(t, map[string]any{"spec": map[string]any{"type": "boolean"}}, res.Schemas["example.io/v1/Gadget"])
}

func TestRender_NoSchemasIsEmpty(t *testing.T) {
	res, err := engine.Render(engine.ExecuteOpts{JSCode: `
		globalThis.__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "c" } });
	`})
	require.NoError(t, err)
	assert.Empty(t, res.Schemas)
	assert.Len(t, res.Resources, 1)
}

func TestRender_RegisterSchemaIsAFunction(t *testing.T) {
	res, err := engine.Render(engine.ExecuteOpts{JSCode: `
		if (typeof globalThis.__ct_registerSchema !== "function") throw new Error("missing hook");
	`})
	require.NoError(t, err)
	assert.Empty(t, res.Schemas)
}

func TestRender_RegisterSchemaIgnoresBadArguments(t *testing.T) {
	res, err := engine.Render(engine.ExecuteOpts{JSCode: `
		__ct_registerSchema();
		__ct_registerSchema(1, "Widget", {});
		__ct_registerSchema("example.io/v1", 2, {});
		__ct_registerSchema("example.io/v1", "Widget", "nope");
		__ct_registerSchema("example.io/v1", "Widget", null);
		__ct_registerSchema("example.io/v1", "Widget", [1]);
		__ct_registerSchema("example.io/v1", "Widget", undefined);
		__ct_registerSchema("", "Widget", {});
		__ct_registerSchema("example.io/v1", "", {});
		const cyc = {}; cyc.self = cyc;
		__ct_registerSchema("example.io/v1", "Widget", cyc);
		// a bad call must not block a later good one
		__ct_registerSchema("example.io/v1", "Widget", { spec: {} });
	`})
	require.NoError(t, err)
	assert.Equal(t, map[string]map[string]any{
		"example.io/v1/Widget": {"spec": map[string]any{}},
	}, res.Schemas)
}

// Built-in kinds are validated from Go types, so their factories'
// registrations are not kept (nor copied).
func TestRender_SchemaOfBuiltinGroupIsNotStored(t *testing.T) {
	res, err := engine.Render(engine.ExecuteOpts{JSCode: `
		__ct_registerSchema("v1", "ConfigMap", { topLevel: { type: "object" } });
		__ct_registerSchema("apps/v1", "Deployment", { spec: { type: "object" } });
		__ct_registerSchema("networking.k8s.io/v1", "Ingress", { spec: { type: "object" } });
		__ct_registerSchema("core/v1", "Service", { spec: { type: "object" } });
		__ct_registerSchema("example.io/v1", "Widget", { spec: { type: "object" } });
	`})
	require.NoError(t, err)
	assert.Equal(t, []string{"example.io/v1/Widget"}, keys(res.Schemas))
}

// Two different schemas for one kind: which one wins would depend on module
// order, so the kind is marked conflicting (a nil schema) and no object of it
// is checked against a schema.
func TestRender_ConflictingSchemasAreMarked(t *testing.T) {
	res, err := engine.Render(engine.ExecuteOpts{JSCode: `
		__ct_registerSchema("example.io/v1", "Widget", { spec: { type: "object", properties: { a: { type: "string" } } } });
		__ct_registerSchema("example.io/v1", "Widget", { spec: { type: "object", properties: { a: { type: "string" } } } });
		__ct_registerSchema("example.io/v1", "Gadget", { spec: { type: "object", properties: { a: { type: "string" } } } });
		__ct_registerSchema("example.io/v1", "Gadget", { spec: {} });
		__ct_registerSchema("example.io/v1", "Gadget", { spec: { type: "object", properties: { a: { type: "string" } } } });
	`})
	require.NoError(t, err)
	assert.Equal(t, []string{"example.io/v1/Gadget", "example.io/v1/Widget"}, keys(res.Schemas))
	assert.NotNil(t, res.Schemas["example.io/v1/Widget"], "the same schema twice is no conflict")
	assert.Nil(t, res.Schemas["example.io/v1/Gadget"], "a conflict stays a conflict")
}

func keys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
