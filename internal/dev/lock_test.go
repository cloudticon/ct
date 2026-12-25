package dev

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// selectedProject writes a project whose factories package asks for
// k8s@v1.33.2 while main.ct and dev.ct ask for k8s@v1.35.0, and a ct.lock
// that selected v1.35.0 for both (as `ct lock` writes it). The package
// cache is a temp dir served by a fake remote; nothing touches a cluster.
func selectedProject(t *testing.T) string {
	t.Helper()
	remote := map[string]string{
		"acme/factories@v1.0.0": `export { v as fv } from "github.com/acme/k8s@v1.33.2";`,
		"acme/k8s@v1.33.2":      `export const v = "1.33.2";`,
		"acme/k8s@v1.35.0":      `export const v = "1.35.0";`,
	}
	fetch := func(ref *cache.PackageRef, commit, dir string) (string, error) {
		body, ok := remote[ref.Owner+"/"+ref.Repo+"@"+ref.GitRef()]
		if !ok {
			return "", fmt.Errorf("not found")
		}
		sum := sha1.Sum([]byte(body))
		got := hex.EncodeToString(sum[:])
		if commit != "" && commit != got {
			return "", fmt.Errorf("commit %s not found", commit)
		}
		return got, os.WriteFile(filepath.Join(dir, "index.ts"), []byte(body), 0o644)
	}
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: fetch}
	orig := newPackageCache
	newPackageCache = func() (*cache.Cache, error) { return c, nil }
	t.Cleanup(func() { newPackageCache = orig })
	// The by-version cache holds every version too, so a render that
	// ignores ct.lock finds both and fails with version-conflict instead
	// of reaching for the network.
	t.Setenv("CT_CACHE_DIR", c.Dir)
	for _, url := range []string{"https://github.com/acme/factories@v1.0.0", "https://github.com/acme/k8s@v1.33.2", "https://github.com/acme/k8s@v1.35.0"} {
		_, err := c.Resolve(url)
		require.NoError(t, err)
	}

	pin := func(url, selected string) lock.Package {
		p := lock.Package{URL: url, Selected: selected}
		dir, commit, err := c.Fetch(p.ResolvedURL())
		require.NoError(t, err)
		hash, err := lock.HashDir(dir)
		require.NoError(t, err)
		p.Commit, p.Hash = commit, hash
		return p
	}

	dir := t.TempDir()
	imports := `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.35.0";
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(imports+
		`__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "k8s-" + fv + "-" + v } });
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "dev.ct"), []byte(imports+
		`console.log(fv, v);
`), 0o644))
	f := &lock.File{CT: "test", Packages: []lock.Package{
		pin("https://github.com/acme/factories@v1.0.0", ""),
		pin("https://github.com/acme/k8s@v1.33.2", "v1.35.0"),
		pin("https://github.com/acme/k8s@v1.35.0", ""),
	}}
	require.NoError(t, f.Write(dir))
	return dir
}

func TestRenderMainResources_FollowsSelectedLock(t *testing.T) {
	dir := selectedProject(t)
	resources, _, err := renderMainResources(dir, "default", "dev", nil)
	require.NoError(t, err, "ct lock selected one version of k8s; ct dev must render with it")
	require.Len(t, resources, 1)
	assert.Equal(t, "k8s-1.35.0-1.35.0", resources[0]["metadata"].(map[string]interface{})["name"])
}

func TestBundleEntry_DevCtFollowsSelectedLock(t *testing.T) {
	dir := selectedProject(t)
	_, err := bundleEntry(dir, "dev.ct")
	require.NoError(t, err)
}
