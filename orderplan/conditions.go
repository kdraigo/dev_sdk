package orderplan

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Conditions (Milestone 2c, wiki roadmap/order_manager_m1.md): rules the order
// manager checks on closed bars, read from the exchange. A condition on the
// entry cancels a resting limit entry, when a bar of its timeframe closes
// beyond a level or at a time (instead of the 24-hour expiry). A condition on
// the position closes it at market when a bar closes beyond a level, beside
// the exchange's stop, which stays. They are part of the ticket and its hash:
// the user confirms them with the order.

// ConditionKind is what a condition watches.
type ConditionKind string

const (
	// CloseAbove: a bar of Timeframe closes above Price.
	CloseAbove ConditionKind = "close_above"
	// CloseBelow: a bar of Timeframe closes below Price.
	CloseBelow ConditionKind = "close_below"
	// AtTime: the time At comes (an entry only).
	AtTime ConditionKind = "time"
)

// What a condition acts on.
const (
	// OnEntry cancels the resting limit entry.
	OnEntry = "entry"
	// OnPosition closes the open position at market.
	OnPosition = "position"
	// OnArm places the limit entry only once a bar closes beyond a level
	// (wiki roadmap/order_manager_arm_on_close.md): until then nothing rests
	// on the exchange. A time on the arm ends the wait unplaced.
	OnArm = "arm"
)

// MaxConditions is the most conditions one order takes.
const MaxConditions = 4

// MaxConditionWait is how far ahead a time condition may be: an armed entry
// waits at most this long.
const MaxConditionWait = 7 * 24 * time.Hour

// DefaultArmWait is how long an armed entry waits for its bar when the order
// names no time (agent feedback F2, 2026-12-18: a week let a stale breakout
// fire). The proposal carries it as the arm's own time, so the approval card
// shows when it ends and the hash binds it.
const DefaultArmWait = 48 * time.Hour

// Condition is one rule the order manager checks.
type Condition struct {
	Kind      ConditionKind `json:"kind"`
	Timeframe string        `json:"timeframe,omitempty"`
	Price     float64       `json:"price,omitempty"`
	At        time.Time     `json:"at,omitzero"`
	// Applies is OnEntry or OnPosition.
	Applies string `json:"applies"`
}

var conditionTimeframes = map[string]time.Duration{
	"5m": 5 * time.Minute, "15m": 15 * time.Minute, "30m": 30 * time.Minute,
	"1h": time.Hour, "2h": 2 * time.Hour, "4h": 4 * time.Hour, "1d": 24 * time.Hour,
}

// TimeframeOf is a condition timeframe's length (false: not one of 5m, 15m,
// 30m, 1h, 2h, 4h, 1d).
func TimeframeOf(tf string) (time.Duration, bool) {
	d, ok := conditionTimeframes[strings.ToLower(tf)]
	return d, ok
}

// Text is the condition in words: "cancel the entry if a 4h bar closes above
// 62615".
func (c Condition) Text() string {
	if c.Applies == OnArm {
		switch c.Kind {
		case AtTime:
			return fmt.Sprintf("stop waiting at %s UTC if no bar armed it (nothing placed)", c.At.UTC().Format("2006-01-02 15:04"))
		case CloseAbove:
			return fmt.Sprintf("place the limit entry once a %s bar closes above %s", c.Timeframe, strconv.FormatFloat(c.Price, 'f', -1, 64))
		case CloseBelow:
			return fmt.Sprintf("place the limit entry once a %s bar closes below %s", c.Timeframe, strconv.FormatFloat(c.Price, 'f', -1, 64))
		}
		return string(c.Kind)
	}
	act := "cancel the entry"
	if c.Applies == OnPosition {
		act = "close the position at market"
	}
	switch c.Kind {
	case AtTime:
		return fmt.Sprintf("%s at %s UTC", act, c.At.UTC().Format("2006-01-02 15:04"))
	case CloseAbove:
		return fmt.Sprintf("%s if a %s bar closes above %s", act, c.Timeframe, strconv.FormatFloat(c.Price, 'f', -1, 64))
	case CloseBelow:
		return fmt.Sprintf("%s if a %s bar closes below %s", act, c.Timeframe, strconv.FormatFloat(c.Price, 'f', -1, 64))
	}
	return string(c.Kind)
}

