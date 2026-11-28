package ordermanager

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An order manager on Binance takes limit entries: each rests beside its
// stop, and the manager places the target at the fill (Milestone 2a).

func binanceManager(t *testing.T) (*Executor, *server, *exchange, *PlanBook) {
	t.Helper()
	e, srv, x := rig(t)
	e.cfg.Venue = "binance_futures"
	book, err := OpenPlanBook(filepath.Join(t.TempDir(), "resting-plans.json"))
	require.NoError(t, err)
	e.AsManager("bots-1").WithPlans(book)
	return e, srv, x, book
}

func limitLong(id string) ManualRequest {
	return ManualRequest{Request: id, Order: ManualOrder{Venue: "binance_futures", Pair: "BTCUSDT", Side: "long", EntryType: "limit", Entry: 64500, Qty: 0.0105, Stop: 64000, Target: 67000}}
}

func (x *exchange) answer(id string, o types.Order) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.orders == nil {
		x.orders = map[string]*types.Order{}
	}
	o.ID = id
	x.orders[id] = &o
}

func restLimit(t *testing.T, e *Executor, srv *server, x *exchange, book *PlanBook) TradePlan {
	t.Helper()
	e.HandleManual(context.Background(), limitLong("rq-l1"))
	require.Equal(t, RequestPlaced, srv.requests["rq-l1"], srv.manualDocs["rq-l1"].Error)
	plans := book.List()
	require.Len(t, plans, 1)
	x.answer(plans[0].StopID, types.Order{Status: types.OrderStatusNew, Type: types.OrderTypeStopLoss, ReduceOnly: true})
	return plans[0]
}

// holds puts a long of qty on the account (the entry filled).
func (x *exchange) holds(qty float64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.positions = []*types.Position{{Symbol: "BTCUSDT", Side: "LONG", Size: qty, EntryPrice: 64500}}
}

func TestLimit_RestsWithItsStop(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	assert.Equal(t, []string{"BUY LIMIT 0.01", "SELL STOP 0.01 @ 64000"}, x.placed, "the stop rests from the start; no target yet")
	assert.Equal(t, "rq-l1", p.ID)
	assert.Equal(t, "sl-new", p.StopID)
	assert.Equal(t, 0.01, p.Qty)
	assert.Equal(t, 67000.0, p.Target)
	assert.Equal(t, "manual", p.Source)
	assert.WithinDuration(t, time.Now().Add(limitTTL), p.Expires, time.Minute)
	assert.True(t, srv.manualDocs["rq-l1"].Result.Protected)

	last := srv.states[len(srv.states)-1]
	require.Len(t, last.Resting, 1, "the Chart page sees the resting entry")
	assert.Equal(t, p.EntryID, last.Resting[0].EntryID)

	reopened, err := OpenPlanBook(book.path)
	require.NoError(t, err)
	assert.Equal(t, []TradePlan{p}, reopened.List(), "kept across a restart")

	// Still resting: nothing is done.
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusNew, Quantity: 0.01})
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 2)
	assert.Len(t, book.List(), 1)
}

func TestLimit_FillPlacesTheTarget(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusFilled, Quantity: 0.01, FilledQty: 0.01, AveragePrice: 64500})
	x.holds(0.01)
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL TARGET 0.01 @ 67000", x.placed[len(x.placed)-1])
	assert.Empty(t, x.cancelled, "the stop stays: it protects the position")
	plans := book.List()
	require.Len(t, plans, 1, "the position is followed from now on")
	assert.Equal(t, PhaseOpen, plans[0].Phase)
	assert.Equal(t, []string{"tp-new"}, plans[0].TargetIDs)
	assert.Equal(t, 0.01, plans[0].Filled)

	x.answer("tp-new", types.Order{Status: types.OrderStatusNew})
	e.FollowPlans(context.Background())
	assert.Len(t, x.placed, 3, "the target is placed once")
}

func TestLimit_TargetRetried(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusFilled, Quantity: 0.01, FilledQty: 0.01, AveragePrice: 64500})
	x.holds(0.01)
	x.targetErr = errors.New("timeout")
	e.FollowPlans(context.Background())
	require.Len(t, book.List(), 1, "kept to try again")
	assert.Equal(t, 1, book.List()[0].Tries)
	x.targetErr = nil
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL TARGET 0.01 @ 67000", x.placed[len(x.placed)-1])
	require.Len(t, book.List(), 1)
	assert.Equal(t, []string{"tp-new"}, book.List()[0].TargetIDs, "placed on the next round")
	assert.Zero(t, book.List()[0].Tries)
}

func TestLimit_EndsUnfilled(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusCanceled, Quantity: 0.01})
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"sl-new"}, x.cancelled, "its stop guards nothing now")
	assert.Empty(t, book.List())
	assert.Len(t, x.placed, 2, "no target")
}

