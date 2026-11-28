package ordermanager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// What the order manager follows on a venue that holds no stop or target on
// an order (Binance; wiki roadmap/order_manager_m1.md, Milestone 2):
//
//   - A limit entry (2a) rests beside a reduce-only stop for its whole size
//     (orderexec Options.Backstop), so it is protected from the instant it
//     fills whether or not this process is up. At the fill the manager
//     places the targets; when the entry ends unfilled it takes the stop
//     back; when the stop is gone it cancels the entry; past its expiry it
//     cancels the entry.
//   - An open position it placed (2b) is followed until it is closed: with
//     several targets, once the first fills the stop moves to the entry
//     (StopToEntry); a target that could not be placed is placed again; and
//     when the position is closed, by its stop, its last target or by hand,
//     whatever still rests on the contract is cancelled (the exchange does
//     not cancel one exit when the other fills).
//
// The plans are kept in a file, so a restart carries on where it stopped.

// limitTTL is how long a limit entry rests unless it fills first.
const limitTTL = 24 * time.Hour

// followEvery is how often the plans are read.
const followEvery = 5 * time.Second

// PhaseOpen is a plan whose entry filled: its position is followed.
const PhaseOpen = "open"

// TradePlan is an entry and the position it opens, followed by the manager.
type TradePlan struct {
	// ID is the proposal or request the entry came from.
	ID     string         `json:"id"`
	Venue  string         `json:"venue"`
	Symbol string         `json:"symbol"`
	Side   orderplan.Side `json:"side"`
	// Phase is "" while the limit entry rests, PhaseOpen once it filled.
	Phase   string  `json:"phase,omitempty"`
	EntryID string  `json:"entry_id"`
	StopID  string  `json:"stop_id"`
	Qty     float64 `json:"qty"`
	Entry   float64 `json:"entry"`
	Stop    float64 `json:"stop"`
	Target  float64 `json:"target,omitempty"`
	// Targets are several targets (Target is then the last); none with one.
	Targets     []orderplan.TargetLeg `json:"targets,omitempty"`
	StopToEntry bool                  `json:"stop_to_entry,omitempty"`
	TickSize    float64               `json:"tick_size,omitempty"`
	StepSize    float64               `json:"step_size,omitempty"`
	Placed      time.Time             `json:"placed"`
	Expires     time.Time             `json:"expires"`
	// Source annotates the orders: ai-order or manual.
	Source string `json:"source"`

	// Once open: what filled and at what price, the target orders (one per
	// leg, "" while not placed), the ones that filled, and whether the stop
	// was moved to the entry.
	Filled    float64  `json:"filled,omitempty"`
	AvgEntry  float64  `json:"avg_entry,omitempty"`
	TargetIDs []string `json:"target_ids,omitempty"`
	Done      []string `json:"done,omitempty"`
	StopMoved bool     `json:"stop_moved,omitempty"`

	// Conditions are checked on closed bars (Milestone 2c); Checked is, per
	// timeframe, the close of the last bar read; Triggered says which was
	// met, while its action is not done yet.
	Conditions []orderplan.Condition `json:"conditions,omitempty"`
	Checked    map[string]time.Time  `json:"checked,omitempty"`
	Triggered  string                `json:"triggered,omitempty"`

	// Tries counts the failed rounds of the step it is on.
	Tries int `json:"tries,omitempty"`
}

// legs are the plan's targets: several, its one target, or none.
func (p TradePlan) legs() []orderplan.TargetLeg {
	if len(p.Targets) >= 2 {
		return p.Targets
	}
	if p.Target > 0 {
		return []orderplan.TargetLeg{{Price: p.Target, Fraction: 1}}
	}
	return nil
}

func (p TradePlan) done(id string) bool {
	for _, d := range p.Done {
		if d == id {
			return true
		}
	}
	return false
}

// allTargetsFilled: every target was placed and filled.
func (p TradePlan) allTargetsFilled() bool {
	if len(p.TargetIDs) == 0 {
		return false
	}
	for _, id := range p.TargetIDs {
		if id == "" || !p.done(id) {
			return false
		}
	}
	return true
}

// PlanBook is the followed plans, kept in a file (written on every change).
type PlanBook struct {
	path  string
	mu    sync.Mutex
	plans map[string]TradePlan
}

