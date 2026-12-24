package indicators

import talib "ta-lib.github.io/go"

// MaType represents moving average type
type MaType = talib.MAType

// Moving average type constants
const (
	TypeSMA   = talib.MATypeSMA   // Simple Moving Average
	TypeEMA   = talib.MATypeEMA   // Exponential Moving Average
	TypeWMA   = talib.MATypeWMA   // Weighted Moving Average
	TypeDEMA  = talib.MATypeDEMA  // Double Exponential Moving Average
	TypeTEMA  = talib.MATypeTEMA  // Triple Exponential Moving Average
	TypeTRIMA = talib.MATypeTRIMA // Triangular Moving Average
	TypeKAMA  = talib.MATypeKAMA  // Kaufman Adaptive Moving Average
	TypeMAMA  = talib.MATypeMAMA  // MESA Adaptive Moving Average
	TypeT3MA  = talib.MATypeT3    // Triple Exponential Moving Average with T3 smoothing
)

// core computes every indicator. Its settings stay at TA-Lib's defaults, so
// concurrent calls can share it.
var core = talib.NewCore()

// align moves the values TA-Lib wrote at the start of out to the bars they
// belong to and zero-fills the warm-up before them. A call TA-Lib refuses,
// because a parameter is out of range or the inputs differ in length, gives
// zeros on every bar.
func align(out []float64, r talib.OutRange, err error) []float64 {
	if err != nil {
		clear(out)
		return out
	}
	copy(out[r.BegIdx:], out[:r.NBElement])
	clear(out[:r.BegIdx])
	return out
}

// alignInts is align for the functions whose TA-Lib output is an integer.
func alignInts(in []int32, r talib.OutRange, err error) []float64 {
	out := make([]float64, len(in))
	if err == nil {
		for i, v := range in[:r.NBElement] {
			out[r.BegIdx+i] = float64(v)
		}
	}
	return out
}

// ------------------------------------------
// Overlap Studies (Moving Averages, Bands)
// ------------------------------------------

// BB calculates Bollinger Bands
// Returns upper, middle, and lower bands
func BB(input []float64, period int, deviation float64, maType MaType) ([]float64, []float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	out2 := make([]float64, len(input))
	r, err := core.BBANDS(0, len(input)-1, input, period, deviation, deviation, maType, out0, out1, out2)
	return align(out0, r, err), align(out1, r, err), align(out2, r, err)
}

