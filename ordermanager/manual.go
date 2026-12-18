package ordermanager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// The user's own orders from the Chart page (wiki roadmap/order_manager_m1.md,
// Slice 2). The click was the user's yes, so there is no proposal: each is
// checked here against the same limits as the AI's orders (risk sizing aside:
// the user chose the size) and placed at once. kdraigo delivers them live
// only, never from a backlog, so a click is never carried out late; the
// journal, keyed by the request, places each once.

// ManualRequest is a "manual" event: an order the user placed by hand.
type ManualRequest struct {
	Request string      `json:"request"`
	Order   ManualOrder `json:"order"`
}

// ManualOrder is the order as the Chart page's ticket sent it.
type ManualOrder struct {
	Venue     string  `json:"venue"`
	Pair      string  `json:"pair"`
	Side      string  `json:"side"`       // long or short
	EntryType string  `json:"entry_type"` // market or limit
	Entry     float64 `json:"entry,omitempty"`
	Qty       float64 `json:"qty"`
	Stop      float64 `json:"stop,omitempty"`
	Target    float64 `json:"target,omitempty"`
	Leverage  float64 `json:"leverage,omitempty"`
	// Targets, two or more, replace Target: each takes its part of the
	// position. StopToEntry moves the stop to the entry after the first.
	Targets     []orderplan.TargetLeg `json:"targets,omitempty"`
	StopToEntry bool                  `json:"stop_to_entry,omitempty"`
	// Conditions cancel the resting entry or close the position on a bar's
	// close, or cancel the entry at a time (Milestone 2c).
	Conditions []orderplan.Condition `json:"conditions,omitempty"`
	// StopRules move the stop when a target fills, the price reaches a level
	// or a bar closes beyond one (Milestone 3a).
	StopRules []orderplan.StopRule `json:"stop_rules,omitempty"`
	// Trail moves the stop after each closed bar once it started (3b).
	Trail *orderplan.Trail `json:"trail,omitempty"`
}

// ActNowRequest is an "action" event: the user's own close, cancel, or move of
// a stop or target, done now.
type ActNowRequest struct {
	Request string        `json:"request"`
	Action  ActionRequest `json:"action"`
}

// RequestPlaced answers a manual order or action that was carried out.
const RequestPlaced = "placed"

// manualDoc is the answer to a manual request.
type manualDoc struct {
	Ticket      *orderplan.Ticket       `json:"ticket,omitempty"`
	Result      *orderexec.Result       `json:"result,omitempty"`
	Built       *orderplan.Action       `json:"built,omitempty"`
	Action      *orderexec.ActionResult `json:"action,omitempty"`
	Error       string                  `json:"error,omitempty"`
	Unprotected bool                    `json:"unprotected,omitempty"`
}

func manuals(ev event) []ManualRequest {
	if ev.Name != "manual" {
		return nil
	}
	var r ManualRequest
	if json.Unmarshal([]byte(ev.Data), &r) == nil && r.Request != "" {
		return []ManualRequest{r}
	}
	return nil
}

func actsNow(ev event) []ActNowRequest {
	if ev.Name != "action" {
		return nil
	}
	var r ActNowRequest
	if json.Unmarshal([]byte(ev.Data), &r) == nil && r.Request != "" {
		return []ActNowRequest{r}
	}
	return nil
}

// claim marks a request busy; false when it already is.
func (e *Executor) claim(key string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy[key] {
		return false
	}
	e.busy[key] = true
	return true
}

func (e *Executor) unclaim(key string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.busy, key)
}

// answer tells kdraigo what became of a manual request, and journals that it
// was heard.
func (e *Executor) answer(ctx context.Context, id, status string, doc manualDoc) {
	if doc.Error != "" {
		e.logf("orders: manual %s %s: %s", id, status, doc.Error)
	}
	if err := e.server.RequestResult(ctx, id, e.id, status, doc); err != nil {
		e.logf("orders: could not answer %s: %v", id, err)
		return
	}
	_ = e.journal.Reported(id, status)
}

