package sol

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/stretchr/testify/assert"

	"sentioxyz/sentio-core/driver/controller/data"
)

func Test_getSkippedBlock(t *testing.T) {
	t.Skip("used external endpoint")

	cli, _ := NewClient(
		context.Background(),
		"https://solana-rpc.publicnode.com",
		1,
		10000,
		time.Second,
		0, // driver version < 2 ⇒ native Solana RPC (this endpoint is a plain node)
	)

	blk, err := cli.GetBlock(context.Background(), 392086804)
	assert.NoError(t, err)
	assert.False(t, blk.Skipped())

	blk, err = cli.GetBlock(context.Background(), 392086803)
	assert.NoError(t, err)
	assert.True(t, blk.Skipped())
}

func Test_queryInterval(t *testing.T) {
	t.Skip("used external endpoint")

	cli, _ := NewClient(
		context.Background(),
		"https://solana-rpc.publicnode.com",
		1,
		0,
		time.Second,
		0, // driver version < 2 ⇒ native Solana RPC (this endpoint is a plain node)
	)

	ctx := context.Background()

	latest, first, err := cli.GetLatest(ctx)
	assert.NoError(t, err)

	timeGetter := func(ctx context.Context, blockNumber uint64) (time.Time, error) {
		for n := blockNumber; n >= 0; n-- {
			getCtx, cancel := context.WithTimeout(ctx, time.Second*3)
			h, err := cli.GetBlock(getCtx, n)
			cancel()
			if err != nil {
				return time.Time{}, err
			}
			if !h.Skipped() {
				fmt.Printf("!!! got block %d/%d: %s\n", blockNumber, n, h.GetBlockTime().Format(time.RFC3339))
				return h.GetBlockTime(), nil
			}
			fmt.Printf("!!! got block %d/%d but skipped\n", blockNumber, n)
			// Slot n was skipped, try n-1 next
		}
		// all slot in [0,blockNumber] was skipped, just return zero time
		return time.Time{}, nil
	}
	s := uint64(393722931)
	e := uint64(393825051)

	req := data.IntervalRequirement{
		IntervalConfig: data.IntervalConfig{
			TimeInterval: &data.TimeInterval{
				Backfill: time.Hour * 4,
				Watching: time.Hour,
			},
		},
	}
	bns, err := data.QueryInterval(ctx, s, e, first, latest, req, timeGetter)
	assert.NoError(t, err)
	fmt.Printf("!!! result: %v\n", bns)
}

// Test_txFetcherUsesClientFindTransactionsTimeout checks that the transaction fetcher bounds a query with
// the timeout of the client it runs on: a native client fetches whole jsonParsed blocks and needs far
// longer than the super node does for an already filtered answer.
func Test_txFetcherUsesClientFindTransactionsTimeout(t *testing.T) {
	native, err := newNativeClient("http://127.0.0.1:1", 1, 0, time.Second)
	assert.NoError(t, err)
	supernode := &supernodeClient{}

	assert.Equal(t, 15*time.Second, supernode.FindTransactionsTimeout())
	assert.Equal(t, 2*time.Minute, native.FindTransactionsTimeout())
	assert.Equal(t, native.FindTransactionsTimeout().String(),
		native.Snapshot().(map[string]any)["config"].(map[string]any)["findTxTimeout"])

	blockTime := solana.UnixTimeSeconds(1)
	latest := Block{Slot: 100, GetBlockResult: &rpc.GetBlockResult{BlockTime: &blockTime}}
	for name, client := range map[string]Client{"native": native, "supernode": supernode} {
		t.Run(name, func(t *testing.T) {
			f := BuildTxFetcher("test", TransactionRequirement{}, 0, latest, client)
			config := f.Snapshot().(map[string]any)["config"].(map[string]any)
			assert.Equal(t, client.FindTransactionsTimeout().String(), config["maxQueryTime"])
		})
	}
}