func TestLimit_PartlyFilledThenCancelled(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusCanceled, Quantity: 0.01, FilledQty: 0.004, AveragePrice: 64500})
	x.holds(0.004)
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL TARGET 0.004 @ 67000", x.placed[len(x.placed)-1], "the target for what filled")
	assert.Empty(t, x.cancelled, "the stop protects what filled")
	require.Len(t, book.List(), 1)
	assert.Equal(t, 0.004, book.List()[0].Filled)
}

func TestLimit_Expires(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusNew, Quantity: 0.01})
	e.now = func() time.Time { return p.Expires.Add(time.Second) }
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{p.EntryID}, x.cancelled, "the entry is cancelled at its expiry")
	assert.Len(t, book.List(), 1, "the next round takes its stop back")

	x.answer(p.EntryID, types.Order{Status: types.OrderStatusCanceled, Quantity: 0.01})
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{p.EntryID, "sl-new"}, x.cancelled)
	assert.Empty(t, book.List())
}

// The stop fired after a partial fill while the rest of the entry rested:
// the entry is cancelled (it never rests without its stop), and what filled
// is closed already, so no target is placed.
func TestLimit_StopGoneCancelsTheEntry(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusPartiallyFilled, Quantity: 0.01, FilledQty: 0.004})
	x.answer(p.StopID, types.Order{Status: types.OrderStatusFilled})
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{p.EntryID}, x.cancelled)
	require.Len(t, book.List(), 1)

	x.answer(p.EntryID, types.Order{Status: types.OrderStatusCanceled, Quantity: 0.01, FilledQty: 0.004, AveragePrice: 64500})
	e.FollowPlans(context.Background())
	assert.Empty(t, book.List())
	assert.Len(t, x.placed, 2, "no target for a position the stop closed")
}

// A fill whose position does not show is read again for a few rounds, then
// taken as closed (by hand, say): no target is placed into nothing.
func TestLimit_FilledWithoutAPosition(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusFilled, Quantity: 0.01, FilledQty: 0.01, AveragePrice: 64500})
	for range noPositionTries {
		e.FollowPlans(context.Background())
		require.Len(t, book.List(), 1)
	}
	e.FollowPlans(context.Background())
	assert.Empty(t, book.List())
	assert.Len(t, x.placed, 2)
}

// A cancel answered as a failure for an order already gone (Binance's
// conditional orders) is read back, and done.
func TestLimit_TakeBackReadsAGoneOrder(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	p := restLimit(t, e, srv, x, book)
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusCanceled, Quantity: 0.01})
	x.cancelErr = errors.New("unknown algo order")
	e.FollowPlans(context.Background())
	require.Len(t, book.List(), 1, "the stop still rests: tried again")

	x.answer(p.StopID, types.Order{Status: types.OrderStatusCanceled})
	e.FollowPlans(context.Background())
	assert.Empty(t, book.List(), "the stop is gone already")
}

// Only an order manager with its plan book takes limits on Binance; the AI's
// computer, or a manager without the book, refuses them.
func TestLimit_NeedsTheManager(t *testing.T) {
	e, srv, x := rig(t)
	e.cfg.Venue = "binance_futures"
	e.AsManager("bots-1")
	e.HandleManual(context.Background(), limitLong("rq-1"))
	assert.Equal(t, RequestRefused, srv.requests["rq-1"])
	assert.Contains(t, srv.manualDocs["rq-1"].Error, "needs the order manager")
	assert.Empty(t, x.placed)

	b := buildLong("rq-2")
	b.Plan.Venue, b.Plan.EntryType = "binance_futures", orderplan.AtLimit
	e.HandleBuild(context.Background(), b)
	assert.Equal(t, RequestRefused, srv.requests["rq-2"])
	assert.Contains(t, srv.requestDocs["rq-2"].Error, "needs the order manager")
}

// The AI's limit plan through kdraigo: proposed, confirmed, then it rests
// with its stop and is followed like the user's own.
func TestLimit_AIProposalRests(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	b := buildLong("rq-a")
	b.Plan.Venue, b.Plan.EntryType, b.Plan.Entry, b.Plan.Stop, b.Plan.Target = "binance_futures", orderplan.AtLimit, 64500, 64000, 67000
	e.HandleBuild(context.Background(), b)
	require.Equal(t, RequestProposed, srv.requests["rq-a"], srv.requestDocs["rq-a"].Error)
	id := srv.requestDocs["rq-a"].Proposal
	srv.confirm(id)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusPlaced, srv.proposals[id].Status, srv.results[id].Error)
	assert.Equal(t, []string{"BUY LIMIT 0.02", "SELL STOP 0.02 @ 64000"}, x.placed, "10 USDT over a 500 stop")
	plans := book.List()
	require.Len(t, plans, 1)
	assert.Equal(t, id, plans[0].ID)
	assert.Equal(t, "ai-order", plans[0].Source)
}
