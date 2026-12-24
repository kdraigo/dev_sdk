package indicators

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/kdraigo/dev_sdk/types"
)

// feed gives a new manager one candle per close, with the high and the low one
// tick either side of it.
func feed(closes []float64, tick float64) *indicatorManager {
	im := NewIndicatorManager([]string{"binance"}, []string{"X"}).(*indicatorManager)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, c := range closes {
		im.Update(&types.Candle{
			Exchange: "binance", Symbol: "X", OpenTime: base.Add(time.Duration(i) * time.Minute),
			Open: c, High: c + tick, Low: c - tick, Close: c, Volume: 10,
		})
	}
	return im
}

// ramp rises by 1 per candle, which gives most trend indicators an exact value.
func ramp(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = 100 + float64(i)
	}
	return out
}

func near(got, want float64) bool { return math.Abs(got-want) <= 1e-9*math.Max(1, math.Abs(want)) }

// TestFirstValue checks that an indicator returns an error until its newest
// value exists, and the right value from the first candle that has one.
func TestFirstValue(t *testing.T) {
	const e, s = "binance", "X"
	last := func(n int) float64 { return 100 + float64(n-1) }
	for _, tc := range []struct {
		name  string
		bars  int // candles needed for the first value
		want  func(n int) float64
		value func(im *indicatorManager) ([]float64, error)
	}{
		{"SMA(14)", 14, func(n int) float64 { return last(n) - 6.5 }, func(im *indicatorManager) ([]float64, error) { return im.SMA(e, s, "close", 14) }},
		{"DEMA(14)", 27, last, func(im *indicatorManager) ([]float64, error) { return im.DEMA(e, s, "close", 14) }},
		{"TEMA(14)", 40, last, func(im *indicatorManager) ([]float64, error) { return im.TEMA(e, s, "close", 14) }},
		{"ADX(14)", 28, func(int) float64 { return 100 }, func(im *indicatorManager) ([]float64, error) { return im.ADX(e, s, 14) }},
		{"ADXR(14)", 41, func(int) float64 { return 100 }, func(im *indicatorManager) ([]float64, error) { return im.ADXR(e, s, 14) }},
		{"MACD line", 34, func(int) float64 { return 7 }, func(im *indicatorManager) ([]float64, error) {
			line, _, _, err := im.MACD(e, s, "close", 12, 26, 9)
			return line, err
		}},
		{"MACD signal", 34, func(int) float64 { return 7 }, func(im *indicatorManager) ([]float64, error) {
			_, signal, _, err := im.MACD(e, s, "close", 12, 26, 9)
			return signal, err
		}},
		{"Stoch %D", 18, func(int) float64 { return 100 * 14.0 / 15 }, func(im *indicatorManager) ([]float64, error) {
			_, d, err := im.Stoch(e, s, 14, 3, TypeSMA, 3, TypeSMA)
			return d, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for n := 1; n <= tc.bars+20; n++ {
				got, err := tc.value(feed(ramp(n), 1))
				if n < tc.bars {
					if err == nil {
						t.Fatalf("%d candles: no error, newest value %v; the first value needs %d", n, got[len(got)-1], tc.bars)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%d candles: %v", n, err)
				}
				if len(got) != n || !near(got[n-1], tc.want(n)) {
					t.Fatalf("%d candles: %d values, newest %v, want %v", n, len(got), got[len(got)-1], tc.want(n))
				}
			}
		})
	}
}

// TestHTDcPhase follows a 20-candle cycle, whose phase moves 18 degrees a candle.
func TestHTDcPhase(t *testing.T) {
	closes := make([]float64, 300)
	for i := range closes {
		closes[i] = 100 + 5*math.Sin(2*math.Pi*float64(i)/20)
	}
	phase, err := feed(closes, 1).HTDcPhase("binance", "X", "close")
	if err != nil {
		t.Fatal(err)
	}
	for i := 200; i < len(phase); i++ {
		step := math.Mod(phase[i]-phase[i-1]+360, 360)
		if math.Abs(step-18) > 1 {
			t.Fatalf("candle %d: phase moved %v degrees, want about 18", i, step)
		}
	}
}

func TestRSIUnmovedPriceIsNeutral(t *testing.T) {
	closes := make([]float64, 60)
	for i := range closes {
		closes[i] = 100
	}
	rsi, err := feed(closes, 0).RSI("binance", "X", "close", 14)
	if err != nil {
		t.Fatal(err)
	}
	if got := rsi[len(rsi)-1]; got != 50 {
		t.Fatalf("RSI of an unmoved price = %v, want 50", got)
	}
}

// TestBBLowPricedCoin checks that the bands do not depend on the price unit.
func TestBBLowPricedCoin(t *testing.T) {
	const scale = 1e-7
	big, small := make([]float64, 60), make([]float64, 60)
	for i := range big {
		big[i] = 85 + float64(i*7%5)/10
		small[i] = big[i] * scale
	}
	upper, _, lower, err := feed(big, .1).BB("binance", "X", "close", 20, 2, TypeSMA)
	if err != nil {
		t.Fatal(err)
	}
	upperSmall, _, lowerSmall, err := feed(small, .1*scale).BB("binance", "X", "close", 20, 2, TypeSMA)
	if err != nil {
		t.Fatal(err)
	}
	width, widthSmall := upper[59]-lower[59], upperSmall[59]-lowerSmall[59]
	if width <= 0 || !near(widthSmall/scale/width, 1) {
		t.Fatalf("band width %v at price 85, %v at 0.0000085", width, widthSmall)
	}
}

func TestInvalidParameters(t *testing.T) {
	im := feed(ramp(100), 1)
	if _, err := im.RSI("binance", "X", "close", 0); err == nil {
		t.Error("RSI with period 0: no error")
	}
	if _, err := im.ADX("binance", "X", -1); err == nil {
		t.Error("ADX with period -1: no error")
	}
	if _, err := im.MaVp("binance", "X", "close", make([]float64, 99), 2, 30, TypeSMA); err == nil {
		t.Error("MaVp with 99 periods for 100 candles: no error")
	}
	if got := SMA(ramp(100), 0); len(got) != 100 || got[99] != 0 {
		t.Errorf("SMA with period 0: %d values, newest %v, want 100 zeros", len(got), got[len(got)-1])
	}
	if got := SMA(nil, 14); len(got) != 0 {
		t.Errorf("SMA of no candles: %d values", len(got))
	}
}

// TestSuperTrendWarmUp checks that the first line has a real ATR behind it: on a
// ramp of 1 per candle with 3 between high and low, 3 ATRs below the midpoint.
func TestSuperTrendWarmUp(t *testing.T) {
	closes := ramp(40)
	high, low := make([]float64, 40), make([]float64, 40)
	for i, c := range closes {
		high[i], low[i] = c+1.5, c-1.5
	}
	got := SuperTrend(high, low, closes, 10, 3)
	for i, v := range got {
		want := 0.0
		if i >= 10 {
			want = closes[i] - 9
		}
		if !near(v, want) {
			t.Fatalf("candle %d: %v, want %v", i, v, want)
		}
	}
}

// wave returns the closes of an irregular price, with the high and low of each
// candle at different distances from it.
func wave(n int) (high, low, closes []float64) {
	for i := 0; i < n; i++ {
		x := float64(i + 9)
		c := math.Round(100*(100+8*math.Sin(x/7)+3*math.Sin(x/1.3)+x/20)) / 100
		closes = append(closes, c)
		high = append(high, c+1+float64(i*7%5)/4)
		low = append(low, c-1-float64(i*3%7)/4)
	}
	return high, low, closes
}

// TestEveryMethodWarmsUp calls every manager method after each candle. A method
// must fail until it has a newest value, and never return the zero of a warm-up.
func TestEveryMethodWarmsUp(t *testing.T) {
	const n = 160
	high, low, closes := wave(n)
	im := NewIndicatorManager([]string{"binance"}, []string{"X"}).(*indicatorManager)
	gen := reflect.TypeOf((*IndicatorsCalculatorGen)(nil)).Elem()
	answered := map[string]bool{}
	for i := 0; i < n; i++ {
		im.Update(&types.Candle{
			Exchange: "binance", Symbol: "X", OpenTime: time.Unix(int64(i)*60, 0),
			Open: closes[i] + 0.3, High: high[i], Low: low[i], Close: closes[i], Volume: float64(100 + i*37%50),
		})
		for m := 0; m < gen.NumMethod(); m++ {
			name := gen.Method(m).Name
			fn := reflect.ValueOf(im).MethodByName(name)
			args := []reflect.Value{reflect.ValueOf("binance"), reflect.ValueOf("X")}
			ints, floats := []int{5, 9, 7}, []float64{0.5, 0.05, 0.02, 0.02, 0.2, 0.02, 0.02, 0.2}
			points := []string{"close", "volume"}
			for a := 2; a < fn.Type().NumIn(); a++ {
				switch in := fn.Type().In(a); {
				case in == reflect.TypeOf(TypeSMA):
					args = append(args, reflect.ValueOf(TypeSMA))
				case in.Kind() == reflect.Int:
					args, ints = append(args, reflect.ValueOf(ints[0])), ints[1:]
				case in.Kind() == reflect.Float64:
					args, floats = append(args, reflect.ValueOf(floats[0])), floats[1:]
				case in.Kind() == reflect.String:
					args, points = append(args, reflect.ValueOf(points[0])), points[1:]
				default:
					periods := make([]float64, i+1)
					for j := range periods {
						periods[j] = float64(5 + j%5)
					}
					args = append(args, reflect.ValueOf(periods))
				}
			}
			out := fn.Call(args)
			if !out[len(out)-1].IsNil() {
				if answered[name] {
					t.Fatalf("%s: error again at %d candles", name, i+1)
				}
				continue
			}
			if answered[name] {
				continue
			}
			answered[name] = true
			for k, o := range out[:len(out)-1] {
				s := o.Interface().([]float64)
				if len(s) != i+1 {
					t.Errorf("%s: %d values for %d candles", name, len(s), i+1)
				} else if name != "HTTrendMode" && s[i] == 0 {
					t.Errorf("%s: output %d is 0 at its first value, %d candles", name, k, i+1)
				}
			}
		}
	}
	if len(answered) != gen.NumMethod() {
		t.Errorf("%d of %d methods gave a value", len(answered), gen.NumMethod())
	}
}

// TestKnownValues checks functions with several outputs or parameters, which are
// easy to mix up, against values computed separately from the textbook formulas.
func TestKnownValues(t *testing.T) {
	high, low, closes := wave(160)
	line, signal, hist := MACD(closes, 12, 26, 9)
	k, d := Stoch(high, low, closes, 14, 5, TypeSMA, 3, TypeSMA)
	aroonDown, aroonUp := Aroon(high, low, 14)
	upper, middle, lower := BB(closes, 20, 1.5, TypeSMA)
	minIndex, maxIndex := MinMaxIndex(closes, 20)
	for _, tc := range []struct {
		name string
		got  []float64
		want float64
	}{
		{"MACD line", line, -2.2563858366308835},
		{"MACD signal", signal, -1.9326521416695592},
		{"MACD histogram", hist, -0.3237336949613243},
		{"Stoch %K", k, 41.903836889108675},
		{"Stoch %D", d, 38.28666393490855},
		{"Aroon down", aroonDown, 800.0 / 14},
		{"Aroon up", aroonUp, 200.0 / 14},
		{"+DI", PlusDI(high, low, closes, 14), 17.105850935929137},
		{"-DI", MinusDI(high, low, closes, 14), 26.229862167040665},
		{"BB upper", upper, 111.90470652427683},
		{"BB middle", middle, 104.7815},
		{"BB lower", lower, 97.65829347572318},
		{"MinMaxIndex min", minIndex, 153},
		{"MinMaxIndex max", maxIndex, 140},
	} {
		if got := tc.got[len(tc.got)-1]; !near(got, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, got, tc.want)
		}
	}
}
