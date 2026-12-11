package types

import (
	"bytes"
	"io"
	"strconv"

	"github.com/fardream/go-bcs/bcs"
	"github.com/goccy/go-json"
	"github.com/pkg/errors"

	"sentioxyz/sentio-core/chain/sui/types/serde"
)

type SharedObject struct {
	ObjectID             ObjectID               `json:"objectId"`
	InitialSharedVersion Number                 `json:"initialSharedVersion"`
	Mutability           SharedObjectMutability `json:"mutable"`
}

// SharedObjectMutability mirrors upstream `SharedObjectMutability` (sui-types
// transaction.rs). It used to be a plain `bool`, but Sui turned it into an enum
// while keeping the first two variants binary-compatible with the old bool
// (0x00/0x01). A third variant (0x02, NonExclusiveWrite) now appears in
// settlement / system transactions, so a Go `bool` can no longer round-trip the
// BCS byte-for-byte.
//
// BCS: a plain Rust enum, i.e. a ULEB128 variant index; for the 3 variants here
// that is a single byte, matching how serde encodes this `uint8`.
//
// JSON: the json-rpc reply (and what we serve) collapses this back to a bool
// exactly as upstream sui-json-rpc-types does — only Mutable is reported as
// `true`; Immutable and NonExclusiveWrite are `false`. Because that mapping is
// lossy, the exact variant for the BCS re-encode is restored from the decoded
// raw transaction in DeriveAuxInformationFromBCSV1.
type SharedObjectMutability uint8

const (
	SharedObjectImmutable         SharedObjectMutability = 0
	SharedObjectMutable           SharedObjectMutability = 1
	SharedObjectNonExclusiveWrite SharedObjectMutability = 2
)

func (m SharedObjectMutability) MarshalJSON() ([]byte, error) {
	return json.Marshal(m == SharedObjectMutable)
}

func (m *SharedObjectMutability) UnmarshalJSON(b []byte) error {
	var mutable bool
	if err := json.Unmarshal(b, &mutable); err != nil {
		return err
	}
	if mutable {
		*m = SharedObjectMutable
	} else {
		*m = SharedObjectImmutable
	}
	return nil
}

type ObjectArg struct {
	ImmOrOwnedObject *ObjectRef
	SharedObject     *SharedObject
	Receiving        *ObjectRef
}

func (s *ObjectArg) IsBcsEnum() {}

// FundsWithdrawal mirrors upstream `FundsWithdrawalArg` (sui-types
// transaction.rs), the payload of `CallArg::FundsWithdrawal`. It is a *struct*
// of three nested enums — NOT an enum itself (an earlier version mis-modeled it
// as a 3-variant enum, which mis-aligned the rest of the BCS stream and either
// failed to decode or panicked on a bogus length-prefix). FundsWithdrawal is
// Sui-only; IOTA's CallArg has no such variant.
type FundsWithdrawal struct {
	Reservation  *Reservation
	TypeArg      *WithdrawalTypeArg
	WithdrawFrom *WithdrawFrom
}

// Reservation: enum { MaxAmountU64(u64) }.
type Reservation struct {
	MaxAmountU64 *uint64
}

func (r *Reservation) IsBcsEnum() {}

// WithdrawalTypeArg: enum { Balance(TypeTag) } — the type parameter T of the
// funds accumulator `Balance<T>` being withdrawn.
type WithdrawalTypeArg struct {
	Balance *TypeTag
}

func (w *WithdrawalTypeArg) IsBcsEnum() {}

// WithdrawFrom: enum { Sender, Sponsor, SenderAllowance, FrozenAddress }. The first two are unit
// variants; the other two carry a payload, so the json form of this field is a bare string for the
// first two and an object for the rest. SenderAllowance was enabled by Sui protocol 137 (the
// enable_allowances feature flag), FrozenAddress by 146 (enable_coin_regulation).
type WithdrawFrom struct {
	Sender          *struct{}
	Sponsor         *struct{}
	SenderAllowance *SenderAllowance
	FrozenAddress   *FrozenAddress
}

// SenderAllowance mirrors sui's WithdrawFrom::SenderAllowance (BCS variant 2): the address whose
// balance is debited and the allowance object authorizing the withdrawal. Both are 32 raw bytes
// in BCS (fixed arrays, no length prefix).
type SenderAllowance struct {
	Funder    Address  `json:"funder"`
	Allowance ObjectID `json:"allowance"`
}

// FrozenAddress mirrors sui's WithdrawFrom::FrozenAddress (BCS variant 3): the frozen address
// whose balance is seized and the seize authorization object owned by the sender. Both are 32 raw
// bytes in BCS (fixed arrays, no length prefix).
type FrozenAddress struct {
	SeizedFrom Address  `json:"seizedFrom"`
	SeizeAuth  ObjectID `json:"seizeAuth"`
}

func (w *WithdrawFrom) IsBcsEnum() {}

func (f *FundsWithdrawal) UnmarshalJSON(b []byte) error {
	payload := struct {
		Reservation struct {
			MaxAmountU64 string `json:"maxAmountU64"`
		} `json:"reservation"`
		TypeArg struct {
			Balance *TypeTag `json:"balance"`
		} `json:"typeArg"`
		WithdrawFrom json.RawMessage `json:"withdrawFrom"`
	}{}
	if err := json.Unmarshal(b, &payload); err != nil {
		return err
	}
	if payload.Reservation.MaxAmountU64 != "" {
		amount, err := strconv.ParseUint(payload.Reservation.MaxAmountU64, 10, 64)
		if err != nil {
			return errors.Wrapf(err, "invalid amount %q", payload.Reservation.MaxAmountU64)
		}
		f.Reservation = &Reservation{MaxAmountU64: &amount}
	}
	if payload.TypeArg.Balance != nil {
		f.TypeArg = &WithdrawalTypeArg{Balance: payload.TypeArg.Balance}
	}
	withdrawFrom, err := unmarshalWithdrawFrom(payload.WithdrawFrom)
	if err != nil {
		return err
	}
	f.WithdrawFrom = withdrawFrom
	return nil
}