// HandleManual places an order the user placed by hand, once.
func (e *Executor) HandleManual(ctx context.Context, r ManualRequest) {
	key := "manual:" + r.Request
	if !e.claim(key) {
		return
	}
	defer e.unclaim(key)
	e.place.Lock()
	status, doc := func() (string, manualDoc) {
		defer e.place.Unlock()
		if s := e.journal.State(r.Request); s != "" {
			return RequestFailed, manualDoc{Error: "this order was already handled (" + s + "): not placed again"}
		}
		return e.placeManual(ctx, r)
	}()
	e.answer(ctx, r.Request, status, doc)
	e.ReportState(ctx)
}

func (e *Executor) placeManual(ctx context.Context, r ManualRequest) (string, manualDoc) {
	o := r.Order
	pair := strings.ToUpper(o.Pair)
	if o.Venue != e.cfg.Venue {
		return RequestRefused, manualDoc{Error: fmt.Sprintf("this order manager trades %s, not %s", e.cfg.Venue, o.Venue)}
	}
	if o.EntryType == string(orderplan.AtLimit) && !e.takesLimits() {
		return RequestRefused, manualDoc{Error: e.limitRefusal()}
	}
	if msg := e.targetsRefusal(len(o.Targets)); msg != "" {
		return RequestRefused, manualDoc{Error: msg}
	}
	if msg := e.conditionsRefusal(len(o.Conditions)); msg != "" {
		return RequestRefused, manualDoc{Error: msg}
	}
	if msg := e.stopRulesRefusal(len(o.StopRules)); msg != "" {
		return RequestRefused, manualDoc{Error: msg}
	}
	if msg := e.trailRefusal(o.Trail); msg != "" {
		return RequestRefused, manualDoc{Error: msg}
	}
	v, err := e.venues(ctx, pair)
	if err != nil {
		return RequestFailed, manualDoc{Error: fmt.Sprintf("%s: %v", e.cfg.Venue, err)}
	}
	if err := e.shared(ctx, v, o.Venue, pair); err != nil {
		return RequestRefused, manualDoc{Error: err.Error()}
	}
	m, a, err := e.snapshot(ctx, v, o.Venue, pair)
	if err != nil {
		return RequestFailed, manualDoc{Error: fmt.Sprintf("%s: %v", e.cfg.Venue, err)}
	}
	t := orderplan.BuildManual(orderplan.Manual{
		Venue: o.Venue, Symbol: pair, Side: orderplan.Side(o.Side), EntryType: orderplan.EntryType(o.EntryType),
		Entry: o.Entry, Qty: o.Qty, Stop: o.Stop, Target: o.Target, Leverage: o.Leverage, Targets: o.Targets, StopToEntry: o.StopToEntry, Conditions: o.Conditions,
		StopRules: o.StopRules, Trail: o.Trail,
	}, m, a, e.cfg.Limits.Plan(), e.cfg.StopRequired())
	if !t.OK {
		return RequestRefused, manualDoc{Ticket: &t, Error: "the order did not pass its checks, so nothing was placed:\n" + failedChecks(t.Checks)}
	}
	if msg := e.clearOld(ctx, v, t, a); msg != "" {
		return RequestRefused, manualDoc{Ticket: &t, Error: msg}
	}
	if err := e.journal.StartedOpen(r.Request, t.Hash); err != nil {
		return RequestFailed, manualDoc{Ticket: &t, Error: "not placed: the local journal could not be written (" + err.Error() + ")"}
	}
	res, err := orderexec.Open(ctx, v, t, e.openOptions("manual", "request", r.Request))
	if res != nil {
		e.track(ctx, v, t.Venue, t.Symbol, append([]string{res.EntryID, res.StopID, res.TargetID, res.CloseID}, res.TargetIDs...)...)
	}
	if err != nil {
		return RequestFailed, manualDoc{Ticket: &t, Result: res, Error: err.Error(), Unprotected: errors.Is(err, orderexec.ErrUnprotected)}
	}
	e.rest(ctx, r.Request, "manual", t, res)
	return RequestPlaced, manualDoc{Ticket: &t, Result: res}
}

