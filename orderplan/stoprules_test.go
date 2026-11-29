package orderplan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The ladder (targets 101000 / 102000 / 103000, entry at the mark 100050, stop
// 99000) with the user's rules: after target 1 the stop to the entry, after
// target 2 to target 1; plus +1R to the entry + fees and a 1h close above
// 101500 to 100500.
func ruledLadder() Manual {
	o := ladder()
	o.StopToEntry = false
	o.StopRules = []StopRule{
		{On: OnTargetFill, Target: 1, To: ToEntry},
		{On: OnTargetFill, Target: 2, To: ToTarget, ToTarget: 1},
		{On: OnPriceReach, R: 1, To: ToEntryFees},
		{On: OnBarClose, Timeframe: "1H", Kind: CloseAbove, Price: 101500.04, To: ToPrice, ToPrice: 100500.02},
	}
	return o
}

func TestBuildManual_StopRules(t *testing.T) {
	tk := BuildManual(ruledLadder(), btc, acc, lim, true)
	require.True(t, tk.OK, "%v", tk.Checks)
	require.Len(t, tk.StopRules, 4)
	assert.Equal(t, StopRule{On: OnBarClose, Timeframe: "1h", Kind: CloseAbove, Price: 101500, To: ToPrice, ToPrice: 100500}, tk.StopRules[3], "on the grid, the timeframe written one way")
	assert.Equal(t, []string{
		"after target 1: stop to the entry",
		"after target 2: stop to target 1",
		"when the price reaches +1R: stop to the entry + fees",
		"if a 1h bar closes above 101500: stop to 100500",
	}, []string{tk.StopRules[0].Text(), tk.StopRules[1].Text(), tk.StopRules[2].Text(), tk.StopRules[3].Text()})
	assert.Empty(t, failedNames(VerifyShape(tk)))

	// The rules are in the hash; an order without them keeps its old hash.
	plain := ruledLadder()
	plain.StopRules = nil
	plainTk := BuildManual(plain, btc, acc, lim, true)
	assert.NotEqual(t, plainTk.Hash, tk.Hash)
	assert.Equal(t, "", stopRulesHash(plainTk))
	other := ruledLadder()
	other.StopRules[0].To = ToEntryFees
	assert.NotEqual(t, BuildManual(other, btc, acc, lim, true).Hash, tk.Hash)

	tampered := tk
	tampered.StopRules = append([]StopRule(nil), tk.StopRules...)
	tampered.StopRules[1].ToTarget = 2
	assert.Contains(t, failedNames(VerifyShape(tampered)), "unchanged")
}

func TestBuildManual_StopRulesRefused(t *testing.T) {
	cases := map[string]struct {
		edit func(o *Manual)
		want string
	}{
		"after the last target": {func(o *Manual) { o.StopRules = []StopRule{{On: OnTargetFill, Target: 3, To: ToEntry}} }, "stop rule 1"},
		"after a target, with one target": {func(o *Manual) {
			o.Targets, o.Target = nil, 103000
			o.StopRules = []StopRule{{On: OnTargetFill, Target: 1, To: ToEntry}}
		}, "stop rule 1"},
		"to the target that just filled": {func(o *Manual) {
			o.StopRules = []StopRule{{On: OnTargetFill, Target: 2, To: ToTarget, ToTarget: 2}}
		}, "stop rule 1"},
		"a price below the entry": {func(o *Manual) { o.StopRules = []StopRule{{On: OnPriceReach, Price: 99900, To: ToEntry}} }, "stop rule 1"},
		"a price the market is past": {func(o *Manual) {
			o.StopRules = []StopRule{{On: OnPriceReach, Price: 100040, To: ToPrice, ToPrice: 99500}}
		}, "stop rule 1"},
		"a new stop under the stop": {func(o *Manual) {
			o.StopRules = []StopRule{{On: OnTargetFill, Target: 1, To: ToPrice, ToPrice: 98000}}
		}, "stop rule 1"},
		"a new stop over where it acts": {func(o *Manual) {
			o.StopRules = []StopRule{{On: OnPriceReach, Price: 100500, To: ToPrice, ToPrice: 100600}}
		}, "stop rule 1"},
		"a close above, below the price": {func(o *Manual) {
			o.StopRules = []StopRule{{On: OnBarClose, Timeframe: "1h", Kind: CloseAbove, Price: 99900, To: ToEntry}}
		}, "stop rule 1"},
		"a timeframe not offered": {func(o *Manual) {
			o.StopRules = []StopRule{{On: OnBarClose, Timeframe: "3m", Kind: CloseAbove, Price: 101000, To: ToEntry}}
		}, "stop rule 1"},
		"an unknown event": {func(o *Manual) { o.StopRules = []StopRule{{On: "time", To: ToEntry}} }, "stop rule 1"},
		"an unknown place":  {func(o *Manual) { o.StopRules = []StopRule{{On: OnTargetFill, Target: 1, To: "liquidation"}} }, "stop rule 1"},
		"+R too far":        {func(o *Manual) { o.StopRules = []StopRule{{On: OnPriceReach, R: 25, To: ToEntry}} }, "stop rule 1"},
		"too many": {func(o *Manual) {
			o.StopRules = append(o.StopRules, StopRule{On: OnTargetFill, Target: 1, To: ToEntryFees})
		}, "stop rules"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			o := ruledLadder()
			tc.edit(&o)
			tk := BuildManual(o, btc, acc, lim, true)
			assert.False(t, tk.OK)
			assert.Contains(t, failed(tk), tc.want)
		})
	}

	// Rules move a stop: an order without one takes none.
	o := manualLong()
	o.Stop = 0
	o.StopRules = []StopRule{{On: OnPriceReach, R: 1, To: ToEntry}}
	tk := BuildManual(o, btc, acc, lim, false)
	assert.False(t, tk.OK)
	assert.Contains(t, failed(tk), "stop rules")
}

