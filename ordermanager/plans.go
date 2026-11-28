package ordermanager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// Limit entries on a venue that holds no stop on an order (Binance;
// Milestone 2a, wiki roadmap/order_manager_m1.md). The entry rests beside a
// reduce-only stop for its whole size (orderexec Options.Backstop), so it is
// protected from the instant it fills whether or not this process is up. The
// order manager follows each resting entry here: at the fill it places the
// target; when the entry ends unfilled it takes the stop back; past its
// expiry it cancels the entry. The plans are kept in a file, so a restart
// carries on where it stopped.

// limitTTL is how long a limit entry rests unless it fills first.
const limitTTL = 24 * time.Hour

// followEvery is how often the resting entries are read.
const followEvery = 5 * time.Second

// RestingPlan is a limit entry the manager follows.
type RestingPlan struct {
	// ID is the proposal or request the entry came from.
	ID      string         `json:"id"`
	Venue   string         `json:"venue"`
	Symbol  string         `json:"symbol"`
	Side    orderplan.Side `json:"side"`
	EntryID string         `json:"entry_id"`
	StopID  string         `json:"stop_id"`
	Qty     float64        `json:"qty"`
	Entry   float64        `json:"entry"`
	Stop    float64        `json:"stop"`
	Target  float64        `json:"target,omitempty"`
	Placed  time.Time      `json:"placed"`
	Expires time.Time      `json:"expires"`
	// Source annotates the orders: ai-order or manual.
	Source string `json:"source"`
	// Tries counts the failed rounds of the step it is on.
	Tries int `json:"tries,omitempty"`
}

// PlanBook is the resting entries, kept in a file (written on every change).
type PlanBook struct {
	path  string
	mu    sync.Mutex
	plans map[string]RestingPlan
}

// OpenPlanBook reads the book at path (none yet is an empty one).
func OpenPlanBook(path string) (*PlanBook, error) {
	b := &PlanBook{path: path, plans: map[string]RestingPlan{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	var list []RestingPlan
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, p := range list {
		b.plans[p.ID] = p
	}
	return b, nil
}

// List is the resting plans, oldest first.
func (b *PlanBook) List() []RestingPlan {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]RestingPlan, 0, len(b.plans))
	for _, p := range b.plans {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Placed.Before(out[j].Placed) })
	return out
}

func (b *PlanBook) put(p RestingPlan) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.plans[p.ID] = p
	return b.save()
}

func (b *PlanBook) remove(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.plans, id)
	return b.save()
}

func (b *PlanBook) save() error {
	list := make([]RestingPlan, 0, len(b.plans))
	for _, p := range b.plans {
		list = append(list, p)
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.path)
}

// WithPlans gives the executor its book of resting limit entries, which lets
// it take limit entries on a venue that holds no stop on an order: only an
// always-on order manager should (Run follows them).
func (e *Executor) WithPlans(b *PlanBook) *Executor {
	e.plans = b
	return e
}

// takesLimits: this executor places limit entries on its venue.
func (e *Executor) takesLimits() bool {
	return e.cfg.Venue == "bybit_futures" || (e.manager && e.plans != nil)
}

// limitRefusal is why a limit entry is not taken here.
func (e *Executor) limitRefusal() string {
	return fmt.Sprintf("a limit entry on %s needs the order manager (it follows the fill and places the target); from here, enter at market", e.cfg.Venue)
}

// openOptions are Open's options for a ticket from source (ai-order, manual)
// and id.
func (e *Executor) openOptions(source, key, id string) orderexec.Options {
	return orderexec.Options{Reason: map[string]any{"source": source, key: id}, Backstop: e.manager && e.plans != nil && e.cfg.Venue != "bybit_futures"}
}

// rest records a limit entry just placed with its backstop, to follow.
func (e *Executor) rest(id, source string, t orderplan.Ticket, res *orderexec.Result) {
	if e.plans == nil || res == nil || res.EntryID == "" || t.EntryType != orderplan.AtLimit || e.cfg.Venue == "bybit_futures" {
		return
	}
	now := e.now().UTC()
	p := RestingPlan{
		ID: id, Venue: t.Venue, Symbol: t.Symbol, Side: t.Side, EntryID: res.EntryID, StopID: res.StopID,
		Qty: t.Qty, Entry: t.Entry, Stop: t.Stop, Target: t.Target, Placed: now, Expires: now.Add(limitTTL), Source: source,
	}
	if err := e.plans.put(p); err != nil {
		e.logf("orders: KEEP AN EYE ON %s: the resting entry %s could not be written down (%v); its stop rests, its target is not placed by itself", t.Symbol, res.EntryID, err)
	}
}

