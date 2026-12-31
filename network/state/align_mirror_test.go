package state

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"sentioxyz/sentio-core/common/statemirror"
)

type hashes map[statemirror.OnChainKey]map[string]string

func readHashes(t *testing.T, mirror statemirror.Mirror) hashes {
	t.Helper()
	out := hashes{}
	for _, key := range mirroredMappings {
		fields, err := mirror.GetAll(context.Background(), key)
		require.NoError(t, err)
		out[key] = fields
	}
	return out
}

// mirrorOf returns the seven hashes that stand for st.
func mirrorOf(t *testing.T, st *PlainState) hashes {
	t.Helper()
	mirror, err := statemirror.NewFileMirror(t.TempDir())
	require.NoError(t, err)
	_, err = NewStateMirrored(context.Background(), st, mirror)
	require.NoError(t, err)
	return readHashes(t, mirror)
}

func fill(t *testing.T, mirror statemirror.Mirror, content hashes) {
	t.Helper()
	for key, fields := range content {
		require.NoError(t, mirror.Upsert(context.Background(), key, func(context.Context, statemirror.OnChainKey) (map[string]string, error) {
			return fields, nil
		}))
	}
}

// sampleState has something in every mapping. Two states with different
// tags differ in every mapping, in the fields as well as in their values.
func sampleState(tag string) *PlainState {
	st := &PlainState{
		ProcessorAllocations: map[string]map[uint64]ProcessorAllocation{},
		ProcessorInfos:       map[string]ProcessorInfo{},
		IndexerInfos:         map[uint64]IndexerInfo{1: {IndexerId: 1, IndexerUrl: tag}, uint64(len(tag)) + 10: {IndexerUrl: tag}},
		HostedProcessors:     map[string]bool{},
		Databases:            map[string]DatabaseInfo{"db": {DatabaseId: "db", ProcessorId: tag}, "db_" + tag: {DatabaseId: "db_" + tag}},
		TableSchemas:         map[string]TableSchemaInfo{"db/t@1": {SchemaHash: tag}, "db/" + tag + "@1": {}},
		DatabasePermissions:  map[string]map[string]string{"0xa": {"db": tag}, "0x" + tag: {"db": "1"}},
		Operators:            map[string]map[string]bool{"0xa": {"0xb": true, tag: true}, "0x" + tag: {"0xb": true}},
	}
	for _, id := range []string{"p", "p_" + tag} {
		st.ProcessorAllocations[id] = map[uint64]ProcessorAllocation{
			1: {ProcessorId: id, IndexerId: 1}, 2: {ProcessorId: id, IndexerId: 2}, uint64(len(tag)) + 10: {ProcessorId: id, IndexerId: 3},
		}
		st.ProcessorInfos[id] = ProcessorInfo{ProcessorId: id, EntitySchema: tag}
	}
	return st
}

func newRedisMirror(t *testing.T) (*redis.Client, statemirror.Mirror) {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, statemirror.NewRedisMirror(client)
}

func TestUnsyncedStateLeavesTheMirror(t *testing.T) {
	_, mirror := newRedisMirror(t)
	old := mirrorOf(t, sampleState("old"))
	fill(t, mirror, old)

	st := NewStateMirroredUnsynced(sampleState("new"), mirror)
	require.Equal(t, "new", st.GetDatabases()["db"].ProcessorId)
	require.Equal(t, old, readHashes(t, mirror))

	st.SetInner(sampleState("newer"))
	require.Equal(t, "newer", st.GetDatabases()["db"].ProcessorId)
	require.Equal(t, "newer", st.Inner().Databases["db"].ProcessorId)
	require.Equal(t, old, readHashes(t, mirror))
}

