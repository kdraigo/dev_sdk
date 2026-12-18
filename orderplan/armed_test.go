package orderplan

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Arm on close (wiki roadmap/order_manager_arm_on_close.md): a short on the
// retest of a breakdown, the price 100,050 now. Once a 1d bar closes below
// 99,000, a sell limit at 99,200, stop 100,500, target 97,000.
func armedShort() Plan {
	return Plan{Venue: "binance_futures", Symbol: "BTCUSDT", Side: Short, EntryType: AtLimit, Entry: 99200, Stop: 100500, Target: 97000,
		Conditions: []Condition{{Kind: CloseBelow, Timeframe: "1D", Price: 99000, Applies: OnArm}}}
}

func TestBuild_Armed(t *testing.T) {
	tk := Build(armedShort(), condMarket(), acc, lim)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.NotContains(t, failedNames(tk.Checks), "limit side", "measured from the level, not the price now")
	arm, ok := tk.Armed()
	require.True(t, ok)
	assert.Equal(t, Condition{Kind: CloseBelow, Timeframe: "1d", Price: 99000, Applies: OnArm}, arm)
	assert.Equal(t, "place the limit entry once a 1d bar closes below 99000", arm.Text())
	assert.Empty(t, failedNames(VerifyShape(tk)), "the server's check passes")
	// No time on the arm: the proposal carries the 48-hour default as the
	// arm's own time (F2), so the card shows it and the hash binds it.
	require.Len(t, tk.Conditions, 2)
	assert.Equal(t, Condition{Kind: AtTime, At: condNow.Add(48 * time.Hour), Applies: OnArm}, tk.Conditions[1])
	assert.Equal(t, condNow.Add(48*time.Hour), ArmUntil(tk.Conditions, condNow.Add(time.Hour)), "the ticket's time, not the arming's")
	assert.Equal(t, condNow.Add(48*time.Hour), ArmUntil(nil, condNow), "no time at all: the default from then")
	assert.Empty(t, WithoutArm(tk.Conditions))
	again := Build(armedShort(), condMarket(), acc, lim)
	assert.Equal(t, tk.Hash, again.Hash, "built twice at the same time, the same ticket")
	assert.Equal(t, 1, countArmTimes(Build(Plan{Venue: tk.Venue, Symbol: tk.Symbol, Side: tk.Side, EntryType: AtLimit, Entry: tk.Entry, Stop: tk.Stop, Target: tk.Target, Conditions: tk.Conditions}, condMarket(), acc, lim).Conditions),
		"a ticket's conditions built again keep one time")

	// A time on the arm ends the wait then; entry and position conditions
	// come along (counted from the placing).
	p := armedShort()
	until := condNow.Add(3 * 24 * time.Hour)
	p.Conditions = append(p.Conditions,
		Condition{Kind: AtTime, At: until, Applies: OnArm},
		Condition{Kind: CloseAbove, Timeframe: "4h", Price: 99800, Applies: OnEntry},
		Condition{Kind: CloseAbove, Timeframe: "4h", Price: 100300, Applies: OnPosition})
	tk = Build(p, condMarket(), acc, lim)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.Equal(t, until, ArmUntil(tk.Conditions, condNow))
	assert.Equal(t, "stop waiting at 2026-12-02 10:00 UTC if no bar armed it (nothing placed)", tk.Conditions[1].Text())
	assert.Equal(t, 1, countArmTimes(tk.Conditions), "its own time: no default beside it")
	assert.Len(t, WithoutArm(tk.Conditions), 2)
	assert.Empty(t, failedNames(VerifyShape(tk)))

	// A long on the retest of a breakout.
	l := Plan{Venue: "binance_futures", Symbol: "BTCUSDT", Side: Long, EntryType: AtLimit, Entry: 100900, Stop: 99900, Target: 104000,
		Conditions: []Condition{{Kind: CloseAbove, Timeframe: "4h", Price: 101000, Applies: OnArm}}}
	tl := Build(l, condMarket(), acc, lim)
	require.True(t, tl.OK, "%v", tl.Checks)
}

