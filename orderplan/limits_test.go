package orderplan

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The optional limits: off at their zero value, refusing with their own check
// when set.

func TestRiskPerMarket(t *testing.T) {
	l := lim
	l.RiskPerMarket = map[string]float64{"btcusdt": 20}
	tk := Build(longPlan(), btc, acc, l)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.Equal(t, 0.019, tk.Qty, "20 USDT over a 1050 stop, not the default 50")

	p := longPlan()
	p.Risk = 10
	assert.Equal(t, 0.009, Build(p, btc, acc, l).Qty, "a plan's own risk still lowers it")
	p.Risk = 40
	assert.Equal(t, 0.019, Build(p, btc, acc, l).Qty, "and never raises it")

	l.RiskPerMarket = map[string]float64{"ETHUSDT": 5}
	assert.Equal(t, 0.047, Build(longPlan(), btc, acc, l).Qty, "another market's risk does not apply")
	assert.Equal(t, 50.0, l.RiskFor("BTCUSDT"))
	assert.Equal(t, 5.0, l.RiskFor("ethusdt"))
}

func TestRecheckUsesTheMarketsRisk(t *testing.T) {
	l := lim
	tk := Build(longPlan(), btc, acc, l) // sized at 50 USDT
	require.True(t, tk.OK)
	l.RiskPerMarket = map[string]float64{"BTCUSDT": 20}
	cs := Recheck(tk, btc, acc, l, Tolerance{PriceDrift: 0.003, RiskSlack: 0.1})
	assert.False(t, Passed(cs), "a ticket sized above the market's risk is refused at placing")
}

func TestMinRewardToRisk(t *testing.T) {
	l := lim
	l.MinRewardToRisk = 3 // the long plan pays about 2.8R
	tk := Build(longPlan(), btc, acc, l)
	assert.False(t, tk.OK)
	assert.Equal(t, []string{"reward to risk"}, failed(tk))

	l.MinRewardToRisk = 2.5
	assert.True(t, Build(longPlan(), btc, acc, l).OK)
}

func TestMaxOrdersPerDay(t *testing.T) {
	l := lim
	l.MaxOrdersPerDay = 2
	a := acc
	a.OrdersToday = 2
	tk := Build(longPlan(), btc, a, l)
	assert.Equal(t, []string{"orders today"}, failed(tk))

	a.OrdersToday = 1
	tk = Build(longPlan(), btc, a, l)
	require.True(t, tk.OK, "%v", tk.Checks)

	a.OrdersToday = 2
	assert.False(t, Passed(Recheck(tk, btc, a, l, Tolerance{PriceDrift: 0.003, RiskSlack: 0.1})), "and again at placing")

	a.OrdersToday = 9
	assert.True(t, Build(longPlan(), btc, a, lim).OK, "off when unset")
}

func TestMarkets(t *testing.T) {
	l := lim
	l.Markets = []string{"ETHUSDT", "SOLUSDT"}
	tk := Build(longPlan(), btc, acc, l)
	assert.Equal(t, []string{"market allowed"}, failed(tk))

	l.Markets = []string{"ethusdt", "btcusdt"}
	tk = Build(longPlan(), btc, acc, l)
	require.True(t, tk.OK, "%v", tk.Checks)

	l.Markets = []string{"ETHUSDT"}
	assert.False(t, Passed(Recheck(tk, btc, acc, l, Tolerance{PriceDrift: 0.003, RiskSlack: 0.1})), "a market taken off the list is refused at placing")
}

// The exchange's refusal of the account on a contract (Binance's TradFi-Perps
// agreement, wiki bug #95) fails the ticket in its own words, before the user
// is asked, on a manual order too, and again at placing.
func TestAccountRefused(t *testing.T) {
	why := "this account has not signed Binance's TradFi-Perps agreement"
	m := btc
	m.Refused = why
	tk := Build(longPlan(), m, acc, lim)
	assert.Equal(t, []string{"account"}, failed(tk))
	assert.Equal(t, why, tk.Checks[len(tk.Checks)-1].Detail)

	assert.Equal(t, []string{"account"}, failed(BuildManual(manualLong(), m, acc, lim, true)))

	tk = Build(longPlan(), btc, acc, lim)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.Equal(t, []string{"account"}, failedNames(Recheck(tk, m, acc, lim, Tolerance{PriceDrift: 0.003, RiskSlack: 0.1})))
}

// ── manual orders ────────────────────────────────────────────────────────────

func manualLong() Manual {
	return Manual{Venue: "binance_futures", Symbol: "btcusdt", Side: Long, EntryType: AtMarket, Qty: 0.0105, Stop: 99000.04, Target: 103000.06}
}