// DEMA calculates Double Exponential Moving Average
func DEMA(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.DEMA(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// EMA calculates Exponential Moving Average
func EMA(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.EMA(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// HTTrendline calculates Hilbert Transform - Instantaneous Trendline
func HTTrendline(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.HT_TRENDLINE(0, len(input)-1, input, out)
	return align(out, r, err)
}

// KAMA calculates Kaufman Adaptive Moving Average
func KAMA(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.KAMA(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// MA calculates Moving Average with specified type
func MA(input []float64, period int, maType MaType) []float64 {
	out := make([]float64, len(input))
	r, err := core.MA(0, len(input)-1, input, period, maType, out)
	return align(out, r, err)
}

// MAMA calculates MESA Adaptive Moving Average
// Returns MAMA and FAMA (Following Adaptive Moving Average)
func MAMA(input []float64, fastLimit float64, slowLimit float64) ([]float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	r, err := core.MAMA(0, len(input)-1, input, fastLimit, slowLimit, out0, out1)
	return align(out0, r, err), align(out1, r, err)
}

// MaVp calculates Moving Average with Variable Period
func MaVp(input []float64, periods []float64, minPeriod int, maxPeriod int, maType MaType) []float64 {
	out := make([]float64, len(input))
	r, err := core.MAVP(0, len(input)-1, input, periods, minPeriod, maxPeriod, maType, out)
	return align(out, r, err)
}

// MidPoint calculates MidPoint over period
func MidPoint(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.MIDPOINT(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// MidPrice calculates MidPrice over period
func MidPrice(high []float64, low []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.MIDPRICE(0, len(high)-1, high, low, period, out)
	return align(out, r, err)
}

// SAR calculates Parabolic SAR (Stop And Reverse)
func SAR(high []float64, low []float64, acceleration float64, maximum float64) []float64 {
	out := make([]float64, len(high))
	r, err := core.SAR(0, len(high)-1, high, low, acceleration, maximum, out)
	return align(out, r, err)
}

// SARExt calculates Parabolic SAR - Extended
func SARExt(high []float64, low []float64,
	startValue float64,
	offsetOnReverse float64,
	accelerationInitLong float64,
	accelerationLong float64,
	accelerationMaxLong float64,
	accelerationInitShort float64,
	accelerationShort float64,
	accelerationMaxShort float64) []float64 {
	out := make([]float64, len(high))
	r, err := core.SAREXT(0, len(high)-1, high, low, startValue, offsetOnReverse, accelerationInitLong, accelerationLong, accelerationMaxLong, accelerationInitShort, accelerationShort, accelerationMaxShort, out)
	return align(out, r, err)
}

// SMA calculates Simple Moving Average
func SMA(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.SMA(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// T3 calculates Triple Exponential Moving Average (T3)
func T3(input []float64, period int, vFactor float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.T3(0, len(input)-1, input, period, vFactor, out)
	return align(out, r, err)
}

// TEMA calculates Triple Exponential Moving Average
func TEMA(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.TEMA(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// TRIMA calculates Triangular Moving Average
func TRIMA(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.TRIMA(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// WMA calculates Weighted Moving Average
func WMA(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.WMA(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// ---------------------------------------
// Momentum Indicators
// ---------------------------------------

// ADX calculates Average Directional Movement Index
func ADX(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.ADX(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// ADXR calculates Average Directional Movement Index Rating
func ADXR(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.ADXR(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// APO calculates Absolute Price Oscillator
func APO(input []float64, fastPeriod int, slowPeriod int, maType MaType) []float64 {
	out := make([]float64, len(input))
	r, err := core.APO(0, len(input)-1, input, fastPeriod, slowPeriod, maType, out)
	return align(out, r, err)
}

// Aroon calculates Aroon indicator
// Returns aroonDown and aroonUp
func Aroon(high []float64, low []float64, period int) ([]float64, []float64) {
	out0 := make([]float64, len(high))
	out1 := make([]float64, len(high))
	r, err := core.AROON(0, len(high)-1, high, low, period, out0, out1)
	return align(out0, r, err), align(out1, r, err)
}

// AroonOsc calculates Aroon Oscillator
func AroonOsc(high []float64, low []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.AROONOSC(0, len(high)-1, high, low, period, out)
	return align(out, r, err)
}

// BOP calculates Balance Of Power
func BOP(open []float64, high []float64, low []float64, close []float64) []float64 {
	out := make([]float64, len(open))
	r, err := core.BOP(0, len(open)-1, open, high, low, close, out)
	return align(out, r, err)
}

// CMO calculates Chande Momentum Oscillator
func CMO(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.CMO(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// CCI calculates Commodity Channel Index
func CCI(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.CCI(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// DX calculates Directional Movement Index
func DX(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.DX(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// MACD calculates Moving Average Convergence/Divergence
// Returns MACD, signal, and histogram
func MACD(input []float64, fastPeriod int, slowPeriod int, signalPeriod int) ([]float64, []float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	out2 := make([]float64, len(input))
	r, err := core.MACD(0, len(input)-1, input, fastPeriod, slowPeriod, signalPeriod, out0, out1, out2)
	return align(out0, r, err), align(out1, r, err), align(out2, r, err)
}

// MACDExt calculates MACD with controllable MA types
// Returns MACD, signal, and histogram
func MACDExt(input []float64, fastPeriod int, fastMAType MaType, slowPeriod int, slowMAType MaType,
	signalPeriod int, signalMAType MaType) ([]float64, []float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	out2 := make([]float64, len(input))
	r, err := core.MACDEXT(0, len(input)-1, input, fastPeriod, fastMAType, slowPeriod, slowMAType, signalPeriod, signalMAType, out0, out1, out2)
	return align(out0, r, err), align(out1, r, err), align(out2, r, err)
}

// MACDFix calculates MACD with fixed 12/26 periods
// Returns MACD, signal, and histogram
func MACDFix(input []float64, signalPeriod int) ([]float64, []float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	out2 := make([]float64, len(input))
	r, err := core.MACDFIX(0, len(input)-1, input, signalPeriod, out0, out1, out2)
	return align(out0, r, err), align(out1, r, err), align(out2, r, err)
}

// MinusDI calculates Minus Directional Indicator
func MinusDI(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.MINUS_DI(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// MinusDM calculates Minus Directional Movement
func MinusDM(high []float64, low []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.MINUS_DM(0, len(high)-1, high, low, period, out)
	return align(out, r, err)
}

// MFI calculates Money Flow Index
func MFI(high []float64, low []float64, close []float64, volume []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.MFI(0, len(high)-1, high, low, close, volume, period, out)
	return align(out, r, err)
}

// Momentum calculates momentum indicator
func Momentum(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.MOM(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// PlusDI calculates Plus Directional Indicator
func PlusDI(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.PLUS_DI(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// PlusDM calculates Plus Directional Movement
func PlusDM(high []float64, low []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.PLUS_DM(0, len(high)-1, high, low, period, out)
	return align(out, r, err)
}

// PPO calculates Percentage Price Oscillator
func PPO(input []float64, fastPeriod int, slowPeriod int, maType MaType) []float64 {
	out := make([]float64, len(input))
	r, err := core.PPO(0, len(input)-1, input, fastPeriod, slowPeriod, maType, out)
	return align(out, r, err)
}

// ROCP calculates Rate of Change Percentage: (price-prevPrice)/prevPrice
func ROCP(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.ROCP(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// ROC calculates Rate of Change: ((price/prevPrice)-1)*100
func ROC(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.ROC(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// ROCR calculates Rate of Change Ratio: (price/prevPrice)
func ROCR(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.ROCR(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// ROCR100 calculates Rate of Change Ratio 100 scale: (price/prevPrice)*100
func ROCR100(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.ROCR100(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// RSI calculates Relative Strength Index
func RSI(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.RSI(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// Stoch calculates Slow Stochastic Indicator
// Returns slowK and slowD
func Stoch(high []float64, low []float64, close []float64, fastKPeriod int, slowKPeriod int,
	slowKMAType MaType, slowDPeriod int, slowDMAType MaType) ([]float64, []float64) {
	out0 := make([]float64, len(high))
	out1 := make([]float64, len(high))
	r, err := core.STOCH(0, len(high)-1, high, low, close, fastKPeriod, slowKPeriod, slowKMAType, slowDPeriod, slowDMAType, out0, out1)
	return align(out0, r, err), align(out1, r, err)
}

// StochF calculates Fast Stochastic Indicator
// Returns fastK and fastD
func StochF(high []float64, low []float64, close []float64, fastKPeriod int, fastDPeriod int,
	fastDMAType MaType) ([]float64, []float64) {
	out0 := make([]float64, len(high))
	out1 := make([]float64, len(high))
	r, err := core.STOCHF(0, len(high)-1, high, low, close, fastKPeriod, fastDPeriod, fastDMAType, out0, out1)
	return align(out0, r, err), align(out1, r, err)
}

// StochRSI calculates Stochastic RSI
// Returns fastK and fastD
func StochRSI(input []float64, period int, fastKPeriod int, fastDPeriod int, fastDMAType MaType) ([]float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	r, err := core.STOCHRSI(0, len(input)-1, input, period, fastKPeriod, fastDPeriod, fastDMAType, out0, out1)
	return align(out0, r, err), align(out1, r, err)
}

// Trix calculates TRIX - 1-day Rate-of-Change of a Triple Smooth EMA
func Trix(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.TRIX(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// UltOsc calculates Ultimate Oscillator
func UltOsc(high []float64, low []float64, close []float64, period1 int, period2 int, period3 int) []float64 {
	out := make([]float64, len(high))
	r, err := core.ULTOSC(0, len(high)-1, high, low, close, period1, period2, period3, out)
	return align(out, r, err)
}

// WilliamsR calculates Williams' %R
func WilliamsR(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.WILLR(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// ---------------------------------------
// Volume Indicators
// ---------------------------------------

// Ad calculates Chaikin A/D Line
func Ad(high []float64, low []float64, close []float64, volume []float64) []float64 {
	out := make([]float64, len(high))
	r, err := core.AD(0, len(high)-1, high, low, close, volume, out)
	return align(out, r, err)
}

// AdOsc calculates Chaikin A/D Oscillator
func AdOsc(high []float64, low []float64, close []float64, volume []float64, fastPeriod int, slowPeriod int) []float64 {
	out := make([]float64, len(high))
	r, err := core.ADOSC(0, len(high)-1, high, low, close, volume, fastPeriod, slowPeriod, out)
	return align(out, r, err)
}

// OBV calculates On Balance Volume
func OBV(input []float64, volume []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.OBV(0, len(input)-1, input, volume, out)
	return align(out, r, err)
}

// ---------------------------------------
// Volatility Indicators
// ---------------------------------------

// ATR calculates Average True Range
func ATR(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.ATR(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// NATR calculates Normalized Average True Range
func NATR(high []float64, low []float64, close []float64, period int) []float64 {
	out := make([]float64, len(high))
	r, err := core.NATR(0, len(high)-1, high, low, close, period, out)
	return align(out, r, err)
}

// TRANGE calculates True Range
func TRANGE(high []float64, low []float64, close []float64) []float64 {
	out := make([]float64, len(high))
	r, err := core.TRANGE(0, len(high)-1, high, low, close, out)
	return align(out, r, err)
}

// ---------------------------------------
// Price Transform Functions
// ---------------------------------------

// AvgPrice calculates Average Price
func AvgPrice(open []float64, high []float64, low []float64, close []float64) []float64 {
	out := make([]float64, len(open))
	r, err := core.AVGPRICE(0, len(open)-1, open, high, low, close, out)
	return align(out, r, err)
}

// MedPrice calculates Median Price
func MedPrice(high []float64, low []float64) []float64 {
	out := make([]float64, len(high))
	r, err := core.MEDPRICE(0, len(high)-1, high, low, out)
	return align(out, r, err)
}

// TypPrice calculates Typical Price
func TypPrice(high []float64, low []float64, close []float64) []float64 {
	out := make([]float64, len(high))
	r, err := core.TYPPRICE(0, len(high)-1, high, low, close, out)
	return align(out, r, err)
}

// WCLPrice calculates Weighted Close Price
func WCLPrice(high []float64, low []float64, close []float64) []float64 {
	out := make([]float64, len(high))
	r, err := core.WCLPRICE(0, len(high)-1, high, low, close, out)
	return align(out, r, err)
}

// ---------------------------------------
// Cycle Indicator Functions
// ---------------------------------------

// HTDcPeriod calculates Hilbert Transform - Dominant Cycle Period
func HTDcPeriod(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.HT_DCPERIOD(0, len(input)-1, input, out)
	return align(out, r, err)
}

// HTDcPhase calculates Hilbert Transform - Dominant Cycle Phase
func HTDcPhase(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.HT_DCPHASE(0, len(input)-1, input, out)
	return align(out, r, err)
}

// HTPhasor calculates Hilbert Transform - Phasor Components
// Returns inPhase and quadrature
func HTPhasor(input []float64) ([]float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	r, err := core.HT_PHASOR(0, len(input)-1, input, out0, out1)
	return align(out0, r, err), align(out1, r, err)
}

// HTSine calculates Hilbert Transform - SineWave
// Returns sine and leadSine
func HTSine(input []float64) ([]float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	r, err := core.HT_SINE(0, len(input)-1, input, out0, out1)
	return align(out0, r, err), align(out1, r, err)
}

// HTTrendMode calculates Hilbert Transform - Trend vs Cycle Mode
func HTTrendMode(input []float64) []float64 {
	out := make([]int32, len(input))
	r, err := core.HT_TRENDMODE(0, len(input)-1, input, out)
	return alignInts(out, r, err)
}

// ---------------------------------------
// Statistic Functions
// ---------------------------------------

// Beta calculates Beta
func Beta(input0 []float64, input1 []float64, period int) []float64 {
	out := make([]float64, len(input0))
	r, err := core.BETA(0, len(input0)-1, input0, input1, period, out)
	return align(out, r, err)
}

// Correl calculates Pearson's Correlation Coefficient (r)
func Correl(input0 []float64, input1 []float64, period int) []float64 {
	out := make([]float64, len(input0))
	r, err := core.CORREL(0, len(input0)-1, input0, input1, period, out)
	return align(out, r, err)
}

// LinearReg calculates Linear Regression
func LinearReg(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.LINEARREG(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// LinearRegAngle calculates Linear Regression Angle
func LinearRegAngle(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.LINEARREG_ANGLE(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// LinearRegIntercept calculates Linear Regression Intercept
func LinearRegIntercept(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.LINEARREG_INTERCEPT(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// LinearRegSlope calculates Linear Regression Slope
func LinearRegSlope(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.LINEARREG_SLOPE(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// StdDev calculates Standard Deviation
func StdDev(input []float64, period int, nbDev float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.STDDEV(0, len(input)-1, input, period, nbDev, out)
	return align(out, r, err)
}

// TSF calculates Time Series Forecast
func TSF(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.TSF(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// Var calculates Variance
func Var(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.VAR(0, len(input)-1, input, period, 1, out)
	return align(out, r, err)
}

// ---------------------------------------
// Math Transform Functions
// ---------------------------------------

// Acos calculates Arc Cosine
func Acos(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.ACOS(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Asin calculates Arc Sine
func Asin(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.ASIN(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Atan calculates Arc Tangent
func Atan(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.ATAN(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Ceil calculates Ceiling
func Ceil(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.CEIL(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Cos calculates Cosine
func Cos(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.COS(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Cosh calculates Hyperbolic Cosine
func Cosh(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.COSH(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Exp calculates Exponential
func Exp(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.EXP(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Floor calculates Floor
func Floor(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.FLOOR(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Ln calculates Natural Log
func Ln(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.LN(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Log10 calculates Base-10 Log
func Log10(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.LOG10(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Sin calculates Sine
func Sin(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.SIN(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Sinh calculates Hyperbolic Sine
func Sinh(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.SINH(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Sqrt calculates Square Root
func Sqrt(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.SQRT(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Tan calculates Tangent
func Tan(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.TAN(0, len(input)-1, input, out)
	return align(out, r, err)
}

// Tanh calculates Hyperbolic Tangent
func Tanh(input []float64) []float64 {
	out := make([]float64, len(input))
	r, err := core.TANH(0, len(input)-1, input, out)
	return align(out, r, err)
}

// ---------------------------------------
// Math Operator Functions
// ---------------------------------------

// Add calculates Vector Arithmetic Add
func Add(input0, input1 []float64) []float64 {
	out := make([]float64, len(input0))
	r, err := core.ADD(0, len(input0)-1, input0, input1, out)
	return align(out, r, err)
}

// Div calculates Vector Arithmetic Division
func Div(input0, input1 []float64) []float64 {
	out := make([]float64, len(input0))
	r, err := core.DIV(0, len(input0)-1, input0, input1, out)
	return align(out, r, err)
}

// Max calculates Highest value over period
func Max(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.MAX(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// MaxIndex calculates Index of highest value over period
func MaxIndex(input []float64, period int) []float64 {
	out := make([]int32, len(input))
	r, err := core.MAXINDEX(0, len(input)-1, input, period, out)
	return alignInts(out, r, err)
}

// Min calculates Lowest value over period
func Min(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.MIN(0, len(input)-1, input, period, out)
	return align(out, r, err)
}

// MinIndex calculates Index of lowest value over period
func MinIndex(input []float64, period int) []float64 {
	out := make([]int32, len(input))
	r, err := core.MININDEX(0, len(input)-1, input, period, out)
	return alignInts(out, r, err)
}

// MinMax calculates Lowest and highest values over period
// Returns min and max
func MinMax(input []float64, period int) ([]float64, []float64) {
	out0 := make([]float64, len(input))
	out1 := make([]float64, len(input))
	r, err := core.MINMAX(0, len(input)-1, input, period, out0, out1)
	return align(out0, r, err), align(out1, r, err)
}

// MinMaxIndex calculates Indexes of lowest and highest values over period
// Returns minIndex and maxIndex
func MinMaxIndex(input []float64, period int) ([]float64, []float64) {
	out0 := make([]int32, len(input))
	out1 := make([]int32, len(input))
	r, err := core.MINMAXINDEX(0, len(input)-1, input, period, out0, out1)
	return alignInts(out0, r, err), alignInts(out1, r, err)
}

// Mult calculates Vector Arithmetic Multiplication
func Mult(input0, input1 []float64) []float64 {
	out := make([]float64, len(input0))
	r, err := core.MULT(0, len(input0)-1, input0, input1, out)
	return align(out, r, err)
}

// Sub calculates Vector Arithmetic Subtraction
func Sub(input0, input1 []float64) []float64 {
	out := make([]float64, len(input0))
	r, err := core.SUB(0, len(input0)-1, input0, input1, out)
	return align(out, r, err)
}

// Sum calculates Summation over period
func Sum(input []float64, period int) []float64 {
	out := make([]float64, len(input))
	r, err := core.SUM(0, len(input)-1, input, period, out)
	return align(out, r, err)
}
