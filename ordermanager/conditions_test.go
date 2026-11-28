package ordermanager

import (
	"context"
	"testing"
	"time"

	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Conditions (Milestone 2c): checked on the bars that closed after the order,
// read once each bar closes.

var t0 = time.Date(2026, 11, 29, 10, 7, 0, 0, time.UTC)

// clocked sets the executor's clock, moved by the returned func.
func clocked(e *Executor) func(time.Time) {
	now := t0
	e.now = func() time.Time { return now }
	return func(t time.Time) { now = t }
}

// bar is a closed bar of tf opening at open, closing at close.
func (x *exchange) bar(tf string, open time.Time, d time.Duration, close float64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.bars == nil {
		x.bars = map[string][]*types.Candle{}
	}
	x.bars[tf] = append(x.bars[tf], &types.Candle{OpenTime: open, CloseTime: open.Add(d), Close: close})
}

func TestCondition_CancelsTheEntry(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	r := limitLong("rq-c")
	r.Order.Conditions = []orderplan.Condition{{Kind: orderplan.CloseBelow, Timeframe: "1h", Price: 64400, Applies: orderplan.OnEntry}}
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-c"], srv.manualDocs["rq-c"].Error)
	p := book.List()[0]
	assert.Equal(t, t0.Truncate(time.Hour), p.Checked["1h"], "the bar open at placing does not count")
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusNew})
	x.answer(p.StopID, types.Order{Status: types.OrderStatusNew})

	move(t0.Add(20 * time.Minute))
	e.FollowPlans(context.Background())
	assert.Zero(t, x.barReads, "no bar closed since: nothing read")

	// The 10:00 bar closes at 64,450: not below 64,400.
	x.bar("1h", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), time.Hour, 64450)
	move(time.Date(2026, 11, 29, 11, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Equal(t, 1, x.barReads)
	assert.Empty(t, x.cancelled)
	assert.Equal(t, time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC), book.List()[0].Checked["1h"])
	e.FollowPlans(context.Background())
	assert.Equal(t, 1, x.barReads, "read once per bar")

	// The 11:00 bar closes at 64,390: the entry is cancelled.
	x.bar("1h", time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC), time.Hour, 64390)
	move(time.Date(2026, 11, 29, 12, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{p.EntryID}, x.cancelled)
	assert.Contains(t, book.List()[0].Triggered, "the 1h bar closing 11-29 12:00 UTC closed at 64390")

	// Then as any cancelled entry: its stop is taken back.
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusCanceled})
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{p.EntryID, p.StopID}, x.cancelled)
	assert.Empty(t, book.List())
}

// A bar the exchange has not served yet is read again next round.
func TestCondition_BarNotServedYet(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	r := limitLong("rq-c")
	r.Order.Conditions = []orderplan.Condition{{Kind: orderplan.CloseBelow, Timeframe: "15m", Price: 64400, Applies: orderplan.OnEntry}}
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-c"], srv.manualDocs["rq-c"].Error)
	p := book.List()[0]
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusNew})
	x.answer(p.StopID, types.Order{Status: types.OrderStatusNew})

	move(time.Date(2026, 11, 29, 10, 15, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Equal(t, time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), book.List()[0].Checked["15m"], "not served: not counted")
	x.bar("15m", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), 15*time.Minute, 64300)
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{p.EntryID}, x.cancelled, "read on the next round")
}

// A time condition cancels the entry then, instead of after 24 hours.
func TestCondition_TimeCancels(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	at := t0.Add(2 * time.Hour)
	r := limitLong("rq-t")
	r.Order.Conditions = []orderplan.Condition{{Kind: orderplan.AtTime, At: at, Applies: orderplan.OnEntry}}
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-t"], srv.manualDocs["rq-t"].Error)
	p := book.List()[0]
	assert.Equal(t, at, p.Expires)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusNew})
	x.answer(p.StopID, types.Order{Status: types.OrderStatusNew})
	move(at.Add(-time.Minute))
	e.FollowPlans(context.Background())
	assert.Empty(t, x.cancelled)
	move(at.Add(time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{p.EntryID}, x.cancelled)
	assert.Zero(t, x.barReads)
}

// A condition on the position closes it at market on the bar's close and
// takes back its exits; the plan then ends.
func TestCondition_ClosesThePosition(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	r := manualLong("rq-p")
	r.Order.Venue = "binance_futures"
	r.Order.Conditions = []orderplan.Condition{{Kind: orderplan.CloseBelow, Timeframe: "15m", Price: 64500, Applies: orderplan.OnPosition}}
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-p"], srv.manualDocs["rq-p"].Error)
	x.holds(0.01)
	x.rests(stopAt("sl", 64000), targetAt("tp", 67000, 0.01))
	e.ReportState(context.Background())
	pos := srv.states[len(srv.states)-1].Positions[0]
	require.Len(t, pos.Conditions, 1, "the Chart page shows the condition on the position")

	x.bar("15m", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), 15*time.Minute, 64600)
	move(time.Date(2026, 11, 29, 10, 15, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 2, "64,600 is not below 64,500")

	x.bar("15m", time.Date(2026, 11, 29, 10, 15, 0, 0, time.UTC), 15*time.Minute, 64480)
	move(time.Date(2026, 11, 29, 10, 30, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL MARKET 0.01", x.placed[len(x.placed)-1], "closed at market, reduce-only")
	assert.ElementsMatch(t, []string{"sl", "tp"}, x.cancelled, "its exits taken back")

	x.rests()
	e.FollowPlans(context.Background())
	assert.Empty(t, book.List(), "flat: the plan ends")
}

// The entry's condition is over once it fills: what filled is followed with
// the position's conditions only.
func TestCondition_PartialFillAfterTheEntryCondition(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	r := limitLong("rq-c")
	r.Order.Conditions = []orderplan.Condition{{Kind: orderplan.CloseBelow, Timeframe: "1h", Price: 64400, Applies: orderplan.OnEntry}}
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-c"], srv.manualDocs["rq-c"].Error)
	p := book.List()[0]
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusNew})
	x.answer(p.StopID, types.Order{Status: types.OrderStatusNew})
	x.bar("1h", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), time.Hour, 64390)
	move(time.Date(2026, 11, 29, 11, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	require.NotEmpty(t, book.List()[0].Triggered)

	x.answer(p.EntryID, types.Order{Status: types.OrderStatusCanceled, Quantity: 0.01, FilledQty: 0.004, AveragePrice: 64500})
	x.holds(0.004)
	e.FollowPlans(context.Background())
	p = book.List()[0]
	assert.Equal(t, PhaseOpen, p.Phase)
	assert.Empty(t, p.Triggered, "the entry's condition does not close what filled")
	assert.Equal(t, "SELL TARGET 0.004 @ 67000", x.placed[len(x.placed)-1])
}

func TestCondition_NeedsTheManager(t *testing.T) {
	e, srv, x := rig(t)
	e.cfg.Venue = "binance_futures"
	e.AsManager("bots-1")
	r := manualLong("rq-1")
	r.Order.Venue = "binance_futures"
	r.Order.Conditions = []orderplan.Condition{{Kind: orderplan.CloseBelow, Timeframe: "1h", Price: 64500, Applies: orderplan.OnPosition}}
	e.HandleManual(context.Background(), r)
	assert.Contains(t, srv.manualDocs["rq-1"].Error, "conditions on binance_futures need the order manager")
	assert.Empty(t, x.placed)
}
