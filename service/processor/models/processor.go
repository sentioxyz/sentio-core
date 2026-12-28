package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"sentioxyz/sentio-core/common/chains"
	"sentioxyz/sentio-core/common/https"
	"sentioxyz/sentio-core/common/log"

	"google.golang.org/protobuf/types/known/timestamppb"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	"sentioxyz/sentio-core/common/gonanoid"
	"sentioxyz/sentio-core/common/utils"
	"sentioxyz/sentio-core/service/common/errors"
	commonmodels "sentioxyz/sentio-core/service/common/models"
	"sentioxyz/sentio-core/service/processor/protos"
)

// PgTextArray serializes []string as a Postgres text[] literal ('{"a","b"}').
// GORM's default reflection emits a row literal ('(a,b)') which Postgres
// rejects with "malformed array literal" on text[] columns.
type PgTextArray []string

func (a PgTextArray) Value() (driver.Value, error) {
	if a == nil {
		return nil, nil
	}
	if len(a) == 0 {
		return "{}", nil
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, s := range a {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		for _, r := range s {
			if r == '"' || r == '\\' {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String(), nil
}

func (a *PgTextArray) Scan(src any) error {
	if src == nil {
		*a = nil
		return nil
	}
	var s string
	switch v := src.(type) {
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		return fmt.Errorf("PgTextArray.Scan: unsupported type %T", src)
	}
	if s == "" || s == "{}" {
		*a = PgTextArray{}
		return nil
	}
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return fmt.Errorf("PgTextArray.Scan: invalid array literal %q", s)
	}
	inner := s[1 : len(s)-1]
	out := make(PgTextArray, 0)
	var cur strings.Builder
	quoted := false
	escaped := false
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && quoted {
			escaped = true
			continue
		}
		if c == '"' {
			quoted = !quoted
			continue
		}
		if c == ',' && !quoted {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	out = append(out, cur.String())
	*a = out
	return nil
}

// TODO, should this be outside of models?
type NetworkOverride struct {
	Chain string `json:"chain"`
	Host  string `json:"host"`
}

func BuildNetworkOverrides(data []*protos.NetworkOverride) []NetworkOverride {
	networkOverrides := make([]NetworkOverride, len(data))
	for i, no := range data {
		if len(no.GetHost()) > 0 {
			networkOverrides[i] = NetworkOverride{Chain: no.GetChain(), Host: no.GetHost()}
		}
	}
	return networkOverrides
}

// CheckNetworkOverrides checks the endpoints of the network overrides of an upload. They come from the user
// and the driver will connect to them, so each must be an http or https URL.
func CheckNetworkOverrides(data []*protos.NetworkOverride) error {
	for _, no := range data {
		if len(no.GetHost()) == 0 {
			continue
		}
		if err := https.CheckUntrustedEndpointURL(no.GetHost()); err != nil {
			return fmt.Errorf("invalid network override for chain %s: %w", no.GetChain(), err)
		}
	}
	return nil
}

func ParseNetworkOverrides(data []NetworkOverride) []*protos.NetworkOverride {
	networkOverrides := make([]*protos.NetworkOverride, len(data))
	for i, no := range data {
		networkOverrides[i] = &protos.NetworkOverride{Chain: no.Chain, Host: no.Host}
	}
	return networkOverrides
}

func MockProcessorID() string {
	return fmt.Sprintf("placeholder-%s", gonanoid.Must(10))
}

func IsMockProcessorID(processorID string) bool {
	return strings.HasPrefix(processorID, "placeholder-")
}

type SentioProcessorProperties struct {
	CliVersion             string
	SdkVersion             string
	CodeURL                string
	CodeHash               string
	CommitSha              string
	GitURL                 string
	ZipURL                 string
	Debug                  bool
	TimescaleShardingIndex int32
	EntitySchema           string
	ContractID             *string
	Contract               *commonmodels.ProjectContract
	NetworkOverrides       datatypes.JSONSlice[NetworkOverride]
	Warnings               []string `gorm:"type:text[]"`
	Binary                 bool
}

type SubgraphProcessorProperties struct {
	VersionLabel       string
	IpfsHash           string
	DebugFork          string
	GraphQLQueryEngine string `gorm:"default:'v1'"`
}

type ProcessorUpgradeHistory struct {
	ID          string `gorm:"primaryKey"`
	ProcessorID string `gorm:"index"`
	UserID      *string
	UploadedAt  time.Time
	ObsoleteAt  time.Time

	SentioProcessorProperties
	SubgraphProcessorProperties

	ChainStatesJSON datatypes.JSON
	ChainStates     []*ChainState `gorm:"-"`
}

type ProcessorStateAction string

const (
	ProcessorStateActionPause    ProcessorStateAction = "pause"
	ProcessorStateActionResume   ProcessorStateAction = "resume"
	ProcessorStateActionActive   ProcessorStateAction = "active"
	ProcessorStateActionObsolete ProcessorStateAction = "obsolete"
)

// ProcessorReasonKind classifies what a system-initiated pause was for, so that
// automation (e.g. the over-quota auto-resume check) can decide from the
// latest pause entry without parsing the free-form reason; internal resumes
// declare it to state which kind of pause they are lifting. User pauses and
// resumes carry no kind (empty string).
type ProcessorReasonKind string

const (
	ProcessorReasonKindBilling  ProcessorReasonKind = "billing"
	ProcessorReasonKindSecurity ProcessorReasonKind = "security"
	// ProcessorReasonKindAccountSuspended marks a pause made because the
	// project owner's account is suspended. Only the system resumes it, once it
	// has confirmed the account is active again.
	ProcessorReasonKindAccountSuspended ProcessorReasonKind = "account_suspended"
)

// ReasonKindFromPB converts the proto ReasonKind to its model representation;
// UNSPECIFIED maps to the empty string.
func ReasonKindFromPB(kind protos.ReasonKind) ProcessorReasonKind {
	switch kind {
	case protos.ReasonKind_BILLING:
		return ProcessorReasonKindBilling
	case protos.ReasonKind_SECURITY:
		return ProcessorReasonKindSecurity
	case protos.ReasonKind_ACCOUNT_SUSPENDED:
		return ProcessorReasonKindAccountSuspended
	default:
		return ""
	}
}

// ToPB converts the reason kind to its proto representation; unknown values
// (including the empty string on user pauses, non-pause entries, and legacy
// entries) map to UNSPECIFIED.
func (k ProcessorReasonKind) ToPB() protos.ReasonKind {
	switch k {
	case ProcessorReasonKindBilling:
		return protos.ReasonKind_BILLING
	case ProcessorReasonKindSecurity:
		return protos.ReasonKind_SECURITY
	case ProcessorReasonKindAccountSuspended:
		return protos.ReasonKind_ACCOUNT_SUSPENDED
	default:
		return protos.ReasonKind_UNSPECIFIED
	}
}

// pauseResumableBy defines, per pause kind, which declared resume kinds may
// resume it: a security pause only by a security resume; an account-suspended
// pause only by an account-suspended resume (the system, after it confirmed the
// account is active again), so neither a user nor the over-quota check can lift
// it; a billing pause also by an unspecified resume; kindless pauses (user
// pauses and entries recorded before kinds existed) by anything. A pause kind
// missing from the map (e.g. one written by newer code) is resumable by nothing.
var pauseResumableBy = map[ProcessorReasonKind]map[ProcessorReasonKind]bool{
	"": {
		"":                                  true,
		ProcessorReasonKindBilling:          true,
		ProcessorReasonKindSecurity:         true,
		ProcessorReasonKindAccountSuspended: true,
	},
	ProcessorReasonKindBilling:          {"": true, ProcessorReasonKindBilling: true},
	ProcessorReasonKindSecurity:         {ProcessorReasonKindSecurity: true},
	ProcessorReasonKindAccountSuspended: {ProcessorReasonKindAccountSuspended: true},
}

// CanResumePause reports whether a resume declaring resumeKind may resume a
// pause of pauseKind.
func CanResumePause(pauseKind, resumeKind ProcessorReasonKind) bool {
	return pauseResumableBy[pauseKind][resumeKind]
}

type ProcessorStateHistory struct {
	ID          string               `gorm:"primaryKey"`
	ProcessorID string               `gorm:"index"`
	Action      ProcessorStateAction `gorm:"type:varchar(32)"`
	OperatorID  string               // Identity.UserID
	OperatorSub string               // Identity.Sub
	Reason      string               // optional, used for pause reason
	// ReasonKind is set on system-initiated "pause" entries and on internal
	// "resume" entries (the kind the resume declared); empty for user
	// pauses/resumes, other actions, and entries recorded before this column
	// existed.
	ReasonKind ProcessorReasonKind `gorm:"type:varchar(32)"`
	CreatedAt  time.Time
}

func (h *ProcessorStateHistory) BeforeCreate(tx *gorm.DB) (err error) {
	if h.ID == "" {
		h.ID, err = gonanoid.GenerateID()
	}
	return err
}

// IsSystemOperator reports whether this state change was performed by the system
// itself rather than by a user. Internal actions (e.g. an over-quota pause) are
// done without a request identity, so the operator id is empty. Centralized here
// so the notion of "system operator" can evolve without touching call sites.
func (h *ProcessorStateHistory) IsSystemOperator() bool {
	return h.OperatorID == ""
}

func (h *ProcessorStateHistory) ToPB() *protos.ProcessorStateHistory {
	return &protos.ProcessorStateHistory{
		Id:          h.ID,
		ProcessorId: h.ProcessorID,
		Action:      string(h.Action),
		OperatorId:  h.OperatorID,
		OperatorSub: h.OperatorSub,
		Reason:      h.Reason,
		ReasonKind:  h.ReasonKind.ToPB(),
		CreatedAt:   timestamppb.New(h.CreatedAt),
	}
}

type ReferenceProcessorProperties struct {
	// reference to latest version of project
	ReferenceProjectID string
	// reference to specific processor
	// ReferenceProcessorID *string
}

type SentioNetworkProperties struct {
	ChainID        chains.ChainID `gorm:"column:sentio_network_chain_id"` // default to empty string for non-sentio network processors
	RequiredChains PgTextArray    `gorm:"column:sentio_network_required_chains;type:text[]"`
	CreateTxHash   string         // the transaction hash that created the processor
}

func (p *ProcessorUpgradeHistory) BeforeCreate(tx *gorm.DB) (err error) {
	if p.ID == "" {
		p.ID, err = gonanoid.GenerateID()
	}
	return err
}

func (p *ProcessorUpgradeHistory) AfterFind(tx *gorm.DB) error {
	return json.Unmarshal(p.ChainStatesJSON, &p.ChainStates)
}

func (p *ProcessorUpgradeHistory) ToPB(index int, processor *Processor) (*protos.ProcessorUpgradeHistory, error) {
	snapshot := Processor{
		ID:                          processor.ID,
		ProjectID:                   processor.ProjectID,
		UserID:                      p.UserID,
		Version:                     processor.Version,
		UploadedAt:                  p.UploadedAt,
		VersionState:                processor.VersionState,
		ChainStates:                 p.ChainStates,
		ClickhouseShardingIndex:     processor.ClickhouseShardingIndex,
		SentioProcessorProperties:   p.SentioProcessorProperties,
		SubgraphProcessorProperties: p.SubgraphProcessorProperties,
	}
	sp, err := snapshot.ToPB(nil)
	if err != nil {
		return nil, err
	}
	return &protos.ProcessorUpgradeHistory{
		Index:      int32(index),
		Id:         p.ID,
		Snapshot:   sp,
		UploadedAt: timestamppb.New(p.UploadedAt),
		ObsoleteAt: timestamppb.New(p.ObsoleteAt),
	}, nil
}

type EventlogVersion int32

const (
	EventlogVersion_V1 EventlogVersion = iota + 1
	EventlogVersion_V2
	EventlogVersion_V3
)

func (e EventlogVersion) Int32() int32 {
	return int32(e)
}

func ToEventlogVersion(i int32) EventlogVersion {
	switch i {
	case 1:
		return EventlogVersion_V1
	case 2:
		return EventlogVersion_V2
	case 3:
		return EventlogVersion_V3
	default:
		return EventlogVersion_V2
	}
}

func (e EventlogVersion) String() string {
	return []string{"V1", "V2", "V3"}[e-1]
}

type TablePattern string

const (
	TablePatternPlatformV1 TablePattern = "platform_v1"
	TablePatternNetworkV1  TablePattern = "network_v1"
	TablePatternCompatible TablePattern = ""
)

func (p TablePattern) GetProcessorDBConfig(database, processorID string, processorReplica int) (
	tableNamePrefix string,
	logicDatabase string,
	logicTableNamePrefix string,
) {
	switch p {
	case TablePatternNetworkV1:
		proc := fmt.Sprintf("%s_%d", processorID, processorReplica)
		return proc + ".", proc, ""
	default:
		switch p {
		case TablePatternPlatformV1, TablePatternCompatible:
		default:
			log.Errorf("unknown table pattern: %s, fallback to compatible pattern", p)
		}
		prefix := fmt.Sprintf("%s_", processorID)
		return prefix, database, prefix
	}
}

func (p TablePattern) IsNetworkPattern() bool {
	return p == TablePatternNetworkV1
}

type Processor struct {
	gorm.Model
	ID         string `gorm:"primaryKey"`
	ProjectID  string `gorm:"index"`
	Project    *commonmodels.Project
	UserID     *string
	User       *commonmodels.User
	Version    int32
	UploadedAt time.Time

	// state of the processor
	VersionState int32
	ChainStates  []*ChainState `gorm:"constraint:OnDelete:CASCADE;"`

	ClickhouseShardingIndex int32 `gorm:"default:0"`
	K8sClusterID            int32 `gorm:"default:0"`

	EventlogVersion         int32 `gorm:"default:1"`
	EntitySchemaVersion     int32
	TimeseriesSchemaVersion int32

	DriverVersion int32        `gorm:"default:0"`
	NumWorkers    int32        `gorm:"default:1"`
	TablePattern  TablePattern `gorm:"default:'platform_v1'"`

	Pause       bool
	PauseAt     time.Time
	PauseReason string

	// properties for sentio processor
	SentioProcessorProperties

	// properties for subgraph processor
	SubgraphProcessorProperties

	// properties for reference processor
	ReferenceProcessorProperties

	SentioNetworkProperties
}

func (p Processor) GetProject() *commonmodels.Project {
	return p.Project
}

func (p Processor) IsEventlogV3() bool {
	// all streaming mode and eventlog v3 enabled if driver version is gte than 1
	return p.EventlogVersion == int32(EventlogVersion_V3) || p.DriverVersion >= 1
}

func (p Processor) IsEventlogV2() bool {
	return p.EventlogVersion == int32(EventlogVersion_V2)
}

func (p Processor) IsSentioNetworkProcessor() bool {
	if p.Project != nil {
		return p.Project.IsSentioNetworkProject()
	}
	// fallback to check chain id, which should be non-empty for sentio network processor and empty for non-sentio network processor
	return p.SentioNetworkProperties.ChainID != ""
}

type Processors []*Processor

func getProcessorsField[T any](processors Processors, getter func(processor *Processor) T) []T {
	result := make([]T, 0, len(processors))
	for _, processor := range processors {
		result = append(result, getter(processor))
	}
	return result
}

func (processors Processors) GetProcessorIDs() []string {
	return getProcessorsField(processors, func(processor *Processor) string {
		return processor.ID
	})
}

func (processors Processors) GetTimescaleShardingIndices() []int32 {
	return getProcessorsField(processors, func(processor *Processor) int32 {
		return processor.TimescaleShardingIndex
	})
}

func (processors Processors) GetClickhouseShardingIndices() []int32 {
	return getProcessorsField(processors, func(processor *Processor) int32 {
		return processor.ClickhouseShardingIndex
	})
}

func (processors Processors) CheckTimescaleShardingIndicesConsistent() bool {
	if len(processors) == 0 {
		return true
	}
	var nowIdx int32 = -1
	indices := processors.GetTimescaleShardingIndices()
	for _, index := range indices {
		if nowIdx < 0 {
			nowIdx = index
		} else if nowIdx != index {
			return false
		}
	}
	return true
}

func (p *Processor) BeforeCreate(tx *gorm.DB) (err error) {
	if p.ID == "" {
		p.ID, err = gonanoid.GenerateID()
	}

	return err
}

func (p *Processor) ToPB(referencedProcessor *Processor) (*protos.Processor, error) {
	var pb *protos.Processor
	var err error
	if referencedProcessor != nil && referencedProcessor.ID != p.ID && p.VersionState == int32(protos.ProcessorVersionState_ACTIVE) {
		pb, err = referencedProcessor.ToPB(nil)
		if err != nil {
			return nil, err
		}

		// keep the original processor id and project id
		pb.ProcessorId = p.ID
		pb.ProjectId = p.ProjectID
		pb.Version = p.Version
		pb.ReferenceProjectId = referencedProcessor.ProjectID
		return pb, nil
	}

	var contractID = ""
	if p.ContractID != nil {
		contractID = *p.ContractID
	}
	networkOverrides := ParseNetworkOverrides(p.NetworkOverrides)

	var states []*protos.ChainState
	if states, err = utils.MapSlice(p.ChainStates, func(cs *ChainState) (*protos.ChainState, error) {
		return cs.ToPB()
	}); err != nil {
		return nil, err
	}
	ret := &protos.Processor{
		ProcessorId: p.ID,
		ProjectId:   p.ProjectID,
		Version:     p.Version,
		// sentio properties
		SdkVersion:             p.SdkVersion,
		CodeUrl:                p.CodeURL,
		Debug:                  p.Debug,
		TimescaleShardingIndex: p.TimescaleShardingIndex,
		ContractId:             contractID,
		NetworkOverrides:       networkOverrides,
		// subgraph properties
		VersionLabel: p.VersionLabel,
		IpfsHash:     p.IpfsHash,
		DebugFork:    p.DebugFork,
		// states
		VersionState:            protos.ProcessorVersionState(p.VersionState),
		ChainStates:             states,
		CreatedAt:               p.CreatedAt.Unix(),
		ClickhouseShardingIndex: p.ClickhouseShardingIndex,
		K8SClusterId:            p.K8sClusterID,
		EntitySchemaVersion:     p.EntitySchemaVersion,
		TimeseriesSchemaVersion: p.TimeseriesSchemaVersion,
		EventlogVersion:         p.EventlogVersion,
		DriverVersion:           p.DriverVersion,
		NumWorkers:              p.NumWorkers,
		Pause:                   p.Pause,
		PauseAt:                 timestamppb.New(p.PauseAt),
		PauseReason:             p.PauseReason,
		IsBinary:                p.Binary,
		ChainId:                 string(p.ChainID),
		RequiredChains:          []string(p.RequiredChains),
		CreateTxHash:            p.CreateTxHash,
		TablePattern:            string(p.TablePattern),
	}

	return ret, nil
}

func (p *Processor) FromPB(processor *protos.Processor) error {
	var err error
	p.ID = processor.ProcessorId
	p.ProjectID = processor.ProjectId
	p.Version = processor.Version
	p.EntitySchemaVersion = processor.EntitySchemaVersion
	p.TimeseriesSchemaVersion = processor.TimeseriesSchemaVersion

	// subgraph properties
	p.VersionLabel = processor.VersionLabel
	p.IpfsHash = processor.IpfsHash
	p.DebugFork = processor.DebugFork

	// sentio properties
	p.SdkVersion = processor.SdkVersion
	p.CodeURL = processor.CodeUrl
	p.Debug = processor.Debug
	p.TimescaleShardingIndex = processor.TimescaleShardingIndex
	p.CreatedAt = time.Unix(processor.CreatedAt, 0)
	p.ClickhouseShardingIndex = processor.ClickhouseShardingIndex
	p.K8sClusterID = processor.K8SClusterId
	p.NetworkOverrides = BuildNetworkOverrides(processor.NetworkOverrides)
	p.EventlogVersion = processor.EventlogVersion
	p.DriverVersion = processor.DriverVersion
	p.NumWorkers = processor.NumWorkers
	p.Binary = processor.IsBinary
	p.TablePattern = TablePattern(processor.TablePattern)

	// state
	if p.ChainStates, err = utils.MapSlice(
		processor.ChainStates, func(cs *protos.ChainState) (*ChainState, error) {
			chainState := &ChainState{}
			if err = chainState.FromPB(cs, processor.ProcessorId); err != nil {
				return nil, err
			}
			return chainState, nil
		}); err != nil {
		return err
	}
	if processor.ContractId != "" {
		// p.ContractID = new(int64)
		*p.ContractID = processor.ContractId
	}
	p.VersionState = int32(processor.VersionState.Number())
	p.RequiredChains = PgTextArray(processor.RequiredChains)
	return nil
}

func (p *Processor) IsRunningVersion() bool {
	if p.VersionState == int32(protos.ProcessorVersionState_ACTIVE) {
		return true
	}
	if p.VersionState == int32(protos.ProcessorVersionState_PENDING) {
		return true
	}
	return false
}

type HandlerStat map[string]int // key is handler type

type ChainState struct {
	gorm.Model
	ID                         string `gorm:"primaryKey"`
	ChainID                    string
	ProcessorID                string `gorm:"index"`
	Processor                  *Processor
	ProcessedBlockNumber       int64
	ProcessedTimestampMicros   int64
	ProcessedBlockHash         string
	InitialStartBlockNumber    int64
	EstimatedLatestBlockNumber int64 // The currently achievable latest, will not exceed the current latest nor the user-specified last
	LastBlockNumber            int64 // The user-specified last, may be greater than the current latest, 0 means +Inf

	// Trackers should be replaced by MeterState in the future.
	Trackers datatypes.JSON

	// The state for the meter.
	MeterState datatypes.JSON

	// The state for the indexer.
	// is a driver/common/CheckpointState object
	IndexerState datatypes.JSON

	// is a HandlerStat object
	HandlerStat datatypes.JSON

	ProcessedVersion int32
	// Use processor_service.proto ENUM value.
	State int32
	// Use set ErrorMessage if state is ERROR.
	ErrorRecord errors.ErrorRecord `gorm:"embedded;embeddedPrefix:error_"`

	// Used for checkpoint dynamic template creation.
	Templates string
}

func (cs *ChainState) ToPB() (*protos.ChainState, error) {
	var trackersBytes, indexerStateBytes, meterStateBytes, handlerStatBytes []byte
	var err error
	if trackersBytes, err = cs.Trackers.MarshalJSON(); err != nil {
		return nil, err
	}
	if meterStateBytes, err = cs.MeterState.MarshalJSON(); err != nil {
		return nil, err
	}
	if indexerStateBytes, err = cs.IndexerState.MarshalJSON(); err != nil {
		return nil, err
	}
	if handlerStatBytes, err = cs.HandlerStat.MarshalJSON(); err != nil {
		return nil, err
	}
	return &protos.ChainState{
		ChainId:                  cs.ChainID,
		ProcessedBlockNumber:     cs.ProcessedBlockNumber,
		ProcessedTimestampMicros: cs.ProcessedTimestampMicros,
		ProcessedBlockHash:       cs.ProcessedBlockHash,
		Trackers:                 string(trackersBytes),
		ProcessedVersion:         cs.ProcessedVersion,
		IndexerState:             string(indexerStateBytes),
		MeterState:               string(meterStateBytes),
		HandlerStat:              string(handlerStatBytes),
		Status: &protos.ChainState_Status{
			State:       protos.ChainState_Status_State(cs.State),
			ErrorRecord: cs.ErrorRecord.ToPB(),
		},
		UpdatedAt:                  timestamppb.New(cs.UpdatedAt),
		Templates:                  cs.Templates,
		InitialStartBlockNumber:    cs.InitialStartBlockNumber,
		EstimatedLatestBlockNumber: cs.EstimatedLatestBlockNumber,
		LastBlockNumber:            cs.LastBlockNumber,
	}, nil
}

func (cs *ChainState) FromPB(chainState *protos.ChainState, processorID string) error {
	if err := cs.Trackers.UnmarshalJSON([]byte(chainState.Trackers)); err != nil {
		return err
	}
	if err := cs.IndexerState.UnmarshalJSON([]byte(chainState.IndexerState)); err != nil {
		return err
	}
	if err := cs.MeterState.UnmarshalJSON([]byte(chainState.MeterState)); err != nil {
		return err
	}
	if err := cs.HandlerStat.UnmarshalJSON([]byte(chainState.HandlerStat)); err != nil {
		return err
	}
	cs.ID = fmt.Sprintf("%s_%s", processorID, chainState.ChainId)
	cs.ProcessorID = processorID
	cs.ChainID = chainState.ChainId
	cs.ProcessedBlockNumber = chainState.ProcessedBlockNumber
	cs.ProcessedTimestampMicros = chainState.ProcessedTimestampMicros
	cs.ProcessedBlockHash = chainState.ProcessedBlockHash
	cs.ProcessedVersion = chainState.ProcessedVersion
	cs.State = int32(chainState.Status.State)
	cs.ErrorRecord.FromPB(chainState.Status.ErrorRecord)
	cs.UpdatedAt = chainState.UpdatedAt.AsTime()
	cs.Templates = chainState.Templates
	cs.InitialStartBlockNumber = chainState.InitialStartBlockNumber
	cs.EstimatedLatestBlockNumber = chainState.EstimatedLatestBlockNumber
	cs.LastBlockNumber = chainState.LastBlockNumber
	return nil
}
