package ordermanager

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Wiki bug #101: an order read back just after it was placed can fail, and a
// stop reported by its id alone (no side, size or trigger) showed as no stop
// on the Live page and in Telegram for the whole trade.

// aaveStop is the stop as the venue answers for it.
func aaveStop() *types.Order {
	return &types.Order{ID: "algo:1", Symbol: "AAVEUSDT", Exchange: "binance_futures", Side: types.OrderSideBuy,
		Type: types.OrderTypeStopLoss, Status: types.OrderStatusNew, Quantity: 1.1, StopPrice: 97.2, ReduceOnly: true}
}

func readBackRig(t *testing.T) (*Executor, *exchange, *Console, *publisher) {
	t.Helper()
	waits := readBackWaits
	readBackWaits = []time.Duration{0, 0}
	t.Cleanup(func() { readBackWaits = waits })
	e, _, x := rig(t)
	c, pub := openConsole(t, filepath.Join(t.TempDir(), "c.json"))
	e.WithConsole(c)
	x.orders = map[string]*types.Order{"algo:1": aaveStop()}
	x.positions = []*types.Position{{Symbol: "AAVEUSDT", Side: "SHORT", Size: 1.1}}
	return e, x, c, pub
}

// whole: the report carried the stop's side, type, size and trigger.
func whole(t *testing.T, o types.Order) {
	t.Helper()
	assert.Equal(t, "algo:1", o.ID)
	assert.Equal(t, types.OrderSideBuy, o.Side)
	assert.Equal(t, types.OrderTypeStopLoss, o.Type)
	assert.Equal(t, 1.1, o.Quantity)
	assert.Equal(t, 97.2, o.StopPrice)
	assert.True(t, o.ReduceOnly)
}

// A read that fails at first is tried again: the stop goes out whole, once.
func TestTrackReadsAgain(t *testing.T) {
	e, x, _, pub := readBackRig(t)
	x.getFails = map[string]int{"algo:1": 2}
	e.track(context.Background(), x, "binance_futures", "AAVEUSDT", "algo:1")
	assert.Equal(t, 3, x.gets["algo:1"])
	require.Len(t, pub.full, 1)
	whole(t, pub.full[0])
}

// Every read fails: the stop is reported as the open orders show it.
func TestTrackFromOpenOrders(t *testing.T) {
	e, x, c, pub := readBackRig(t)
	x.getFails = map[string]int{"algo:1": 99}
	x.open = []*types.Order{aaveStop()}
	e.track(context.Background(), x, "binance_futures", "AAVEUSDT", "algo:1")
	assert.Equal(t, 1+len(readBackWaits), x.gets["algo:1"])
	require.Len(t, pub.full, 1)
	whole(t, pub.full[0])
	assert.False(t, c.state.Orders["algo:1"].Sparse)
}

// Found nowhere: reported by its id, then whole at the first good read by
// Follow, and not again after that.
func TestTrackSparseHealedByFollow(t *testing.T) {
	e, x, c, pub := readBackRig(t)
	x.getFails = map[string]int{"algo:1": 99}
	x.listErr = errors.New("binance: listing open conditional orders: -1021")
	e.track(context.Background(), x, "binance_futures", "AAVEUSDT", "algo:1")
	require.Len(t, pub.full, 1)
	assert.Equal(t, types.OrderStatusNew, pub.full[0].Status)
	assert.Empty(t, pub.full[0].Side)
	assert.True(t, c.state.Orders["algo:1"].Sparse)

	venueFor := func(context.Context, string) (orderexec.Venue, error) { return x, nil }
	ctx := context.Background()
	// Still no answer: nothing new to report.
	require.NoError(t, c.Follow(ctx, venueFor, "binance_futures"))
	require.Len(t, pub.full, 1)

	// The venue answers: the stop goes out whole, at the same status.
	x.getFails["algo:1"] = 0
	require.NoError(t, c.Follow(ctx, venueFor, "binance_futures"))
	require.Len(t, pub.full, 2)
	whole(t, pub.full[1])
	assert.Equal(t, types.OrderStatusNew, pub.full[1].Status)
	assert.False(t, c.state.Orders["algo:1"].Sparse)

	require.NoError(t, c.Follow(ctx, venueFor, "binance_futures"))
	assert.Len(t, pub.full, 2, "reported whole once")
}

// The mark survives a restart: a console file written while the stop was
// unread still has Follow report it whole.
func TestSparseKeptAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	c, _ := openConsole(t, path)
	c.Track(&types.Order{ID: "algo:1", Symbol: "AAVEUSDT", Status: types.OrderStatusNew})
	again, pub := openConsole(t, path)
	assert.True(t, again.state.Orders["algo:1"].Sparse)
	x := &exchange{orders: map[string]*types.Order{"algo:1": aaveStop()},
		positions: []*types.Position{{Symbol: "AAVEUSDT", Side: "SHORT", Size: 1.1}}}
	require.NoError(t, again.Follow(context.Background(), func(context.Context, string) (orderexec.Venue, error) { return x, nil }, "binance_futures"))
	require.Len(t, pub.full, 1)
	whole(t, pub.full[0])
}
