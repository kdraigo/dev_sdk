package orderplan

import (
	"math"
	"testing"

	"github.com/kdraigo/dev_sdk/indicators"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The ladder (entry at the mark 100050, stop 99000, targets 101000 / 102000 /
// 103000) trailing after target 1 by 2 × ATR(14) on 15m bars.
func trailedLadder() Manual {
	o := ladder()
	o.StopToEntry = false
	o.Trail = &Trail{Start: TrailAfterTarget, StartTarget: 1, Timeframe: "15M", By: ByATR, ATRMult: 2, Distance: 50, Bars: 3}
	return o
}

func TestBuildManual_Trail(t *testing.T) {
	tk := BuildManual(trailedLadder(), btc, acc, lim, true)
	require.True(t, tk.OK, "%v", tk.Checks)
	require.NotNil(t, tk.Trail)
	assert.Equal(t, Trail{Start: TrailAfterTarget, StartTarget: 1, Timeframe: "15m", By: ByATR, ATRPeriod: 14, ATRMult: 2}, *tk.Trail,
		"the timeframe written one way, the period 14 by default, the fields of other kinds cleared")
	assert.Equal(t, "trail after target 1 on 15m bars: 2 × ATR(14) under the high", tk.Trail.Text(Long))
	assert.Empty(t, failedNames(VerifyShape(tk)))

	// The trail is in the hash; an order without one keeps its old hash.
	plain := trailedLadder()
	plain.Trail = nil
	plainTk := BuildManual(plain, btc, acc, lim, true)
	assert.NotEqual(t, plainTk.Hash, tk.Hash)
	assert.Equal(t, "", trailHash(plainTk))
	other := trailedLadder()
	other.Trail.ATRMult = 3
	assert.NotEqual(t, BuildManual(other, btc, acc, lim, true).Hash, tk.Hash)

	tampered := tk
	tr := *tk.Trail
	tr.ATRMult = 1
	tampered.Trail = &tr
	assert.Contains(t, failedNames(VerifyShape(tampered)), "unchanged")
}

func TestTrailWords(t *testing.T) {
	cases := []struct {
		tr   Trail
		side Side
		want string
	}{
		{Trail{Start: TrailNow, Timeframe: "5m", By: ByBars, Bars: 2}, Long, "trail from the fill on 5m bars: under the low of the last 2 bars"},
		{Trail{Start: TrailNow, Timeframe: "5m", By: ByBars, Bars: 1}, Short, "trail from the fill on 5m bars: over the last bar's high"},
		{Trail{Start: TrailAtPrice, StartR: 1, Timeframe: "1h", By: ByPercent, Percent: 1.5}, Long, "trail from +1R on 1h bars: 1.5% under the high"},
		{Trail{Start: TrailAtPrice, StartPrice: 0.93, Timeframe: "4h", By: ByDistance, Distance: 0.005}, Short, "trail from 0.93 on 4h bars: 0.005 over the low"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, c.tr.Text(c.side))
	}
}

func TestBuildManual_TrailRefused(t *testing.T) {
	cases := map[string]func(tr *Trail, o *Manual){
		"after the last target":         func(tr *Trail, _ *Manual) { tr.StartTarget = 3 },
		"after a target, with one":      func(_ *Trail, o *Manual) { o.Targets, o.Target = nil, 103000 },
		"a start price under the entry": func(tr *Trail, _ *Manual) { tr.Start, tr.StartTarget, tr.StartPrice = TrailAtPrice, 0, 99900 },
		"a start price the market is past": func(tr *Trail, _ *Manual) {
			tr.Start, tr.StartTarget, tr.StartPrice = TrailAtPrice, 0, 100040
		},
		"+R too far":              func(tr *Trail, _ *Manual) { tr.Start, tr.StartTarget, tr.StartR = TrailAtPrice, 0, 25 },
		"an unknown start":        func(tr *Trail, _ *Manual) { tr.Start = "bar" },
		"a timeframe not offered": func(tr *Trail, _ *Manual) { tr.Timeframe = "3m" },
		"a distance under the gap": func(tr *Trail, _ *Manual) {
			tr.By, tr.Distance = ByDistance, 90 // the gap is 0.1% of 100050
		},
		"a percent too small":     func(tr *Trail, _ *Manual) { tr.By, tr.Percent = ByPercent, 0.05 },
		"a percent too big":       func(tr *Trail, _ *Manual) { tr.By, tr.Percent = ByPercent, 25 },
		"an ATR period too short": func(tr *Trail, _ *Manual) { tr.ATRPeriod = 3 },
		"an ATR multiple too big": func(tr *Trail, _ *Manual) { tr.ATRMult = 12 },
		"no bars":                 func(tr *Trail, _ *Manual) { tr.By, tr.Bars = ByBars, 0 },
		"too many bars":           func(tr *Trail, _ *Manual) { tr.By, tr.Bars = ByBars, 51 },
		"an unknown kind":         func(tr *Trail, _ *Manual) { tr.By = "sar" },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			o := trailedLadder()
			edit(o.Trail, &o)
			tk := BuildManual(o, btc, acc, lim, true)
			assert.False(t, tk.OK)
			assert.Contains(t, failed(tk), "trail")
		})
	}

	// A trail moves a stop: an order without one takes none.
	o := manualLong()
	o.Stop = 0
	o.Trail = &Trail{Start: TrailNow, Timeframe: "5m", By: ByBars, Bars: 2}
	tk := BuildManual(o, btc, acc, lim, false)
	assert.False(t, tk.OK)
	assert.Contains(t, failed(tk), "trail")
}

