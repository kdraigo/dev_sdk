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

// Armed entries (wiki roadmap/order_manager_arm_on_close.md): confirmed now,
// nothing on the exchange until a bar closes beyond the level, then placed
// as a limit entry with its stop.

// armedLong is the AI's breakout-retest plan on BTCUSDT (the price 65,000):
// once a 1h bar closes above 65,600, a buy limit at 65,500, stop 64,900.
func armedLong(id string, extra ...orderplan.Condition) BuildRequest {
	b := buildLong(id)
	b.Plan.Venue, b.Plan.EntryType, b.Plan.Entry, b.Plan.Stop, b.Plan.Target = "binance_futures", orderplan.AtLimit, 65500, 64900, 67000
	b.Plan.Conditions = append([]orderplan.Condition{{Kind: orderplan.CloseAbove, Timeframe: "1h", Price: 65600, Applies: orderplan.OnArm}}, extra...)
	return b
}

// armConfirmed builds, confirms and handles an armed plan; it is kept.
func armConfirmed(t *testing.T, e *Executor, srv *server, b BuildRequest) string {
	t.Helper()
	e.HandleBuild(context.Background(), b)
	require.Equal(t, RequestProposed, srv.requests[b.Request], srv.requestDocs[b.Request].Error)
	id := srv.requestDocs[b.Request].Proposal
	srv.confirm(id)
	e.Handle(context.Background(), id)
	require.Equal(t, StatusPlaced, srv.proposals[id].Status, srv.results[id].Error)
	return id
}

func TestArmed_PlacedOnceItsBarCloses(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	id := armConfirmed(t, e, srv, armedLong("rq-arm"))

	// Kept, nothing placed.
	assert.Empty(t, x.placed, "nothing goes to the exchange at the confirmation")
	doc := srv.results[id]
	require.NotNil(t, doc.Armed)
	assert.Equal(t, "place the limit entry once a 1h bar closes above 65600", doc.Armed.When)
	assert.Equal(t, t0.Add(48*time.Hour).Truncate(time.Minute), doc.Armed.Until, "48 hours without a time on the arm (the proposal's default, F2)")
	p := book.List()[0]
	assert.Equal(t, PhaseArmed, p.Phase)
	assert.Equal(t, 0.016, p.Qty, "sized at the confirmation: 10 USDT over 600")
	assert.Equal(t, t0.Truncate(time.Hour), p.Checked["1h"], "the bar open at the confirmation does not count")

	// The Chart page shows it, cancellable by its own id.
	e.ReportState(context.Background())
	st := srv.states[len(srv.states)-1]
	require.Len(t, st.Armed, 1)
	assert.Empty(t, st.Resting)
	assert.Equal(t, "armed:"+id, st.Armed[0].ID)
	assert.Equal(t, 65600.0, st.Armed[0].Arm.Price)

	// The 10:00 bar closes at 65,550: not above 65,600.
	x.bar("1h", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), time.Hour, 65550)
	move(time.Date(2026, 11, 29, 11, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Empty(t, x.placed)
	assert.Equal(t, PhaseArmed, book.List()[0].Phase)

	// The 11:00 bar closes at 65,700: placed, as any confirmed limit entry.
	x.bar("1h", time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC), time.Hour, 65700)
	x.mark = 65700
	now := time.Date(2026, 11, 29, 12, 0, 5, 0, time.UTC)
	move(now)
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"BUY LIMIT 0.016", "SELL STOP 0.016 @ 64900"}, x.placed)
	p = book.List()[0]
	assert.Equal(t, "", p.Phase, "a resting plan now")
	assert.Equal(t, id, p.ID)
	assert.NotEmpty(t, p.EntryID)
	done := srv.results[id]
	assert.Nil(t, done.Armed, "kdraigo is told it is placed now (bug #112)")
	require.NotNil(t, done.Result)
	assert.Equal(t, p.EntryID, done.Result.EntryID)
	assert.Equal(t, StatusPlaced, srv.proposals[id].Status)
	assert.Empty(t, p.Conditions, "the arm is done with")
	assert.Nil(t, p.Ticket)
	assert.Equal(t, now.Add(limitTTL), p.Expires, "it rests 24 hours from now")

	// Then as any resting entry: the target at the fill.
	x.answer(p.EntryID, types.Order{Status: types.OrderStatusFilled, FilledQty: 0.016, AveragePrice: 65500})
	x.answer(p.StopID, types.Order{Status: types.OrderStatusNew, Type: types.OrderTypeStopLoss, ReduceOnly: true})
	x.holds(0.016)
	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL TARGET 0.016 @ 67000", x.placed[len(x.placed)-1])
	assert.Equal(t, PhaseOpen, book.List()[0].Phase)
}

