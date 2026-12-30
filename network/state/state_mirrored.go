package state

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync/atomic"

	"sentioxyz/sentio-core/common/statemirror"
)

type StateMirrored struct {
	inner                    atomic.Pointer[PlainState]
	mirror                   statemirror.Mirror
	indexerInfoCodec         statemirror.JSONCodec[string, IndexerInfo]
	processorAllocationCodec statemirror.JSONCodec[string, []ProcessorAllocation]
	processorInfoCodec       statemirror.JSONCodec[string, ProcessorInfo]
	databaseCodec            statemirror.JSONCodec[string, DatabaseInfo]
	tableSchemaCodec         statemirror.JSONCodec[string, TableSchemaInfo]
	databasePermissionsCodec statemirror.JSONCodec[string, map[string]string]
	operatorsCodec           statemirror.JSONCodec[string, []string]
}

func NewStateMirrored(ctx context.Context, state *PlainState, mirror statemirror.Mirror) (*StateMirrored, error) {
	st := NewStateMirroredUnsynced(state, mirror)
	if err := st.SyncMirror(ctx); err != nil {
		return nil, err
	}
	return st, nil
}

// NewStateMirroredUnsynced is NewStateMirrored without its first SyncMirror:
// the mirror keeps what it holds until the caller changes it.
func NewStateMirroredUnsynced(state *PlainState, mirror statemirror.Mirror) *StateMirrored {
	st := &StateMirrored{
		mirror:                   mirror,
		indexerInfoCodec:         newCodec[IndexerInfo](),
		processorAllocationCodec: newCodec[[]ProcessorAllocation](),
		processorInfoCodec:       newCodec[ProcessorInfo](),
		databaseCodec:            newCodec[DatabaseInfo](),
		tableSchemaCodec:         newCodec[TableSchemaInfo](),
		databasePermissionsCodec: newCodec[map[string]string](),
		operatorsCodec:           newCodec[[]string](),
	}
	st.SetInner(state)
	return st
}

// Inner returns the underlying PlainState. The caller must serialize access
// externally — StateMirrored has no internal lock.
func (s *StateMirrored) Inner() *PlainState {
	return s.inner.Load()
}

// SetInner substitutes the underlying PlainState and leaves the mirror as it
// is; AlignMirror makes the mirror follow. A caller that only ever changes a
// Clone and puts it in place with SetInner may read the state from other
// goroutines without a lock: what they read does not change under them.
func (s *StateMirrored) SetInner(ps *PlainState) {
	s.inner.Store(ps)
}

// ReplaceInner atomically substitutes the underlying PlainState and pushes
// the per-mapping delta (both Added and Deleted entries) to the Redis mirror
// so the mirror converges to ps. Use this for transactional batch updates:
// build a working copy via PlainState.Clone, mutate it, then commit here.
//
// The mirror diff is applied before the swap so mirror failures leave the
// in-memory state untouched. The caller must hold an external lock for the
// entire build-mutate-commit window.
func (s *StateMirrored) ReplaceInner(ctx context.Context, ps *PlainState) error {
	if err := diffApply(ctx, s.mirror, statemirror.MappingIndexerInfos, s.indexerInfoCodec,
		stringKeyMap(s.Inner().IndexerInfos), stringKeyMap(ps.IndexerInfos)); err != nil {
		return err
	}
	if err := diffApply(ctx, s.mirror, statemirror.MappingProcessorAllocations, s.processorAllocationCodec,
		flattenAllocations(s.Inner().ProcessorAllocations), flattenAllocations(ps.ProcessorAllocations)); err != nil {
		return err
	}
	if err := diffApply(ctx, s.mirror, statemirror.MappingProcessorInfos, s.processorInfoCodec,
		s.Inner().ProcessorInfos, ps.ProcessorInfos); err != nil {
		return err
	}
	if err := diffApply(ctx, s.mirror, statemirror.MappingDatabases, s.databaseCodec,
		s.Inner().Databases, ps.Databases); err != nil {
		return err
	}
	if err := diffApply(ctx, s.mirror, statemirror.MappingTableSchemas, s.tableSchemaCodec,
		s.Inner().TableSchemas, ps.TableSchemas); err != nil {
		return err
	}
	if err := diffApply(ctx, s.mirror, statemirror.MappingDatabasePermissions, s.databasePermissionsCodec,
		s.Inner().DatabasePermissions, ps.DatabasePermissions); err != nil {
		return err
	}
	if err := diffApply(ctx, s.mirror, statemirror.MappingOperators, s.operatorsCodec,
		flattenOperators(s.Inner().Operators), flattenOperators(ps.Operators)); err != nil {
		return err
	}
	s.SetInner(ps)
	return nil
}

