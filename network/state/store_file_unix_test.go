//go:build unix

package state

import (
	"context"
	"io/fs"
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

// The umask is for new files, and not for one that has its permissions.
func TestFileStoreUmask(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.yaml")
	store := NewFileStore(path)
	requireMode := func(want fs.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, want, info.Mode())
	}
	defer syscall.Umask(syscall.Umask(0o077))

	require.NoError(t, store.Save(ctx, sizedState(1)))
	requireMode(0o600)
	require.NoError(t, os.Chmod(path, 0o664))
	require.NoError(t, store.Save(ctx, sizedState(2)))
	requireMode(0o664)
	got, err := store.Load(ctx)
	require.NoError(t, err)
	requireSizedState(t, 2, got)
}

// The new content can be in place when a save fails: the directory entry is
// synced last. Saving again writes the same content.
func TestFileStoreUnsyncedDirectoryFailsTheSave(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may read every directory")
	}
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")
	store := NewFileStore(path)
	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 1}))

	// Files can be created and renamed in a directory without permission to
	// read it, but it cannot be opened to sync it.
	require.NoError(t, os.Chmod(dir, 0o300))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	require.ErrorIs(t, store.Save(ctx, &PlainState{LastBlock: 2}), os.ErrPermission)
	st, err := store.Load(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, st.LastBlock)

	require.NoError(t, os.Chmod(dir, 0o700))
	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 2}))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}
