package ordermanager

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// Stop rules (Milestone 3a, wiki roadmap/order_manager_stop_management.md):
// "when X, move the stop to Y", once each, on an open position. A rule is
// waiting until its event comes (a target fills, the mark reaches a level, a
// bar closes beyond one: the bars are read with the conditions'), then due
// until the stop is moved. Every move:
//   - only tightens the stop (a stop already there or past it is left as it is);
//   - keeps min_stop_gap from the price: nearer, or with the price back at or
//     past the new level, it waits for the price to move away (since 3b; it
//     was skipped before), tried again each round;
//   - places the new stop first, reads it back, then takes the old one back.
// The trail (3b, trail.go) wants a level after each closed bar of its
// timeframe. Of the rules due and the trail in one round, the tightest moves
// the stop, once.

// The states of a stop rule, beside "" (waiting for its event). A rule is
// skipped only when where it moves the stop cannot be told on the plan.
const (
	ruleDue     = "due"
	ruleDone    = "done"
	ruleSkipped = "skipped"
)

// stopRulesRefusal is why stop rules are not taken here ("" when they are).
func (e *Executor) stopRulesRefusal(n int) string {
	if n == 0 || e.follows() {
		return ""
	}
	return fmt.Sprintf("stop rules on %s need the order manager (it follows the position and moves its stop); from here, none", e.cfg.Venue)
}

// rules are the plan's stop rules, StopToEntry (from before) read as the
// first.
func (p TradePlan) rules() []orderplan.StopRule {
	return orderplan.EffectiveRules(p.StopRules, p.StopToEntry)
}

// stopStateFor sizes StopState to n rules, keeping what it holds. A plan from
// before whose stop moved to the entry has its first rule done.
func (p *TradePlan) stopStateFor(n int) {
	if len(p.StopState) == n {
		return
	}
	st := make([]string, n)
	copy(st, p.StopState)
	if p.StopToEntry && p.StopMoved && n > 0 && st[0] == "" {
		st[0] = ruleDone
	}
	p.StopState = st
}

// stopStates are the plan's rules' states, one per rule.
func (p TradePlan) stopStates() []string {
	q := p
	q.StopState = append([]string(nil), p.StopState...)
	q.stopStateFor(len(p.rules()))
	return q.StopState
}

// pendingCloseRules: a rule waits for a bar's close.
func (p TradePlan) pendingCloseRules() bool {
	st := p.stopStates()
	for i, r := range p.rules() {
		if r.On == orderplan.OnBarClose && st[i] == "" {
			return true
		}
	}
	return false
}

// targetFilled: target n (from 1) or a later one filled.
func (p TradePlan) targetFilled(n int) bool {
	for i := n - 1; i >= 0 && i < len(p.TargetIDs); i++ {
		if p.TargetIDs[i] != "" && p.done(p.TargetIDs[i]) {
			return true
		}
	}
	return false
}

// fillPrice is the position's entry: the fill, else the exchange's, else the
// order's.
func (p TradePlan) fillPrice(h *orderplan.Held) float64 {
	switch {
	case p.AvgEntry > 0:
		return p.AvgEntry
	case h != nil && h.Entry > 0:
		return h.Entry
	}
	return p.Entry
}

// firstStop is the stop the order was placed with.
func (p TradePlan) firstStop() float64 {
	if p.InitStop > 0 {
		return p.InitStop
	}
	return p.Stop
}

// closeRulesMet marks the waiting rules on a bar's close that bar b of tf went
// beyond; moved: one did.
func (e *Executor) closeRulesMet(p *TradePlan, tf string, b *types.Candle) bool {
	rules := p.rules()
	p.stopStateFor(len(rules))
	moved := false
	for i, r := range rules {
		if r.On != orderplan.OnBarClose || r.Timeframe != tf || p.StopState[i] != "" {
			continue
		}
		if (r.Kind == orderplan.CloseAbove && b.Close > r.Price) || (r.Kind == orderplan.CloseBelow && b.Close < r.Price) {
			p.StopState[i], moved = ruleDue, true
			e.logf("orders: %s on %s: the %s bar closing %s UTC closed at %g", r.WhenText(), p.Symbol, tf, b.CloseTime.UTC().Format("01-02 15:04"), b.Close)
		}
	}
	return moved
}

