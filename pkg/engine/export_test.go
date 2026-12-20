package engine

import "github.com/evanw/esbuild/pkg/api"

// UserChain exposes userChain to tests.
var UserChain = userChain

// BuildErrors bundles entry exactly as given (no filepath.Abs), with the
// transpiler's plugins, and returns esbuild's errors as "<plugin>: <text>".
func (t *Transpiler) BuildErrors(entry, workDir string) []string {
	t.resetRoots()
	t.addRoot(workDir)
	res := api.Build(t.buildOptions(entry, workDir))
	var texts []string
	for _, m := range res.Errors {
		texts = append(texts, m.PluginName+": "+m.Text)
	}
	return texts
}