// flattenOperators collapses the nested account→signer-set map into the
// account→sorted-signer-list form the mirror codec stores. Sorted so
// equal logical sets serialise to identical bytes.
func flattenOperators(m map[string]map[string]bool) map[string][]string {
	out := make(map[string][]string, len(m))
	for account, ops := range m {
		if len(ops) == 0 {
			continue
		}
		signers := make([]string, 0, len(ops))
		for s := range ops {
			signers = append(signers, s)
		}
		sort.Strings(signers)
		out[account] = signers
	}
	return out
}

// stringKeyMap converts a map keyed by uint64 (used for indexer IDs in the
// inner state) to the string-keyed form expected by the mirror codecs.
func stringKeyMap(m map[uint64]IndexerInfo) map[string]IndexerInfo {
	out := make(map[string]IndexerInfo, len(m))
	for k, v := range m {
		out[fmt.Sprintf("%d", k)] = v
	}
	return out
}

// flattenAllocations collapses the nested per-indexer allocation map into the
// per-processor slice form the mirror stores. Sorted by indexer so equal
// logical sets serialise to identical bytes.
func flattenAllocations(m map[string]map[uint64]ProcessorAllocation) map[string][]ProcessorAllocation {
	out := make(map[string][]ProcessorAllocation, len(m))
	for procId, byIndexer := range m {
		out[procId] = sortedAllocations(byIndexer)
	}
	return out
}

func sortedAllocations(byIndexer map[uint64]ProcessorAllocation) []ProcessorAllocation {
	return slices.SortedFunc(maps.Values(byIndexer), func(a, b ProcessorAllocation) int {
		return cmp.Compare(a.IndexerId, b.IndexerId)
	})
}

// diffApply pushes the delta between old and new (both keyed by K) to mirror
// as a single TypedDiff. Keys present only in old are emitted as Deleted;
// keys present in new are emitted as Added (the mirror codec treats Added as
// upsert, so equal entries are a harmless no-op write).
func diffApply[K comparable, V any](ctx context.Context, mirror statemirror.Mirror, key statemirror.OnChainKey, codec statemirror.StateCodec[K, V], old, new map[K]V) error {
	diff := &statemirror.TypedDiff[K, V]{
		Added: make(map[K]V, len(new)),
	}
	for k, v := range new {
		diff.Added[k] = v
	}
	for k := range old {
		if _, ok := new[k]; !ok {
			diff.Deleted = append(diff.Deleted, k)
		}
	}
	return applyDiff(ctx, mirror, key, codec, diff)
}

func (s *StateMirrored) GetLastBlock() uint64 {
	return s.Inner().GetLastBlock()
}

func (s *StateMirrored) GetLastBlockHash() string {
	return s.Inner().GetLastBlockHash()
}

func (s *StateMirrored) GetMirrorStatus() MirrorStatus {
	return s.Inner().GetMirrorStatus()
}

func (s *StateMirrored) GetIndexerInfos() map[uint64]IndexerInfo {
	return s.Inner().GetIndexerInfos()
}

func (s *StateMirrored) GetIndexerInfo(indexerId uint64) (IndexerInfo, bool) {
	return s.Inner().GetIndexerInfo(indexerId)
}