// HandleActNow carries out the user's own action on what is open, once.
func (e *Executor) HandleActNow(ctx context.Context, r ActNowRequest) {
	key := "action:" + r.Request
	if !e.claim(key) {
		return
	}
	defer e.unclaim(key)
	e.place.Lock()
	status, doc := func() (string, manualDoc) {
		defer e.place.Unlock()
		if s := e.journal.State(r.Request); s != "" {
			return RequestFailed, manualDoc{Error: "this action was already handled (" + s + "): not done again"}
		}
		return e.actNow(ctx, r)
	}()
	e.answer(ctx, r.Request, status, doc)
	e.ReportState(ctx)
}

func (e *Executor) actNow(ctx context.Context, r ActNowRequest) (string, manualDoc) {
	in := r.Action
	if in.Venue != "" && in.Venue != e.cfg.Venue {
		return RequestRefused, manualDoc{Error: fmt.Sprintf("this order manager trades %s, not %s", e.cfg.Venue, in.Venue)}
	}
	if in.Pair == "" {
		return RequestRefused, manualDoc{Error: "the action names no pair"}
	}
	v, a, err := e.actionFor(ctx, ActionInput{Kind: in.Kind, Venue: e.cfg.Venue, Pair: in.Pair, OrderID: in.OrderID, Stop: in.Stop, Target: in.Target,
		StopRules: in.StopRules, Trail: in.Trail, Conditions: in.Conditions})
	if err != nil {
		var refused *ActionRefused
		if errors.As(err, &refused) {
			return RequestRefused, manualDoc{Built: &refused.Action, Error: err.Error()}
		}
		return RequestRefused, manualDoc{Error: err.Error()}
	}
	if err := e.journal.Started(r.Request, a.Hash); err != nil {
		return RequestFailed, manualDoc{Built: &a, Error: "not done: the local journal could not be written (" + err.Error() + ")"}
	}
	if a.Kind == orderplan.ActRules {
		// The click is the yes: the rules go into the plan now.
		if err := e.applyRules(a); err != nil {
			return RequestFailed, manualDoc{Built: &a, Error: "not done: " + err.Error()}
		}
		return RequestPlaced, manualDoc{Built: &a}
	}
	if _, armed := ArmedPlanID(a.OrderID); armed && a.Kind == orderplan.ActCancel {
		res, err := e.disarm(ctx, a.OrderID)
		if err != nil {
			return RequestFailed, manualDoc{Built: &a, Error: "not done: " + err.Error()}
		}
		return RequestPlaced, manualDoc{Built: &a, Action: res}
	}
	res, err := orderexec.Act(ctx, v, a, orderexec.Options{Reason: map[string]any{"source": "manual", "request": r.Request, "action": string(a.Kind)}})
	if res != nil {
		e.track(ctx, v, a.Venue, a.Symbol, append([]string{res.OrderID}, res.Cancelled...)...)
	}
	if err != nil {
		return RequestFailed, manualDoc{Built: &a, Action: res, Error: err.Error()}
	}
	return RequestPlaced, manualDoc{Built: &a, Action: res}
}

// ── state for the Chart page ─────────────────────────────────────────────────

// ManagerState is what the order manager holds now, as the Chart page shows
// it: the wallet, each position with what protects it, the resting orders.
type ManagerState struct {
	Name        string `json:"name"`
	Venue       string `json:"venue"`
	Network     string `json:"network"`
	RequireStop bool   `json:"require_stop"`
	// AcceptProposalsFrom is accept_proposals_from: the Chart page shows
	// whether a browser AI's orders reach this manager.
	AcceptProposalsFrom []string        `json:"accept_proposals_from"`
	Available           float64         `json:"available"`
	Wallet              float64         `json:"wallet"`
	Equity              float64         `json:"equity"`
	Positions           []PositionState `json:"positions"`
	OpenOrders          []OrderState    `json:"open_orders"`
	// Resting is the limit entries this manager follows: each places its
	// target at the fill (its stop rests already), and is cancelled at
	// Expires.
	Resting []RestingState `json:"resting,omitempty"`
	// Armed is the limit entries kept until a bar closes beyond a level:
	// nothing of them is on the exchange yet (armed.go).
	Armed []ArmedState `json:"armed,omitempty"`
	// Limits is what this manager allows (its orders file), for the AI to
	// read before it proposes.
	Limits *ManagerLimits `json:"limits,omitempty"`
	At     time.Time      `json:"at"`
}

