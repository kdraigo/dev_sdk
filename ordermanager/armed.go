package ordermanager

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// Armed entries (wiki roadmap/order_manager_arm_on_close.md). A confirmed
// limit order whose ticket has a bar's close on "arm" (orderplan.OnArm) is
// kept in the plan book with nothing on the exchange. Once a bar of that
// timeframe closes beyond the level, the ticket is checked again
// (orderplan.RecheckArmed: the user's limits and the account now, the price
// not through the stop, the limit resting) and placed like any confirmed limit
// entry, with its stop; from then on it is a resting plan. It ends unplaced at
// its time (7 days at most), when a check fails at its bar, when another order
// opens on the contract, or when the user cancels it (order id "armed:<plan>").

// armedPrefix marks an armed plan where an order id is expected: what a
// cancel names, since nothing of it rests on the exchange.
const armedPrefix = "armed:"

// ArmedOrderID is the id a cancel names for the armed plan planID.
func ArmedOrderID(planID string) string { return armedPrefix + planID }

// ArmedPlanID is the plan an armed order id names (false: not one).
func ArmedPlanID(orderID string) (string, bool) {
	id, ok := strings.CutPrefix(orderID, armedPrefix)
	return id, ok && id != ""
}

// ArmedDoc is what the confirmation of an armed order reports: it is kept,
// and what places it.
type ArmedDoc struct {
	// When is the bar's close that places it, in words.
	When string `json:"when"`
	// Until is when it stops waiting.
	Until time.Time `json:"until"`
}

// ArmedState is one armed entry, for the Chart page and the AI.
type ArmedState struct {
	// ID is what a cancel names ("armed:<plan>"); Plan is the proposal.
	ID      string                `json:"id"`
	Plan    string                `json:"plan"`
	Symbol  string                `json:"symbol"`
	Side    string                `json:"side"` // long or short
	Qty     float64               `json:"qty"`
	Entry   float64               `json:"entry"`
	Stop    float64               `json:"stop"`
	Target  float64               `json:"target,omitempty"`
	Targets []orderplan.TargetLeg `json:"targets,omitempty"`
	// Arm is the bar's close that places it; Until when it stops waiting.
	Arm   orderplan.Condition `json:"arm"`
	Until time.Time           `json:"until"`
	// Conditions are the entry's and the position's, from the placing on.
	Conditions []orderplan.Condition `json:"conditions,omitempty"`
	StopRules  []orderplan.StopRule  `json:"stop_rules,omitempty"`
	Trail      *orderplan.Trail      `json:"trail,omitempty"`
	// Triggered says its bar closed and it is being placed.
	Triggered string `json:"triggered,omitempty"`
}

// armedState is p as the state shows it.
func armedState(p TradePlan) ArmedState {
	s := ArmedState{ID: ArmedOrderID(p.ID), Plan: p.ID, Symbol: symbolKey(p.Symbol), Side: string(p.Side), Qty: p.Qty, Entry: p.Entry,
		Stop: p.Stop, Target: p.Target, Targets: p.Targets, Until: p.Expires, Conditions: orderplan.WithoutArm(p.Conditions),
		StopRules: p.rules(), Trail: p.Trail, Triggered: p.Triggered}
	if p.Ticket != nil {
		s.Arm, _ = p.Ticket.Armed()
	}
	return s
}

// settleArmed reports once more on an armed proposal, which was reported
// "armed" at its confirmation: placed with what reached the exchange, or
// failed when it ended unplaced (bug #112), so what kdraigo shows of it
// (order_list, the website, Telegram) is what the exchange holds. One try: a
// miss leaves kdraigo's view at "armed" and the plan goes on; a kdraigo from
// before this refuses it (409), and nothing more is to do.
func (e *Executor) settleArmed(ctx context.Context, p TradePlan, status string, doc resultDoc) {
	if e.server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := e.server.Report(ctx, p.ID, e.id, status, doc); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == 409 {
			return
		}
		e.logf("orders: kdraigo could not be told what became of the armed entry %s (%s): %v", p.ID, status, err)
	}
}

// armedEnded reports the armed plan p over with nothing placed, for why.
func (e *Executor) armedEnded(ctx context.Context, p TradePlan, why string) {
	e.settleArmed(ctx, p, StatusFailed, resultDoc{Error: "not placed: " + why})
}