// checkConditions checks the conditions and sets t.Conditions (prices on the
// contract's grid). It runs once the entry, stop and price are known.
func checkConditions(c *checks, t *Ticket, conds []Condition, m Market) {
	if len(conds) == 0 {
		return
	}
	if !c.add("conditions", len(conds) <= MaxConditions, fmt.Sprintf("%d conditions, at most %d", len(conds), MaxConditions)) {
		return
	}
	out := make([]Condition, 0, len(conds))
	times, armTimes, arms := 0, 0, 0
	_, armed := armOf(conds)
	for i, k := range conds {
		k.Timeframe = strings.ToLower(k.Timeframe)
		name := fmt.Sprintf("condition %d", i+1)
		if !c.add(name, k.Applies == OnEntry || k.Applies == OnPosition || k.Applies == OnArm, "it acts on the entry or on the position, or arms the entry") {
			continue
		}
		if k.Applies == OnEntry && !c.add(name, t.EntryType == AtLimit, "a condition on the entry is for a limit entry (a market entry fills at once)") {
			continue
		}
		if k.Applies == OnArm && !c.add(name, t.EntryType == AtLimit, "an armed entry is a limit, placed once its bar closes (a market entry is not armed)") {
			continue
		}
		switch k.Kind {
		case AtTime:
			k.Timeframe, k.Price = "", 0
			ok := !k.At.IsZero()
			if ok && !m.Now.IsZero() {
				ok = k.At.After(m.Now) && k.At.Sub(m.Now) <= MaxConditionWait
			}
			if k.Applies == OnArm {
				armTimes++
				c.add(name, ok && armed && armTimes == 1, "one time to stop waiting at, in the coming 7 days, beside a bar's close that arms the entry")
				break
			}
			times++
			if armed {
				c.add(name, false, "an armed entry rests 24 hours from when it is placed; to stop waiting sooner, put the time on the arm")
				break
			}
			c.add(name, k.Applies == OnEntry && ok && times == 1, "one time to cancel the entry at, in the coming 7 days")
		case CloseAbove, CloseBelow:
			k.At = time.Time{}
			_, tfOK := TimeframeOf(k.Timeframe)
			k.Price = nearest(k.Price, m.TickSize)
			if !c.add(name, tfOK && k.Price > 0, "a bar's close on 5m, 15m, 30m, 1h, 2h, 4h or 1d against a price") {
				continue
			}
			// A level the price is already past would act at the next close.
			// With an armed entry, the entry's and the position's count from
			// the placing, when the price is at the level that arms it.
			ref, what := m.Mark, "the price now"
			if arm, ok := armOf(conds); ok && k.Applies != OnArm && arm.Price > 0 {
				ref, what = nearest(arm.Price, m.TickSize), "the level that arms the entry"
			}
			if k.Kind == CloseAbove {
				c.add(name, k.Price > ref, fmt.Sprintf("%s: %s, %s, is below it", k.Text(), what, px(ref, m)))
			} else {
				c.add(name, k.Price < ref, fmt.Sprintf("%s: %s, %s, is above it", k.Text(), what, px(ref, m)))
			}
			if k.Applies == OnArm {
				arms++
				c.add(name, arms == 1, "one bar's close arms the entry")
				// The limit rests for the retest once the bar closed beyond
				// the level: a short's at or above it after a close below, a
				// long's at or below it after a close above.
				retest := (t.Side == Short && k.Kind == CloseBelow && t.Entry >= k.Price) || (t.Side == Long && k.Kind == CloseAbove && t.Entry <= k.Price)
				c.add(name, retest, fmt.Sprintf("%s: a short arms on a close below a level with its limit at or above it, a long on a close above with its limit at or below it (the limit rests for the retest); the limit is %s", k.Text(), px(t.Entry, m)))
			}
			// On the position, a close beyond the stop would never come
			// first: the stop fills before it.
			if k.Applies == OnPosition && t.Stop > 0 {
				beyond := (t.Side == Long && k.Kind == CloseBelow && k.Price <= t.Stop) || (t.Side == Short && k.Kind == CloseAbove && k.Price >= t.Stop)
				c.add(name, !beyond, fmt.Sprintf("%s: it comes before the stop %s", k.Text(), px(t.Stop, m)))
			}
		default:
			c.add(name, false, "close_above, close_below or time")
			continue
		}
		out = append(out, k)
	}
	// An arm with no time of its own gets DefaultArmWait, written out.
	if _, armedOut := armOf(out); armedOut && armTimes == 0 && !m.Now.IsZero() && len(out) < MaxConditions {
		out = append(out, Condition{Kind: AtTime, Applies: OnArm, At: m.Now.UTC().Add(DefaultArmWait).Truncate(time.Minute)})
	}
	t.Conditions = out
}

