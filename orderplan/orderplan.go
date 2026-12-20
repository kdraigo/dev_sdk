// Package orderplan turns a trade plan drawn on a chart (entry, stop, target)
// into the exact order that would be placed, and checks it, deterministically.
//
// It is the checker between a user's AI and an exchange: kdraigo's server and
// the executor on the user's machine run this same code, so they cannot
// disagree about an order. Nothing here talks to a network or reads a clock;
// every input is passed in, so the same inputs always give the same ticket,
// and the tests pin each rule.
//
// The AI never supplies an order. It points at a drawing; the drawing gives the
// prices; the user chooses how to enter (at market now, or with a limit at the
// drawn entry); the user's limits give the size; the exchange's rules give the
// rounding. A price the AI made up can at most become a drawing the user sees,
// and the checks below refuse one that is far from the market.
//
// Scope, as the SDK's perpetuals adapters: linear USDT-margined perpetuals,
// isolated margin, one-way positions, one position per contract, a
// reduce-only stop and target with every entry.
package orderplan

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Side of the position the plan opens.
type Side string

const (
	Long  Side = "long"
	Short Side = "short"
)

// EntryType is how the position is entered. The user chooses it for each order;
// there is no default.
type EntryType string

const (
	// AtMarket enters now, at the market. The drawn entry must be near the
	// price now, and the order is sized at that price.
	AtMarket EntryType = "market"
	// AtLimit rests at the drawn entry until the price comes to it: at or below
	// the price now for a long, at or above for a short. It is sized at the
	// entry, so its risk does not move with the market.
	AtLimit EntryType = "limit"
)

// Plan is what the drawing says, and how the user chose to enter. Prices are
// the drawing's own, unrounded.
type Plan struct {
	Venue     string // binance_futures, bybit_futures
	Symbol    string // BTCUSDT
	Side      Side
	EntryType EntryType
	Entry     float64
	Stop      float64
	Target    float64
	// Risk is the most the user wants to lose on this trade if the stop
	// fills, in USDT. Zero means Limits.RiskPerTrade. It can only lower the
	// limit, never raise it.
	Risk float64
	// Targets, two or more, take the position off in parts (Target is then
	// the last); StopToEntry moves the stop to the entry after the first.
	// Only an order manager places them.
	Targets     []TargetLeg
	StopToEntry bool
	// Conditions are rules the order manager checks on closed bars.
	Conditions []Condition
	// StopRules move the stop on events (a target, a price, a bar's close).
	StopRules []StopRule
	// Trail moves the stop after each closed bar once it started.
	Trail *Trail
	// Replaces is the entry this order takes the place of (F3): one approval
	// cancels it and places this one. The order manager fills it in.
	Replaces *Replaced
}

// Replaced is the resting or armed entry an order replaces, as it was when
// the order was built: the card shows it, the hash binds it.
type Replaced struct {
	// ID is the exchange's order id, or armed:<plan> for an armed entry.
	ID    string  `json:"id"`
	Side  Side    `json:"side"`
	Qty   float64 `json:"qty"`
	Price float64 `json:"price"`
	Armed bool    `json:"armed,omitempty"`
}

// Market is the contract's rules and price now, read from the exchange.
type Market struct {
	TickSize    float64
	StepSize    float64
	MinQty      float64
	MinNotional float64
	MaxLeverage float64 // the exchange's; 0 = unknown
	// MaintenanceMargin is the maintenance margin rate (0.005 = 0.5%) used
	// to estimate the liquidation price. 0 uses DefaultMaintenanceMargin.
	MaintenanceMargin float64
	Mark              float64
	// Now is when it was read (a time condition must be after it); zero
	// skips that check.
	Now time.Time
	// Refused is the exchange's refusal of this account on the contract, in
	// words, when the venue could tell before an order (Binance's TradFi-Perps
	// agreement not signed); empty: none known.
	Refused string
}

// DefaultMaintenanceMargin is used when the contract's rate is not known. It
// is at the high end of the first tier on both venues, so the estimated
// liquidation price is nearer the entry than the real one, never further.
const DefaultMaintenanceMargin = 0.01

// Account is the futures wallet now.
type Account struct {
	Available        float64 // free USDT
	OpenPositions    int
	PositionOnSymbol bool    // a position is already open on this contract
	LossToday        float64 // realized loss today, as a positive number
	// OrdersToday is how many positions were opened today (since 00:00 UTC).
	// Only Limits.MaxOrdersPerDay reads it.
	OrdersToday int
}

