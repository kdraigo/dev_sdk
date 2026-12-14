package orderplan

import (
	"fmt"
	"strconv"
	"strings"
)

// A rules change (ActRules, wiki roadmap/order_manager_edit_rules.md): the
// stop rules, trail and conditions of an order the order manager follows,
// replaced after it was placed, on its open position or its resting limit
// entry. Like the other actions it is built on the venue's numbers now,
// checked, hashed, confirmed (the user's click on the Chart page, or a yes
// to the AI's proposal) and checked again before it is applied.
//
// The whole set goes in: a rule, the trail or a condition that is the same as
// one the plan has keeps its state (a rule done stays done); anything new is
// checked against the position as it is now and starts waiting. Only the new
// ones are checked, so a rule whose event came long ago still matches.

// RulesPlan is a followed plan as a rules change sees it.
type RulesPlan struct {
	// ID is the plan's; EntryID its resting entry's order (Open false).
	ID      string
	EntryID string
	Side    Side
	// Open: the entry filled and the position is followed; false: the limit
	// entry rests.
	Open bool
	Qty  float64
	// Entry is the fill (open) or the limit's price (resting).
	Entry float64
	// InitStop is the stop the order was placed with: +kR is measured from
	// it. Stop is the stop resting now.
	InitStop float64
	Stop     float64
	Targets  []TargetLeg
	// What the plan has now: its stop rules (StopToEntry read as the first),
	// trail and conditions (on an open position, those on the position).
	StopRules  []StopRule
	Trail      *Trail
	Conditions []Condition
}

// RulesChange is the new set.
type RulesChange struct {
	StopRules  []StopRule  `json:"stop_rules,omitempty"`
	Trail      *Trail      `json:"trail,omitempty"`
	Conditions []Condition `json:"conditions,omitempty"`
}

