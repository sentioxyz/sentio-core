package types

import (
	"bytes"
	"io"

	"github.com/fardream/go-bcs/bcs"
	"github.com/goccy/go-json"
	"github.com/pkg/errors"

	"sentioxyz/sentio-core/chain/sui/types/serde"
)

type TransactionDataV1 struct {
	Kind       *TransactionKind       `json:"transaction"`
	Sender     Address                `json:"sender"`
	GasData    *GasData               `json:"gasData"`
	Expiration *TransactionExpiration `json:"-"`
}

type TransactionData struct {
	V1 *TransactionDataV1 `json:"V1,omitempty"`
}

type txDataJSON struct {
	MessageVersion string `json:"messageVersion"`
	*TransactionDataV1
}

func (s *TransactionData) UnmarshalJSON(data []byte) error {
	var txData txDataJSON
	err := json.Unmarshal(data, &txData)
	if err != nil {
		return err
	}
	if txData.MessageVersion != "v1" || txData.TransactionDataV1 == nil {
		return errors.New("invalid message version")
	}
	s.V1 = txData.TransactionDataV1
	return nil
}

func (s TransactionData) MarshalJSON() ([]byte, error) {
	return json.Marshal(txDataJSON{
		MessageVersion:    "v1",
		TransactionDataV1: s.V1,
	})
}

func (s *TransactionData) IsBcsEnum() {}

var EmptyIntentMessage = IntentMessage{
	Scope:   0,
	Version: 0,
	AppID:   0,
}

type IntentMessage struct {
	Scope   int `json:"scope"`
	Version int `json:"version"`
	AppID   int `json:"appId"`
}

func (s IntentMessage) MarshalBCS() ([]byte, error) {
	buf := bytes.NewBuffer(nil)
	buf.Write(bcs.ULEB128Encode(s.Scope))
	buf.Write(bcs.ULEB128Encode(s.Version))
	buf.Write(bcs.ULEB128Encode(s.AppID))
	return buf.Bytes(), nil
}

func (s *IntentMessage) UnmarshalBCS(r io.Reader) (int, error) {
	var err error
	s.Scope, _, err = bcs.ULEB128Decode[int](r)
	if err != nil {
		return 0, err
	}
	s.Version, _, err = bcs.ULEB128Decode[int](r)
	if err != nil {
		return 0, err
	}
	s.AppID, _, err = bcs.ULEB128Decode[int](r)
	if err != nil {
		return 0, err
	}
	return 0, nil
}

type Signature []byte

type SenderSignedTransaction struct {
	Intent       *IntentMessage   `json:"-"`
	Data         *TransactionData `json:"data"`
	TxSignatures []Signature      `json:"txSignatures"`
}

type SenderSignedData struct {
	Transactions []SenderSignedTransaction
}

func DecodeSenderSignedData(b []byte, variation Variation) (*SenderSignedData, error) {
	data := &SenderSignedData{}
	return data, serde.NewDecoderForSelector(bytes.NewReader(b), variation.String()).Decode(data)
}

func EncodeSenderSignedData(data *SenderSignedData, variation Variation) ([]byte, error) {
	buf := bytes.NewBuffer(nil)
	err := serde.NewEncoderForSelector(buf, variation.String()).Encode(data)
	return buf.Bytes(), err
}

// TxSanityCheck makes sure a decoded transaction is valid: it re-encodes the
// transaction to BCS and requires the result to byte-for-byte equal the original
// raw bytes. Sui/IOTA use Rust enums extensively, which are easy to mis-model in
// Go; this fails fast with a clear error (e.g. when a new variant appears) rather
// than proceeding with incorrect results, since rewinding already-stored data is
// often difficult or impossible. Pair with DeriveAuxInformationFromBCSV1, which
// fills the json:"-" fields this re-encode needs.
func TxSanityCheck(tx *TransactionResponseV1, variation Variation) (err error) {
	if tx.Transaction.Data == nil {
		return errors.Errorf("transaction data is nil (no transaction payload?)")
	}
	if tx.Transaction.Data.V1 == nil {
		return errors.Errorf("transaction data v1 is nil (no transaction payload?)")
	}
	tx.Transaction.Intent = &EmptyIntentMessage
	defer func() {
		if panicErr := recover(); panicErr != nil {
			// Panics in this package carry a pkg/errors error (with location); keep
			// that origin by wrapping it rather than flattening to a string.
			if e, ok := panicErr.(error); ok {
				err = errors.Wrapf(e, "panic while sanity-checking transaction %s", tx.Digest.String())
			} else {
				err = errors.Errorf("panic while sanity-checking transaction %s: %v", tx.Digest.String(), panicErr)
			}
		}
	}()
	encodedBCS, err := EncodeSenderSignedData(&SenderSignedData{
		Transactions: []SenderSignedTransaction{*tx.Transaction},
	}, variation)
	if err != nil {
		return errors.Wrap(err, "failed to encode transaction to bcs")
	}
	if !bytes.Equal(encodedBCS, tx.RawTransaction.Data()) {
		return errors.Errorf(
			"transaction sanity check failed: encoded bcs doesn't match raw transaction %s",
			tx.Digest.String(),
		)
	}
	return nil
}