// Limits are the user's own, kept on their machine. None has a default: an
// unset limit is a refused plan, never an unlimited one.
type Limits struct {
	RiskPerTrade     float64 // most lost per trade if the stop fills, USDT
	MaxNotional      float64 // largest position value, USDT
	Leverage         float64 // leverage to open with
	MaxLeverage      float64
	MaxOpenPositions int
	MaxDailyLoss     float64 // no new position once today's realized loss reaches this, USDT
	// MaxEntryGap is how far the drawn entry may be from the price now for an
	// entry at market, as a fraction (0.005 = 0.5%). It catches a plan drawn
	// at a price the market is not at: stale, or made up.
	MaxEntryGap float64
	// MaxLimitGap is how far a limit entry may rest from the price now, as a
	// fraction (0.1 = 10%). Needed only for limit entries.
	MaxLimitGap float64
	// MinStopGap is the nearest a stop may be to the entry, as a fraction. A
	// stop inside the spread and the fees is a loss, not a protection.
	MinStopGap float64

	// The limits below are optional: their zero value turns them off.

	// RiskPerMarket replaces RiskPerTrade for the contracts it names
	// ("BTCUSDT": 2). A plan's own Risk can still only lower it.
	RiskPerMarket map[string]float64
	// MinRewardToRisk refuses a plan whose target pays less than this many
	// times what the stop would lose (1.5 = 1.5R).
	MinRewardToRisk float64
	// MaxOrdersPerDay refuses a new position once this many were opened today.
	MaxOrdersPerDay int
	// Markets, when set, are the only contracts a position may open on.
	Markets []string
}

// RiskFor is the most a trade on symbol may lose if its stop fills: the
// market's own risk when RiskPerMarket names it, RiskPerTrade otherwise.
func (l Limits) RiskFor(symbol string) float64 {
	for k, v := range l.RiskPerMarket {
		if strings.EqualFold(k, symbol) && v > 0 {
			return v
		}
	}
	return l.RiskPerTrade
}

// Allows reports whether Markets lets a position open on symbol.
func (l Limits) Allows(symbol string) bool {
	if len(l.Markets) == 0 {
		return true
	}
	for _, s := range l.Markets {
		if strings.EqualFold(s, symbol) {
			return true
		}
	}
	return false
}

// Check is one rule's verdict, in words the user reads on the ticket.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Ticket is the exact order and its checks. Hash binds a confirmation to it:
// the executor places only the ticket whose hash the user confirmed.
type Ticket struct {
	Venue     string    `json:"venue"`
	Symbol    string    `json:"symbol"`
	Side      Side      `json:"side"`
	EntryType EntryType `json:"entry_type"`
	// Entry is the limit price for a limit entry, 0 at market.
	Entry    float64 `json:"entry"`
	Qty      float64 `json:"qty"`
	Stop     float64 `json:"stop"`
	Target   float64 `json:"target"`
	Leverage float64 `json:"leverage"`

	// Mark is the price when the ticket was built; Price is what it was
	// sized at (the mark at market, the entry with a limit).
	Mark        float64 `json:"mark"`
	Price       float64 `json:"price"`
	Notional    float64 `json:"notional"`
	Margin      float64 `json:"margin"`
	Risk        float64 `json:"risk"`
	Reward      float64 `json:"reward"`
	RewardRisk  float64 `json:"reward_risk"`
	Liquidation float64 `json:"liquidation"`
	TickSize    float64 `json:"tick_size"`
	StepSize    float64 `json:"step_size"`

	Checks []Check `json:"checks"`
	OK     bool    `json:"ok"`
	Hash   string  `json:"hash"`

	// Manual marks an order the user placed by hand (BuildManual): its stop
	// or target may be 0, and no risk sized it.
	Manual bool `json:"manual,omitempty"`

	// Targets are several targets, each taking its part of the position
	// (Target is then the last); none with one target. StopToEntry moves
	// the stop to the entry once the first is taken.
	Targets     []TargetLeg `json:"targets,omitempty"`
	StopToEntry bool        `json:"stop_to_entry,omitempty"`
	// Conditions cancel the resting entry or close the position on a bar's
	// close (or a time); the order manager checks them.
	Conditions []Condition `json:"conditions,omitempty"`
	// StopRules move the stop when a target fills, the price reaches a level
	// or a bar closes beyond one; the order manager follows them.
	StopRules []StopRule `json:"stop_rules,omitempty"`
	// Trail moves the stop after each closed bar of its timeframe once it
	// started; the order manager follows it.
	Trail *Trail `json:"trail,omitempty"`
	// Replaces is the entry this order replaces: the order manager cancels
	// it (or ends it, armed) before placing this one.
	Replaces *Replaced `json:"replaces,omitempty"`
}

