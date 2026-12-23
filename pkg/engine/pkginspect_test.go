package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inspectFiles puts files (path in the cache → source) in a fresh package
// cache and inspects the package at address.
func inspectFiles(t *testing.T, address string, files map[string]string) (*PackageInfo, string, error) {
	t.Helper()
	cacheDir := t.TempDir()
	t.Setenv("CT_CACHE_DIR", cacheDir)
	for name, src := range files {
		p := filepath.Join(cacheDir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(src), 0o644))
	}
	// A space and a percent sign, which source maps encode.
	project := filepath.Join(t.TempDir(), "my project 100%")
	require.NoError(t, os.MkdirAll(project, 0o755))
	info, err := NewTranspiler(project).InspectPackage(address)
	return info, cacheDir, err
}

// places maps "name kind" to "file:line" relative to the cache.
func places(t *testing.T, exports []PackageExport, cacheDir string, out map[string]string) map[string]string {
	t.Helper()
	if out == nil {
		out = map[string]string{}
	}
	for _, e := range exports {
		at := ""
		if e.File != "" {
			rel, err := filepath.Rel(cacheDir, e.File)
			require.NoError(t, err)
			at = filepath.ToSlash(rel)
		}
		if e.Line != 0 {
			at += ":" + jsonOf(t, e.Line)
		}
		out[e.Name+" "+e.Kind] = at
		places(t, e.Members, cacheDir, out)
	}
	return out
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return string(data)
}

const factoryHelper = `export const factory = (def: any, fn: any) =>
  Object.assign((a: any) => fn(a), { inputSchema: def, _isCtFactory: true as const });
`