func TestBuild_StopRulesOnAShort(t *testing.T) {
	p := Plan{Venue: "binance_futures", Symbol: "BTCUSDT", Side: Short, EntryType: AtMarket, Entry: 100100, Stop: 101000, Target: 97000,
		Targets:   []TargetLeg{{Price: 99000, Fraction: 0.5}, {Price: 97000, Fraction: 0.5}},
		StopRules: []StopRule{{On: OnTargetFill, Target: 1, To: ToEntryFees}, {On: OnPriceReach, Price: 99500, To: ToPrice, ToPrice: 100000}}}
	tk := Build(p, btc, acc, lim)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.Equal(t, 99949.9, RuleLevel(tk.StopRules[0], Short, 100050, tk.Targets, 0.1), "the entry less 0.1% (99949.95), down to the tick")
	p.StopRules[1].ToPrice = 101500
	assert.Contains(t, failed(Build(p, btc, acc, lim)), "stop rule 2", "a short's stop moves down")
}

func TestRuleLevels(t *testing.T) {
	legs := []TargetLeg{{Price: 101000}, {Price: 102000}}
	assert.Equal(t, 100150.1, RuleLevel(StopRule{To: ToEntryFees}, Long, 100050, legs, 0.1), "the entry + 0.1%, up to the tick")
	assert.Equal(t, 100050.0, RuleLevel(StopRule{To: ToEntry}, Long, 100050.04, legs, 0.1))
	assert.Equal(t, 101000.0, RuleLevel(StopRule{To: ToTarget, ToTarget: 1}, Long, 100050, legs, 0.1))
	assert.Equal(t, 0.0, RuleLevel(StopRule{To: ToTarget, ToTarget: 3}, Long, 100050, legs, 0.1))
	assert.Equal(t, 101100.0, TriggerLevel(StopRule{On: OnPriceReach, R: 1}, Long, 100050, 99000, 0.1), "+1R from the fill")
	assert.Equal(t, 98100.0, TriggerLevel(StopRule{On: OnPriceReach, R: 2}, Short, 100050, 101025, 0.1))
	assert.Equal(t, 0.0, TriggerLevel(StopRule{On: OnTargetFill, Target: 1}, Long, 100050, 99000, 0.1))
}

func TestEffectiveRules(t *testing.T) {
	assert.Nil(t, EffectiveRules(nil, false))
	assert.Equal(t, []StopRule{StopToEntryRule()}, EffectiveRules(nil, true), "StopToEntry is the first rule")
	r := []StopRule{{On: OnTargetFill, Target: 2, To: ToTarget, ToTarget: 1}}
	assert.Equal(t, []StopRule{StopToEntryRule(), r[0]}, EffectiveRules(r, true))
	both := []StopRule{StopToEntryRule(), r[0]}
	assert.Equal(t, both, EffectiveRules(both, true), "said once")
}