// Build sizes the plan and checks it. A ticket with OK false must not be
// placed; its failed checks say why.
func Build(p Plan, m Market, a Account, l Limits) Ticket {
	t := Ticket{
		Venue: p.Venue, Symbol: strings.ToUpper(p.Symbol), Side: p.Side, EntryType: p.EntryType,
		Leverage: l.Leverage, Mark: m.Mark, TickSize: m.TickSize, StepSize: m.StepSize, Replaces: p.Replaces,
	}
	c := &checks{}

	// Limits first: without them nothing below means anything.
	if !c.add("limits", l.RiskPerTrade > 0 && l.MaxNotional > 0 && l.Leverage > 0 && l.MaxLeverage > 0 && l.MaxOpenPositions > 0 && l.MaxDailyLoss > 0 && l.MaxEntryGap > 0,
		"risk per trade, max position value, leverage, max leverage, max open positions, max daily loss and max entry gap are all set") {
		return t.finish(c)
	}
	if !c.add("entry type", p.EntryType == AtMarket || p.EntryType == AtLimit, "the entry is at market or with a limit, as chosen for this order") {
		return t.finish(c)
	}
	if p.EntryType == AtLimit && !c.add("limits", l.MaxLimitGap > 0, "the max distance of a limit entry from the price now is set") {
		return t.finish(c)
	}
	if !c.add("plan", (p.Side == Long || p.Side == Short) && p.Entry > 0 && p.Stop > 0 && p.Target > 0 && p.Venue != "" && p.Symbol != "",
		fmt.Sprintf("a %s plan on %s %s with entry, stop and target above 0", p.Side, p.Venue, p.Symbol)) {
		return t.finish(c)
	}
	if !c.add("market", m.Mark > 0 && m.TickSize > 0 && m.StepSize > 0, "the contract's price, tick size and quantity step are known") {
		return t.finish(c)
	}
	if !marketAllowed(c, t.Symbol, l) {
		return t.finish(c)
	}
	if !accountAllowed(c, m) {
		return t.finish(c)
	}

	t.Stop = nearest(p.Stop, m.TickSize)
	t.Target = nearest(p.Target, m.TickSize)
	if len(p.Targets) > 0 && !checkTargets(c, &t, p.Targets, p.StopToEntry, m) {
		return t.finish(c)
	}
	long := p.Side == Long
	entry := p.Entry
	if p.EntryType == AtLimit {
		entry = nearest(p.Entry, m.TickSize)
		t.Entry = entry
		t.Price = entry
	} else {
		t.Price = m.Mark
	}

	// The drawing's shape.
	if long {
		c.add("shape", t.Stop < entry && entry < t.Target, fmt.Sprintf("stop %s < entry %s < target %s", px(t.Stop, m), px(entry, m), px(t.Target, m)))
	} else {
		c.add("shape", t.Target < entry && entry < t.Stop, fmt.Sprintf("target %s < entry %s < stop %s", px(t.Target, m), px(entry, m), px(t.Stop, m)))
	}

	// Where the entry stands against the price now.
	gap := math.Abs(entry-m.Mark) / m.Mark
	if p.EntryType == AtMarket {
		// A stop or target the price has already passed would fire at once.
		if long {
			c.add("price now", t.Stop < m.Mark && m.Mark < t.Target, fmt.Sprintf("the price now, %s, is between the stop and the target", px(m.Mark, m)))
		} else {
			c.add("price now", t.Target < m.Mark && m.Mark < t.Stop, fmt.Sprintf("the price now, %s, is between the target and the stop", px(m.Mark, m)))
		}
		near := gap <= l.MaxEntryGap
		c.add("entry", near, fmt.Sprintf("the drawn entry %s is %.2f%% from the price now (at most %.2f%% for an entry at market)", px(entry, m), 100*gap, 100*l.MaxEntryGap)+
			passes(near, "entry", withinGap(entry, m.Mark, l.MaxEntryGap, m.TickSize), m))
	} else if arm, armed := armOf(p.Conditions); armed && arm.Price > 0 {
		// An armed limit is placed once a bar closed beyond its level, so it
		// is measured from the level, not from the price now; the conditions
		// check which side of it the limit rests on.
		level := nearest(arm.Price, m.TickSize)
		armGap := math.Abs(entry-level) / level
		near := armGap <= l.MaxLimitGap
		c.add("entry", near, fmt.Sprintf("the limit %s is %.2f%% from the level %s that arms it (at most %.2f%%)", px(entry, m), 100*armGap, px(level, m), 100*l.MaxLimitGap)+
			passes(near, "limit", withinGap(entry, level, l.MaxLimitGap, m.TickSize), m))
	} else {
		// A limit above the price for a long (below for a short) would fill at
		// once: that is a market entry, or a breakout, neither of which this
		// plan says.
		if long {
			c.add("limit side", entry <= m.Mark, fmt.Sprintf("a buy limit at %s rests at or below the price now, %s", px(entry, m), px(m.Mark, m)))
		} else {
			c.add("limit side", entry >= m.Mark, fmt.Sprintf("a sell limit at %s rests at or above the price now, %s", px(entry, m), px(m.Mark, m)))
		}
		near := gap <= l.MaxLimitGap
		c.add("entry", near, fmt.Sprintf("the limit %s is %.2f%% from the price now (at most %.2f%%)", px(entry, m), 100*gap, 100*l.MaxLimitGap)+
			passes(near, "limit", withinGap(entry, m.Mark, l.MaxLimitGap, m.TickSize), m))
	}
	stopGap := math.Abs(t.Price-t.Stop) / t.Price
	stopOK := stopGap >= l.MinStopGap && t.Stop != t.Price
	c.add("stop distance", stopOK, fmt.Sprintf("the stop is %.2f%% from the entry (at least %.2f%%)", 100*stopGap, 100*l.MinStopGap)+
		passes(stopOK, "stop", beyondGap(long, t.Price, l.MinStopGap, m.TickSize), m))
	targetSides(c, &t, m)
	checkConditions(c, &t, p.Conditions, m)
	checkStopRules(c, &t, p.StopRules, m)
	checkTrail(c, &t, p.Trail, m, l)
	if !c.ok() {
		return t.finish(c)
	}

	// Size from the risk: the quantity that loses Risk if the stop fills at
	// its price. Capped by the position value limit, floored to the step.
	risk := l.RiskFor(t.Symbol)
	if p.Risk > 0 && p.Risk < risk {
		risk = p.Risk
	}
	perUnit := math.Abs(t.Price - t.Stop)
	qty := risk / perUnit
	capped := false
	if qty*t.Price > l.MaxNotional {
		qty = l.MaxNotional / t.Price
		capped = true
	}
	t.Qty = floorTo(qty, m.StepSize)
	t.Notional = t.Qty * t.Price
	t.Risk = t.Qty * perUnit
	t.Reward = t.Qty * math.Abs(t.Target-t.Price)
	sizeTargets(c, &t, m)
	if t.Risk > 0 {
		t.RewardRisk = t.Reward / t.Risk
	}
	sizeDetail := fmt.Sprintf("%s %s, worth %.2f USDT: %.2f USDT lost if the stop fills (at most %.2f)", fmtStep(t.Qty, m.StepSize), t.Symbol, t.Notional, t.Risk, risk)
	if capped {
		sizeDetail += fmt.Sprintf("; cut to the %.2f USDT position limit", l.MaxNotional)
	}
	c.add("size", t.Qty > 0 && t.Qty >= m.MinQty && (m.MinNotional <= 0 || t.Notional >= m.MinNotional), sizeDetail+minimums(m))
	if l.MinRewardToRisk > 0 {
		what := "the target pays"
		if len(t.Targets) >= 2 {
			what = "the targets together pay"
		}
		c.add("reward to risk", t.RewardRisk >= l.MinRewardToRisk, fmt.Sprintf("%s %.2fR (at least %.2fR)", what, t.RewardRisk, l.MinRewardToRisk))
	}

	// Leverage, margin and liquidation, on isolated margin, at the entry.
	levOK := l.Leverage <= l.MaxLeverage && (m.MaxLeverage <= 0 || l.Leverage <= m.MaxLeverage) && l.Leverage >= 1
	c.add("leverage", levOK, fmt.Sprintf("%vx (your limit %vx%s)", l.Leverage, l.MaxLeverage, maxLev(m)))
	t.Margin = t.Notional / l.Leverage
	c.add("margin", t.Margin <= a.Available, fmt.Sprintf("%.2f USDT of margin, %.2f USDT free", t.Margin, a.Available))
	mmr := m.MaintenanceMargin
	if mmr <= 0 {
		mmr = DefaultMaintenanceMargin
	}
	if long {
		t.Liquidation = t.Price * (1 - 1/l.Leverage + mmr)
		c.add("liquidation", t.Liquidation < t.Stop, fmt.Sprintf("the stop %s comes before the estimated liquidation at %s", px(t.Stop, m), px(t.Liquidation, m)))
	} else {
		t.Liquidation = t.Price * (1 + 1/l.Leverage - mmr)
		c.add("liquidation", t.Liquidation > t.Stop, fmt.Sprintf("the stop %s comes before the estimated liquidation at %s", px(t.Stop, m), px(t.Liquidation, m)))
	}

	// The account.
	c.add("one position per contract", !a.PositionOnSymbol, "no position is open on "+t.Symbol+" yet")
	c.add("open positions", a.OpenPositions < l.MaxOpenPositions, fmt.Sprintf("%d open, at most %d", a.OpenPositions, l.MaxOpenPositions))
	c.add("daily loss", a.LossToday < l.MaxDailyLoss, fmt.Sprintf("%.2f USDT lost today, new positions stop at %.2f", a.LossToday, l.MaxDailyLoss))
	ordersToday(c, a, l)

	return t.finish(c)
}