// RestingState is one limit entry the manager follows.
type RestingState struct {
	ID      string  `json:"id"`
	Symbol  string  `json:"symbol"`
	Side    string  `json:"side"` // long or short
	EntryID string  `json:"entry_id"`
	StopID  string  `json:"stop_id,omitempty"`
	Qty     float64 `json:"qty"`
	Entry   float64 `json:"entry"`
	Stop    float64 `json:"stop"`
	Target  float64 `json:"target,omitempty"`
	// Targets are several targets, placed at the fill.
	Targets []orderplan.TargetLeg `json:"targets,omitempty"`
	// Conditions cancel it, or close its position (Milestone 2c).
	Conditions []orderplan.Condition `json:"conditions,omitempty"`
	// StopRules move the stop once it filled (Milestone 3a).
	StopRules []orderplan.StopRule `json:"stop_rules,omitempty"`
	// Trail moves the stop on closed bars once it filled and started (3b).
	Trail   *orderplan.Trail `json:"trail,omitempty"`
	Expires time.Time        `json:"expires"`
}

// PositionState is one open position.
type PositionState struct {
	Symbol      string  `json:"symbol"`
	Side        string  `json:"side"` // long or short
	Qty         float64 `json:"qty"`
	Entry       float64 `json:"entry"`
	Mark        float64 `json:"mark"`
	Unrealized  float64 `json:"unrealized"`
	Leverage    float64 `json:"leverage,omitempty"`
	Liquidation float64 `json:"liquidation,omitempty"`
	Stop        float64 `json:"stop,omitempty"`
	StopID      string  `json:"stop_id,omitempty"`
	// Target is the nearest target; Targets are all that rest, nearest
	// first.
	Target   float64       `json:"target,omitempty"`
	TargetID string        `json:"target_id,omitempty"`
	Targets  []TargetState `json:"targets,omitempty"`
	// Followed by the manager (a plan): how many of its targets filled, and
	// whether the stop moves to the entry after the first (and moved).
	Followed     bool `json:"followed,omitempty"`
	TargetsDone  int  `json:"targets_done,omitempty"`
	TargetsTotal int  `json:"targets_total,omitempty"`
	// Legs are the plan's targets, filled ones too (the rules name them by
	// number: "after target 1"); InitStop is the stop it was placed with
	// (+kR is measured from it).
	Legs        []orderplan.TargetLeg `json:"legs,omitempty"`
	InitStop    float64               `json:"init_stop,omitempty"`
	StopToEntry bool                  `json:"stop_to_entry,omitempty"`
	StopMoved   bool                  `json:"stop_moved,omitempty"`
	// Conditions close the position at market on a bar's close.
	Conditions []orderplan.Condition `json:"conditions,omitempty"`
	// StopRules move the stop on events (StopToEntry is the first when set),
	// and StopRulesState is each one's state: "" waiting, "due" (its event
	// came, the move waits for the price), "done" or "skipped".
	StopRules      []orderplan.StopRule `json:"stop_rules,omitempty"`
	StopRulesState []string             `json:"stop_rules_state,omitempty"`
	// Trail moves the stop on closed bars: TrailStarted is when it started
	// (zero: not yet), TrailBest the best price since, TrailLevel where it
	// last put (or wants) the stop.
	Trail        *orderplan.Trail `json:"trail,omitempty"`
	TrailStarted time.Time        `json:"trail_started,omitzero"`
	TrailBest    float64          `json:"trail_best,omitempty"`
	TrailLevel   float64          `json:"trail_level,omitempty"`
}

