//go:build unix

package mapper_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/internal/mapper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServe_RemovesStaleStamps(t *testing.T) {
	c, _ := newCache(t)
	dir := t.TempDir()
	stampOf := func(name string) string { return filepath.Join(dir, "ct-content-mapper-"+name+".stamp") }
	own := stampOf(fmt.Sprint(os.Getpid()))
	live := stampOf(fmt.Sprint(os.Getppid()))
	stale := stampOf("999999999") // above any pid_max: no such process
	others := []string{stampOf("abc"), stampOf("0"), filepath.Join(dir, "other.stamp"), stale + ".bak"}
	for _, f := range append([]string{own, live, stale}, others...) {
		writeFile(t, f, "1\n")
	}

	cl := startServer(t, mapper.Options{Cache: c, StampPath: own})
	require.Nil(t, cl.call("initialize", mapper.InitializeParams{}).Error)

	_, err := os.Stat(stale)
	assert.True(t, os.IsNotExist(err), "the stamp of a dead process is removed")
	for _, f := range append([]string{own, live}, others...) {
		_, err := os.Stat(f)
		assert.NoError(t, err, "kept: %s", filepath.Base(f))
	}
}