// marketAllowed adds the Markets check when the limit is set.
func marketAllowed(c *checks, symbol string, l Limits) bool {
	if len(l.Markets) == 0 {
		return true
	}
	return c.add("market allowed", l.Allows(symbol), fmt.Sprintf("%s is among your markets (%s)", symbol, strings.Join(l.Markets, ", ")))
}

// accountAllowed adds the exchange's refusal of this account on the contract
// as a failed check, when the venue told one (Market.Refused).
func accountAllowed(c *checks, m Market) bool {
	if m.Refused == "" {
		return true
	}
	return c.add("account", false, m.Refused)
}

// ordersToday adds the MaxOrdersPerDay check when the limit is set.
func ordersToday(c *checks, a Account, l Limits) {
	if l.MaxOrdersPerDay > 0 {
		c.add("orders today", a.OrdersToday < l.MaxOrdersPerDay, fmt.Sprintf("%d opened today, at most %d", a.OrdersToday, l.MaxOrdersPerDay))
	}
}

// Tolerance is how far the moment of placing may differ from the moment the
// ticket was built and confirmed.
type Tolerance struct {
	// PriceDrift is the most the price may have moved, as a fraction of the
	// ticket's price (0.003 = 0.3%). It applies to entries at market; a limit
	// is placed at its own price whatever the market did.
	PriceDrift float64
	// RiskSlack is how far over the risk limit the loss at the stop may be at
	// placing, as a fraction (0.1 = 10%). At market a price move changes the
	// distance to the stop, and with it the risk, many times more than the
	// price itself: 0.05% on a 1% stop is 5% more risk.
	RiskSlack float64
}

