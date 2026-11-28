package orderplan

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Several targets (Milestone 2b, wiki roadmap/order_manager_m1.md): the
// position is taken off in parts, each at its own price, for example half at
// the first, a quarter at the second and the rest at the third. With
// StopToEntry the stop moves to the entry once the first part is taken. The
// order manager places the parts and follows them; a ticket with one target
// is unchanged (Target, and the same hash as before).

// MaxTargets is the most targets one order takes.
const MaxTargets = 4

// TargetLeg is one of several targets.
type TargetLeg struct {
	Price float64 `json:"price"`
	// Fraction is the part of the position it takes; the fractions add up
	// to 1.
	Fraction float64 `json:"fraction"`
	// Qty is that part of the ticket's size, to the step (set on a ticket).
	Qty float64 `json:"qty,omitempty"`
}

// checkTargets checks several targets before the order is sized: their
// prices on the contract's grid, each beyond the entry and the price now,
// in order away from the entry, and their fractions. It sets t.Targets and
// t.Target (the last, furthest one). One leg is a plain target.
func checkTargets(c *checks, t *Ticket, legs []TargetLeg, stopToEntry bool, m Market) bool {
	if len(legs) == 1 {
		t.Target = nearest(legs[0].Price, m.TickSize)
		return true
	}
	if !c.add("targets", len(legs) <= MaxTargets, fmt.Sprintf("%d targets, at most %d", len(legs), MaxTargets)) {
		return false
	}
	long := t.Side == Long
	sum := 0.0
	out := make([]TargetLeg, len(legs))
	ordered, fractions := true, true
	for i, l := range legs {
		out[i] = TargetLeg{Price: nearest(l.Price, m.TickSize), Fraction: l.Fraction}
		if l.Fraction <= 0 || l.Fraction >= 1 || l.Price <= 0 {
			fractions = false
		}
		sum += l.Fraction
		if i > 0 && ((long && out[i].Price <= out[i-1].Price) || (!long && out[i].Price >= out[i-1].Price)) {
			ordered = false
		}
	}
	c.add("target parts", fractions && math.Abs(sum-1) <= 0.001, fmt.Sprintf("each target takes a part of the position, and the parts add up to the whole (%s)", fractionsText(out)))
	way := "higher"
	if !long {
		way = "lower"
	}
	c.add("target order", ordered, fmt.Sprintf("each target is %s than the one before", way))
	t.Targets, t.Target = out, out[len(out)-1].Price
	t.StopToEntry = stopToEntry
	return c.ok()
}

// targetSides checks each of several targets beyond the entry and the price
// now (the last is checked as the ticket's Target).
func targetSides(c *checks, t *Ticket, m Market) {
	if len(t.Targets) < 2 {
		return
	}
	first := t.Targets[0].Price
	if t.Side == Long {
		c.add("first target side", first > t.Price && first > m.Mark, fmt.Sprintf("the first target %s is above the entry %s and the price now", px(first, m), px(t.Price, m)))
	} else {
		c.add("first target side", first < t.Price && first < m.Mark, fmt.Sprintf("the first target %s is below the entry %s and the price now", px(first, m), px(t.Price, m)))
	}
	c.add("stop", t.Stop > 0, "several targets come with a stop")
}

// sizeTargets splits the ticket's size over its targets, each at least the
// contract's minimum, and sets the reward as their sum.
func sizeTargets(c *checks, t *Ticket, m Market) {
	if len(t.Targets) < 2 {
		return
	}
	qtys := SplitQty(t.Targets, t.Qty, m.StepSize)
	min := math.Max(m.MinQty, m.StepSize)
	ok := true
	parts := make([]string, len(qtys))
	t.Reward = 0
	for i := range t.Targets {
		t.Targets[i].Qty = qtys[i]
		if qtys[i] <= 0 || qtys[i] < min-1e-12 {
			ok = false
		}
		t.Reward += qtys[i] * math.Abs(t.Targets[i].Price-t.Price)
		parts[i] = fmtStep(qtys[i], m.StepSize) + " at " + px(t.Targets[i].Price, m)
	}
	c.add("target sizes", ok, fmt.Sprintf("%s; each at least %s", strings.Join(parts, ", "), fmtStep(min, m.StepSize)))
}

// SplitQty splits qty over the legs' fractions, to the step: each but the
// last is floored, and the last takes the rest. A part that floors to
// nothing is 0 (its share goes to the last).
func SplitQty(legs []TargetLeg, qty, step float64) []float64 {
	out := make([]float64, len(legs))
	if len(legs) == 0 {
		return out
	}
	used := 0.0
	for i := 0; i < len(legs)-1; i++ {
		out[i] = floorTo(qty*legs[i].Fraction, step)
		used += out[i]
	}
	out[len(legs)-1] = nearest(qty-used, step)
	return out
}

func fractionsText(legs []TargetLeg) string {
	parts := make([]string, len(legs))
	for i, l := range legs {
		parts[i] = strconv.FormatFloat(l.Fraction, 'f', -1, 64)
	}
	return strings.Join(parts, " + ")
}

// targetsHash is what several targets add to a ticket's hash ("" for one
// target, so such a ticket keeps the hash it always had).
func targetsHash(t Ticket) string {
	if len(t.Targets) < 2 && !t.StopToEntry {
		return ""
	}
	parts := []string{"targets"}
	for _, l := range t.Targets {
		parts = append(parts, fmtStep(l.Price, t.TickSize)+"x"+fmtStep(l.Qty, t.StepSize))
	}
	if t.StopToEntry {
		parts = append(parts, "stop-to-entry")
	}
	return "|" + strings.Join(parts, "|")
}
