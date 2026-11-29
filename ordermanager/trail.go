package ordermanager

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// Trailing (Milestone 3b, wiki roadmap/order_manager_stop_management.md): once
// the trail starts (the fill, a target filling, the mark reaching a level or
// +kR), every closed bar of its timeframe gives where the trail wants the stop
// (orderplan Trail.Level). stopRules then weighs it with the stop rules due:
//   - only tighter, and by at least max(a tick, trailMinStep of the price);
//   - within min_stop_gap of the mark, that bar's step is skipped (the next bar
//     computes it again);
//   - a move that fails is tried again each round until the next bar.
// The best price since the start comes from the bars' highs (lows for a
// short); a bar that opened before the start counts only by its close. After a
// gap (the manager was down) the bars missed are read in one go, so the trail
// lands where it would have been, in one move.

// trailMinStep is the least part of the price a trail moves the stop by.
const trailMinStep = 0.0005

// trailRefusal is why a trail is not taken here ("" when it is).
func (e *Executor) trailRefusal(tr *orderplan.Trail) string {
	if tr == nil || e.follows() {
		return ""
	}
	return fmt.Sprintf("a trail on %s needs the order manager (it reads the bars and moves the stop); from here, none", e.cfg.Venue)
}

// trailStep starts the plan's trail when its moment comes, and steps it on the
// bars of its timeframe that closed since it last did: p.TrailLevel is then
// where the trail wants the stop, and p.TrailDue that the move is to make.
// changed: p moved (to be written down).
func (e *Executor) trailStep(ctx context.Context, v orderexec.Venue, p *TradePlan, entry float64, readMark func() (float64, error)) (bool, error) {
	tr := p.Trail
	d, ok := orderplan.TimeframeOf(tr.Timeframe)
	if !ok {
		return false, nil
	}
	long := p.Side == orderplan.Long
	changed := false
	if p.TrailFrom.IsZero() {
		start := false
		switch tr.Start {
		case orderplan.TrailNow:
			start = true
		case orderplan.TrailAfterTarget:
			start = p.targetFilled(tr.StartTarget)
		case orderplan.TrailAtPrice:
			m, err := readMark()
			if err != nil {
				return false, fmt.Errorf("the trail: the price could not be read: %w", err)
			}
			lvl := tr.StartLevel(p.Side, entry, p.firstStop(), p.TickSize)
			start = lvl > 0 && ((long && m >= lvl) || (!long && m <= lvl))
		}
		if !start {
			return false, nil
		}
		m, err := readMark()
		if err != nil {
			return false, fmt.Errorf("the trail: the price could not be read: %w", err)
		}
		best := m
		if tr.Start == orderplan.TrailNow && entry > 0 {
			best = betterOf(long, entry, m)
		}
		now := e.now().UTC()
		p.TrailFrom, p.TrailBest, p.TrailChecked = now, best, now.Truncate(d)
		changed = true
		e.logf("orders: %s on %s: started at %g", tr.Text(p.Side), p.Symbol, m)
	}

	r, ok := v.(barReader)
	if !ok {
		return changed, errors.New("this exchange's bars cannot be read: the trail does not step")
	}
	boundary := e.now().UTC().Add(-barSettle).Truncate(d) // the close of the newest closed bar
	if !boundary.After(p.TrailChecked) {
		return changed, nil
	}
	from := p.TrailChecked
	if n := tr.History(); n > 0 {
		if h := boundary.Add(-time.Duration(n) * d); h.Before(from) {
			from = h
		}
	}
	bars, err := r.GetHistoricalCandles(ctx, p.Venue, p.Symbol, from, boundary.Add(-time.Millisecond), types.Timeframe(tr.Timeframe))
	if err != nil {
		return changed, fmt.Errorf("the trail's %s bars: %w", tr.Timeframe, err)
	}
	sort.Slice(bars, func(i, j int) bool { return bars[i].OpenTime.Before(bars[j].OpenTime) })
	var closed []orderplan.Bar
	read := p.TrailChecked
	for _, b := range bars {
		if b == nil || b.CloseTime.After(boundary) {
			continue
		}
		closed = append(closed, orderplan.Bar{High: b.High, Low: b.Low, Close: b.Close})
		if !b.CloseTime.After(p.TrailChecked) {
			continue
		}
		// A new bar since the last step: the best price since the start.
		reach := b.High
		if !long {
			reach = b.Low
		}
		if b.OpenTime.Before(p.TrailFrom) {
			reach = b.Close // part of it was before the start
		}
		if reach > 0 {
			p.TrailBest = betterOf(long, p.TrailBest, reach)
		}
		read = b.CloseTime
	}
	if !read.After(p.TrailChecked) {
		return changed, nil // not served yet: read again next round
	}
	p.TrailChecked = read
	if lvl := tr.Level(p.Side, p.TrailBest, closed, p.TickSize); lvl > 0 {
		p.TrailLevel, p.TrailDue = lvl, true
	}
	return true, nil
}

// betterOf is the better price for the side: the higher for a long.
func betterOf(long bool, a, b float64) float64 {
	if long {
		return math.Max(a, b)
	}
	return math.Min(a, b)
}
