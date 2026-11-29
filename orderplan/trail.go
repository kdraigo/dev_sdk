package orderplan

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Trailing (Milestone 3b, wiki roadmap/order_manager_stop_management.md): the
// order manager moves the real stop after each closed bar of a timeframe, only
// ever tighter, from when the trail starts (the fill, a target filling, or the
// price reaching a level or +kR). For a long the stop goes to the best high
// since the start minus a distance, a percent or k × ATR, or under the lowest
// low of the last N bars; a short mirrors it. The trail is part of the ticket
// and its hash: the user confirms it with the order.

// When a trail starts.
const (
	// TrailNow starts at the fill.
	TrailNow = "now"
	// TrailAfterTarget starts once target StartTarget fills.
	TrailAfterTarget = "target"
	// TrailAtPrice starts once the mark reaches StartPrice, or +StartR × the
	// risk from the fill.
	TrailAtPrice = "price"
)

// How far behind the price a trail keeps the stop.
const (
	ByDistance = "distance"
	ByPercent  = "percent"
	ByATR      = "atr"
	ByBars     = "bars"
)

// The trail's bounds.
const (
	minTrailPercent = 0.1
	maxTrailPercent = 20
	minATRPeriod    = 5
	maxATRPeriod    = 50
	// DefaultATRPeriod is the ATR period when none is given.
	DefaultATRPeriod = 14
	minATRMult       = 0.5
	maxATRMult       = 10
	maxTrailBars     = 50
)

// Trail moves the stop after each closed bar of Timeframe once it started.
type Trail struct {
	Start       string  `json:"start"`
	StartTarget int     `json:"start_target,omitempty"`
	StartPrice  float64 `json:"start_price,omitempty"`
	StartR      float64 `json:"start_r,omitempty"`
	Timeframe   string  `json:"timeframe"`
	By          string  `json:"by"`
	Distance    float64 `json:"distance,omitempty"`
	Percent     float64 `json:"percent,omitempty"`
	ATRPeriod   int     `json:"atr_period,omitempty"`
	ATRMult     float64 `json:"atr_mult,omitempty"`
	Bars        int     `json:"bars,omitempty"`
}

// Text is the trail in words for a side: "trail after target 1 on 15m bars:
// 2 × ATR(14) under the high".
func (tr Trail) Text(side Side) string {
	return "trail " + tr.StartText() + " on " + tr.Timeframe + " bars: " + tr.ByText(side)
}

// StartText is when the trail starts, in words.
func (tr Trail) StartText() string {
	switch tr.Start {
	case TrailNow:
		return "from the fill"
	case TrailAfterTarget:
		return fmt.Sprintf("after target %d", tr.StartTarget)
	case TrailAtPrice:
		if tr.StartR > 0 {
			return "from +" + num(tr.StartR) + "R"
		}
		return "from " + num(tr.StartPrice)
	}
	return tr.Start
}

// ByText is where the trail keeps the stop, in words.
func (tr Trail) ByText(side Side) string {
	under, best, worst := "under", "high", "low"
	if side == Short {
		under, best, worst = "over", "low", "high"
	}
	switch tr.By {
	case ByDistance:
		return num(tr.Distance) + " " + under + " the " + best
	case ByPercent:
		return num(tr.Percent) + "% " + under + " the " + best
	case ByATR:
		return fmt.Sprintf("%s × ATR(%d) %s the %s", num(tr.ATRMult), tr.ATRPeriod, under, best)
	case ByBars:
		if tr.Bars == 1 {
			return under + " the last bar's " + worst
		}
		return fmt.Sprintf("%s the %s of the last %d bars", under, worst, tr.Bars)
	}
	return tr.By
}

// StartLevel is the price a trail TrailAtPrice waits for: its StartPrice, or
// +StartR × the risk (entry to stop) from entry. 0 for the other starts.
func (tr Trail) StartLevel(side Side, entry, stop, tick float64) float64 {
	if tr.Start != TrailAtPrice {
		return 0
	}
	return TriggerLevel(StopRule{On: OnPriceReach, Price: tr.StartPrice, R: tr.StartR}, side, entry, stop, tick)
}

// History is how many closed bars before the newest the trail reads to place
// the stop: the ATR's (enough for Wilder's smoothing to settle), the last N
// bars', or none.
func (tr Trail) History() int {
	switch tr.By {
	case ByATR:
		return 5*tr.ATRPeriod + 1
	case ByBars:
		return tr.Bars
	}
	return 0
}

// Bar is one closed bar's range, oldest first in the slices the trail reads.
type Bar struct{ High, Low, Close float64 }