func TestAlignMirrorMakesTheMirrorEqualToTheState(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"redis", "file"} {
		t.Run(kind, func(t *testing.T) {
			_, mirror := newRedisMirror(t)
			if kind == "file" {
				var err error
				mirror, err = statemirror.NewFileMirror(t.TempDir())
				require.NoError(t, err)
			}
			contents := map[string]hashes{
				"an empty mirror":   {},
				"another state":     mirrorOf(t, sampleState("old")),
				"only some hashes":  {statemirror.MappingOperators: {"0xz": `["0xb"]`}},
				"values nobody can": {statemirror.MappingDatabases: {"db": "not json", "": ""}},
				"the state":         mirrorOf(t, sampleState("new")),
			}
			for name, content := range contents {
				for _, key := range mirroredMappings {
					fill(t, mirror, hashes{key: content[key]})
				}
				st := NewStateMirroredUnsynced(sampleState("new"), mirror)
				change, err := st.AlignMirror(ctx, statemirror.IfChanged, nil)
				require.NoError(t, err, name)
				require.Equal(t, mirrorOf(t, sampleState("new")), readHashes(t, mirror), name)
				if name == "the state" {
					require.Zero(t, change)
				} else {
					require.NotZero(t, change.Written, name)
				}

				// Repeated, because the order of a map changes from read to read.
				for range 20 {
					change, err = st.AlignMirror(ctx, statemirror.IfChanged, nil)
					require.NoError(t, err)
					require.Zero(t, change)
				}
			}

			// An empty state empties the mirror.
			st := NewStateMirroredUnsynced(&PlainState{}, mirror)
			change, err := st.AlignMirror(ctx, statemirror.IfChanged, nil)
			require.NoError(t, err)
			require.Equal(t, MirrorChange{Deleted: 14}, change)
			for key, fields := range readHashes(t, mirror) {
				require.Empty(t, fields, key)
			}
		})
	}
}

// The infos of processors come from other indexers and not from the chain.
func TestAlignMirrorProcessorInfos(t *testing.T) {
	ctx := context.Background()
	info := func(id, schema string) ProcessorInfo { return ProcessorInfo{ProcessorId: id, EntitySchema: schema} }
	allocated := func(ids ...string) map[string]map[uint64]ProcessorAllocation {
		out := map[string]map[uint64]ProcessorAllocation{}
		for _, id := range ids {
			out[id] = map[uint64]ProcessorAllocation{1: {ProcessorId: id, IndexerId: 1}}
		}
		return out
	}
	dropped := func(ids ...string) MirrorStatus { return MirrorStatus{DroppedInfos: ids} }
	for _, tc := range []struct {
		name        string
		allocations map[string]map[uint64]ProcessorAllocation
		infos       map[string]ProcessorInfo
		status      MirrorStatus
		want        map[string]string
	}{
		{"the state has it", allocated("p"), map[string]ProcessorInfo{"p": info("p", "new")}, MirrorStatus{}, map[string]string{"p": "new"}},
		{"only the mirror has it", allocated("p"), nil, MirrorStatus{}, map[string]string{"p": "old"}},
		{"no longer allocated", nil, nil, MirrorStatus{}, map[string]string{}},
		{"no indexer left", map[string]map[uint64]ProcessorAllocation{"p": {}}, nil, MirrorStatus{}, map[string]string{}},
		{"dropped and allocated again", allocated("p"), nil, dropped("p"), map[string]string{}},
		{"another one dropped", allocated("p"), nil, dropped("q"), map[string]string{"p": "old"}},
		{"dropped and resolved again", allocated("p"), map[string]ProcessorInfo{"p": info("p", "new")}, dropped("p"), map[string]string{"p": "new"}},
		// A state that was built from nothing has gone through what happened
		// to the processor long before the mirror got the info.
		{"dropped while the state was built", allocated("p"), nil, MirrorStatus{NeverAligned: true, DroppedInfos: []string{"p"}}, map[string]string{"p": "old"}},
		{"not allocated in the end", nil, nil, MirrorStatus{NeverAligned: true, DroppedInfos: []string{"p"}}, map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, mirror := newRedisMirror(t)
			fill(t, mirror, mirrorOf(t, &PlainState{ProcessorInfos: map[string]ProcessorInfo{"p": info("p", "old")}}))
			st := NewStateMirroredUnsynced(&PlainState{ProcessorAllocations: tc.allocations, ProcessorInfos: tc.infos, Mirror: tc.status}, mirror)
			_, err := st.AlignMirror(ctx, statemirror.IfChanged, nil)
			require.NoError(t, err)
			want := map[string]ProcessorInfo{}
			for id, schema := range tc.want {
				want[id] = info(id, schema)
			}
			require.Equal(t, mirrorOf(t, &PlainState{ProcessorInfos: want})[statemirror.MappingProcessorInfos],
				readHashes(t, mirror)[statemirror.MappingProcessorInfos])
		})
	}
}

