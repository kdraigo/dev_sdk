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
)

// MaxConditions is the most conditions one order takes.
const MaxConditions = 4

// maxConditionWait is how far ahead a time condition may be.
const maxConditionWait = 7 * 24 * time.Hour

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
	times := 0
	for i, k := range conds {
		k.Timeframe = strings.ToLower(k.Timeframe)
		name := fmt.Sprintf("condition %d", i+1)
		if !c.add(name, k.Applies == OnEntry || k.Applies == OnPosition, "it acts on the entry or on the position") {
			continue
		}
		if k.Applies == OnEntry && !c.add(name, t.EntryType == AtLimit, "a condition on the entry is for a limit entry (a market entry fills at once)") {
			continue
		}
		switch k.Kind {
		case AtTime:
			times++
			k.Timeframe, k.Price = "", 0
			ok := k.Applies == OnEntry && !k.At.IsZero()
			if ok && !m.Now.IsZero() {
				ok = k.At.After(m.Now) && k.At.Sub(m.Now) <= maxConditionWait
			}
			c.add(name, ok && times == 1, "one time to cancel the entry at, in the coming 7 days")
		case CloseAbove, CloseBelow:
			k.At = time.Time{}
			_, tfOK := TimeframeOf(k.Timeframe)
			k.Price = nearest(k.Price, m.TickSize)
			if !c.add(name, tfOK && k.Price > 0, "a bar's close on 5m, 15m, 30m, 1h, 2h, 4h or 1d against a price") {
				continue
			}
			// A level the price is already past would act at the next close.
			if k.Kind == CloseAbove {
				c.add(name, k.Price > m.Mark, fmt.Sprintf("%s: the price now, %s, is below it", k.Text(), px(m.Mark, m)))
			} else {
				c.add(name, k.Price < m.Mark, fmt.Sprintf("%s: the price now, %s, is above it", k.Text(), px(m.Mark, m)))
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
	for _, k := range t.Conditions {
		_, tfOK := TimeframeOf(k.Timeframe)
		switch {
		case k.Applies != OnEntry && k.Applies != OnPosition:
			ok = false
		case k.Applies == OnEntry && t.EntryType != AtLimit:
			ok = false
		case k.Kind == AtTime:
			ok = ok && k.Applies == OnEntry && !k.At.IsZero()
		case k.Kind == CloseAbove || k.Kind == CloseBelow:
			ok = ok && tfOK && k.Price > 0
		default:
			ok = false
		}
	}
	c.add("conditions", ok, "each condition acts on the entry (a limit's) or the position, on a bar's close or a time")
}