// BuildRules replaces a followed plan's stop rules, trail and conditions.
func BuildRules(venue, symbol string, p RulesPlan, in RulesChange, m Market, l Limits) Action {
	a := newAction(ActRules, venue, symbol, m)
	a.Side, a.Qty, a.Entry, a.OldStop = p.Side, p.Qty, p.Entry, p.Stop
	a.Plan, a.Resting, a.Targets = p.ID, !p.Open, p.Targets
	if !p.Open {
		a.OrderID = p.EntryID
	}
	a.OldStopRules, a.OldTrail, a.OldConditions = p.StopRules, p.Trail, p.Conditions
	c := &checks{}
	what := "a position"
	if !p.Open {
		what = "a limit entry"
	}
	if !c.add("plan", (p.Side == Long || p.Side == Short) && p.Qty > 0 && p.Entry > 0 && p.ID != "",
		fmt.Sprintf("the order manager follows %s on %s", what, a.Symbol)) || !marketKnown(c, m) {
		return a.finish(c)
	}
	if !c.add("stop rules", len(in.StopRules) <= MaxStopRules, fmt.Sprintf("%d stop rules, at most %d", len(in.StopRules), MaxStopRules)) ||
		!c.add("conditions", len(in.Conditions) <= MaxConditions, fmt.Sprintf("%d conditions, at most %d", len(in.Conditions), MaxConditions)) {
		return a.finish(c)
	}
	if (len(in.StopRules) > 0 || in.Trail != nil) && !c.add("stop", p.Stop > 0, "stop rules and a trail move the stop: the order has one") {
		return a.finish(c)
	}

	long := p.Side == Long
	beyond := func(x, y float64) bool { // x is further toward the profit than y
		if long {
			return x > y
		}
		return x < y
	}
	way := "above"
	if !long {
		way = "below"
	}
	first := p.InitStop
	if first <= 0 {
		first = p.Stop
	}
	entryType := AtMarket // the new ones are checked as if entered now
	if !p.Open {
		entryType = AtLimit
	}
	ticket := func(stop float64) Ticket {
		return Ticket{Side: p.Side, EntryType: entryType, Price: p.Entry, Stop: stop, Targets: p.Targets,
			TickSize: m.TickSize, StepSize: m.StepSize}
	}
	var legs []TargetLeg
	if len(p.Targets) >= 2 {
		legs = p.Targets
	}

	// Stop rules: the kept ones as they are, the new ones checked (+kR from
	// the first stop), and each new one tighter than the stop now.
	var fresh []StopRule
	keptRule := make([]int, len(in.StopRules)) // index in p.StopRules, or -1
	used := make([]bool, len(p.StopRules))
	for j, r := range in.StopRules {
		keptRule[j] = -1
		k := RuleKey(NormalRule(r, m.TickSize), m.TickSize)
		for i, o := range p.StopRules {
			if !used[i] && RuleKey(o, m.TickSize) == k {
				keptRule[j], used[i] = i, true
				break
			}
		}
		if keptRule[j] < 0 {
			fresh = append(fresh, r)
		}
	}
	rt := ticket(first)
	checkStopRules(c, &rt, fresh, m)
	if len(rt.StopRules) == len(fresh) {
		for n, r := range rt.StopRules {
			lvl := RuleLevel(r, p.Side, p.Entry, legs, m.TickSize)
			c.add(fmt.Sprintf("new stop rule %d", n+1), beyond(lvl, p.Stop),
				fmt.Sprintf("%s: the new stop %s is %s the stop now, %s", r.Text(), px(lvl, m), way, px(p.Stop, m)))
		}
		out := make([]StopRule, 0, len(in.StopRules))
		f := 0
		for j := range in.StopRules {
			if keptRule[j] >= 0 {
				out = append(out, p.StopRules[keptRule[j]])
			} else {
				out = append(out, rt.StopRules[f])
				f++
			}
		}
		a.StopRules = out
	}

	// The trail: the same one stays as it is; a new one is checked.
	switch {
	case in.Trail == nil:
	case p.Trail != nil && TrailKey(NormalTrail(*in.Trail), m.TickSize) == TrailKey(*p.Trail, m.TickSize):
		tr := *p.Trail
		a.Trail = &tr
	default:
		tt := ticket(first)
		checkTrail(c, &tt, in.Trail, m, l)
		a.Trail = tt.Trail
	}

	// Conditions: on an open position, those on the position (the entry's
	// are done with); the kept ones as they are, the new ones checked
	// against the stop now.
	var freshConds []Condition
	keptCond := make([]int, len(in.Conditions))
	usedC := make([]bool, len(p.Conditions))
	for j, k := range in.Conditions {
		keptCond[j] = -1
		if p.Open && !c.add(fmt.Sprintf("condition %d", j+1), k.Applies == OnPosition, "on an open position, a condition acts on the position") {
			keptCond[j] = -2 // refused: neither kept nor checked
			continue
		}
		if !c.add(fmt.Sprintf("condition %d", j+1), k.Applies != OnArm, "an entry is armed when it is proposed, not by a rules change") {
			keptCond[j] = -2
			continue
		}
		key := CondKey(NormalCond(k, m.TickSize), m.TickSize)
		for i, o := range p.Conditions {
			if !usedC[i] && CondKey(o, m.TickSize) == key {
				keptCond[j], usedC[i] = i, true
				break
			}
		}
		if keptCond[j] < 0 {
			freshConds = append(freshConds, k)
		}
	}
	ct := ticket(p.Stop)
	checkConditions(c, &ct, freshConds, m)
	if len(ct.Conditions) == len(freshConds) {
		out := make([]Condition, 0, len(in.Conditions))
		f := 0
		for j := range in.Conditions {
			switch {
			case keptCond[j] >= 0:
				out = append(out, p.Conditions[keptCond[j]])
			case keptCond[j] == -1 && f < len(ct.Conditions):
				out = append(out, ct.Conditions[f])
				f++
			}
		}
		a.Conditions = out
	}

	c.add("changed", RulesKey(a.StopRules, a.Trail, a.Conditions, m.TickSize) != RulesKey(p.StopRules, p.Trail, p.Conditions, m.TickSize),
		"the rules change")
	return a.finish(c)
}