func (s *StateMirrored) GetProcessorAllocations() map[string]map[uint64]ProcessorAllocation {
	return s.Inner().GetProcessorAllocations()
}

func (s *StateMirrored) GetProcessorInfos() map[string]ProcessorInfo {
	return s.Inner().GetProcessorInfos()
}

func (s *StateMirrored) GetHostedProcessors() map[string]bool {
	return s.Inner().GetHostedProcessors()
}

func (s *StateMirrored) UpdateLastBlock(ctx context.Context, block uint64) error {
	return s.Inner().UpdateLastBlock(ctx, block)
}

func (s *StateMirrored) UpsertIndexerInfo(ctx context.Context, info IndexerInfo) error {
	diff := &statemirror.TypedDiff[string, IndexerInfo]{
		Added: map[string]IndexerInfo{
			fmt.Sprintf("%d", info.IndexerId): info,
		},
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingIndexerInfos, s.indexerInfoCodec, diff); err != nil {
		return err
	}
	return s.Inner().UpsertIndexerInfo(ctx, info)
}

func (s *StateMirrored) DeleteIndexerInfo(ctx context.Context, indexerId uint64) error {
	diff := &statemirror.TypedDiff[string, IndexerInfo]{
		Deleted: []string{
			fmt.Sprintf("%d", indexerId),
		},
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingIndexerInfos, s.indexerInfoCodec, diff); err != nil {
		return err
	}
	return s.Inner().DeleteIndexerInfo(ctx, indexerId)
}

func (s *StateMirrored) UpsertProcessorAllocation(ctx context.Context, allocation ProcessorAllocation) error {
	if err := s.Inner().UpsertProcessorAllocation(ctx, allocation); err != nil {
		return err
	}
	return s.syncProcessorAllocations(ctx, allocation.ProcessorId)
}

func (s *StateMirrored) DeleteProcessorAllocation(ctx context.Context, processorId string, indexerId uint64) error {
	if err := s.Inner().DeleteProcessorAllocation(ctx, processorId, indexerId); err != nil {
		return err
	}
	return s.syncProcessorAllocations(ctx, processorId)
}

func (s *StateMirrored) syncProcessorAllocations(ctx context.Context, processorId string) error {
	allocations := sortedAllocations(s.Inner().ProcessorAllocations[processorId])
	var diff statemirror.TypedDiff[string, []ProcessorAllocation]
	if len(allocations) > 0 {
		diff = statemirror.TypedDiff[string, []ProcessorAllocation]{
			Added: map[string][]ProcessorAllocation{
				processorId: allocations,
			},
		}
	} else {
		diff = statemirror.TypedDiff[string, []ProcessorAllocation]{
			Deleted: []string{processorId},
		}
	}
	return applyDiff(ctx, s.mirror, statemirror.MappingProcessorAllocations, s.processorAllocationCodec, &diff)
}

func (s *StateMirrored) UpsertProcessorInfo(ctx context.Context, info ProcessorInfo) error {
	diff := &statemirror.TypedDiff[string, ProcessorInfo]{
		Added: map[string]ProcessorInfo{
			info.ProcessorId: info,
		},
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingProcessorInfos, s.processorInfoCodec, diff); err != nil {
		return err
	}
	return s.Inner().UpsertProcessorInfo(ctx, info)
}

func (s *StateMirrored) DeleteProcessorInfo(ctx context.Context, processorId string) error {
	diff := &statemirror.TypedDiff[string, ProcessorInfo]{
		Deleted: []string{processorId},
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingProcessorInfos, s.processorInfoCodec, diff); err != nil {
		return err
	}
	return s.Inner().DeleteProcessorInfo(ctx, processorId)
}

func (s *StateMirrored) UpsertHostedProcessor(ctx context.Context, processorId string) error {
	return s.Inner().UpsertHostedProcessor(ctx, processorId)
}

func (s *StateMirrored) DeleteHostedProcessor(ctx context.Context, processorId string) error {
	return s.Inner().DeleteHostedProcessor(ctx, processorId)
}