// stopRules does one round of the plan's stop rules and trail: the events
// come, the trail steps on its bars, and the stop moves for what is due. p is
// updated and written down when it changed.
func (e *Executor) stopRules(ctx context.Context, v orderexec.Venue, p *TradePlan, h *orderplan.Held, exits []*types.Order) (bool, error) {
	rules := p.rules()
	if (len(rules) == 0 && p.Trail == nil) || h == nil {
		return false, nil
	}
	p.stopStateFor(len(rules))
	long := p.Side == orderplan.Long
	entry := p.fillPrice(h)
	changed := false

	// The mark, read once a round and only when a rule or the trail needs it.
	mark := 0.0
	readMark := func() (float64, error) {
		if mark > 0 {
			return mark, nil
		}
		c, err := v.Contract(ctx, p.Venue, p.Symbol)
		if err != nil {
			return 0, err
		}
		if c == nil || c.Mark <= 0 {
			return 0, errors.New("no price in the answer")
		}
		if p.TickSize <= 0 {
			p.TickSize = c.TickSize
		}
		mark = c.Mark
		return mark, nil
	}
	put := func() (bool, error) {
		if changed {
			p.syncStopMoved()
			return true, e.plans.put(*p)
		}
		return false, nil
	}

	// The events: a target filled, the price reached a level.
	for i, r := range rules {
		if p.StopState[i] != "" {
			continue
		}
		switch r.On {
		case orderplan.OnTargetFill:
			if p.targetFilled(r.Target) {
				p.StopState[i], changed = ruleDue, true
			}
		case orderplan.OnPriceReach:
			m, err := readMark()
			if err != nil {
				return changed, e.retry(*p, fmt.Errorf("the stop rules: the price could not be read: %w", err))
			}
			lvl := orderplan.TriggerLevel(r, p.Side, entry, p.firstStop(), p.TickSize)
			if lvl > 0 && ((long && m >= lvl) || (!long && m <= lvl)) {
				p.StopState[i], changed = ruleDue, true
			}
		}
	}
	// The trail: started, and stepped on each closed bar.
	if p.Trail != nil {
		stepped, err := e.trailStep(ctx, v, p, entry, readMark)
		changed = changed || stepped
		if err != nil {
			return changed, e.retry(*p, err)
		}
	}
	var due []int
	for i := range rules {
		if p.StopState[i] == ruleDue {
			due = append(due, i)
		}
	}
	if len(due) == 0 && !p.TrailDue {
		return put()
	}

	m, err := readMark()
	if err != nil {
		return changed, e.retry(*p, fmt.Errorf("the stop rules: the price could not be read: %w", err))
	}
	tighter := func(a, b float64) bool {
		if long {
			return a > b
		}
		return a < b
	}
	var stops []*types.Order
	cur := 0.0 // the tightest stop resting
	for _, x := range exits {
		if isStopOrder(x) {
			stops = append(stops, x)
			if cur == 0 || tighter(x.StopPrice, cur) {
				cur = x.StopPrice
			}
		}
	}
	if cur == 0 {
		cur = p.Stop
	}
	gap := e.cfg.Limits.Plan().MinStopGap
	tooNear := func(lvl float64) bool { // within the gap of the price, or past it
		return (long && lvl > m*(1-gap)) || (!long && lvl < m*(1+gap))
	}
	levels := map[int]float64{}
	best := 0.0
	for _, i := range due {
		r := rules[i]
		lvl := orderplan.RuleLevel(r, p.Side, entry, p.legs(), p.TickSize)
		switch {
		case lvl <= 0:
			p.StopState[i], changed = ruleSkipped, true
			e.logf("orders: %s on %s: where to cannot be told on this plan: skipped", r.Text(), p.Symbol)
		case cur > 0 && !tighter(lvl, cur):
			// The stop is there or past it already.
			p.StopState[i], changed = ruleDone, true
		case tooNear(lvl):
			// Too near the price for now, or the price is back past it: it waits
			// for room, tried again each round.
		default:
			levels[i] = lvl
			if best == 0 || tighter(lvl, best) {
				best = lvl
			}
		}
	}
	trailIn := false
	if p.TrailDue {
		lvl := p.TrailLevel
		step := math.Max(p.TickSize, trailMinStep*m)
		switch {
		case cur > 0 && !tighter(lvl, cur):
			// The stop is there or past it already.
		case cur > 0 && math.Abs(lvl-cur) < step-1e-12:
			// A step too small for an order.
		case tooNear(lvl):
			e.logf("orders: the trail on %s: %g is within %.2f%% of the price %g: this bar's step is skipped", p.Symbol, lvl, 100*gap, m)
		default:
			trailIn = true
			if best == 0 || tighter(lvl, best) {
				best = lvl
			}
		}
		if !trailIn {
			p.TrailDue, changed = false, true
		}
	}
	if best == 0 {
		return put()
	}
	var why []string
	for _, i := range due {
		if lvl, ok := levels[i]; ok && !tighter(lvl, best) {
			why = append(why, rules[i].Text())
		}
	}
	if trailIn && !tighter(p.TrailLevel, best) {
		why = append(why, p.Trail.Text(p.Side))
	}
	if err := e.moveStop(ctx, v, p, stops, best, strings.Join(why, "; ")); err != nil {
		return true, err
	}
	for _, i := range due {
		if _, ok := levels[i]; ok {
			p.StopState[i] = ruleDone
		}
	}
	p.TrailDue = false
	p.syncStopMoved()
	return true, e.plans.put(*p)
}

