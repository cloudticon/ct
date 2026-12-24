package scaffold_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cloudticon/ct/internal/scaffold"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Markdown cannot read the version constants, so this test holds the import
// statements of the user documentation to them. docs/rfc and docs/superpowers
// are historical and left alone.
func TestDocs_ImportTheLibrariesAtTheScaffoldVersions(t *testing.T) {
	want := map[string]string{
		"k8s":           scaffold.K8sVersion,
		"k8s-factories": scaffold.K8sFactoriesVersion,
	}
	statement := regexp.MustCompile(`\bimport\b.*\bfrom\s+"github\.com/cloudticon/(k8s-factories|k8s)@([^"/]+)`)

	docs, err := filepath.Glob("../../docs/*.md")
	require.NoError(t, err)
	require.NotEmpty(t, docs)

	found := 0
	for _, path := range append(docs, "../../README.md") {
		content, err := os.ReadFile(path)
		require.NoError(t, err)
		for i, line := range strings.Split(string(content), "\n") {
			for _, m := range statement.FindAllStringSubmatch(line, -1) {
				found++
				assert.Equal(t, want[m[1]], m[2], "%s:%d imports %s at another version than ct init",
					strings.TrimPrefix(path, "../../"), i+1, m[1])
			}
		}
	}
	assert.NotZero(t, found, "no library import found in the documentation")
}
