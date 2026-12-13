package ordermanager

import (
	"context"
	"testing"
	"time"

	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Rules changes (wiki roadmap/order_manager_edit_rules.md) on the ladder long
// (filled at 65000, stop 64000, targets 66000 / 66500 / 67000), opened with
// no rules. The rig's min_stop_gap is 0.2%.

func rulesNow(id string, rules []orderplan.StopRule, tr *orderplan.Trail, conds ...orderplan.Condition) ActNowRequest {
	return ActNowRequest{Request: id, Action: ActionRequest{Kind: KindRules, Venue: "binance_futures", Pair: "BTCUSDT",
		StopRules: rules, Trail: tr, Conditions: conds}}
}

// Trade R7's case (2026-12-13): an order placed without "after target 1, the
// stop to the entry"; target 1 filled; the rule added afterwards acts at the
// next round.
func TestRules_AddedAfterTarget1MovesTheStopToTheEntry(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x)
	fill1(x, 66100, stopAt("sl-2", 64000))
	e.FollowPlans(context.Background())
	require.Len(t, x.placed, 5, "no rules: nothing moves")
	require.Empty(t, book.List()[0].StopRules)

	e.HandleActNow(context.Background(), rulesNow("rq-r1", []orderplan.StopRule{t1ToEntry}, nil))
	require.Equal(t, RequestPlaced, srv.requests["rq-r1"], srv.manualDocs["rq-r1"].Error)
	built := srv.manualDocs["rq-r1"].Built
	require.NotNil(t, built)
	assert.Equal(t, orderplan.ActRules, built.Kind)
	assert.Empty(t, built.OldStopRules)
	assert.Equal(t, []orderplan.StopRule{t1ToEntry}, built.StopRules)
	p := book.List()[0]
	assert.Equal(t, []orderplan.StopRule{t1ToEntry}, p.StopRules)
	assert.Equal(t, []string{""}, p.StopState, "a new rule starts waiting")
	require.Len(t, x.placed, 5, "the change itself places nothing: the stop stays where it is")

	e.FollowPlans(context.Background())
	assert.Equal(t, "SELL STOP 0.01 @ 65000", x.placed[len(x.placed)-1], "target 1 filled already: the stop to the entry")
	assert.Equal(t, []string{"sl-2"}, x.cancelled)
	assert.Equal(t, []string{ruleDone}, book.List()[0].StopState)

	// Sent twice, it is the same request: not done again.
	e.HandleActNow(context.Background(), rulesNow("rq-r1", []orderplan.StopRule{t1ToEntry}, nil))
	assert.Equal(t, RequestFailed, srv.requests["rq-r1"])
}

// A rule kept stays done; a trail added starts; a rule taken away no longer
// waits, and the stop does not loosen.
func TestRules_KeptRuleKeepsItsState(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry, t2ToTarget1)
	fill1(x, 66100, stopAt("sl-2", 64000))
	e.FollowPlans(context.Background())
	require.Equal(t, []string{ruleDone, ""}, book.List()[0].StopState)
	x.rests(stopAt("sl-6", 65000), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))

	trail := &orderplan.Trail{Start: orderplan.TrailNow, Timeframe: "5m", By: orderplan.ByPercent, Percent: 0.5}
	e.HandleActNow(context.Background(), rulesNow("rq-r2", []orderplan.StopRule{t1ToEntry}, trail))
	require.Equal(t, RequestPlaced, srv.requests["rq-r2"], srv.manualDocs["rq-r2"].Error)
	p := book.List()[0]
	assert.Equal(t, []orderplan.StopRule{t1ToEntry}, p.StopRules, "target 2's rule taken away")
	assert.Equal(t, []string{ruleDone}, p.StopState, "the kept rule is still done")
	require.NotNil(t, p.Trail)
	assert.Equal(t, 0.5, p.Trail.Percent)
	assert.True(t, p.TrailFrom.IsZero(), "the trail starts at the next round")
	n := len(x.placed)

	// Everything taken away: nothing waits, the stop stays at 65000.
	e.HandleActNow(context.Background(), rulesNow("rq-r3", nil, nil))
	require.Equal(t, RequestPlaced, srv.requests["rq-r3"], srv.manualDocs["rq-r3"].Error)
	p = book.List()[0]
	assert.Empty(t, p.StopRules)
	assert.Nil(t, p.Trail)
	assert.Len(t, x.placed, n, "taking rules away places and cancels nothing")
	assert.Empty(t, x.cancelled[1:], "the stop at the entry stays")
}

