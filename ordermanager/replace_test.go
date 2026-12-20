package ordermanager

import (
	"context"
	"testing"

	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Replacing an entry (F3): one approval cancels the old entry and places the
// new one, only if the old one filled nothing.

// aiLimit is the AI's limit long on BTCUSDT (the price 65,000), built,
// confirmed and placed; it rests as lim-1 with its stop sl-new.
func aiLimit(t *testing.T, e *Executor, srv *server, x *exchange) string {
	t.Helper()
	b := buildLong("rq-old")
	b.Plan.Venue, b.Plan.EntryType, b.Plan.Entry, b.Plan.Stop, b.Plan.Target = "binance_futures", orderplan.AtLimit, 64500, 64000, 67000
	e.HandleBuild(context.Background(), b)
	require.Equal(t, RequestProposed, srv.requests["rq-old"], srv.requestDocs["rq-old"].Error)
	id := srv.requestDocs["rq-old"].Proposal
	srv.confirm(id)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusPlaced, srv.proposals[id].Status, srv.results[id].Error)
	require.Equal(t, []string{"BUY LIMIT 0.02", "SELL STOP 0.02 @ 64000"}, x.placed)
	x.open = []*types.Order{
		{ID: "lim-1", Type: types.OrderTypeLimit, Side: types.OrderSideBuy, Quantity: 0.02, Price: 64500, Status: types.OrderStatusNew},
		{ID: "sl-new", Type: types.OrderTypeStopLoss, Side: types.OrderSideSell, Quantity: 0.02, StopPrice: 64000, ReduceOnly: true},
	}
	x.cancelDrops = true
	return id
}

// replacing builds the new limit long at 64,600 (stop 64,100) in place of
// the entry named, and returns its proposal.
func replacing(t *testing.T, e *Executor, srv *server, b BuildRequest, replaces string) string {
	t.Helper()
	b.Plan.Replaces = replaces
	e.HandleBuild(context.Background(), b)
	require.Equal(t, RequestProposed, srv.requests[b.Request], srv.requestDocs[b.Request].Error)
	doc := srv.requestDocs[b.Request]
	require.NotNil(t, doc.Ticket)
	assert.True(t, orderplan.Passed(orderplan.VerifyShape(*doc.Ticket)), "the server's check passes")
	return doc.Proposal
}

func newLimit(id string) BuildRequest {
	b := buildLong(id)
	b.Plan.Venue, b.Plan.EntryType, b.Plan.Entry, b.Plan.Stop, b.Plan.Target = "binance_futures", orderplan.AtLimit, 64600, 64100, 67000
	return b
}

func TestReplace_RestingEntry(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	old := aiLimit(t, e, srv, x)
	id := replacing(t, e, srv, newLimit("rq-new"), "lim-1")

	tk := srv.requestDocs["rq-new"].Ticket
	assert.Equal(t, &orderplan.Replaced{ID: "lim-1", Side: orderplan.Long, Qty: 0.02, Price: 64500}, tk.Replaces, "the card shows what it replaces")
	tampered := *tk
	tampered.Replaces = &orderplan.Replaced{ID: "lim-9", Side: orderplan.Long, Qty: 0.02, Price: 64500}
	assert.NotEqual(t, tk.Hash, orderplan.Hash(tampered), "the hash binds it")
	assert.Empty(t, x.cancelled, "nothing is cancelled before the user's yes")

	x.answer("lim-1", types.Order{Status: types.OrderStatusCanceled, Quantity: 0.02})
	srv.confirm(id)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusPlaced, srv.proposals[id].Status, srv.results[id].Error)
	assert.Equal(t, "lim-1", srv.results[id].Replaced)
	assert.Equal(t, []string{"lim-1", "sl-new"}, x.cancelled, "the old entry, then its stop")
	assert.Equal(t, []string{"BUY LIMIT 0.02", "SELL STOP 0.02 @ 64000", "BUY LIMIT 0.02", "SELL STOP 0.02 @ 64100"}, x.placed)
	plans := book.List()
	require.Len(t, plans, 1, "the old plan ended")
	assert.Equal(t, id, plans[0].ID)
	assert.NotEqual(t, old, plans[0].ID)
}

// The old entry filled a part before its cancel: that is a position, kept
// and followed, and the new order is not placed.
func TestReplace_OldPartlyFilled(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	old := aiLimit(t, e, srv, x)
	id := replacing(t, e, srv, newLimit("rq-new"), "lim-1")

	x.answer("lim-1", types.Order{Status: types.OrderStatusCanceled, Quantity: 0.02, FilledQty: 0.005, AveragePrice: 64500})
	srv.confirm(id)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusFailed, srv.proposals[id].Status)
	assert.Contains(t, srv.results[id].Error, "the entry it replaces, lim-1, filled 0.005 before it was cancelled: that position is followed with its stop, and nothing new was placed")
	assert.Empty(t, srv.results[id].Replaced)
	assert.Equal(t, []string{"lim-1"}, x.cancelled, "its stop stays")
	assert.Len(t, x.placed, 2, "nothing new")

	x.holds(0.005)
	e.FollowPlans(context.Background())
	require.Len(t, book.List(), 1)
	assert.Equal(t, old, book.List()[0].ID)
	assert.Equal(t, 0.005, book.List()[0].Filled, "followed as the position it is")
}

