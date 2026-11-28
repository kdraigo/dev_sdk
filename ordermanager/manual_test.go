package ordermanager

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kdraigo/dev_sdk/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func manualLong(id string) ManualRequest {
	return ManualRequest{Request: id, Order: ManualOrder{Venue: "bybit_futures", Pair: "btcusdt", Side: "long", EntryType: "market", Qty: 0.0105, Stop: 64000, Target: 67000}}
}

// The user's own order is checked here and placed at once, with its stop and
// target; the answer says what reached the exchange.
func TestHandleManual_Places(t *testing.T) {
	e, srv, x := rig(t)
	e.AsManager("bots-1")
	e.HandleManual(context.Background(), manualLong("rq-m1"))
	require.Equal(t, RequestPlaced, srv.requests["rq-m1"], srv.manualDocs["rq-m1"].Error)
	doc := srv.manualDocs["rq-m1"]
	require.NotNil(t, doc.Ticket)
	assert.True(t, doc.Ticket.Manual)
	assert.Equal(t, 0.01, doc.Ticket.Qty, "the user's size, floored to the step")
	require.NotNil(t, doc.Result)
	assert.True(t, doc.Result.Protected)
	assert.Equal(t, []string{"BUY MARKET 0.01", "bracket SELL 0.01 tp 67000 sl 64000"}, x.placed)
	assert.Empty(t, srv.proposed, "no proposal: the click was the yes")
	assert.NotEmpty(t, srv.states, "the Chart page hears the new state")

	// The same request again (a resent event) is never placed twice.
	e.HandleManual(context.Background(), manualLong("rq-m1"))
	assert.Len(t, x.placed, 2)
	assert.Equal(t, RequestFailed, srv.requests["rq-m1"])
	assert.Contains(t, srv.manualDocs["rq-m1"].Error, "already handled")
}

func TestHandleManual_Refuses(t *testing.T) {
	e, srv, x := rig(t)
	e.AsManager("bots-1")

	r := manualLong("rq-1")
	r.Order.Stop = 0
	e.HandleManual(context.Background(), r)
	assert.Equal(t, RequestRefused, srv.requests["rq-1"])
	assert.Contains(t, srv.manualDocs["rq-1"].Error, "stop", "a stop is required by default")

	r = manualLong("rq-2")
	r.Order.Qty = 0.05 // 3250 USDT, over the 2000 position limit
	e.HandleManual(context.Background(), r)
	assert.Equal(t, RequestRefused, srv.requests["rq-2"])
	assert.Contains(t, srv.manualDocs["rq-2"].Error, "position value")

	r = manualLong("rq-3")
	r.Order.Venue = "binance_futures"
	e.HandleManual(context.Background(), r)
	assert.Contains(t, srv.manualDocs["rq-3"].Error, "trades bybit_futures")

	e.cfg.Venue = "binance_futures"
	r = manualLong("rq-4")
	r.Order.Venue, r.Order.EntryType, r.Order.Entry = "binance_futures", "limit", 64500
	e.HandleManual(context.Background(), r)
	assert.Equal(t, RequestRefused, srv.requests["rq-4"])
	assert.Contains(t, srv.manualDocs["rq-4"].Error, "needs the order manager")
	assert.Empty(t, x.placed, "nothing reached the exchange")
}

func TestHandleManual_StopOptional(t *testing.T) {
	e, srv, x := rig(t)
	e.AsManager("bots-1")
	off := false
	e.cfg.RequireStop = &off
	r := manualLong("rq-1")
	r.Order.Stop, r.Order.Target = 0, 0
	e.HandleManual(context.Background(), r)
	require.Equal(t, RequestPlaced, srv.requests["rq-1"], srv.manualDocs["rq-1"].Error)
	assert.Equal(t, []string{"BUY MARKET 0.01"}, x.placed, "no stop and no target, as the order asked")
}

