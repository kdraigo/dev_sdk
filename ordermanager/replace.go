package ordermanager

import (
	"context"
	"errors"
	"fmt"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// Replacing an entry (F3, wiki roadmap/agent_feedback_2026_12_18.md): an
// order may name a resting or armed entry on its contract that it takes the
// place of. The user confirms once; the order manager checks the new order
// first (a refusal leaves the old one where it is), then cancels the old one
// (or ends it, armed), and places the new one only if the old one filled
// nothing.

// replaceable is the entry a new order on pair may replace: a limit entry
// resting on the exchange that AI orders placed, or one of this manager's
// armed entries.
func (e *Executor) replaceable(ctx context.Context, v orderexec.Venue, venue, pair, id string) (*orderplan.Replaced, error) {
	_, resting, _, err := orderexec.Holdings(ctx, v, venue, pair)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", e.cfg.Venue, err)
	}
	r, err := pickResting(append(resting, e.armedResting(pair)...), id, pair)
	if err != nil {
		return nil, fmt.Errorf("replaces: %w", err)
	}
	planID, armed := ArmedPlanID(r.ID)
	if armed {
		if p, ok := e.armedPlan(planID); !ok || p.Placing {
			return nil, fmt.Errorf("replaces: the armed entry %s is being placed now: replace its limit entry once it rests", r.ID)
		}
	} else {
		mem, err := e.memory()
		if err != nil {
			return nil, err
		}
		if mem != nil && !mem.OwnsOrder(r.ID) {
			return nil, fmt.Errorf("replaces: this computer did not place the order %s on %s: AI orders replace only what they placed", r.ID, pair)
		}
	}
	return &orderplan.Replaced{ID: r.ID, Side: r.Side, Qty: r.Qty, Price: r.Price, Armed: armed}, nil
}

// freedMargin is the margin cancelling r gives back: a resting limit holds
// its own; an armed entry holds nothing.
func (e *Executor) freedMargin(r orderplan.Replaced) float64 {
	if r.Armed || e.cfg.Limits.Leverage <= 0 {
		return 0
	}
	return r.Qty * r.Price / e.cfg.Limits.Leverage
}

// armedPlan is the armed plan with this id, if the book holds one.
func (e *Executor) armedPlan(id string) (TradePlan, bool) {
	if e.plans == nil {
		return TradePlan{}, false
	}
	p, ok := e.plans.get(id)
	return p, ok && p.Phase == PhaseArmed && p.Ticket != nil
}

// replacedOf is the entry a confirmed proposal replaces, "" for none.
func replacedOf(p *Proposal) string {
	if p.IsAction() {
		return ""
	}
	t, err := p.OpenTicket()
	if err != nil || t.Replaces == nil {
		return ""
	}
	return t.Replaces.ID
}

// replaceConfirmed places a confirmed order that replaces an entry.
func (e *Executor) replaceConfirmed(ctx context.Context, p *Proposal, t orderplan.Ticket) (string, resultDoc) {
	old := *t.Replaces
	stays := fmt.Sprintf("; the entry it replaces, %s, stays", old.ID)
	_, armed := t.Armed()
	var v orderexec.Venue
	if !armed || !old.Armed {
		var err error
		if v, err = e.venues(ctx, t.Symbol); err != nil {
			return StatusFailed, resultDoc{Error: fmt.Sprintf("not placed: %s: %v%s", e.cfg.Venue, err, stays)}
		}
	}
	if armed {
		// Nothing of the new one goes to the exchange now: its bar places it,
		// checked again then.
		if !e.follows() {
			return StatusFailed, resultDoc{Error: fmt.Sprintf("not kept: an armed entry on %s needs the order manager (it reads the bars and places it)%s", e.cfg.Venue, stays)}
		}
		if err := e.journal.Started(p.ID, t.Hash); err != nil {
			return StatusFailed, resultDoc{Error: "not placed: the local journal could not be written (" + err.Error() + ")" + stays}
		}
		if msg := e.removeReplaced(ctx, v, t, p.ID); msg != "" {
			return StatusFailed, resultDoc{Error: "not placed: " + msg}
		}
		status, doc := e.arm(p, t)
		doc.Replaced = old.ID
		if status != StatusPlaced {
			doc.Error += fmt.Sprintf(" (the entry it replaces, %s, was cancelled)", old.ID)
		}
		return status, doc
	}

	m, a, err := e.snapshot(ctx, v, t.Venue, t.Symbol)
	if err != nil {
		return StatusFailed, resultDoc{Error: fmt.Sprintf("not placed: %s: %v%s", e.cfg.Venue, err, stays)}
	}
	a.Available += e.freedMargin(old)
	checks := orderplan.Recheck(t, m, a, e.cfg.Limits.Plan(), e.cfg.PlanTolerance())
	if !orderplan.Passed(checks) {
		return StatusFailed, resultDoc{Error: "not placed: the market or the account changed since it was confirmed" + stays, Checks: checks}
	}
	if err := e.shared(ctx, v, t.Venue, t.Symbol); err != nil {
		return StatusFailed, resultDoc{Error: "not placed: " + err.Error() + stays}
	}
	// Written down before the old one goes: a restart in between looks at
	// the exchange instead of doing either again.
	if err := e.journal.StartedOpen(p.ID, t.Hash); err != nil {
		return StatusFailed, resultDoc{Error: "not placed: the local journal could not be written (" + err.Error() + ")" + stays}
	}
	if msg := e.removeReplaced(ctx, v, t, p.ID); msg != "" {
		return StatusFailed, resultDoc{Error: "not placed: " + msg}
	}
	gone := fmt.Sprintf(" (the entry it replaces, %s, was cancelled)", old.ID)
	if _, a, err = e.snapshot(ctx, v, t.Venue, t.Symbol); err != nil {
		return StatusFailed, resultDoc{Replaced: old.ID, Error: fmt.Sprintf("not placed: %s: %v%s", e.cfg.Venue, err, gone)}
	}
	if msg := e.clearOld(ctx, v, t, a); msg != "" {
		return StatusFailed, resultDoc{Replaced: old.ID, Error: msg + gone}
	}
	status, doc := e.open(ctx, p, t, v)
	doc.Replaced = old.ID
	if status != StatusPlaced {
		doc.Error += gone
	}
	return status, doc
}