// runPlans follows the resting limit entries until ctx ends.
func (e *Executor) runPlans(ctx context.Context) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.FollowPlans(ctx)
		}
	}
}

// FollowPlans reads each resting limit entry once and does what its state
// asks.
func (e *Executor) FollowPlans(ctx context.Context) {
	if e.plans == nil {
		return
	}
	for _, p := range e.plans.List() {
		e.place.Lock()
		changed, err := e.follow(ctx, p)
		e.place.Unlock()
		var again *retrying
		if err != nil && (!errors.As(err, &again) || again.n == 1 || again.n%60 == 0) {
			e.logf("orders: following the limit entry %s on %s: %v", p.EntryID, p.Symbol, err)
		}
		if changed {
			e.ReportState(ctx)
		}
	}
}

// noPositionTries is how many rounds a filled entry waits for its position
// to show before it is taken as closed already (by its stop, or by hand).
const noPositionTries = 6

// retrying is a step to try again next round, the n-th time (logged the
// first time, then every 60th).
type retrying struct {
	n   int
	err error
}

func (r *retrying) Error() string { return r.err.Error() }
func (r *retrying) Unwrap() error { return r.err }

// retry counts a failed step of the plan, kept to try again.
func (e *Executor) retry(p RestingPlan, err error) error {
	p.Tries++
	if perr := e.plans.put(p); perr != nil {
		e.logf("orders: the resting plan %s could not be written down: %v", p.ID, perr)
	}
	return &retrying{n: p.Tries, err: err}
}

// gone: the order no longer rests (filled, cancelled or refused).
func gone(s types.OrderStatus) bool {
	return s == types.OrderStatusFilled || s == types.OrderStatusCanceled || s == types.OrderStatusRejected
}

// takeBack cancels an order of a plan; one that no longer rests is done.
func takeBack(ctx context.Context, v orderexec.Venue, venue, symbol, id string) error {
	err := v.CancelOrder(ctx, venue, symbol, id)
	if err == nil || errors.Is(err, types.ErrOrderClosed) {
		return nil
	}
	// The venue may say so only as a failure (Binance, for a conditional
	// order that fired or was cancelled).
	if o, gerr := v.GetOrder(ctx, venue, symbol, id); gerr == nil && o != nil && gone(o.Status) {
		return nil
	}
	return err
}

