package ordermanager

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kdraigo/dev_sdk/exchange/live"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The state carries the manager's limits, so the AI reads them before it
// proposes (agent feedback F7).
func TestState_Limits(t *testing.T) {
	e, _, _ := holdingRig(t)
	e.AsManager("bots-1")
	e.cfg.Limits.RiskPerMarket = map[string]float64{"XAUUSDT": 2}
	e.cfg.Limits.Markets = []string{"BTCUSDT", "XAUUSDT"}
	s, err := e.State(context.Background())
	require.NoError(t, err)
	require.NotNil(t, s.Limits)
	assert.Equal(t, ManagerLimits{
		RiskPerTrade: 10, RiskPerMarket: map[string]float64{"XAUUSDT": 2}, MaxPositionValue: 2000, Leverage: 3, MaxLeverage: 5,
		MaxOpenPositions: 2, MaxDailyLoss: 50, MaxEntryGap: 0.005, MaxLimitGap: 0.05, MinStopGap: 0.002,
		Markets: []string{"BTCUSDT", "XAUUSDT"}, PriceDrift: 0.003, RiskSlack: 0.1, LimitRestHours: 24, ArmMaxDays: 7, ArmDefaultHours: 48,
	}, *s.Limits)
	raw, err := json.Marshal(s)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"limits":{"risk_per_trade":10,"risk_per_market":{"XAUUSDT":2},"max_position_value":2000,`)
	assert.Contains(t, string(raw), `"limit_rest_hours":24,"arm_max_days":7,"arm_default_hours":48,"auto_allowed":false}`, "TradFi unknown: left out")

	s.Limits.RiskPerMarket["XAUUSDT"], s.Limits.Markets[0] = 9, "ETHUSDT"
	assert.Equal(t, 2.0, e.cfg.Limits.RiskPerMarket["XAUUSDT"], "the report is a copy")
	assert.Equal(t, "BTCUSDT", e.cfg.Limits.Markets[0])
}

// The TradFi check's answer is reported with the limits; an error that keeps
// it from telling leaves the last answer.
func TestState_TradFi(t *testing.T) {
	e, _, _ := holdingRig(t)
	e.AsManager("bots-1")
	var answer error
	calls := 0
	e.WithTradFi(func(context.Context) error { calls++; return answer })
	ctx := context.Background()
	tradFi := func() string {
		s, err := e.State(ctx)
		require.NoError(t, err)
		return s.Limits.TradFi
	}
	assert.Empty(t, tradFi(), "not checked yet")

	answer = live.ErrTradFiAgreement
	e.checkTradFi(ctx, e.tradFi)
	assert.Equal(t, TradFiNotSigned, tradFi())
	answer = nil
	e.checkTradFi(ctx, e.tradFi)
	assert.Equal(t, TradFiOpen, tradFi())
	answer = errors.New("server time: timeout")
	e.checkTradFi(ctx, e.tradFi)
	assert.Equal(t, TradFiOpen, tradFi(), "kept")
	answer = live.ErrNoTradFi
	e.checkTradFi(ctx, e.tradFi)
	assert.Equal(t, TradFiNone, tradFi())
	assert.Equal(t, 4, calls)

	// runTradFi checks at once, and stops with its context.
	answer = live.ErrTradFiAgreement
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); e.runTradFi(cctx) }()
	assert.Eventually(t, func() bool { return tradFi() == TradFiNotSigned }, 2*time.Second, 5*time.Millisecond)
	cancel()
	<-done
}

// Only a Binance futures account has a TradFi check.
func TestLiveTradFi(t *testing.T) {
	c := testConfig()
	assert.Nil(t, LiveTradFi(c, Keys{}), "bybit")
	c.Venue = "binance_futures"
	assert.NotNil(t, LiveTradFi(c, Keys{}))
}