func (s *StateMirrored) IsHostedProcessor(processorId string) bool {
	return s.Inner().IsHostedProcessor(processorId)
}

func (s *StateMirrored) GetDatabases() map[string]DatabaseInfo {
	return s.Inner().GetDatabases()
}

func (s *StateMirrored) GetDatabase(databaseId string) (DatabaseInfo, bool) {
	return s.Inner().GetDatabase(databaseId)
}

func (s *StateMirrored) GetTableSchema(key string) (TableSchemaInfo, bool) {
	return s.Inner().GetTableSchema(key)
}

func (s *StateMirrored) GetTableSchemas() map[string]TableSchemaInfo {
	return s.Inner().GetTableSchemas()
}

func (s *StateMirrored) UpsertDatabase(ctx context.Context, info DatabaseInfo) error {
	if err := s.Inner().UpsertDatabase(ctx, info); err != nil {
		return err
	}
	return s.syncDatabase(ctx, info.DatabaseId)
}

func (s *StateMirrored) DeleteDatabase(ctx context.Context, databaseId string) error {
	// Snapshot accounts whose perm map contains this dbId before the
	// inner call strips it — used after the cascade to re-sync each
	// affected account's redis hash entry.
	var affected []string
	for account, perms := range s.Inner().DatabasePermissions {
		if _, has := perms[databaseId]; has {
			affected = append(affected, account)
		}
	}
	if err := s.Inner().DeleteDatabase(ctx, databaseId); err != nil {
		return err
	}
	if err := s.syncDatabase(ctx, databaseId); err != nil {
		return err
	}
	for _, account := range affected {
		if err := s.syncAccountDatabasePermissions(ctx, account); err != nil {
			return err
		}
	}
	return nil
}

func (s *StateMirrored) MarkDatabasePendingDelete(ctx context.Context, databaseId string) error {
	if err := s.Inner().MarkDatabasePendingDelete(ctx, databaseId); err != nil {
		return err
	}
	return s.syncDatabase(ctx, databaseId)
}

func (s *StateMirrored) UpsertDatabaseTable(ctx context.Context, databaseId string, table TableInfo) error {
	if err := s.Inner().UpsertDatabaseTable(ctx, databaseId, table); err != nil {
		return err
	}
	return s.syncDatabase(ctx, databaseId)
}

func (s *StateMirrored) DeleteDatabaseTable(ctx context.Context, databaseId string, tableId string) error {
	if err := s.Inner().DeleteDatabaseTable(ctx, databaseId, tableId); err != nil {
		return err
	}
	return s.syncDatabase(ctx, databaseId)
}

func (s *StateMirrored) UpsertTableSchema(ctx context.Context, info TableSchemaInfo) error {
	if err := s.Inner().UpsertTableSchema(ctx, info); err != nil {
		return err
	}
	return s.syncTableSchema(ctx, TableSchemaKey(info.DatabaseId, info.TableId, info.Version))
}

func (s *StateMirrored) GetDatabasePermissions() map[string]map[string]string {
	return s.Inner().GetDatabasePermissions()
}

func (s *StateMirrored) GetAccountDatabasePermissions(account string) map[string]string {
	return s.Inner().GetAccountDatabasePermissions(account)
}

func (s *StateMirrored) SetDatabasePermission(ctx context.Context, account string, databaseId string, permission string) error {
	if err := s.Inner().SetDatabasePermission(ctx, account, databaseId, permission); err != nil {
		return err
	}
	return s.syncAccountDatabasePermissions(ctx, account)
}

func (s *StateMirrored) DeleteDatabasePermission(ctx context.Context, account string, databaseId string) error {
	if err := s.Inner().DeleteDatabasePermission(ctx, account, databaseId); err != nil {
		return err
	}
	return s.syncAccountDatabasePermissions(ctx, account)
}

func (s *StateMirrored) IsOperator(account, signer string) bool {
	return s.Inner().IsOperator(account, signer)
}

func (s *StateMirrored) GetOperators() map[string]map[string]bool {
	return s.Inner().GetOperators()
}