// arm keeps a confirmed armed ticket in the book; nothing is placed now.
func (e *Executor) arm(p *Proposal, t orderplan.Ticket) (string, resultDoc) {
	if !e.follows() {
		return StatusFailed, resultDoc{Error: fmt.Sprintf("not kept: an armed entry on %s needs the order manager (it reads the bars and places it)", e.cfg.Venue)}
	}
	cond, _ := t.Armed()
	now := e.now().UTC()
	plan := TradePlan{
		ID: p.ID, Phase: PhaseArmed, Venue: t.Venue, Symbol: t.Symbol, Side: t.Side, Qty: t.Qty, Entry: t.Entry, Stop: t.Stop,
		Target: t.Target, Targets: t.Targets, StopToEntry: t.StopToEntry, TickSize: t.TickSize, StepSize: t.StepSize,
		Placed: now, Expires: orderplan.ArmUntil(t.Conditions, now), Source: "ai-order",
		Conditions: t.Conditions, StopRules: t.StopRules, InitStop: t.Stop, Trail: t.Trail, Ticket: &t,
	}
	startConditions(&plan, orderplan.OnArm, now)
	if err := e.plans.put(plan); err != nil {
		return StatusFailed, resultDoc{Error: "not kept: the plan could not be written down (" + err.Error() + ")"}
	}
	e.logf("orders: armed %s: %s %g %s at %g (stop %g); it will %s, waiting until %s UTC", p.ID, t.Side, t.Qty, t.Symbol, t.Entry, t.Stop,
		cond.Text(), plan.Expires.Format("2006-01-02 15:04"))
	return StatusPlaced, resultDoc{Armed: &ArmedDoc{When: cond.Text(), Until: plan.Expires}}
}

// followArmed does one step for an armed plan: it reads the bars that closed
// since the last round, and places the entry once one closed beyond the
// level, or ends the plan at its time.
func (e *Executor) followArmed(ctx context.Context, v orderexec.Venue, p TradePlan) (bool, error) {
	if p.Ticket == nil {
		e.logf("orders: the armed entry %s on %s has no ticket kept: it ends, nothing placed", p.ID, p.Symbol)
		e.armedEnded(ctx, p, "the order manager kept no ticket of the armed entry")
		return true, e.plans.remove(p.ID)
	}
	if p.Placing {
		return e.recoverArmed(ctx, v, p)
	}
	if p.Triggered == "" {
		cond, _ := p.Ticket.Armed()
		why, moved, err := e.met(ctx, v, &p, orderplan.OnArm)
		if err != nil {
			return false, e.retry(p, err)
		}
		// A bar that closed after the time does not arm it (read late, when
		// this process was down at the time).
		late := why != "" && p.Checked[cond.Timeframe].After(p.Expires)
		if why == "" || late {
			if late || e.now().After(p.Expires) {
				e.logf("orders: the armed entry %s on %s ended at %s UTC: no %s bar closed beyond %g by then; nothing was placed",
					p.ID, p.Symbol, p.Expires.Format("2006-01-02 15:04"), cond.Timeframe, cond.Price)
				e.armedEnded(ctx, p, fmt.Sprintf("the armed entry ended at %s UTC: no %s bar closed beyond %g by then",
					p.Expires.Format("2006-01-02 15:04"), cond.Timeframe, cond.Price))
				return true, e.plans.remove(p.ID)
			}
			if moved {
				return false, e.plans.put(p)
			}
			return false, nil
		}
		p.Triggered = why
		if err := e.plans.put(p); err != nil {
			return false, err
		}
	}
	return e.placeArmed(ctx, v, p)
}

