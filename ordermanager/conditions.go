package ordermanager

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// The plans' conditions (Milestone 2c): each is checked on the bars of its
// timeframe that closed after the order was placed (after the fill, for a
// condition on the position), read from the exchange once each bar closes.
// A condition met on the entry cancels it; on the position, it closes it at
// market and takes back its exits. Once met, the action is tried again each
// round until it is done, without reading the bars again.

// barSettle is how long after a bar's close it is read: the exchange's last
// trades of the bar are in by then.
const barSettle = 3 * time.Second

// barReader is a venue that reads closed bars (the live adapters).
type barReader interface {
	GetHistoricalCandles(ctx context.Context, exchange, symbol string, from, to time.Time, tf types.Timeframe) ([]*types.Candle, error)
}

// conditionsRefusal is why conditions are not taken here ("" when they are).
func (e *Executor) conditionsRefusal(n int) string {
	if n == 0 || e.follows() {
		return ""
	}
	return fmt.Sprintf("conditions on %s need the order manager (it reads the bars and acts on them); from here, none", e.cfg.Venue)
}

// startConditions sets where each timeframe's bars start counting: the bars
// that closed before now do not count. On the position, the stop rules on a
// bar's close count from now too.
func startConditions(p *TradePlan, applies string, now time.Time) {
	p.Checked = nil
	start := func(tf string) {
		if d, ok := orderplan.TimeframeOf(tf); ok {
			if p.Checked == nil {
				p.Checked = map[string]time.Time{}
			}
			p.Checked[tf] = now.Truncate(d)
		}
	}
	for _, c := range p.Conditions {
		if c.Applies == applies && (c.Kind == orderplan.CloseAbove || c.Kind == orderplan.CloseBelow) {
			start(c.Timeframe)
		}
	}
	if applies == orderplan.OnPosition {
		for _, r := range p.rules() {
			if r.On == orderplan.OnBarClose {
				start(r.Timeframe)
			}
		}
	}
}

// expiryOf is when a resting entry is cancelled: its time condition, or
// limitTTL after it was placed.
func expiryOf(conds []orderplan.Condition, placed time.Time) time.Time {
	for _, c := range conds {
		if c.Kind == orderplan.AtTime && c.Applies == orderplan.OnEntry && !c.At.IsZero() {
			return c.At.UTC()
		}
	}
	return placed.Add(limitTTL)
}

// met reads the bars that closed since the plan's conditions on applies were
// last checked and gives the first condition a close went beyond, in words
// with its bar ("" when none). On the position, the same bars make the stop
// rules waiting for a close due. It records in p how far the bars were read
// (moved: it read further, or a rule became due).
func (e *Executor) met(ctx context.Context, v orderexec.Venue, p *TradePlan, applies string) (why string, moved bool, err error) {
	byTF := map[string][]orderplan.Condition{}
	for _, c := range p.Conditions {
		if c.Applies == applies && (c.Kind == orderplan.CloseAbove || c.Kind == orderplan.CloseBelow) {
			byTF[c.Timeframe] = append(byTF[c.Timeframe], c)
		}
	}
	if applies == orderplan.OnPosition {
		st := p.stopStates()
		for i, r := range p.rules() {
			if r.On == orderplan.OnBarClose && st[i] == "" {
				if _, ok := byTF[r.Timeframe]; !ok {
					byTF[r.Timeframe] = nil
				}
			}
		}
	}
	if len(byTF) == 0 {
		return "", false, nil
	}
	r, ok := v.(barReader)
	if !ok {
		return "", false, errors.New("this exchange's bars cannot be read: the conditions are not checked")
	}
	if p.Checked == nil {
		p.Checked = map[string]time.Time{}
	}
	now := e.now().UTC().Add(-barSettle)
	tfs := make([]string, 0, len(byTF))
	for tf := range byTF {
		tfs = append(tfs, tf)
	}
	sort.Strings(tfs)
	for _, tf := range tfs {
		d, _ := orderplan.TimeframeOf(tf)
		boundary := now.Truncate(d) // the close of the newest closed bar
		last, seen := p.Checked[tf]
		if !seen {
			p.Checked[tf], moved = boundary, true
			continue
		}
		if !boundary.After(last) {
			continue
		}
		bars, err := r.GetHistoricalCandles(ctx, p.Venue, p.Symbol, last, boundary.Add(-time.Millisecond), types.Timeframe(tf))
		if err != nil {
			return "", moved, fmt.Errorf("the %s bars: %w", tf, err)
		}
		sort.Slice(bars, func(i, j int) bool { return bars[i].OpenTime.Before(bars[j].OpenTime) })
		read := last
		for _, b := range bars {
			if b == nil || !b.CloseTime.After(last) || b.CloseTime.After(boundary) {
				continue
			}
			if applies == orderplan.OnPosition && e.closeRulesMet(p, tf, b) {
				moved = true
			}
			for _, c := range byTF[tf] {
				if (c.Kind == orderplan.CloseAbove && b.Close > c.Price) || (c.Kind == orderplan.CloseBelow && b.Close < c.Price) {
					p.Checked[tf] = b.CloseTime
					return fmt.Sprintf("the %s bar closing %s UTC closed at %g (%s)", tf, b.CloseTime.UTC().Format("01-02 15:04"), b.Close, c.Text()), true, nil
				}
			}
			read = b.CloseTime
		}
		// A bar not served yet is read again next round.
		if read.After(last) {
			p.Checked[tf], moved = read, true
		}
	}
	return "", moved, nil
}

