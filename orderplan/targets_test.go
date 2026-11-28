package orderplan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Half at the first target, a quarter at the second, the rest at the third.
func ladder() Manual {
	o := manualLong()
	o.Qty, o.Target = 0.04, 0
	o.Targets = []TargetLeg{{Price: 101000.04, Fraction: 0.5}, {Price: 102000, Fraction: 0.25}, {Price: 103000, Fraction: 0.25}}
	o.StopToEntry = true
	return o
}

func TestBuildManual_Targets(t *testing.T) {
	tk := BuildManual(ladder(), btc, acc, lim, true)
	require.True(t, tk.OK, "%v", tk.Checks)
	require.Len(t, tk.Targets, 3)
	assert.Equal(t, []float64{0.02, 0.01, 0.01}, []float64{tk.Targets[0].Qty, tk.Targets[1].Qty, tk.Targets[2].Qty})
	assert.Equal(t, 101000.0, tk.Targets[0].Price, "on the grid")
	assert.Equal(t, 103000.0, tk.Target, "Target is the last")
	assert.True(t, tk.StopToEntry)
	assert.InDelta(t, 0.02*950+0.01*1950+0.01*2950, tk.Reward, 1e-9, "the reward is the parts' sum")
	assert.InDelta(t, tk.Reward/tk.Risk, tk.RewardRisk, 1e-9)
	assert.Empty(t, failedNames(VerifyShape(tk)))

	// The parts are in the hash: another split is another ticket.
	o := ladder()
	o.Targets[0].Fraction, o.Targets[1].Fraction = 0.25, 0.5
	other := BuildManual(o, btc, acc, lim, true)
	require.True(t, other.OK, "%v", other.Checks)
	assert.NotEqual(t, tk.Hash, other.Hash)
	o = ladder()
	o.StopToEntry = false
	assert.NotEqual(t, tk.Hash, BuildManual(o, btc, acc, lim, true).Hash)

	// A tampered part fails the shape check.
	bad := tk
	bad.Targets = append([]TargetLeg(nil), tk.Targets...)
	bad.Targets[2].Qty = 0.02
	assert.Contains(t, failedNames(VerifyShape(bad)), "targets")
}

// One target, however it is given, is the ticket it always was: no Targets,
// and the same hash.
func TestBuildManual_OneTargetUnchanged(t *testing.T) {
	plain := BuildManual(manualLong(), btc, acc, lim, true)
	o := manualLong()
	o.Target, o.Targets = 0, []TargetLeg{{Price: 103000.06, Fraction: 1}}
	one := BuildManual(o, btc, acc, lim, true)
	require.True(t, one.OK, "%v", one.Checks)
	assert.Empty(t, one.Targets)
	assert.Equal(t, plain.Hash, one.Hash)
	assert.Equal(t, "", targetsHash(plain))
}

func TestBuildManual_TargetsRefused(t *testing.T) {
	cases := map[string]struct {
		edit func(o *Manual)
		want string
	}{
		"parts not the whole": {func(o *Manual) { o.Targets[2].Fraction = 0.5 }, "target parts"},
		"a part of nothing":   {func(o *Manual) { o.Targets[1].Fraction = 0 }, "target parts"},
		"out of order":        {func(o *Manual) { o.Targets[1].Price = 100900 }, "target order"},
		"first below the price": {func(o *Manual) {
			o.Targets[0].Price = 100000
		}, "first target side"},
		"too many": {func(o *Manual) {
			o.Targets = []TargetLeg{{101000, 0.2, 0}, {101500, 0.2, 0}, {102000, 0.2, 0}, {102500, 0.2, 0}, {103000, 0.2, 0}}
		}, "targets"},
		"a part under the minimum": {func(o *Manual) { o.Qty = 0.003 }, "target sizes"},
		"no stop":                  {func(o *Manual) { o.Stop = 0 }, "stop"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			o := ladder()
			c.edit(&o)
			tk := BuildManual(o, btc, acc, lim, false)
			assert.False(t, tk.OK)
			assert.Contains(t, failed(tk), c.want)
		})
	}
}

func TestSplitQty(t *testing.T) {
	legs := []TargetLeg{{Fraction: 0.5}, {Fraction: 0.25}, {Fraction: 0.25}}
	assert.Equal(t, []float64{3.2, 1.6, 1.6}, SplitQty(legs, 6.4, 0.1))
	assert.Equal(t, []float64{3.2, 1.6, 1.7}, SplitQty(legs, 6.5, 0.1), "the last takes the rest")
	assert.Equal(t, []float64{0.1, 0, 0.2}, SplitQty(legs, 0.3, 0.1), "a part of nothing goes to the last")
	assert.Equal(t, []float64{}, SplitQty(nil, 1, 0.1))
}

// The AI's plan with several targets: sized from the risk as always, then
// split; the reward to risk is the parts' together.
func TestBuild_Targets(t *testing.T) {
	p := longPlan()
	p.Venue = "binance_futures"
	p.Targets = []TargetLeg{{Price: 101500, Fraction: 0.5}, {Price: 102000, Fraction: 0.25}, {Price: 103000.06, Fraction: 0.25}}
	p.StopToEntry = true
	tk := Build(p, btc, acc, lim)
	require.True(t, tk.OK, "%v", tk.Checks)
	plain := Build(longPlan(), btc, acc, lim)
	assert.Equal(t, plain.Qty, tk.Qty, "the size comes from the stop, as for one target")
	require.Len(t, tk.Targets, 3)
	var sum float64
	for _, l := range tk.Targets {
		sum += l.Qty
	}
	assert.InDelta(t, tk.Qty, sum, 1e-9)
	assert.Less(t, tk.RewardRisk, plain.RewardRisk, "taking parts early pays less than all at the last")
	assert.Empty(t, failedNames(VerifyShape(tk)))

	l := lim
	l.MinRewardToRisk = plain.RewardRisk - 0.01
	assert.Contains(t, failed(Build(p, btc, acc, l)), "reward to risk", "judged on the parts together")

	// At placing, the first target is the one the price must not have passed.
	m := btc
	m.Mark = 101600
	assert.Contains(t, failedNames(Recheck(tk, m, acc, lim, Tolerance{PriceDrift: 0.02, RiskSlack: 0.5})), "price now")
	m.Mark = 100100
	assert.NotContains(t, failedNames(Recheck(tk, m, acc, lim, Tolerance{PriceDrift: 0.02, RiskSlack: 0.5})), "price now")
}
