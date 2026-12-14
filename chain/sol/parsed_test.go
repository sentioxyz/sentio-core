package sol

import (
	"embed"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Fixtures are getTransaction(jsonParsed) results: real mainnet transactions of every version plus
// one hand-written transaction covering the encoding edge cases (empty data, data with leading zero
// bytes, null stackHeight, return data).
//
//go:embed testdata/parsed-tx-*.json
var parsedTxFixtures embed.FS

type rpcParsedTransactionWithMeta struct {
	Transaction *rpc.ParsedTransaction     `json:"transaction"`
	Meta        *rpc.ParsedTransactionMeta `json:"meta"`
	Version     rpc.TransactionVersion     `json:"version"`
}

func loadParsedTxFixtures(t testing.TB) map[string][]byte {
	entries, err := parsedTxFixtures.ReadDir("testdata")
	require.NoError(t, err)
	fixtures := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		raw, readErr := parsedTxFixtures.ReadFile("testdata/" + entry.Name())
		require.NoError(t, readErr)
		fixtures[strings.TrimSuffix(entry.Name(), ".json")] = raw
	}
	require.NotEmpty(t, fixtures)
	return fixtures
}

func mustMarshal(t testing.TB, v any) string {
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// The mirrored types must serialize to exactly the bytes solana-go's rpc types produce: that JSON is
// what gets persisted and what the processor receives, so any drift here is a data change.
func TestParsedTypesMatchSolanaGoJSON(t *testing.T) {
	blockTime := solana.UnixTimeSeconds(1700000000)
	for name, raw := range loadParsedTxFixtures(t) {
		t.Run(name, func(t *testing.T) {
			var want rpcParsedTransactionWithMeta
			require.NoError(t, json.Unmarshal(raw, &want))
			var got ParsedTransactionWithMeta
			require.NoError(t, json.Unmarshal(raw, &got))
			require.NotNil(t, got.Transaction)
			require.NotNil(t, got.Meta)

			assert.Equal(t, mustMarshal(t, want.Transaction), mustMarshal(t, got.Transaction))
			assert.Equal(t, mustMarshal(t, want.Meta), mustMarshal(t, got.Meta))
			assert.Equal(t, want.Version, got.Version)

			wantResult := &rpc.GetParsedTransactionResult{
				Slot:        7,
				BlockTime:   &blockTime,
				Transaction: want.Transaction,
				Meta:        want.Meta,
				Version:     want.Version,
			}
			gotResult := WrappedTransaction{
				Signature:   got.Transaction.Signatures[0],
				Version:     got.Version,
				Transaction: got.Transaction,
				Meta:        got.Meta,
			}.ToParsedTransactionResult(7, &blockTime)
			assert.Equal(t, mustMarshal(t, wantResult), mustMarshal(t, gotResult))

			// Reading the persisted JSON back must be lossless as well.
			var reread *ParsedTransaction
			require.NoError(t, json.Unmarshal([]byte(mustMarshal(t, got.Transaction)), &reread))
			assert.Equal(t, mustMarshal(t, got.Transaction), mustMarshal(t, reread))
		})
	}
}

// Instruction data is passed through as the base58 string the node sent, and program ids are
// collected from it the same way as before.
func TestParsedInstructionKeepsDataVerbatim(t *testing.T) {
	fixtures := loadParsedTxFixtures(t)

	var edge ParsedTransactionWithMeta
	require.NoError(t, json.Unmarshal(fixtures["parsed-tx-edge-cases"], &edge))
	instructions := edge.Transaction.Message.Instructions
	require.Len(t, instructions, 4)
	assert.Equal(t, "", instructions[0].Data)
	assert.Equal(t, "1112Wn", instructions[1].Data)
	assert.Equal(t, "3Bxs4h24hBtQy9rw", instructions[2].Data)
	assert.Equal(t, "", instructions[3].Data)
	assert.NotNil(t, instructions[3].Parsed)

	var large ParsedTransactionWithMeta
	require.NoError(t, json.Unmarshal(fixtures["parsed-tx-v1-large-data"], &large))
	var raw struct {
		Transaction struct {
			Message struct {
				Instructions []struct {
					Data string `json:"data"`
				} `json:"instructions"`
			} `json:"message"`
		} `json:"transaction"`
	}
	require.NoError(t, json.Unmarshal(fixtures["parsed-tx-v1-large-data"], &raw))
	require.Len(t, large.Transaction.Message.Instructions, len(raw.Transaction.Message.Instructions))
	for i, in := range raw.Transaction.Message.Instructions {
		assert.Equal(t, in.Data, large.Transaction.Message.Instructions[i].Data)
	}

	var want rpcParsedTransactionWithMeta
	require.NoError(t, json.Unmarshal(fixtures["parsed-tx-v0-lookup-tables"], &want))
	wantPrograms := make(map[string]struct{})
	for _, in := range want.Transaction.Message.Instructions {
		wantPrograms[in.ProgramId.String()] = struct{}{}
	}
	for _, inner := range want.Meta.InnerInstructions {
		for _, in := range inner.Instructions {
			wantPrograms[in.ProgramId.String()] = struct{}{}
		}
	}
	var got ParsedTransactionWithMeta
	require.NoError(t, json.Unmarshal(fixtures["parsed-tx-v0-lookup-tables"], &got))
	gotPrograms := CollectProgramIDs(got.Transaction, got.Meta)
	assert.Len(t, gotPrograms, len(wantPrograms))
	for _, p := range gotPrograms {
		assert.Contains(t, wantPrograms, p)
	}
}

// A block of transactions that each carry a few KB of instruction data is the case the mirrored
// types exist for: run with -bench to compare one decode+encode pass through either set of types.
func BenchmarkParsedTransactionRoundTrip(b *testing.B) {
	raw := loadParsedTxFixtures(b)["parsed-tx-v1-large-data"]
	b.Run("solana-go", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			var tx rpcParsedTransactionWithMeta
			if err := json.Unmarshal(raw, &tx); err != nil {
				b.Fatal(err)
			}
			if _, err := json.Marshal(tx.Transaction); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("mirrored", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			var tx ParsedTransactionWithMeta
			if err := json.Unmarshal(raw, &tx); err != nil {
				b.Fatal(err)
			}
			if _, err := json.Marshal(tx.Transaction); err != nil {
				b.Fatal(err)
			}
		}
	})
}
