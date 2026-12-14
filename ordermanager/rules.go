package ordermanager

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kdraigo/dev_sdk/orderplan"
)

// A rules change (wiki roadmap/order_manager_edit_rules.md): the stop rules,
// trail and conditions of an order this manager follows, replaced after it
// was placed. The user's own (the Chart page's "Edit rules") is applied at
// once; the AI's is proposed and applied after the user's yes. Applying
// touches only the plan book: the stop stays where it is, and the next
// round of the follower acts on the new set (a rule whose event already came,
// "after target 1" with target 1 filled, is due at once).

// rulesRefusal is why a rules change is not taken here ("" when it is).
func (e *Executor) rulesRefusal() string {
	if e.follows() {
		return ""
	}
	return fmt.Sprintf("the rules of an order on %s are kept by the order manager (it follows the position): from here, none", e.cfg.Venue)
}

// planFor is the plan this manager follows on a contract (one at most: a new
// order replaces the plan of the one before).
func (e *Executor) planFor(symbol string) (TradePlan, bool) {
	if e.plans == nil {
		return TradePlan{}, false
	}
	key := symbolKey(symbol)
	for _, p := range e.plans.List() {
		if symbolKey(p.Symbol) == key {
			return p, true
		}
	}
	return TradePlan{}, false
}

// rulesPlanOf is the plan as a rules change sees it; h is the position (nil
// while the entry rests).
func rulesPlanOf(p TradePlan, h *orderplan.Held) orderplan.RulesPlan {
	open := p.Phase == PhaseOpen
	rp := orderplan.RulesPlan{
		ID: p.ID, EntryID: p.EntryID, Side: p.Side, Open: open, Qty: p.Qty, Entry: p.Entry,
		InitStop: p.firstStop(), Stop: p.Stop, Targets: p.legs(), StopRules: p.rules(), Trail: p.Trail,
	}
	if open {
		rp.Entry = p.fillPrice(h)
		if h != nil {
			rp.Qty = h.Qty
			if h.Stop > 0 {
				rp.Stop = h.Stop // the stop resting now, wherever the rules or a hand moved it
			}
		}
	}
	for _, c := range p.Conditions {
		if !open || c.Applies == orderplan.OnPosition {
			rp.Conditions = append(rp.Conditions, c)
		}
	}
	return rp
}

// buildRules builds a rules change on the plan followed on pair.
func (e *Executor) buildRules(venue, pair string, h *orderplan.Held, in ActionInput, m orderplan.Market) (orderplan.Action, error) {
	if msg := e.rulesRefusal(); msg != "" {
		return orderplan.Action{}, errors.New(msg)
	}
	p, ok := e.planFor(pair)
	if !ok {
		return orderplan.Action{}, fmt.Errorf("this order manager follows no order on %s: the rules can be changed only on an order it placed", pair)
	}
	if p.Phase == PhaseArmed {
		return orderplan.Action{}, fmt.Errorf("the order on %s is armed (nothing on the exchange until its bar closes): its rules stay as confirmed; cancel it and propose it again to change them", pair)
	}
	if p.Triggered != "" {
		return orderplan.Action{}, fmt.Errorf("a condition on %s was met (%s) and its action is under way: the rules are not changed", pair, p.Triggered)
	}
	if p.Phase == PhaseOpen && h == nil {
		return orderplan.Action{}, fmt.Errorf("no position shows on %s now: the rules are not changed", pair)
	}
	change := orderplan.RulesChange{StopRules: in.StopRules, Trail: in.Trail, Conditions: in.Conditions}
	return orderplan.BuildRules(venue, pair, rulesPlanOf(p, h), change, m, e.cfg.Limits.Plan()), nil
}

// applyRules writes a checked rules change into its plan. The plan must be
// the one the change was built on, in the same phase.
func (e *Executor) applyRules(a orderplan.Action) error {
	if e.plans == nil {
		return errors.New("this executor keeps no plans")
	}
	p, ok := e.plans.get(a.Plan)
	if !ok {
		return fmt.Errorf("the order manager no longer follows the order on %s: it closed or was cancelled", a.Symbol)
	}
	if (p.Phase == PhaseOpen) == a.Resting {
		return fmt.Errorf("the order on %s changed since the rules were built (its entry filled): build them again", a.Symbol)
	}
	if p.Triggered != "" {
		return fmt.Errorf("a condition on %s was met (%s) and its action is under way: the rules are not changed", a.Symbol, p.Triggered)
	}
	setRules(&p, a)
	if err := e.plans.put(p); err != nil {
		return fmt.Errorf("the plan book could not be written: %w", err)
	}
	e.logf("orders: the rules of %s on %s changed: %s", p.ID, p.Symbol, rulesSummary(p))
	return nil
}