func DeriveAuxInformationFromBCSV1(data *TransactionDataV1, rawTransaction []byte, variation Variation) (err error) {
	if data == nil || data.Kind == nil {
		return errors.New("invalid transaction, no data populated")
	}
	// Decoding mis-modeled / unexpected BCS can panic (e.g. a bogus length-prefix
	// reaching makeslice when a struct/enum layout is wrong). Recover so a single
	// bad transaction surfaces as a retriable error instead of crashing the whole
	// process, mirroring TxSanityCheck.
	defer func() {
		if panicErr := recover(); panicErr != nil {
			if e, ok := panicErr.(error); ok {
				err = errors.Wrap(e, "panic while deriving aux information from bcs")
			} else {
				err = errors.Errorf("panic while deriving aux information from bcs: %v", panicErr)
			}
		}
	}()
	decoded, err := DecodeSenderSignedData(rawTransaction, variation)
	if err != nil {
		return err
	}
	if len(decoded.Transactions) != 1 {
		return errors.New("invalid transactions")
	}
	if decoded.Transactions[0].Data == nil || decoded.Transactions[0].Data.V1 == nil {
		return errors.New("invalid transaction data")
	}
	decodedV1 := decoded.Transactions[0].Data.V1
	data.Expiration = decodedV1.Expiration

	populateChangeEpoch := func(x *ChangeEpoch, y *ChangeEpoch) {
		// These fields are not included in JSON serialization, but are needed.
		x.ProtocolVersion = y.ProtocolVersion
		x.NonRefundableStorageFee = y.NonRefundableStorageFee
		x.SystemPackages = y.SystemPackages
	}
	populateChangeEpochV2 := func(x *ChangeEpochV2, y *ChangeEpochV2) {
		x.ProtocolVersion = y.ProtocolVersion
		x.NonRefundableStorageFee = y.NonRefundableStorageFee
		x.SystemPackages = y.SystemPackages
	}
	populateChangeEpochV3 := func(x *ChangeEpochV3, y *ChangeEpochV3) {
		x.ProtocolVersion = y.ProtocolVersion
		x.NonRefundableStorageFee = y.NonRefundableStorageFee
		x.SystemPackages = y.SystemPackages
	}
	populateChangeEpochV4 := func(x *ChangeEpochV4, y *ChangeEpochV4) {
		x.ProtocolVersion = y.ProtocolVersion
		x.NonRefundableStorageFee = y.NonRefundableStorageFee
		x.SystemPackages = y.SystemPackages
		x.AdjustRewardsByScore = y.AdjustRewardsByScore
	}
	// populateProgrammable derives the aux info (pure-value raw bytes, published /
	// upgraded move bytecodes, move-call type args) that only the decoded BCS
	// carries, onto the json-parsed programmable transaction. Shared by the
	// ProgrammableTransaction and ProgrammableSystemTransaction kinds, whose
	// payload is the same type.
	populateProgrammable := func(targetTx, decodedTx *ProgrammableTransaction) error {
		if decodedTx == nil {
			// This indicates a mismatch between the given transaction data and the decoded transaction.
			return errors.New("decoded programmable transaction is nil")
		}
		if len(decodedTx.Inputs) != len(targetTx.Inputs) {
			return errors.New("invalid number of inputs")
		}
		if len(decodedTx.Commands) != len(targetTx.Commands) {
			return errors.New("invalid number of outputs")
		}
		for i := range targetTx.Inputs {
			// Should have the same kind.
			decodedPure := decodedTx.Inputs[i].Pure
			targetPure := targetTx.Inputs[i].Pure
			targetIsPure := targetPure != nil
			decodedIsPure := decodedPure != nil
			if targetIsPure != decodedIsPure {
				return errors.New("targetIsPure != decodedIsPure")
			}
			if !targetIsPure {
				// Object inputs: the json reply collapses a shared object's
				// mutability to a bool (NonExclusiveWrite becomes false, see
				// SharedObjectMutability), so the exact variant is only available
				// from the decoded BCS. Restore it so the re-encode round-trips.
				targetObj := targetTx.Inputs[i].Object
				decodedObj := decodedTx.Inputs[i].Object
				if (targetObj == nil) != (decodedObj == nil) {
					return errors.New("targetObj nil mismatch with decodedObj")
				}
				if targetObj != nil && targetObj.SharedObject != nil && decodedObj.SharedObject != nil {
					targetObj.SharedObject.Mutability = decodedObj.SharedObject.Mutability
				}
				// FundsWithdrawal carries a TypeTag that may not round-trip
				// byte-for-byte through its json string form, so take the
				// authoritative value from the decoded BCS.
				targetFW := targetTx.Inputs[i].FundsWithdrawal
				decodedFW := decodedTx.Inputs[i].FundsWithdrawal
				if (targetFW == nil) != (decodedFW == nil) {
					return errors.New("targetFW nil mismatch with decodedFW")
				}
				if targetFW != nil {
					*targetFW = *decodedFW
				}
				if (targetTx.Inputs[i].TransactionDependency == nil) != (decodedTx.Inputs[i].TransactionDependency == nil) {
					return errors.New("target TransactionDependency nil mismatch with decoded")
				}
				continue
			}
			// Derive raw bytes from BCS.
			targetPure.Value = decodedPure.Value
		}
		for i := range targetTx.Commands {
			switch {
			case targetTx.Commands[i].Publish != nil:
				targetPublish := targetTx.Commands[i].Publish
				decodedPublish := decodedTx.Commands[i].Publish
				if decodedPublish == nil {
					return errors.New("decodedPublish is nil")
				}
				// Derive move bytecodes from BCS.
				targetPublish.Package.ByteCodes = decodedPublish.Package.ByteCodes
			case targetTx.Commands[i].Upgrade != nil:
				targetUpgrade := targetTx.Commands[i].Upgrade
				decodedUpgrade := decodedTx.Commands[i].Upgrade
				if decodedUpgrade == nil {
					return errors.New("decodedUpgrade is nil")
				}
				// Derive move bytecodes from BCS.
				targetUpgrade.Package.ByteCodes = decodedUpgrade.Package.ByteCodes
			case targetTx.Commands[i].MoveCall != nil:
				targetMoveCall := targetTx.Commands[i].MoveCall
				decodedMoveCall := decodedTx.Commands[i].MoveCall
				if decodedMoveCall == nil {
					return errors.New("decodedMoveCall is nil")
				}
				targetMoveCall.TypeArgs = decodedMoveCall.TypeArgs
			}
		}
		return nil
	}

	// Current sui json-rpc reports both a regular PTB (BCS variant 0) and a system
	// PTB (BCS variant 10, ProgrammableSystemTransaction) under the same
	// "ProgrammableTransaction" kind, so json alone can't tell them apart. Align
	// the json-parsed kind to the decoded BCS variant so the subsequent aux
	// derivation and the TxSanityCheck re-encode use the correct variant.
	switch {
	case data.Kind.ProgrammableTransaction != nil && decodedV1.Kind.ProgrammableSystemTransaction != nil:
		data.Kind.ProgrammableSystemTransaction = data.Kind.ProgrammableTransaction
		data.Kind.ProgrammableTransaction = nil
	case data.Kind.ProgrammableSystemTransaction != nil && decodedV1.Kind.ProgrammableTransaction != nil:
		data.Kind.ProgrammableTransaction = data.Kind.ProgrammableSystemTransaction
		data.Kind.ProgrammableSystemTransaction = nil
	}

	switch {
	case data.Kind.ChangeEpoch != nil:
		if decodedV1.Kind.ChangeEpoch == nil {
			// This indicates a mismatch between the given transaction data and the decoded transaction.
			return errors.New("decodedV1.Kind.ChangeEpoch is nil")
		}
		decodedTx := decodedV1.Kind.ChangeEpoch
		targetTx := data.Kind.ChangeEpoch
		populateChangeEpoch(targetTx, decodedTx)
	case data.Kind.ProgrammableTransaction != nil:
		if err := populateProgrammable(data.Kind.ProgrammableTransaction, decodedV1.Kind.ProgrammableTransaction); err != nil {
			return err
		}
	case data.Kind.ProgrammableSystemTransaction != nil:
		if err := populateProgrammable(data.Kind.ProgrammableSystemTransaction, decodedV1.Kind.ProgrammableSystemTransaction); err != nil {
			return err
		}
	case data.Kind.AuthenticatorStateUpdate != nil:
		if decodedV1.Kind.AuthenticatorStateUpdate == nil {
			// This indicates a mismatch between the given transaction data and the decoded transaction.
			return errors.New("decodedV1.Kind.AuthenticatorStateUpdate is nil")
		}
		data.Kind.AuthenticatorStateUpdate.AuthenticatorObjInitialSharedVersion = decodedV1.Kind.AuthenticatorStateUpdate.AuthenticatorObjInitialSharedVersion
	case data.Kind.RandomnessStateUpdate != nil:
		if decodedV1.Kind.RandomnessStateUpdate == nil {
			return errors.New("decodedV1.Kind.RandomnessStateUpdate is nil")
		}
		// randomness_obj_initial_shared_version is not part of the json reply.
		data.Kind.RandomnessStateUpdate.RandomnessObjInitialSharedVersion = decodedV1.Kind.RandomnessStateUpdate.RandomnessObjInitialSharedVersion
	case data.Kind.TransactionDenyRulesUpdate != nil:
		if decodedV1.Kind.TransactionDenyRulesUpdate == nil {
			return errors.New("decodedV1.Kind.TransactionDenyRulesUpdate is nil")
		}
		// deny_rules_obj_initial_shared_version is not part of the json reply.
		data.Kind.TransactionDenyRulesUpdate.DenyRulesObjInitialSharedVersion =
			decodedV1.Kind.TransactionDenyRulesUpdate.DenyRulesObjInitialSharedVersion
	case data.Kind.EndOfEpochTransaction != nil:
		if decodedV1.Kind.EndOfEpochTransaction == nil {
			// This indicates a mismatch between the given transaction data and the decoded transaction.
			return errors.New("decodedV1.Kind.EndOfEpochTransaction is nil")
		}
		if len(decodedV1.Kind.EndOfEpochTransaction.Transactions) != len(data.Kind.EndOfEpochTransaction.Transactions) {
			return errors.New("number of transactions mismatch")
		}
		for i := range data.Kind.EndOfEpochTransaction.Transactions {
			x := &data.Kind.EndOfEpochTransaction.Transactions[i]
			y := &decodedV1.Kind.EndOfEpochTransaction.Transactions[i]
			if x.AuthenticatorStateExpire != nil {
				if y.AuthenticatorStateExpire == nil {
					return errors.New("y.AuthenticatorStateExpire == nil")
				}
				x.AuthenticatorStateExpire.AuthenticatorObjInitialSharedVersion = y.AuthenticatorStateExpire.AuthenticatorObjInitialSharedVersion
			} else if x.ChangeEpoch != nil {
				if y.ChangeEpoch == nil {
					return errors.New("y.ChangeEpoch == nil")
				}
				populateChangeEpoch(x.ChangeEpoch, y.ChangeEpoch)
			} else if x.ChangeEpochV2 != nil {
				if y.ChangeEpochV2 == nil {
					return errors.New("y.ChangeEpochV2 == nil")
				}
				populateChangeEpochV2(x.ChangeEpochV2, y.ChangeEpochV2)
			} else if x.ChangeEpochV3 != nil {
				if y.ChangeEpochV3 == nil {
					return errors.New("y.ChangeEpochV3 == nil")
				}
				populateChangeEpochV3(x.ChangeEpochV3, y.ChangeEpochV3)
			} else if x.ChangeEpochV4 != nil {
				if y.ChangeEpochV4 == nil {
					return errors.New("y.ChangeEpochV4 == nil")
				}
				populateChangeEpochV4(x.ChangeEpochV4, y.ChangeEpochV4)
			} else if x.StoreExecutionTimeObservations != nil {
				// json reports this variant as a bare string; its payload only
				// exists in the BCS.
				if y.StoreExecutionTimeObservations == nil {
					return errors.New("y.StoreExecutionTimeObservations == nil")
				}
				*x.StoreExecutionTimeObservations = *y.StoreExecutionTimeObservations
			} else if x.WriteAccumulatorStorageCost != nil {
				if y.WriteAccumulatorStorageCost == nil {
					return errors.New("y.WriteAccumulatorStorageCost == nil")
				}
				*x.WriteAccumulatorStorageCost = *y.WriteAccumulatorStorageCost
			}
		}
	}
	return nil
}
