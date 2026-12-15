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

// Stop rules (Milestone 3a): the ladder long (filled at 65000, stop 64000,
// targets 66000 / 66500 / 67000) with rules instead of StopToEntry. The rig's
// min_stop_gap is 0.2%.

func ruledLadder(id string, rules ...orderplan.StopRule) ManualRequest {
	r := ladderLong(id)
	r.Order.StopToEntry = false
	r.Order.StopRules = rules
	return r
}

// openRuled opens the ruled ladder; what rests: sl-2 and tp-3 … tp-5.
func openRuled(t *testing.T, e *Executor, srv *server, x *exchange, rules ...orderplan.StopRule) {
	t.Helper()
	x.numbered = true
	e.HandleManual(context.Background(), ruledLadder("rq-1", rules...))
	require.Equal(t, RequestPlaced, srv.requests["rq-1"], srv.manualDocs["rq-1"].Error)
	x.holds(0.02)
	x.rests(stopAt("sl-2", 64000), targetAt("tp-3", 66000, 0.01), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
}

// fill1 fills the first target with the price at mark.
func fill1(x *exchange, mark float64, stop *types.Order) {
	x.mark = mark
	x.answer("tp-3", types.Order{Status: types.OrderStatusFilled})
	x.holds(0.01)
	x.rests(stop, targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
}

var (
	t1ToEntry   = orderplan.StopRule{On: orderplan.OnTargetFill, Target: 1, To: orderplan.ToEntry}
	t2ToTarget1 = orderplan.StopRule{On: orderplan.OnTargetFill, Target: 2, To: orderplan.ToTarget, ToTarget: 1}
)

// The user's example: after target 1 the stop to the entry, after target 2
// to target 1.
func TestStopRules_AfterTargets(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry, t2ToTarget1)
	p := book.List()[0]
	assert.Equal(t, []orderplan.StopRule{t1ToEntry, t2ToTarget1}, p.StopRules)
	assert.Equal(t, 64000.0, p.InitStop)

	fill1(x, 66100, stopAt("sl-2", 64000))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65000", x.placed[len(x.placed)-1], "after target 1: the stop to the entry for the 0.01 left")
	assert.Equal(t, []string{"sl-2"}, x.cancelled, "then the old stop goes")
	p = book.List()[0]
	assert.Equal(t, []string{ruleDone, ""}, p.StopState)
	assert.Equal(t, "sl-6", p.StopID)

	x.rests(stopAt("sl-6", 65000), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 6, "moved once")

	x.mark = 66600
	x.answer("tp-4", types.Order{Status: types.OrderStatusFilled})
	x.holds(0.005)
	x.rests(stopAt("sl-6", 65000), targetAt("tp-5", 67000, 0.005))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.005 @ 66000", x.placed[len(x.placed)-1], "after target 2: the stop to target 1")
	assert.Equal(t, []string{"sl-2", "sl-6"}, x.cancelled)
	assert.Equal(t, []string{ruleDone, ruleDone}, book.List()[0].StopState)

	x.rests(stopAt("sl-7", 66000), targetAt("tp-5", 67000, 0.005))
	e.ReportState(context.Background())
	pos := srv.states[len(srv.states)-1].Positions[0]
	assert.Equal(t, []orderplan.StopRule{t1ToEntry, t2ToTarget1}, pos.StopRules)
	assert.Equal(t, []string{ruleDone, ruleDone}, pos.StopRulesState)
}

// Bug #113 (trade R7): the step read the position before target 1 filled,
// then saw the fill: the stop moved to the entry is for the size left (0.01),
// read again before it is placed, not the 0.02 of the first read.
func TestStopRules_TheSizeLeftIsReadAgain(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry)
	fill1(x, 66100, stopAt("sl-2", 64000))
	x.stale = []*types.Position{{Symbol: "BTCUSDT", Side: "LONG", Size: 0.02, EntryPrice: 64500}}
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65000", x.placed[len(x.placed)-1], "the size left, not the read from before the fill")
	assert.Equal(t, []string{"sl-2"}, x.cancelled)
	assert.Equal(t, []string{ruleDone}, book.List()[0].StopState)
}

// The position gone by the time the stop moves (the last target filled
// meanwhile): no stop is placed, the old one stays, the rule stays due.
func TestStopRules_NoPositionBeforeTheMove(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry)
	fill1(x, 66100, stopAt("sl-2", 64000))
	x.stale = []*types.Position{{Symbol: "BTCUSDT", Side: "LONG", Size: 0.01, EntryPrice: 64500}}
	x.positions = nil
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5, "no new stop")
	assert.Empty(t, x.cancelled, "the old stop stays")
	assert.Equal(t, []string{ruleDue}, book.List()[0].StopState)
}