// NormalRule is a stop rule with only the fields its kind uses, on the grid:
// as checkStopRules stores it, so a rule sent again matches the stored one.
func NormalRule(r StopRule, tick float64) StopRule {
	r.Timeframe = strings.ToLower(r.Timeframe)
	switch r.On {
	case OnTargetFill:
		r.Price, r.R, r.Timeframe, r.Kind = 0, 0, "", ""
	case OnPriceReach:
		r.Timeframe, r.Kind, r.Target = "", "", 0
		if r.R > 0 {
			r.Price = 0
		} else {
			r.Price = nearest(r.Price, tick)
		}
	case OnBarClose:
		r.Target, r.R = 0, 0
		r.Price = nearest(r.Price, tick)
	}
	switch r.To {
	case ToEntry, ToEntryFees:
		r.ToTarget, r.ToPrice = 0, 0
	case ToTarget:
		r.ToPrice = 0
	case ToPrice:
		r.ToTarget = 0
		r.ToPrice = nearest(r.ToPrice, tick)
	}
	return r
}

// RuleKey is a stop rule's identity: two rules with the same key are the same
// rule.
func RuleKey(r StopRule, tick float64) string {
	return strings.Join([]string{
		r.On, strconv.Itoa(r.Target), fmtStep(r.Price, tick), num(r.R), r.Timeframe, string(r.Kind),
		r.To, strconv.Itoa(r.ToTarget), fmtStep(r.ToPrice, tick),
	}, ":")
}

// NormalTrail is a trail with only the fields its start and kind use.
func NormalTrail(tr Trail) Trail {
	tr.Timeframe = strings.ToLower(tr.Timeframe)
	switch tr.Start {
	case TrailNow:
		tr.StartTarget, tr.StartPrice, tr.StartR = 0, 0, 0
	case TrailAfterTarget:
		tr.StartPrice, tr.StartR = 0, 0
	case TrailAtPrice:
		tr.StartTarget = 0
		if tr.StartR > 0 {
			tr.StartPrice = 0
		}
	}
	switch tr.By {
	case ByDistance:
		tr.Percent, tr.ATRPeriod, tr.ATRMult, tr.Bars = 0, 0, 0, 0
	case ByPercent:
		tr.Distance, tr.ATRPeriod, tr.ATRMult, tr.Bars = 0, 0, 0, 0
	case ByATR:
		tr.Distance, tr.Percent, tr.Bars = 0, 0, 0
		if tr.ATRPeriod == 0 {
			tr.ATRPeriod = DefaultATRPeriod
		}
	case ByBars:
		tr.Distance, tr.Percent, tr.ATRPeriod, tr.ATRMult = 0, 0, 0, 0
	}
	return tr
}

// TrailKey is a trail's identity.
func TrailKey(tr Trail, tick float64) string {
	return strings.Join([]string{
		tr.Start, strconv.Itoa(tr.StartTarget), fmtStep(tr.StartPrice, tick), num(tr.StartR), tr.Timeframe,
		tr.By, fmtStep(tr.Distance, tick), num(tr.Percent), strconv.Itoa(tr.ATRPeriod), num(tr.ATRMult), strconv.Itoa(tr.Bars),
	}, ":")
}

// NormalCond is a condition with only the fields its kind uses, on the grid.
func NormalCond(k Condition, tick float64) Condition {
	k.Timeframe = strings.ToLower(k.Timeframe)
	switch k.Kind {
	case AtTime:
		k.Timeframe, k.Price = "", 0
	case CloseAbove, CloseBelow:
		k.Price = nearest(k.Price, tick)
	}
	return k
}

// CondKey is a condition's identity.
func CondKey(k Condition, tick float64) string {
	at := ""
	if !k.At.IsZero() {
		at = strconv.FormatInt(k.At.Unix(), 10)
	}
	return strings.Join([]string{string(k.Kind), k.Timeframe, fmtStep(k.Price, tick), at, k.Applies}, ":")
}

// RulesKey is a whole set's identity: the stop rules, the trail and the
// conditions, in order.
func RulesKey(rules []StopRule, tr *Trail, conds []Condition, tick float64) string {
	parts := []string{"rules"}
	for _, r := range rules {
		parts = append(parts, "r="+RuleKey(r, tick))
	}
	if tr != nil {
		parts = append(parts, "t="+TrailKey(*tr, tick))
	}
	for _, k := range conds {
		parts = append(parts, "c="+CondKey(k, tick))
	}
	return strings.Join(parts, "|")
}
