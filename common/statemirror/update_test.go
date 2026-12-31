package statemirror

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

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
	require.NoError(t, Update(context.Background(), m, IfChanged, updateKeys, replaceWith(before)))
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

	require.NoError(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)))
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
	require.NoError(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)))
	require.Zero(t, hook.transactions, "no difference, no transaction")
}

func TestUpdateChangesAllMappingsOrNone(t *testing.T) {
	ctx := context.Background()
	unreachable := errors.New("connection lost")

	t.Run("the plan fails", func(t *testing.T) {
		_, _, hook, m := newUpdateFixture(t)
		require.ErrorIs(t, Update(ctx, m, IfChanged, updateKeys, func(context.Context, map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
			return nil, unreachable
		}), unreachable)
		require.Zero(t, hook.transactions)
		requireContent(t, m, before)
	})
	t.Run("the plan changes a mapping it was not given", func(t *testing.T) {
		_, _, _, m := newUpdateFixture(t)
		require.ErrorContains(t, Update(ctx, m, IfChanged, updateKeys, func(context.Context, map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
			return map[OnChainKey]*StateDiff{MappingTableSchemas: {Added: map[string]string{"a": "b"}}}, nil
		}), "TableSchemas")
		requireContent(t, m, before)
	})
	t.Run("the transaction is not sent", func(t *testing.T) {
		_, _, hook, m := newUpdateFixture(t)
		hook.around = func([]redis.Cmder, func() error) error { return unreachable }
		require.ErrorIs(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)), unreachable)
		requireContent(t, m, before)
	})
	t.Run("the reply is lost", func(t *testing.T) {
		_, _, hook, m := newUpdateFixture(t)
		hook.around = func(_ []redis.Cmder, next func() error) error {
			require.NoError(t, next())
			return unreachable
		}
		require.ErrorIs(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)), unreachable)
		requireContent(t, m, after)
		hook.transactions = 0
		require.NoError(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)))
		require.Zero(t, hook.transactions)
	})
	t.Run("a mapping is not a hash", func(t *testing.T) {
		server, client, _, m := newUpdateFixture(t)
		server.Del("statemirror:v1:Operators")
		require.NoError(t, client.Set(ctx, "statemirror:v1:Operators", "text", 0).Err())
		require.ErrorContains(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)), "read Operators: WRONGTYPE")
		databases, err := m.GetAll(ctx, MappingDatabases)
		require.NoError(t, err)
		require.Equal(t, before[MappingDatabases], databases)

		server.Del("statemirror:v1:Operators")
		require.NoError(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)))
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
			require.ErrorIs(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)), refused, "command %d", position)
		}
	})
}

func TestUpdateStartsAgainWhenAMappingChanges(t *testing.T) {
	ctx := context.Background()
	server, _, hook, m := newUpdateFixture(t)
	other := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer other.Close()

	plans := 0
	require.NoError(t, Update(ctx, m, IfChanged, updateKeys, func(ctx context.Context, current map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		if plans++; plans == 1 {
			require.NoError(t, other.HSet(ctx, "statemirror:v1:Operators", "0xb", "y").Err())
		}
		return replaceWith(after)(ctx, current)
	}))
	require.Equal(t, 2, plans)
	require.Equal(t, 2, hook.transactions)
	requireContent(t, m, after)

	// It does not go on forever.
	err := Update(ctx, m, IfChanged, updateKeys, func(ctx context.Context, current map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		plans++
		require.NoError(t, other.HIncrBy(ctx, "statemirror:v1:Operators", "0xb", 1).Err())
		return replaceWith(before)(ctx, current)
	})
	require.ErrorIs(t, err, redis.TxFailedErr)
	require.Less(t, plans, 10)
}

// lateConn keeps the first transaction it is given and says that it was sent.
type lateConn struct {
	net.Conn
	transaction chan []byte
	kept        bool
}

func (c *lateConn) Write(p []byte) (int, error) {
	if !c.kept && bytes.Contains(bytes.ToLower(p), []byte("exec")) {
		c.kept = true
		c.transaction <- bytes.Clone(p)
		return len(p), nil
	}
	return c.Conn.Write(p)
}

// Close leaves the connection to the server open, as a network does that has
// not delivered everything yet.
func (c *lateConn) Close() error {
	if c.kept {
		return nil
	}
	return c.Conn.Close()
}

// startLate begins an Update whose transaction does not arrive, and returns
// a client that goes on and a function that lets the transaction arrive. That
// function returns whether the server ran it.
func startLate(t *testing.T, addr string, want mirrorContent) (Mirror, func() bool) {
	t.Helper()
	var late *lateConn
	client := redis.NewClient(&redis.Options{
		Addr: addr, ReadTimeout: 200 * time.Millisecond, MaxRetries: -1,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil || late != nil {
				return conn, err
			}
			late = &lateConn{Conn: conn, transaction: make(chan []byte, 1)}
			return late, nil
		},
	})
	t.Cleanup(func() { _ = client.Close() })
	m := NewRedisMirror(client)
	require.ErrorContains(t, Update(context.Background(), m, IfChanged, updateKeys, replaceWith(want)), "timeout")
	return m, func() bool {
		t.Helper()
		defer late.Conn.Close()
		require.NoError(t, late.Conn.SetDeadline(time.Now().Add(5*time.Second)))
		_, err := late.Conn.Write(<-late.transaction)
		require.NoError(t, err)
		for answers := bufio.NewReader(late.Conn); ; {
			line, err := answers.ReadString('\n')
			require.NoError(t, err)
			// The answers of the commands, or nothing in one of two notations.
			if line[0] == '*' || line[0] == '_' {
				return line != "*-1\r\n" && line != "_\r\n"
			}
		}
	}
}

