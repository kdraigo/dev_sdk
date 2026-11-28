package orderexec

import (
	"context"
	"errors"
	"testing"

	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A manual ticket (an order the user placed by hand) may lack its target, or
// its stop when the order manager does not require one.

func manual(stop, target float64) orderplan.Ticket {
	t := ticket(orderplan.Long)
	t.Manual, t.Stop, t.Target = true, stop, target
	return t
}

func TestOpenManual_BothLegs(t *testing.T) {
	v := &venue{entry: filled}
	res, err := Open(context.Background(), v, manual(64000, 67000), fast())
	require.NoError(t, err)
	assert.True(t, res.Protected)
	assert.Equal(t, "bracket SELL 0.01 tp 67000 sl 64000", v.calls[len(v.calls)-1], "both legs go as a bracket, as for the AI's tickets")
}

func TestOpenManual_StopOnly(t *testing.T) {
	v := &venue{entry: filled}
	res, err := Open(context.Background(), v, manual(64000, 0), fast())
	require.NoError(t, err)
	assert.True(t, res.Protected)
	assert.Equal(t, "sl-new", res.StopID)
	assert.Empty(t, res.TargetID)
	assert.Equal(t, []string{"leverage BTCUSDT 3", "entry BUY MARKET 0.01 BTCUSDT", "stop SELL 0.01 @ 64000"}, v.calls)
}

func TestOpenManual_StopFailsClosesThePosition(t *testing.T) {
	v := &venue{entry: filled, stopErr: errors.New("would trigger immediately")}
	res, err := Open(context.Background(), v, manual(64000, 0), fast())
	assert.ErrorContains(t, err, "the stop could not be placed (would trigger immediately), so the position was closed at market")
	assert.True(t, res.Flattened)
	assert.Equal(t, "close SELL MARKET 0.01 reduce-only", v.calls[len(v.calls)-1])

	v = &venue{entry: filled, stopErr: errors.New("timeout"), closeErr: errors.New("timeout")}
	_, err = Open(context.Background(), v, manual(64000, 0), fast())
	assert.ErrorIs(t, err, ErrUnprotected)
}

func TestOpenManual_TargetOnly(t *testing.T) {
	v := &venue{entry: filled}
	res, err := Open(context.Background(), v, manual(0, 67000), fast())
	require.NoError(t, err)
	assert.False(t, res.Protected, "a target is no protection")
	assert.Equal(t, "tp-new", res.TargetID)
	assert.Equal(t, "target SELL 0.01 @ 67000", v.calls[len(v.calls)-1])

	v = &venue{entry: filled, targetErr: errors.New("rejected")}
	_, err = Open(context.Background(), v, manual(0, 67000), fast())
	assert.ErrorContains(t, err, "open with no stop and no target")
}

func TestOpenManual_Neither(t *testing.T) {
	v := &venue{entry: filled}
	res, err := Open(context.Background(), v, manual(0, 0), fast())
	require.NoError(t, err)
	assert.False(t, res.Protected)
	assert.Equal(t, []string{"leverage BTCUSDT 3", "entry BUY MARKET 0.01 BTCUSDT"}, v.calls, "nothing after the entry, as the order asked")
}

// Only a manual ticket may lack a leg, and a limit entry still needs both.
func TestOpenManual_Refusals(t *testing.T) {
	tk := ticket(orderplan.Long)
	tk.Target = 0
	_, err := Open(context.Background(), &venue{entry: filled}, tk, fast())
	assert.ErrorContains(t, err, "incomplete")

	tk = manual(64000, 0)
	tk.EntryType, tk.Entry = orderplan.AtLimit, 64900
	_, err = Open(context.Background(), protectedVenue{venue: &venue{}}, tk, fast())
	assert.ErrorContains(t, err, "a limit entry needs both its stop and its target")
}

// A fill answered without its price is read back once for it (wiki bug #83).
func TestOpen_FillWithoutPriceIsReadBack(t *testing.T) {
	answer := types.Order{ID: "e-1", Status: types.OrderStatusFilled, Quantity: 0.01}
	v := &venue{entry: answer, reads: []types.Order{{ID: "e-1", Status: types.OrderStatusFilled, Quantity: 0.01, FilledQty: 0.01, AveragePrice: 65012.5}}}
	res, err := Open(context.Background(), v, ticket(orderplan.Long), fast())
	require.NoError(t, err)
	assert.Equal(t, 65012.5, res.AvgPrice)
	assert.Equal(t, 0.01, res.Filled)

	// A complete answer needs no read.
	v = &venue{entry: filled, reads: []types.Order{{ID: "e-1", Status: types.OrderStatusFilled, FilledQty: 0.01, AveragePrice: 1}}}
	res, err = Open(context.Background(), v, ticket(orderplan.Long), fast())
	require.NoError(t, err)
	assert.Equal(t, 65010.0, res.AvgPrice)
}