// Level is where the trail puts the stop of a side position after the bars
// (closed, oldest first), with best the best price since it started (the
// highest for a long, the lowest for a short). 0 when it cannot be told yet
// (too few bars).
func (tr Trail) Level(side Side, best float64, bars []Bar, tick float64) float64 {
	long := side == Long
	way := 1.0 // the stop is under the price for a long
	if !long {
		way = -1
	}
	lvl := 0.0
	switch tr.By {
	case ByDistance:
		lvl = best - way*tr.Distance
	case ByPercent:
		lvl = best * (1 - way*tr.Percent/100)
	case ByATR:
		a := WilderATR(bars, tr.ATRPeriod)
		if a <= 0 {
			return 0
		}
		lvl = best - way*tr.ATRMult*a
	case ByBars:
		if tr.Bars < 1 || len(bars) < tr.Bars {
			return 0
		}
		last := bars[len(bars)-tr.Bars:]
		lvl = last[0].Low
		if !long {
			lvl = last[0].High
		}
		for _, b := range last[1:] {
			if long {
				lvl = math.Min(lvl, b.Low)
			} else {
				lvl = math.Max(lvl, b.High)
			}
		}
		lvl -= way * tick
	default:
		return 0
	}
	if long {
		lvl = floorTo(lvl, tick)
	} else {
		lvl = ceilTo(lvl, tick)
	}
	if lvl <= 0 {
		return 0
	}
	return lvl
}

// WilderATR is the newest ATR(n) of the bars (oldest first), as TA-Lib gives
// it: the true ranges from the second bar, their mean over the first n, then
// Wilder's smoothing. 0 with fewer than n+1 bars.
func WilderATR(bars []Bar, n int) float64 {
	if n < 1 || len(bars) < n+1 {
		return 0
	}
	tr := func(i int) float64 {
		b, prev := bars[i], bars[i-1].Close
		return math.Max(b.High-b.Low, math.Max(math.Abs(b.High-prev), math.Abs(b.Low-prev)))
	}
	atr := 0.0
	for i := 1; i <= n; i++ {
		atr += tr(i)
	}
	atr /= float64(n)
	for i := n + 1; i < len(bars); i++ {
		atr = (atr*float64(n-1) + tr(i)) / float64(n)
	}
	return atr
}

