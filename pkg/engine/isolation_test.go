package engine_test

import (
	"sort"
	"testing"
	"time"

	"github.com/cloudticon/ct/pkg/diag"

	"github.com/cloudticon/ct/pkg/engine"
	"github.com/dop251/goja"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRender_DoesNotMutateCallerValues(t *testing.T) {
	values := map[string]interface{}{
		"a":    map[string]interface{}{"b": 1},
		"list": []interface{}{1, 2},
		"c":    "keep",
	}
	before := map[string]interface{}{
		"a":    map[string]interface{}{"b": 1},
		"list": []interface{}{1, 2},
		"c":    "keep",
	}
	_, err := engine.Render(engine.ExecuteOpts{
		JSCode: `Values.a.b = 2; Values.list.push(3); delete Values.c; Values.added = true;`,
		Values: values,
	})
	require.NoError(t, err)
	assert.Equal(t, before, values)
}

func TestRender_GlobalsArePinned(t *testing.T) {
	bare := goja.New()
	names, err := bare.RunString(`Object.getOwnPropertyNames(globalThis)`)
	require.NoError(t, err)
	builtin := map[string]bool{}
	for _, n := range names.Export().([]interface{}) {
		builtin[n.(string)] = true
	}

	result, err := engine.Render(engine.ExecuteOpts{JSCode: `
		const names = Object.getOwnPropertyNames(globalThis);
		__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "g" }, data: { names: names.join(",") } });
	`})
	require.NoError(t, err)
	data := result.Resources[0]["data"].(map[string]interface{})
	var extra []string
	for _, n := range splitComma(data["names"].(string)) {
		if !builtin[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	assert.Equal(t, []string{"Release", "Values", "__ct_registerSchema", "__ct_resources", "hashedName"}, extra)
}

func splitComma(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}

func renderData(t *testing.T, js string) map[string]interface{} {
	t.Helper()
	result, err := engine.Render(engine.ExecuteOpts{JSCode: js})
	require.NoError(t, err)
	return result.Resources[0]["data"].(map[string]interface{})
}

func TestRender_DateIsFixed(t *testing.T) {
	data := renderData(t, `__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "d" },
		data: { now: String(Date.now()), iso: new Date().toISOString() } });`)
	assert.Equal(t, "0", data["now"])
	assert.Equal(t, "1970-01-01T00:00:00.000Z", data["iso"])
}

func TestRender_RandomIsSeeded(t *testing.T) {
	js := `__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "r" },
		data: { r: [Math.random(), Math.random(), Math.random()].join(",") } });`
	first := renderData(t, js)["r"]
	second := renderData(t, js)["r"]
	assert.Equal(t, first, second)
}

func TestRender_DefaultTimeout(t *testing.T) {
	old := engine.DefaultTimeout
	engine.DefaultTimeout = 200 * time.Millisecond
	t.Cleanup(func() { engine.DefaultTimeout = old })

	_, err := engine.Render(engine.ExecuteOpts{JSCode: `for (;;) {}`})
	requireCode(t, err, diag.CodeTimeout)
}

func TestRender_MemoryLimit(t *testing.T) {
	start := time.Now()
	_, err := engine.Render(engine.ExecuteOpts{
		JSCode:      `const a = []; for (let i = 0; ; i++) { a.push("x".repeat(1024) + i); }`,
		MemoryLimit: 64 << 20,
		Timeout:     30 * time.Second,
	})
	requireCode(t, err, diag.CodeMemoryLimit)
	assert.Less(t, time.Since(start), 10*time.Second)
}

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var list diag.List
	require.ErrorAs(t, err, &list)
	require.NotEmpty(t, list)
	assert.Equal(t, code, list[0].Code, list.Error())
}

func TestRender_GetterThatLoopsIsATimeoutNotAPanic(t *testing.T) {
	_, err := engine.Render(engine.ExecuteOpts{
		JSCode:  `__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "g" }, get data() { for (;;) {} } });`,
		Timeout: 300 * time.Millisecond,
	})
	requireCode(t, err, diag.CodeTimeout)
}

func TestRender_GetterThatThrowsIsARuntimeError(t *testing.T) {
	_, err := engine.Render(engine.ExecuteOpts{
		JSCode: `__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "g" }, get data() { throw new Error("boom"); } });`,
	})
	requireCode(t, err, diag.CodeRuntime)
}