// The answer to a transaction does not come, the update is repeated and
// followed by another one, and only then the first transaction arrives.
func TestUpdateThatArrivesLate(t *testing.T) {
	ctx := context.Background()
	server, _, _, m := newUpdateFixture(t)
	slow, arrive := startLate(t, server.Addr(), after)
	requireContent(t, m, before)
	require.NoError(t, Update(ctx, slow, IfChanged, updateKeys, replaceWith(after)))
	requireContent(t, m, after)
	next := mirrorContent{MappingDatabases: {"db_4": "4"}, MappingOperators: {}, MappingIndexerInfos: {"7": "j"}}
	require.NoError(t, Update(ctx, slow, IfChanged, updateKeys, replaceWith(next)))
	requireContent(t, m, next)
	require.False(t, arrive(), "the server ran the late transaction")
	requireContent(t, m, next)
}

// The next client wants what the mappings hold already. Only an Update that
// writes all the same keeps the late transaction from taking effect.
func TestUpdateAlways(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []UpdateMode{IfChanged, Always} {
		server, _, hook, m := newUpdateFixture(t)
		_, arrive := startLate(t, server.Addr(), after)
		require.NoError(t, Update(ctx, m, mode, updateKeys, replaceWith(before)))
		requireContent(t, m, before)
		require.Equal(t, int(mode), hook.transactions)
		require.Equal(t, mode == IfChanged, arrive())
		if mode == Always {
			requireContent(t, m, before)
		}
	}
}

// To delete what is not there is no write, and does not count as one.
func TestUpdateDeletesNothing(t *testing.T) {
	ctx := context.Background()
	absent := func(context.Context, map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		return map[OnChainKey]*StateDiff{
			MappingOperators:    {Deleted: []string{"absent"}},
			MappingIndexerInfos: {Deleted: []string{"absent"}},
			MappingDatabases:    nil,
		}, nil
	}
	for _, mode := range []UpdateMode{IfChanged, Always} {
		server, _, hook, m := newUpdateFixture(t)
		_, arrive := startLate(t, server.Addr(), after)
		require.NoError(t, Update(ctx, m, mode, updateKeys, absent))
		requireContent(t, m, before)
		require.Equal(t, int(mode), hook.transactions)
		require.Equal(t, mode == IfChanged, arrive())
	}

	// What is there is deleted all the same.
	_, _, _, m := newUpdateFixture(t)
	require.NoError(t, Update(ctx, m, IfChanged, updateKeys, func(context.Context, map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		return map[OnChainKey]*StateDiff{MappingDatabases: {Deleted: []string{"absent", "db_1"}}}, nil
	}))
	requireContent(t, m, mirrorContent{MappingDatabases: {"db_2": "2"}, MappingOperators: before[MappingOperators]})
}

func TestUpdateAlwaysLeavesNoTrace(t *testing.T) {
	ctx := context.Background()
	server, client, hook, m := newUpdateFixture(t)
	var commands [][]any
	hook.around = func(cmds []redis.Cmder, next func() error) error {
		for _, cmd := range cmds[1 : len(cmds)-1] {
			commands = append(commands, cmd.Args())
		}
		return next()
	}
	key := "statemirror:v1:IndexerInfos"
	keys := []OnChainKey{MappingIndexerInfos, MappingDatabases}

	// A hash that does not exist.
	require.False(t, server.Exists(key))
	require.NoError(t, Update(ctx, m, Always, keys, replaceWith(before)))
	require.Equal(t, [][]any{{"hset", key, "update", ""}, {"hdel", key, "update"}}, commands)
	require.False(t, server.Exists(key))

	// A hash that has a field of that name.
	require.NoError(t, client.HSet(ctx, key, "update", "x").Err())
	want := mirrorContent{MappingIndexerInfos: {"update": "x"}, MappingDatabases: before[MappingDatabases]}
	commands = nil
	require.NoError(t, Update(ctx, m, Always, keys, replaceWith(want)))
	require.Len(t, commands, 2)
	requireContent(t, m, want)

	// A change is enough.
	commands = nil
	want[MappingIndexerInfos] = map[string]string{"7": "i"}
	require.NoError(t, Update(ctx, m, Always, keys, replaceWith(want)))
	require.Equal(t, [][]any{{"hdel", key, "update"}, {"hset", key, "7", "i"}}, commands)

	// A mirror without transactions has nothing to write.
	files, err := NewFileMirror(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, Update(ctx, files, Always, updateKeys, replaceWith(before)))
	require.NoError(t, Update(ctx, files, Always, updateKeys, replaceWith(before)))
	requireContent(t, files, before)
}

func TestUpdateReportsAnUnreachableServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	client := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1})
	defer client.Close()
	require.Error(t, Update(context.Background(), NewRedisMirror(client), IfChanged, updateKeys, replaceWith(after)))
}

// A mirror without Update of its own is changed one mapping after another.
func TestUpdateOfAMirrorWithoutTransactions(t *testing.T) {
	ctx := context.Background()
	m, err := NewFileMirror(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(before)))
	requireContent(t, m, before)
	require.NoError(t, Update(ctx, m, IfChanged, updateKeys, replaceWith(after)))
	requireContent(t, m, after)

	require.ErrorContains(t, Update(ctx, m, IfChanged, updateKeys, func(context.Context, map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
		return map[OnChainKey]*StateDiff{MappingTableSchemas: {Added: map[string]string{"a": "b"}}}, nil
	}), "TableSchemas")
	requireContent(t, m, after)
}