// The user's close is done at once, on what the manager holds.
func TestHandleActNow_Closes(t *testing.T) {
	e, srv, x := holdingRig(t)
	e.AsManager("bots-1")
	e.HandleActNow(context.Background(), ActNowRequest{Request: "rq-a", Action: ActionRequest{Kind: KindClose, Venue: "bybit_futures", Pair: "BTCUSDT"}})
	require.Equal(t, RequestPlaced, srv.requests["rq-a"], srv.manualDocs["rq-a"].Error)
	assert.Contains(t, x.placed, "SELL MARKET 0.01", "a reduce-only market close")
	assert.Empty(t, srv.proposed)
	require.NotNil(t, srv.manualDocs["rq-a"].Built)

	e2, srv2, _ := holdingRig(t)
	e2.AsManager("bots-1")
	e2.HandleActNow(context.Background(), ActNowRequest{Request: "rq-b", Action: ActionRequest{Kind: KindMoveStop, Pair: "BTCUSDT"}})
	assert.Equal(t, RequestRefused, srv2.requests["rq-b"])
	assert.Contains(t, srv2.manualDocs["rq-b"].Error, "the new stop's price")

	e.HandleActNow(context.Background(), ActNowRequest{Request: "rq-c", Action: ActionRequest{Kind: KindClose}})
	assert.Contains(t, srv.manualDocs["rq-c"].Error, "names no pair")
}

func TestState(t *testing.T) {
	e, srv, x := holdingRig(t)
	e.AsManager("bots-1")
	x.positions[0].MarkPrice, x.positions[0].UnrealizedPnL = 65000, 10
	s, err := e.State(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "bots-1", s.Name)
	assert.Equal(t, "bybit_futures", s.Venue)
	assert.True(t, s.RequireStop)
	assert.Equal(t, 1000.0, s.Available)
	assert.Equal(t, 1010.0, s.Equity, "the wallet with the unrealized P&L")
	require.Len(t, s.Positions, 1)
	p := s.Positions[0]
	assert.Equal(t, PositionState{Symbol: "BTCUSDT", Side: "long", Qty: 0.01, Entry: 64000, Mark: 65000, Unrealized: 10, Liquidation: 43000,
		Stop: 63000, StopID: "sl-1", Target: 67000, TargetID: "tp-1", Targets: []TargetState{{ID: "tp-1", Price: 67000}}}, p, "the stop and target read from the resting orders")
	assert.Len(t, s.OpenOrders, 2)

	e.ReportState(context.Background())
	require.NotEmpty(t, srv.states)
	assert.Equal(t, "bots-1", srv.states[len(srv.states)-1].Name)
}

func TestManualEvents(t *testing.T) {
	raw, _ := json.Marshal(manualLong("rq-1"))
	assert.Equal(t, []ManualRequest{manualLong("rq-1")}, manuals(event{Name: "manual", Data: string(raw)}))
	assert.Empty(t, manuals(event{Name: "manual", Data: `{"order":{}}`}), "no request id: dropped")
	assert.Empty(t, manuals(event{Name: "build", Data: string(raw)}))
	a := ActNowRequest{Request: "rq-a", Action: ActionRequest{Kind: KindClose, Pair: "BTCUSDT"}}
	raw, _ = json.Marshal(a)
	assert.Equal(t, []ActNowRequest{a}, actsNow(event{Name: "action", Data: string(raw)}))
	_ = types.OrderTypeLimit
}

// The timed state report waits for a placement in progress, so it never reads
// a filled entry before its stop (wiki bug #87).
func TestStateWaitsForAPlacement(t *testing.T) {
	e, srv, _ := holdingRig(t)
	e.AsManager("bots-1")
	e.place.Lock()
	done := make(chan struct{})
	go func() {
		e.reportSettled(context.Background())
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("reported during a placement")
	case <-time.After(50 * time.Millisecond):
	}
	srv.mu.Lock()
	n := len(srv.states)
	srv.mu.Unlock()
	assert.Zero(t, n)
	e.place.Unlock()
	<-done
	assert.Len(t, srv.states, 1, "reported once the placement ended")
}
