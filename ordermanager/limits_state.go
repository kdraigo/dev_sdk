package ordermanager

import (
	"context"
	"errors"
	"time"

	"github.com/kdraigo/dev_sdk/exchange/live"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/types"
)

// ManagerLimits is what an order manager allows, as its orders file sets it:
// reported with its state, so the AI reads the limits before it proposes
// instead of learning one from a refused order (agent feedback F7,
// 2026-12-18). Nothing in it is secret. Amounts are USDT, gaps fractions
// (0.005 = 0.5%).
type ManagerLimits struct {
	// RiskPerTrade is the most a trade loses if its stop fills; RiskPerMarket
	// replaces it for the contracts it names.
	RiskPerTrade     float64            `json:"risk_per_trade"`
	RiskPerMarket    map[string]float64 `json:"risk_per_market,omitempty"`
	MaxPositionValue float64            `json:"max_position_value"`
	Leverage         float64            `json:"leverage"`
	MaxLeverage      float64            `json:"max_leverage"`
	MaxOpenPositions int                `json:"max_open_positions"`
	// MaxDailyLoss: no new position once today's (UTC) realized loss reaches it.
	MaxDailyLoss    float64 `json:"max_daily_loss"`
	MaxOrdersPerDay int     `json:"max_orders_per_day,omitempty"`
	MinRewardToRisk float64 `json:"min_reward_to_risk,omitempty"`
	// MaxEntryGap: an entry at market, from the price now. MaxLimitGap: a
	// limit entry, from the price now, or from its arm level when armed.
	// MinStopGap: the stop, from the entry.
	MaxEntryGap float64 `json:"max_entry_gap"`
	MaxLimitGap float64 `json:"max_limit_gap"`
	MinStopGap  float64 `json:"min_stop_gap"`
	// Markets, when set, are the only contracts a position may open on.
	Markets []string `json:"markets,omitempty"`
	// PriceDrift is how far the price may move between the Confirm and the
	// placing of an entry at market; RiskSlack how far over the risk the loss
	// at the stop may then be.
	PriceDrift float64 `json:"price_drift"`
	RiskSlack  float64 `json:"risk_slack"`
	// LimitRestHours is how long a placed limit entry rests before it is
	// cancelled unfilled; ArmMaxDays the longest an armed entry waits for its
	// bar, ArmDefaultHours how long when the order names no time.
	LimitRestHours  float64 `json:"limit_rest_hours"`
	ArmMaxDays      float64 `json:"arm_max_days"`
	ArmDefaultHours float64 `json:"arm_default_hours"`
	// AutoAllowed: it places without the user's Confirm.
	AutoAllowed bool `json:"auto_allowed"`
	// TradFi is whether the account may trade TradFi perpetuals (gold, oil,
	// stocks, ETFs): TradFiOpen, TradFiNotSigned or TradFiNone; empty when
	// not known (not checked yet, or not a Binance account).
	TradFi string `json:"tradfi,omitempty"`
}

// What ManagerLimits.TradFi says.
const (
	TradFiOpen      = "open"
	TradFiNotSigned = "not_signed" // Binance's TradFi-Perps agreement is not signed
	TradFiNone      = "none"       // no TradFi perpetual is listed on the network
)

// limitsState is the limits for the state report.
func (e *Executor) limitsState() *ManagerLimits {
	l := e.cfg.Limits
	m := &ManagerLimits{
		RiskPerTrade: l.RiskPerTrade, MaxPositionValue: l.MaxPositionValue, Leverage: l.Leverage, MaxLeverage: l.MaxLeverage,
		MaxOpenPositions: l.MaxOpenPositions, MaxDailyLoss: l.MaxDailyLoss, MaxOrdersPerDay: l.MaxOrdersPerDay,
		MinRewardToRisk: l.MinRewardToRisk, MaxEntryGap: l.MaxEntryGap, MaxLimitGap: l.MaxLimitGap, MinStopGap: l.MinStopGap,
		PriceDrift: e.cfg.Tolerance.PriceDrift, RiskSlack: e.cfg.Tolerance.RiskSlack,
		LimitRestHours: limitTTL.Hours(), ArmMaxDays: orderplan.MaxConditionWait.Hours() / 24, ArmDefaultHours: orderplan.DefaultArmWait.Hours(),
		AutoAllowed: e.cfg.AutoAllowed,
	}
	if len(l.RiskPerMarket) > 0 {
		m.RiskPerMarket = make(map[string]float64, len(l.RiskPerMarket))
		for k, v := range l.RiskPerMarket {
			m.RiskPerMarket[k] = v
		}
	}
	if len(l.Markets) > 0 {
		m.Markets = append([]string(nil), l.Markets...)
	}
	e.mu.Lock()
	m.TradFi = e.tradFiStatus
	e.mu.Unlock()
	return m
}

// WithTradFi has the order manager check, now and every tradFiEvery, whether
// its account may trade TradFi perpetuals, and report it with its limits.
// check answers nil (open), live.ErrTradFiAgreement, live.ErrNoTradFi, or the
// error that kept it from telling (the last answer stays).
func (e *Executor) WithTradFi(check func(ctx context.Context) error) *Executor {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tradFi = check
	return e
}

// LiveTradFi is WithTradFi's check for the account of keys: a test order on a
// TradFi contract, which Binance never matches (live.TradFiAccess). Nil when
// the venue is not Binance futures.
func LiveTradFi(cfg *Config, keys Keys) func(ctx context.Context) error {
	if cfg.Venue != "binance_futures" {
		return nil
	}
	return func(ctx context.Context) error {
		_, err := live.TradFiAccess(ctx, cfg.Environment(), types.Credentials{APIKey: keys.APIKey, APISecret: keys.APISecret})
		return err
	}
}

// tradFiEvery is how often the TradFi check runs: signing the agreement opens
// the account within the hour.
const tradFiEvery = time.Hour

// runTradFi runs the TradFi check now and every tradFiEvery until ctx ends.
func (e *Executor) runTradFi(ctx context.Context) {
	e.mu.Lock()
	check := e.tradFi
	e.mu.Unlock()
	if check == nil {
		return
	}
	t := time.NewTicker(tradFiEvery)
	defer t.Stop()
	for {
		e.checkTradFi(ctx, check)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// checkTradFi runs check once and keeps what it says.
func (e *Executor) checkTradFi(parent context.Context, check func(ctx context.Context) error) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	status, err := "", check(ctx)
	switch {
	case err == nil:
		status = TradFiOpen
	case errors.Is(err, live.ErrTradFiAgreement):
		status = TradFiNotSigned
	case errors.Is(err, live.ErrNoTradFi):
		status = TradFiNone
	default:
		if parent.Err() == nil {
			e.logf("orders: checking TradFi access: %v", err)
		}
		return
	}
	e.mu.Lock()
	e.tradFiStatus = status
	e.mu.Unlock()
}