func (s *StateMirrored) AddOperator(ctx context.Context, account, signer string) error {
	if err := s.Inner().AddOperator(ctx, account, signer); err != nil {
		return err
	}
	return s.syncOperatorsForAccount(ctx, account)
}

func (s *StateMirrored) RemoveOperator(ctx context.Context, account, signer string) error {
	if err := s.Inner().RemoveOperator(ctx, account, signer); err != nil {
		return err
	}
	return s.syncOperatorsForAccount(ctx, account)
}

func (s *StateMirrored) syncOperatorsForAccount(ctx context.Context, account string) error {
	ops, ok := s.Inner().Operators[account]
	var diff statemirror.TypedDiff[string, []string]
	if ok && len(ops) > 0 {
		signers := make([]string, 0, len(ops))
		for op := range ops {
			signers = append(signers, op)
		}
		sort.Strings(signers)
		diff = statemirror.TypedDiff[string, []string]{
			Added: map[string][]string{account: signers},
		}
	} else {
		diff = statemirror.TypedDiff[string, []string]{
			Deleted: []string{account},
		}
	}
	return applyDiff(ctx, s.mirror, statemirror.MappingOperators, s.operatorsCodec, &diff)
}

func (s *StateMirrored) syncAccountDatabasePermissions(ctx context.Context, account string) error {
	perms, ok := s.Inner().DatabasePermissions[account]
	var diff statemirror.TypedDiff[string, map[string]string]
	if ok && len(perms) > 0 {
		diff = statemirror.TypedDiff[string, map[string]string]{
			Added: map[string]map[string]string{account: perms},
		}
	} else {
		diff = statemirror.TypedDiff[string, map[string]string]{
			Deleted: []string{account},
		}
	}
	return applyDiff(ctx, s.mirror, statemirror.MappingDatabasePermissions, s.databasePermissionsCodec, &diff)
}

func (s *StateMirrored) syncDatabase(ctx context.Context, databaseId string) error {
	info, ok := s.Inner().Databases[databaseId]
	var diff statemirror.TypedDiff[string, DatabaseInfo]
	if ok {
		diff = statemirror.TypedDiff[string, DatabaseInfo]{
			Added: map[string]DatabaseInfo{databaseId: info},
		}
	} else {
		diff = statemirror.TypedDiff[string, DatabaseInfo]{
			Deleted: []string{databaseId},
		}
	}
	return applyDiff(ctx, s.mirror, statemirror.MappingDatabases, s.databaseCodec, &diff)
}

func (s *StateMirrored) syncTableSchema(ctx context.Context, key string) error {
	info, ok := s.Inner().TableSchemas[key]
	var diff statemirror.TypedDiff[string, TableSchemaInfo]
	if ok {
		diff = statemirror.TypedDiff[string, TableSchemaInfo]{
			Added: map[string]TableSchemaInfo{key: info},
		}
	} else {
		diff = statemirror.TypedDiff[string, TableSchemaInfo]{
			Deleted: []string{key},
		}
	}
	return applyDiff(ctx, s.mirror, statemirror.MappingTableSchemas, s.tableSchemaCodec, &diff)
}

