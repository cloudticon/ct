package packages

import (
	"reflect"
	"testing"
)

func paths(specs []Specifier) []string {
	var out []string
	for _, s := range specs {
		out = append(out, s.Path)
	}
	return out
}

func TestSpecifiers(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{"named import", `import { a } from "./x"`, []string{"./x"}},
		{"side effect", `import "./side"`, []string{"./side"}},
		{"export star single quotes", `export * from 'github.com/o/r@v1/lib'`, []string{"github.com/o/r@v1/lib"}},
		{"type import", `import type { T } from "./t.ct"`, []string{"./t.ct"}},
		{"multi-line", "import {\n  a,\n  b, // c\n} from \"./m\"\n", []string{"./m"}},
		{"dynamic", `const m = await import("./lazy")`, []string{"./lazy"}},
		{"dynamic with options", `import("./lazy", { with: {} })`, []string{"./lazy"}},
		{"export named from", `export { a } from "x"`, []string{"x"}},
		{"default and named", `import x, { y } from "x"`, []string{"x"}},
		{"namespace", `import * as ns from "./ns"`, []string{"./ns"}},
		{"several", "import a from \"./a\";\nimport \"./b\";\nexport * from './c';\n", []string{"./a", "./b", "./c"}},
		{"multibyte before", "// zażółć gęślą jaźń\nimport a from \"./a\"", []string{"./a"}},
		{"import meta", `const u = import.meta.url`, nil},
		{"reimport", `reimport "./a"; myimport("./b"); import2("./c")`, nil},
		{"property access", `obj.import("./a"); obj . import("./b"); o?.import("./c")`, nil},
		{"from as identifier", `export const from = "x"; foo.from("y")`, nil},
		{"import in template expression", "`${ import(\"./t\") }`", []string{"./t"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := []byte(tt.src)
			specs := Specifiers(src)
			if got := paths(specs); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("paths = %v, want %v", got, tt.want)
			}
			for _, s := range specs {
				if string(src[s.Start:s.End]) != s.Path {
					t.Errorf("src[%d:%d] = %q, want %q", s.Start, s.End, src[s.Start:s.End], s.Path)
				}
			}
		})
	}
}

func TestSpecifiers_IgnoresCommentsStringsTemplates(t *testing.T) {
	src := "// import \"./a\"\n" +
		"/* from \"./b\" */\n" +
		"const s = 'from \"./c\"'\n" +
		"const t = `import(\"./d\")`\n" +
		"const u = `a ${ `b ${ \"import('./e')\" }` } c`\n" +
		"const v = \"import \\\"./f\\\"\"\n" +
		"export { s } from \"./real\"\n"
	if got, want := paths(Specifiers([]byte(src))), []string{"./real"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

func TestSpecifiers_ByteOffsetsAfterMultibyte(t *testing.T) {
	src := []byte("// Zażółć\nimport a from \"./ą\"")
	specs := Specifiers(src)
	if len(specs) != 1 || string(src[specs[0].Start:specs[0].End]) != "./ą" {
		t.Fatalf("specs = %+v", specs)
	}
}

func TestSpecifiers_UnterminatedInputDoesNotPanic(t *testing.T) {
	for _, s := range []string{`import "./a`, "import {", "/* open", "`open ${", `import(`, `export * from`, "'"} {
		_ = Specifiers([]byte(s))
	}
}
