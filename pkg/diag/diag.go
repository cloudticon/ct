// Package diag defines the structured errors ct reports for bad .ct code and
// bad manifests. Every diagnostic carries what a human or an AI agent needs to
// fix the problem in one step: a stable code, the source position, the object
// and field involved, and a hint.
package diag

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Stable diagnostic codes. Tools may match on them; don't rename.
const (
	CodeError             = "error" // anything without a more specific code
	CodeSyntax            = "syntax"
	CodeImport            = "import"
	CodeAsync             = "async-not-supported"
	CodeRuntime           = "runtime"
	CodeTimeout           = "timeout"
	CodeDuplicate         = "duplicate-resource"
	CodeInvalidResource   = "invalid-resource"
	CodeUnknownKind       = "unknown-kind"
	CodeUnknownField      = "unknown-field"
	CodeInvalidValue      = "invalid-value"
	CodeMissingField      = "missing-field"
	CodeNamespaceNotFound = "namespace-not-found"
	// CodeForbidden: the cluster refused the kubeconfig user (RBAC or
	// credentials) when applying an object.
	CodeForbidden = "forbidden"
	// CodeInvalidInput is what packages use (by convention, see README) to
	// reject the input of a factory call.
	CodeInvalidInput = "invalid-input"
	CodeValues       = "values" // bad values file or --set override
	// CodeUnknownValuesKey: the code read a Values key that no values file
	// or --set declares (optional keys are declared as null).
	CodeUnknownValuesKey = "unknown-values-key"
	CodeUsage            = "usage" // ct was called wrongly: arguments, flags, command
	// CodeMemoryLimit: the render's heap grew past the engine's cap.
	CodeMemoryLimit = "memory-limit"
	// CodeImportOutsidePackage: an import leaves the package it is in (a
	// parent path, an absolute path, a symlink pointing out) or names a file
	// type ct does not load.
	CodeImportOutsidePackage = "import-outside-package"
	// CodeLockMismatch: ct.lock is missing, invalid, or does not match the
	// imports (an import not pinned, a pin nothing uses, a package not
	// vendored).
	CodeLockMismatch = "lock-mismatch"
	// CodePackageHashMismatch: a package's files differ from the hash
	// ct.lock pins.
	CodePackageHashMismatch = "package-hash-mismatch"
	// CodeCTVersionMismatch: the running ct is not the version ct.lock
	// requires.
	CodeCTVersionMismatch = "ct-version-mismatch"
	// CodeInvalidRelease: a Release file does not parse or validate.
	CodeInvalidRelease = "invalid-release"
	// CodeSecretData: ct render met a Secret with data or stringData; secret
	// values must not be committed to a GitOps repository.
	CodeSecretData = "secret-data"
	// CodeEmptyRender: ct apply refused to prune because the render has no
	// objects.
	CodeEmptyRender = "empty-render"
	// CodeNotOwned: ct apply met an existing object that belongs to no or
	// another release and was not told to adopt it.
	CodeNotOwned = "not-owned"
	// CodeFieldConflict: server-side apply refused to take fields another
	// field manager owns.
	CodeFieldConflict = "field-conflict"
	// CodeReleaseLocked: another ct holds the release's Lease.
	CodeReleaseLocked = "release-locked"
	// CodeVersionConflict: one package is imported at versions that load
	// from different directories; a render loads one version per package.
	CodeVersionConflict = "version-conflict"
	// CodeRenderOutputTooLarge: a package image's render result does not
	// fit the render contract's payload limit (4 MiB after gzip).
	CodeRenderOutputTooLarge = "render-output-too-large"
)

// Frame is a position in a .ct/.ts source file.
type Frame struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Function string `json:"function,omitempty"`
}

func (f Frame) String() string {
	pos := fmt.Sprintf("%s:%d:%d", f.File, f.Line, f.Column)
	if f.Function != "" {
		return fmt.Sprintf("%s (%s)", f.Function, pos)
	}
	return pos
}