// OpenPlanBook reads the book at path (none yet is an empty one).
func OpenPlanBook(path string) (*PlanBook, error) {
	b := &PlanBook{path: path, plans: map[string]TradePlan{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	var list []TradePlan
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, p := range list {
		b.plans[p.ID] = p
	}
	return b, nil
}

// List is the plans, oldest first.
func (b *PlanBook) List() []TradePlan {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]TradePlan, 0, len(b.plans))
	for _, p := range b.plans {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Placed.Before(out[j].Placed) })
	return out
}

func (b *PlanBook) put(p TradePlan) error {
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
	list := make([]TradePlan, 0, len(b.plans))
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

// WithPlans gives the executor its book of followed plans, which lets it take
// limit entries and several targets on a venue that holds no stop or target
// on an order: only an always-on order manager should (Run follows them).
func (e *Executor) WithPlans(b *PlanBook) *Executor {
	e.plans = b
	return e
}

// follows: this executor follows what it places (an order manager with its
// book, on a venue that holds no stop on an order).
func (e *Executor) follows() bool {
	return e.manager && e.plans != nil && e.cfg.Venue != "bybit_futures"
}

// takesLimits: this executor places limit entries on its venue.
func (e *Executor) takesLimits() bool {
	return e.cfg.Venue == "bybit_futures" || e.follows()
}

// limitRefusal is why a limit entry is not taken here.
func (e *Executor) limitRefusal() string {
	return fmt.Sprintf("a limit entry on %s needs the order manager (it follows the fill and places the target); from here, enter at market", e.cfg.Venue)
}

// targetsRefusal is why several targets are not taken here ("" when they
// are).
func (e *Executor) targetsRefusal(n int) string {
	if n < 2 || e.follows() {
		return ""
	}
	return fmt.Sprintf("several targets on %s need the order manager (it follows them and moves the stop); from here, one target", e.cfg.Venue)
}

// openOptions are Open's options for a ticket from source (ai-order, manual)
// and id.
func (e *Executor) openOptions(source, key, id string) orderexec.Options {
	return orderexec.Options{Reason: map[string]any{"source": source, key: id}, Backstop: e.follows()}
}

// rest records what was just placed, to follow: a limit entry resting with
// its backstop, or an open position with its stop.
func (e *Executor) rest(id, source string, t orderplan.Ticket, res *orderexec.Result) {
	if !e.follows() || res == nil || res.EntryID == "" || res.Flattened || res.StopID == "" {
		return
	}
	now := e.now().UTC()
	p := TradePlan{
		ID: id, Venue: t.Venue, Symbol: t.Symbol, Side: t.Side, EntryID: res.EntryID, StopID: res.StopID,
		Qty: t.Qty, Entry: t.Entry, Stop: t.Stop, Target: t.Target, Targets: t.Targets, StopToEntry: t.StopToEntry,
		TickSize: t.TickSize, StepSize: t.StepSize, Placed: now, Expires: expiryOf(t.Conditions, now), Source: source,
		Conditions: t.Conditions,
	}
	startConditions(&p, orderplan.OnEntry, now)
	if t.EntryType != orderplan.AtLimit {
		startConditions(&p, orderplan.OnPosition, now)
		if res.Filled <= 0 {
			return
		}
		p.Phase, p.Filled, p.AvgEntry = PhaseOpen, res.Filled, res.AvgPrice
		switch {
		case len(res.TargetIDs) > 0:
			p.TargetIDs = res.TargetIDs
		case res.TargetID != "":
			p.TargetIDs = []string{res.TargetID}
		}
	}
	// A new position on the contract was let through only with nothing open
	// there: a plan still following an earlier one is over (it must not take
	// the new position for its own).
	for _, old := range e.plans.List() {
		if old.ID != p.ID && symbolKey(old.Symbol) == symbolKey(p.Symbol) {
			e.logf("orders: the earlier plan %s on %s ends: a new position opened there", old.ID, p.Symbol)
			_ = e.plans.remove(old.ID)
		}
	}
	if err := e.plans.put(p); err != nil {
		e.logf("orders: KEEP AN EYE ON %s: the plan of %s could not be written down (%v); its stop rests, but the manager does not follow it", t.Symbol, res.EntryID, err)
	}
}

// runPlans follows the plans until ctx ends.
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

// FollowPlans reads each plan once and does what its state asks.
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
			e.logf("orders: following %s on %s (entry %s): %v", p.ID, p.Symbol, p.EntryID, err)
		}
		if changed {
			e.ReportState(ctx)
		}
	}
}

// noPositionTries is how many rounds a plan waits for its position to show
// (or to be gone for sure) before it is taken as closed.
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
func (e *Executor) retry(p TradePlan, err error) error {
	p.Tries++
	if perr := e.plans.put(p); perr != nil {
		e.logf("orders: the plan %s could not be written down: %v", p.ID, perr)
	}
	return &retrying{n: p.Tries, err: err}
}

