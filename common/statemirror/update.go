package statemirror

import (
	"context"
	"fmt"

	"github.com/go-faster/errors"
	"github.com/redis/go-redis/v9"
)

// PlanFunc decides what to change in several mappings. It is given all the
// fields each of them holds, and returns the change of each mapping that
// needs one. It must not have side effects: it is called again when a
// mapping has changed in the meantime.
type PlanFunc func(ctx context.Context, current map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error)

// UpdateMode says what an Update does whose plan has no changes.
type UpdateMode int

const (
	// IfChanged writes nothing then.
	IfChanged UpdateMode = iota
	// Always writes all the same, and what the mappings hold stays as it is.
	// When it returns, nothing that an Update of the same mappings sent before
	// can take effect any more, not even what a process sent that is gone.
	//
	// It does not stop an Update that is still running: that one finds that
	// the mappings have changed, starts again and commits. Whoever counts on
	// Always lets only one Update of the same mappings run at a time.
	Always
)

// Updater is implemented by a Mirror that can change several mappings in one
// step. It is not part of Mirror: call Update, which works with any Mirror.
type Updater interface {
	// Update commits the changes planF returns for the given mappings all
	// together, or returns an error. After an error the mirror may hold the
	// changes all the same, because the answer of the store can be lost; the
	// next Update starts from what it holds then.
	Update(ctx context.Context, mode UpdateMode, keys []OnChainKey, planF PlanFunc) error
}

// Update reads the given mappings and applies the changes planF returns. A
// mirror that implements Updater commits the changes of all mappings in one
// step, any other mirror applies them mapping by mapping, in the order of
// keys. Such a mirror has changed when a call returns, and nothing is under
// way that the mode Always would have to stop.
//
// In Redis the step is a transaction: the hashes of all keys have to be on one
// server, and with Redis Cluster in one slot.
func Update(ctx context.Context, mirror Mirror, mode UpdateMode, keys []OnChainKey, planF PlanFunc) error {
	if updater, ok := mirror.(Updater); ok {
		return updater.Update(ctx, mode, keys, planF)
	}
	current := make(map[OnChainKey]map[string]string, len(keys))
	for _, key := range keys {
		fields, err := mirror.GetAll(ctx, key)
		if err != nil {
			return errors.Wrapf(err, "read %s", key)
		}
		current[key] = fields
	}
	diffs, err := plan(ctx, planF, current)
	if err != nil {
		return err
	}
	for _, key := range keys {
		diff, ok := diffs[key]
		if !ok {
			continue
		}
		if err := mirror.Apply(ctx, key, func(context.Context, OnChainKey) (*StateDiff, error) { return diff, nil }); err != nil {
			return errors.Wrapf(err, "change %s", key)
		}
	}
	return nil
}

// plan returns the changes that planF makes, without the empty ones. Deleting
// a field that the mapping does not hold is no change. Redis does not take it
// for a write either, so the mode Always could not count on it.
func plan(ctx context.Context, planF PlanFunc, current map[OnChainKey]map[string]string) (map[OnChainKey]*StateDiff, error) {
	planned, err := planF(ctx, current)
	if err != nil {
		return nil, err
	}
	diffs := make(map[OnChainKey]*StateDiff, len(planned))
	for key, diff := range planned {
		fields, ok := current[key]
		if !ok {
			return nil, fmt.Errorf("the plan changes %s, which was not read", key)
		}
		if diff == nil {
			continue
		}
		var deleted []string
		for _, field := range diff.Deleted {
			if _, ok := fields[field]; ok {
				deleted = append(deleted, field)
			}
		}
		if len(diff.Added)+len(deleted) > 0 {
			diffs[key] = &StateDiff{Added: diff.Added, Deleted: deleted}
		}
	}
	return diffs, nil
}

// updateAttempts is how often Update starts again from what the hashes hold
// before it reports that something else keeps changing them.
const updateAttempts = 4

// Update commits the changes in one MULTI/EXEC transaction. Whoever reads
// several mappings in one transaction finds all of the changes or none.
//
// All the hashes are watched from before they are read, on the connection
// that then sends the transaction, and the server does not run it if anything
// wrote to one of them in between. So it changes just what the plan was made
// from. This also settles a transaction whose answer did not come in time. It
// can still be under way when Update is called again, by the same process or
// by the next one, and once anything has written to one of the hashes, it
// does nothing when it arrives. It takes the WATCH before the read, and of
// every hash that is read.
//
// An Update that finds nothing to change does not write, so a transaction
// from before can still take effect after it. The mode Always is for that: it
// adds a field and deletes it again in one transaction. No reader sees the
// field, and a hash that did not exist still does not.
//
// A server that has no memory left or is read-only refuses a transaction as a
// whole, and a key that is not a hash already fails to be read. None of these
// leaves a part of the changes. The answer of each command is checked all the
// same, as the last safeguard.
func (r *redisMirror) Update(ctx context.Context, mode UpdateMode, keys []OnChainKey, planF PlanFunc) error {
	watched := make([]string, len(keys))
	for i, key := range keys {
		watched[i] = r.redisKey(key)
	}
	var err error
	for range updateAttempts {
		err = r.client.Watch(ctx, func(tx *redis.Tx) error {
			return r.updateWatched(ctx, tx, mode, keys, planF)
		}, watched...)
		if !errors.Is(err, redis.TxFailedErr) {
			break
		}
	}
	return err
}

func (r *redisMirror) updateWatched(ctx context.Context, tx *redis.Tx, mode UpdateMode, keys []OnChainKey, planF PlanFunc) error {
	reads := make([]*redis.MapStringStringCmd, len(keys))
	_, err := tx.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for i, key := range keys {
			reads[i] = pipe.HGetAll(ctx, r.redisKey(key))
		}
		return nil
	})
	current := make(map[OnChainKey]map[string]string, len(keys))
	for i, key := range keys {
		fields, err := reads[i].Result()
		if err != nil {
			return errors.Wrapf(err, "read %s", key)
		}
		current[key] = fields
	}
	if err != nil {
		return err
	}
	diffs, err := plan(ctx, planF, current)
	if err != nil {
		return err
	}
	touch := len(diffs) == 0 && mode == Always && len(keys) > 0
	if len(diffs) == 0 && !touch {
		return nil
	}
	cmds, err := tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, key := range keys {
			if diff, ok := diffs[key]; ok {
				queueDiff(ctx, pipe, r.redisKey(key), diff)
			}
		}
		if touch {
			field := unusedField(current[keys[0]])
			pipe.HSet(ctx, r.redisKey(keys[0]), field, "")
			pipe.HDel(ctx, r.redisKey(keys[0]), field)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// The server runs the other commands of a transaction when one of them
	// fails, and the client reports only some of these failures by itself.
	for _, cmd := range cmds {
		if err := cmd.Err(); err != nil {
			return errors.Wrapf(err, "%s %v", cmd.Name(), cmd.Args()[1])
		}
	}
	return nil
}

// unusedField returns the name of a field that is not one of fields.
func unusedField(fields map[string]string) string {
	name := "update"
	for {
		if _, ok := fields[name]; !ok {
			return name
		}
		name += "_"
	}
}
