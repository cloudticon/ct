package mapper_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/cloudticon/ct/internal/mapper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func noPackages(string) (string, bool) { return "", false }

// reconstruct rebuilds the original text from the segments: Verbatim spans
// copy the transformed text, Alias spans take the original bytes.
func reconstruct(t *testing.T, src []byte, text string, segs []mapper.Segment) string {
	t.Helper()
	var b strings.Builder
	v, o := 0, 0
	for _, s := range segs {
		require.Equal(t, v, s[0], "segments are contiguous in the transformed text")
		require.Equal(t, o, s[2], "segments are contiguous in the original text")
		switch s[4] {
		case mapper.Verbatim:
			require.Equal(t, s[1], s[3])
			b.WriteString(text[s[0] : s[0]+s[1]])
		case mapper.Alias:
			b.WriteString(string(src[s[2] : s[2]+s[3]]))
		default:
			t.Fatalf("unexpected segment kind %d", s[4])
		}
		v, o = s[0]+s[1], s[2]+s[3]
	}
	require.Equal(t, len(text), v)
	return b.String()
}

func TestRewrite_ExtensionlessCtImport(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "lib", "factory.ct"), "export const f = 1;\n")
	file := filepath.Join(dir, "main.ct")
	src := []byte(`import { f } from "./lib/factory";` + "\nf;\n")

	text, segs, missing := mapper.Rewrite(file, src, noPackages)

	assert.Contains(t, text, `"./lib/factory.ct"`)
	assert.Empty(t, missing)
	require.Len(t, segs, 3)
	assert.Equal(t, mapper.Verbatim, segs[0][4])
	assert.Equal(t, mapper.Alias, segs[1][4])
	assert.Equal(t, mapper.Verbatim, segs[2][4])
	assert.Equal(t, string(src), reconstruct(t, src, text, segs))
}

func TestRewrite_IndexCtImport(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "lib", "index.ct"), "export const f = 1;\n")
	src := []byte(`import { f } from "./lib";`)

	text, _, _ := mapper.Rewrite(filepath.Join(dir, "main.ct"), src, noPackages)

	assert.Equal(t, `import { f } from "./lib/index.ct";`, text)
}

func TestRewrite_PrefersTsSibling(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "lib", "x.ts"), "export const x = 1;\n")
	writeFile(t, filepath.Join(dir, "lib", "x.ct"), "export const x = 2;\n")
	src := []byte(`import { x } from "./lib/x";`)

	text, segs, missing := mapper.Rewrite(filepath.Join(dir, "main.ct"), src, noPackages)

	assert.Equal(t, string(src), text)
	assert.Empty(t, missing)
	assert.Equal(t, []mapper.Segment{{0, len(src), 0, len(src), mapper.Verbatim}}, segs)
}

func TestRewrite_KnownExtensionUntouched(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "lib", "x.ct"), "")
	writeFile(t, filepath.Join(dir, "lib", "x.ct.ct"), "")
	src := []byte(`import "./lib/x.ct"; import "./missing";`)

	text, _, missing := mapper.Rewrite(filepath.Join(dir, "main.ct"), src, noPackages)

	assert.Equal(t, string(src), text)
	assert.Empty(t, missing, "relative imports are never reported as missing packages")
}

func TestRewrite_PackageWithSubPath(t *testing.T) {
	pkg := filepath.Join(t.TempDir(), "github.com", "o", "r@v1")
	writeFile(t, filepath.Join(pkg, "lib", "x.ct"), "export const x = 1;\n")
	var got []string
	resolve := func(url string) (string, bool) {
		got = append(got, url)
		return pkg, true
	}
	src := []byte(`import { x } from "github.com/o/r@v1/lib/x";`)

	text, segs, missing := mapper.Rewrite(filepath.Join(t.TempDir(), "main.ct"), src, resolve)

	assert.Equal(t, []string{"https://github.com/o/r@v1"}, got)
	assert.Equal(t, `import { x } from "`+filepath.ToSlash(filepath.Join(pkg, "lib", "x.ct"))+`";`, text)
	assert.Empty(t, missing)
	assert.Equal(t, string(src), reconstruct(t, src, text, segs))
}

