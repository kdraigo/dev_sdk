package ordermanager

import (
	"context"
	"testing"

	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The order manager follows the positions it opens (Milestone 2b): several
// targets, the stop to the entry after the first, and the exits left resting
// taken back once the position is closed.

// ladderLong is half at 66000, a quarter at 66500 and the rest at 67000.
func ladderLong(id string) ManualRequest {
	return ManualRequest{Request: id, Order: ManualOrder{Venue: "binance_futures", Pair: "BTCUSDT", Side: "long", EntryType: "market", Qty: 0.02, Stop: 64000,
		Targets:     []orderplan.TargetLeg{{Price: 66000, Fraction: 0.5}, {Price: 66500, Fraction: 0.25}, {Price: 67000, Fraction: 0.25}},
		StopToEntry: true}}
}

// rests sets what rests on the contract: each order NEW, and listed.
func (x *exchange) rests(orders ...*types.Order) {
	x.mu.Lock()
	x.open = orders
	x.mu.Unlock()
	for _, o := range orders {
		x.answer(o.ID, types.Order{Status: types.OrderStatusNew, Type: o.Type, ReduceOnly: o.ReduceOnly})
	}
}

func stopAt(id string, price float64) *types.Order {
	return &types.Order{ID: id, Type: types.OrderTypeStopLoss, Side: types.OrderSideSell, StopPrice: price, ReduceOnly: true}
}

func targetAt(id string, price, qty float64) *types.Order {
	return &types.Order{ID: id, Type: types.OrderTypeTakeProfitLimit, Side: types.OrderSideSell, Price: price, Quantity: qty, ReduceOnly: true}
}

func openLadder(t *testing.T) (*Executor, *server, *exchange, *PlanBook) {
	t.Helper()
	e, srv, x, book := binanceManager(t)
	x.numbered = true
	e.HandleManual(context.Background(), ladderLong("rq-1"))
	require.Equal(t, RequestPlaced, srv.requests["rq-1"], srv.manualDocs["rq-1"].Error)
	x.holds(0.02)
	x.rests(stopAt("sl-2", 64000), targetAt("tp-3", 66000, 0.01), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	return e, srv, x, book
}

func TestLadder_Opens(t *testing.T) {
	e, srv, x, book := openLadder(t)
	assert.Equal(t, []string{"BUY MARKET 0.02", "SELL STOP 0.02 @ 64000", "SELL TARGET 0.01 @ 66000", "SELL TARGET 0.005 @ 66500", "SELL TARGET 0.005 @ 67000"}, x.placed)
	plans := book.List()
	require.Len(t, plans, 1)
	p := plans[0]
	assert.Equal(t, PhaseOpen, p.Phase)
	assert.Equal(t, []string{"tp-3", "tp-4", "tp-5"}, p.TargetIDs)
	assert.Equal(t, "sl-2", p.StopID)
	assert.True(t, p.StopToEntry)

	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5, "nothing filled: nothing done")
	assert.Empty(t, x.cancelled)

	e.ReportState(context.Background())
	pos := srv.states[len(srv.states)-1].Positions[0]
	assert.True(t, pos.Followed)
	assert.Equal(t, 3, pos.TargetsTotal)
	assert.Equal(t, 66000.0, pos.Target, "the nearest target")
	assert.Equal(t, []TargetState{{ID: "tp-3", Price: 66000, Qty: 0.01}, {ID: "tp-4", Price: 66500, Qty: 0.005}, {ID: "tp-5", Price: 67000, Qty: 0.005}}, pos.Targets)
}

// The first target fills: the stop moves to the entry for what is left; the
// others fill; the last one ends the plan and takes the stop back.
func TestLadder_ToTheEnd(t *testing.T) {
	e, _, x, book := openLadder(t)
	x.mark = 66100
	x.answer("tp-3", types.Order{Status: types.OrderStatusFilled})
	x.holds(0.01)
	x.rests(stopAt("sl-2", 64000), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65000", x.placed[len(x.placed)-1], "the stop to the entry (the fill was at 65000) for the 0.01 left")
	assert.Equal(t, []string{"sl-2"}, x.cancelled, "then the old stop goes")
	p := book.List()[0]
	assert.True(t, p.StopMoved)
	assert.Equal(t, []string{"tp-3"}, p.Done)
	assert.Equal(t, "sl-6", p.StopID)

	x.rests(stopAt("sl-6", 65000), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 6, "moved once")

	x.answer("tp-4", types.Order{Status: types.OrderStatusFilled})
	x.holds(0.005)
	x.rests(stopAt("sl-6", 65000), targetAt("tp-5", 67000, 0.005))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 6)

	x.answer("tp-5", types.Order{Status: types.OrderStatusFilled})
	x.mu.Lock()
	x.positions = nil
	x.mu.Unlock()
	x.rests(stopAt("sl-6", 65000))
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"sl-2", "sl-6"}, x.cancelled, "the last target took the position: its stop is taken back")
	assert.Empty(t, book.List())
}