// follow does one step for one resting entry; changed: something moved.
func (e *Executor) follow(ctx context.Context, p RestingPlan) (bool, error) {
	v, err := e.venues(ctx, p.Symbol)
	if err != nil {
		return false, err
	}
	o, err := v.GetOrder(ctx, p.Venue, p.Symbol, p.EntryID)
	if err != nil {
		return false, err
	}
	reason := map[string]any{"source": p.Source, "plan": p.ID}
	switch o.Status {
	case types.OrderStatusFilled:
		filled := o.FilledQty
		if filled == 0 {
			filled = o.Quantity
		}
		return e.filled(ctx, v, p, filled, o.AveragePrice, reason)
	case types.OrderStatusCanceled, types.OrderStatusRejected: // the adapters read EXPIRED as CANCELED
		if o.FilledQty > 0 {
			return e.filled(ctx, v, p, o.FilledQty, o.AveragePrice, reason)
		}
		// Ended with nothing filled: its stop guards nothing now.
		if p.StopID != "" {
			if err := takeBack(ctx, v, p.Venue, p.Symbol, p.StopID); err != nil {
				return false, e.retry(p, fmt.Errorf("the entry ended unfilled but its stop %s could not be taken back: %w", p.StopID, err))
			}
			e.track(ctx, v, p.Venue, p.Symbol, p.StopID)
		}
		e.logf("orders: the limit entry %s on %s ended %s unfilled; its stop was taken back", p.EntryID, p.Symbol, o.Status)
		return true, e.plans.remove(p.ID)
	}
	// Still resting. An entry never rests without its stop: a stop that
	// fired (after a partial fill) or was cancelled by hand takes the entry
	// with it, and the next round settles what filled.
	if p.StopID != "" {
		if st, err := v.GetOrder(ctx, p.Venue, p.Symbol, p.StopID); err == nil && st != nil && gone(st.Status) {
			if err := takeBack(ctx, v, p.Venue, p.Symbol, p.EntryID); err != nil {
				return false, e.retry(p, fmt.Errorf("its stop %s is gone (%s) and the entry could not be cancelled: %w", p.StopID, st.Status, err))
			}
			e.track(ctx, v, p.Venue, p.Symbol, p.EntryID, p.StopID)
			e.logf("orders: the stop of the limit entry %s on %s is gone (%s): the entry was cancelled, as it never rests without its stop", p.EntryID, p.Symbol, st.Status)
			return true, nil
		}
	}
	if e.now().After(p.Expires) {
		if err := takeBack(ctx, v, p.Venue, p.Symbol, p.EntryID); err != nil {
			return false, e.retry(p, fmt.Errorf("the entry expired but could not be cancelled: %w", err))
		}
		e.track(ctx, v, p.Venue, p.Symbol, p.EntryID)
		e.logf("orders: the limit entry %s on %s expired (%s): cancelled; the next round takes its stop back", p.EntryID, p.Symbol, p.Expires.Format(time.RFC3339))
		return true, nil
	}
	return false, nil
}

// filled places the target for what filled (the stop rests since the entry
// was placed) and stops following the entry. A position closed already (by
// its stop, or by hand) gets no target.
func (e *Executor) filled(ctx context.Context, v orderexec.Venue, p RestingPlan, qty, avg float64, reason map[string]any) (bool, error) {
	h, _, _, err := orderexec.Holdings(ctx, v, p.Venue, p.Symbol)
	if err != nil {
		return false, e.retry(p, fmt.Errorf("filled %g at %g; its stop rests, but the position could not be read (%v): trying again", qty, avg, err))
	}
	if h == nil {
		closed := false
		if p.StopID != "" {
			if st, err := v.GetOrder(ctx, p.Venue, p.Symbol, p.StopID); err == nil && st != nil && st.Status == types.OrderStatusFilled {
				closed = true
			}
		}
		if !closed && p.Tries < noPositionTries {
			return false, e.retry(p, fmt.Errorf("filled %g at %g, but no position shows yet: reading again", qty, avg))
		}
		e.track(ctx, v, p.Venue, p.Symbol, p.EntryID, p.StopID)
		e.logf("orders: the limit entry %s on %s filled %g at %g, and no position is open now (closed by its stop or by hand): no target placed", p.EntryID, p.Symbol, qty, avg)
		return true, e.plans.remove(p.ID)
	}
	if p.Target > 0 && qty > 0 {
		exit := types.OrderSideSell
		if p.Side == orderplan.Short {
			exit = types.OrderSideBuy
		}
		target, err := v.PlaceOrder(context.WithoutCancel(ctx), &types.OrderRequest{
			Symbol: p.Symbol, Exchange: p.Venue, Side: exit, Type: types.OrderTypeTakeProfitLimit, Price: p.Target, Quantity: min(qty, h.Qty), ReduceOnly: true, Reason: reason,
		})
		if err != nil {
			// Kept to try again next round: the stop protects meanwhile.
			return false, e.retry(p, fmt.Errorf("filled %g at %g; its stop rests, but the target could not be placed (%v): trying again", qty, avg, err))
		}
		e.track(ctx, v, p.Venue, p.Symbol, p.EntryID, target.ID)
		e.logf("orders: the limit entry %s on %s filled %g at %g: target %s placed at %g", p.EntryID, p.Symbol, qty, avg, target.ID, p.Target)
	} else {
		e.track(ctx, v, p.Venue, p.Symbol, p.EntryID)
		e.logf("orders: the limit entry %s on %s filled %g at %g", p.EntryID, p.Symbol, qty, avg)
	}
	return true, e.plans.remove(p.ID)
}
