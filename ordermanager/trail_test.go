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

// Trailing (Milestone 3b): the ladder long (filled at 65000, stop 64000,
// targets 66000 / 66500 / 67000) with a trail instead of StopToEntry. The rig's
// min_stop_gap is 0.2%; the clock starts at t0, 10:07 UTC.

// ohlc is a closed bar of tf opening at open.
func (x *exchange) ohlc(tf string, open time.Time, d time.Duration, high, low, close float64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.bars == nil {
		x.bars = map[string][]*types.Candle{}
	}
	x.bars[tf] = append(x.bars[tf], &types.Candle{OpenTime: open, CloseTime: open.Add(d), High: high, Low: low, Close: close})
}

func at(h, m int) time.Time { return time.Date(2026, 11, 29, h, m, 0, 0, time.UTC) }

func five(x *exchange, h, m int, high, low, close float64) {
	x.ohlc("5m", at(h, m), 5*time.Minute, high, low, close)
}

// openTrailed opens the trailed ladder at t0; what rests: sl-2 and tp-3 … tp-5.
// move sets the clock.
func openTrailed(t *testing.T, tr orderplan.Trail) (e *Executor, srv *server, x *exchange, book *PlanBook, move func(time.Time)) {
	t.Helper()
	e, srv, x, book = binanceManager(t)
	move = clocked(e)
	x.numbered = true
	r := ladderLong("rq-1")
	r.Order.StopToEntry = false
	r.Order.Trail = &tr
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-1"], srv.manualDocs["rq-1"].Error)
	x.holds(0.02)
	x.rests(stopAt("sl-2", 64000), targetAt("tp-3", 66000, 0.01), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	return e, srv, x, book, move
}

// The stop follows the last 2 bars' low, only up.
func TestTrail_ByTheLastBars(t *testing.T) {
	e, srv, x, book, move := openTrailed(t, orderplan.Trail{Start: orderplan.TrailNow, Timeframe: "5m", By: orderplan.ByBars, Bars: 2})
	e.FollowPlans(context.Background())
	p := book.List()[0]
	assert.Equal(t, t0, p.TrailFrom, "started at the fill")
	assert.Equal(t, at(10, 5), p.TrailChecked, "the bar open at the start counts once it closes")
	assert.Len(t, x.placed, 5)

	five(x, 9, 55, 65100, 64500, 64900)
	five(x, 10, 0, 65050, 64600, 65000)
	five(x, 10, 5, 65300, 64900, 65200)
	x.mark = 65200
	move(at(10, 10).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.02 @ 64599.9", x.placed[len(x.placed)-1], "the lower low of the last 2 bars (64600), less a tick")
	assert.Equal(t, []string{"sl-2"}, x.cancelled)
	p = book.List()[0]
	assert.Equal(t, 65200.0, p.TrailBest, "the bar that opened before the start counts by its close")
	assert.False(t, p.TrailDue)
	again, err := OpenPlanBook(book.path)
	require.NoError(t, err)
	q := again.List()[0]
	assert.Equal(t, []any{t0, at(10, 10), 65200.0, 64599.9}, []any{q.TrailFrom, q.TrailChecked, q.TrailBest, q.TrailLevel}, "written down: a restart carries on")

	x.rests(stopAt("sl-6", 64599.9), targetAt("tp-3", 66000, 0.01), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	five(x, 10, 10, 65600, 65300, 65500)
	x.mark = 65500
	move(at(10, 15).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.02 @ 64899.9", x.placed[len(x.placed)-1])
	assert.Equal(t, 65600.0, book.List()[0].TrailBest)

	// A lower low: the stop does not go down.
	x.rests(stopAt("sl-7", 64899.9), targetAt("tp-3", 66000, 0.01), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	five(x, 10, 15, 65550, 64800, 65000)
	x.mark = 65000
	move(at(10, 20).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 7, "only tighter")

	e.ReportState(context.Background())
	pos := srv.states[len(srv.states)-1].Positions[0]
	require.NotNil(t, pos.Trail)
	assert.Equal(t, orderplan.ByBars, pos.Trail.By)
	assert.Equal(t, t0, pos.TrailStarted)
	assert.Equal(t, 65600.0, pos.TrailBest)
	assert.Equal(t, 64799.9, pos.TrailLevel, "where the trail last wanted the stop")
}

// A step smaller than 0.05% of the price is not worth an order.
func TestTrail_TheMinimumStep(t *testing.T) {
	e, _, x, _, move := openTrailed(t, orderplan.Trail{Start: orderplan.TrailNow, Timeframe: "5m", By: orderplan.ByBars, Bars: 1})
	e.FollowPlans(context.Background())
	five(x, 10, 5, 65300, 64900, 65200)
	x.mark = 65200
	move(at(10, 10).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	require.Equal(t, "SELL STOP 0.02 @ 64899.9", x.placed[len(x.placed)-1])

	x.rests(stopAt("sl-6", 64899.9), targetAt("tp-3", 66000, 0.01), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	five(x, 10, 10, 65400, 64920, 65300)
	x.mark = 65300
	move(at(10, 15).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 6, "64919.9 is 20 above the stop, under 0.05% of 65300 (32.65)")

	five(x, 10, 15, 65500, 65000, 65400)
	x.mark = 65400
	move(at(10, 20).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.02 @ 64999.9", x.placed[len(x.placed)-1], "100 up is worth it")
}

// Too near the price, the bar's step is skipped; the next bar computes it again.
func TestTrail_TheGapSkip(t *testing.T) {
	e, _, x, book, move := openTrailed(t, orderplan.Trail{Start: orderplan.TrailNow, Timeframe: "5m", By: orderplan.ByPercent, Percent: 0.25})
	e.FollowPlans(context.Background())
	five(x, 10, 5, 65400, 65000, 65100)
	x.mark = 65000
	move(at(10, 10).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5, "65100 × 0.9975 = 64937.2 is within 0.2% of 65000")
	p := book.List()[0]
	assert.Equal(t, 64937.2, p.TrailLevel)
	assert.False(t, p.TrailDue, "skipped, not carried")

	x.mark = 65300
	move(at(10, 12))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5, "not tried again before the next bar")

	five(x, 10, 10, 65500, 65050, 65450)
	x.mark = 65500
	move(at(10, 15).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.02 @ 65336.2", x.placed[len(x.placed)-1], "65500 × 0.9975")
}

// After target 1, by 2 × ATR(5) on 1h bars: the ATR reads the bars before the
// start too.
func TestTrail_ATRAfterTarget1(t *testing.T) {
	e, _, x, book, move := openTrailed(t, orderplan.Trail{Start: orderplan.TrailAfterTarget, StartTarget: 1, Timeframe: "1h", By: orderplan.ByATR, ATRPeriod: 5, ATRMult: 2})
	for h := 40; h >= 1; h-- { // true ranges of 100
		x.ohlc("1h", at(10, 0).Add(-time.Duration(h)*time.Hour), time.Hour, 65050, 64950, 65000)
	}
	e.FollowPlans(context.Background())
	assert.True(t, book.List()[0].TrailFrom.IsZero(), "not before target 1")

	fill1(x, 66100, stopAt("sl-2", 64000))
	e.FollowPlans(context.Background())
	p := book.List()[0]
	assert.Equal(t, t0, p.TrailFrom)
	assert.Equal(t, 66100.0, p.TrailBest, "the price at the start")
	assert.Len(t, x.placed, 5)

	// The bar's true range is 1300 (from the close 65000 to 66300): ATR(5) =
	// (4 × 100 + 1300) / 5 = 340; the best is its close (it opened before the
	// start), 66200; 66200 − 2 × 340.
	x.ohlc("1h", at(10, 0), time.Hour, 66300, 66100, 66200)
	x.mark = 66200
	move(at(11, 0).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65520", x.placed[len(x.placed)-1], "for the 0.01 left")
	assert.Equal(t, 1, x.barReads, "no bars read before the start")
}

// The manager down for 4 bars: one read catches up, and the stop lands where
// it would have been, in one move.
func TestTrail_CatchesUpAfterAGap(t *testing.T) {
	e, _, x, _, move := openTrailed(t, orderplan.Trail{Start: orderplan.TrailNow, Timeframe: "5m", By: orderplan.ByBars, Bars: 1})
	e.FollowPlans(context.Background())
	five(x, 10, 5, 65200, 64900, 65100)
	five(x, 10, 10, 65400, 65100, 65300)
	five(x, 10, 15, 65600, 65300, 65500)
	five(x, 10, 20, 65800, 65500, 65700)
	x.mark = 65700
	move(at(10, 25).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"BUY MARKET 0.02", "SELL STOP 0.02 @ 64000", "SELL TARGET 0.01 @ 66000", "SELL TARGET 0.005 @ 66500", "SELL TARGET 0.005 @ 67000",
		"SELL STOP 0.02 @ 65499.9"}, x.placed)
	assert.Equal(t, 1, x.barReads)
}

// A rule and the trail in one round: the tighter moves the stop, once.
func TestTrail_WithARule(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	x.numbered = true
	r := ladderLong("rq-1")
	r.Order.StopToEntry = false
	r.Order.StopRules = []orderplan.StopRule{t1ToEntry}
	r.Order.Trail = &orderplan.Trail{Start: orderplan.TrailNow, Timeframe: "5m", By: orderplan.ByBars, Bars: 1}
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-1"], srv.manualDocs["rq-1"].Error)
	x.holds(0.02)
	x.rests(stopAt("sl-2", 64000), targetAt("tp-3", 66000, 0.01), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	e.FollowPlans(context.Background())

	five(x, 10, 5, 66100, 64500, 66000)
	fill1(x, 66100, stopAt("sl-2", 64000))
	move(at(10, 10).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65000", x.placed[len(x.placed)-1], "the entry (65000) is tighter than the trail (64499.9)")
	assert.Len(t, x.placed, 6, "one move")
	p := book.List()[0]
	assert.Equal(t, []string{ruleDone}, p.StopState)
	assert.False(t, p.TrailDue)
}

// A short trails down, by 1% from the price 64500.
func TestTrail_AShort(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	x.numbered = true
	r := ManualRequest{Request: "rq-s", Order: ManualOrder{Venue: "binance_futures", Pair: "BTCUSDT", Side: "short", EntryType: "market", Qty: 0.02, Stop: 66000, Target: 63000,
		Trail: &orderplan.Trail{Start: orderplan.TrailAtPrice, StartPrice: 64500, Timeframe: "1h", By: orderplan.ByPercent, Percent: 1}}}
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-s"], srv.manualDocs["rq-s"].Error)
	x.mu.Lock()
	x.positions = []*types.Position{{Symbol: "BTCUSDT", Side: "SHORT", Size: 0.02, EntryPrice: 65000}}
	x.mu.Unlock()
	x.rests(stopAt("sl-2", 66000), targetAt("tp-3", 63000, 0.02))
	e.FollowPlans(context.Background())
	assert.True(t, book.List()[0].TrailFrom.IsZero(), "not at 65000")

	x.mark = 64400
	e.FollowPlans(context.Background())
	assert.Equal(t, 64400.0, book.List()[0].TrailBest, "started at 64400")

	x.ohlc("1h", at(10, 0), time.Hour, 64600, 64200, 64300)
	x.mark = 64300
	move(at(11, 0).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, "BUY STOP 0.02 @ 64943", x.placed[len(x.placed)-1], "the close 64300 (the bar opened before the start) × 1.01")

	x.rests(stopAt("sl-4", 64943), targetAt("tp-3", 63000, 0.02))
	x.ohlc("1h", at(11, 0), time.Hour, 64500, 63800, 64000)
	x.mark = 64000
	move(at(12, 0).Add(5 * time.Second))
	e.FollowPlans(context.Background())
	assert.Equal(t, "BUY STOP 0.02 @ 64438", x.placed[len(x.placed)-1], "the low 63800 × 1.01")
	assert.Equal(t, 63800.0, book.List()[0].TrailBest)
}

// Where nothing follows the position, a trail is refused.
func TestTrail_NeedsTheManager(t *testing.T) {
	e, srv, x := rig(t)
	e.cfg.Venue = "binance_futures"
	e.AsManager("bots-1")
	r := manualLong("rq-1")
	r.Order.Venue = "binance_futures"
	r.Order.Trail = &orderplan.Trail{Start: orderplan.TrailNow, Timeframe: "5m", By: orderplan.ByBars, Bars: 2}
	e.HandleManual(context.Background(), r)
	assert.Contains(t, srv.manualDocs["rq-1"].Error, "a trail on binance_futures needs the order manager")
	assert.Empty(t, x.placed)
}