// placeArmed places an armed plan's limit entry with its stop, now that its
// bar closed: checked again on the market and the account now; a failed
// check ends it unplaced.
func (e *Executor) placeArmed(ctx context.Context, v orderexec.Venue, p TradePlan) (bool, error) {
	t := *p.Ticket
	end := func(why string) (bool, error) {
		e.logf("orders: the armed entry %s on %s was NOT placed (%s): %s; it ends", p.ID, p.Symbol, p.Triggered, why)
		e.armedEnded(ctx, p, p.Triggered+", but "+why)
		return true, e.plans.remove(p.ID)
	}
	m, a, err := e.snapshot(ctx, v, t.Venue, t.Symbol)
	if err != nil {
		return false, e.retry(p, fmt.Errorf("%s, but %s could not be read: %w", p.Triggered, e.cfg.Venue, err))
	}
	checks := orderplan.RecheckArmed(t, m, a, e.cfg.Limits.Plan(), e.cfg.PlanTolerance())
	if !orderplan.Passed(checks) {
		return end("the checks at its bar failed: " + strings.ReplaceAll(failedChecks(checks), "\n", "; "))
	}
	if err := e.shared(ctx, v, t.Venue, t.Symbol); err != nil {
		return end(err.Error())
	}
	if msg := e.clearOld(ctx, v, t, a); msg != "" {
		return end(msg)
	}
	p.Placing, p.Tries = true, 0
	if err := e.plans.put(p); err != nil {
		return false, err
	}
	res, err := orderexec.Open(ctx, v, t, e.openOptions(p.Source, "proposal", p.ID))
	if res != nil {
		e.track(ctx, v, t.Venue, t.Symbol, append([]string{res.EntryID, res.StopID, res.TargetID, res.CloseID}, res.TargetIDs...)...)
	}
	if err != nil {
		// Open takes back what it placed when the stop fails (or closes the
		// position): nothing of this plan is left to follow.
		e.logf("orders: KEEP AN EYE ON %s: the armed entry %s could not be placed (%s): %v", p.Symbol, p.ID, p.Triggered, err)
		e.settleArmed(ctx, p, StatusFailed, resultDoc{Result: res, Error: err.Error(), Unprotected: errors.Is(err, orderexec.ErrUnprotected)})
		return true, e.plans.remove(p.ID)
	}
	placed := t
	placed.Conditions = orderplan.WithoutArm(t.Conditions)
	e.rest(ctx, p.ID, p.Source, placed, res)
	if now, ok := e.plans.get(p.ID); !ok || now.Phase == PhaseArmed {
		e.logf("orders: KEEP AN EYE ON %s: the armed entry %s was sent (%s), but it is not followed (entry %q, stop %q)", p.Symbol, p.ID, p.Triggered, res.EntryID, res.StopID)
		e.settleArmed(ctx, p, StatusPlaced, resultDoc{Result: res, Error: "placed, but the order manager does not follow it: keep an eye on " + p.Symbol})
		return true, e.plans.remove(p.ID)
	}
	e.logf("orders: %s: the armed limit entry %s on %s is placed: %s %g at %g, stop %g (id %s)", p.Triggered, p.ID, p.Symbol, t.Side, t.Qty, t.Entry, t.Stop, res.EntryID)
	e.settleArmed(ctx, p, StatusPlaced, resultDoc{Result: res})
	return true, nil
}