// Recheck re-runs the checks for a confirmed ticket against the market and the
// account at the moment of placing. The entry, quantity, stop, target and
// leverage stay as confirmed: only whether they are still safe is asked. An
// entry at market whose price has moved past the tolerance is refused, so what
// is placed is what the user saw.
func Recheck(t Ticket, m Market, a Account, l Limits, tol Tolerance) []Check {
	c := &checks{}
	if !c.add("unchanged", Hash(t) == t.Hash, "the ticket is the one confirmed") {
		return c.list
	}
	if !c.add("market", m.Mark > 0 && t.Mark > 0, "the price now is known") {
		return c.list
	}
	price := t.Entry
	if t.EntryType == AtMarket {
		price = m.Mark
		drift := math.Abs(m.Mark-t.Mark) / t.Mark
		c.add("price drift", drift <= tol.PriceDrift, fmt.Sprintf("the price moved %.2f%% since the ticket (at most %.2f%%)", 100*drift, 100*tol.PriceDrift))
		first, which := t.Target, "target"
		if len(t.Targets) >= 2 {
			first, which = t.Targets[0].Price, "first target"
		}
		if t.Side == Long {
			c.add("price now", t.Stop < m.Mark && m.Mark < first, "the price is still between the stop and the "+which)
		} else {
			c.add("price now", first < m.Mark && m.Mark < t.Stop, "the price is still between the "+which+" and the stop")
		}
	} else {
		// A limit still has to be safe to rest: the price must not have gone
		// through the stop already.
		if t.Side == Long {
			c.add("price now", m.Mark > t.Stop, "the price has not gone through the stop")
		} else {
			c.add("price now", m.Mark < t.Stop, "the price has not gone through the stop")
		}
	}
	notional := t.Qty * price
	risk := t.Qty * math.Abs(price-t.Stop)
	limit := l.RiskFor(t.Symbol)
	c.add("size", notional <= l.MaxNotional*(1+tol.PriceDrift) && risk <= limit*(1+tol.RiskSlack),
		fmt.Sprintf("worth %.2f USDT, %.2f USDT lost if the stop fills (limit %.2f, %.0f%% slack)", notional, risk, limit, 100*tol.RiskSlack))
	marketAllowed(c, t.Symbol, l)
	accountAllowed(c, m)
	c.add("leverage", t.Leverage <= l.MaxLeverage && (m.MaxLeverage <= 0 || t.Leverage <= m.MaxLeverage), fmt.Sprintf("%vx", t.Leverage))
	c.add("margin", notional/t.Leverage <= a.Available, fmt.Sprintf("%.2f USDT of margin, %.2f USDT free", notional/t.Leverage, a.Available))
	c.add("one position per contract", !a.PositionOnSymbol, "no position is open on "+t.Symbol+" yet")
	c.add("open positions", a.OpenPositions < l.MaxOpenPositions, fmt.Sprintf("%d open, at most %d", a.OpenPositions, l.MaxOpenPositions))
	c.add("daily loss", a.LossToday < l.MaxDailyLoss, fmt.Sprintf("%.2f USDT lost today", a.LossToday))
	ordersToday(c, a, l)
	return c.list
}

