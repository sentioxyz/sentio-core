package state

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"sentioxyz/sentio-core/common/statemirror"
)

var heldStatus = MirrorStatus{HeldUntil: 40, NeverAligned: true, DroppedInfos: []string{"p", "\tq\n"}}

func TestMirrorStatusOfAnyState(t *testing.T) {
	mirror, err := statemirror.NewFileMirror(t.TempDir())
	require.NoError(t, err)
	st := &PlainState{LastBlock: 7, Mirror: heldStatus}
	require.Equal(t, heldStatus, MirrorStatusOf(st))
	require.Equal(t, heldStatus, MirrorStatusOf(NewStateMirroredUnsynced(st, mirror)))
	require.Zero(t, MirrorStatusOf(stateWithoutHash{st}))
}

func TestCloneCopiesMirrorStatus(t *testing.T) {
	st := &PlainState{Mirror: MirrorStatus{HeldUntil: 40, NeverAligned: true, DroppedInfos: []string{"p"}}}
	clone := st.Clone()
	require.Equal(t, st.Mirror, clone.Mirror)
	clone.Mirror.DroppedInfos[0] = "q"
	require.Equal(t, []string{"p"}, st.Mirror.DroppedInfos)
}

func TestFileStoreMirrorStatus(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.yaml")
	store := NewFileStore(path)

	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 7, LastBlockHash: hashA, Mirror: heldStatus}))
	got, err := store.Load(ctx)
	require.NoError(t, err)
	require.Equal(t, heldStatus, got.Mirror)

	// The height is always there, the rest only if there is something to say.
	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 8, LastBlockHash: hashA}))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(data),
		"last_block: 8\nlast_block_hash: "+hashA+"\nmirror_held_until: 0\nprocessor_allocations: {}\n"), "%s", data)
	got, err = store.Load(ctx)
	require.NoError(t, err)
	require.Zero(t, got.Mirror)

	// A file from before the status was recorded.
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), "mirror_held_until: 0\n", "", 1)), 0o644))
	got, err = store.Load(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 8, got.LastBlock)
	require.Zero(t, got.Mirror)
}

func TestPostgresStoreMirrorStatus(t *testing.T) {
	dsn := os.Getenv("SENTIO_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set SENTIO_TEST_POSTGRES_DSN to run the PostgreSQL store integration test")
	}
	ctx := context.Background()
	key := fmt.Sprintf("mirror-status-%d", time.Now().UnixNano())
	store, err := NewPostgresStore(dsn, key)
	require.NoError(t, err)
	defer store.Close()
	load := func(store *PostgresStore) *PlainState {
		got, err := store.Load(ctx)
		require.NoError(t, err)
		return got
	}

	require.Zero(t, load(store).Mirror)
	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 7, Mirror: heldStatus}))
	require.Equal(t, heldStatus, load(store).Mirror)
	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 8}))
	require.Zero(t, load(store).Mirror)
	require.NoError(t, store.Save(ctx, &PlainState{LastBlock: 8, Mirror: heldStatus}))

	// A writer that does not know the columns replaces the row without them.
	require.NoError(t, store.db.Exec("DELETE FROM sentio_node_state WHERE state_key = ?", key).Error)
	require.NoError(t, store.db.Exec("INSERT INTO sentio_node_state (created_at, updated_at, state_key, last_block) VALUES (now(), now(), ?, 9)", key).Error)
	require.EqualValues(t, 9, load(store).LastBlock)
	require.Zero(t, load(store).Mirror)

	// A table that was created without the columns gets them, and its rows stay.
	for _, column := range []string{"mirror_held_until", "mirror_never_aligned", "mirror_dropped_infos"} {
		require.NoError(t, store.db.Exec("ALTER TABLE sentio_node_state DROP COLUMN "+column).Error)
	}
	again, err := NewPostgresStore(dsn, key)
	require.NoError(t, err)
	defer again.Close()
	require.EqualValues(t, 9, load(again).LastBlock)
	require.Zero(t, load(again).Mirror)
	require.NoError(t, again.Save(ctx, &PlainState{LastBlock: 10, Mirror: heldStatus}))
	require.Equal(t, heldStatus, load(again).Mirror)
}
