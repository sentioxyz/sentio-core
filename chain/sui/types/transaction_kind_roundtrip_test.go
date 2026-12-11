package types

import (
	"bytes"
	"os"
	"testing"

	"github.com/goccy/go-json"
	"github.com/kinbiko/jsonassert"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTransactionKindRoundTrip validates, against real testnet/mainnet samples,
// that every supported TransactionKind decodes from and re-encodes byte-for-byte
// to BCS on its chain. Samples live in testdata/{sui,iota}/<kind>.json and were
// captured via json-rpc showRawInput (see testdata/README.md for provenance).
//
// Each case exercises two paths:
//  1. raw BCS round-trip: DecodeSenderSignedData(raw) -> EncodeSenderSignedData == raw
//  2. the getSlot path: json.Unmarshal(reply) -> DeriveAux -> EncodeSenderSignedData == raw
//
// bcsValidated=false marks kinds whose Go type is not yet exact (Genesis has an
// unmodeled GenesisTransaction payload); for those we only assert the json reply
// decodes and reports the expected Kind(). They remain in uncompletedKinds.
func TestTransactionKindRoundTrip(t *testing.T) {
	cases := []struct {
		file         string
		variation    Variation
		wantKind     string
		bcsValidated bool
	}{
		{"testdata/sui/programmable.json", VariationSUI, "ProgrammableTransaction", true},
		// BCS variant 10 (ProgrammableSystemTransaction); json-rpc reports it under
		// the regular "ProgrammableTransaction" kind.
		{"testdata/sui/programmable-system.json", VariationSUI, "ProgrammableTransaction", true},
		// A system PTB whose shared-object input has mutability NonExclusiveWrite
		// (BCS 0x02); json-rpc collapses it to "mutable": false, so the exact
		// variant must be restored from BCS for the re-encode to match.
		{"testdata/sui/programmable-system-nonexclusive.json", VariationSUI, "ProgrammableTransaction", true},
		// A PTB with a CallArg::FundsWithdrawal input (Sui-only; payload is the
		// FundsWithdrawalArg struct, not an enum).
		{"testdata/sui/programmable-funds-withdrawal.json", VariationSUI, "ProgrammableTransaction", true},
		// A PTB whose FundsWithdrawal draws on an allowance (WithdrawFrom::SenderAllowance, BCS
		// variant 2, enabled by protocol 137). Unlike the other two sources, its json form is an
		// object rather than a bare string.
		{"testdata/sui/programmable-funds-withdrawal-allowance.json", VariationSUI, "ProgrammableTransaction", true},
		{"testdata/sui/change-epoch.json", VariationSUI, "ChangeEpoch", true},
		{"testdata/sui/consensus-commit-prologue.json", VariationSUI, "ConsensusCommitPrologue", true},
		{"testdata/sui/consensus-commit-prologue-v2.json", VariationSUI, "ConsensusCommitPrologueV2", true},
		{"testdata/sui/consensus-commit-prologue-v3.json", VariationSUI, "ConsensusCommitPrologueV3", true},
		{"testdata/sui/consensus-commit-prologue-v4.json", VariationSUI, "ConsensusCommitPrologueV4", true},
		// V4 carrying a non-empty CancelledTransactionsV2 list; the json-rpc encodes
		// these version assignments as positional tuples, not objects.
		{"testdata/sui/consensus-commit-prologue-v4-cancelled.json", VariationSUI, "ConsensusCommitPrologueV4", true},
		{"testdata/sui/randomness-state-update.json", VariationSUI, "RandomnessStateUpdate", true},
		{"testdata/sui/authenticator-state-update.json", VariationSUI, "AuthenticatorStateUpdate", true},
		{"testdata/sui/end-of-epoch.json", VariationSUI, "EndOfEpochTransaction", true},
		{"testdata/sui/genesis.json", VariationSUI, "Genesis", false},
		{"testdata/iota/programmable.json", VariationIOTA, "ProgrammableTransaction", true},
		{"testdata/iota/consensus-commit-prologue-v1.json", VariationIOTA, "ConsensusCommitPrologueV1", true},
		{"testdata/iota/randomness-state-update.json", VariationIOTA, "RandomnessStateUpdate", true},
		{"testdata/iota/end-of-epoch.json", VariationIOTA, "EndOfEpochTransaction", true},
		// The end-of-epoch transaction that moved iota testnet to protocol 42: it leads with the
		// TransactionDenyRulesCreate unit (BCS variant 4), followed by ChangeEpochV4.
		{"testdata/iota/end-of-epoch-deny-rules-create.json", VariationIOTA, "EndOfEpochTransaction", true},
		{"testdata/iota/genesis.json", VariationIOTA, "Genesis", false},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(tc.file)
			require.NoError(t, err)

			var tx TransactionResponseV1
			require.NoError(t, json.Unmarshal(data, &tx))
			require.NotNil(t, tx.Transaction)
			require.NotNil(t, tx.Transaction.Data)
			require.NotNil(t, tx.Transaction.Data.V1)
			require.NotNil(t, tx.Transaction.Data.V1.Kind)
			assert.Equal(t, tc.wantKind, tx.Transaction.Data.V1.Kind.Kind())

			if !tc.bcsValidated {
				return
			}

			// JSON fidelity: re-marshalling the kind must reproduce the node's
			// transaction.data.transaction json exactly (no dropped/extra fields).
			var orig struct {
				Transaction struct {
					Data struct {
						Transaction json.RawMessage `json:"transaction"`
					} `json:"data"`
				} `json:"transaction"`
			}
			require.NoError(t, json.Unmarshal(data, &orig))
			kindJSON, err := json.Marshal(tx.Transaction.Data.V1.Kind)
			require.NoError(t, err)
			jsonassert.New(t).Assertf(string(kindJSON), "%s", string(orig.Transaction.Data.Transaction))

			// Full data-level fidelity (covers gasData/sender/messageVersion, which
			// the kind-only check above misses — e.g. SuiObjectRef.version is a
			// json number while SuiObjectArg versions are strings).
			var origData struct {
				Transaction struct {
					Data json.RawMessage `json:"data"`
				} `json:"transaction"`
			}
			require.NoError(t, json.Unmarshal(data, &origData))
			dataJSON, err := json.Marshal(tx.Transaction.Data)
			require.NoError(t, err)
			jsonassert.New(t).Assertf(string(dataJSON), "%s", string(origData.Transaction.Data))

			raw := tx.RawTransaction.Data()
			require.NotEmpty(t, raw)

			// 1. raw BCS round-trip (DeriveAux's decode + re-encode).
			decoded, err := DecodeSenderSignedData(raw, tc.variation)
			require.NoError(t, err)
			reencoded, err := EncodeSenderSignedData(decoded, tc.variation)
			require.NoError(t, err)
			assert.True(t, bytes.Equal(reencoded, raw), "raw BCS round-trip mismatch")

			// 2. getSlot mirror: derive aux onto the json-parsed transaction then
			// run the real TxSanityCheck (re-encode == raw).
			require.NoError(t, DeriveAuxInformationFromBCSV1(tx.Transaction.Data.V1, raw, tc.variation))
			require.NoError(t, TxSanityCheck(&tx, tc.variation))
		})
	}
}