// unmarshalWithdrawFrom accepts both json forms of the field: a bare string for the unit variants
// and an object for SenderAllowance and FrozenAddress.
func unmarshalWithdrawFrom(raw json.RawMessage) (*WithdrawFrom, error) {
	if !jsonFieldPresent(raw) {
		return nil, nil
	}
	if raw[0] == '"' {
		var name string
		if err := json.Unmarshal(raw, &name); err != nil {
			return nil, err
		}
		switch name {
		case "sender", "Sender":
			return &WithdrawFrom{Sender: &struct{}{}}, nil
		case "sponsor", "Sponsor":
			return &WithdrawFrom{Sponsor: &struct{}{}}, nil
		default:
			return nil, errors.Errorf("invalid withdrawFrom %q", name)
		}
	}
	var obj struct {
		SenderAllowance *SenderAllowance `json:"senderAllowance"`
		FrozenAddress   *FrozenAddress   `json:"frozenAddress"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	switch {
	case obj.SenderAllowance != nil && obj.FrozenAddress == nil:
		return &WithdrawFrom{SenderAllowance: obj.SenderAllowance}, nil
	case obj.FrozenAddress != nil && obj.SenderAllowance == nil:
		return &WithdrawFrom{FrozenAddress: obj.FrozenAddress}, nil
	default:
		return nil, errors.Errorf("invalid withdrawFrom %s", raw)
	}
}

func (f FundsWithdrawal) MarshalJSON() ([]byte, error) {
	r := map[string]any{"type": "fundsWithdrawal"}
	if f.Reservation != nil && f.Reservation.MaxAmountU64 != nil {
		r["reservation"] = map[string]any{
			"maxAmountU64": strconv.FormatUint(*f.Reservation.MaxAmountU64, 10),
		}
	}
	if f.TypeArg != nil && f.TypeArg.Balance != nil {
		r["typeArg"] = map[string]any{
			"balance": f.TypeArg.Balance,
		}
	}
	if f.WithdrawFrom != nil {
		switch {
		case f.WithdrawFrom.Sender != nil:
			r["withdrawFrom"] = "sender"
		case f.WithdrawFrom.Sponsor != nil:
			r["withdrawFrom"] = "sponsor"
		case f.WithdrawFrom.SenderAllowance != nil:
			r["withdrawFrom"] = map[string]any{"senderAllowance": f.WithdrawFrom.SenderAllowance}
		case f.WithdrawFrom.FrozenAddress != nil:
			r["withdrawFrom"] = map[string]any{"frozenAddress": f.WithdrawFrom.FrozenAddress}
		}
	}
	return json.Marshal(r)
}

// CallArg is a BCS enum whose variant 2 differs per chain: Sui's is FundsWithdrawal, IOTA's is
// TransactionDependency (the digest of a transaction that must have succeeded in the current
// epoch; no command may use the input). Hence the per-selector enumNum tags.
type CallArg struct {
	Pure                  *PureValue       `bcs:"enumNum[sui]=0,enumNum[iota]=0"`
	Object                *ObjectArg       `bcs:"enumNum[sui]=1,enumNum[iota]=1"`
	FundsWithdrawal       *FundsWithdrawal `bcs:"enumNum[sui]=2"`
	TransactionDependency *Digest          `bcs:"enumNum[iota]=2"`
}

// callArgTransactionDependencyJSON is the json-rpc shape of IotaCallArg::TransactionDependency.
type callArgTransactionDependencyJSON struct {
	Type   string `json:"type"`
	Digest Digest `json:"digest"`
}

type callArgObjectJSON struct {
	Type       string   `json:"type"`
	ObjectType string   `json:"objectType"`
	ObjectID   ObjectID `json:"objectId"`

	*ObjectRef
	*SharedObject
}

func (s *CallArg) UnmarshalJSON(data []byte) error {
	var j callArgObjectJSON
	err := json.Unmarshal(data, &j)
	if err != nil {
		return err
	}
	switch j.Type {
	case "pure":
		return json.Unmarshal(data, &s.Pure)
	case "object":
		s.Object = &ObjectArg{}
		switch j.ObjectType {
		case "immOrOwnedObject":
			return json.Unmarshal(data, &s.Object.ImmOrOwnedObject)
		case "sharedObject":
			return json.Unmarshal(data, &s.Object.SharedObject)
		case "receiving":
			return json.Unmarshal(data, &s.Object.Receiving)
		default:
			return errors.New("invalid call arg objectType")
		}
	case "fundsWithdrawal":
		s.FundsWithdrawal = &FundsWithdrawal{}
		return json.Unmarshal(data, s.FundsWithdrawal)
	case "transactionDependency":
		var dep callArgTransactionDependencyJSON
		if err := json.Unmarshal(data, &dep); err != nil {
			return err
		}
		s.TransactionDependency = &dep.Digest
		return nil
	default:
		return errors.Errorf("invalid call arg type %s", j.Type)
	}
}

func (s CallArg) MarshalJSON() ([]byte, error) {
	switch {
	case s.Pure != nil:
		return json.Marshal(s.Pure)
	case s.Object != nil:
		j := &callArgObjectJSON{
			Type:         "object",
			ObjectRef:    s.Object.ImmOrOwnedObject,
			SharedObject: s.Object.SharedObject,
			// TODO should we add receiving
		}
		switch {
		case s.Object.ImmOrOwnedObject != nil:
			j.ObjectType = "immOrOwnedObject"
			j.ObjectID = s.Object.ImmOrOwnedObject.ObjectID
		case s.Object.SharedObject != nil:
			j.ObjectType = "sharedObject"
			j.ObjectID = s.Object.SharedObject.ObjectID
		case s.Object.Receiving != nil:
			j.ObjectType = "receiving"
			j.ObjectID = s.Object.Receiving.ObjectID
		}
		return json.Marshal(j)
	case s.FundsWithdrawal != nil:
		return json.Marshal(s.FundsWithdrawal)
	case s.TransactionDependency != nil:
		return json.Marshal(callArgTransactionDependencyJSON{"transactionDependency", *s.TransactionDependency})
	default:
		panic(errors.New("invalid CallArg"))
	}
}

func (s *CallArg) IsBcsEnum() {}

type TransactionExpiration struct {
	None        *struct{}
	Epoch       *uint64
	ValidDuring *ValidDuring
	Validity    *Validity
}

// ValidDuring mirrors sui's TransactionExpiration::ValidDuring (BCS variant 2).
// Field order/types match sui-types/src/transaction.rs:
//
//	ValidDuring {
//	    min_epoch: Option<EpochId>, max_epoch: Option<EpochId>,
//	    min_timestamp: Option<u64>, max_timestamp: Option<u64>,
//	    chain: ChainIdentifier, nonce: u32,
//	}
//
// ChainIdentifier wraps a CheckpointDigest(Digest([u8;32])) whose
// `#[serde_as(as = "Readable<Base58, Bytes>")]` makes BCS length-prefix the
// 32 bytes (serialize_bytes), so Chain is encoded as ULEB128(len)+bytes.
type ValidDuring struct {
	MinEpoch     *uint64 `bcs:"optional"`
	MaxEpoch     *uint64 `bcs:"optional"`
	MinTimestamp *uint64 `bcs:"optional"`
	MaxTimestamp *uint64 `bcs:"optional"`
	Chain        []byte
	Nonce        uint32
}

// Validity mirrors sui's TransactionExpiration::Validity (BCS variant 3): the
// ValidDuring fields followed by `allowed_proposers: Option<AllowedProposers>`.
// Sui testnet started producing it at checkpoint 384489661 (2026-09-16).
type Validity struct {
	ValidDuring
	AllowedProposers *AllowedProposers `bcs:"optional"`
}

// AllowedProposers mirrors sui's AllowedProposers { epoch: EpochId, proposers: Vec<u32> }.
type AllowedProposers struct {
	Epoch     uint64
	Proposers []uint32
}

func (s TransactionExpiration) MarshalBCS() ([]byte, error) {
	buf := bytes.NewBuffer(nil)
	var payload any
	switch {
	case s.None != nil:
		buf.Write(bcs.ULEB128Encode(0))
	case s.Epoch != nil:
		buf.Write(bcs.ULEB128Encode(1))
		payload = s.Epoch
	case s.ValidDuring != nil:
		buf.Write(bcs.ULEB128Encode(2))
		payload = s.ValidDuring
	case s.Validity != nil:
		buf.Write(bcs.ULEB128Encode(3))
		payload = s.Validity
	default:
		panic(errors.New("invalid TransactionExpiration"))
	}
	if payload == nil {
		return buf.Bytes(), nil
	}
	if err := serde.Encode(buf, payload); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *TransactionExpiration) UnmarshalBCS(r io.Reader) (int, error) {
	enumID, _, err := bcs.ULEB128Decode[int](r)
	if err != nil {
		return 0, err
	}
	switch enumID {
	case 0:
		s.None = &struct{}{}
		return 0, nil
	case 1:
		s.Epoch = new(uint64)
		return 0, serde.Decode(r, s.Epoch)
	case 2:
		s.ValidDuring = &ValidDuring{}
		return 0, serde.Decode(r, s.ValidDuring)
	case 3:
		s.Validity = &Validity{}
		return 0, serde.Decode(r, s.Validity)
	default:
		return 0, errors.Errorf("unknown TransactionExpiration variant %d", enumID)
	}
}

type GasData struct {
	Payment []ObjectRefLegacy `json:"payment"`
	Owner   Address           `json:"owner"`
	Price   Number            `json:"price"`
	Budget  Number            `json:"budget"`
}

type Genesis struct {
}

type SystemPackage struct {
	SequenceNumber Number
	Modules        [][]byte
	Dependencies   []ObjectID
}

type ChangeEpoch struct {
	Epoch                   Number          `json:"epoch"`
	ProtocolVersion         Number          `json:"-"`
	StorageCharge           Number          `json:"storage_charge"`
	ComputationCharge       Number          `json:"computation_charge"`
	StorageRebate           Number          `json:"storage_rebate"`
	NonRefundableStorageFee Number          `json:"-"`
	EpochStartTimestampMs   Number          `json:"epoch_start_timestamp_ms"`
	SystemPackages          []SystemPackage `json:"-"`
}

// ChangeEpochV2/V3/V4 are IOTA's end-of-epoch change-epoch payloads (variants 1,
// 2, 3 of EndOfEpochTransactionKind). Field order matches the IOTA staged BCS
// layout (iota-core/tests/staged/iota.yaml). protocol_version,
// non_refundable_storage_fee, system_packages and adjust_rewards_by_score are not
// in the json reply and are derived from the decoded BCS (DeriveAux).
//
// IOTA's json-rpc collapses all three into a single "ChangeEpochV2" kind with
// optional eligible_active_validators/scores, so EndOfEpochTransactionSingle's
// UnmarshalJSON disambiguates V2/V3/V4 by which of those fields are present.
type ChangeEpochV2 struct {
	Epoch                   Number          `json:"epoch"`
	ProtocolVersion         Number          `json:"-"`
	StorageCharge           Number          `json:"storage_charge"`
	ComputationCharge       Number          `json:"computation_charge"`
	ComputationChargeBurned Number          `json:"computation_charge_burned"`
	StorageRebate           Number          `json:"storage_rebate"`
	NonRefundableStorageFee Number          `json:"-"`
	EpochStartTimestampMs   Number          `json:"epoch_start_timestamp_ms"`
	SystemPackages          []SystemPackage `json:"-"`
}

type ChangeEpochV3 struct {
	Epoch                    Number          `json:"epoch"`
	ProtocolVersion          Number          `json:"-"`
	StorageCharge            Number          `json:"storage_charge"`
	ComputationCharge        Number          `json:"computation_charge"`
	ComputationChargeBurned  Number          `json:"computation_charge_burned"`
	StorageRebate            Number          `json:"storage_rebate"`
	NonRefundableStorageFee  Number          `json:"-"`
	EpochStartTimestampMs    Number          `json:"epoch_start_timestamp_ms"`
	SystemPackages           []SystemPackage `json:"-"`
	EligibleActiveValidators []Number        `json:"eligible_active_validators"`
}

type ChangeEpochV4 struct {
	Epoch                    Number          `json:"epoch"`
	ProtocolVersion          Number          `json:"-"`
	StorageCharge            Number          `json:"storage_charge"`
	ComputationCharge        Number          `json:"computation_charge"`
	ComputationChargeBurned  Number          `json:"computation_charge_burned"`
	StorageRebate            Number          `json:"storage_rebate"`
	NonRefundableStorageFee  Number          `json:"-"`
	EpochStartTimestampMs    Number          `json:"epoch_start_timestamp_ms"`
	SystemPackages           []SystemPackage `json:"-"`
	EligibleActiveValidators []Number        `json:"eligible_active_validators"`
	Scores                   []Number        `json:"scores"`
	AdjustRewardsByScore     bool            `json:"-"`
}

type ConsensusCommitPrologue struct {
	Epoch             Number `json:"epoch"`
	Round             Number `json:"round"`
	CommitTimestampMs Number `json:"commit_timestamp_ms"`
}

// ConsensusCommitPrologueV1 is IOTA's consensus commit prologue (TransactionKind
// variant index 2 on IOTA). Its layout matches Sui's V3 (sub_dag_index Option,
// consensus_commit_digest, consensus_determined_version_assignments) but it has
// NO additional_state_digest. Sui has no "ConsensusCommitPrologueV1" kind name.
type ConsensusCommitPrologueV1 struct {
	Epoch                                 Number                                 `json:"epoch"`
	Round                                 Number                                 `json:"round"`
	SubDagIndex                           *Number                                `json:"sub_dag_index" bcs:"optional"`
	CommitTimestampMs                     Number                                 `json:"commit_timestamp_ms"`
	ConsensusCommitDigest                 Digest                                 `json:"consensus_commit_digest"`
	ConsensusDeterminedVersionAssignments *ConsensusDeterminedVersionAssignments `json:"consensus_determined_version_assignments"`
}

type ConsensusCommitPrologueV2 struct {
	Epoch                 Number `json:"epoch"`
	Round                 Number `json:"round"`
	CommitTimestampMs     Number `json:"commit_timestamp_ms"`
	ConsensusCommitDigest Digest `json:"consensus_commit_digest"`
}

type ConsensusCommitPrologueV3 struct {
	Epoch                                 Number                                 `json:"epoch"`
	Round                                 Number                                 `json:"round"`
	SubDagIndex                           *Number                                `json:"sub_dag_index" bcs:"optional"`
	CommitTimestampMs                     Number                                 `json:"commit_timestamp_ms"`
	ConsensusCommitDigest                 Digest                                 `json:"consensus_commit_digest"`
	ConsensusDeterminedVersionAssignments *ConsensusDeterminedVersionAssignments `json:"consensus_determined_version_assignments"`
}

type ConsensusCommitPrologueV4 struct {
	Epoch                                 Number                                 `json:"epoch"`
	Round                                 Number                                 `json:"round"`
	SubDagIndex                           *Number                                `json:"sub_dag_index" bcs:"optional"`
	CommitTimestampMs                     Number                                 `json:"commit_timestamp_ms"`
	ConsensusCommitDigest                 Digest                                 `json:"consensus_commit_digest"`
	ConsensusDeterminedVersionAssignments *ConsensusDeterminedVersionAssignments `json:"consensus_determined_version_assignments"`
	AdditionalStateDigest                 Digest                                 `json:"additional_state_digest"`
}

// ConsensusDeterminedVersionAssignments is a BCS enum carrying shared-object
// version assignments for transactions cancelled by consensus. Sui has two
// variants (CanceledTransactions=0, CanceledTransactionsV2=1); IOTA has only the
// first (index 0). In json-rpc the variant key is spelled "Cancelled" (double l)
// even though the Rust type spells it "Canceled"; UnmarshalJSON accepts both.
type ConsensusDeterminedVersionAssignments struct {
	CanceledTransactions   *CanceledTransactions   `bcs:"enumNum[sui]=0,enumNum[iota]=0"`
	CanceledTransactionsV2 *CanceledTransactionsV2 `bcs:"enumNum[sui]=1"`
}

func (s *ConsensusDeterminedVersionAssignments) IsBcsEnum() {}

// CanceledTransactions wraps the single tuple field of the variant (Vec<CanceledTransaction>);
// a one-field struct encodes identically to the bare field in BCS.
type CanceledTransactions struct {
	Transactions []CanceledTransaction
}

type CanceledTransaction struct {
	TxDigest           Digest
	VersionAssignments []VersionAssignment
}

type VersionAssignment struct {
	ObjectID ObjectID
	Version  Number
}

type CanceledTransactionsV2 struct {
	Transactions []CanceledTransactionV2
}

type CanceledTransactionV2 struct {
	TxDigest           Digest
	VersionAssignments []VersionAssignmentV2
}

type VersionAssignmentV2 struct {
	ObjectID     ObjectID
	StartVersion Number
	Version      Number
}

// The json-rpc encodes these consensus version-assignment types as positional
// tuples (mirroring their Rust tuple/struct shapes), not json objects, so each
// needs explicit (un)marshalling:
//   - VersionAssignment   : [objectId, version]
//   - CanceledTransaction : [txDigest, [VersionAssignment...]]
//   - VersionAssignmentV2 : [[objectId, startVersion], version]
//   - CanceledTransactionV2: [txDigest, [VersionAssignmentV2...]]
// (BCS is unaffected — these stay field-position structs there, and a nested
// tuple is BCS-equivalent to the flattened fields.)

func (v VersionAssignment) MarshalJSON() ([]byte, error) {
	// Versions are emitted as bare json numbers (BigInt), not Number's quoted
	// string form, to match the json-rpc reply.
	return json.Marshal([]any{v.ObjectID, v.Version.BigInt()})
}

func (v *VersionAssignment) UnmarshalJSON(b []byte) error {
	var t []json.RawMessage
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	if len(t) != 2 {
		return errors.Errorf("VersionAssignment expects [objectId, version], got %s", b)
	}
	if err := json.Unmarshal(t[0], &v.ObjectID); err != nil {
		return err
	}
	return json.Unmarshal(t[1], &v.Version)
}

func (c CanceledTransaction) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{c.TxDigest, c.VersionAssignments})
}