func TestBuildManual(t *testing.T) {
	tk := BuildManual(manualLong(), btc, acc, lim, true)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.True(t, tk.Manual)
	assert.Equal(t, "BTCUSDT", tk.Symbol)
	assert.Equal(t, 0.01, tk.Qty, "floored to the step")
	assert.Equal(t, 99000.0, tk.Stop)
	assert.Equal(t, 103000.1, tk.Target)
	assert.Equal(t, 3.0, tk.Leverage, "the limits' leverage when the order names none")
	assert.InDelta(t, 0.01*1050, tk.Risk, 1e-9)
	assert.Equal(t, tk, BuildManual(manualLong(), btc, acc, lim, true), "deterministic")

	// The user's size is not cut to a risk: 0.4 BTC risks 420 USDT, far over
	// RiskPerTrade, and stays as asked.
	o := manualLong()
	o.Qty = 0.04
	tk = BuildManual(o, btc, acc, lim, true)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.Equal(t, 0.04, tk.Qty)
}

func TestBuildManualStops(t *testing.T) {
	o := manualLong()
	o.Stop = 0
	assert.Equal(t, []string{"stop"}, failed(BuildManual(o, btc, acc, lim, true)), "a stop is required by default")

	tk := BuildManual(o, btc, acc, lim, false)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.Zero(t, tk.Stop)
	assert.Zero(t, tk.Risk)

	o = manualLong()
	o.Target = 0
	tk = BuildManual(o, btc, acc, lim, true)
	require.True(t, tk.OK, "a target is optional: %v", tk.Checks)
	assert.Zero(t, tk.RewardRisk)

	// A limit entry always comes with its stop.
	o = manualLong()
	o.EntryType, o.Entry, o.Stop = AtLimit, btc.Mark*0.99, 0
	assert.Equal(t, []string{"stop"}, failed(BuildManual(o, btc, acc, lim, false)))
	o.Stop = o.Entry * 0.98
	tk = BuildManual(o, btc, acc, lim, false)
	require.True(t, tk.OK, "%v", tk.Checks)
}

func TestBuildManualRefuses(t *testing.T) {
	cases := map[string]struct {
		edit func(o *Manual, a *Account, l *Limits)
		want []string
	}{
		"stop above a long":        {func(o *Manual, a *Account, l *Limits) { o.Stop = 101000 }, []string{"stop side"}},
		"target below a long":      {func(o *Manual, a *Account, l *Limits) { o.Target = 99500 }, []string{"target side"}},
		"stop too close":           {func(o *Manual, a *Account, l *Limits) { o.Stop = 100000 }, []string{"stop distance"}},
		"over the position limit":  {func(o *Manual, a *Account, l *Limits) { o.Qty = 0.2; a.Available = 100000 }, []string{"position value"}},
		"under the minimum":        {func(o *Manual, a *Account, l *Limits) { o.Qty = 0.0004 }, []string{"size"}},
		"leverage over the limit":  {func(o *Manual, a *Account, l *Limits) { o.Leverage = 10 }, []string{"leverage"}},
		"no margin":                {func(o *Manual, a *Account, l *Limits) { a.Available = 10 }, []string{"margin"}},
		"position on the contract": {func(o *Manual, a *Account, l *Limits) { a.PositionOnSymbol = true }, []string{"one position per contract"}},
		"daily loss":               {func(o *Manual, a *Account, l *Limits) { a.LossToday = 200 }, []string{"daily loss"}},
		"orders today":             {func(o *Manual, a *Account, l *Limits) { l.MaxOrdersPerDay = 1; a.OrdersToday = 1 }, []string{"orders today"}},
		"not an allowed market":    {func(o *Manual, a *Account, l *Limits) { l.Markets = []string{"ETHUSDT"} }, []string{"market allowed"}},
		"no limits":                {func(o *Manual, a *Account, l *Limits) { *l = Limits{} }, []string{"limits"}},
		"no quantity":              {func(o *Manual, a *Account, l *Limits) { o.Qty = 0 }, []string{"order"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			o, a, l := manualLong(), acc, lim
			c.edit(&o, &a, &l)
			tk := BuildManual(o, btc, a, l, true)
			assert.False(t, tk.OK)
			assert.Equal(t, c.want, failed(tk))
		})
	}
}

func TestBuildManualShortAndLimit(t *testing.T) {
	o := Manual{Venue: "bybit_futures", Symbol: "BTCUSDT", Side: Short, EntryType: AtLimit, Entry: 101000, Qty: 0.01, Stop: 102000, Target: 98000, Leverage: 2}
	tk := BuildManual(o, btc, acc, lim, true)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.Equal(t, 101000.0, tk.Entry)
	assert.Equal(t, 101000.0, tk.Price, "a limit is valued at its own price")
	assert.Greater(t, tk.Liquidation, tk.Stop)

	o.Entry = 99000 // a sell limit below the price would fill at once
	assert.Equal(t, []string{"limit side"}, failed(BuildManual(o, btc, acc, lim, true)))
}