// RecheckArmed re-runs the checks of an armed ticket once its bar closed, the
// moment its limit is to be placed: Recheck's (the limits and the account
// now, the price not through the stop), and the limit rests (a short's at or
// above the price now, a long's at or below it) rather than filling at once.
func RecheckArmed(t Ticket, m Market, a Account, l Limits, tol Tolerance) []Check {
	cs := Recheck(t, m, a, l, tol)
	if _, ok := t.Armed(); !ok {
		return append(cs, Check{Name: "armed", OK: false, Detail: "the ticket is an armed limit entry"})
	}
	if m.Mark <= 0 {
		return cs
	}
	if t.Side == Long {
		return append(cs, Check{Name: "limit side", OK: t.Entry <= m.Mark,
			Detail: fmt.Sprintf("the buy limit at %s rests at or below the price now, %s", px(t.Entry, m), px(m.Mark, m))})
	}
	return append(cs, Check{Name: "limit side", OK: t.Entry >= m.Mark,
		Detail: fmt.Sprintf("the sell limit at %s rests at or above the price now, %s", px(t.Entry, m), px(m.Mark, m))})
}

// Passed reports whether every check passed.
func Passed(cs []Check) bool {
	if len(cs) == 0 {
		return false
	}
	for _, c := range cs {
		if !c.OK {
			return false
		}
	}
	return true
}