func (c *CanceledTransaction) UnmarshalJSON(b []byte) error {
	var t []json.RawMessage
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	if len(t) != 2 {
		return errors.Errorf("CanceledTransaction expects [txDigest, versionAssignments], got %s", b)
	}
	if err := json.Unmarshal(t[0], &c.TxDigest); err != nil {
		return err
	}
	return json.Unmarshal(t[1], &c.VersionAssignments)
}

func (v VersionAssignmentV2) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{[]any{v.ObjectID, v.StartVersion.BigInt()}, v.Version.BigInt()})
}

func (v *VersionAssignmentV2) UnmarshalJSON(b []byte) error {
	var t []json.RawMessage
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	if len(t) != 2 {
		return errors.Errorf("VersionAssignmentV2 expects [[objectId, startVersion], version], got %s", b)
	}
	var inner []json.RawMessage
	if err := json.Unmarshal(t[0], &inner); err != nil {
		return err
	}
	if len(inner) != 2 {
		return errors.Errorf("VersionAssignmentV2 inner expects [objectId, startVersion], got %s", t[0])
	}
	if err := json.Unmarshal(inner[0], &v.ObjectID); err != nil {
		return err
	}
	if err := json.Unmarshal(inner[1], &v.StartVersion); err != nil {
		return err
	}
	return json.Unmarshal(t[1], &v.Version)
}

