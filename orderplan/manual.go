package orderplan

import (
	"fmt"
	"math"
	"strings"
)

// Manual is an order the user placed by hand, for example from the Chart
// page's order ticket on an order manager. The user chose the quantity, so no
// risk sizes it: the checks keep only what protects the account (the market,
// the size and the position limit, the leverage, the margin, the stop, the
// open positions, today's loss and today's orders).
type Manual struct {
	Venue     string
	Symbol    string
	Side      Side
	EntryType EntryType
	Entry     float64 // the limit price; 0 at market
	Qty       float64
	Stop      float64 // 0 = no stop: refused when a stop is required
	Target    float64 // 0 = no target
	Leverage  float64 // 0 = Limits.Leverage
	// Targets, when two or more, replace Target: each takes its part of the
	// position. StopToEntry moves the stop to the entry after the first.
	Targets     []TargetLeg
	StopToEntry bool
	// Conditions are rules the order manager checks on closed bars.
	Conditions []Condition
	// StopRules move the stop on events (a target, a price, a bar's close).
	StopRules []StopRule
	// Trail moves the stop after each closed bar once it started.
	Trail *Trail
}

// BuildManual checks an order placed by hand and gives its ticket, marked
// Manual. requireStop refuses an order without a stop; the order manager's
// owner sets it, and it is on unless they turn it off. Limits.RiskPerTrade
// and MinRewardToRisk are not applied: they size and judge the AI's plans,
// while here the user chose the size.
func BuildManual(o Manual, m Market, a Account, l Limits, requireStop bool) Ticket {
	lev := o.Leverage
	if lev <= 0 {
		lev = l.Leverage
	}
	t := Ticket{
		Venue: o.Venue, Symbol: strings.ToUpper(o.Symbol), Side: o.Side, EntryType: o.EntryType,
		Leverage: lev, Mark: m.Mark, TickSize: m.TickSize, StepSize: m.StepSize, Manual: true,
	}
	c := &checks{}

	if !c.add("limits", l.MaxNotional > 0 && l.MaxLeverage > 0 && l.MaxOpenPositions > 0 && l.MaxDailyLoss > 0,
		"max position value, max leverage, max open positions and max daily loss are set") {
		return t.finish(c)
	}
	if !c.add("entry type", o.EntryType == AtMarket || o.EntryType == AtLimit, "the order is at market or a limit") {
		return t.finish(c)
	}
	if o.EntryType == AtLimit && !c.add("limits", l.MaxLimitGap > 0, "the max distance of a limit from the price now is set") {
		return t.finish(c)
	}
	if !c.add("order", (o.Side == Long || o.Side == Short) && o.Qty > 0 && o.Venue != "" && o.Symbol != "" && (o.EntryType == AtMarket || o.Entry > 0),
		fmt.Sprintf("a %s order on %s %s with a quantity above 0", o.Side, o.Venue, o.Symbol)) {
		return t.finish(c)
	}
	if !c.add("market", m.Mark > 0 && m.TickSize > 0 && m.StepSize > 0, "the contract's price, tick size and quantity step are known") {
		return t.finish(c)
	}
	if !marketAllowed(c, t.Symbol, l) {
		return t.finish(c)
	}
	if !accountAllowed(c, m) {
		return t.finish(c)
	}

	long := o.Side == Long
	if o.EntryType == AtLimit {
		t.Entry = nearest(o.Entry, m.TickSize)
		t.Price = t.Entry
		gap := math.Abs(t.Entry-m.Mark) / m.Mark
		if long {
			c.add("limit side", t.Entry <= m.Mark, fmt.Sprintf("a buy limit at %s rests at or below the price now, %s", px(t.Entry, m), px(m.Mark, m)))
		} else {
			c.add("limit side", t.Entry >= m.Mark, fmt.Sprintf("a sell limit at %s rests at or above the price now, %s", px(t.Entry, m), px(m.Mark, m)))
		}
		near := gap <= l.MaxLimitGap
		c.add("entry", near, fmt.Sprintf("the limit %s is %.2f%% from the price now (at most %.2f%%)", px(t.Entry, m), 100*gap, 100*l.MaxLimitGap)+
			passes(near, "limit", withinGap(t.Entry, m.Mark, l.MaxLimitGap, m.TickSize), m))
	} else {
		t.Price = m.Mark
	}

	// The stop and the target, when given, on the right side of the entry,
	// and (at market) of the price now.
	if o.Stop > 0 {
		t.Stop = nearest(o.Stop, m.TickSize)
	}
	if o.Target > 0 {
		t.Target = nearest(o.Target, m.TickSize)
	}
	if len(o.Targets) > 0 && !checkTargets(c, &t, o.Targets, o.StopToEntry, m) {
		return t.finish(c)
	}
	if requireStop {
		c.add("stop", t.Stop > 0, "a stop comes with every order (your order manager requires one)")
	} else if o.EntryType == AtLimit {
		c.add("stop", t.Stop > 0, "a limit entry comes with its stop, on the exchange before the fill")
	}
	if t.Stop > 0 {
		if long {
			c.add("stop side", t.Stop < t.Price && t.Stop < m.Mark, fmt.Sprintf("the stop %s is below the entry %s and the price now", px(t.Stop, m), px(t.Price, m)))
		} else {
			c.add("stop side", t.Stop > t.Price && t.Stop > m.Mark, fmt.Sprintf("the stop %s is above the entry %s and the price now", px(t.Stop, m), px(t.Price, m)))
		}
		stopGap := math.Abs(t.Price-t.Stop) / t.Price
		stopOK := stopGap >= l.MinStopGap
		c.add("stop distance", stopOK, fmt.Sprintf("the stop is %.2f%% from the entry (at least %.2f%%)", 100*stopGap, 100*l.MinStopGap)+
			passes(stopOK, "stop", beyondGap(long, t.Price, l.MinStopGap, m.TickSize), m))
	}
	if t.Target > 0 {
		if long {
			c.add("target side", t.Target > t.Price && t.Target > m.Mark, fmt.Sprintf("the target %s is above the entry %s and the price now", px(t.Target, m), px(t.Price, m)))
		} else {
			c.add("target side", t.Target < t.Price && t.Target < m.Mark, fmt.Sprintf("the target %s is below the entry %s and the price now", px(t.Target, m), px(t.Price, m)))
		}
	}
	targetSides(c, &t, m)
	if _, armed := armOf(o.Conditions); armed {
		c.add("conditions", false, "an entry is armed on a bar's close only through your AI's proposal for now, not from the order ticket")
	}
	checkConditions(c, &t, o.Conditions, m)
	checkStopRules(c, &t, o.StopRules, m)
	checkTrail(c, &t, o.Trail, m, l)
	if !c.ok() {
		return t.finish(c)
	}

	// Size: the user's quantity, floored to the step, inside the contract's
	// minimums and the position limit. Nothing is cut silently: an order over
	// the limit is refused, so the user sees what they asked for or nothing.
	t.Qty = floorTo(o.Qty, m.StepSize)
	t.Notional = t.Qty * t.Price
	if t.Stop > 0 {
		t.Risk = t.Qty * math.Abs(t.Price-t.Stop)
	}
	if t.Target > 0 {
		t.Reward = t.Qty * math.Abs(t.Target-t.Price)
	}
	sizeTargets(c, &t, m)
	if t.Risk > 0 && t.Reward > 0 {
		t.RewardRisk = t.Reward / t.Risk
	}
	detail := fmt.Sprintf("%s %s, worth %.2f USDT", fmtStep(t.Qty, m.StepSize), t.Symbol, t.Notional)
	if t.Stop > 0 {
		detail += fmt.Sprintf(": %.2f USDT lost if the stop fills", t.Risk)
	}
	c.add("size", t.Qty > 0 && t.Qty >= m.MinQty && (m.MinNotional <= 0 || t.Notional >= m.MinNotional), detail+minimums(m))
	c.add("position value", t.Notional <= l.MaxNotional, fmt.Sprintf("worth %.2f USDT, at most %.2f", t.Notional, l.MaxNotional))

	levOK := lev >= 1 && lev <= l.MaxLeverage && (m.MaxLeverage <= 0 || lev <= m.MaxLeverage)
	c.add("leverage", levOK, fmt.Sprintf("%vx (your limit %vx%s)", lev, l.MaxLeverage, maxLev(m)))
	if lev >= 1 {
		t.Margin = t.Notional / lev
	}
	c.add("margin", lev >= 1 && t.Margin <= a.Available, fmt.Sprintf("%.2f USDT of margin, %.2f USDT free", t.Margin, a.Available))
	if lev >= 1 {
		mmr := m.MaintenanceMargin
		if mmr <= 0 {
			mmr = DefaultMaintenanceMargin
		}
		if long {
			t.Liquidation = t.Price * (1 - 1/lev + mmr)
		} else {
			t.Liquidation = t.Price * (1 + 1/lev - mmr)
		}
		if t.Stop > 0 {
			before := (long && t.Liquidation < t.Stop) || (!long && t.Liquidation > t.Stop)
			c.add("liquidation", before, fmt.Sprintf("the stop %s comes before the estimated liquidation at %s", px(t.Stop, m), px(t.Liquidation, m)))
		}
	}

	c.add("one position per contract", !a.PositionOnSymbol, "no position is open on "+t.Symbol+" yet")
	c.add("open positions", a.OpenPositions < l.MaxOpenPositions, fmt.Sprintf("%d open, at most %d", a.OpenPositions, l.MaxOpenPositions))
	c.add("daily loss", a.LossToday < l.MaxDailyLoss, fmt.Sprintf("%.2f USDT lost today, new positions stop at %.2f", a.LossToday, l.MaxDailyLoss))
	ordersToday(c, a, l)
	return t.finish(c)
}