// The new order no longer passes at placing: the old one stays.
func TestReplace_RefusedKeepsTheOld(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	aiLimit(t, e, srv, x)
	id := replacing(t, e, srv, newLimit("rq-new"), "lim-1")

	x.mark = 64050 // through the new stop (64,100)
	srv.confirm(id)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusFailed, srv.proposals[id].Status)
	assert.Contains(t, srv.results[id].Error, "the entry it replaces, lim-1, stays")
	assert.Empty(t, x.cancelled)
	assert.Len(t, book.List(), 1)
}

// An armed entry is replaced by a limit: it ends, told so, with nothing on
// the exchange to cancel.
func TestReplace_ArmedEntry(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	clocked(e)
	first := armConfirmed(t, e, srv, armedLong("rq-arm"))
	b := buildLong("rq-new")
	b.Plan.Venue, b.Plan.EntryType, b.Plan.Entry, b.Plan.Stop, b.Plan.Target = "binance_futures", orderplan.AtLimit, 64500, 64000, 67000
	id := replacing(t, e, srv, b, "armed:"+first)
	assert.True(t, srv.requestDocs["rq-new"].Ticket.Replaces.Armed)

	srv.confirm(id)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusPlaced, srv.proposals[id].Status, srv.results[id].Error)
	assert.Equal(t, "armed:"+first, srv.results[id].Replaced)
	assert.Equal(t, StatusFailed, srv.proposals[first].Status, "the armed order is told over")
	assert.Equal(t, "not placed: it was replaced by the order "+id+", as you confirmed", srv.results[first].Error)
	assert.Empty(t, x.cancelled)
	assert.Equal(t, []string{"BUY LIMIT 0.02", "SELL STOP 0.02 @ 64000"}, x.placed)
	plans := book.List()
	require.Len(t, plans, 1)
	assert.Equal(t, id, plans[0].ID)
	assert.Empty(t, plans[0].Phase, "it rests")
}

// A resting entry replaced by an armed one: cancelled, and the new one kept
// until its bar.
func TestReplace_ByAnArmedEntry(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	clocked(e)
	aiLimit(t, e, srv, x)
	id := replacing(t, e, srv, armedLong("rq-new"), "lim-1")

	x.answer("lim-1", types.Order{Status: types.OrderStatusCanceled, Quantity: 0.02})
	srv.confirm(id)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusPlaced, srv.proposals[id].Status, srv.results[id].Error)
	require.NotNil(t, srv.results[id].Armed)
	assert.Equal(t, "lim-1", srv.results[id].Replaced)
	assert.Equal(t, []string{"lim-1", "sl-new"}, x.cancelled)
	assert.Len(t, x.placed, 2, "nothing new on the exchange")
	plans := book.List()
	require.Len(t, plans, 1)
	assert.Equal(t, PhaseArmed, plans[0].Phase)
}

func TestReplace_Refusals(t *testing.T) {
	e, srv, x, _ := binanceManager(t)
	aiLimit(t, e, srv, x)
	b := newLimit("rq-1")
	b.Plan.Replaces = "lim-9"
	e.HandleBuild(context.Background(), b)
	assert.Equal(t, RequestRefused, srv.requests["rq-1"])
	assert.Equal(t, "replaces: no entry lim-9 rests on BTCUSDT (resting: lim-1: long 0.02 at 64500)", srv.requestDocs["rq-1"].Error)

	b = newLimit("rq-2")
	b.Plan.Replaces = "armed:nope"
	e.HandleBuild(context.Background(), b)
	assert.Equal(t, RequestRefused, srv.requests["rq-2"])
	assert.Contains(t, srv.requestDocs["rq-2"].Error, "no entry armed:nope rests")
}

// The order manager tells kdraigo it replaces orders.
func TestReplace_Declared(t *testing.T) {
	assert.Equal(t, "replaces", CapReplaces)
}

// This process stopped in the middle: kept armed but not told, or not known
// how far it got.
func TestReplace_Recovers(t *testing.T) {
	ctx := context.Background()
	e, srv, x, _ := binanceManager(t)
	clocked(e)
	aiLimit(t, e, srv, x)
	id := replacing(t, e, srv, armedLong("rq-new"), "lim-1")
	srv.confirm(id)
	p, err := srv.Proposal(ctx, id)
	require.NoError(t, err)
	tk, err := p.OpenTicket()
	require.NoError(t, err)
	require.NoError(t, e.journal.Started(id, tk.Hash))
	status, _ := e.arm(p, tk)
	require.Equal(t, StatusPlaced, status)
	e.Handle(ctx, id)
	require.Equal(t, StatusPlaced, srv.proposals[id].Status)
	require.NotNil(t, srv.results[id].Armed, "kept armed: so it is")
	assert.False(t, srv.results[id].Recovered, "known for sure: shown as armed")
	assert.Equal(t, "lim-1", srv.results[id].Replaced)

	id2 := replacing(t, e, srv, newLimit("rq-new2"), "lim-1")
	srv.confirm(id2)
	require.NoError(t, e.journal.StartedOpen(id2, "h"))
	e.Handle(ctx, id2)
	require.Equal(t, StatusFailed, srv.proposals[id2].Status)
	assert.Contains(t, srv.results[id2].Error, "this computer stopped while placing it; no position is open on BTCUSDT")
	assert.Contains(t, srv.results[id2].Error, "; it replaces lim-1: check whether that one still rests")
}