// The stop fires after the first target: the targets left are taken back.
func TestLadder_StopFires(t *testing.T) {
	e, _, x, book := openLadder(t)
	x.answer("tp-3", types.Order{Status: types.OrderStatusFilled})
	x.mu.Lock()
	x.positions = nil
	x.mu.Unlock()
	x.rests(targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	x.answer("sl-2", types.Order{Status: types.OrderStatusFilled})
	e.FollowPlans(context.Background())
	assert.ElementsMatch(t, []string{"tp-4", "tp-5"}, x.cancelled)
	assert.Empty(t, book.List())
}

// The price is back at the entry when the first target fills: a stop there
// would fire at once, so it stays where it is until the price is away again.
func TestLadder_PriceBackAtTheEntry(t *testing.T) {
	e, _, x, book := openLadder(t)
	x.mark = 64900
	x.answer("tp-3", types.Order{Status: types.OrderStatusFilled})
	x.holds(0.01)
	x.rests(stopAt("sl-2", 64000), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5)
	assert.Empty(t, x.cancelled)
	assert.False(t, book.List()[0].StopMoved, "it waits for room (since 3b; it was skipped before)")

	x.mark = 65200
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65000", x.placed[len(x.placed)-1], "with the price away again, the stop moves")
	assert.True(t, book.List()[0].StopMoved)
}

// A stop the user moved past the entry already is not lowered.
func TestLadder_StopPastTheEntryStays(t *testing.T) {
	e, _, x, book := openLadder(t)
	x.mark = 66100
	x.answer("tp-3", types.Order{Status: types.OrderStatusFilled})
	x.holds(0.01)
	x.rests(stopAt("sl-9", 65500), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 5)
	assert.True(t, book.List()[0].StopMoved)
}

// No position on one read, its stop still resting: nothing is taken back
// until it is sure (a minute of reads).
func TestFollowed_PositionNotShowing(t *testing.T) {
	e, _, x, book := openLadder(t)
	x.mu.Lock()
	x.positions = nil
	x.mu.Unlock()
	for range 2 * noPositionTries {
		e.FollowPlans(context.Background())
		require.Empty(t, x.cancelled)
		require.Len(t, book.List(), 1)
	}
	e.FollowPlans(context.Background())
	assert.ElementsMatch(t, []string{"sl-2", "tp-3", "tp-4", "tp-5"}, x.cancelled)
	assert.Empty(t, book.List())
}

// One target at market (a bracket): once the target takes the position, the
// stop left resting is taken back (the exchange does not do it).
func TestFollowed_OneTargetTakesTheStopBack(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	r := manualLong("rq-1")
	r.Order.Venue = "binance_futures"
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-1"], srv.manualDocs["rq-1"].Error)
	p := book.List()[0]
	assert.Equal(t, []string{"tp"}, p.TargetIDs)
	assert.Equal(t, "sl", p.StopID)

	x.answer("tp", types.Order{Status: types.OrderStatusFilled})
	x.rests(stopAt("sl", 64000))
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"sl"}, x.cancelled)
	assert.Empty(t, book.List())
}

// The user's own close takes the exits back itself: the plan just ends.
func TestFollowed_ClosedByHand(t *testing.T) {
	e, _, x, book := openLadder(t)
	x.mu.Lock()
	x.positions = nil
	x.mu.Unlock()
	x.rests()
	e.FollowPlans(context.Background())
	assert.Empty(t, x.cancelled)
	assert.Empty(t, book.List())
}

