package sol

import (
	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
)

// The types in this file mirror solana-go's rpc.ParsedTransaction family field for field, with one
// difference: ParsedInstruction.Data stays the base58 string the node sent instead of being decoded
// into bytes.
//
// Nothing here reads the instruction data: it is carried from the node to storage and on to the
// processor unchanged. Decoding it on the way in and encoding it again on the way out is pure
// overhead, and base58 is quadratic in the input length, so a block full of transactions that each
// carry a few KB of instruction data costs tens of CPU seconds per pass.
//
// Field order, JSON tags and every other field type are kept identical to solana-go on purpose, so
// the JSON these types produce is byte-for-byte what the rpc types produced (see the equivalence
// test). Do not reorder or retag fields without checking that test.

// ParsedInstruction mirrors rpc.ParsedInstruction; Data is the base58 string as received.
type ParsedInstruction struct {
	Program     string                       `json:"program,omitempty"`
	ProgramId   solana.PublicKey             `json:"programId,omitempty"`
	Parsed      *rpc.InstructionInfoEnvelope `json:"parsed,omitempty"`
	Data        string                       `json:"data,omitempty"`
	Accounts    []solana.PublicKey           `json:"accounts,omitempty"`
	StackHeight int64                        `json:"stackHeight"`
}

// ParsedMessage mirrors rpc.ParsedMessage.
type ParsedMessage struct {
	AccountKeys     []rpc.ParsedMessageAccount `json:"accountKeys"`
	Instructions    []*ParsedInstruction       `json:"instructions"`
	RecentBlockHash string                     `json:"recentBlockhash"`
}

// ParsedTransaction mirrors rpc.ParsedTransaction.
type ParsedTransaction struct {
	Signatures []solana.Signature `json:"signatures"`
	Message    ParsedMessage      `json:"message"`
}

// ParsedInnerInstruction mirrors rpc.ParsedInnerInstruction.
type ParsedInnerInstruction struct {
	Index        uint64               `json:"index"`
	Instructions []*ParsedInstruction `json:"instructions"`
}

// ParsedTransactionMeta mirrors rpc.ParsedTransactionMeta.
type ParsedTransactionMeta struct {
	Err                  any                                 `json:"err"`
	Fee                  uint64                              `json:"fee"`
	PreBalances          []uint64                            `json:"preBalances"`
	PostBalances         []uint64                            `json:"postBalances"`
	InnerInstructions    []ParsedInnerInstruction            `json:"innerInstructions"`
	PreTokenBalances     []rpc.TokenBalance                  `json:"preTokenBalances"`
	PostTokenBalances    []rpc.TokenBalance                  `json:"postTokenBalances"`
	LogMessages          []string                            `json:"logMessages"`
	Status               rpc.DeprecatedTransactionMetaStatus `json:"status"`
	Rewards              []rpc.BlockReward                   `json:"rewards"`
	LoadedAddresses      rpc.LoadedAddresses                 `json:"loadedAddresses"`
	ReturnData           rpc.ReturnData                      `json:"returnData"`
	ComputeUnitsConsumed *uint64                             `json:"computeUnitsConsumed"`
}

// ParsedTransactionResult mirrors rpc.GetParsedTransactionResult, including its untagged fields:
// the driver serializes it as the raw transaction handed to the processor, so the JSON keys
// ("Slot", "BlockTime", "Transaction", "Meta", "version") must not change.
type ParsedTransactionResult struct {
	Slot        uint64
	BlockTime   *solana.UnixTimeSeconds
	Transaction *ParsedTransaction
	Meta        *ParsedTransactionMeta
	Version     rpc.TransactionVersion `json:"version"`
}