// The checks: a new rule must tighten the stop as it is now; the same set is
// no change; a plan this manager does not follow is refused.
func TestRules_Refusals(t *testing.T) {
	e, srv, x, _ := binanceManager(t)
	openRuled(t, e, srv, x, t1ToEntry)
	fill1(x, 66100, stopAt("sl-2", 64000))
	e.FollowPlans(context.Background())
	x.rests(stopAt("sl-6", 65000), targetAt("tp-4", 66500, 0.005), targetAt("tp-5", 67000, 0.005))

	// To 64500: below the stop at the entry, 65000.
	looser := orderplan.StopRule{On: orderplan.OnTargetFill, Target: 2, To: orderplan.ToPrice, ToPrice: 64500}
	e.HandleActNow(context.Background(), rulesNow("rq-x1", []orderplan.StopRule{t1ToEntry, looser}, nil))
	assert.Equal(t, RequestRefused, srv.requests["rq-x1"])
	require.NotNil(t, srv.manualDocs["rq-x1"].Built)
	assert.Contains(t, failedNames(srv.manualDocs["rq-x1"].Built.Checks), "new stop rule 1")

	e.HandleActNow(context.Background(), rulesNow("rq-x2", []orderplan.StopRule{t1ToEntry}, nil))
	assert.Equal(t, RequestRefused, srv.requests["rq-x2"])
	assert.Equal(t, []string{"changed"}, failedNames(srv.manualDocs["rq-x2"].Built.Checks))

	// A condition on the entry, once the entry filled.
	onEntry := orderplan.Condition{Kind: orderplan.CloseBelow, Timeframe: "1h", Price: 64500, Applies: orderplan.OnEntry}
	e.HandleActNow(context.Background(), rulesNow("rq-x3", []orderplan.StopRule{t1ToEntry}, nil, onEntry))
	assert.Equal(t, RequestRefused, srv.requests["rq-x3"])

	other := rulesNow("rq-x4", []orderplan.StopRule{t1ToEntry}, nil)
	other.Action.Pair = "ETHUSDT"
	e.HandleActNow(context.Background(), other)
	assert.Equal(t, RequestRefused, srv.requests["rq-x4"])
	assert.Contains(t, srv.manualDocs["rq-x4"].Error, "follows no order on ETHUSDT")
}

// The AI's change is proposed, confirmed, applied once, and a restart in the
// middle sees it done.
func TestRules_ProposedConfirmedApplied(t *testing.T) {
	e, srv, x, book := binanceManager(t)
	ctx := context.Background()
	openRuled(t, e, srv, x)
	fill1(x, 66100, stopAt("sl-2", 64000))

	// As research_service sends it: a build request from the AI.
	e.HandleBuild(ctx, BuildRequest{Request: "rq-ai1", Origin: OriginLocal,
		Action: &ActionRequest{Kind: KindRules, Venue: "binance_futures", Pair: "BTCUSDT", StopRules: []orderplan.StopRule{t1ToEntry}}})
	require.Equal(t, RequestProposed, srv.requests["rq-ai1"], srv.requestDocs["rq-ai1"].Error)
	doc := srv.requestDocs["rq-ai1"]
	p, err := srv.Proposal(ctx, doc.Proposal)
	require.NoError(t, err)
	a := doc.Action
	require.NotNil(t, a)
	assert.Equal(t, KindRules, p.Kind)
	assert.True(t, a.OK)
	assert.Empty(t, book.List()[0].StopRules, "a proposal changes nothing")
	assert.True(t, orderplan.Passed(orderplan.VerifyAction(*a)), "the server's check passes")

	srv.confirm(p.ID)
	e.Handle(ctx, p.ID)
	require.Equal(t, []string{p.ID + " placed"}, srv.reports, "%s %v", srv.results[p.ID].Error, srv.results[p.ID].Checks)
	assert.Equal(t, []orderplan.StopRule{t1ToEntry}, book.List()[0].StopRules)
	assert.True(t, e.rulesApplied(*a))

	st, rec := e.recoverAction(ctx, p)
	assert.Equal(t, StatusPlaced, st, rec.Error)
}