// recoverArmed settles an armed plan whose placing began and did not finish
// (this process stopped in between): what rests on the contract decides. The
// entry and its stop both resting are followed as placed; neither, and no
// position, is placed again; anything else is taken back, as an entry never
// rests without its stop.
func (e *Executor) recoverArmed(ctx context.Context, v orderexec.Venue, p TradePlan) (bool, error) {
	t := *p.Ticket
	l, ok := v.(openOrderLister)
	if !ok {
		e.logf("orders: KEEP AN EYE ON %s: the armed entry %s was being placed when this process stopped, and the open orders cannot be read here", p.Symbol, p.ID)
		e.armedEnded(ctx, p, "the armed entry was being placed when the order manager stopped, and what reached the exchange cannot be read: check "+p.Symbol)
		return true, e.plans.remove(p.ID)
	}
	h, _, _, err := orderexec.Holdings(ctx, v, p.Venue, p.Symbol)
	if err != nil {
		return false, e.retry(p, fmt.Errorf("the armed entry was being placed when this process stopped, and %s could not be read: %w", p.Symbol, err))
	}
	open, err := l.ListOpenOrders(ctx, p.Venue, p.Symbol)
	if err != nil {
		return false, e.retry(p, fmt.Errorf("the armed entry was being placed when this process stopped, and the open orders on %s could not be read: %w", p.Symbol, err))
	}
	var entry, stop *types.Order
	for _, o := range open {
		switch {
		case o == nil:
		case !o.ReduceOnly && o.Type == types.OrderTypeLimit && near(o.Price, t.Entry, t.TickSize) && near(o.Quantity, t.Qty, t.StepSize):
			entry = o
		case o.ReduceOnly && isStopOrder(o) && near(o.StopPrice, t.Stop, t.TickSize):
			stop = o
		}
	}
	placed := t
	placed.Conditions = orderplan.WithoutArm(t.Conditions)
	switch {
	case h != nil:
		e.logf("orders: KEEP AN EYE ON %s: the armed entry %s was being placed when this process stopped, and a position is open there now; it is not followed", p.Symbol, p.ID)
		e.armedEnded(ctx, p, "the armed entry was being placed when the order manager stopped, and a position is open on "+p.Symbol+" now: it is not followed, keep an eye on it")
		return true, e.plans.remove(p.ID)
	case entry != nil && stop != nil:
		res := &orderexec.Result{EntryID: entry.ID, StopID: stop.ID}
		e.rest(ctx, p.ID, p.Source, placed, res)
		e.logf("orders: the armed entry %s on %s was placed before this process stopped (entry %s, stop %s): followed from now", p.ID, p.Symbol, entry.ID, stop.ID)
		e.settleArmed(ctx, p, StatusPlaced, resultDoc{Result: res, Recovered: true})
		return true, nil
	case entry == nil && stop == nil:
		p.Placing = false
		e.logf("orders: the armed entry %s on %s was being placed when this process stopped, and nothing reached the exchange: placing it again", p.ID, p.Symbol)
		return e.placeArmed(ctx, v, p)
	}
	for _, o := range []*types.Order{entry, stop} {
		if o == nil {
			continue
		}
		if err := takeBack(ctx, v, p.Venue, p.Symbol, o.ID); err != nil {
			return false, e.retry(p, fmt.Errorf("the armed entry was half placed when this process stopped, and %s could not be taken back: %w", o.ID, err))
		}
		e.track(ctx, v, p.Venue, p.Symbol, o.ID)
	}
	e.logf("orders: the armed entry %s on %s was half placed when this process stopped (entry %t, stop %t): taken back, it ends", p.ID, p.Symbol, entry != nil, stop != nil)
	e.armedEnded(ctx, p, "the armed entry was half placed when the order manager stopped: what reached the exchange was taken back")
	return true, e.plans.remove(p.ID)
}

// near: a and b are the same on a grid of step.
func near(a, b, step float64) bool {
	if step <= 0 {
		return a == b
	}
	return math.Abs(a-b) < step/2
}

// armedResting is the armed plans on pair as entries a cancel can name.
func (e *Executor) armedResting(pair string) []orderplan.Resting {
	if e.plans == nil {
		return nil
	}
	var out []orderplan.Resting
	for _, p := range e.plans.List() {
		if p.Phase == PhaseArmed && symbolKey(p.Symbol) == symbolKey(pair) {
			out = append(out, orderplan.Resting{ID: ArmedOrderID(p.ID), Side: p.Side, Qty: p.Qty, Price: p.Entry})
		}
	}
	return out
}

// disarm ends an armed plan the user cancelled; nothing was placed.
func (e *Executor) disarm(ctx context.Context, orderID string) (*orderexec.ActionResult, error) {
	id, _ := ArmedPlanID(orderID)
	p, ok := e.plans.get(id)
	if !ok || p.Phase != PhaseArmed {
		return nil, fmt.Errorf("no armed entry %s: it was placed or ended already", id)
	}
	if p.Placing {
		return nil, fmt.Errorf("the armed entry %s is being placed now: cancel its limit entry instead", id)
	}
	if err := e.plans.remove(id); err != nil {
		return nil, fmt.Errorf("the armed entry %s could not be removed: %w", id, err)
	}
	e.logf("orders: the armed entry %s on %s was cancelled as asked; nothing had been placed", id, p.Symbol)
	e.armedEnded(ctx, p, "the armed entry was cancelled as you asked, before its bar closed")
	return &orderexec.ActionResult{Cancelled: []string{orderID}, Notes: []string{"it was armed: nothing was on the exchange"}}, nil
}
