package orderplan

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Stop rules (Milestone 3a, wiki roadmap/order_manager_stop_management.md):
// "when X, move the stop to Y", once each. X is a target filling, the price
// reaching a level (or +kR from the fill), or a bar closing beyond a level;
// Y is the entry, the entry plus the fees, a target's price or a price. The
// order manager moves the real stop on the exchange, only ever tighter. The
// rules are part of the ticket and its hash: the user confirms them with the
// order. StopToEntry, from before, reads as the rule "after target 1: stop to
// the entry".

// MaxStopRules is the most stop rules one order takes.
const MaxStopRules = 4

// What a stop rule waits for.
const (
	// OnTargetFill: target Target fills (or a later one).
	OnTargetFill = "target"
	// OnPriceReach: the mark reaches Price, or +R × the risk from the fill.
	OnPriceReach = "price"
	// OnBarClose: a bar of Timeframe closes beyond Price (Kind).
	OnBarClose = "close"
)

// Where a stop rule moves the stop.
const (
	ToEntry     = "entry"
	ToEntryFees = "entry_fees"
	ToTarget    = "target"
	ToPrice     = "price"
)

// FeesRate is a round trip's fees as a part of the entry: a taker fill in and
// out at Binance's standard 0.05% each. "The entry + fees" is that far past
// the entry, so a stop filled there loses about nothing.
const FeesRate = 0.001

// maxRuleR is the furthest +kR a rule waits for.
const maxRuleR = 20

// StopRule moves the stop once, when its event comes.
type StopRule struct {
	// When.
	On string `json:"on"`
	// Target is the target that fills (On "target"): one before the last.
	Target int `json:"target,omitempty"`
	// Price is the level the mark reaches (On "price") or a bar closes beyond
	// (On "close").
	Price float64 `json:"price,omitempty"`
	// R, instead of Price for On "price": +R × the risk, from the fill.
	R         float64       `json:"r,omitempty"`
	Timeframe string        `json:"timeframe,omitempty"`
	Kind      ConditionKind `json:"kind,omitempty"`

	// To.
	To       string  `json:"to"`
	ToTarget int     `json:"to_target,omitempty"`
	ToPrice  float64 `json:"to_price,omitempty"`
}

// Text is the rule in words: "after target 1: stop to the entry".
func (r StopRule) Text() string { return r.WhenText() + ": stop to " + r.ToText() }

// WhenText is what the rule waits for, in words.
func (r StopRule) WhenText() string {
	switch r.On {
	case OnTargetFill:
		return fmt.Sprintf("after target %d", r.Target)
	case OnPriceReach:
		if r.R > 0 {
			return "when the price reaches +" + num(r.R) + "R"
		}
		return "when the price reaches " + num(r.Price)
	case OnBarClose:
		way := "above"
		if r.Kind == CloseBelow {
			way = "below"
		}
		return fmt.Sprintf("if a %s bar closes %s %s", r.Timeframe, way, num(r.Price))
	}
	return r.On
}

// ToText is where the rule moves the stop, in words.
func (r StopRule) ToText() string {
	switch r.To {
	case ToEntry:
		return "the entry"
	case ToEntryFees:
		return "the entry + fees"
	case ToTarget:
		return fmt.Sprintf("target %d", r.ToTarget)
	case ToPrice:
		return num(r.ToPrice)
	}
	return r.To
}

// StopToEntryRule is what StopToEntry means.
func StopToEntryRule() StopRule { return StopRule{On: OnTargetFill, Target: 1, To: ToEntry} }

// EffectiveRules are an order's stop rules with StopToEntry read as the first
// rule (when no rule says the same already).
func EffectiveRules(rules []StopRule, stopToEntry bool) []StopRule {
	if !stopToEntry {
		return rules
	}
	legacy := StopToEntryRule()
	for _, r := range rules {
		if r == legacy {
			return rules
		}
	}
	return append([]StopRule{legacy}, rules...)
}