// failingCommit makes the client report an error for each transaction, with
// or without running it.
type failingCommit struct {
	err  error
	runs bool
}

func (h *failingCommit) DialHook(next redis.DialHook) redis.DialHook          { return next }
func (h *failingCommit) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (h *failingCommit) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if cmds[0].Name() != "multi" || h.err == nil {
			return next(ctx, cmds)
		}
		if h.runs {
			if err := next(ctx, cmds); err != nil {
				return err
			}
		}
		return h.err
	}
}

func TestAlignMirrorFailsAsAWhole(t *testing.T) {
	ctx := context.Background()
	old, new := mirrorOf(t, sampleState("old")), mirrorOf(t, sampleState("new"))
	for _, runs := range []bool{false, true} {
		t.Run(fmt.Sprintf("the server ran it: %t", runs), func(t *testing.T) {
			client, mirror := newRedisMirror(t)
			fill(t, mirror, old)
			hook := &failingCommit{err: errors.New("connection lost"), runs: runs}
			client.AddHook(hook)
			st := NewStateMirroredUnsynced(sampleState("new"), mirror)
			_, err := st.AlignMirror(ctx, statemirror.IfChanged, nil)
			require.ErrorIs(t, err, hook.err)
			if runs {
				require.Equal(t, new, readHashes(t, mirror))
			} else {
				require.Equal(t, old, readHashes(t, mirror))
			}

			hook.err = nil
			_, err = st.AlignMirror(ctx, statemirror.IfChanged, nil)
			require.NoError(t, err)
			require.Equal(t, new, readHashes(t, mirror))
		})
	}
}

// Readers do not take the lock of whoever replaces the state.
func TestSetInnerWhileOthersRead(t *testing.T) {
	_, mirror := newRedisMirror(t)
	st := NewStateMirroredUnsynced(sampleState("0"), mirror)
	var readers sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				for range st.GetProcessorInfos() {
				}
				_, _ = st.GetDatabase("db")
			}
		})
	}
	for i := range 200 {
		next := st.Inner().Clone()
		require.NoError(t, next.UpsertProcessorInfo(context.Background(), ProcessorInfo{ProcessorId: fmt.Sprint(i)}))
		st.SetInner(next)
	}
	close(stop)
	readers.Wait()
	require.Len(t, st.GetProcessorInfos(), 202)
}

// The caller can look at something else right before the mirror is written,
// and leave it as it is.
func TestAlignMirrorIsConfirmed(t *testing.T) {
	ctx := context.Background()
	old, next := sampleState("old"), sampleState("next")
	refused := errors.New("not now")
	for _, mode := range []statemirror.UpdateMode{statemirror.IfChanged, statemirror.Always} {
		client, mirror := newRedisMirror(t)
		fill(t, mirror, mirrorOf(t, old))
		st := NewStateMirroredUnsynced(next, mirror)

		_, err := st.AlignMirror(ctx, mode, func(context.Context) error { return refused })
		require.ErrorIs(t, err, refused)
		require.Equal(t, mirrorOf(t, old), readHashes(t, mirror))

		// The mirror was read before, so a change of it now starts it again.
		calls := 0
		_, err = st.AlignMirror(ctx, mode, func(ctx context.Context) error {
			if calls++; calls == 1 {
				return client.HSet(ctx, "statemirror:v1:"+string(statemirror.MappingOperators), "0xc", "{}").Err()
			}
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, 2, calls)
		require.Equal(t, mirrorOf(t, next), readHashes(t, mirror))

		// Nothing to write.
		_, err = st.AlignMirror(ctx, mode, func(context.Context) error { return refused })
		if mode == statemirror.IfChanged {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, refused)
		}
	}
}
