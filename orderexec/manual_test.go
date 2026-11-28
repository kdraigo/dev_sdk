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

// A limit entry on a venue that holds no stop on an order rests beside a
// reduce-only stop for its whole size (Options.Backstop).
func limitTicket() orderplan.Ticket {
	tk := ticket(orderplan.Long)
	tk.EntryType, tk.Entry = orderplan.AtLimit, 64500
	return tk
}

func TestOpen_LimitWithBackstop(t *testing.T) {
	resting := types.Order{ID: "e-1", Status: types.OrderStatusNew, Quantity: 0.01, Price: 64500}
	v := &venue{entry: resting}
	o := fast()
	o.Backstop = true
	res, err := Open(context.Background(), v, limitTicket(), o)
	require.NoError(t, err)
	assert.Equal(t, "e-1", res.EntryID)
	assert.Equal(t, "sl-new", res.StopID)
	assert.True(t, res.Protected, "protected from the fill on")
	assert.Zero(t, res.Filled)
	assert.Equal(t, []string{"leverage BTCUSDT 3", "entry BUY LIMIT 0.01 BTCUSDT", "stop SELL 0.01 @ 64000"}, v.calls)
	assert.Contains(t, res.Notes[0], "the target (67000) is placed when it fills")

	_, err = Open(context.Background(), &venue{entry: resting}, limitTicket(), fast())
	assert.ErrorIs(t, err, ErrLimitEntry, "only a caller that follows the fill asks for a backstop")
}

func TestOpen_LimitBackstopFails(t *testing.T) {
	resting := types.Order{ID: "e-1", Status: types.OrderStatusNew, Quantity: 0.01, Price: 64500}
	v := &venue{entry: resting, stopErr: errors.New("rejected")}
	o := fast()
	o.Backstop = true
	_, err := Open(context.Background(), v, limitTicket(), o)
	assert.ErrorContains(t, err, "so the limit entry was taken back: nothing rests")
	assert.Contains(t, v.calls, "cancel e-1", "the entry does not rest without its stop")

	// It filled before it could be taken back: what filled is closed.
	v = &venue{entry: resting, stopErr: errors.New("rejected"), positions: []*types.Position{{Symbol: "BTCUSDT", Side: "LONG", Size: 0.01}}, flatOnClose: true}
	res, err := Open(context.Background(), v, limitTicket(), o)
	assert.ErrorContains(t, err, "the backstop stop could not be placed")
	assert.True(t, res.Flattened)
}

// Several targets: the stop for what filled, then each target for its part.
func ladderTicket() orderplan.Ticket {
	tk := ticket(orderplan.Long)
	tk.StepSize = 0.001
	tk.Targets = []orderplan.TargetLeg{{Price: 66000, Fraction: 0.5}, {Price: 66500, Fraction: 0.25}, {Price: 67000, Fraction: 0.25}}
	return tk
}

func TestOpen_SeveralTargets(t *testing.T) {
	v := &venue{entry: filled}
	res, err := Open(context.Background(), v, ladderTicket(), fast())
	require.NoError(t, err)
	assert.True(t, res.Protected)
	assert.Equal(t, "sl-new", res.StopID)
	assert.Equal(t, []string{"tp-new", "tp-new", "tp-new"}, res.TargetIDs)
	assert.Equal(t, []string{"leverage BTCUSDT 3", "entry BUY MARKET 0.01 BTCUSDT", "stop SELL 0.01 @ 64000",
		"target SELL 0.005 @ 66000", "target SELL 0.002 @ 66500", "target SELL 0.003 @ 67000"}, v.calls)
}

// A target that fails leaves its part on the stop, for the caller to place
// again; a stop that fails closes the position.
func TestOpen_SeveralTargetsFailures(t *testing.T) {
	v := &venue{entry: filled, targetErr: errors.New("timeout")}
	res, err := Open(context.Background(), v, ladderTicket(), fast())
	require.NoError(t, err, "the stop protects the whole position")
	assert.True(t, res.Protected)
	assert.Equal(t, []string{"", "", ""}, res.TargetIDs)
	assert.Contains(t, res.Notes[len(res.Notes)-1], "target 1 (0.005 at 66000): timeout")

	v = &venue{entry: filled, stopErr: errors.New("rejected")}
	res, err = Open(context.Background(), v, ladderTicket(), fast())
	assert.ErrorContains(t, err, "the stop could not be placed")
	assert.True(t, res.Flattened)

	ids, err := PlaceTargets(context.Background(), &venue{}, "binance_futures", "BTCUSDT", types.OrderSideSell, ladderTicket().Targets, []string{"tp-1", "", ""}, 0.003, 0.001, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"tp-1", "", "tp-new"}, ids, "placed only what was missing; a part of nothing is skipped")
}
