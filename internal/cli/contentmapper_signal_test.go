//go:build unix

package cli

import (
	"context"
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/cloudticon/ct/internal/mapper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentMapper_SignalEndsServeAndRemovesStamp(t *testing.T) {
	t.Setenv("CT_CACHE_DIR", t.TempDir())
	stamp := mapper.DefaultStampPath()
	inR, inW := io.Pipe() // input that never ends
	defer inW.Close()

	cmd := newContentMapperCmd()
	cmd.SetIn(inR)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(nil)
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(context.Background()) }()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(stamp); err == nil {
			break
		}
		require.True(t, time.Now().Before(deadline), "the stamp was not created")
		time.Sleep(5 * time.Millisecond)
	}
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))

	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("content-mapper did not stop on SIGTERM")
	}
	_, err := os.Stat(stamp)
	assert.True(t, os.IsNotExist(err), "the stamp is removed")
}