func TestInspectPackage_KindsAndDefinitions(t *testing.T) {
	info, cacheDir, err := inspectFiles(t, "https://github.com/o/r@release/1", map[string]string{
		"github.com/o/r@release%2F1/index.ct": `export { app, frozen, type T } from "./app.ct";
export * from "./more.ct"; export * from "./unsure.ct"; export * from "./changed.ct";
export * as ns from "./ns.ct";
export { default as data } from "./data.json";
export { other as alias } from "github.com/o/dep@v1";
export default function () {}
`,
		"github.com/o/r@release%2F1/factory.ct": factoryHelper,
		"github.com/o/r@release%2F1/app.ct": `import { factory } from "./factory.ct";
export type T = { a: 1 };

/** Collides with web in more.ct. */
const web = factory(
  { type: "object", properties: {} },
  (a: any) => a);
const base = { web, shadowed: () => 1 };
export const app = {
  ...base,
  job: web,
  shadowed: () => 2,
  inline: (a: any) => a,
  method(x: any) {
    return x;
  },
  size: 3,
};
export const frozen = Object.freeze({
  run: () => 1,
});
`,
		"github.com/o/r@release%2F1/more.ct": `const inner = 1;
export const web = () => inner;
export class Klass {}
export enum Color { Red }
export const list = [() => 1];
export const { p, q } = { p: 1, q: 2 };
export function fn() {}
`,
		"github.com/o/r@release%2F1/ns.ct": `
export const a = () => 1;
export const nested = { deep: { f: a } };
`,
		// What a call or a computed key puts in an object is not known.
		"github.com/o/r@release%2F1/unsure.ct": `const old = () => 1;
const mk = (): any => ({ web: () => 2 });
export const viaCall = { web: old, ...mk() };
export const viaKey = { web: old, ["web"]: () => 3 };
const partly = { web: old, ...mk() };
export const viaNested = { web: old, ...partly };
export const viaNestedKey = { web: old, ...{ ["web"]: () => 3 } };
export const known = { ...mk(), ["x"]: 1, web: old };
export const knownNested = { ...mk(), ...known };
`,
		// Neither is what is in an object that changes after its declaration.
		"github.com/o/r@release%2F1/changed.ct": `const first = () => 1;
const base: any = { x: first };
base.x = () => 5;
export const spread = { ...base };
export const held = { base };
export const merged = { x: first };
Object.assign(merged, { x: () => 6 });
export const tree = { leaf: { x: first }, web: first };
tree.leaf.x = () => 7;
export const passed = { x: first };
((o: any) => { o.x = () => 8; })(passed);
export let swapped = { x: first };
swapped = { x: () => 9 };
const gone: any = { x: () => 10 };
delete gone.x;
export const afterDelete = { x: first, ...gone };
export const unpacked = { x: first };
[unpacked.x] = [() => 11];
export const inFunction = { x: first };
(() => { if (first) inFunction["x"] = () => 12; })();
export const looped = { x: first };
for (looped.x of [() => 13]) {}
export const read = { x: first };
Object.keys(read);
export const inner = { leaf: { x: first }, web: first };
Object.assign(inner.leaf, { x: () => 14 });
export const initial = { x: first };
export let current = initial;
export const setCurrent = (o: any) => { current = o; };
export const holder = { current };
`,
		"github.com/o/r@release%2F1/data.json": `{"a": 1}`,
		"github.com/o/dep@v1/index.ct":         "// a dependency\nexport function other() {}\n",
	})
	require.NoError(t, err)

	const r = "github.com/o/r@release%2F1/"
	assert.Equal(t, filepath.Join(cacheDir, "github.com/o/r@release%2F1"), info.Dir)
	assert.Equal(t, map[string]string{
		"Color constant":        r + "more.ct:4",
		"Klass function":        r + "more.ct:3",
		"alias function":        "github.com/o/dep@v1/index.ct:2",
		"app object":            r + "app.ct:9",
		"app.web factory":       r + "app.ct:5",
		"app.shadowed function": r + "app.ct:12",
		"app.job factory":       r + "app.ct:5",
		"app.inline function":   r + "app.ct:13",
		"app.method function":   r + "app.ct:14",
		"app.size constant":     r + "app.ct:17",
		// JSON and whole files have no line of their own.
		"data constant":             r + "data.json",
		"default function":          r + "index.ct:6",
		"fn function":               r + "more.ct:7",
		"frozen object":             r + "app.ct:19",
		"frozen.run function":       r + "app.ct:19", // not a literal: the object
		"list constant":             r + "more.ct:5",
		"ns object":                 r + "ns.ct",
		"ns.a function":             r + "ns.ct:2",
		"ns.nested object":          r + "ns.ct:3",
		"ns.nested.deep object":     r + "ns.ct:3",
		"ns.nested.deep.f function": r + "ns.ct:2",
		"p constant":                r + "more.ct:6",
		"q constant":                r + "more.ct:6",
		"web function":              r + "more.ct:2",
		// Not certain: the object.
		"viaCall object":            r + "unsure.ct:3",
		"viaCall.web function":      r + "unsure.ct:3",
		"viaKey object":             r + "unsure.ct:4",
		"viaKey.web function":       r + "unsure.ct:4",
		"viaNested object":          r + "unsure.ct:6",
		"viaNested.web function":    r + "unsure.ct:6",
		"viaNestedKey object":       r + "unsure.ct:7",
		"viaNestedKey.web function": r + "unsure.ct:7",
		"known object":              r + "unsure.ct:8",
		"known.web function":        r + "unsure.ct:1",
		"known.x constant":          r + "unsure.ct:8",
		"knownNested object":        r + "unsure.ct:9",
		"knownNested.web function":  r + "unsure.ct:1",
		"knownNested.x constant":    r + "unsure.ct:9",
		// Changed after the declaration: the object.
		"spread object":             r + "changed.ct:4",
		"spread.x function":         r + "changed.ct:4",
		"held object":               r + "changed.ct:5",
		"held.base object":          r + "changed.ct:2",
		"held.base.x function":      r + "changed.ct:2",
		"merged object":             r + "changed.ct:6",
		"merged.x function":         r + "changed.ct:6",
		"tree object":               r + "changed.ct:8",
		"tree.leaf object":          r + "changed.ct:8",
		"tree.leaf.x function":      r + "changed.ct:8",
		"tree.web function":         r + "changed.ct:1",
		"passed object":             r + "changed.ct:10",
		"passed.x function":         r + "changed.ct:10",
		"swapped object":            r + "changed.ct:12",
		"swapped.x function":        r + "changed.ct:12",
		"afterDelete object":        r + "changed.ct:16",
		"afterDelete.x function":    r + "changed.ct:16",
		"unpacked object":           r + "changed.ct:17",
		"unpacked.x function":       r + "changed.ct:17",
		"inFunction object":         r + "changed.ct:19",
		"inFunction.x function":     r + "changed.ct:19",
		"looped object":             r + "changed.ct:21",
		"looped.x function":         r + "changed.ct:21",
		"read object":               r + "changed.ct:23",
		"read.x function":           r + "changed.ct:1",
		"inner object":              r + "changed.ct:25",
		"inner.leaf object":         r + "changed.ct:25",
		"inner.leaf.x function":     r + "changed.ct:25",
		"inner.web function":        r + "changed.ct:1",
		"initial object":            r + "changed.ct:27",
		"initial.x function":        r + "changed.ct:1", // current changes, not this
		"current object":            r + "changed.ct:28",
		"current.x function":        r + "changed.ct:28",
		"setCurrent function":       r + "changed.ct:29",
		"holder object":             r + "changed.ct:30",
		"holder.current object":     r + "changed.ct:28",
		"holder.current.x function": r + "changed.ct:28",
	}, places(t, info.Exports, cacheDir, nil))
}