func (c CanceledTransactionV2) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{c.TxDigest, c.VersionAssignments})
}

func (c *CanceledTransactionV2) UnmarshalJSON(b []byte) error {
	var t []json.RawMessage
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	if len(t) != 2 {
		return errors.Errorf("CanceledTransactionV2 expects [txDigest, versionAssignments], got %s", b)
	}
	if err := json.Unmarshal(t[0], &c.TxDigest); err != nil {
		return err
	}
	return json.Unmarshal(t[1], &c.VersionAssignments)
}

func (s *ConsensusDeterminedVersionAssignments) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	for k, v := range m {
		switch k {
		case "CancelledTransactions", "CanceledTransactions":
			var arr []CanceledTransaction
			if err := json.Unmarshal(v, &arr); err != nil {
				return err
			}
			s.CanceledTransactions = &CanceledTransactions{Transactions: arr}
			return nil
		case "CancelledTransactionsV2", "CanceledTransactionsV2":
			var arr []CanceledTransactionV2
			if err := json.Unmarshal(v, &arr); err != nil {
				return err
			}
			s.CanceledTransactionsV2 = &CanceledTransactionsV2{Transactions: arr}
			return nil
		}
	}
	return errors.Errorf("unknown ConsensusDeterminedVersionAssignments variant in %s", string(data))
}

func (s ConsensusDeterminedVersionAssignments) MarshalJSON() ([]byte, error) {
	switch {
	case s.CanceledTransactions != nil:
		return json.Marshal(map[string]any{"CancelledTransactions": s.CanceledTransactions.Transactions})
	case s.CanceledTransactionsV2 != nil:
		return json.Marshal(map[string]any{"CancelledTransactionsV2": s.CanceledTransactionsV2.Transactions})
	default:
		return []byte("null"), nil
	}
}

type ProgrammableTransaction struct {
	Inputs   []CallArg `json:"inputs"`
	Commands []Command `json:"transactions"`
}

type ActiveJwk struct {
	JwkID struct {
		Iss string `json:"iss"`
		Kid string `json:"kid"`
	} `json:"jwk_id"`
	Jwk struct {
		Kty string `json:"kty"`
		E   string `json:"e"`
		N   string `json:"n"`
		Alg string `json:"alg"`
	} `json:"jwk"`
	Epoch Number `json:"epoch"`
}

type AuthenticatorStateUpdate struct {
	Epoch                                Number      `json:"epoch"`
	Round                                Number      `json:"round"`
	NewActiveJwks                        []ActiveJwk `json:"new_active_jwks"`
	AuthenticatorObjInitialSharedVersion uint64      `json:"-"`
}

