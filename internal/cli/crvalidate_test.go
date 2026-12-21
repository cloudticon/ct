package cli

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// crProject writes a package whose factories come from a fake runtime. With
// hook=false the runtime never calls __ct_registerSchema, as an older
// cloudticon/k8s does.
func crProject(t *testing.T, hook bool, mainCt string) string {
	t.Helper()
	rt := string(readFixture(t, filepath.Join("testdata", "crvalidate", "runtime.ts")))
	if !hook {
		rt = "export const noop = 0;\n" + strings.ReplaceAll(rt, "(globalThis as any).__ct_registerSchema?.(apiVersion, kind, { spec: opts.spec });", "")
	}
	dir := writeProject(t, mainCt, map[string]string{"runtime.ts": rt})
	return dir
}

const crMain = `import { resource, widgetSpec } from "./runtime";
const widget = resource("example.io/v1", "Widget", { spec: widgetSpec });
widget({ name: "w", namespace: "ns", size: 1, colour: "red" });
`

func TestTemplate_CustomResourceUnknownFieldReported(t *testing.T) {
	dir := crProject(t, true, crMain)
	_, _, err := runTemplateE2E(t, "demo", dir)
	require.Error(t, err)
	var list diag.List
	require.True(t, errors.As(err, &list))
	require.Len(t, list, 1)
	d := list[0]
	assert.Equal(t, "unknown-field", d.Code)
	assert.Equal(t, "spec.colour", d.Path)
	assert.Equal(t, "runtime.ts", d.File, "innermost frame is the factory runtime")
	require.NotEmpty(t, d.Stack)
	caller := d.Stack[len(d.Stack)-1]
	assert.Equal(t, "main.ct", caller.File, "the chain ends at the factory call in main.ct")
	assert.Equal(t, 3, caller.Line)
	assert.Equal(t, ExitCodeError, ExitCode(err))
}

func TestTemplate_CustomResourceOtherProblems(t *testing.T) {
	dir := crProject(t, true, `import { resource, widgetSpec } from "./runtime";
const widget = resource("example.io/v1", "Widget", { spec: widgetSpec });
widget({ name: "a", namespace: "ns" });
widget({ name: "b", namespace: "ns", size: 1, mode: "medium" });
widget({ name: "c", namespace: "ns", size: "big" });
widget({ name: "d", namespace: "ns", size: 2, port: "50%" });
widget({ name: "e", namespace: "ns", size: 2, port: 80, mode: undefined });
`)
	_, _, err := runTemplateE2E(t, "demo", dir)
	var list diag.List
	require.True(t, errors.As(err, &list))
	var got []string
	for _, d := range list {
		got = append(got, d.Code+" "+d.Path)
	}
	assert.Equal(t, []string{"missing-field spec.size", "invalid-value spec.mode", "invalid-value spec.size"}, got)
}

func TestTemplate_CustomResourceValidateFalseRenders(t *testing.T) {
	dir := crProject(t, true, crMain)
	stdout, _, err := runTemplateE2E(t, "demo", dir, "--validate=false")
	require.NoError(t, err)
	assert.Contains(t, stdout, "colour: red")
}

func TestTemplate_HandWrittenSpecIsNotChecked(t *testing.T) {
	dir := crProject(t, true, `import { resource } from "./runtime";
const mw = resource("traefik.io/v1alpha1", "Middleware", { spec: {} as any });
mw({ name: "m", namespace: "ns", anything: { goes: [1, "x"] } });
`)
	stdout, _, err := runTemplateE2E(t, "demo", dir)
	require.NoError(t, err)
	assert.Contains(t, stdout, "anything:")
}

func TestTemplate_NoHookRendersAsBefore(t *testing.T) {
	withHook := crProject(t, true, crMain)
	noHook := crProject(t, false, crMain)
	_, _, err := runTemplateE2E(t, "demo", withHook)
	require.Error(t, err)

	got, _, err := runTemplateE2E(t, "demo", noHook)
	require.NoError(t, err, "without the hook there is no schema to check")
	want, _, err := runTemplateE2E(t, "demo", withHook, "--validate=false")
	require.NoError(t, err)
	assert.Equal(t, want, got, "same output as with validation off")
}

// A required field with a schema default (the API server fills it in before
// it validates) is optional in what ct gen crd generates, so a custom
// resource that leaves it out renders without missing-field.
func TestTemplate_CustomResourceRequiredWithDefault(t *testing.T) {
	kinds, err := gen.CRDKinds(readFixture(t, filepath.Join(genCRDFixtures, "defaults-crd.yaml")))
	require.NoError(t, err)
	require.Len(t, kinds, 1)
	spec, err := json.Marshal(kinds[0].Spec)
	require.NoError(t, err)
	dir := crProject(t, true, `import { resource } from "./runtime";
const pump = resource("example.com/v1", "Pump", { spec: `+string(spec)+` });
pump({ name: "p", namespace: "ns", size: 1, ports: [{ port: 80 }], limits: { max: 2 }, labels: { a: { value: "x" } } });
`)
	stdout, _, err := runTemplateE2E(t, "demo", dir)
	require.NoError(t, err)
	assert.Contains(t, stdout, "size: 1")

	// a required field without a default is still required
	dir = crProject(t, true, `import { resource } from "./runtime";
const pump = resource("example.com/v1", "Pump", { spec: `+string(spec)+` });
pump({ name: "p", namespace: "ns" });
`)
	_, _, err = runTemplateE2E(t, "demo", dir)
	var list diag.List
	require.True(t, errors.As(err, &list))
	require.Len(t, list, 1)
	assert.Equal(t, "missing-field", list[0].Code)
	assert.Equal(t, "spec.size", list[0].Path)
}

// A typed factory and a hand-written resource() of the same kind register
// different schemas; in either module order no object of that kind is
// checked against a schema, only its metadata.
func TestTemplate_ConflictingSchemasCheckMetadataOnly(t *testing.T) {
	typed := `const widget = resource("example.io/v1", "Widget", { spec: widgetSpec });`
	loose := `const loose = resource("example.io/v1", "Widget", { spec: {} as any });`
	use := `widget({ name: "a", namespace: "ns", colour: "red" });
loose({ name: "b", namespace: "ns", anything: 1 });
`
	var outputs []string
	for _, order := range [][2]string{{typed, loose}, {loose, typed}} {
		dir := crProject(t, true, "import { resource, widgetSpec } from \"./runtime\";\n"+order[0]+"\n"+order[1]+"\n"+use)
		stdout, _, err := runTemplateE2E(t, "demo", dir)
		require.NoError(t, err)
		outputs = append(outputs, stdout)
	}
	assert.Equal(t, outputs[0], outputs[1])

	// metadata is still checked
	dir := crProject(t, true, "import { resource, widgetSpec } from \"./runtime\";\n"+typed+"\n"+loose+"\n"+
		`widget({ name: "Bad_Name", namespace: "ns", colour: "red" });
`)
	_, _, err := runTemplateE2E(t, "demo", dir)
	var list diag.List
	require.True(t, errors.As(err, &list))
	require.Len(t, list, 1)
	assert.Equal(t, "metadata.name", list[0].Path)
}