// +1R (the fill 65000, the stop 64000: 66000) moves the stop to the entry +
// fees, with no target filled.
func TestStopRules_PlusOneR(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, orderplan.StopRule{On: orderplan.OnPriceReach, R: 1, To: orderplan.ToEntryFees})
	x.mark = 65900
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5, "not +1R yet")
	assert.Equal(t, []string{""}, book.List()[0].stopStates())

	x.mark = 66000
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.02 @ 65065", x.placed[len(x.placed)-1], "the entry + 0.1%")
	assert.Equal(t, []string{ruleDone}, book.List()[0].StopState)
}

// Too near the price, the move waits (and the wait is written down, so a
// restart keeps it); once the price is away, it goes.
func TestStopRules_WaitsWithinTheGap(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry)
	fill1(x, 65100, stopAt("sl-2", 64000))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5, "65000 is within 0.2% of 65100: it waits")
	assert.Equal(t, []string{ruleDue}, book.List()[0].StopState)

	again, err := OpenPlanBook(book.path)
	require.NoError(t, err)
	assert.Equal(t, []string{ruleDue}, again.List()[0].StopState, "written down")

	x.mark = 65200
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65000", x.placed[len(x.placed)-1])
	assert.Equal(t, []string{ruleDone}, book.List()[0].StopState)
}

// With the price back at the entry when target 1 fills, the stop stays (a stop
// there would fire at once) and the rule waits; once the price is away again,
// the stop moves (since 3b: the 3a real test T8 skipped it for good).
func TestStopRules_WaitsWhileThePriceIsBack(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry)
	fill1(x, 64900, stopAt("sl-2", 64000))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5)
	assert.Equal(t, []string{ruleDue}, book.List()[0].StopState)

	x.mark = 66200
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65000", x.placed[len(x.placed)-1])
	assert.Equal(t, []string{ruleDone}, book.List()[0].StopState)
}

// A stop already there (or past it) is left as it is: only tighter.
func TestStopRules_OnlyTighter(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry)
	fill1(x, 66100, stopAt("sl-9", 65500))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5)
	assert.Empty(t, x.cancelled)
	assert.Equal(t, []string{ruleDone}, book.List()[0].StopState)
}

// Two rules due in one round: the tighter moves the stop, once, and both are
// done.
func TestStopRules_TheTightestOfARound(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry, orderplan.StopRule{On: orderplan.OnPriceReach, Price: 66050, To: orderplan.ToPrice, ToPrice: 65500})
	fill1(x, 66100, stopAt("sl-2", 64000))
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"BUY MARKET 0.02", "SELL STOP 0.02 @ 64000", "SELL TARGET 0.01 @ 66000", "SELL TARGET 0.005 @ 66500", "SELL TARGET 0.005 @ 67000",
		"SELL STOP 0.01 @ 65500"}, x.placed)
	assert.Equal(t, []string{ruleDone, ruleDone}, book.List()[0].StopState)
}

// A bar's close: only the bars after the fill count, read with the
// conditions' reader.
func TestStopRules_OnABarClose(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	openRuled(t, e, srv, x, orderplan.StopRule{On: orderplan.OnBarClose, Timeframe: "1h", Kind: orderplan.CloseAbove, Price: 66200, To: orderplan.ToEntry})
	assert.Equal(t, t0.Truncate(time.Hour), book.List()[0].Checked["1h"], "the bar open at the fill does not count")
	x.mark = 66300

	x.bar("1h", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), time.Hour, 66150)
	move(time.Date(2026, 11, 29, 11, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5, "66150 is not above 66200")
	assert.Equal(t, []string{""}, book.List()[0].stopStates())

	x.bar("1h", time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC), time.Hour, 66250)
	move(time.Date(2026, 11, 29, 12, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.02 @ 65000", x.placed[len(x.placed)-1])
	assert.Equal(t, []string{ruleDone}, book.List()[0].StopState)
	assert.Equal(t, 2, x.barReads)
}

// A plan from before 3a (StopToEntry, moved already) keeps its first rule done.
func TestStopRules_PlanFromBefore(t *testing.T) {
	p := TradePlan{StopToEntry: true, StopMoved: true, StopRules: []orderplan.StopRule{t2ToTarget1}}
	assert.Equal(t, []orderplan.StopRule{orderplan.StopToEntryRule(), t2ToTarget1}, p.rules())
	assert.Equal(t, []string{ruleDone, ""}, p.stopStates())
}

// Where nothing follows the position, stop rules are refused.
func TestStopRules_NeedTheManager(t *testing.T) {
	e, srv, x := rig(t)
	e.cfg.Venue = "binance_futures"
	e.AsManager("bots-1")
	r := manualLong("rq-1")
	r.Order.Venue = "binance_futures"
	r.Order.StopRules = []orderplan.StopRule{{On: orderplan.OnPriceReach, R: 1, To: orderplan.ToEntry}}
	e.HandleManual(context.Background(), r)
	assert.Contains(t, srv.manualDocs["rq-1"].Error, "stop rules on binance_futures need the order manager")
	assert.Empty(t, x.placed)
}