// No bar armed it by its time: it ends, nothing placed. A bar read late (it
// closed after the time) does not arm it.
func TestArmed_EndsAtItsTime(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	until := time.Date(2026, 11, 29, 11, 30, 0, 0, time.UTC)
	id := armConfirmed(t, e, srv, armedLong("rq-arm", orderplan.Condition{Kind: orderplan.AtTime, At: until, Applies: orderplan.OnArm}))
	assert.Equal(t, until, book.List()[0].Expires)

	x.bar("1h", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), time.Hour, 65500)
	move(time.Date(2026, 11, 29, 11, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	require.Len(t, book.List(), 1)

	// This process was down until 12:00:05: the 11:00 bar closed above, but
	// after 11:30.
	x.bar("1h", time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC), time.Hour, 65800)
	x.mark = 65800
	move(time.Date(2026, 11, 29, 12, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Empty(t, book.List())
	assert.Empty(t, x.placed)
	assert.Equal(t, StatusFailed, srv.proposals[id].Status, "kdraigo is told it ended (bug #112)")
	assert.Equal(t, "not placed: the armed entry ended at 2026-11-29 11:30 UTC: no 1h bar closed beyond 65600 by then", srv.results[id].Error)
}

// The checks run again at the bar: here the price fell back under the limit
// by then, so a buy limit would fill at once. It ends, nothing placed.
func TestArmed_ChecksAgainAtItsBar(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	move := clocked(e)
	id := armConfirmed(t, e, srv, armedLong("rq-arm"))
	x.bar("1h", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), time.Hour, 65650)
	x.mark = 65450
	move(time.Date(2026, 11, 29, 11, 0, 5, 0, time.UTC))
	e.FollowPlans(context.Background())
	assert.Empty(t, x.placed)
	assert.Empty(t, book.List())
	assert.Equal(t, StatusFailed, srv.proposals[id].Status)
	assert.Contains(t, srv.results[id].Error, "not placed: the 1h bar closing")
	assert.Contains(t, srv.results[id].Error, ", but the checks at its bar failed: ")

	// Another order opened on the contract meanwhile: it is refused too.
	e2, srv2, x2, book2 := binanceManager(t)
	move2 := clocked(e2)
	id2 := armConfirmed(t, e2, srv2, armedLong("rq-arm2"))
	x2.rests(&types.Order{ID: "hand-1", Side: types.OrderSideBuy, Type: types.OrderTypeLimit, Quantity: 0.01, Price: 64000})
	x2.bar("1h", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), time.Hour, 65650)
	x2.mark = 65700
	move2(time.Date(2026, 11, 29, 11, 0, 5, 0, time.UTC))
	e2.FollowPlans(context.Background())
	assert.Empty(t, x2.placed)
	assert.Empty(t, book2.List())
	assert.Equal(t, StatusFailed, srv2.proposals[id2].Status)
}