type AuthenticatorStateExpire struct {
	MinEpoch                             Number `json:"min_epoch"`
	AuthenticatorObjInitialSharedVersion uint64 `json:"-"`
}

// EndOfEpochTransactionSingle is the EndOfEpochTransactionKind enum. Variant
// indices and payloads follow the authoritative BCS layout (sui-types staged
// snapshot), NOT the Go field order. Several variants are units in the json-rpc
// reply but carry a BCS payload (StoreExecutionTimeObservations,
// WriteAccumulatorStorageCost) — those payloads are json:"-" and derived from
// the decoded BCS. IOTA uses different ChangeEpoch payloads (V2/V3/V4).
// See https://docs.sui.io/sui-api-ref#suiendofepochtransactionkind
type EndOfEpochTransactionSingle struct {
	ChangeEpoch                     *ChangeEpoch                     `bcs:"enumNum[sui]=0"`
	AuthenticatorStateCreate        *struct{}                        `bcs:"enumNum[sui]=1"`
	AuthenticatorStateExpire        *AuthenticatorStateExpire        `bcs:"enumNum[sui]=2"`
	RandomnessStateCreate           *struct{}                        `bcs:"enumNum[sui]=3"`
	CoinDenyListStateCreate         *struct{}                        `bcs:"enumNum[sui]=4"`
	BridgeStateCreate               *Digest                          `bcs:"enumNum[sui]=5"` // ChainIdentifier
	BridgeCommitteeUpdate           *uint64                          `bcs:"enumNum[sui]=6"` // BridgeCommitteeInit(SequenceNumber)
	StoreExecutionTimeObservations  *StoredExecutionTimeObservations `bcs:"enumNum[sui]=7"`
	AccumulatorRootCreate           *struct{}                        `bcs:"enumNum[sui]=8"`
	CoinRegistryCreate              *struct{}                        `bcs:"enumNum[sui]=9"`
	DisplayRegistryCreate           *struct{}                        `bcs:"enumNum[sui]=10"`
	AddressAliasStateCreate         *struct{}                        `bcs:"enumNum[sui]=11"`
	WriteAccumulatorStorageCost     *WriteAccumulatorStorageCost     `bcs:"enumNum[sui]=12"`
	ForwardingAddressRegistryCreate *struct{}                        `bcs:"enumNum[sui]=13"`
	FreezeListCreate                *struct{}                        `bcs:"enumNum[sui]=14"`
	// IOTA's EndOfEpochTransactionKind ChangeEpoch payloads (V2/V3/V4 at iota
	// variants 1/2/3); ChangeEpoch differs from Sui's so it is sui-only above.
	ChangeEpochV2 *ChangeEpochV2 `bcs:"enumNum[iota]=1"`
	ChangeEpochV3 *ChangeEpochV3 `bcs:"enumNum[iota]=2"`
	ChangeEpochV4 *ChangeEpochV4 `bcs:"enumNum[iota]=3"`
	// TransactionDenyRulesCreate (iota variant 4) is a unit: it creates the transaction deny rules
	// object, once, in the end-of-epoch transaction that moves IOTA to the P-COOL flow.
	TransactionDenyRulesCreate *struct{} `bcs:"enumNum[iota]=4"`
}

// StoredExecutionTimeObservations is the BCS payload of the
// StoreExecutionTimeObservations end-of-epoch variant. The json-rpc reply
// reports the variant as a bare string with no data, so the payload is json:"-"
// and derived from the decoded BCS. Layout: enum { V1(Vec<(ExecutionTimeObservationKey,
// Vec<(AuthorityPublicKeyBytes, Duration)>)>) }.
type StoredExecutionTimeObservations struct {
	V1 *StoredExecutionTimeObservationsV1 `json:"-"`
}

func (*StoredExecutionTimeObservations) IsBcsEnum() {}

type StoredExecutionTimeObservationsV1 struct {
	Observations []ExecutionTimeObservation
}

type ExecutionTimeObservation struct {
	Key          *ExecutionTimeObservationKey
	Observations []ValidatorDurationObservation
}

type ValidatorDurationObservation struct {
	Authority []byte // AuthorityPublicKeyBytes: length-prefixed bytes
	Duration  Duration
}

type Duration struct {
	Secs  uint64
	Nanos uint32
}

type ExecutionTimeObservationKey struct {
	MoveEntryPoint  *MoveEntryPoint `bcs:"enumNum[sui]=0"`
	TransferObjects *struct{}       `bcs:"enumNum[sui]=1"`
	SplitCoins      *struct{}       `bcs:"enumNum[sui]=2"`
	MergeCoins      *struct{}       `bcs:"enumNum[sui]=3"`
	Publish         *struct{}       `bcs:"enumNum[sui]=4"`
	MakeMoveVec     *struct{}       `bcs:"enumNum[sui]=5"`
	Upgrade         *struct{}       `bcs:"enumNum[sui]=6"`
}

func (*ExecutionTimeObservationKey) IsBcsEnum() {}

type MoveEntryPoint struct {
	Package       ObjectID
	Module        string
	Function      string
	TypeArguments []TypeTag // TypeInput shares TypeTag's BCS layout
}

// WriteAccumulatorStorageCost is the BCS payload of the
// WriteAccumulatorStorageCost end-of-epoch variant (a json-rpc unit variant),
// derived from BCS.
type WriteAccumulatorStorageCost struct {
	StorageCost Number `json:"-"`
}

func (s *EndOfEpochTransactionSingle) IsBcsEnum() {}

// jsonFieldPresent reports whether a captured json.RawMessage corresponds to a
// field that was present and non-null in the source object.
func jsonFieldPresent(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func (s EndOfEpochTransactionSingle) buildRawStruct() any {
	var j interface{}
	switch {
	case s.AuthenticatorStateCreate != nil:
		j = "AuthenticatorStateCreate"
	case s.RandomnessStateCreate != nil:
		j = "RandomnessStateCreate"
	case s.CoinDenyListStateCreate != nil:
		j = "CoinDenyListStateCreate"
	case s.StoreExecutionTimeObservations != nil:
		j = "StoreExecutionTimeObservations"
	case s.AccumulatorRootCreate != nil:
		j = "AccumulatorRootCreate"
	case s.CoinRegistryCreate != nil:
		j = "CoinRegistryCreate"
	case s.DisplayRegistryCreate != nil:
		j = "DisplayRegistryCreate"
	case s.AddressAliasStateCreate != nil:
		j = "AddressAliasStateCreate"
	case s.WriteAccumulatorStorageCost != nil:
		j = "WriteAccumulatorStorageCost"
	case s.ForwardingAddressRegistryCreate != nil:
		j = "ForwardingAddressRegistryCreate"
	case s.FreezeListCreate != nil:
		j = "FreezeListCreate"
	case s.TransactionDenyRulesCreate != nil:
		j = "TransactionDenyRulesCreate"
	case s.ChangeEpoch != nil:
		j = &struct {
			ChangeEpoch *ChangeEpoch `json:"ChangeEpoch"`
		}{
			ChangeEpoch: s.ChangeEpoch,
		}
	case s.ChangeEpochV2 != nil:
		j = &struct {
			ChangeEpochV2 *ChangeEpochV2 `json:"ChangeEpochV2"`
		}{
			ChangeEpochV2: s.ChangeEpochV2,
		}
	case s.ChangeEpochV3 != nil:
		// IOTA json-rpc reports V3 under the "ChangeEpochV2" kind name.
		j = &struct {
			ChangeEpochV3 *ChangeEpochV3 `json:"ChangeEpochV2"`
		}{
			ChangeEpochV3: s.ChangeEpochV3,
		}
	case s.ChangeEpochV4 != nil:
		// IOTA json-rpc reports V4 under the "ChangeEpochV2" kind name.
		j = &struct {
			ChangeEpochV4 *ChangeEpochV4 `json:"ChangeEpochV2"`
		}{
			ChangeEpochV4: s.ChangeEpochV4,
		}
	case s.AuthenticatorStateExpire != nil:
		j = &struct {
			AuthenticatorStateExpire *AuthenticatorStateExpire `json:"AuthenticatorStateExpire"`
		}{
			AuthenticatorStateExpire: s.AuthenticatorStateExpire,
		}
	case s.BridgeStateCreate != nil:
		j = &struct {
			BridgeStateCreate Digest `json:"BridgeStateCreate"`
		}{
			BridgeStateCreate: *s.BridgeStateCreate,
		}
	case s.BridgeCommitteeUpdate != nil:
		j = &struct {
			BridgeCommitteeUpdate uint64 `json:"BridgeCommitteeUpdate"`
		}{
			BridgeCommitteeUpdate: *s.BridgeCommitteeUpdate,
		}
	}
	return j
}

func (s EndOfEpochTransactionSingle) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.buildRawStruct())
}