func TestInspectPackage_SubPath(t *testing.T) {
	info, cacheDir, err := inspectFiles(t, "github.com/o/r@v1/adapters", map[string]string{
		"github.com/o/r@v1/index.ct":          `export const root = 1;`,
		"github.com/o/r@v1/adapters/index.ct": `export { root as again } from "../index.ct"; export const x = 1;`,
	})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(cacheDir, "github.com/o/r@v1"), info.Dir)
	assert.Equal(t, map[string]string{
		"again constant": "github.com/o/r@v1/index.ct:1",
		"x constant":     "github.com/o/r@v1/adapters/index.ct:1",
	}, places(t, info.Exports, cacheDir, nil))
}

func TestInspectPackage_Options(t *testing.T) {
	info, _, err := inspectFiles(t, "github.com/o/r@v1", map[string]string{
		"github.com/o/r@v1/factory.ct": factoryHelper,
		"github.com/o/r@v1/index.ct": `import { factory } from "./factory.ct";
const str = { type: "string" };
const any = { type: "object", preserveUnknown: true };
export const f = factory({ type: "object", properties: {
  zeta: { ...str, description: "The name." },
  off: { type: "boolean", optional: true, default: false },
  zero: { type: "integer", optional: true, default: 0 },
  nil: { ...any, optional: true, default: null },
  undef: { ...str, optional: true, default: undefined },
  size: { type: "string", enum: ["small", "medium"], optional: true, default: "small" },
  sizes: { type: "array", items: { type: "string", enum: ["a", "b"] } },
  port: { type: "string", intOrString: true },
  maps: { type: "array", items: { type: "object", additionalProperties: any } },
  tags: { type: "array", items: { ...str, description: "One tag." } },
  scaling: { type: "object", optional: true, properties: { min: { type: "integer" } } },
  rules: { type: "array", items: { type: "object", properties: { "x-y": str } } },
  mounts: { type: "object", additionalProperties: { type: "object", properties: { path: str } } },
} }, () => 1);
export const scalar = factory({ type: "array", items: { type: "integer" } }, () => 1);
export const noFields = factory({ type: "object", properties: {} }, () => 1);
`,
	})
	require.NoError(t, err)

	var got []string
	for _, o := range info.Find("f").Options {
		got = append(got, strings.Join([]string{o.Name, o.Type, jsonOf(t, o.Required), string(o.Default), o.Description}, "|"))
	}
	assert.Equal(t, []string{
		"zeta|string|true||The name.",
		"off|boolean|false|false|",
		"zero|integer|false|0|",
		"nil|any|false|null|",
		"undef|string|false||",
		`size|"small" | "medium"|false|"small"|`,
		`sizes|("a" | "b")[]|true||`,
		"port|integer | string|true||",
		"maps|(map[string]any)[]|true||",
		"tags|string[]|true||One tag.",
		"scaling|object|false||",
		"scaling.min|integer|true||",
		"rules|object[]|true||",
		`rules[]["x-y"]|string|true||`,
		"mounts|map[string]object|true||",
		"mounts.<key>.path|string|true||",
	}, got)

	assert.Equal(t, "integer[]", info.Find("scalar").Input)
	assert.JSONEq(t, `[]`, jsonOf(t, info.Find("noFields").Options), "an empty list, not null")
	assert.NotContains(t, jsonOf(t, PackageExport{Name: "x", Kind: ExportConstant}), "options")
}