// RuleLevel is where rule r puts the stop of a side position filled at entry
// with these targets (0 when it cannot be told).
func RuleLevel(r StopRule, side Side, entry float64, legs []TargetLeg, tick float64) float64 {
	switch r.To {
	case ToEntry:
		return nearest(entry, tick)
	case ToEntryFees:
		if side == Long {
			return ceilTo(entry*(1+FeesRate), tick)
		}
		return floorTo(entry*(1-FeesRate), tick)
	case ToTarget:
		if r.ToTarget >= 1 && r.ToTarget <= len(legs) {
			return legs[r.ToTarget-1].Price
		}
	case ToPrice:
		return nearest(r.ToPrice, tick)
	}
	return 0
}

// TriggerLevel is the price an On "price" rule waits for: its Price, or
// +R × the risk (entry to stop) from entry. 0 for the other rules.
func TriggerLevel(r StopRule, side Side, entry, stop, tick float64) float64 {
	if r.On != OnPriceReach {
		return 0
	}
	if r.R > 0 {
		risk := math.Abs(entry - stop)
		if side == Long {
			return nearest(entry+r.R*risk, tick)
		}
		return nearest(entry-r.R*risk, tick)
	}
	return nearest(r.Price, tick)
}

// checkStopRules checks the stop rules and sets t.StopRules (prices on the
// contract's grid). It runs once the entry, the stop and the targets are
// known.
func checkStopRules(c *checks, t *Ticket, rules []StopRule, m Market) {
	if len(rules) == 0 {
		return
	}
	if !c.add("stop rules", len(rules) <= MaxStopRules, fmt.Sprintf("%d stop rules, at most %d", len(rules), MaxStopRules)) {
		return
	}
	if !c.add("stop rules", t.Stop > 0, "stop rules move the stop: the order comes with one") {
		return
	}
	long := t.Side == Long
	var legs []TargetLeg
	if len(t.Targets) >= 2 {
		legs = t.Targets
	}
	beyond := func(a, b float64) bool { // a is further toward the profit than b
		if long {
			return a > b
		}
		return a < b
	}
	way, back := "above", "below"
	if !long {
		way, back = "below", "above"
	}
	out := make([]StopRule, 0, len(rules))
	for i, r := range rules {
		name := fmt.Sprintf("stop rule %d", i+1)
		r.Timeframe = strings.ToLower(r.Timeframe)
		// When, and the price where the market is when it acts.
		trigger := 0.0
		switch r.On {
		case OnTargetFill:
			r.Price, r.R, r.Timeframe, r.Kind = 0, 0, "", ""
			if !c.add(name, len(legs) >= 2 && r.Target >= 1 && r.Target < len(legs),
				fmt.Sprintf("after target %d: one of the targets before the last (the last closes the position); this order has %d", r.Target, len(legs))) {
				continue
			}
			trigger = legs[r.Target-1].Price
		case OnPriceReach:
			r.Timeframe, r.Kind, r.Target = "", "", 0
			if r.R > 0 {
				r.Price = 0
				if !c.add(name, r.R <= maxRuleR, fmt.Sprintf("+%sR: at most +%dR", num(r.R), maxRuleR)) {
					continue
				}
				trigger = TriggerLevel(r, t.Side, t.Price, t.Stop, m.TickSize)
			} else {
				r.Price = nearest(r.Price, m.TickSize)
				if !c.add(name, r.Price > 0 && beyond(r.Price, t.Price), fmt.Sprintf("%s: a price %s the entry %s", r.WhenText(), way, px(t.Price, m))) {
					continue
				}
				if t.EntryType == AtMarket && !c.add(name, beyond(r.Price, m.Mark), fmt.Sprintf("%s: the price now, %s, is past it already", r.WhenText(), px(m.Mark, m))) {
					continue
				}
				trigger = r.Price
			}
		case OnBarClose:
			r.Target, r.R = 0, 0
			r.Price = nearest(r.Price, m.TickSize)
			_, tfOK := TimeframeOf(r.Timeframe)
			if !c.add(name, tfOK && (r.Kind == CloseAbove || r.Kind == CloseBelow) && r.Price > 0, "a bar's close on 5m, 15m, 30m, 1h, 2h, 4h or 1d, above or below a price") {
				continue
			}
			// A level the price is already past would act at the next close.
			if r.Kind == CloseAbove {
				if !c.add(name, r.Price > m.Mark, fmt.Sprintf("%s: the price now, %s, is above it", r.WhenText(), px(m.Mark, m))) {
					continue
				}
			} else if !c.add(name, r.Price < m.Mark, fmt.Sprintf("%s: the price now, %s, is below it", r.WhenText(), px(m.Mark, m))) {
				continue
			}
			trigger = r.Price
		default:
			c.add(name, false, "after a target, at a price, or on a bar's close")
			continue
		}
		// To.
		switch r.To {
		case ToEntry, ToEntryFees:
			r.ToTarget, r.ToPrice = 0, 0
		case ToTarget:
			r.ToPrice = 0
			if !c.add(name, len(legs) >= 2 && r.ToTarget >= 1 && r.ToTarget <= len(legs), fmt.Sprintf("to target %d: one of the order's targets", r.ToTarget)) {
				continue
			}
		case ToPrice:
			r.ToTarget = 0
			r.ToPrice = nearest(r.ToPrice, m.TickSize)
			if !c.add(name, r.ToPrice > 0, "to a price above 0") {
				continue
			}
		default:
			c.add(name, false, "to the entry, the entry + fees, a target or a price")
			continue
		}
		level := RuleLevel(r, t.Side, t.Price, legs, m.TickSize)
		if !c.add(name, beyond(level, t.Stop), fmt.Sprintf("%s: the new stop %s is %s the stop %s", r.Text(), px(level, m), way, px(t.Stop, m))) {
			continue
		}
		if !c.add(name, beyond(trigger, level), fmt.Sprintf("%s: the new stop %s is %s %s, where the price is when it acts", r.Text(), px(level, m), back, px(trigger, m))) {
			continue
		}
		out = append(out, r)
	}
	t.StopRules = out
}