// gone: the order no longer rests (filled, cancelled or refused).
func gone(s types.OrderStatus) bool {
	return s == types.OrderStatusFilled || s == types.OrderStatusCanceled || s == types.OrderStatusRejected
}

// statusOf reads an order's status ("" when it cannot be read).
func statusOf(ctx context.Context, v orderexec.Venue, venue, symbol, id string) types.OrderStatus {
	if id == "" {
		return ""
	}
	o, err := v.GetOrder(ctx, venue, symbol, id)
	if err != nil || o == nil {
		return ""
	}
	return o.Status
}

// takeBack cancels an order of a plan; one that no longer rests is done.
func takeBack(ctx context.Context, v orderexec.Venue, venue, symbol, id string) error {
	err := v.CancelOrder(ctx, venue, symbol, id)
	if err == nil || errors.Is(err, types.ErrOrderClosed) {
		return nil
	}
	// The venue may say so only as a failure (Binance, for a conditional
	// order that fired or was cancelled).
	if gone(statusOf(ctx, v, venue, symbol, id)) {
		return nil
	}
	return err
}

func exitSide(s orderplan.Side) types.OrderSide {
	if s == orderplan.Short {
		return types.OrderSideBuy
	}
	return types.OrderSideSell
}

func isStopOrder(o *types.Order) bool {
	return o.Type == types.OrderTypeStopLoss || o.Type == types.OrderTypeStopLossLimit
}

func hasStop(exits []*types.Order) bool {
	for _, x := range exits {
		if isStopOrder(x) {
			return true
		}
	}
	return false
}