// The user cancels it: from the AI (confirmed) or the Chart page (at once).
// Nothing is cancelled on the exchange: nothing was there.
func TestArmed_Cancel(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	clocked(e)
	first := armConfirmed(t, e, srv, armedLong("rq-arm"))

	// As research_service sends the AI's: a build request.
	e.HandleBuild(context.Background(), BuildRequest{Request: "rq-c1", Origin: OriginLocal,
		Action: &ActionRequest{Kind: KindCancel, Venue: "binance_futures", Pair: "BTCUSDT"}})
	require.Equal(t, RequestProposed, srv.requests["rq-c1"], srv.requestDocs["rq-c1"].Error)
	doc := srv.requestDocs["rq-c1"]
	require.NotNil(t, doc.Action)
	assert.Equal(t, "armed:"+first, doc.Action.OrderID, "the only one: picked without an id")
	assert.True(t, orderplan.Passed(orderplan.VerifyAction(*doc.Action)), "the server's check passes")
	srv.confirm(doc.Proposal)
	e.Handle(context.Background(), doc.Proposal)
	require.Equal(t, StatusPlaced, srv.proposals[doc.Proposal].Status, srv.results[doc.Proposal].Error)
	assert.Equal(t, []string{"armed:" + first}, srv.results[doc.Proposal].Action.Cancelled)
	assert.Equal(t, StatusFailed, srv.proposals[first].Status, "the armed order itself is told over (bug #112)")
	assert.Equal(t, "not placed: the armed entry was cancelled as you asked, before its bar closed", srv.results[first].Error)
	assert.Empty(t, book.List())
	assert.Empty(t, x.cancelled)
	assert.Empty(t, x.placed)

	// From the Chart page, by its id.
	id := armConfirmed(t, e, srv, armedLong("rq-arm2"))
	e.HandleActNow(context.Background(), ActNowRequest{Request: "act-1", Action: ActionRequest{Kind: KindCancel, Pair: "BTCUSDT", OrderID: "armed:" + id}})
	assert.Equal(t, RequestPlaced, srv.requests["act-1"], srv.manualDocs["act-1"].Error)
	assert.Equal(t, StatusFailed, srv.proposals[id].Status)
	assert.Empty(t, book.List())
	assert.Empty(t, x.cancelled)

	// Its rules are not changed: cancel and propose again.
	armConfirmed(t, e, srv, armedLong("rq-arm3"))
	_, _, err := e.ProposeAction(context.Background(), ActionInput{Kind: KindRules, Pair: "BTCUSDT"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is armed")
}

// This process stopped while placing it: what rests on the contract decides.
func TestArmed_RecoversAPlacingCutShort(t *testing.T) {
	setup := func(t *testing.T) (*Executor, *server, *exchange, *PlanBook, TradePlan) {
		e, srv, x, book := binanceManager(t)
		clocked(e)
		armConfirmed(t, e, srv, armedLong("rq-arm"))
		p := book.List()[0]
		p.Placing, p.Triggered = true, "the 1h bar closing 11-29 11:00 UTC closed at 65700"
		require.NoError(t, book.put(p))
		x.mark = 65700
		return e, srv, x, book, p
	}

	// Both reached the exchange: followed as placed.
	e, srv, x, book, armed := setup(t)
	x.rests(&types.Order{ID: "lim-9", Side: types.OrderSideBuy, Type: types.OrderTypeLimit, Quantity: 0.016, Price: 65500},
		&types.Order{ID: "sl-9", Side: types.OrderSideSell, Type: types.OrderTypeStopLoss, Quantity: 0.016, StopPrice: 64900, ReduceOnly: true})
	e.FollowPlans(context.Background())
	p := book.List()[0]
	assert.Equal(t, "", p.Phase)
	assert.Equal(t, "lim-9", p.EntryID)
	assert.Equal(t, "sl-9", p.StopID)
	assert.Empty(t, x.placed, "not placed twice")
	require.NotNil(t, srv.results[armed.ID].Result)
	assert.Equal(t, "lim-9", srv.results[armed.ID].Result.EntryID)
	assert.True(t, srv.results[armed.ID].Recovered)

	// Nothing reached it: placed now.
	e, srv, x, book, armed = setup(t)
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"BUY LIMIT 0.016", "SELL STOP 0.016 @ 64900"}, x.placed)
	assert.Equal(t, "", book.List()[0].Phase)
	assert.Nil(t, srv.results[armed.ID].Armed)
	assert.Equal(t, StatusPlaced, srv.proposals[armed.ID].Status)

	// The stop alone: taken back, it ends.
	e, srv, x, book, armed = setup(t)
	x.rests(&types.Order{ID: "sl-9", Side: types.OrderSideSell, Type: types.OrderTypeStopLoss, Quantity: 0.016, StopPrice: 64900, ReduceOnly: true})
	e.FollowPlans(context.Background())
	assert.Equal(t, []string{"sl-9"}, x.cancelled)
	assert.Empty(t, x.placed)
	assert.Empty(t, book.List())
	assert.Equal(t, StatusFailed, srv.proposals[armed.ID].Status)
	assert.Contains(t, srv.results[armed.ID].Error, "half placed")
}

// From the user's own order ticket it is refused for now (the AI's
// proposals only), and a manager without its book does not keep it.
func TestArmed_OnlyFromTheAIsProposal(t *testing.T) {
	e, srv, x, _ := binanceManager(t)
	r := limitLong("rq-m")
	r.Order.Conditions = []orderplan.Condition{{Kind: orderplan.CloseBelow, Timeframe: "1h", Price: 64000, Applies: orderplan.OnArm}}
	e.HandleManual(context.Background(), r)
	assert.Equal(t, RequestRefused, srv.requests["rq-m"])
	assert.Contains(t, srv.manualDocs["rq-m"].Error, "only through your AI's proposal")
	assert.Empty(t, x.placed)

	e2, srv2, _ := rig(t)
	e2.cfg.Venue = "binance_futures"
	e2.AsManager("bots-1")
	e2.HandleBuild(context.Background(), armedLong("rq-b"))
	assert.Equal(t, RequestRefused, srv2.requests["rq-b"])
}