// setRules replaces p's stop rules, trail and conditions with a's, keeping
// the state of each one that stays the same.
func setRules(p *TradePlan, a orderplan.Action) {
	tick := p.TickSize
	if tick <= 0 {
		tick = a.TickSize
	}
	open := p.Phase == PhaseOpen
	before := p.timeframes()

	// Stop rules: a kept rule keeps its state (matched by what it is, not
	// where it stood); StopToEntry, read as the first rule, becomes an
	// ordinary one.
	oldRules, oldState := p.rules(), p.stopStates()
	used := make([]bool, len(oldRules))
	state := make([]string, len(a.StopRules))
	for j, r := range a.StopRules {
		k := orderplan.RuleKey(r, tick)
		for i, o := range oldRules {
			if !used[i] && orderplan.RuleKey(o, tick) == k {
				state[j], used[i] = oldState[i], true
				break
			}
		}
	}
	p.StopRules = append([]orderplan.StopRule(nil), a.StopRules...)
	p.StopState = state
	p.StopToEntry = false
	if len(p.StopRules) == 0 {
		p.StopRules, p.StopState = nil, nil
	}

	// The trail: the same one keeps where it stands; another starts over.
	same := p.Trail != nil && a.Trail != nil && orderplan.TrailKey(*p.Trail, tick) == orderplan.TrailKey(*a.Trail, tick)
	if !same {
		if a.Trail != nil {
			tr := *a.Trail
			p.Trail = &tr
		} else {
			p.Trail = nil
		}
		p.TrailFrom, p.TrailBest, p.TrailLevel, p.TrailDue = time.Time{}, 0, 0, false
		p.TrailChecked = time.Time{}
	}

	// Conditions: on an open position those on the position change; the
	// entry's (done with) stay as they were. A resting entry's expiry follows
	// its time condition.
	var conds []orderplan.Condition
	if open {
		for _, c := range p.Conditions {
			if c.Applies != orderplan.OnPosition {
				conds = append(conds, c)
			}
		}
	}
	conds = append(conds, a.Conditions...)
	if len(conds) == 0 {
		conds = nil
	}
	p.Conditions = conds
	if !open {
		p.Expires = expiryOf(p.Conditions, p.Placed)
	}

	// The bars: a timeframe read before and after keeps where it stands; one
	// no longer read is forgotten, so if it comes back it counts from its
	// next bar, not from where it stopped.
	after := p.timeframes()
	for tf := range p.Checked {
		if !before[tf] || !after[tf] {
			delete(p.Checked, tf)
		}
	}
	if len(p.Checked) == 0 {
		p.Checked = nil
	}
}

// timeframes are the timeframes whose bars the plan reads now (conditions in
// its phase, and stop rules on a close still waiting).
func (p TradePlan) timeframes() map[string]bool {
	open := p.Phase == PhaseOpen
	out := map[string]bool{}
	for _, c := range p.Conditions {
		if (c.Kind == orderplan.CloseAbove || c.Kind == orderplan.CloseBelow) &&
			((open && c.Applies == orderplan.OnPosition) || (!open && c.Applies == orderplan.OnEntry)) {
			out[c.Timeframe] = true
		}
	}
	if open {
		st := p.stopStates()
		for i, r := range p.rules() {
			if r.On == orderplan.OnBarClose && st[i] == "" {
				out[r.Timeframe] = true
			}
		}
	}
	return out
}

// rulesSummary is the plan's rules in words, for the log.
func rulesSummary(p TradePlan) string {
	var parts []string
	for _, r := range p.rules() {
		parts = append(parts, r.Text())
	}
	if p.Trail != nil {
		parts = append(parts, p.Trail.Text(p.Side))
	}
	for _, c := range p.Conditions {
		parts = append(parts, c.Text())
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

// rulesApplied: the plan holds exactly a's rules (a change carried out).
func (e *Executor) rulesApplied(a orderplan.Action) bool {
	if e.plans == nil {
		return false
	}
	p, ok := e.plans.get(a.Plan)
	if !ok {
		return false
	}
	tick := p.TickSize
	if tick <= 0 {
		tick = a.TickSize
	}
	var conds []orderplan.Condition
	for _, c := range p.Conditions {
		if p.Phase != PhaseOpen || c.Applies == orderplan.OnPosition {
			conds = append(conds, c)
		}
	}
	return orderplan.RulesKey(p.rules(), p.Trail, conds, tick) == orderplan.RulesKey(a.StopRules, a.Trail, a.Conditions, tick)
}