// entryCondition cancels a resting entry whose condition was met (now or in
// an earlier round); acted: it did. p is updated and written down.
func (e *Executor) entryCondition(ctx context.Context, v orderexec.Venue, p *TradePlan) (bool, error) {
	if p.Triggered == "" {
		why, moved, err := e.met(ctx, v, p, orderplan.OnEntry)
		if err != nil {
			return false, e.retry(*p, err)
		}
		if why == "" {
			if moved {
				return false, e.plans.put(*p)
			}
			return false, nil
		}
		p.Triggered = why
		if err := e.plans.put(*p); err != nil {
			return false, err
		}
	}
	if err := takeBack(ctx, v, p.Venue, p.Symbol, p.EntryID); err != nil {
		return true, e.retry(*p, fmt.Errorf("%s, but the entry could not be cancelled: %w", p.Triggered, err))
	}
	e.track(ctx, v, p.Venue, p.Symbol, p.EntryID)
	e.logf("orders: the limit entry %s on %s was cancelled as asked: %s; the next round takes its stop back", p.EntryID, p.Symbol, p.Triggered)
	return true, nil
}

// positionCondition closes the position at market once its condition was met
// (now or in an earlier round), and takes back its exits; acted: it did. p is
// updated and written down.
func (e *Executor) positionCondition(ctx context.Context, v orderexec.Venue, p *TradePlan, h *orderplan.Held, exits []*types.Order) (bool, error) {
	if p.Triggered == "" {
		why, moved, err := e.met(ctx, v, p, orderplan.OnPosition)
		if err != nil {
			return false, e.retry(*p, err)
		}
		if why == "" {
			if moved {
				return false, e.plans.put(*p)
			}
			return false, nil
		}
		p.Triggered = why
		if err := e.plans.put(*p); err != nil {
			return false, err
		}
	}
	closing, err := v.PlaceOrder(context.WithoutCancel(ctx), &types.OrderRequest{
		Symbol: p.Symbol, Exchange: p.Venue, Side: exitSide(p.Side), Type: types.OrderTypeMarket, Quantity: h.Qty, ReduceOnly: true,
		Reason: map[string]any{"source": p.Source, "plan": p.ID, "action": "condition"},
	})
	if err != nil || closing == nil {
		if err == nil {
			err = errors.New("no order in the answer")
		}
		return true, e.retry(*p, fmt.Errorf("%s, but the position could not be closed: %w; its stop stays", p.Triggered, err))
	}
	ids := []string{closing.ID}
	for _, x := range exits {
		if err := takeBack(ctx, v, p.Venue, p.Symbol, x.ID); err != nil {
			e.logf("orders: the exit %s on %s could not be taken back (%v): the next round tries again", x.ID, p.Symbol, err)
			continue
		}
		ids = append(ids, x.ID)
	}
	e.track(ctx, v, p.Venue, p.Symbol, ids...)
	e.logf("orders: the position on %s (%g) was closed at market as asked: %s", p.Symbol, h.Qty, p.Triggered)
	// The next round finds it flat and takes back whatever is left.
	p.Tries = 0
	return true, e.plans.put(*p)
}

// hasConditions: the plan has conditions on applies to check on bars.
func (p TradePlan) hasConditions(applies string) bool {
	for _, c := range p.Conditions {
		if c.Applies == applies && (c.Kind == orderplan.CloseAbove || c.Kind == orderplan.CloseBelow) {
			return true
		}
	}
	return false
}