func (s *StateMirrored) SyncMirror(ctx context.Context) error {
	indexerDiff := &statemirror.TypedDiff[string, IndexerInfo]{
		Added: make(map[string]IndexerInfo),
	}
	for indexerId, info := range s.Inner().GetIndexerInfos() {
		indexerDiff.Added[fmt.Sprintf("%d", indexerId)] = info
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingIndexerInfos, s.indexerInfoCodec, indexerDiff); err != nil {
		return err
	}

	processorAllocationDiff := &statemirror.TypedDiff[string, []ProcessorAllocation]{
		Added: flattenAllocations(s.Inner().GetProcessorAllocations()),
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingProcessorAllocations, s.processorAllocationCodec, processorAllocationDiff); err != nil {
		return err
	}

	processorInfoDiff := &statemirror.TypedDiff[string, ProcessorInfo]{
		Added: make(map[string]ProcessorInfo),
	}
	for processorId, info := range s.Inner().GetProcessorInfos() {
		processorInfoDiff.Added[processorId] = info
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingProcessorInfos, s.processorInfoCodec, processorInfoDiff); err != nil {
		return err
	}

	databaseDiff := &statemirror.TypedDiff[string, DatabaseInfo]{
		Added: make(map[string]DatabaseInfo),
	}
	for databaseId, info := range s.Inner().GetDatabases() {
		databaseDiff.Added[databaseId] = info
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingDatabases, s.databaseCodec, databaseDiff); err != nil {
		return err
	}

	tableSchemas := s.Inner().GetTableSchemas()
	// TableSchemas receives minute-scale full snapshots, so SyncMirror must
	// converge the Redis hash and prune fields absent from the latest state.
	// Upsert matches ReplaceInner's Deleted semantics; applyDiff would only add
	// current fields and leave stale schema-version keys behind indefinitely.
	if err := s.mirror.Upsert(
		ctx,
		statemirror.MappingTableSchemas,
		statemirror.BuildSyncFunc(
			s.tableSchemaCodec,
			func(context.Context, statemirror.OnChainKey) (map[string]TableSchemaInfo, error) {
				return tableSchemas, nil
			},
		),
	); err != nil {
		return err
	}

	databasePermissionsDiff := &statemirror.TypedDiff[string, map[string]string]{
		Added: make(map[string]map[string]string),
	}
	for account, perms := range s.Inner().GetDatabasePermissions() {
		databasePermissionsDiff.Added[account] = perms
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingDatabasePermissions, s.databasePermissionsCodec, databasePermissionsDiff); err != nil {
		return err
	}

	operatorsDiff := &statemirror.TypedDiff[string, []string]{
		Added: flattenOperators(s.Inner().Operators),
	}
	if err := applyDiff(ctx, s.mirror, statemirror.MappingOperators, s.operatorsCodec, operatorsDiff); err != nil {
		return err
	}
	return nil
}

// mirroredMappings are the mappings that together stand for a state.
var mirroredMappings = []statemirror.OnChainKey{
	statemirror.MappingIndexerInfos,
	statemirror.MappingProcessorAllocations,
	statemirror.MappingProcessorInfos,
	statemirror.MappingDatabases,
	statemirror.MappingTableSchemas,
	statemirror.MappingDatabasePermissions,
	statemirror.MappingOperators,
}

// MirrorChange is the number of fields that AlignMirror wrote and deleted.
type MirrorChange struct {
	Written, Deleted int
}