func TestBuild_ArmedRefused(t *testing.T) {
	cases := map[string]struct {
		edit func(p *Plan)
		want string
	}{
		"at market": {func(p *Plan) { p.EntryType = AtMarket }, "condition 1"},
		"a short armed on a close above": {func(p *Plan) {
			p.Conditions[0].Kind, p.Conditions[0].Price = CloseAbove, 100200
		}, "condition 1"},
		"the limit below the level":    {func(p *Plan) { p.Entry = 98900 }, "condition 1"},
		"a level the price is past":    {func(p *Plan) { p.Conditions[0].Price = 100100; p.Entry = 100200 }, "condition 1"},
		"the limit far from the level": {func(p *Plan) { p.Entry, p.Stop = 110000, 111000 }, "entry"},
		"two bars": {func(p *Plan) {
			p.Conditions = append(p.Conditions, Condition{Kind: CloseBelow, Timeframe: "4h", Price: 98500, Applies: OnArm})
		}, "condition 2"},
		"a time on the entry": {func(p *Plan) {
			p.Conditions = append(p.Conditions, Condition{Kind: AtTime, At: condNow.Add(time.Hour), Applies: OnEntry})
		}, "condition 2"},
		"a time on the arm too far": {func(p *Plan) {
			p.Conditions = append(p.Conditions, Condition{Kind: AtTime, At: condNow.Add(8 * 24 * time.Hour), Applies: OnArm})
		}, "condition 2"},
		"a time on the arm and no bar": {func(p *Plan) {
			p.Conditions = []Condition{{Kind: AtTime, At: condNow.Add(time.Hour), Applies: OnArm}}
		}, "condition 1"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := armedShort()
			c.edit(&p)
			tk := Build(p, condMarket(), acc, lim)
			assert.False(t, tk.OK)
			assert.Contains(t, failed(tk), c.want)
		})
	}

	// Changed after it was built: the server refuses it.
	tk := Build(armedShort(), condMarket(), acc, lim)
	require.True(t, tk.OK)
	tampered := tk
	tampered.Conditions = []Condition{{Kind: CloseBelow, Timeframe: "1d", Price: 99100, Applies: OnArm}}
	assert.Contains(t, failedNames(VerifyShape(tampered)), "unchanged")
}

// At its bar: checked again, and the limit must rest, not fill at once.
func TestRecheckArmed(t *testing.T) {
	tk := Build(armedShort(), condMarket(), acc, lim)
	require.True(t, tk.OK)
	m := condMarket()

	m.Mark = 98900 // the bar closed below 99,000
	assert.True(t, Passed(RecheckArmed(tk, m, acc, lim, Tolerance{PriceDrift: 0.003, RiskSlack: 0.1})))

	m.Mark = 99300 // back above the limit: a sell limit at 99,200 would fill at once
	cs := RecheckArmed(tk, m, acc, lim, Tolerance{})
	assert.Contains(t, failedNames(cs), "limit side")

	m.Mark = 98900
	busy := acc
	busy.PositionOnSymbol = true
	assert.Contains(t, failedNames(RecheckArmed(tk, m, busy, lim, Tolerance{})), "one position per contract")

	plain := Build(conditionalPlan(), condMarket(), acc, lim)
	assert.Contains(t, failedNames(RecheckArmed(plain, m, acc, lim, Tolerance{})), "armed", "only an armed ticket")
}

// The user's own ticket and a rules change do not arm an entry.
func TestArmed_NotFromTheTicketOrARulesChange(t *testing.T) {
	o := manualLong()
	o.EntryType, o.Entry = AtLimit, 99900
	o.Conditions = []Condition{{Kind: CloseAbove, Timeframe: "1h", Price: 100200, Applies: OnArm}}
	assert.Contains(t, failed(BuildManual(o, condMarket(), acc, lim, true)), "conditions")

	a := BuildRules("binance_futures", "AAVEUSDT", r7Plan(),
		RulesChange{Conditions: []Condition{{Kind: CloseAbove, Timeframe: "1h", Price: 95, Applies: OnArm}}}, r7Market, actLimits)
	assert.False(t, a.OK)
	assert.Contains(t, failedNames(a.Checks), "condition 1")
}

func countArmTimes(conds []Condition) int {
	n := 0
	for _, k := range conds {
		if k.Applies == OnArm && k.Kind == AtTime {
			n++
		}
	}
	return n
}