func (s *EndOfEpochTransactionSingle) UnmarshalJSON(data []byte) error {
	if data[0] == '"' {
		var str string
		_ = json.Unmarshal(data, &str)
		switch str {
		case "AuthenticatorStateCreate":
			s.AuthenticatorStateCreate = &struct{}{}
		case "RandomnessStateCreate":
			s.RandomnessStateCreate = &struct{}{}
		case "CoinDenyListStateCreate":
			s.CoinDenyListStateCreate = &struct{}{}
		case "StoreExecutionTimeObservations":
			// payload is not in json; DeriveAux fills it from the decoded BCS.
			s.StoreExecutionTimeObservations = &StoredExecutionTimeObservations{}
		case "AccumulatorRootCreate":
			s.AccumulatorRootCreate = &struct{}{}
		case "CoinRegistryCreate":
			s.CoinRegistryCreate = &struct{}{}
		case "DisplayRegistryCreate":
			s.DisplayRegistryCreate = &struct{}{}
		case "AddressAliasStateCreate":
			s.AddressAliasStateCreate = &struct{}{}
		case "WriteAccumulatorStorageCost":
			// payload is not in json; DeriveAux fills it from the decoded BCS.
			s.WriteAccumulatorStorageCost = &WriteAccumulatorStorageCost{}
		case "ForwardingAddressRegistryCreate":
			s.ForwardingAddressRegistryCreate = &struct{}{}
		case "FreezeListCreate":
			s.FreezeListCreate = &struct{}{}
		case "TransactionDenyRulesCreate":
			s.TransactionDenyRulesCreate = &struct{}{}
		default:
			return errors.Errorf("invalid EndOfEpochTransactionSingle %q", str)
		}
		return nil
	}
	var j struct {
		ChangeEpoch              *ChangeEpoch              `json:"ChangeEpoch"`
		ChangeEpochV2            json.RawMessage           `json:"ChangeEpochV2"`
		AuthenticatorStateExpire *AuthenticatorStateExpire `json:"AuthenticatorStateExpire"`
		BridgeStateCreate        *Digest                   `json:"BridgeStateCreate"`
		BridgeCommitteeUpdate    *uint64                   `json:"BridgeCommitteeUpdate"`
	}
	err := json.Unmarshal(data, &j)
	if err != nil {
		return err
	}
	switch {
	case j.ChangeEpoch != nil:
		s.ChangeEpoch = j.ChangeEpoch
	case jsonFieldPresent(j.ChangeEpochV2):
		// IOTA json-rpc reports BCS ChangeEpoch V2/V3/V4 all under the single
		// "ChangeEpochV2" kind, distinguished by which optional fields appear:
		// scores => V4, eligible_active_validators only => V3, neither => V2.
		var probe struct {
			Eligible json.RawMessage `json:"eligible_active_validators"`
			Scores   json.RawMessage `json:"scores"`
		}
		if err := json.Unmarshal(j.ChangeEpochV2, &probe); err != nil {
			return err
		}
		switch {
		case jsonFieldPresent(probe.Scores):
			s.ChangeEpochV4 = &ChangeEpochV4{}
			return json.Unmarshal(j.ChangeEpochV2, s.ChangeEpochV4)
		case jsonFieldPresent(probe.Eligible):
			s.ChangeEpochV3 = &ChangeEpochV3{}
			return json.Unmarshal(j.ChangeEpochV2, s.ChangeEpochV3)
		default:
			s.ChangeEpochV2 = &ChangeEpochV2{}
			return json.Unmarshal(j.ChangeEpochV2, s.ChangeEpochV2)
		}
	case j.AuthenticatorStateExpire != nil:
		s.AuthenticatorStateExpire = j.AuthenticatorStateExpire
	case j.BridgeStateCreate != nil:
		s.BridgeStateCreate = j.BridgeStateCreate
	case j.BridgeCommitteeUpdate != nil:
		s.BridgeCommitteeUpdate = j.BridgeCommitteeUpdate
	default:
		return errors.New("invalid EndOfEpochTransactionSingle")
	}
	return nil
}

type EndOfEpochTransaction struct {
	Transactions []EndOfEpochTransactionSingle `json:"transactions"`
}

// RandomnessStateUpdate mirrors sui/iota RandomnessStateUpdate. Field order/types
// match sui-types/src/transaction.rs (and the IOTA equivalent):
//
//	RandomnessStateUpdate {
//	    epoch: u64, randomness_round: u64, random_bytes: Vec<u8>,
//	    randomness_obj_initial_shared_version: SequenceNumber,
//	}
//
// randomness_obj_initial_shared_version is not part of the json-rpc reply, so it
// is derived from the decoded BCS (DeriveAuxInformationFromBCSV1).
type RandomnessStateUpdate struct {
	Epoch                             Number     `json:"epoch"`
	RandomnessRound                   Number     `json:"randomness_round"`
	RandomBytes                       Uint8Slice `json:"random_bytes"`
	RandomnessObjInitialSharedVersion uint64     `json:"-"`
}