// TargetState is one resting target of a position.
type TargetState struct {
	ID    string  `json:"id"`
	Price float64 `json:"price"`
	Qty   float64 `json:"qty"`
}

// OrderState is one resting order.
type OrderState struct {
	ID         string  `json:"id"`
	Symbol     string  `json:"symbol"`
	Side       string  `json:"side"`
	Type       string  `json:"type"`
	Qty        float64 `json:"qty"`
	Price      float64 `json:"price,omitempty"`
	StopPrice  float64 `json:"stop_price,omitempty"`
	ReduceOnly bool    `json:"reduce_only"`
}

// AsManager makes the executor an order manager named name: it reports its
// state for the Chart page (ReportState, every stateEvery) and takes the
// user's own orders from it (manual and action events).
func (e *Executor) AsManager(name string) *Executor {
	e.name, e.manager = name, true
	return e
}

// State reads the account now: the wallet, the positions with their stops
// and targets, and the resting orders on the contracts this manager uses or
// holds.
func (e *Executor) State(ctx context.Context) (ManagerState, error) {
	s := ManagerState{Name: e.name, Venue: e.cfg.Venue, Network: e.cfg.Network, RequireStop: e.cfg.StopRequired(), At: e.now().UTC(),
		AcceptProposalsFrom: e.cfg.AcceptsFrom(), Limits: e.limitsState(),
		Positions: []PositionState{}, OpenOrders: []OrderState{}}
	v, err := e.venues(ctx, "BTCUSDT")
	if err != nil {
		return s, err
	}
	acct, err := v.GetAccount(ctx, e.cfg.Venue, orderexec.Settlement)
	if err != nil {
		return s, fmt.Errorf("account: %w", err)
	}
	for _, b := range acct.Balances {
		if strings.EqualFold(b.Asset, orderexec.Settlement) {
			s.Available, s.Wallet = b.Free, b.Free+b.Lock
		}
	}
	positions, err := v.GetPositions(ctx, e.cfg.Venue)
	if err != nil {
		return s, fmt.Errorf("positions: %w", err)
	}
	symbols := map[string]bool{}
	if c := e.live(); c != nil {
		for _, sym := range c.Symbols() {
			symbols[sym] = true
		}
	}
	open := map[string]TradePlan{}
	if e.plans != nil {
		for _, p := range e.plans.List() {
			sym := symbolKey(p.Symbol)
			symbols[sym] = true
			if p.Phase == PhaseOpen {
				open[sym] = p
				continue
			}
			if p.Phase == PhaseArmed {
				s.Armed = append(s.Armed, armedState(p))
				continue
			}
			s.Resting = append(s.Resting, RestingState{ID: p.ID, Symbol: sym, Side: string(p.Side), EntryID: p.EntryID, StopID: p.StopID,
				Qty: p.Qty, Entry: p.Entry, Stop: p.Stop, Target: p.Target, Targets: p.Targets, Conditions: p.Conditions, StopRules: p.rules(), Trail: p.Trail, Expires: p.Expires})
		}
	}
	unrealized := 0.0
	for _, p := range positions {
		if p == nil || p.Size == 0 {
			continue
		}
		sym := symbolKey(p.Symbol)
		symbols[sym] = true
		ps := PositionState{
			Symbol: sym, Side: strings.ToLower(p.Side), Qty: p.Size, Entry: p.EntryPrice, Mark: p.MarkPrice,
			Unrealized: p.UnrealizedPnL, Leverage: p.Leverage, Liquidation: p.LiquidationPrice,
		}
		if pl, ok := open[sym]; ok {
			ps.Followed, ps.TargetsDone, ps.TargetsTotal, ps.StopToEntry, ps.StopMoved = true, len(pl.Done), len(pl.legs()), pl.StopToEntry, pl.StopMoved
			ps.Legs, ps.InitStop = pl.legs(), pl.firstStop()
			for _, c := range pl.Conditions {
				if c.Applies == orderplan.OnPosition {
					ps.Conditions = append(ps.Conditions, c)
				}
			}
			if rules := pl.rules(); len(rules) > 0 {
				ps.StopRules, ps.StopRulesState = rules, pl.stopStates()
			}
			if pl.Trail != nil {
				ps.Trail, ps.TrailStarted, ps.TrailBest, ps.TrailLevel = pl.Trail, pl.TrailFrom, pl.TrailBest, pl.TrailLevel
			}
		}
		s.Positions = append(s.Positions, ps)
		unrealized += p.UnrealizedPnL
	}
	s.Equity = s.Wallet + unrealized
	lister, ok := v.(openOrderLister)
	if !ok {
		return s, nil
	}
	for sym := range symbols {
		open, err := lister.ListOpenOrders(ctx, e.cfg.Venue, sym)
		if err != nil {
			return s, fmt.Errorf("open orders on %s: %w", sym, err)
		}
		for _, o := range open {
			if o == nil {
				continue
			}
			s.OpenOrders = append(s.OpenOrders, OrderState{
				ID: o.ID, Symbol: sym, Side: string(o.Side), Type: string(o.Type), Qty: o.Quantity,
				Price: o.Price, StopPrice: o.StopPrice, ReduceOnly: o.ReduceOnly,
			})
			if !o.ReduceOnly {
				continue
			}
			for i := range s.Positions {
				if s.Positions[i].Symbol != sym {
					continue
				}
				switch o.Type {
				case types.OrderTypeStopLoss, types.OrderTypeStopLossLimit:
					s.Positions[i].Stop, s.Positions[i].StopID = o.StopPrice, o.ID
				case types.OrderTypeTakeProfitLimit, types.OrderTypeLimit:
					s.Positions[i].Targets = append(s.Positions[i].Targets, TargetState{ID: o.ID, Price: o.Price, Qty: o.Quantity - o.FilledQty})
				}
			}
		}
	}
	for i := range s.Positions {
		p := &s.Positions[i]
		long := p.Side == "long"
		sort.Slice(p.Targets, func(a, b int) bool {
			if long {
				return p.Targets[a].Price < p.Targets[b].Price
			}
			return p.Targets[a].Price > p.Targets[b].Price
		})
		if len(p.Targets) > 0 {
			p.Target, p.TargetID = p.Targets[0].Price, p.Targets[0].ID
		}
	}
	sortState(&s)
	return s, nil
}