// syncStopMoved keeps StopMoved, which pages from before read, true once the
// StopToEntry rule is over (moved, there already, or skipped).
func (p *TradePlan) syncStopMoved() {
	if p.StopToEntry && len(p.StopState) > 0 && (p.StopState[0] == ruleDone || p.StopState[0] == ruleSkipped) {
		p.StopMoved = true
	}
}

// moveStop places a stop at level for the size left, then takes the old ones
// back; if the new one cannot be placed, the old one stays. why says what
// moved it.
//
// The size left is read again just before: a target can fill after this
// step read the position (the target that set the rule off, or one that
// filled meanwhile), and a stop sized from that read would be the size before
// the fill (bug #113).
func (e *Executor) moveStop(ctx context.Context, v orderexec.Venue, p *TradePlan, old []*types.Order, level float64, why string) error {
	h, _, _, err := orderexec.Holdings(ctx, v, p.Venue, p.Symbol)
	if err != nil {
		return e.retry(*p, fmt.Errorf("%s: the size left could not be read before the stop moves to %g (%v): the old stop stays", why, level, err))
	}
	if h == nil {
		return e.retry(*p, fmt.Errorf("%s: no position shows before the stop moves to %g: the old stop stays", why, level))
	}
	stop, err := v.PlaceOrder(context.WithoutCancel(ctx), &types.OrderRequest{
		Symbol: p.Symbol, Exchange: p.Venue, Side: exitSide(p.Side), Type: types.OrderTypeStopLoss, StopPrice: level, Quantity: h.Qty, ReduceOnly: true,
		Reason: map[string]any{"source": p.Source, "plan": p.ID, "action": "stop_rule"},
	})
	if err != nil || stop == nil {
		if err == nil {
			err = errors.New("no order in the answer")
		}
		return e.retry(*p, fmt.Errorf("%s: the stop could not be moved to %g (%v): the old stop stays", why, level, err))
	}
	ids := []string{stop.ID}
	for _, s := range old {
		if err := takeBack(ctx, v, p.Venue, p.Symbol, s.ID); err != nil {
			e.logf("orders: the old stop %s on %s could not be taken back (%v): two stops rest, and the nearer fires first", s.ID, p.Symbol, err)
			continue
		}
		ids = append(ids, s.ID)
	}
	p.StopID, p.Stop, p.Tries = stop.ID, level, 0
	e.track(ctx, v, p.Venue, p.Symbol, ids...)
	e.logf("orders: %s on %s: the stop moved to %g for the %g left", why, p.Symbol, level, h.Qty)
	return nil
}