// TransactionDenyRulesUpdate is IOTA's TransactionKind variant 6: a system transaction applying
// an add/remove delta to the on-chain transaction deny rules (the switch states are absolute).
// Field order follows the iota-core staged snapshot. deny_rules_obj_initial_shared_version is
// not part of the json-rpc reply, so it is derived from the decoded BCS
// (DeriveAuxInformationFromBCSV1).
type TransactionDenyRulesUpdate struct {
	Epoch                            Number     `json:"epoch"`
	Round                            Number     `json:"round"`
	AddedAddresses                   []Address  `json:"added_addresses"`
	RemovedAddresses                 []Address  `json:"removed_addresses"`
	AddedObjects                     []ObjectID `json:"added_objects"`
	RemovedObjects                   []ObjectID `json:"removed_objects"`
	AddedPackages                    []ObjectID `json:"added_packages"`
	RemovedPackages                  []ObjectID `json:"removed_packages"`
	PackagePublishDisabled           bool       `json:"package_publish_disabled"`
	PackageUpgradeDisabled           bool       `json:"package_upgrade_disabled"`
	SharedObjectDisabled             bool       `json:"shared_object_disabled"`
	UserTransactionDisabled          bool       `json:"user_transaction_disabled"`
	ReceivingObjectsDisabled         bool       `json:"receiving_objects_disabled"`
	MoveAuthenticatorDisabled        bool       `json:"move_authenticator_disabled"`
	DenyRulesObjInitialSharedVersion uint64     `json:"-"`
}

// ClaimAccountTransaction is IOTA's TransactionKind variant 7: a user transaction that claims
// the sender's address as an account object. The BCS field is named `kind`; the json-rpc reply
// calls it `account_kind`.
type ClaimAccountTransaction struct {
	AccountKind *AccountClaimKind `json:"account_kind"`
}

// AccountClaimKind is the BCS enum of account types a ClaimAccount transaction can create. The
// json-rpc reply tags it internally: {"type":"smartAccount", ...SmartAccountClaim fields}.
type AccountClaimKind struct {
	SmartAccount *SmartAccountClaim
}

func (*AccountClaimKind) IsBcsEnum() {}

// SmartAccountClaim carries the signature scheme flag and the raw public key (no flag prefix) of
// the claimed address.
type SmartAccountClaim struct {
	PublicKeyScheme   uint8      `json:"public_key_scheme"`
	PublicKeyRawBytes Base64Data `json:"public_key_raw_bytes"`
}

// accountClaimKindJSON is the internally tagged shape shared by the json and structpb forms.
type accountClaimKindJSON struct {
	Type string `json:"type"`
	*SmartAccountClaim
}

func (s AccountClaimKind) buildRawStruct() (*accountClaimKindJSON, error) {
	if s.SmartAccount == nil {
		return nil, errors.New("invalid AccountClaimKind")
	}
	return &accountClaimKindJSON{Type: "smartAccount", SmartAccountClaim: s.SmartAccount}, nil
}

func (s AccountClaimKind) MarshalJSON() ([]byte, error) {
	j, err := s.buildRawStruct()
	if err != nil {
		return nil, err
	}
	return json.Marshal(j)
}

func (s *AccountClaimKind) UnmarshalJSON(data []byte) error {
	var j struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &j); err != nil {
		return err
	}
	if j.Type != "smartAccount" {
		return errors.Errorf("invalid AccountClaimKind type %q", j.Type)
	}
	s.SmartAccount = &SmartAccountClaim{}
	return json.Unmarshal(data, s.SmartAccount)
}

// TransactionKind is a BCS enum whose variant indices differ between Sui and
// IOTA, so each field carries per-selector enumNum tags rather than relying on
// Go field position. See bcs_enum_selector_design.md for the full index table.
// Sui:  0 Programmable, 1 ChangeEpoch, 2 Genesis, 3 ConsensusCommitPrologue(V1),
//
//	4 AuthenticatorStateUpdate, 5 EndOfEpoch, 6 RandomnessStateUpdate,
//	7 CCPv2, 8 CCPv3, 9 CCPv4, 10 ProgrammableSystemTransaction.
//
// IOTA: 0 Programmable, 1 Genesis, 2 ConsensusCommitPrologueV1,
//
//	3 AuthenticatorStateUpdateV1(deprecated), 4 EndOfEpoch, 5 RandomnessStateUpdate,
//	6 TransactionDenyRulesUpdate, 7 ClaimAccount.
//
// IOTA-only / Sui-only kinds whose payloads have not been verified are tagged
// for the chain we have validated; an unverified variant decodes to a loud
// "variant not defined" error rather than silently corrupting a round-trip.
type TransactionKind struct {
	ProgrammableTransaction       *ProgrammableTransaction    `bcs:"enumNum[sui]=0,enumNum[iota]=0"`
	ChangeEpoch                   *ChangeEpoch                `bcs:"enumNum[sui]=1"`
	Genesis                       *Genesis                    `bcs:"enumNum[sui]=2,enumNum[iota]=1"`
	ConsensusCommitPrologue       *ConsensusCommitPrologue    `bcs:"enumNum[sui]=3"`
	AuthenticatorStateUpdate      *AuthenticatorStateUpdate   `bcs:"enumNum[sui]=4"`
	EndOfEpochTransaction         *EndOfEpochTransaction      `bcs:"enumNum[sui]=5,enumNum[iota]=4"`
	RandomnessStateUpdate         *RandomnessStateUpdate      `bcs:"enumNum[sui]=6,enumNum[iota]=5"`
	ConsensusCommitPrologueV2     *ConsensusCommitPrologueV2  `bcs:"enumNum[sui]=7"`
	ConsensusCommitPrologueV3     *ConsensusCommitPrologueV3  `bcs:"enumNum[sui]=8"`
	ConsensusCommitPrologueV4     *ConsensusCommitPrologueV4  `bcs:"enumNum[sui]=9"`
	ProgrammableSystemTransaction *ProgrammableTransaction    `bcs:"enumNum[sui]=10"`
	ConsensusCommitPrologueV1     *ConsensusCommitPrologueV1  `bcs:"enumNum[iota]=2"`
	TransactionDenyRulesUpdate    *TransactionDenyRulesUpdate `bcs:"enumNum[iota]=6"`
	ClaimAccount                  *ClaimAccountTransaction    `bcs:"enumNum[iota]=7"`
}

func (s *TransactionKind) Kind() string {
	switch {
	case s.ProgrammableTransaction != nil:
		return "ProgrammableTransaction"
	case s.ProgrammableSystemTransaction != nil:
		// Current sui json-rpc reports the system PTB (BCS variant 10) under the
		// same "ProgrammableTransaction" kind as a regular PTB; present it the same
		// way (the variant is an internal BCS distinction, see DeriveAux).
		return "ProgrammableTransaction"
	case s.ChangeEpoch != nil:
		return "ChangeEpoch"
	case s.Genesis != nil:
		return "Genesis"
	case s.ConsensusCommitPrologue != nil:
		return "ConsensusCommitPrologue"
	case s.ConsensusCommitPrologueV1 != nil:
		return "ConsensusCommitPrologueV1"
	case s.ConsensusCommitPrologueV2 != nil:
		return "ConsensusCommitPrologueV2"
	case s.ConsensusCommitPrologueV3 != nil:
		return "ConsensusCommitPrologueV3"
	case s.ConsensusCommitPrologueV4 != nil:
		return "ConsensusCommitPrologueV4"
	case s.AuthenticatorStateUpdate != nil:
		return "AuthenticatorStateUpdate"
	case s.EndOfEpochTransaction != nil:
		return "EndOfEpochTransaction"
	case s.RandomnessStateUpdate != nil:
		return "RandomnessStateUpdate"
	case s.TransactionDenyRulesUpdate != nil:
		return "TransactionDenyRulesUpdate"
	case s.ClaimAccount != nil:
		return "ClaimAccount"
	default:
		panic(errors.New("invalid TransactionKind"))
	}
}

