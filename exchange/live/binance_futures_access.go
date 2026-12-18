package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/adshao/go-binance/v2/common"
	"github.com/adshao/go-binance/v2/futures"

	"github.com/kdraigo/dev_sdk/types"
)

// Binance lists gold, silver, oil, stocks and ETFs as TRADIFI_PERPETUAL. An
// account trades them only once it signed Binance's TradFi-Perps agreement,
// and nothing in the read calls (exchangeInfo, leverage brackets, the account)
// shows whether it has: only an order does, refused with -4411 (wiki bug #95).
// So before an order on such a contract a test order goes out: Binance checks
// it like an order and never sends it to the matching engine.

// tradFiContract is Binance's contract type for the TradFi perpetuals.
const tradFiContract = "TRADIFI_PERPETUAL"

// tradFiAgreementCode is Binance's answer to an order on a TradFi contract
// from an account that has not signed the agreement.
const tradFiAgreementCode = -4411

// ErrTradFiAgreement is the plain sentence for Binance's -4411.
var ErrTradFiAgreement = errors.New("this account has not signed Binance's TradFi-Perps agreement, which gold, silver, oil, stock and ETF " +
	"perpetuals need: the account's owner signs it on Binance (open a TradFi contract such as XAUUSDT in the futures app and accept it; " +
	"a sub-account without a login signs it through the API with its own key, POST /fapi/v1/stock/contract), then the order can go")

// ErrNoTradFi says the network lists no TradFi perpetual to test with.
var ErrNoTradFi = errors.New("no TradFi perpetual is listed on this network")

// OrderAccess says whether Binance lets this account place orders on the
// contract. For a TradFi perpetual it sends a test order and returns
// ErrTradFiAgreement when Binance answers -4411; any other contract passes
// without a call. Any other outcome of the test, an error on the way
// included, returns nil: the test is there for the agreement, and the order
// itself says what else is wrong.
func (b *BinanceFuturesClient) OrderAccess(ctx context.Context, c *types.Contract) error {
	if b.client == nil || c == nil || c.Type != tradFiContract {
		return nil
	}
	err := b.testOrder(ctx, c)
	if isTradFiAgreement(err) {
		return ErrTradFiAgreement
	}
	if err != nil {
		log.Printf("Binance futures: test order on %s: %v", c.Symbol, err)
	}
	return nil
}

// TradFiAccess tells, changing nothing on the account, whether the key's
// account may trade Binance's TradFi perpetuals: it reads XAUUSDT's rules (or
// the first TradFi contract's, when gold is not listed) and sends a test
// order. It returns the contract it tested and nil (open), ErrTradFiAgreement
// (not signed), ErrNoTradFi, or the error that kept it from telling. It needs
// no prepared session and leaves the package's testnet switch as it is.
func TradFiAccess(ctx context.Context, env types.Environment, creds types.Credentials) (string, error) {
	if !IsBinanceFutures(env) {
		return "", fmt.Errorf("environment %q is not Binance futures", env)
	}
	b := NewBinanceFuturesClient(&types.Config{Environment: env, Credentials: creds})
	b.client = newFuturesClient(creds)
	b.client.BaseURL = futures.BaseApiMainUrl
	if env == types.EnvTestBinanceFutures {
		b.client.BaseURL = futures.BaseApiTestnetUrl
	}
	if _, err := b.client.NewSetServerTimeService().Do(ctx); err != nil {
		return "", fmt.Errorf("server time: %w", err)
	}
	return b.tradFiAccess(ctx)
}

// tradFiAccess is TradFiAccess on a client ready to sign.
func (b *BinanceFuturesClient) tradFiAccess(ctx context.Context) (string, error) {
	sym, err := b.tradFiSymbol(ctx)
	if err != nil {
		return "", err
	}
	c, err := b.Contract(ctx, "binance_futures", sym)
	if err != nil {
		return sym, err
	}
	if err := b.testOrder(ctx, c); err != nil {
		if isTradFiAgreement(err) {
			return sym, ErrTradFiAgreement
		}
		return sym, fmt.Errorf("test order: %w", err)
	}
	return sym, nil
}

// tradFiSymbol picks the TradFi contract to test with: XAUUSDT when it
// trades, else the first trading one.
func (b *BinanceFuturesClient) tradFiSymbol(ctx context.Context) (string, error) {
	info, err := b.client.NewExchangeInfoService().Do(ctx)
	if err != nil {
		return "", fmt.Errorf("exchangeInfo: %w", err)
	}
	first := ""
	for _, s := range info.Symbols {
		if string(s.ContractType) != tradFiContract || s.Status != "TRADING" {
			continue
		}
		if s.Symbol == "XAUUSDT" {
			return s.Symbol, nil
		}
		if first == "" {
			first = s.Symbol
		}
	}
	if first == "" {
		return "", ErrNoTradFi
	}
	return first, nil
}

// testOrder sends POST /fapi/v1/order/test: a market buy of the smallest size
// the contract takes (so a size rule cannot answer first), signed like the
// client's own requests. nil is Binance's yes; a refusal is a *common.APIError.
func (b *BinanceFuturesClient) testOrder(ctx context.Context, c *types.Contract) error {
	cl := b.client
	q := url.Values{}
	q.Set("symbol", c.Symbol)
	q.Set("side", "BUY")
	q.Set("type", "MARKET")
	q.Set("quantity", formatStep(testQty(c), c.StepSize))
	q.Set("recvWindow", "5000")
	q.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli()-cl.TimeOffset, 10))
	kt := cl.KeyType
	if kt == "" {
		kt = common.KeyTypeHmac
	}
	sign, err := common.SignFunc(kt)
	if err != nil {
		return err
	}
	payload := q.Encode()
	sig, err := sign(cl.SecretKey, payload)
	if err != nil {
		return fmt.Errorf("signing: %w", err)
	}
	full := cl.BaseURL + "/fapi/v1/order/test?" + payload + "&" + url.Values{"signature": {*sig}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, full, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-MBX-APIKEY", cl.APIKey)
	hc := cl.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 400 {
		return nil
	}
	apiErr := &common.APIError{}
	if json.Unmarshal(body, apiErr) == nil && apiErr.Code != 0 {
		return apiErr
	}
	return fmt.Errorf("order/test: http %d", resp.StatusCode)
}

// testQty is the smallest quantity the contract takes at its mark: the
// minimum quantity, raised to the minimum order value with 10% to spare.
func testQty(c *types.Contract) float64 {
	q := c.MinQty
	if c.Mark > 0 && c.MinNotional > 0 && c.StepSize > 0 {
		q = math.Max(q, math.Ceil(c.MinNotional*1.1/c.Mark/c.StepSize)*c.StepSize)
	}
	if q <= 0 {
		q = c.StepSize
	}
	return q
}

func isTradFiAgreement(err error) bool {
	var apiErr *common.APIError
	return errors.As(err, &apiErr) && apiErr.Code == tradFiAgreementCode
}
