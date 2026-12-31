package state

import (
	"context"
	"encoding/json"
	"errors"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type PostgresStore struct {
	db       *gorm.DB
	stateKey string
}

type StateRow struct {
	gorm.Model
	StateKey           string `gorm:"uniqueIndex:state_key_unique;column:state_key"`
	LastBlock          uint64 `gorm:"not null;column:last_block"`
	LastBlockHash      string `gorm:"not null;default:'';column:last_block_hash"`
	MirrorHeldUntil    uint64 `gorm:"not null;default:0;column:mirror_held_until"`
	MirrorNeverAligned bool   `gorm:"not null;default:false;column:mirror_never_aligned"`
	MirrorDroppedInfos string `gorm:"type:jsonb;not null;default:'[]';column:mirror_dropped_infos"`
}

func (StateRow) TableName() string { return "sentio_node_state" }

type IndexerInfoRow struct {
	gorm.Model
	StateKey            string `gorm:"uniqueIndex:indexer_info_state_key_indexer_id_unique;column:state_key"`
	IndexerId           uint64 `gorm:"uniqueIndex:indexer_info_state_key_indexer_id_unique;column:indexer_id"`
	IndexerUrl          string `gorm:"not null;column:indexer_url"`
	ComputeNodeRpcPort  uint16 `gorm:"not null;column:compute_node_rpc_port"`
	StorageNodeRpcPort  uint16 `gorm:"not null;column:storage_node_rpc_port"`
	ClickhouseProxyPort uint16 `gorm:"not null;column:clickhouse_proxy_port"`
	Signer              string `gorm:"not null;default:'';column:signer"`
}

func (IndexerInfoRow) TableName() string { return "sentio_node_indexer_infos" }

type ProcessorAllocationRow struct {
	gorm.Model
	StateKey    string `gorm:"uniqueIndex:processor_allocation_state_key_processor_id_indexer_id_unique;column:state_key"`
	ProcessorId string `gorm:"uniqueIndex:processor_allocation_state_key_processor_id_indexer_id_unique;column:processor_id"`
	IndexerId   uint64 `gorm:"uniqueIndex:processor_allocation_state_key_processor_id_indexer_id_unique;column:indexer_id"`
}

func (ProcessorAllocationRow) TableName() string { return "sentio_node_processor_allocations" }

type ProcessorInfoRow struct {
	gorm.Model
	StateKey                string `gorm:"uniqueIndex:processor_info_state_key_processor_id_unique;column:state_key"`
	ProcessorId             string `gorm:"uniqueIndex:processor_info_state_key_processor_id_unique;column:processor_id"`
	EntitySchema            string `gorm:"not null;column:entity_schema"`
	EntitySchemaVersion     int32  `gorm:"not null;default:0;column:entity_schema_version"`
	TimeseriesSchemaVersion int32  `gorm:"not null;default:0;column:timeseries_schema_version"`
}

func (ProcessorInfoRow) TableName() string { return "sentio_node_processor_infos" }

type HostedProcessorRow struct {
	gorm.Model
	StateKey    string `gorm:"uniqueIndex:hosted_processor_state_key_processor_id_unique;column:state_key"`
	ProcessorId string `gorm:"uniqueIndex:hosted_processor_state_key_processor_id_unique;column:processor_id"`
}

func (HostedProcessorRow) TableName() string { return "sentio_node_hosted_processors" }

type DatabaseInfoRow struct {
	gorm.Model
	StateKey      string `gorm:"uniqueIndex:database_info_state_key_database_id_unique;column:state_key"`
	DatabaseId    string `gorm:"uniqueIndex:database_info_state_key_database_id_unique;column:database_id"`
	DbType        uint8  `gorm:"not null;default:0;column:db_type"`
	IndexerId     uint64 `gorm:"not null;default:0;column:indexer_id"`
	ProcessorId   string `gorm:"not null;default:'';column:processor_id"`
	PendingDelete bool   `gorm:"not null;default:false;column:pending_delete"`
	Tables        string `gorm:"type:jsonb;not null;default:'[]';column:tables"`
}

func (DatabaseInfoRow) TableName() string { return "sentio_node_databases" }

type TableSchemaRow struct {
	gorm.Model
	StateKey   string `gorm:"uniqueIndex:table_schema_state_key_schema_key_unique;column:state_key"`
	Key        string `gorm:"uniqueIndex:table_schema_state_key_schema_key_unique;column:schema_key"`
	DatabaseId string `gorm:"not null;column:database_id"`
	TableId    string `gorm:"not null;column:table_id"`
	Version    uint32 `gorm:"not null;column:version"`
	SchemaHash string `gorm:"not null;column:schema_hash"`
	SchemaJson string `gorm:"not null;column:schema_json"`
}

func (TableSchemaRow) TableName() string { return "sentio_node_table_schemas" }

type DatabasePermissionRow struct {
	gorm.Model
	StateKey   string `gorm:"uniqueIndex:database_permission_state_key_account_database_id_unique;column:state_key"`
	Account    string `gorm:"uniqueIndex:database_permission_state_key_account_database_id_unique;column:account"`
	DatabaseId string `gorm:"uniqueIndex:database_permission_state_key_account_database_id_unique;column:database_id"`
	Permission string `gorm:"not null;column:permission"`
}

func (DatabasePermissionRow) TableName() string { return "sentio_node_database_permissions" }

type OperatorRow struct {
	gorm.Model
	StateKey string `gorm:"uniqueIndex:operator_state_key_account_signer_unique;column:state_key"`
	Account  string `gorm:"uniqueIndex:operator_state_key_account_signer_unique;column:account"`
	Signer   string `gorm:"uniqueIndex:operator_state_key_account_signer_unique;column:signer"`
}

func (OperatorRow) TableName() string { return "sentio_node_operators" }

func NewPostgresStore(dsn string, stateKey string) (*PostgresStore, error) {
	if dsn == "" {
		return nil, errors.New("postgres dsn is required")
	}
	if stateKey == "" {
		return nil, errors.New("stateKey is required")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		// Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, err
	}
	// Without PrepareStmt the driver fails to read the columns of a table that
	// exists: it asks for one argument more than it passes.
	if err := db.Session(&gorm.Session{PrepareStmt: true}).AutoMigrate(&StateRow{}, &IndexerInfoRow{}, &ProcessorAllocationRow{}, &ProcessorInfoRow{}, &HostedProcessorRow{}, &DatabaseInfoRow{}, &TableSchemaRow{}, &DatabasePermissionRow{}, &OperatorRow{}); err != nil {
		return nil, err
	}
	return &PostgresStore{db: db, stateKey: stateKey}, nil
}

func (s *PostgresStore) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func (s *PostgresStore) Load(ctx context.Context) (*PlainState, error) {
	st := &PlainState{
		ProcessorAllocations: map[string]map[uint64]ProcessorAllocation{},
		ProcessorInfos:       map[string]ProcessorInfo{},
		IndexerInfos:         map[uint64]IndexerInfo{},
		HostedProcessors:     map[string]bool{},
		Databases:            map[string]DatabaseInfo{},
		TableSchemas:         map[string]TableSchemaInfo{},
		DatabasePermissions:  map[string]map[string]string{},
		Operators:            map[string]map[string]bool{},
	}

	var stateRow StateRow
	err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		First(&stateRow).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	st.SetLastBlock(stateRow.LastBlock, stateRow.LastBlockHash)
	st.Mirror.HeldUntil = stateRow.MirrorHeldUntil
	st.Mirror.NeverAligned = stateRow.MirrorNeverAligned
	if dropped := stateRow.MirrorDroppedInfos; dropped != "" && dropped != "[]" {
		if err := json.Unmarshal([]byte(dropped), &st.Mirror.DroppedInfos); err != nil {
			return nil, err
		}
	}

	var indexerInfos []IndexerInfoRow
	if err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		Find(&indexerInfos).Error; err != nil {
		return nil, err
	}
	for _, r := range indexerInfos {
		st.IndexerInfos[r.IndexerId] = IndexerInfo{
			IndexerId:           r.IndexerId,
			IndexerUrl:          r.IndexerUrl,
			ComputeNodeRpcPort:  r.ComputeNodeRpcPort,
			StorageNodeRpcPort:  r.StorageNodeRpcPort,
			ClickhouseProxyPort: r.ClickhouseProxyPort,
			Signer:              r.Signer,
		}
	}

	var processorInfos []ProcessorInfoRow
	if err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		Find(&processorInfos).Error; err != nil {
		return nil, err
	}
	for _, r := range processorInfos {
		st.ProcessorInfos[r.ProcessorId] = ProcessorInfo{
			ProcessorId:             r.ProcessorId,
			EntitySchema:            r.EntitySchema,
			EntitySchemaVersion:     r.EntitySchemaVersion,
			TimeseriesSchemaVersion: r.TimeseriesSchemaVersion,
		}
	}

	var allocs []ProcessorAllocationRow
	if err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		Find(&allocs).Error; err != nil {
		return nil, err
	}
	for _, r := range allocs {
		m := st.ProcessorAllocations[r.ProcessorId]
		if m == nil {
			m = make(map[uint64]ProcessorAllocation)
			st.ProcessorAllocations[r.ProcessorId] = m
		}
		m[r.IndexerId] = ProcessorAllocation{
			ProcessorId: r.ProcessorId,
			IndexerId:   r.IndexerId,
		}
	}

	var hostedProcessors []HostedProcessorRow
	if err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		Find(&hostedProcessors).Error; err != nil {
		return nil, err
	}
	for _, r := range hostedProcessors {
		st.HostedProcessors[r.ProcessorId] = true
	}

	var databases []DatabaseInfoRow
	if err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		Find(&databases).Error; err != nil {
		return nil, err
	}
	for _, r := range databases {
		info := DatabaseInfo{
			DatabaseId:    r.DatabaseId,
			DbType:        DatabaseType(r.DbType),
			IndexerId:     r.IndexerId,
			ProcessorId:   r.ProcessorId,
			PendingDelete: r.PendingDelete,
		}
		if r.Tables != "" {
			if err := json.Unmarshal([]byte(r.Tables), &info.Tables); err != nil {
				return nil, err
			}
		}
		st.Databases[r.DatabaseId] = info
	}

	var tableSchemas []TableSchemaRow
	if err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		Find(&tableSchemas).Error; err != nil {
		return nil, err
	}
	for _, r := range tableSchemas {
		st.TableSchemas[r.Key] = TableSchemaInfo{
			DatabaseId: r.DatabaseId,
			TableId:    r.TableId,
			Version:    r.Version,
			SchemaHash: r.SchemaHash,
			SchemaJson: r.SchemaJson,
		}
	}

	var permissions []DatabasePermissionRow
	if err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		Find(&permissions).Error; err != nil {
		return nil, err
	}
	for _, r := range permissions {
		perms, ok := st.DatabasePermissions[r.Account]
		if !ok {
			perms = map[string]string{}
			st.DatabasePermissions[r.Account] = perms
		}
		perms[r.DatabaseId] = r.Permission
	}

	var operators []OperatorRow
	if err := s.db.WithContext(ctx).
		Where("state_key = ?", s.stateKey).
		Find(&operators).Error; err != nil {
		return nil, err
	}
	for _, r := range operators {
		ops, ok := st.Operators[r.Account]
		if !ok {
			ops = map[string]bool{}
			st.Operators[r.Account] = ops
		}
		ops[r.Signer] = true
	}
	return st, nil
}

func (s *PostgresStore) Save(ctx context.Context, state State) error {
	return s.db.WithContext(ctx).Unscoped().Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&StateRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&IndexerInfoRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&ProcessorAllocationRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&ProcessorInfoRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&HostedProcessorRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&DatabaseInfoRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&TableSchemaRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&DatabasePermissionRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("state_key = ?", s.stateKey).Delete(&OperatorRow{}).Error; err != nil {
			return err
		}

		mirror := MirrorStatusOf(state)
		stateRow := &StateRow{
			StateKey:           s.stateKey,
			LastBlock:          state.GetLastBlock(),
			LastBlockHash:      LastBlockHash(state),
			MirrorHeldUntil:    mirror.HeldUntil,
			MirrorNeverAligned: mirror.NeverAligned,
		}
		if len(mirror.DroppedInfos) > 0 {
			dropped, err := json.Marshal(mirror.DroppedInfos)
			if err != nil {
				return err
			}
			stateRow.MirrorDroppedInfos = string(dropped)
		}
		if err := tx.Create(stateRow).Error; err != nil {
			return err
		}

		{
			var rows []IndexerInfoRow
			for _, info := range state.GetIndexerInfos() {
				rows = append(rows, IndexerInfoRow{
					StateKey:            s.stateKey,
					IndexerId:           info.IndexerId,
					IndexerUrl:          info.IndexerUrl,
					ComputeNodeRpcPort:  info.ComputeNodeRpcPort,
					StorageNodeRpcPort:  info.StorageNodeRpcPort,
					ClickhouseProxyPort: info.ClickhouseProxyPort,
					Signer:              info.Signer,
				})
			}
			if len(rows) > 0 {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
			}
		}

		{
			var rows []ProcessorAllocationRow
			for processorId, m := range state.GetProcessorAllocations() {
				for _, alloc := range m {
					rows = append(rows, ProcessorAllocationRow{
						StateKey:    s.stateKey,
						ProcessorId: processorId,
						IndexerId:   alloc.IndexerId,
					})
				}
			}
			if len(rows) > 0 {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
			}
		}

		{
			var rows []ProcessorInfoRow
			for _, info := range state.GetProcessorInfos() {
				rows = append(rows, ProcessorInfoRow{
					StateKey:                s.stateKey,
					ProcessorId:             info.ProcessorId,
					EntitySchema:            info.EntitySchema,
					EntitySchemaVersion:     info.EntitySchemaVersion,
					TimeseriesSchemaVersion: info.TimeseriesSchemaVersion,
				})
			}
			if len(rows) > 0 {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
			}
		}

		{
			var rows []HostedProcessorRow
			for processorId := range state.GetHostedProcessors() {
				rows = append(rows, HostedProcessorRow{
					StateKey:    s.stateKey,
					ProcessorId: processorId,
				})
			}
			if len(rows) > 0 {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
			}
		}

		{
			var rows []DatabaseInfoRow
			for databaseId, info := range state.GetDatabases() {
				tables, err := json.Marshal(info.Tables)
				if err != nil {
					return err
				}
				rows = append(rows, DatabaseInfoRow{
					StateKey:      s.stateKey,
					DatabaseId:    databaseId,
					DbType:        uint8(info.DbType),
					IndexerId:     info.IndexerId,
					ProcessorId:   info.ProcessorId,
					PendingDelete: info.PendingDelete,
					Tables:        string(tables),
				})
			}
			if len(rows) > 0 {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
			}
		}

		{
			var rows []TableSchemaRow
			for key, info := range state.GetTableSchemas() {
				rows = append(rows, TableSchemaRow{
					StateKey:   s.stateKey,
					Key:        key,
					DatabaseId: info.DatabaseId,
					TableId:    info.TableId,
					Version:    info.Version,
					SchemaHash: info.SchemaHash,
					SchemaJson: info.SchemaJson,
				})
			}
			if len(rows) > 0 {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
			}
		}

		{
			var rows []DatabasePermissionRow
			for account, perms := range state.GetDatabasePermissions() {
				for databaseId, permission := range perms {
					rows = append(rows, DatabasePermissionRow{
						StateKey:   s.stateKey,
						Account:    account,
						DatabaseId: databaseId,
						Permission: permission,
					})
				}
			}
			if len(rows) > 0 {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
			}
		}

		{
			var rows []OperatorRow
			for account, ops := range state.GetOperators() {
				for signer := range ops {
					rows = append(rows, OperatorRow{
						StateKey: s.stateKey,
						Account:  account,
						Signer:   signer,
					})
				}
			}
			if len(rows) > 0 {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
			}
		}

		return nil
	})
}