// Programmable returns the programmable-transaction payload for both a regular
// PTB (BCS variant 0) and a system PTB (BCS variant 10,
// ProgrammableSystemTransaction), or nil for any other kind. Callers that only
// care that the tx is "programmable" (move-call filters, input/command
// extraction, etc.) should use this rather than the ProgrammableTransaction
// field, since current sui json-rpc reports both under the same kind name.
func (s *TransactionKind) Programmable() *ProgrammableTransaction {
	if s.ProgrammableTransaction != nil {
		return s.ProgrammableTransaction
	}
	return s.ProgrammableSystemTransaction
}

type txKindJSON struct {
	Kind string `json:"kind"`
}

func (s *TransactionKind) UnmarshalJSON(data []byte) error {
	var j txKindJSON
	err := json.Unmarshal(data, &j)
	if err != nil {
		return err
	}
	switch j.Kind {
	case "ProgrammableTransaction":
		return json.Unmarshal(data, &s.ProgrammableTransaction)
	case "ProgrammableSystemTransaction":
		return json.Unmarshal(data, &s.ProgrammableSystemTransaction)
	case "ChangeEpoch":
		return json.Unmarshal(data, &s.ChangeEpoch)
	case "Genesis":
		return json.Unmarshal(data, &s.Genesis)
	case "ConsensusCommitPrologue":
		return json.Unmarshal(data, &s.ConsensusCommitPrologue)
	case "ConsensusCommitPrologueV1":
		return json.Unmarshal(data, &s.ConsensusCommitPrologueV1)
	case "ConsensusCommitPrologueV2":
		return json.Unmarshal(data, &s.ConsensusCommitPrologueV2)
	case "ConsensusCommitPrologueV3":
		return json.Unmarshal(data, &s.ConsensusCommitPrologueV3)
	case "ConsensusCommitPrologueV4":
		return json.Unmarshal(data, &s.ConsensusCommitPrologueV4)
	case "AuthenticatorStateUpdate":
		return json.Unmarshal(data, &s.AuthenticatorStateUpdate)
	case "EndOfEpochTransaction":
		return json.Unmarshal(data, &s.EndOfEpochTransaction)
	case "RandomnessStateUpdate":
		return json.Unmarshal(data, &s.RandomnessStateUpdate)
	case "TransactionDenyRulesUpdate":
		return json.Unmarshal(data, &s.TransactionDenyRulesUpdate)
	case "ClaimAccount":
		return json.Unmarshal(data, &s.ClaimAccount)
	default:
		return errors.Errorf("invalid tx kind %q", j.Kind)
	}
}

func (s TransactionKind) MarshalJSON() ([]byte, error) {
	var j interface{}
	switch {
	case s.ProgrammableTransaction != nil:
		j = &struct {
			Kind string `json:"kind"`
			*ProgrammableTransaction
		}{
			Kind:                    "ProgrammableTransaction",
			ProgrammableTransaction: s.ProgrammableTransaction,
		}
	case s.ProgrammableSystemTransaction != nil:
		// Present the system PTB under the same json kind as a regular PTB (see Kind()).
		j = &struct {
			Kind string `json:"kind"`
			*ProgrammableTransaction
		}{
			Kind:                    "ProgrammableTransaction",
			ProgrammableTransaction: s.ProgrammableSystemTransaction,
		}
	case s.ChangeEpoch != nil:
		j = &struct {
			Kind string `json:"kind"`
			*ChangeEpoch
		}{
			Kind:        "ChangeEpoch",
			ChangeEpoch: s.ChangeEpoch,
		}
	case s.Genesis != nil:
		j = &struct {
			Kind string `json:"kind"`
			*Genesis
		}{
			Kind:    "Genesis",
			Genesis: s.Genesis,
		}
	case s.ConsensusCommitPrologue != nil:
		j = &struct {
			Kind string `json:"kind"`
			*ConsensusCommitPrologue
		}{
			Kind:                    "ConsensusCommitPrologue",
			ConsensusCommitPrologue: s.ConsensusCommitPrologue,
		}
	case s.ConsensusCommitPrologueV1 != nil:
		j = &struct {
			Kind string `json:"kind"`
			*ConsensusCommitPrologueV1
		}{
			Kind:                      "ConsensusCommitPrologueV1",
			ConsensusCommitPrologueV1: s.ConsensusCommitPrologueV1,
		}
	case s.ConsensusCommitPrologueV2 != nil:
		j = &struct {
			Kind string `json:"kind"`
			*ConsensusCommitPrologueV2
		}{
			Kind:                      "ConsensusCommitPrologueV2",
			ConsensusCommitPrologueV2: s.ConsensusCommitPrologueV2,
		}
	case s.ConsensusCommitPrologueV3 != nil:
		j = &struct {
			Kind string `json:"kind"`
			*ConsensusCommitPrologueV3
		}{
			Kind:                      "ConsensusCommitPrologueV3",
			ConsensusCommitPrologueV3: s.ConsensusCommitPrologueV3,
		}
	case s.ConsensusCommitPrologueV4 != nil:
		j = &struct {
			Kind string `json:"kind"`
			*ConsensusCommitPrologueV4
		}{
			Kind:                      "ConsensusCommitPrologueV4",
			ConsensusCommitPrologueV4: s.ConsensusCommitPrologueV4,
		}
	case s.AuthenticatorStateUpdate != nil:
		j = &struct {
			Kind string `json:"kind"`
			*AuthenticatorStateUpdate
		}{
			Kind:                     "AuthenticatorStateUpdate",
			AuthenticatorStateUpdate: s.AuthenticatorStateUpdate,
		}
	case s.EndOfEpochTransaction != nil:
		j = &struct {
			Kind string `json:"kind"`
			*EndOfEpochTransaction
		}{
			Kind:                  "EndOfEpochTransaction",
			EndOfEpochTransaction: s.EndOfEpochTransaction,
		}
	case s.RandomnessStateUpdate != nil:
		j = &struct {
			Kind string `json:"kind"`
			*RandomnessStateUpdate
		}{
			Kind:                  "RandomnessStateUpdate",
			RandomnessStateUpdate: s.RandomnessStateUpdate,
		}
	case s.TransactionDenyRulesUpdate != nil:
		j = &struct {
			Kind string `json:"kind"`
			*TransactionDenyRulesUpdate
		}{
			Kind:                       "TransactionDenyRulesUpdate",
			TransactionDenyRulesUpdate: s.TransactionDenyRulesUpdate,
		}
	case s.ClaimAccount != nil:
		j = &struct {
			Kind string `json:"kind"`
			*ClaimAccountTransaction
		}{
			Kind:                    "ClaimAccount",
			ClaimAccountTransaction: s.ClaimAccount,
		}
	}
	return json.Marshal(j)
}

func (s *TransactionKind) IsBcsEnum() {}
