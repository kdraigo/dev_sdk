package orderplan

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var condNow = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

// A limit entry with its conditions: cancelled on a 1h close below 99,500 or
// at a time; once open, closed on a 4h close below 99,600.
func conditionalPlan() Plan {
	p := longPlan()
	p.EntryType = AtLimit
	p.Conditions = []Condition{
		{Kind: CloseBelow, Timeframe: "1H", Price: 99500.04, Applies: OnEntry},
		{Kind: AtTime, At: condNow.Add(48 * time.Hour), Applies: OnEntry},
		{Kind: CloseBelow, Timeframe: "4h", Price: 99600, Applies: OnPosition},
	}
	return p
}

func condMarket() Market {
	m := btc
	m.Now = condNow
	return m
}

func TestBuild_Conditions(t *testing.T) {
	tk := Build(conditionalPlan(), condMarket(), acc, lim)
	require.True(t, tk.OK, "%v", tk.Checks)
	require.Len(t, tk.Conditions, 3)
	assert.Equal(t, Condition{Kind: CloseBelow, Timeframe: "1h", Price: 99500, Applies: OnEntry}, tk.Conditions[0], "on the grid, the timeframe written one way")
	assert.Equal(t, "cancel the entry if a 1h bar closes below 99500", tk.Conditions[0].Text())
	assert.Equal(t, "cancel the entry at 2026-12-01 10:00 UTC", tk.Conditions[1].Text())
	assert.Equal(t, "close the position at market if a 4h bar closes below 99600", tk.Conditions[2].Text())
	assert.Empty(t, failedNames(VerifyShape(tk)))

	plain := conditionalPlan()
	plain.Conditions = nil
	assert.NotEqual(t, Build(plain, condMarket(), acc, lim).Hash, tk.Hash, "the conditions are in the hash")
	assert.Equal(t, "", conditionsHash(Build(plain, condMarket(), acc, lim)))

	tampered := tk
	tampered.Conditions = append([]Condition(nil), tk.Conditions...)
	tampered.Conditions[2].Price = 99000
	assert.Contains(t, failedNames(VerifyShape(tampered)), "unchanged")
}

func TestBuild_ConditionsRefused(t *testing.T) {
	cases := map[string]struct {
		edit func(p *Plan)
		want string
	}{
		"on the entry of a market order": {func(p *Plan) { p.EntryType = AtMarket }, "condition 1"},
		"a level the price is past":      {func(p *Plan) { p.Conditions[0].Kind = CloseAbove }, "condition 1"},
		"beyond the stop":                {func(p *Plan) { p.Conditions[2].Price = 98000 }, "condition 3"},
		"a time gone":                    {func(p *Plan) { p.Conditions[1].At = condNow.Add(-time.Minute) }, "condition 2"},
		"a time too far":                 {func(p *Plan) { p.Conditions[1].At = condNow.Add(8 * 24 * time.Hour) }, "condition 2"},
		"a time on the position":         {func(p *Plan) { p.Conditions[1].Applies = OnPosition }, "condition 2"},
		"two times": {func(p *Plan) {
			p.Conditions = append(p.Conditions, Condition{Kind: AtTime, At: condNow.Add(time.Hour), Applies: OnEntry})
		}, "condition 4"},
		"an unknown timeframe": {func(p *Plan) { p.Conditions[0].Timeframe = "3h" }, "condition 1"},
		"an unknown kind":      {func(p *Plan) { p.Conditions[0].Kind = "touch" }, "condition 1"},
		"acting on nothing":    {func(p *Plan) { p.Conditions[0].Applies = "" }, "condition 1"},
		"too many": {func(p *Plan) {
			p.Conditions = append(p.Conditions, p.Conditions[0], p.Conditions[0])
		}, "conditions"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := conditionalPlan()
			c.edit(&p)
			tk := Build(p, condMarket(), acc, lim)
			assert.False(t, tk.OK)
			assert.Contains(t, failed(tk), c.want)
		})
	}
}

// The user's own orders take the same conditions.
func TestBuildManual_Conditions(t *testing.T) {
	o := manualLong()
	o.Conditions = []Condition{{Kind: CloseBelow, Timeframe: "15m", Price: 99600, Applies: OnPosition}}
	tk := BuildManual(o, condMarket(), acc, lim, true)
	require.True(t, tk.OK, "%v", tk.Checks)
	require.Len(t, tk.Conditions, 1)

	o.Conditions[0].Applies = OnEntry
	assert.Contains(t, failed(BuildManual(o, condMarket(), acc, lim, true)), "condition 1", "an entry condition needs a limit")
}

func TestTimeframeOf(t *testing.T) {
	d, ok := TimeframeOf("4H")
	assert.True(t, ok)
	assert.Equal(t, 4*time.Hour, d)
	_, ok = TimeframeOf("1w")
	assert.False(t, ok)
}