// The state is kept by what a rule is, not where it stood; StopToEntry (from
// before) becomes an ordinary rule; the bars of a timeframe no longer read are
// forgotten, a kept one goes on; a resting entry's time condition sets when
// it expires.
func TestSetRules_State(t *testing.T) {
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	p := TradePlan{ID: "p1", Symbol: "BTCUSDT", Side: orderplan.Long, Phase: PhaseOpen, TickSize: 0.1,
		Targets:     []orderplan.TargetLeg{{Price: 66000, Fraction: 0.5}, {Price: 66500, Fraction: 0.25}, {Price: 67000, Fraction: 0.25}},
		StopToEntry: true, StopMoved: true, StopRules: []orderplan.StopRule{t2ToTarget1}, StopState: []string{ruleDone, ""},
		Conditions: []orderplan.Condition{
			{Kind: orderplan.CloseBelow, Timeframe: "1h", Price: 64500, Applies: orderplan.OnPosition},
			{Kind: orderplan.CloseBelow, Timeframe: "15m", Price: 64600, Applies: orderplan.OnPosition},
		},
		Checked: map[string]time.Time{"1h": at, "15m": at},
	}
	keep15 := p.Conditions[1]
	a := orderplan.Action{Kind: orderplan.ActRules, TickSize: 0.1,
		StopRules:  []orderplan.StopRule{t2ToTarget1, t1ToEntry},
		Conditions: []orderplan.Condition{keep15, {Kind: orderplan.CloseBelow, Timeframe: "4h", Price: 64400, Applies: orderplan.OnPosition}}}
	setRules(&p, a)
	assert.False(t, p.StopToEntry)
	assert.Equal(t, []orderplan.StopRule{t2ToTarget1, t1ToEntry}, p.StopRules)
	assert.Equal(t, []string{"", ruleDone}, p.StopState, "each rule keeps its own state wherever it stands now")
	assert.Equal(t, map[string]time.Time{"15m": at}, p.Checked, "1h no longer read: forgotten; 4h starts at its next bar; 15m goes on")

	r := TradePlan{ID: "p2", Symbol: "BTCUSDT", Side: orderplan.Long, TickSize: 0.1, Placed: at, Expires: at.Add(limitTTL)}
	cancelAt := at.Add(3 * time.Hour)
	setRules(&r, orderplan.Action{Kind: orderplan.ActRules, Resting: true, TickSize: 0.1,
		Conditions: []orderplan.Condition{{Kind: orderplan.AtTime, At: cancelAt, Applies: orderplan.OnEntry}}})
	assert.Equal(t, cancelAt, r.Expires)
}

// failedNames are the checks that failed, by name.
func failedNames(cs []orderplan.Check) []string {
	var out []string
	for _, c := range cs {
		if !c.OK {
			out = append(out, c.Name)
		}
	}
	return out
}

// Bybit's orders hold their own stop: no plans there, so no rules to change.
func TestRules_NotWithoutPlans(t *testing.T) {
	e, srv, _ := rig(t)
	e.AsManager("bots-1")
	e.HandleActNow(context.Background(), ActNowRequest{Request: "rq-b", Action: ActionRequest{Kind: KindRules, Venue: "bybit_futures", Pair: "BTCUSDT",
		StopRules: []orderplan.StopRule{t1ToEntry}}})
	assert.Equal(t, RequestRefused, srv.requests["rq-b"])
	assert.Contains(t, srv.manualDocs["rq-b"].Error, "kept by the order manager")
}