// checkTrail checks the trail and sets t.Trail (prices on the contract's
// grid, the fields its kind does not use cleared). It runs once the entry, the
// stop and the targets are known.
func checkTrail(c *checks, t *Ticket, in *Trail, m Market, l Limits) {
	if in == nil {
		return
	}
	tr := *in
	if !c.add("trail", t.Stop > 0, "a trail moves the stop: the order comes with one") {
		return
	}
	long := t.Side == Long
	beyond := func(a, b float64) bool {
		if long {
			return a > b
		}
		return a < b
	}
	way := "above"
	if !long {
		way = "below"
	}
	ok := true
	tr.Timeframe = strings.ToLower(tr.Timeframe)
	if _, tfOK := TimeframeOf(tr.Timeframe); !c.add("trail", tfOK, "a trail steps on 5m, 15m, 30m, 1h, 2h, 4h or 1d bars") {
		ok = false
	}
	switch tr.Start {
	case TrailNow:
		tr.StartTarget, tr.StartPrice, tr.StartR = 0, 0, 0
	case TrailAfterTarget:
		tr.StartPrice, tr.StartR = 0, 0
		n := 0
		if len(t.Targets) >= 2 {
			n = len(t.Targets)
		}
		ok = c.add("trail", n >= 2 && tr.StartTarget >= 1 && tr.StartTarget < n,
			fmt.Sprintf("a trail after target %d: one of the targets before the last (the last closes the position); this order has %d", tr.StartTarget, n)) && ok
	case TrailAtPrice:
		tr.StartTarget = 0
		if tr.StartR > 0 {
			tr.StartPrice = 0
			ok = c.add("trail", tr.StartR <= maxRuleR, fmt.Sprintf("a trail from +%sR: at most +%dR", num(tr.StartR), maxRuleR)) && ok
		} else {
			tr.StartPrice = nearest(tr.StartPrice, m.TickSize)
			ok = c.add("trail", tr.StartPrice > 0 && beyond(tr.StartPrice, t.Price), fmt.Sprintf("a trail from a price: one %s the entry %s", way, px(t.Price, m))) && ok
			if t.EntryType == AtMarket && tr.StartPrice > 0 {
				ok = c.add("trail", beyond(tr.StartPrice, m.Mark), fmt.Sprintf("a trail from %s: the price now, %s, is past it already (start it now instead)", px(tr.StartPrice, m), px(m.Mark, m))) && ok
			}
		}
	default:
		c.add("trail", false, "a trail starts now, after a target, or at a price")
		return
	}
	gap := l.MinStopGap
	switch tr.By {
	case ByDistance:
		tr.Percent, tr.ATRPeriod, tr.ATRMult, tr.Bars = 0, 0, 0, 0
		tr.Distance = nearest(tr.Distance, m.TickSize)
		ok = c.add("trail", tr.Distance > 0 && t.Price > 0 && tr.Distance/t.Price >= gap,
			fmt.Sprintf("a trail by %s: at least %.2f%% of the entry (%s)", px(tr.Distance, m), 100*gap, px(gap*t.Price, m))) && ok
	case ByPercent:
		tr.Distance, tr.ATRPeriod, tr.ATRMult, tr.Bars = 0, 0, 0, 0
		ok = c.add("trail", tr.Percent >= minTrailPercent && tr.Percent <= maxTrailPercent && tr.Percent/100 >= gap,
			fmt.Sprintf("a trail by %s%%: between %s%% and %d%%, and at least %.2f%%", num(tr.Percent), num(minTrailPercent), maxTrailPercent, 100*gap)) && ok
	case ByATR:
		tr.Distance, tr.Percent, tr.Bars = 0, 0, 0
		if tr.ATRPeriod == 0 {
			tr.ATRPeriod = DefaultATRPeriod
		}
		ok = c.add("trail", tr.ATRPeriod >= minATRPeriod && tr.ATRPeriod <= maxATRPeriod && tr.ATRMult >= minATRMult && tr.ATRMult <= maxATRMult,
			fmt.Sprintf("a trail by %s × ATR(%d): the period %d to %d, the multiple %s to %d", num(tr.ATRMult), tr.ATRPeriod, minATRPeriod, maxATRPeriod, num(minATRMult), maxATRMult)) && ok
	case ByBars:
		tr.Distance, tr.Percent, tr.ATRPeriod, tr.ATRMult = 0, 0, 0, 0
		ok = c.add("trail", tr.Bars >= 1 && tr.Bars <= maxTrailBars, fmt.Sprintf("a trail by the last %d bars: 1 to %d bars", tr.Bars, maxTrailBars)) && ok
	default:
		c.add("trail", false, "a trail by a distance, a percent, an ATR multiple or the last bars")
		return
	}
	if ok {
		t.Trail = &tr
	}
}

// trailHash is what a trail adds to a ticket's hash ("" for none, so a ticket
// without one keeps the hash it always had).
func trailHash(t Ticket) string {
	if t.Trail == nil {
		return ""
	}
	tr := t.Trail
	return "|trail:" + strings.Join([]string{
		tr.Start, strconv.Itoa(tr.StartTarget), fmtStep(tr.StartPrice, t.TickSize), num(tr.StartR), tr.Timeframe,
		tr.By, fmtStep(tr.Distance, t.TickSize), num(tr.Percent), strconv.Itoa(tr.ATRPeriod), num(tr.ATRMult), strconv.Itoa(tr.Bars),
	}, ":")
}

// trailShape checks a ticket's trail without the market.
func trailShape(c *checks, t Ticket) {
	if t.Trail == nil {
		return
	}
	tr := *t.Trail
	n := len(t.Targets)
	if n < 2 {
		n = 0
	}
	_, ok := TimeframeOf(tr.Timeframe)
	ok = ok && t.Stop > 0
	switch tr.Start {
	case TrailNow:
	case TrailAfterTarget:
		ok = ok && tr.StartTarget >= 1 && tr.StartTarget < n
	case TrailAtPrice:
		ok = ok && ((tr.StartR > 0 && tr.StartR <= maxRuleR && tr.StartPrice == 0) || (tr.StartR == 0 && tr.StartPrice > 0))
	default:
		ok = false
	}
	switch tr.By {
	case ByDistance:
		ok = ok && tr.Distance > 0
	case ByPercent:
		ok = ok && tr.Percent >= minTrailPercent && tr.Percent <= maxTrailPercent
	case ByATR:
		ok = ok && tr.ATRPeriod >= minATRPeriod && tr.ATRPeriod <= maxATRPeriod && tr.ATRMult >= minATRMult && tr.ATRMult <= maxATRMult
	case ByBars:
		ok = ok && tr.Bars >= 1 && tr.Bars <= maxTrailBars
	default:
		ok = false
	}
	c.add("trail", ok, "a trail starts now, after a target before the last or at a price, steps on a 5m to 1d timeframe, and keeps a distance, a percent, an ATR multiple or the last bars")
}
