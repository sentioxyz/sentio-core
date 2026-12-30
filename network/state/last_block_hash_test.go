package state

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"sentioxyz/sentio-core/common/statemirror"
)

const (
	hashA = "0x8d5e0f1f7a5b0c9be2d4ab0c1ecb7a1f0d3e2c4b5a69788796a5b4c3d2e1f0aa"
	hashB = "0x1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f"
)

func TestLastBlockHashBelongsToItsBlock(t *testing.T) {
	ctx := context.Background()
	st := &PlainState{}
	st.SetLastBlock(7, hashA)
	require.EqualValues(t, 7, st.GetLastBlock())
	require.Equal(t, hashA, st.GetLastBlockHash())

	clone := st.Clone()
	require.Equal(t, hashA, clone.GetLastBlockHash())

	require.NoError(t, st.UpdateLastBlock(ctx, 7))
	require.Equal(t, hashA, st.GetLastBlockHash())
	require.NoError(t, st.UpdateLastBlock(ctx, 8))
	require.Empty(t, st.GetLastBlockHash(), "the hash of another block")
	require.Equal(t, hashA, clone.GetLastBlockHash())
}

// stateWithoutHash is a State of a caller that knows nothing of the hash.
type stateWithoutHash struct{ State }

func TestLastBlockHashOfAnyState(t *testing.T) {
	mirror, err := statemirror.NewFileMirror(t.TempDir())
	require.NoError(t, err)
	st := &PlainState{LastBlock: 7, LastBlockHash: hashA}
	require.Equal(t, hashA, LastBlockHash(st))
	require.Equal(t, hashA, LastBlockHash(NewStateMirroredUnsynced(st, mirror)))
	require.Empty(t, LastBlockHash(stateWithoutHash{st}))
}

func TestFileStoreLastBlockHash(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.yaml")
	store := NewFileStore(path)
	lines := func() []string {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return strings.Split(string(data), "\n")
	}

	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 7, LastBlockHash: hashA}))
	require.Equal(t, []string{"last_block: 7", "last_block_hash: " + hashA}, lines()[:2])
	got, err := store.Load(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 7, got.LastBlock)
	require.Equal(t, hashA, got.LastBlockHash)

	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 8}))
	require.Equal(t, []string{"last_block: 8", `last_block_hash: ""`}, lines()[:2])
	got, err = store.Load(ctx)
	require.NoError(t, err)
	require.Empty(t, got.LastBlockHash)
}

// fileWithoutHash returns the state file of st as a version that does not know
// last_block_hash writes it.
func fileWithoutHash(t *testing.T, st *PlainState) string {
	t.Helper()
	data, err := yaml.Marshal(st)
	require.NoError(t, err)
	before, after, ok := strings.Cut(string(data), "last_block_hash: \"\"\nmirror_held_until: 0\n")
	require.True(t, ok)
	return before + after
}

func TestFileStoreLoadsFileWithoutHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.yaml")
	empty := &PlainState{LastBlock: 9}
	filled := filledState(2, func() string { return "a" })
	filled.LastBlockHash, filled.Mirror = "", MirrorStatus{}
	for _, st := range []*PlainState{empty, filled} {
		content := fileWithoutHash(t, st)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
		got, err := NewFileStore(path).Load(context.Background())
		require.NoError(t, err, content)
		require.Equal(t, st.LastBlock, got.LastBlock)
		require.Empty(t, got.LastBlockHash)
		require.Equal(t, st.Clone(), got)
	}
}

// A file that was cut off can still be YAML, so the keys and the end of the last
// line are checked.
func TestFileStoreRefusesFirstPartOfFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.yaml")
	number := 0
	st := filledState(2, func() string { number++; return fmt.Sprintf("name-%d", number) })
	st.LastBlockHash, st.Mirror = "", MirrorStatus{}
	content := fileWithoutHash(t, st)
	lastSection := strings.Index(content, "\noperators:\n") + len("\noperators:\n")
	for end := range len(content) {
		part := content[:end]
		require.NoError(t, os.WriteFile(path, []byte(part), 0o644))
		_, err := NewFileStore(path).Load(context.Background())
		if end >= lastSection && strings.HasSuffix(part, "\n") {
			continue // the whole file of a state with fewer operators
		}
		require.Error(t, err, "%s", part)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, part, string(data), "the file changed")
	}
	require.NoError(t, os.WriteFile(path, []byte("last_block: 9\noperators: {}\n"), 0o644))
	_, err := NewFileStore(path).Load(context.Background())
	require.ErrorContains(t, err, "not complete, it has no processor_allocations: remove it")
}

// A file with last_block_hash needs the other keys as well.
func TestFileStoreRefusesFileWithoutAKey(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.yaml")
	store := NewFileStore(path)
	st := filledState(2, func() string { return "a" })
	st.LastBlockHash = hashA
	require.NoError(t, store.Save(ctx, st))
	whole, err := os.ReadFile(path)
	require.NoError(t, err)

	refused := map[string]string{"its last line": strings.TrimSuffix(string(whole), "\n")}
	for _, key := range keysOfEveryFile {
		// The key and the indented lines below it.
		lines := strings.SplitAfter(string(whole), "\n")
		start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, key+":") })
		require.GreaterOrEqual(t, start, 0, key)
		end := start + 1
		for end < len(lines) && strings.HasPrefix(lines[end], " ") {
			end++
		}
		refused["it has no "+key] = strings.Join(slices.Delete(lines, start, end), "")
	}
	require.Len(t, refused, 10)
	for reason, content := range refused {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
		_, err := store.Load(ctx)
		require.ErrorContains(t, err, "not complete, "+reason)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, content, string(data), "the file changed")
	}
}

func TestPostgresStoreLastBlockHash(t *testing.T) {
	dsn := os.Getenv("SENTIO_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set SENTIO_TEST_POSTGRES_DSN to run the PostgreSQL store integration test")
	}
	ctx := context.Background()
	key := fmt.Sprintf("last-block-hash-%d", time.Now().UnixNano())
	store, err := NewPostgresStore(dsn, key)
	require.NoError(t, err)
	defer store.Close()

	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 7, LastBlockHash: hashA}))
	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 8, LastBlockHash: hashB}))
	got, err := store.Load(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 8, got.LastBlock)
	require.Equal(t, hashB, got.LastBlockHash)

	// A writer that does not know the column replaces the row without it.
	require.NoError(t, store.db.Exec("DELETE FROM sentio_node_state WHERE state_key = ?", key).Error)
	require.NoError(t, store.db.Exec("INSERT INTO sentio_node_state (created_at, updated_at, state_key, last_block) VALUES (now(), now(), ?, 9)", key).Error)
	got, err = store.Load(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 9, got.LastBlock)
	require.Empty(t, got.LastBlockHash)

	// A table that was created without the column gets it, and its rows stay.
	require.NoError(t, store.db.Exec("ALTER TABLE sentio_node_state DROP COLUMN last_block_hash").Error)
	again, err := NewPostgresStore(dsn, key)
	require.NoError(t, err)
	defer again.Close()
	got, err = again.Load(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 9, got.LastBlock)
	require.Empty(t, got.LastBlockHash)
	require.NoError(t, again.Save(ctx, &PlainState{LastBlock: 10, LastBlockHash: hashA}))
	got, err = again.Load(ctx)
	require.NoError(t, err)
	require.Equal(t, hashA, got.LastBlockHash)
}