func TestRewrite_PackageTsEntryWithoutExtension(t *testing.T) {
	pkg := t.TempDir()
	writeFile(t, filepath.Join(pkg, "index.ts"), "export const x = 1;\n")
	resolve := func(string) (string, bool) { return pkg, true }
	src := []byte(`import { x } from "https://github.com/o/r@v1";`)

	text, _, _ := mapper.Rewrite(filepath.Join(t.TempDir(), "main.ct"), src, resolve)

	assert.Equal(t, `import { x } from "`+filepath.ToSlash(filepath.Join(pkg, "index"))+`";`, text)
}

func TestRewrite_VersionWithSlash(t *testing.T) {
	var got []string
	resolve := func(url string) (string, bool) {
		got = append(got, url)
		return "", false
	}
	// The URL form keeps everything after @ as the version, as render does;
	// the bare form ends the version at the first slash (ImportURL).
	src := []byte(`import "https://github.com/o/r@feature/x"; import "github.com/o/r@feature/x";`)

	mapper.Rewrite(filepath.Join(t.TempDir(), "main.ct"), src, resolve)

	assert.Equal(t, []string{"https://github.com/o/r@feature/x", "https://github.com/o/r@feature"}, got)
}

func TestRewrite_MissingPackage(t *testing.T) {
	src := []byte("// deps\nimport { webApp } from \"github.com/cloudticon/k8s-factories@master\";\n")

	text, segs, missing := mapper.Rewrite(filepath.Join(t.TempDir(), "main.ct"), src, noPackages)

	assert.Equal(t, string(src), text)
	assert.Equal(t, []mapper.Segment{{0, len(src), 0, len(src), mapper.Verbatim}}, segs)
	start := strings.Index(string(src), "github.com")
	end := start + len("github.com/cloudticon/k8s-factories@master")
	assert.Equal(t, []mapper.Missing{{URL: "https://github.com/cloudticon/k8s-factories@master", Start: start, End: end}}, missing)
}

func TestRewrite_PackageSubPathLeavingPackage(t *testing.T) {
	called := false
	resolve := func(string) (string, bool) { called = true; return t.TempDir(), true }
	src := []byte(`import "github.com/o/r@v1/../../etc/x";`)

	text, _, missing := mapper.Rewrite(filepath.Join(t.TempDir(), "main.ct"), src, resolve)

	assert.Equal(t, string(src), text)
	assert.Empty(t, missing)
	assert.False(t, called)
}

func TestRewrite_MultibyteBeforeImport(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.ct"), "export const a = 1;\n")
	src := []byte("// zażółć\nimport { a } from \"./a\"")

	text, segs, _ := mapper.Rewrite(filepath.Join(dir, "main.ct"), src, noPackages)

	start := strings.Index(string(src), "./a")
	require.Len(t, segs, 3)
	alias := segs[1]
	assert.Equal(t, mapper.Alias, alias[4])
	assert.Equal(t, start, alias[2])
	assert.Equal(t, len("./a"), alias[3])
	assert.Equal(t, start, alias[0], "the text before the import is unchanged")
	assert.Equal(t, len("./a.ct"), alias[1])
	assert.Equal(t, "./a.ct", text[alias[0]:alias[0]+alias[1]])
	assert.Equal(t, string(src), reconstruct(t, src, text, segs))
}

func TestRewrite_EmptySource(t *testing.T) {
	text, segs, missing := mapper.Rewrite("/x/main.ct", nil, noPackages)
	assert.Empty(t, text)
	assert.Empty(t, segs)
	assert.Empty(t, missing)
}

func TestRewrite_PackagePathUnsafeInStringLiteral(t *testing.T) {
	names := []string{`a"b`, "a'b", "a\nb", "a\rb", "a\u2028b"}
	if runtime.GOOS != "windows" {
		names = append(names, `a\b`)
	}
	for _, name := range names {
		t.Run(strconv.Quote(name), func(t *testing.T) {
			pkg := filepath.Join(t.TempDir(), name, "r@v1")
			resolve := func(string) (string, bool) { return pkg, true }
			src := []byte(`import { x } from "https://github.com/o/r@v1";`)

			text, segs, missing := mapper.Rewrite(filepath.Join(t.TempDir(), "main.ct"), src, resolve)

			assert.Equal(t, string(src), text, "specifier left as written")
			assert.Empty(t, missing, "not reported missing: downloading would not help")
			assert.Equal(t, string(src), reconstruct(t, src, text, segs))
		})
	}
}
