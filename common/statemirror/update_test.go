package statemirror

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// commitHook lets a test act on every transaction of a client and counts the
// commands that change something.
type commitHook struct {
	transactions int
	writes       int // outside of a transaction
	around       func(cmds []redis.Cmder, next func() error) error
}

func (h *commitHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *commitHook) count(cmds ...redis.Cmder) {
	for _, cmd := range cmds {
		if name := cmd.Name(); name == "hset" || name == "hdel" {
			h.writes++
		}
	}
}

func (h *commitHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.count(cmd)
		return next(ctx, cmd)
	}
}

func (h *commitHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if cmds[0].Name() != "multi" {
			h.count(cmds...)
			return next(ctx, cmds)
		}
		h.transactions++
		if h.around != nil {
			return h.around(cmds, func() error { return next(ctx, cmds) })
		}
		return next(ctx, cmds)
	}
}

type mirrorContent map[OnChainKey]map[string]string

// replaceWith is a plan that turns whatever the mappings hold into want.
func replaceWith(want mirrorContent) PlanFunc {
	return func(_ context.Context, current map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		diffs := map[OnChainKey]*StateDiff{}
		for key, now := range current {
			diff := &StateDiff{Added: map[string]string{}}
			for field, value := range want[key] {
				if have, ok := now[field]; !ok || have != value {
					diff.Added[field] = value
				}
			}
			for field := range now {
				if _, ok := want[key][field]; !ok {
					diff.Deleted = append(diff.Deleted, field)
				}
			}
			diffs[key] = diff
		}
		return diffs, nil
	}
}

func requireContent(t *testing.T, m Mirror, want mirrorContent) {
	t.Helper()
	for key, fields := range want {
		got, err := m.GetAll(context.Background(), key)
		require.NoError(t, err)
		require.Equal(t, fields, got, key)
	}
}

var (
	updateKeys = []OnChainKey{MappingDatabases, MappingOperators, MappingIndexerInfos}
	before     = mirrorContent{
		MappingDatabases:    {"db_1": "1", "db_2": "2"},
		MappingOperators:    {"0xa": "x"},
		MappingIndexerInfos: {},
	}
	after = mirrorContent{
		MappingDatabases:    {"db_1": "1", "db_3": "3"},
		MappingOperators:    {},
		MappingIndexerInfos: {"7": "i"},
	}
)

func newUpdateFixture(t *testing.T) (*miniredis.Miniredis, *redis.Client, *commitHook, Mirror) {
	t.Helper()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	hook := &commitHook{}
	client.AddHook(hook)
	m := NewRedisMirror(client)
	require.NoError(t, Update(context.Background(), m, updateKeys, replaceWith(before)))
	requireContent(t, m, before)
	hook.transactions = 0
	return server, client, hook, m
}

func TestUpdateCommitsTheDifferencesInOneTransaction(t *testing.T) {
	ctx := context.Background()
	_, _, hook, m := newUpdateFixture(t)
	var commands [][]any
	hook.around = func(cmds []redis.Cmder, next func() error) error {
		for _, cmd := range cmds[1 : len(cmds)-1] {
			commands = append(commands, cmd.Args())
		}
		return next()
	}

	require.NoError(t, Update(ctx, m, updateKeys, replaceWith(after)))
	requireContent(t, m, after)
	require.Equal(t, 1, hook.transactions)
	require.Zero(t, hook.writes)
	require.ElementsMatch(t, [][]any{
		{"hdel", "statemirror:v1:Databases", "db_2"},
		{"hset", "statemirror:v1:Databases", "db_3", "3"},
		{"hdel", "statemirror:v1:Operators", "0xa"},
		{"hset", "statemirror:v1:IndexerInfos", "7", "i"},
	}, commands, "what is the same already is not written again")

	hook.transactions = 0
	require.NoError(t, Update(ctx, m, updateKeys, replaceWith(after)))
	require.Zero(t, hook.transactions, "no difference, no transaction")
}

