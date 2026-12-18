package live

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kdraigo/dev_sdk/types"
)

// fakeTradFi is Binance futures with gold (TRADIFI_PERPETUAL) and BTC
// (PERPETUAL); order/test answers with answer (nil: Binance's yes).
type fakeTradFi struct {
	mu     sync.Mutex
	answer map[string]any
	status int
	tests  []url.Values
	keys   []string
}

func (f *fakeTradFi) serve(w http.ResponseWriter, r *http.Request) {
	var body any = map[string]any{}
	switch r.URL.Path {
	case "/fapi/v1/exchangeInfo":
		body = map[string]any{"symbols": []any{
			map[string]any{"symbol": "BTCUSDT", "status": "TRADING", "contractType": "PERPETUAL",
				"filters": []any{
					map[string]any{"filterType": "PRICE_FILTER", "tickSize": "0.10"},
					map[string]any{"filterType": "LOT_SIZE", "stepSize": "0.001", "minQty": "0.001"},
					map[string]any{"filterType": "MIN_NOTIONAL", "notional": "100"},
				}},
			map[string]any{"symbol": "XAUUSDT", "status": "TRADING", "contractType": "TRADIFI_PERPETUAL",
				"filters": []any{
					map[string]any{"filterType": "PRICE_FILTER", "tickSize": "0.01"},
					map[string]any{"filterType": "LOT_SIZE", "stepSize": "0.001", "minQty": "0.001"},
					map[string]any{"filterType": "MIN_NOTIONAL", "notional": "5"},
				}},
		}}
	case "/fapi/v1/premiumIndex":
		mark := "3677.28"
		if r.URL.Query().Get("symbol") == "BTCUSDT" {
			mark = "64998.5"
		}
		body = map[string]any{"symbol": r.URL.Query().Get("symbol"), "markPrice": mark}
	case "/fapi/v1/leverageBracket":
		body = []any{}
	case "/fapi/v1/order/test":
		f.mu.Lock()
		f.tests = append(f.tests, r.URL.Query())
		f.keys = append(f.keys, r.Header.Get("X-MBX-APIKEY"))
		answer, status := f.answer, f.status
		f.mu.Unlock()
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if answer != nil {
			w.WriteHeader(status)
			body = answer
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
	_ = json.NewEncoder(w).Encode(body)
}

func newTradFiClient(t *testing.T, f *fakeTradFi) *BinanceFuturesClient {
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	b := NewBinanceFuturesClient(&types.Config{Environment: types.EnvTestBinanceFutures})
	b.client = newFuturesClient(types.Credentials{APIKey: "k", APISecret: "s"})
	b.client.BaseURL = srv.URL
	return b
}

// Wiki bug #95: an account that has not signed Binance's TradFi-Perps
// agreement is told so before an order, in words; a signed one passes; a
// crypto perpetual costs no call.
func TestBinanceOrderAccess(t *testing.T) {
	f := &fakeTradFi{status: http.StatusBadRequest, answer: map[string]any{"code": -4411, "msg": "Please sign TradFi-Perps agreement contract fapi."}}
	b := newTradFiClient(t, f)
	ctx := context.Background()

	gold, err := b.Contract(ctx, "binance_futures", "XAUUSDT")
	require.NoError(t, err)
	assert.ErrorIs(t, b.OrderAccess(ctx, gold), ErrTradFiAgreement)
	require.Len(t, f.tests, 1)
	q := f.tests[0]
	assert.Equal(t, "XAUUSDT", q.Get("symbol"))
	assert.Equal(t, "BUY", q.Get("side"))
	assert.Equal(t, "MARKET", q.Get("type"))
	assert.Equal(t, "0.002", q.Get("quantity"), "the smallest size over the 5 USDT minimum at 3677.28")
	assert.NotEmpty(t, q.Get("timestamp"))
	assert.NotEmpty(t, q.Get("signature"))
	assert.Equal(t, "k", f.keys[0])

	f.answer = nil // signed
	assert.NoError(t, b.OrderAccess(ctx, gold))

	f.answer = map[string]any{"code": -2019, "msg": "Margin is insufficient."}
	assert.NoError(t, b.OrderAccess(ctx, gold), "the test is for the agreement only: the order says what else is wrong")

	btc, err := b.Contract(ctx, "binance_futures", "BTCUSDT")
	require.NoError(t, err)
	n := len(f.tests)
	assert.NoError(t, b.OrderAccess(ctx, btc))
	assert.Len(t, f.tests, n, "no test order for a crypto perpetual")
}

// What the order manager's --check prints comes from tradFiAccess: the
// contract tested and Binance's answer.
func TestBinanceTradFiAccess(t *testing.T) {
	f := &fakeTradFi{status: http.StatusBadRequest, answer: map[string]any{"code": -4411, "msg": "Please sign TradFi-Perps agreement contract fapi."}}
	b := newTradFiClient(t, f)
	ctx := context.Background()

	sym, err := b.tradFiAccess(ctx)
	assert.Equal(t, "XAUUSDT", sym)
	assert.ErrorIs(t, err, ErrTradFiAgreement)

	f.answer = nil
	sym, err = b.tradFiAccess(ctx)
	assert.Equal(t, "XAUUSDT", sym)
	assert.NoError(t, err)

	f.answer = map[string]any{"code": -2015, "msg": "Invalid API-key, IP, or permissions for action."}
	_, err = b.tradFiAccess(ctx)
	assert.ErrorContains(t, err, "Invalid API-key", "anything else is a check that could not tell")
	assert.NotErrorIs(t, err, ErrTradFiAgreement)
}

func TestTestQty(t *testing.T) {
	assert.InDelta(t, 0.002, testQty(&types.Contract{StepSize: 0.001, MinQty: 0.001, MinNotional: 5, Mark: 3677.28}), 1e-12)
	assert.InDelta(t, 1.0, testQty(&types.Contract{StepSize: 1, MinQty: 1, MinNotional: 5, Mark: 180}), 1e-12, "the minimum quantity when it is worth enough")
	assert.InDelta(t, 0.01, testQty(&types.Contract{StepSize: 0.01, MinQty: 0.01}), 1e-12, "no mark: the minimum quantity")
}