// removeReplaced takes the replaced entry away: an armed one ends; a resting
// one is cancelled, and must have filled nothing (a part filled is a
// position, followed with its stop, and the new order is not placed). It
// returns why not, "" once it is gone.
func (e *Executor) removeReplaced(ctx context.Context, v orderexec.Venue, t orderplan.Ticket, by string) string {
	old := *t.Replaces
	if planID, armed := ArmedPlanID(old.ID); armed {
		pl, ok := e.armedPlan(planID)
		if !ok {
			return fmt.Sprintf("the armed entry it replaces, %s, was placed or ended since this was confirmed: nothing new was placed", old.ID)
		}
		if pl.Placing {
			return fmt.Sprintf("the armed entry it replaces, %s, is being placed now: nothing new was placed", old.ID)
		}
		if err := e.plans.remove(planID); err != nil {
			return fmt.Sprintf("the armed entry it replaces, %s, could not be removed (%v): it stays, and nothing new was placed", old.ID, err)
		}
		e.logf("orders: the armed entry %s on %s ends: replaced by %s", planID, pl.Symbol, by)
		e.armedEnded(ctx, pl, "it was replaced by the order "+by+", as you confirmed")
		return ""
	}

	err := v.CancelOrder(ctx, t.Venue, t.Symbol, old.ID)
	if err != nil && !errors.Is(err, types.ErrOrderClosed) && !gone(statusOf(ctx, v, t.Venue, t.Symbol, old.ID)) {
		return fmt.Sprintf("the entry it replaces, %s, could not be cancelled (%v): it stays, and nothing new was placed", old.ID, err)
	}
	e.track(ctx, v, t.Venue, t.Symbol, old.ID)
	o, err := v.GetOrder(ctx, t.Venue, t.Symbol, old.ID)
	if err != nil || o == nil {
		return fmt.Sprintf("the entry it replaces, %s, was cancelled but could not be read back (%v): nothing new was placed; check %s on the exchange", old.ID, err, t.Symbol)
	}
	if o.Status == types.OrderStatusFilled || o.FilledQty > 0 {
		filled := o.FilledQty
		if filled == 0 {
			filled = o.Quantity
		}
		return fmt.Sprintf("the entry it replaces, %s, filled %g before it was cancelled: that position is followed with its stop, and nothing new was placed", old.ID, filled)
	}
	if !gone(o.Status) {
		return fmt.Sprintf("the entry it replaces, %s, still shows %s after its cancel: nothing new was placed; check %s on the exchange", old.ID, o.Status, t.Symbol)
	}
	// Unfilled: its plan ends, and its stop is taken back (clearOld takes
	// back any exit left before the new order).
	if e.plans != nil {
		for _, pl := range e.plans.List() {
			if pl.Phase != "" || pl.EntryID != old.ID {
				continue
			}
			if pl.StopID != "" {
				if err := takeBack(ctx, v, pl.Venue, pl.Symbol, pl.StopID); err != nil {
					e.logf("orders: the stop %s of the replaced entry %s could not be taken back yet (%v)", pl.StopID, old.ID, err)
				} else {
					e.track(ctx, v, pl.Venue, pl.Symbol, pl.StopID)
				}
			}
			if err := e.plans.remove(pl.ID); err != nil {
				e.logf("orders: the plan %s of the replaced entry %s could not be removed: %v", pl.ID, old.ID, err)
			}
		}
	}
	e.logf("orders: the entry %s on %s was cancelled unfilled: replaced by %s", old.ID, t.Symbol, by)
	return ""
}