// Diagnostic is one problem found while bundling, running or validating.
type Diagnostic struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Release is the Release file being rendered (ct render), when there
	// is one; File is then relative to that release's package.
	Release string `json:"release,omitempty"`
	// File/Line/Column locate the problem in the user's sources: the bad
	// line for bundle errors, the throwing line for runtime errors, or the
	// call that registered the object for manifest errors.
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Column int    `json:"column,omitempty"`
	// LineText is the source line, when known.
	LineText string `json:"lineText,omitempty"`
	// Resource names the object involved, e.g. `Deployment "web"`.
	Resource string `json:"resource,omitempty"`
	// Path is the field inside Resource, e.g. `spec.template.spec.containers[0].image`.
	Path  string  `json:"path,omitempty"`
	Hint  string  `json:"hint,omitempty"`
	Stack []Frame `json:"stack,omitempty"`
}

// At sets the source position from a frame.
func (d Diagnostic) At(f *Frame) Diagnostic {
	if f != nil {
		d.File, d.Line, d.Column = f.File, f.Line, f.Column
	}
	return d
}

// AtChain sets the position from the first frame of a call chain (innermost
// first) and keeps the callers as the stack, so a problem built inside a
// helper still shows which call produced it.
func (d Diagnostic) AtChain(chain []Frame) Diagnostic {
	if len(chain) == 0 {
		return d
	}
	d = d.At(&chain[0])
	if len(chain) > 1 {
		d.Stack = chain[1:]
	}
	return d
}

// Chain renders a call chain as "lib/app.ct:3:5 <- main.ct:10:1".
func Chain(chain []Frame) string {
	parts := make([]string, len(chain))
	for i, f := range chain {
		parts[i] = fmt.Sprintf("%s:%d:%d", f.File, f.Line, f.Column)
	}
	return strings.Join(parts, " <- ")
}

// Location returns "file:line:col", "file:line", "file" or "".
func (d Diagnostic) Location() string {
	switch {
	case d.File == "":
		return ""
	case d.Line == 0:
		return d.File
	case d.Column == 0:
		return fmt.Sprintf("%s:%d", d.File, d.Line)
	default:
		return fmt.Sprintf("%s:%d:%d", d.File, d.Line, d.Column)
	}
}

// String renders the diagnostic for a terminal:
//
//	main.ct:12:3: Deployment "web": spec.image: unknown field [unknown-field]
//	    12 |   image: "nginx",
//	  hint: container fields go under spec.template.spec.containers[]
func (d Diagnostic) String() string {
	var b strings.Builder
	if d.Release != "" {
		b.WriteString(d.Release)
		b.WriteString(": ")
	}
	if loc := d.Location(); loc != "" {
		b.WriteString(loc)
		b.WriteString(": ")
	}
	if d.Resource != "" {
		b.WriteString(d.Resource)
		b.WriteString(": ")
	}
	if d.Path != "" {
		b.WriteString(d.Path)
		b.WriteString(": ")
	}
	b.WriteString(d.Message)
	if d.Code != "" {
		fmt.Fprintf(&b, " [%s]", d.Code)
	}
	if d.LineText != "" {
		fmt.Fprintf(&b, "\n    %d | %s", d.Line, d.LineText)
	}
	for _, f := range d.Stack {
		fmt.Fprintf(&b, "\n    at %s", f)
	}
	if d.Hint != "" {
		fmt.Fprintf(&b, "\n  hint: %s", d.Hint)
	}
	return b.String()
}

// List is an error made of one or more diagnostics.
type List []Diagnostic

func (l List) Error() string {
	parts := make([]string, len(l))
	for i, d := range l {
		parts[i] = d.String()
	}
	return strings.Join(parts, "\n")
}

// Errorf wraps a single diagnostic as an error.
func Errorf(code, format string, args ...interface{}) List {
	return List{{Code: code, Message: fmt.Sprintf(format, args...)}}
}

// JSON renders diagnostics as {"errors": [...]} for machine consumers.
func JSON(l List) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(struct {
		Errors List `json:"errors"`
	}{l})
	return buf.Bytes()
}
