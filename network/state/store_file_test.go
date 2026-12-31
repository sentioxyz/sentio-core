package state

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const sizedStateAccounts = 2000

// sizedState is a state at block whose file is large enough that writing it
// takes a while. Every permission in it has the block as its value.
func sizedState(block uint64) *PlainState {
	st := &PlainState{LastBlock: block, DatabasePermissions: map[string]map[string]string{}}
	for i := range sizedStateAccounts {
		st.DatabasePermissions[fmt.Sprintf("0x%040d", i)] = map[string]string{"db": fmt.Sprint(block)}
	}
	return st
}

func requireSizedState(t *testing.T, block uint64, st *PlainState) {
	t.Helper()
	require.Equal(t, block, st.LastBlock)
	require.Len(t, st.DatabasePermissions, sizedStateAccounts)
	for account, perms := range st.DatabasePermissions {
		require.Equal(t, fmt.Sprint(block), perms["db"], account)
	}
}

func fileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// Whoever reads the file while it is saved, which includes a process that
// starts after the writer was killed, finds one saved state or the next.
func TestFileStoreSaveIsSeenWhole(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.yaml")
	store := NewFileStore(path)
	require.NoError(t, store.Save(ctx, sizedState(1)))

	saved := make(chan error, 1)
	go func() {
		for block := uint64(2); block <= 40; block++ {
			if err := store.Save(ctx, sizedState(block)); err != nil {
				saved <- err
				return
			}
		}
		saved <- nil
	}()
	for done := false; !done; {
		select {
		case err := <-saved:
			require.NoError(t, err)
			done = true
		default:
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		var got PlainState
		require.NoError(t, yaml.Unmarshal(data, &got))
		require.NotZero(t, got.LastBlock, "read %d bytes", len(data))
		requireSizedState(t, got.LastBlock, &got)
	}
}

func TestFileStoreLoadClearsAnInterruptedSave(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := NewFileStore(filepath.Join(dir, "state.yaml"))
	require.NoError(t, store.Save(ctx, sizedState(1)))
	leave := func(name string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("last_block: 2\nprocessor_alloc"), 0o600))
	}
	leave(".state.yaml.tmp-123")
	leave(".state.yaml.tmp-4567")
	leave(".fresh.yaml.tmp-89")

	got, err := store.Load(ctx)
	require.NoError(t, err)
	requireSizedState(t, 1, got)
	require.Equal(t, []string{".fresh.yaml.tmp-89", "state.yaml"}, fileNames(t, dir), "only the files of this store are cleared")

	// The first save of all was interrupted: there is no state yet.
	got, err = NewFileStore(filepath.Join(dir, "fresh.yaml")).Load(ctx)
	require.NoError(t, err)
	require.Zero(t, got.LastBlock)
	require.Equal(t, []string{"state.yaml"}, fileNames(t, dir))
}

func TestFileStoreFailedReplaceLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.yaml")
	require.NoError(t, os.MkdirAll(filepath.Join(path, "in-the-way"), 0o755))
	require.Error(t, NewFileStore(path).Save(context.Background(), sizedState(1)))
	require.Equal(t, []string{"state.yaml"}, fileNames(t, dir))
}

func TestFileStoreKeepsPermissionsAndLinks(t *testing.T) {
	ctx := context.Background()
	mode := func(path string) fs.FileMode {
		info, err := os.Lstat(path)
		require.NoError(t, err)
		return info.Mode()
	}

	path := filepath.Join(t.TempDir(), "state.yaml")
	store := NewFileStore(path)
	for block := uint64(1); block <= 2; block++ {
		require.NoError(t, store.Save(ctx, sizedState(block)))
		require.Equal(t, fs.FileMode(0o644), mode(path))
	}
	require.NoError(t, os.Chmod(path, 0o600))
	require.NoError(t, store.Save(ctx, sizedState(3)))
	require.Equal(t, fs.FileMode(0o600), mode(path), "an existing file keeps its permissions")

	// A link is followed and not replaced, whether or not its file exists.
	next := filepath.Join(filepath.Dir(path), "next.yaml")
	for target, file := range map[string]string{path: path, "next.yaml": next} {
		link := filepath.Join(filepath.Dir(path), "link-to-"+filepath.Base(target))
		require.NoError(t, os.Symlink(target, link))
		require.NoError(t, NewFileStore(link).Save(ctx, sizedState(4)))
		require.NotZero(t, mode(link)&fs.ModeSymlink)
		got, err := NewFileStore(file).Load(ctx)
		require.NoError(t, err)
		requireSizedState(t, 4, got)
	}
}

func TestFileStoreLoadFillsEveryMap(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.yaml")
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(keysOfEveryFile, ":\n")+":\n"), 0o644))
	got, err := NewFileStore(path).Load(ctx)
	require.NoError(t, err)
	require.Equal(t, (&PlainState{}).Clone(), got)
	require.NoError(t, got.UpsertHostedProcessor(ctx, "p"))
	require.NoError(t, got.AddOperator(ctx, "0xa", "0xb"))
}