// AlignMirror makes the mirror equal to the state, whatever the mirror holds:
// it reads all mappings, deletes the fields the state does not have and
// writes the ones that are missing or different, in one step if the mirror
// can do that (see statemirror.Update, also for the mode). After an error the
// mirror may have changed all the same; the next AlignMirror starts from what
// it holds.
//
// ProcessorInfos has one exception. An info comes from the indexers of the
// processor and not from the chain, so a state that was built again from the
// chain has none until they are asked. An info that only the mirror has
// stays while its processor is allocated, unless the processor had no
// allocation left since the mirror was last aligned (DroppedInfos in the
// status that the state records). The mirror may be ahead of a state that it
// was never aligned with, so what happened while such a state was built
// tells nothing about an info: there only the allocations of now count.
//
// confirm, unless it is nil, has the last word before the mirror is written.
// It is called when the mirror has been read and there is something to write,
// and after an error of it the mirror stays as it is. It can be called more
// than once.
//
// AlignMirror does not change the status. The caller sets it back when the
// mirror follows the state again.
func (s *StateMirrored) AlignMirror(
	ctx context.Context, mode statemirror.UpdateMode, confirm func(context.Context) error,
) (MirrorChange, error) {
	ps := s.Inner()
	want, err := s.mirrorContent(ps)
	if err != nil {
		return MirrorChange{}, err
	}
	keepInfo := func(processorId string) bool {
		return len(ps.ProcessorAllocations[processorId]) > 0 &&
			(ps.Mirror.NeverAligned || !slices.Contains(ps.Mirror.DroppedInfos, processorId))
	}
	var change MirrorChange
	err = statemirror.Update(ctx, s.mirror, mode, mirroredMappings, func(
		ctx context.Context, current map[statemirror.OnChainKey]map[string]string,
	) (map[statemirror.OnChainKey]*statemirror.StateDiff, error) {
		change = MirrorChange{}
		diffs := make(map[statemirror.OnChainKey]*statemirror.StateDiff, len(current))
		for key, fields := range current {
			diff := &statemirror.StateDiff{Added: map[string]string{}}
			for field, value := range want[key] {
				if held, ok := fields[field]; !ok || held != value {
					diff.Added[field] = value
				}
			}
			for field := range fields {
				if _, ok := want[key][field]; ok || key == statemirror.MappingProcessorInfos && keepInfo(field) {
					continue
				}
				diff.Deleted = append(diff.Deleted, field)
			}
			diffs[key] = diff
			change.Written += len(diff.Added)
			change.Deleted += len(diff.Deleted)
		}
		if confirm == nil || mode == statemirror.IfChanged && change == (MirrorChange{}) {
			return diffs, nil
		}
		return diffs, confirm(ctx)
	})
	if err != nil {
		return MirrorChange{}, err
	}
	return change, nil
}

// mirrorContent returns the fields of each mapping of a mirror equal to ps.
func (s *StateMirrored) mirrorContent(ps *PlainState) (map[statemirror.OnChainKey]map[string]string, error) {
	content := make(map[statemirror.OnChainKey]map[string]string, len(mirroredMappings))
	return content, errors.Join(
		encodeInto(content, statemirror.MappingIndexerInfos, s.indexerInfoCodec, stringKeyMap(ps.IndexerInfos)),
		encodeInto(content, statemirror.MappingProcessorAllocations, s.processorAllocationCodec, flattenAllocations(ps.ProcessorAllocations)),
		encodeInto(content, statemirror.MappingProcessorInfos, s.processorInfoCodec, ps.ProcessorInfos),
		encodeInto(content, statemirror.MappingDatabases, s.databaseCodec, ps.Databases),
		encodeInto(content, statemirror.MappingTableSchemas, s.tableSchemaCodec, ps.TableSchemas),
		encodeInto(content, statemirror.MappingDatabasePermissions, s.databasePermissionsCodec, ps.DatabasePermissions),
		encodeInto(content, statemirror.MappingOperators, s.operatorsCodec, flattenOperators(ps.Operators)),
	)
}

func encodeInto[K comparable, V any](content map[statemirror.OnChainKey]map[string]string, key statemirror.OnChainKey, codec statemirror.StateCodec[K, V], m map[K]V) error {
	fields := make(map[string]string, len(m))
	for k, v := range m {
		field, err := codec.Field(k)
		if err != nil {
			return fmt.Errorf("encode %s: %w", key, err)
		}
		if fields[field], err = codec.Encode(v); err != nil {
			return fmt.Errorf("encode %s of %q: %w", key, field, err)
		}
	}
	content[key] = fields
	return nil
}

func newCodec[V any]() statemirror.JSONCodec[string, V] {
	return statemirror.JSONCodec[string, V]{
		FieldFunc: func(k string) (string, error) {
			return k, nil
		},
		ParseFunc: func(s string) (string, error) {
			return s, nil
		},
	}
}

func applyDiff[K comparable, V any](ctx context.Context, mirror statemirror.Mirror, key statemirror.OnChainKey, codec statemirror.StateCodec[K, V], diff *statemirror.TypedDiff[K, V]) error {
	diffFunc := func(ctx context.Context, key statemirror.OnChainKey) (*statemirror.TypedDiff[K, V], error) {
		return diff, nil
	}
	return mirror.Apply(ctx, key, statemirror.BuildDiffFunc(codec, diffFunc))
}
