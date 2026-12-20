package mapper

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/packages"
)

// Segment maps a span of the transformed text to a span of the original:
// virtualStart, virtualLength, originalStart, originalLength, kind. Offsets
// are UTF-8 byte offsets.
type Segment [5]int

// Segment kinds of the content mapper protocol.
const (
	// Verbatim spans are identical in both texts (equal lengths).
	Verbatim = 0
	// Alias spans replace the original text; positions inside map to the
	// whole original span.
	Alias = 2
)

// Missing is a package import whose package is not available offline, at
// the byte offsets of its specifier (quotes excluded).
type Missing struct {
	URL        string
	Start, End int
}

// knownExtensions are the extensions a relative specifier may already carry;
// such specifiers are left as written.
var knownExtensions = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".ct", ".json"}

// Rewrite returns src with the import specifiers TypeScript cannot resolve
// on its own replaced by explicit paths, following ct's resolution:
//
//   - a relative specifier without a known extension that resolves to a .ct
//     file (<spec>.ct or <spec>/index.ct, and no .ts file first, in the order
//     of engine.ResolveFilePath) gets that file's suffix;
//   - a package specifier becomes the absolute path of the file it loads in
//     the package directory resolve returns, without a .ts extension. When
//     resolve reports the package unavailable, the specifier is left as is
//     and listed in missing. A path that cannot stand in a string literal
//     unescaped (quotes, backslashes, line terminators) is left as written
//     and not listed.
//
// segs cover the whole transformed text: Verbatim spans between Alias spans
// over the rewritten specifiers.
func Rewrite(file string, src []byte, resolve func(url string) (string, bool)) (text string, segs []Segment, missing []Missing) {
	dir := filepath.Dir(file)
	var b strings.Builder
	b.Grow(len(src))
	orig := 0 // next original byte not yet copied
	for _, spec := range packages.Specifiers(src) {
		var repl string
		switch url, isPackage := packages.ImportURL(spec.Path); {
		case isRelative(spec.Path):
			repl = rewriteRelative(dir, spec.Path)
		case isPackage:
			subPath := packageSubPath(spec.Path)
			if leavesPackage(subPath) {
				continue
			}
			pkgDir, ok := resolve(url)
			if !ok {
				missing = append(missing, Missing{URL: url, Start: spec.Start, End: spec.End})
				continue
			}
			repl = filepath.ToSlash(strings.TrimSuffix(engine.ResolveFilePath(pkgDir, subPath), ".ts"))
			if !safeInStringLiteral(repl) {
				// Escaping would shift the mapped offsets; the import stays
				// unresolved rather than reported missing, which would only
				// download the package again.
				continue
			}
		}
		if repl == "" || repl == spec.Path {
			continue
		}
		if spec.Start > orig {
			segs = append(segs, Segment{b.Len(), spec.Start - orig, orig, spec.Start - orig, Verbatim})
			b.Write(src[orig:spec.Start])
		}
		segs = append(segs, Segment{b.Len(), len(repl), spec.Start, spec.End - spec.Start, Alias})
		b.WriteString(repl)
		orig = spec.End
	}
	if len(src) > orig {
		segs = append(segs, Segment{b.Len(), len(src) - orig, orig, len(src) - orig, Verbatim})
		b.Write(src[orig:])
	}
	return b.String(), segs, missing
}

// safeInStringLiteral reports whether s can stand between the quotes of a
// TypeScript string literal as it is: no quote, backslash or line
// terminator.
func safeInStringLiteral(s string) bool {
	return !strings.ContainsAny(s, "\"'\\\n\r\u2028\u2029")
}

func isRelative(spec string) bool {
	return strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../")
}

// rewriteRelative returns the specifier with the .ct suffix it resolves to,
// or "" when it needs none.
func rewriteRelative(dir, spec string) string {
	if slices.Contains(knownExtensions, filepath.Ext(spec)) {
		return ""
	}
	target := engine.ResolveFilePath(dir, spec)
	if filepath.Ext(target) != ".ct" {
		return ""
	}
	if target == filepath.Join(dir, spec+".ct") {
		return spec + ".ct"
	}
	return strings.TrimSuffix(spec, "/") + "/index.ct"
}

// packageSubPath is the path inside the package; URL imports have none, as
// in the transpiler.
func packageSubPath(spec string) string {
	if packages.IsURLImport(spec) {
		return ""
	}
	_, sub := packages.SplitPackagePath(spec)
	return sub
}

// leavesPackage reports a sub-path with a ".." segment, which the
// transpiler refuses.
func leavesPackage(subPath string) bool {
	return slices.Contains(strings.Split(strings.ReplaceAll(subPath, `\`, "/"), "/"), "..")
}