func TestBuild_TrailOnAShort(t *testing.T) {
	p := Plan{Venue: "binance_futures", Symbol: "BTCUSDT", Side: Short, EntryType: AtMarket, Entry: 100100, Stop: 101000, Target: 97000,
		Trail: &Trail{Start: TrailAtPrice, StartPrice: 99500.04, Timeframe: "1h", By: ByPercent, Percent: 1}}
	tk := Build(p, btc, acc, lim)
	require.True(t, tk.OK, "%v", tk.Checks)
	assert.Equal(t, 99500.0, tk.Trail.StartPrice, "on the grid")
	assert.Equal(t, 99500.0, tk.Trail.StartLevel(Short, 100050, 101000, 0.1))
	assert.Empty(t, failedNames(VerifyShape(tk)))
	p.Trail.StartPrice = 100500
	assert.Contains(t, failed(Build(p, btc, acc, lim)), "trail", "a short's trail starts below the entry")
}

func TestTrailLevels(t *testing.T) {
	bars := []Bar{{High: 101, Low: 99, Close: 100}, {High: 103, Low: 100, Close: 102}, {High: 104, Low: 101.5, Close: 103}}
	long := func(tr Trail, best float64) float64 { return tr.Level(Long, best, bars, 0.1) }
	short := func(tr Trail, best float64) float64 { return tr.Level(Short, best, bars, 0.1) }

	assert.Equal(t, 102.5, long(Trail{By: ByDistance, Distance: 1.5}, 104))
	assert.Equal(t, 96.5, short(Trail{By: ByDistance, Distance: 1.5}, 95))
	assert.Equal(t, 101.9, long(Trail{By: ByPercent, Percent: 2}, 104), "104 × 0.98 = 101.92, down to the tick")
	assert.Equal(t, 96.9, short(Trail{By: ByPercent, Percent: 2}, 95), "95 × 1.02, on the tick")
	assert.Equal(t, 99.9, long(Trail{By: ByBars, Bars: 2}, 104), "the lowest low of the last 2 (100) less a tick")
	assert.Equal(t, 101.4, long(Trail{By: ByBars, Bars: 1}, 104))
	assert.Equal(t, 104.1, short(Trail{By: ByBars, Bars: 2}, 95), "the highest high of the last 2 (104) plus a tick")
	assert.Equal(t, 0.0, long(Trail{By: ByBars, Bars: 4}, 104), "too few bars")
	assert.Equal(t, 0.0, long(Trail{By: ByATR, ATRPeriod: 3, ATRMult: 2}, 104), "an ATR(3) needs 4 bars")

	// True ranges 3 and 2.5 (from the second bar): ATR(2) = 2.75; 104 − 2 × 2.75.
	assert.Equal(t, 98.5, long(Trail{By: ByATR, ATRPeriod: 2, ATRMult: 2}, 104))
}

// WilderATR gives what TA-Lib gives.
func TestWilderATR(t *testing.T) {
	var bars []Bar
	var hs, ls, cs []float64
	for i := 0; i < 120; i++ {
		c := 100 + 5*math.Sin(float64(i)/7) + float64(i%5)
		b := Bar{High: c + 1 + float64(i%3), Low: c - 1 - float64(i%4)*0.5, Close: c}
		bars = append(bars, b)
		hs, ls, cs = append(hs, b.High), append(ls, b.Low), append(cs, b.Close)
	}
	for _, n := range []int{5, 14, 21} {
		want := indicators.ATR(hs, ls, cs, n)
		assert.InDelta(t, want[len(want)-1], WilderATR(bars, n), 1e-9, "ATR(%d)", n)
	}
	assert.Equal(t, 0.0, WilderATR(bars[:14], 14))
}