// conditionsHash is what conditions add to a ticket's hash ("" for none).
func conditionsHash(t Ticket) string {
	if len(t.Conditions) == 0 {
		return ""
	}
	parts := []string{"conditions"}
	for _, k := range t.Conditions {
		at := ""
		if !k.At.IsZero() {
			at = strconv.FormatInt(k.At.Unix(), 10)
		}
		parts = append(parts, strings.Join([]string{string(k.Kind), k.Timeframe, fmtStep(k.Price, t.TickSize), at, k.Applies}, ":"))
	}
	return "|" + strings.Join(parts, "|")
}

// conditionsShape checks a ticket's conditions without the market.
func conditionsShape(c *checks, t Ticket) {
	if len(t.Conditions) == 0 {
		return
	}
	ok := len(t.Conditions) <= MaxConditions
	arm, armed := armOf(t.Conditions)
	arms, armTimes := 0, 0
	for _, k := range t.Conditions {
		_, tfOK := TimeframeOf(k.Timeframe)
		switch {
		case k.Applies != OnEntry && k.Applies != OnPosition && k.Applies != OnArm:
			ok = false
		case (k.Applies == OnEntry || k.Applies == OnArm) && t.EntryType != AtLimit:
			ok = false
		case k.Kind == AtTime && k.Applies == OnArm:
			armTimes++
			ok = ok && armed && !k.At.IsZero()
		case k.Kind == AtTime:
			ok = ok && k.Applies == OnEntry && !armed && !k.At.IsZero()
		case k.Kind == CloseAbove || k.Kind == CloseBelow:
			ok = ok && tfOK && k.Price > 0
			if k.Applies == OnArm {
				arms++
			}
		default:
			ok = false
		}
	}
	if armed {
		ok = ok && arms == 1 && armTimes <= 1 &&
			((t.Side == Short && arm.Kind == CloseBelow && t.Entry >= arm.Price) || (t.Side == Long && arm.Kind == CloseAbove && t.Entry <= arm.Price))
	}
	c.add("conditions", ok, "each condition acts on the entry (a limit's) or the position, on a bar's close or a time; an armed limit has one bar's close that arms it, on the retest side")
}

// armOf is the bar's close that arms a limit entry (the first, if several
// were given), and whether there is one.
func armOf(conds []Condition) (Condition, bool) {
	for _, k := range conds {
		if k.Applies == OnArm && (k.Kind == CloseAbove || k.Kind == CloseBelow) {
			return k, true
		}
	}
	return Condition{}, false
}

// Armed is the bar's close that arms the ticket's limit entry: the order
// manager keeps the ticket, places nothing, and places the limit once a bar
// of that timeframe closes beyond the level.
func (t Ticket) Armed() (Condition, bool) {
	if t.EntryType != AtLimit {
		return Condition{}, false
	}
	return armOf(t.Conditions)
}

// ArmUntil is when an armed entry stops waiting for its bar: the time on its
// arm, or DefaultArmWait after from (a ticket built without the market's time).
func ArmUntil(conds []Condition, from time.Time) time.Time {
	for _, k := range conds {
		if k.Applies == OnArm && k.Kind == AtTime && !k.At.IsZero() {
			return k.At.UTC()
		}
	}
	return from.UTC().Add(DefaultArmWait)
}

// WithoutArm is the conditions once the entry is armed and placed: those on
// the arm are done with.
func WithoutArm(conds []Condition) []Condition {
	var out []Condition
	for _, k := range conds {
		if k.Applies != OnArm {
			out = append(out, k)
		}
	}
	return out
}