// Several targets need the order manager with its book.
func TestLadder_NeedsTheManager(t *testing.T) {
	e, srv, x := rig(t)
	e.cfg.Venue = "binance_futures"
	e.AsManager("bots-1")
	e.HandleManual(context.Background(), ladderLong("rq-1"))
	assert.Equal(t, RequestRefused, srv.requests["rq-1"])
	assert.Contains(t, srv.manualDocs["rq-1"].Error, "several targets")
	assert.Empty(t, x.placed)
}

// A limit entry with several targets places them all at the fill.
func TestLadder_LimitEntry(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	x.numbered = true
	r := ladderLong("rq-l")
	r.Order.EntryType, r.Order.Entry = "limit", 64500
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-l"], srv.manualDocs["rq-l"].Error)
	assert.Contains(t, srv.manualDocs["rq-l"].Result.Notes[0], "the targets (66000, 66500, 67000) are placed when it fills")
	p := book.List()[0]
	x.answer(p.StopID, types.Order{Status: types.OrderStatusNew})
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusFilled, Quantity: 0.02, FilledQty: 0.02, AveragePrice: 64500})
	x.holds(0.02)
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"BUY LIMIT 0.02", "SELL STOP 0.02 @ 64000", "SELL TARGET 0.01 @ 66000", "SELL TARGET 0.005 @ 66500", "SELL TARGET 0.005 @ 67000"}, x.placed)
	p = book.List()[0]
	assert.Equal(t, PhaseOpen, p.Phase)
	assert.Equal(t, []string{"tp-3", "tp-4", "tp-5"}, p.TargetIDs)
}

// A new position on a contract ends a plan still following an earlier one
// there, so it never takes the new position for its own.
func TestFollowed_NewPositionEndsTheOldPlan(t *testing.T) {
	e, srv, x, book := openLadder(t)
	x.mu.Lock()
	x.positions = nil
	x.mu.Unlock()
	x.rests(stopAt("sl-2", 64000), targetAt("tp-3", 66000, 0.01))
	e.FollowPlans(context.Background())
	require.Len(t, book.List(), 1, "not sure yet that it closed")

	x.rests()
	r := manualLong("rq-2")
	r.Order.Venue = "binance_futures"
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-2"], srv.manualDocs["rq-2"].Error)
	plans := book.List()
	require.Len(t, plans, 1)
	assert.Equal(t, "rq-2", plans[0].ID)
}

// The AI's plan with several targets, through kdraigo: built here on this
// account's numbers, proposed, confirmed, placed and followed.
func TestLadder_AIProposal(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	x.numbered = true
	b := buildLong("rq-a")
	b.Plan.Venue = "binance_futures"
	b.Plan.Targets = []orderplan.TargetLeg{{Price: 66000, Fraction: 0.5}, {Price: 66500, Fraction: 0.25}, {Price: 67000, Fraction: 0.25}}
	b.Plan.StopToEntry = true
	e.HandleBuild(context.Background(), b)
	require.Equal(t, RequestProposed, srv.requests["rq-a"], srv.requestDocs["rq-a"].Error)
	in := srv.proposed[len(srv.proposed)-1]
	require.Len(t, in.Ticket.Targets, 3, "the proposal shows the parts the user confirms")
	assert.True(t, in.Ticket.StopToEntry)

	id := srv.requestDocs["rq-a"].Proposal
	srv.confirm(id)
	before := len(srv.states)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusPlaced, srv.proposals[id].Status, srv.results[id].Error)
	assert.Greater(t, len(srv.states), before, "the Chart page hears what was placed at once (wiki bug #87)")
	assert.Equal(t, []string{"BUY MARKET 0.01", "SELL STOP 0.01 @ 64000", "SELL TARGET 0.005 @ 66000", "SELL TARGET 0.002 @ 66500", "SELL TARGET 0.003 @ 67000"}, x.placed)
	p := book.List()[0]
	assert.Equal(t, PhaseOpen, p.Phase)
	assert.Equal(t, "ai-order", p.Source)
	assert.True(t, p.StopToEntry)

	// Where nothing follows them, several targets are refused.
	e2, srv2, _ := rig(t)
	e2.cfg.Venue = "binance_futures"
	e2.HandleBuild(context.Background(), b)
	assert.Equal(t, RequestRefused, srv2.requests["rq-a"])
	assert.Contains(t, srv2.requestDocs["rq-a"].Error, "several targets")
}
