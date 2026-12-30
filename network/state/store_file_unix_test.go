//go:build unix

package state

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// The disk is full in the middle of a save: the test runs itself again in a
// process that may write no file longer than the first part of the state.
func TestFileStoreFailedWriteKeepsTheFile(t *testing.T) {
	const pathVariable = "FILE_STORE_TEST_LIMITED_PATH"
	ctx := context.Background()
	if path := os.Getenv(pathVariable); path != "" {
		signal.Ignore(syscall.SIGXFSZ)
		require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 8192, Max: 8192}))
		require.ErrorIs(t, NewFileStore(path).Save(ctx, sizedState(2)), syscall.EFBIG)
		return
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")
	store := NewFileStore(path)
	require.NoError(t, store.Save(ctx, sizedState(1)))

	limited := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	limited.Env = append(os.Environ(), pathVariable+"="+path)
	out, err := limited.CombinedOutput()
	require.NoError(t, err, "%s", out)

	require.Equal(t, []string{"state.yaml"}, fileNames(t, dir), "nothing else stays in the directory")
	got, err := store.Load(ctx)
	require.NoError(t, err)
	requireSizedState(t, 1, got)

	require.NoError(t, store.Save(ctx, sizedState(2)))
	got, err = store.Load(ctx)
	require.NoError(t, err)
	requireSizedState(t, 2, got)
}
