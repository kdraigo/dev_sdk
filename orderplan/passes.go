package orderplan

import (
	"fmt"
	"math"
)

// A refused distance names the nearest price that passes (agent feedback F4,
// 2026-12-18): the AI moves to it instead of guessing. The phone's AI read a
// limit 2.02% from its arm level, past the 2% allowed, as tick rounding.

// withinGap is the price on the tick grid nearest v that is at most gap (a
// fraction of ref) from ref, on v's side of ref.
func withinGap(v, ref, gap, tick float64) float64 {
	if v < ref {
		p := ceilTo(ref*(1-gap), tick)
		for i := 0; i < 3 && math.Abs(p-ref)/ref > gap; i++ {
			p = nearest(p+tick, tick)
		}
		return p
	}
	p := floorTo(ref*(1+gap), tick)
	for i := 0; i < 3 && math.Abs(p-ref)/ref > gap; i++ {
		p = nearest(p-tick, tick)
	}
	return p
}

// beyondGap is the price on the tick grid nearest ref that is at least gap (a
// fraction of ref) from it, below ref or above it.
func beyondGap(below bool, ref, gap, tick float64) float64 {
	if below {
		p := floorTo(ref*(1-gap), tick)
		for i := 0; i < 3 && math.Abs(ref-p)/ref < gap; i++ {
			p = nearest(p-tick, tick)
		}
		return p
	}
	p := ceilTo(ref*(1+gap), tick)
	for i := 0; i < 3 && math.Abs(p-ref)/ref < gap; i++ {
		p = nearest(p+tick, tick)
	}
	return p
}

// passes is what a failed distance check adds: "; the nearest price that
// passes: 94.22". Nothing when it passed, or when the price is not known.
func passes(ok bool, what string, p float64, m Market) string {
	if ok || p <= 0 || math.IsNaN(p) || math.IsInf(p, 0) {
		return ""
	}
	return fmt.Sprintf("; the nearest %s that passes: %s", what, px(p, m))
}