// follow does one step for one plan; changed: something moved.
func (e *Executor) follow(ctx context.Context, p TradePlan) (bool, error) {
	v, err := e.venues(ctx, p.Symbol)
	if err != nil {
		return false, err
	}
	if p.Phase == PhaseOpen {
		return e.followOpen(ctx, v, p)
	}
	o, err := v.GetOrder(ctx, p.Venue, p.Symbol, p.EntryID)
	if err != nil {
		return false, err
	}
	switch o.Status {
	case types.OrderStatusFilled:
		filled := o.FilledQty
		if filled == 0 {
			filled = o.Quantity
		}
		return e.opened(ctx, v, p, filled, o.AveragePrice)
	case types.OrderStatusCanceled, types.OrderStatusRejected: // the adapters read EXPIRED as CANCELED
		if o.FilledQty > 0 {
			return e.opened(ctx, v, p, o.FilledQty, o.AveragePrice)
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
	if st := statusOf(ctx, v, p.Venue, p.Symbol, p.StopID); gone(st) {
		if err := takeBack(ctx, v, p.Venue, p.Symbol, p.EntryID); err != nil {
			return false, e.retry(p, fmt.Errorf("its stop %s is gone (%s) and the entry could not be cancelled: %w", p.StopID, st, err))
		}
		e.track(ctx, v, p.Venue, p.Symbol, p.EntryID, p.StopID)
		e.logf("orders: the stop of the limit entry %s on %s is gone (%s): the entry was cancelled, as it never rests without its stop", p.EntryID, p.Symbol, st)
		return true, nil
	}
	if p.Triggered != "" || p.hasConditions(orderplan.OnEntry) {
		if acted, err := e.entryCondition(ctx, v, &p); acted || err != nil {
			return acted, err
		}
	}
	if e.now().After(p.Expires) {
		if err := takeBack(ctx, v, p.Venue, p.Symbol, p.EntryID); err != nil {
			return false, e.retry(p, fmt.Errorf("the entry expired but could not be cancelled: %w", err))
		}
		e.track(ctx, v, p.Venue, p.Symbol, p.EntryID)
		e.logf("orders: the limit entry %s on %s was cancelled at %s, as asked (unfilled); the next round takes its stop back", p.EntryID, p.Symbol, p.Expires.UTC().Format(time.RFC3339))
		return true, nil
	}
	return false, nil
}

// opened turns a filled limit entry into an open position: the targets are
// placed for what filled (the stop rests since the entry was placed), and the
// position is followed from now on. A position closed already (by its stop,
// or by hand) gets no target.
func (e *Executor) opened(ctx context.Context, v orderexec.Venue, p TradePlan, qty, avg float64) (bool, error) {
	h, _, _, err := orderexec.Holdings(ctx, v, p.Venue, p.Symbol)
	if err != nil {
		return false, e.retry(p, fmt.Errorf("filled %g at %g; its stop rests, but the position could not be read (%v): trying again", qty, avg, err))
	}
	if h == nil {
		closed := statusOf(ctx, v, p.Venue, p.Symbol, p.StopID) == types.OrderStatusFilled
		if !closed && p.Tries < noPositionTries {
			return false, e.retry(p, fmt.Errorf("filled %g at %g, but no position shows yet: reading again", qty, avg))
		}
		e.track(ctx, v, p.Venue, p.Symbol, p.EntryID, p.StopID)
		e.logf("orders: the limit entry %s on %s filled %g at %g, and no position is open now (closed by its stop or by hand): no target placed", p.EntryID, p.Symbol, qty, avg)
		return true, e.plans.remove(p.ID)
	}
	p.Phase, p.Filled, p.AvgEntry, p.Tries = PhaseOpen, math.Min(qty, h.Qty), avg, 0
	p.TargetIDs = make([]string, len(p.legs()))
	// The entry's conditions are over; the position's count from the fill.
	p.Triggered = ""
	startConditions(&p, orderplan.OnPosition, e.now().UTC())
	if err := e.plans.put(p); err != nil {
		return false, fmt.Errorf("filled %g at %g; the plan could not be written down: %w", qty, avg, err)
	}
	e.track(ctx, v, p.Venue, p.Symbol, p.EntryID)
	err = e.placeTargets(ctx, v, &p)
	e.logf("orders: the limit entry %s on %s filled %g at %g: %s", p.EntryID, p.Symbol, p.Filled, avg, targetsText(p))
	return true, err
}

// placeTargets places the plan's targets not placed yet, and writes down what
// was placed.
func (e *Executor) placeTargets(ctx context.Context, v orderexec.Venue, p *TradePlan) error {
	legs := p.legs()
	if len(legs) == 0 {
		return nil
	}
	ids, failed := orderexec.PlaceTargets(context.WithoutCancel(ctx), v, p.Venue, p.Symbol, exitSide(p.Side), legs, p.TargetIDs, p.Filled, p.StepSize,
		map[string]any{"source": p.Source, "plan": p.ID})
	p.TargetIDs = ids
	e.track(ctx, v, p.Venue, p.Symbol, ids...)
	if failed != nil {
		return e.retry(*p, failed)
	}
	p.Tries = 0
	return e.plans.put(*p)
}

func targetsText(p TradePlan) string {
	placed := 0
	for _, id := range p.TargetIDs {
		if id != "" {
			placed++
		}
	}
	switch n := len(p.legs()); {
	case n == 0:
		return "no target asked"
	case n == 1 && placed == 1:
		return fmt.Sprintf("target %s placed at %g", p.TargetIDs[0], p.Target)
	default:
		return fmt.Sprintf("%d of %d targets placed", placed, n)
	}
}

// followOpen does one step for an open position: what its targets did, the
// stop to the entry after the first, the targets not placed yet, and once the
// position is closed, the exits left resting.
func (e *Executor) followOpen(ctx context.Context, v orderexec.Venue, p TradePlan) (bool, error) {
	h, _, exits, err := orderexec.Holdings(ctx, v, p.Venue, p.Symbol)
	if err != nil {
		return false, e.retry(p, fmt.Errorf("the position could not be read: %w", err))
	}
	changed := false
	for i, id := range p.TargetIDs {
		if id == "" || p.done(id) {
			continue
		}
		if statusOf(ctx, v, p.Venue, p.Symbol, id) == types.OrderStatusFilled {
			p.Done = append(p.Done, id)
			changed = true
			e.track(ctx, v, p.Venue, p.Symbol, id)
			e.logf("orders: target %d of %d on %s filled", i+1, len(p.TargetIDs), p.Symbol)
		}
	}

	if h == nil {
		how := ""
		switch {
		case p.Triggered != "":
			how = "by its condition"
		case p.allTargetsFilled():
			how = "at its last target"
		case statusOf(ctx, v, p.Venue, p.Symbol, p.StopID) == types.OrderStatusFilled:
			how = "by its stop"
		case len(exits) == 0:
			how = "by hand"
		case !hasStop(exits):
			// A position it follows always has a stop: none left with the
			// position gone is a stop that fired (one moved by hand).
			how = "by a stop"
		case p.Tries >= 2*noPositionTries:
			// A minute of no position: a stop rests, but nothing to guard.
			how = "by hand or by the exchange"
		}
		if how == "" {
			// The position may not show yet: nothing is cancelled on one read.
			return changed, e.retry(p, errors.New("no position shows: reading again before its exits are taken back"))
		}
		// The exchange does not take one exit back when another fills: what
		// still rests on the contract guards nothing now.
		var left []string
		for _, x := range exits {
			if err := takeBack(ctx, v, p.Venue, p.Symbol, x.ID); err != nil {
				return true, e.retry(p, fmt.Errorf("closed %s, but the exit %s could not be taken back: %w", how, x.ID, err))
			}
			left = append(left, x.ID)
		}
		e.track(ctx, v, p.Venue, p.Symbol, left...)
		e.logf("orders: the position on %s was closed %s; %d exit(s) left resting were taken back", p.Symbol, how, len(left))
		return true, e.plans.remove(p.ID)
	}

	if changed || p.Tries > 0 {
		p.Tries = 0
		if err := e.plans.put(p); err != nil {
			return changed, err
		}
	}
	// A target not placed yet (it failed at the fill) is placed again.
	for _, id := range p.TargetIDs {
		if id == "" {
			if err := e.placeTargets(ctx, v, &p); err != nil {
				return true, err
			}
			changed = true
			break
		}
	}
	if p.Triggered != "" || p.hasConditions(orderplan.OnPosition) {
		if acted, err := e.positionCondition(ctx, v, &p, h, exits); acted || err != nil {
			return true, err
		}
	}
	if p.StopToEntry && !p.StopMoved && len(p.Done) > 0 {
		moved, err := e.stopToEntry(ctx, v, &p, h, exits)
		return changed || moved, err
	}
	return changed, nil
}

// stopToEntry moves the stop to the entry for what is left, once the first
// target filled. A stop at or past the entry already stays; with the price
// back at the entry the stop stays where it is (a stop there would fire at
// once).
func (e *Executor) stopToEntry(ctx context.Context, v orderexec.Venue, p *TradePlan, h *orderplan.Held, exits []*types.Order) (bool, error) {
	entry := p.AvgEntry
	if entry <= 0 {
		entry = h.Entry
	}
	tick := p.TickSize
	var stops []*types.Order
	for _, x := range exits {
		if isStopOrder(x) {
			stops = append(stops, x)
		}
	}
	long := p.Side == orderplan.Long
	c, err := v.Contract(ctx, p.Venue, p.Symbol)
	if err != nil {
		return false, e.retry(*p, fmt.Errorf("the stop to the entry: the price could not be read: %w", err))
	}
	if tick <= 0 {
		tick = c.TickSize
	}
	trigger := entry
	if tick > 0 {
		trigger = math.Round(entry/tick) * tick
	}
	for _, s := range stops {
		if (long && s.StopPrice >= trigger) || (!long && s.StopPrice <= trigger) {
			p.StopMoved = true
			return true, e.plans.put(*p)
		}
	}
	if (long && c.Mark <= trigger) || (!long && c.Mark >= trigger) {
		p.StopMoved = true
		e.logf("orders: the first target on %s filled, but the price %g is back at the entry %g: the stop stays where it is", p.Symbol, c.Mark, trigger)
		return true, e.plans.put(*p)
	}
	stop, err := v.PlaceOrder(context.WithoutCancel(ctx), &types.OrderRequest{
		Symbol: p.Symbol, Exchange: p.Venue, Side: exitSide(p.Side), Type: types.OrderTypeStopLoss, StopPrice: trigger, Quantity: h.Qty, ReduceOnly: true,
		Reason: map[string]any{"source": p.Source, "plan": p.ID, "action": "stop_to_entry"},
	})
	if err != nil || stop == nil {
		if err == nil {
			err = errors.New("no order in the answer")
		}
		return false, e.retry(*p, fmt.Errorf("the stop to the entry %g could not be placed (%v): the old stop stays", trigger, err))
	}
	ids := []string{stop.ID}
	for _, s := range stops {
		if err := takeBack(ctx, v, p.Venue, p.Symbol, s.ID); err != nil {
			e.logf("orders: the old stop %s on %s could not be taken back (%v): two stops rest, and the nearer fires first", s.ID, p.Symbol, err)
			continue
		}
		ids = append(ids, s.ID)
	}
	p.StopID, p.Stop, p.StopMoved, p.Tries = stop.ID, trigger, true, 0
	e.track(ctx, v, p.Venue, p.Symbol, ids...)
	e.logf("orders: the first target on %s filled: the stop moved to the entry %g for the %g left", p.Symbol, trigger, h.Qty)
	return true, e.plans.put(*p)
}