// ReportState sends the state to kdraigo (the Chart page); a failure is
// logged and the next round sends it again.
func (e *Executor) ReportState(ctx context.Context) {
	if e.server == nil {
		return
	}
	s, err := e.State(ctx)
	if err != nil {
		e.logf("orders: reading the state: %v", err)
		return
	}
	if err := e.server.ReportState(ctx, e.id, s); err != nil {
		e.logf("orders: reporting the state: %v", err)
	}
}

// stateEvery is how often an order manager reports its state.
const stateEvery = 15 * time.Second

// runState reports the state every stateEvery until ctx ends.
func (e *Executor) runState(ctx context.Context) {
	e.reportSettled(ctx)
	t := time.NewTicker(stateEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.reportSettled(ctx)
		}
	}
}

// reportSettled reports the state between placements, never during one: read
// while an order is being placed, the account can show the filled entry
// before the stop that follows it a moment later, and the Chart page would
// say "NO STOP" (wiki bug #87). A placement reports its own state when done.
func (e *Executor) reportSettled(ctx context.Context) {
	e.place.Lock()
	defer e.place.Unlock()
	e.ReportState(ctx)
}

// sortState orders the state by contract and id, so two reads of the same
// account compare equal.
func sortState(s *ManagerState) {
	sort.Slice(s.Positions, func(i, j int) bool { return s.Positions[i].Symbol < s.Positions[j].Symbol })
	sort.Slice(s.OpenOrders, func(i, j int) bool {
		a, b := s.OpenOrders[i], s.OpenOrders[j]
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		return a.ID < b.ID
	})
}