func TestInspectPackage_Failures(t *testing.T) {
	defer func(d time.Duration) { DefaultTimeout = d }(DefaultTimeout)
	DefaultTimeout = 200 * time.Millisecond

	for _, tc := range []struct {
		name, src, code, message, file string
	}{
		{"throws on import", "\nthrow new Error('no luck');", diag.CodeRuntime, "no luck", "github.com/o/r@v1/index.ct"},
		{"loops on import", "let n = 0;\nwhile (true) { n++; }", diag.CodeTimeout, "did not finish", "github.com/o/r@v1/index.ct"},
		{"getter loops", "export const o = { get x() { while (true) {} } };", diag.CodeTimeout, "did not finish", "github.com/o/r@v1/index.ct"},
		{"getter throws", "export const o = { get x() { throw new Error('bad getter'); } };", diag.CodeRuntime, "bad getter", "github.com/o/r@v1/index.ct"},
		{"does not parse", "export const = 1;", diag.CodeSyntax, "Expected identifier", "github.com/o/r@v1/index.ct"},
		{"two versions", `export * from "github.com/o/dep@v1"; export * as b from "github.com/o/dep@v2";`, diag.CodeVersionConflict, "2 versions", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := inspectFiles(t, "github.com/o/r@v1", map[string]string{
				"github.com/o/r@v1/index.ct":   tc.src,
				"github.com/o/dep@v1/index.ct": "export const a = 1;",
				"github.com/o/dep@v2/index.ct": "export const a = 1;",
			})
			var list diag.List
			require.True(t, errors.As(err, &list), "%v", err)
			assert.Equal(t, tc.code, list[0].Code)
			assert.Contains(t, list[0].Message, tc.message)
			assert.Equal(t, tc.file, list[0].File)
			assert.NotContains(t, err.Error(), packageEntry)
		})
	}
}

func TestInspectPackage_NothingToImport(t *testing.T) {
	files := map[string]string{"github.com/o/r@v1/index.ct": "", "github.com/o/empty@v1/README.md": "x"}
	for _, address := range []string{"github.com/o/r@v1/nope", "https://github.com/o/empty@v1"} {
		_, _, err := inspectFiles(t, address, files)
		var list diag.List
		require.True(t, errors.As(err, &list), "%v", err)
		assert.Equal(t, diag.CodeImport, list[0].Code)
		assert.Equal(t, "nothing to import at "+address, list[0].Message)
	}
}

func TestInspectPackage_CyclesEnd(t *testing.T) {
	info, _, err := inspectFiles(t, "github.com/o/r@v1", map[string]string{
		"github.com/o/r@v1/index.ct": "export const a: any = { f: () => 1 };\na.self = a;\n",
	})
	require.NoError(t, err)
	assert.Equal(t, ExportConstant, info.Find("a.self").Kind)
}

func TestPackageInfo_UnknownExport(t *testing.T) {
	info := &PackageInfo{Exports: []PackageExport{
		{Name: "vol", Kind: ExportFunction},
		{Name: "app", Kind: ExportObject, Members: []PackageExport{{Name: "app.web"}, {Name: "app.job"}}},
	}}
	for _, tc := range []struct{ name, hint string }{
		{"app.wbe", `did you mean "app.web"? members of app: app.job, app.web`},
		{"ap", `did you mean "app"? exports: app, vol`},
		{"job", `did you mean "app.job"? exports: app, vol`},
		{"somethingElse", `exports: app, vol`},
	} {
		d := info.UnknownExport("github.com/o/r@v1", tc.name)
		assert.Equal(t, diag.CodeImport, d.Code)
		assert.Equal(t, `package github.com/o/r@v1 has no export "`+tc.name+`"`, d.Message)
		assert.Equal(t, tc.hint, d.Hint)
	}
}