// stopRulesHash is what stop rules add to a ticket's hash ("" for none, so a
// ticket without them keeps the hash it always had).
func stopRulesHash(t Ticket) string {
	if len(t.StopRules) == 0 {
		return ""
	}
	parts := []string{"stop-rules"}
	for _, r := range t.StopRules {
		parts = append(parts, strings.Join([]string{
			r.On, strconv.Itoa(r.Target), fmtStep(r.Price, t.TickSize), num(r.R), r.Timeframe, string(r.Kind),
			r.To, strconv.Itoa(r.ToTarget), fmtStep(r.ToPrice, t.TickSize),
		}, ":"))
	}
	return "|" + strings.Join(parts, "|")
}

// stopRulesShape checks a ticket's stop rules without the market.
func stopRulesShape(c *checks, t Ticket) {
	if len(t.StopRules) == 0 {
		return
	}
	n := len(t.Targets)
	if n < 2 {
		n = 0
	}
	ok := len(t.StopRules) <= MaxStopRules && t.Stop > 0
	for _, r := range t.StopRules {
		switch r.On {
		case OnTargetFill:
			ok = ok && r.Target >= 1 && r.Target < n
		case OnPriceReach:
			ok = ok && ((r.R > 0 && r.R <= maxRuleR && r.Price == 0) || (r.R == 0 && r.Price > 0))
		case OnBarClose:
			_, tfOK := TimeframeOf(r.Timeframe)
			ok = ok && tfOK && (r.Kind == CloseAbove || r.Kind == CloseBelow) && r.Price > 0
		default:
			ok = false
		}
		switch r.To {
		case ToEntry, ToEntryFees:
		case ToTarget:
			ok = ok && r.ToTarget >= 1 && r.ToTarget <= n
		case ToPrice:
			ok = ok && r.ToPrice > 0
		default:
			ok = false
		}
	}
	c.add("stop rules", ok, "each stop rule waits for a target before the last, a price or a bar's close, and moves the stop to the entry, the entry + fees, a target or a price")
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func ceilTo(v, step float64) float64 {
	if step <= 0 {
		return v
	}
	n := math.Ceil(v/step - 1e-9)
	return nearest(n*step, step)
}