func TestUpdateChangesAllMappingsOrNone(t *testing.T) {
	ctx := context.Background()
	unreachable := errors.New("connection lost")

	t.Run("the plan fails", func(t *testing.T) {
		_, _, hook, m := newUpdateFixture(t)
		require.ErrorIs(t, Update(ctx, m, updateKeys, func(context.Context, map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
			return nil, unreachable
		}), unreachable)
		require.Zero(t, hook.transactions)
		requireContent(t, m, before)
	})
	t.Run("the plan changes a mapping it was not given", func(t *testing.T) {
		_, _, _, m := newUpdateFixture(t)
		require.ErrorContains(t, Update(ctx, m, updateKeys, func(context.Context, map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
			return map[OnChainKey]*StateDiff{MappingTableSchemas: {Added: map[string]string{"a": "b"}}}, nil
		}), "TableSchemas")
		requireContent(t, m, before)
	})
	t.Run("the transaction is not sent", func(t *testing.T) {
		_, _, hook, m := newUpdateFixture(t)
		hook.around = func([]redis.Cmder, func() error) error { return unreachable }
		require.ErrorIs(t, Update(ctx, m, updateKeys, replaceWith(after)), unreachable)
		requireContent(t, m, before)
	})
	t.Run("the reply is lost", func(t *testing.T) {
		_, _, hook, m := newUpdateFixture(t)
		hook.around = func(_ []redis.Cmder, next func() error) error {
			require.NoError(t, next())
			return unreachable
		}
		require.ErrorIs(t, Update(ctx, m, updateKeys, replaceWith(after)), unreachable)
		requireContent(t, m, after)
		hook.transactions = 0
		require.NoError(t, Update(ctx, m, updateKeys, replaceWith(after)))
		require.Zero(t, hook.transactions)
	})
	t.Run("a mapping is not a hash", func(t *testing.T) {
		server, client, _, m := newUpdateFixture(t)
		server.Del("statemirror:v1:Operators")
		require.NoError(t, client.Set(ctx, "statemirror:v1:Operators", "text", 0).Err())
		require.ErrorContains(t, Update(ctx, m, updateKeys, replaceWith(after)), "read Operators: WRONGTYPE")
		databases, err := m.GetAll(ctx, MappingDatabases)
		require.NoError(t, err)
		require.Equal(t, before[MappingDatabases], databases)

		server.Del("statemirror:v1:Operators")
		require.NoError(t, Update(ctx, m, updateKeys, replaceWith(after)))
		requireContent(t, m, after)
	})
	// The server runs the other commands of a transaction all the same.
	t.Run("one command of the transaction fails", func(t *testing.T) {
		for position := 1; position <= 4; position++ {
			_, _, hook, m := newUpdateFixture(t)
			refused := errors.New("OOM command not allowed")
			hook.around = func(cmds []redis.Cmder, next func() error) error {
				err := next()
				cmds[position].SetErr(refused)
				return err
			}
			require.ErrorIs(t, Update(ctx, m, updateKeys, replaceWith(after)), refused, "command %d", position)
		}
	})
}

func TestUpdateStartsAgainWhenAMappingChanges(t *testing.T) {
	ctx := context.Background()
	server, _, hook, m := newUpdateFixture(t)
	other := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer other.Close()

	plans := 0
	require.NoError(t, Update(ctx, m, updateKeys, func(ctx context.Context, current map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		if plans++; plans == 1 {
			require.NoError(t, other.HSet(ctx, "statemirror:v1:Operators", "0xb", "y").Err())
		}
		return replaceWith(after)(ctx, current)
	}))
	require.Equal(t, 2, plans)
	require.Equal(t, 2, hook.transactions)
	requireContent(t, m, after)

	// It does not go on forever.
	err := Update(ctx, m, updateKeys, func(ctx context.Context, current map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		plans++
		require.NoError(t, other.HIncrBy(ctx, "statemirror:v1:Operators", "0xb", 1).Err())
		return replaceWith(before)(ctx, current)
	})
	require.ErrorIs(t, err, redis.TxFailedErr)
	require.Less(t, plans, 10)
}

func TestUpdateReportsAnUnreachableServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	client := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1})
	defer client.Close()
	require.Error(t, Update(context.Background(), NewRedisMirror(client), updateKeys, replaceWith(after)))
}

// A mirror without Update of its own is changed one mapping after another.
func TestUpdateOfAMirrorWithoutTransactions(t *testing.T) {
	ctx := context.Background()
	m, err := NewFileMirror(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, Update(ctx, m, updateKeys, replaceWith(before)))
	requireContent(t, m, before)
	require.NoError(t, Update(ctx, m, updateKeys, replaceWith(after)))
	requireContent(t, m, after)

	require.ErrorContains(t, Update(ctx, m, updateKeys, func(context.Context, map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		return map[OnChainKey]*StateDiff{MappingTableSchemas: {Added: map[string]string{"a": "b"}}}, nil
	}), "TableSchemas")
	requireContent(t, m, after)
}
