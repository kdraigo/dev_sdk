package orderplan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Trade R7's shape: a short AAVEUSDT 1.1 from 92.8, stop 97.2, targets 85
// (0.6) and 82.95 (0.5), the price now 89.5, placed without rules.
var r7Market = Market{TickSize: 0.01, StepSize: 0.1, MinQty: 0.1, MinNotional: 5, MaxLeverage: 20, Mark: 89.5}

func r7Plan() RulesPlan {
	return RulesPlan{ID: "plan-r7", Side: Short, Open: true, Qty: 1.1, Entry: 92.8, InitStop: 97.2, Stop: 97.2,
		Targets: []TargetLeg{{Price: 85, Fraction: 0.6 / 1.1}, {Price: 82.95, Fraction: 0.5 / 1.1}}}
}

var afterT1ToEntry = StopRule{On: OnTargetFill, Target: 1, To: ToEntry}

func TestBuildRules_R7(t *testing.T) {
	a := BuildRules("binance_futures", "aaveusdt", r7Plan(), RulesChange{StopRules: []StopRule{afterT1ToEntry}}, r7Market, actLimits)
	require.True(t, a.OK, "%v", a.Checks)
	assert.Equal(t, ActRules, a.Kind)
	assert.Equal(t, "AAVEUSDT", a.Symbol)
	assert.Equal(t, []StopRule{afterT1ToEntry}, a.StopRules)
	assert.Empty(t, a.OldStopRules)
	assert.Equal(t, 97.2, a.OldStop)
	assert.Equal(t, "plan-r7", a.Plan)
	assert.True(t, Passed(VerifyAction(a)), "%v", VerifyAction(a))

	// A different set is a different hash; the same set built again is the
	// same one.
	b := BuildRules("binance_futures", "AAVEUSDT", r7Plan(), RulesChange{StopRules: []StopRule{{On: OnTargetFill, Target: 1, To: ToEntryFees}}}, r7Market, actLimits)
	require.True(t, b.OK, "%v", b.Checks)
	assert.NotEqual(t, a.Hash, b.Hash)
	again := BuildRules("binance_futures", "AAVEUSDT", r7Plan(), RulesChange{StopRules: []StopRule{afterT1ToEntry}}, r7Market, actLimits)
	assert.Equal(t, a.Hash, again.Hash)

	// Changed after it was built: not the one confirmed.
	c := a
	c.StopRules = []StopRule{{On: OnTargetFill, Target: 1, To: ToPrice, ToPrice: 90}}
	assert.False(t, Passed(VerifyAction(c)))
}

// Once the stop is at the entry: a kept rule (done, its level now the stop)
// is not checked again; a new one must tighten the stop as it is now; +1R is
// still measured from the stop the order was placed with.
func TestBuildRules_KeptAndNew(t *testing.T) {
	p := r7Plan()
	p.Stop = 92.8
	p.StopRules = []StopRule{afterT1ToEntry}

	plusOneR := StopRule{On: OnPriceReach, R: 1, To: ToEntryFees} // 92.8 − 4.4 = 88.4
	a := BuildRules("binance_futures", "AAVEUSDT", p, RulesChange{StopRules: []StopRule{afterT1ToEntry, plusOneR}}, r7Market, actLimits)
	require.True(t, a.OK, "%v", a.Checks)
	assert.Equal(t, []StopRule{afterT1ToEntry, plusOneR}, a.StopRules)
	assert.Equal(t, []StopRule{afterT1ToEntry}, a.OldStopRules)

	looser := StopRule{On: OnTargetFill, Target: 1, To: ToPrice, ToPrice: 94}
	b := BuildRules("binance_futures", "AAVEUSDT", p, RulesChange{StopRules: []StopRule{afterT1ToEntry, looser}}, r7Market, actLimits)
	assert.False(t, b.OK)
	assert.Equal(t, []string{"new stop rule 1"}, failedNames(b.Checks), "94 is above the stop at the entry, 92.8")

	same := BuildRules("binance_futures", "AAVEUSDT", p, RulesChange{StopRules: []StopRule{afterT1ToEntry}}, r7Market, actLimits)
	assert.Equal(t, []string{"changed"}, failedNames(same.Checks))
}

// A trail and a condition on the position; one on the entry is refused once
// it filled; a resting entry takes both kinds.
func TestBuildRules_TrailAndConditions(t *testing.T) {
	tr := &Trail{Start: TrailAfterTarget, StartTarget: 1, Timeframe: "15M", By: ByPercent, Percent: 1}
	above := Condition{Kind: CloseAbove, Timeframe: "4h", Price: 93.5, Applies: OnPosition}
	a := BuildRules("binance_futures", "AAVEUSDT", r7Plan(), RulesChange{Trail: tr, Conditions: []Condition{above}}, r7Market, actLimits)
	require.True(t, a.OK, "%v", a.Checks)
	require.NotNil(t, a.Trail)
	assert.Equal(t, "15m", a.Trail.Timeframe)
	assert.Equal(t, []Condition{above}, a.Conditions)

	// Beyond the stop (97.2): the stop fills first.
	pastStop := Condition{Kind: CloseAbove, Timeframe: "4h", Price: 98, Applies: OnPosition}
	b := BuildRules("binance_futures", "AAVEUSDT", r7Plan(), RulesChange{Conditions: []Condition{pastStop}}, r7Market, actLimits)
	assert.False(t, b.OK)

	onEntry := Condition{Kind: CloseAbove, Timeframe: "1h", Price: 93, Applies: OnEntry}
	c := BuildRules("binance_futures", "AAVEUSDT", r7Plan(), RulesChange{Conditions: []Condition{onEntry}}, r7Market, actLimits)
	assert.False(t, c.OK)
	assert.Contains(t, failedNames(c.Checks), "condition 1")

	resting := r7Plan()
	resting.Open, resting.EntryID, resting.Entry = false, "ent-1", 91
	d := BuildRules("binance_futures", "AAVEUSDT", resting, RulesChange{StopRules: []StopRule{afterT1ToEntry}, Conditions: []Condition{onEntry}}, r7Market, actLimits)
	require.True(t, d.OK, "%v", d.Checks)
	assert.True(t, d.Resting)
	assert.Equal(t, "ent-1", d.OrderID)
	assert.True(t, Passed(VerifyAction(d)), "%v", VerifyAction(d))
}

// Before it is applied: the position (or the resting entry) is still there.
func TestRecheckAction_Rules(t *testing.T) {
	a := BuildRules("binance_futures", "AAVEUSDT", r7Plan(), RulesChange{StopRules: []StopRule{afterT1ToEntry}}, r7Market, actLimits)
	require.True(t, a.OK)
	h := Held{Side: Short, Qty: 1.1, Entry: 92.8, Stop: 97.2}
	assert.True(t, Passed(RecheckAction(a, &h, nil, r7Market, actLimits)))
	assert.False(t, Passed(RecheckAction(a, nil, nil, r7Market, actLimits)), "closed since")

	resting := r7Plan()
	resting.Open, resting.EntryID = false, "ent-1"
	b := BuildRules("binance_futures", "AAVEUSDT", resting, RulesChange{StopRules: []StopRule{afterT1ToEntry}}, r7Market, actLimits)
	require.True(t, b.OK, "%v", b.Checks)
	assert.True(t, Passed(RecheckAction(b, nil, &Resting{ID: "ent-1", Side: Short, Qty: 1.1, Price: 92.8}, r7Market, actLimits)))
	assert.False(t, Passed(RecheckAction(b, nil, nil, r7Market, actLimits)), "the entry is gone")
}