// Hash is the ticket's identity: what will be placed and the price it was
// sized at. Numbers are written at the contract's own precision, so the
// server and the executor hash the same string.
func Hash(t Ticket) string {
	s := strings.Join([]string{
		"v1", t.Venue, t.Symbol, string(t.Side), string(t.EntryType), fmtStep(t.Entry, t.TickSize),
		fmtStep(t.Qty, t.StepSize), fmtStep(t.Stop, t.TickSize), fmtStep(t.Target, t.TickSize),
		strconv.FormatFloat(t.Leverage, 'f', -1, 64), fmtStep(t.Mark, t.TickSize),
	}, "|") + targetsHash(t) + conditionsHash(t) + stopRulesHash(t) + trailHash(t) + replacesHash(t)
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// replacesHash binds the entry an order replaces; nothing without one, so
// every other ticket keeps its hash.
func replacesHash(t Ticket) string {
	r := t.Replaces
	if r == nil {
		return ""
	}
	return "|replaces:" + strings.Join([]string{r.ID, string(r.Side), fmtStep(r.Qty, t.StepSize), fmtStep(r.Price, t.TickSize), strconv.FormatBool(r.Armed)}, ",")
}

// VerifyShape is what can be checked without the account or the exchange: the
// numbers are coherent and the hash is the ticket's. kdraigo's server runs it
// on a ticket an executor sends, before anyone is asked to confirm it.
func VerifyShape(t Ticket) []Check {
	c := &checks{}
	c.add("unchanged", t.Hash != "" && Hash(t) == t.Hash, "the hash matches the ticket")
	entryOK := (t.EntryType == AtMarket && t.Entry == 0 && t.Price == t.Mark) || (t.EntryType == AtLimit && t.Entry > 0 && t.Price == t.Entry)
	c.add("plan", (t.Side == Long || t.Side == Short) && entryOK && t.Qty > 0 && t.Stop > 0 && t.Target > 0 && t.Leverage >= 1 && t.Mark > 0,
		"side, entry, quantity, stop, target, leverage and price are set")
	if t.Side == Long {
		c.add("shape", t.Stop < t.Price && t.Price < t.Target, "stop < entry < target")
	} else {
		c.add("shape", t.Target < t.Price && t.Price < t.Stop, "target < entry < stop")
	}
	if len(t.Targets) > 0 {
		ok, sum := len(t.Targets) >= 2 && len(t.Targets) <= MaxTargets && t.Targets[len(t.Targets)-1].Price == t.Target, 0.0
		for i, l := range t.Targets {
			sum += l.Qty
			if l.Qty <= 0 || (i > 0 && ((t.Side == Long && l.Price <= t.Targets[i-1].Price) || (t.Side == Short && l.Price >= t.Targets[i-1].Price))) {
				ok = false
			}
		}
		c.add("targets", ok && math.Abs(sum-t.Qty) <= t.StepSize/2, "the targets are in order away from the entry and their parts add up to the size")
	}
	conditionsShape(c, t)
	stopRulesShape(c, t)
	trailShape(c, t)
	if t.Replaces != nil {
		c.add("replaces", t.Replaces.ID != "" && (t.Replaces.Side == Long || t.Replaces.Side == Short) && t.Replaces.Qty > 0 && t.Replaces.Price > 0,
			"the entry it replaces is named, with its side, size and price")
	}
	c.add("checks", Passed(t.Checks), "every check passed when the ticket was built")
	return c.list
}

// ── helpers ──────────────────────────────────────────────────────────────────

type checks struct{ list []Check }

func (c *checks) add(name string, ok bool, detail string) bool {
	c.list = append(c.list, Check{Name: name, OK: ok, Detail: detail})
	return ok
}

func (c *checks) ok() bool { return Passed(c.list) }

func (t Ticket) finish(c *checks) Ticket {
	t.Checks = c.list
	t.OK = c.ok()
	t.Hash = Hash(t)
	return t
}

func minimums(m Market) string {
	parts := []string{}
	if m.MinQty > 0 {
		parts = append(parts, "at least "+fmtStep(m.MinQty, m.StepSize))
	}
	if m.MinNotional > 0 {
		parts = append(parts, fmt.Sprintf("worth at least %.2f USDT", m.MinNotional))
	}
	if len(parts) == 0 {
		return ""
	}
	return "; the contract takes " + strings.Join(parts, ", ")
}

func maxLev(m Market) string {
	if m.MaxLeverage > 0 {
		return fmt.Sprintf(", the contract's %vx", m.MaxLeverage)
	}
	return ""
}

func px(v float64, m Market) string { return fmtStep(v, m.TickSize) }

// fmtStep writes v at the precision its step implies.
func fmtStep(v, step float64) string {
	d := -1
	if step > 0 {
		d = int(math.Round(-math.Log10(step)))
		if d < 0 {
			d = 0
		}
		if d > 12 {
			d = 12
		}
	}
	return strconv.FormatFloat(v, 'f', d, 64)
}

// floorTo floors v to the step in whole steps, so 0.3/0.1 does not become 2.
func floorTo(v, step float64) float64 {
	if step <= 0 {
		return v
	}
	units := math.Floor(v/step + 1e-9)
	return roundTiny(units * step)
}

func nearest(v, step float64) float64 {
	if step <= 0 {
		return v
	}
	return roundTiny(math.Round(v/step) * step)
}

func roundTiny(v float64) float64 {
	scaled := v * 1e10
	if math.Abs(scaled) < 1e15 {
		return math.Round(scaled) / 1e10
	}
	return v
}
