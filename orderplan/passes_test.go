package orderplan

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The nearest price that passes is on the grid, passes, and one tick farther
// does not (F4).
func TestWithinAndBeyondGap(t *testing.T) {
	for _, c := range []struct{ v, ref, gap, tick, want float64 }{
		{94.20, 96.14, 0.02, 0.01, 94.22}, // the phone's AAVE limit under its arm level
		{98.30, 96.14, 0.02, 0.01, 98.06},
		{97.00, 100, 0.02, 0.01, 98.00}, // exactly at the gap passes
		{0.1100, 0.1185, 0.05, 0.00001, 0.11258},
	} {
		got := withinGap(c.v, c.ref, c.gap, c.tick)
		assert.InDelta(t, c.want, got, 1e-9, "%v", c)
		assert.LessOrEqual(t, math.Abs(got-c.ref)/c.ref, c.gap, "%v passes", c)
		farther := got - c.tick
		if c.v > c.ref {
			farther = got + c.tick
		}
		assert.Greater(t, math.Abs(farther-c.ref)/c.ref, c.gap, "%v: a tick farther fails", c)
	}
	for _, c := range []struct {
		below          bool
		ref, gap, tick float64
		want           float64
	}{
		// Exactly 0.3% (99.70, 100.30) misses by a float in the check's own
		// arithmetic, which decides: the next tick out.
		{true, 100, 0.003, 0.01, 99.69},
		{false, 100, 0.003, 0.01, 100.31},
		{true, 94.25, 0.003, 0.01, 93.96},
		{false, 2.31, 0.003, 0.001, 2.317},
	} {
		got := beyondGap(c.below, c.ref, c.gap, c.tick)
		assert.InDelta(t, c.want, got, 1e-9, "%v", c)
		assert.GreaterOrEqual(t, math.Abs(got-c.ref)/c.ref, c.gap, "%v passes", c)
		nearer := got + c.tick
		if !c.below {
			nearer = got - c.tick
		}
		assert.Less(t, math.Abs(nearer-c.ref)/c.ref, c.gap, "%v: a tick nearer fails", c)
	}
}

// tail is a check's detail from its "; the nearest" on.
func tail(detail string) string {
	if i := strings.Index(detail, "; the nearest"); i >= 0 {
		return detail[i:]
	}
	return detail
}

func detailOf(cs []Check, name string) string {
	for _, c := range cs {
		if c.Name == name && !c.OK {
			return c.Detail
		}
	}
	return ""
}

// A refused entry, limit or stop names the nearest price that passes; a
// passed one adds nothing.
func TestBuild_NamesTheNearestPassingPrice(t *testing.T) {
	aave := Market{TickSize: 0.01, StepSize: 0.1, MinQty: 0.1, MinNotional: 5, MaxLeverage: 20, MaintenanceMargin: 0.01, Mark: 95.10, Now: condNow}
	l := lim
	l.MaxLimitGap, l.MinStopGap = 0.02, 0.003
	armed := Plan{Venue: "binance_futures", Symbol: "AAVEUSDT", Side: Long, EntryType: AtLimit, Entry: 94.20, Stop: 92.3, Target: 99.15,
		Conditions: []Condition{{Kind: CloseAbove, Timeframe: "4h", Price: 96.14, Applies: OnArm}}}
	tk := Build(armed, aave, acc, l)
	assert.Equal(t, "the limit 94.20 is 2.02% from the level 96.14 that arms it (at most 2.00%); the nearest limit that passes: 94.22", detailOf(tk.Checks, "entry"))
	armed.Entry = 94.25
	tk = Build(armed, aave, acc, l)
	require.True(t, tk.OK, "%v", tk.Checks)
	for _, c := range tk.Checks {
		assert.NotContains(t, c.Detail, "nearest", "passed: nothing added")
	}

	plain := Plan{Venue: "binance_futures", Symbol: "AAVEUSDT", Side: Long, EntryType: AtLimit, Entry: 90.00, Stop: 88, Target: 99}
	assert.Equal(t, "; the nearest limit that passes: 93.20", tail(detailOf(Build(plain, aave, acc, l).Checks, "entry")))

	near := Plan{Venue: "binance_futures", Symbol: "AAVEUSDT", Side: Short, EntryType: AtLimit, Entry: 95.50, Stop: 95.60, Target: 92}
	assert.Equal(t, "; the nearest stop that passes: 95.79", tail(detailOf(Build(near, aave, acc, l).Checks, "stop distance")))

	market := Plan{Venue: "binance_futures", Symbol: "AAVEUSDT", Side: Long, EntryType: AtMarket, Entry: 94.00, Stop: 92, Target: 99}
	assert.Equal(t, "; the nearest entry that passes: 94.63", tail(detailOf(Build(market, aave, acc, l).Checks, "entry")))

	manual := BuildManual(Manual{Venue: "binance_futures", Symbol: "AAVEUSDT", Side: Long, EntryType: AtLimit, Entry: 95.00, Qty: 1, Stop: 94.90, Target: 99}, aave, acc, l, true)
	assert.Equal(t, "; the nearest stop that passes: 94.71", tail(detailOf(manual.Checks, "stop distance")), "%v", manual.Checks)
}

// Moving a stop or a target too near the price names where it would pass.
func TestActions_NameTheNearestPassingPrice(t *testing.T) {
	h := Held{Side: Long, Qty: 0.01, Entry: 64000, Stop: 63000, Liquidation: 43000}
	a := BuildMoveStop("bybit_futures", "BTCUSDT", h, 64950, actMarket, actLimits)
	want := beyondGap(true, actMarket.Mark, actLimits.MinStopGap, actMarket.TickSize)
	assert.True(t, strings.HasSuffix(detailOf(a.Checks, "gap"), "; the nearest stop that passes: "+px(want, actMarket)), detailOf(a.Checks, "gap"))
	s := Held{Side: Short, Qty: 0.01, Entry: 66000, Stop: 67000}
	tg := BuildMoveTarget("bybit_futures", "BTCUSDT", s, actMarket.Mark-1, actMarket, actLimits)
	want = beyondGap(true, actMarket.Mark, actLimits.MinStopGap, actMarket.TickSize)
	assert.True(t, strings.HasSuffix(detailOf(tg.Checks, "gap"), "; the nearest target that passes: "+px(want, actMarket)), detailOf(tg.Checks, "gap"))
}
