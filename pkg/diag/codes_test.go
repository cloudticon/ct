package diag_test

import (
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/stretchr/testify/assert"
)

// TestCodes_Stable pins every diagnostic code's string. Tools and agents
// match on these: changing one here must be a deliberate, announced change.
func TestCodes_Stable(t *testing.T) {
	assert.Equal(t, map[string]string{
		"CodeError":                "error",
		"CodeSyntax":               "syntax",
		"CodeImport":               "import",
		"CodeAsync":                "async-not-supported",
		"CodeRuntime":              "runtime",
		"CodeTimeout":              "timeout",
		"CodeDuplicate":            "duplicate-resource",
		"CodeInvalidResource":      "invalid-resource",
		"CodeUnknownKind":          "unknown-kind",
		"CodeUnknownField":         "unknown-field",
		"CodeInvalidValue":         "invalid-value",
		"CodeMissingField":         "missing-field",
		"CodeNamespaceNotFound":    "namespace-not-found",
		"CodeForbidden":            "forbidden",
		"CodeInvalidInput":         "invalid-input",
		"CodeValues":               "values",
		"CodeUnknownValuesKey":     "unknown-values-key",
		"CodeUsage":                "usage",
		"CodeMemoryLimit":          "memory-limit",
		"CodeImportOutsidePackage": "import-outside-package",
		"CodeLockMismatch":         "lock-mismatch",
		"CodePackageHashMismatch":  "package-hash-mismatch",
		"CodeCTVersionMismatch":    "ct-version-mismatch",
		"CodeVersionConflict":      "version-conflict",
		"CodeRenderOutputTooLarge": "render-output-too-large",
	}, map[string]string{
		"CodeError":                diag.CodeError,
		"CodeSyntax":               diag.CodeSyntax,
		"CodeImport":               diag.CodeImport,
		"CodeAsync":                diag.CodeAsync,
		"CodeRuntime":              diag.CodeRuntime,
		"CodeTimeout":              diag.CodeTimeout,
		"CodeDuplicate":            diag.CodeDuplicate,
		"CodeInvalidResource":      diag.CodeInvalidResource,
		"CodeUnknownKind":          diag.CodeUnknownKind,
		"CodeUnknownField":         diag.CodeUnknownField,
		"CodeInvalidValue":         diag.CodeInvalidValue,
		"CodeMissingField":         diag.CodeMissingField,
		"CodeNamespaceNotFound":    diag.CodeNamespaceNotFound,
		"CodeForbidden":            diag.CodeForbidden,
		"CodeInvalidInput":         diag.CodeInvalidInput,
		"CodeValues":               diag.CodeValues,
		"CodeUnknownValuesKey":     diag.CodeUnknownValuesKey,
		"CodeUsage":                diag.CodeUsage,
		"CodeMemoryLimit":          diag.CodeMemoryLimit,
		"CodeImportOutsidePackage": diag.CodeImportOutsidePackage,
		"CodeLockMismatch":         diag.CodeLockMismatch,
		"CodePackageHashMismatch":  diag.CodePackageHashMismatch,
		"CodeCTVersionMismatch":    diag.CodeCTVersionMismatch,
		"CodeVersionConflict":      diag.CodeVersionConflict,
		"CodeRenderOutputTooLarge": diag.CodeRenderOutputTooLarge,
	})
}
