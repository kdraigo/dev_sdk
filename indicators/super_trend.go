package indicators

// SuperTrend calculates the SuperTrend indicator based on high, low, and close prices
// Parameters:
//   - high: slice of high prices
//   - low: slice of low prices
//   - close: slice of closing prices
//   - atrPeriod: period for Average True Range calculation, at least 2
//   - factor: multiplier for the ATR
//
// Returns: slice of SuperTrend values, 0 for the first atrPeriod bars, which
// have no ATR yet
func SuperTrend(high, low, close []float64, atrPeriod int, factor float64) []float64 {
	out := make([]float64, len(close))
	trend := make([]int32, len(close))
	r, err := core.SUPERTREND(0, len(close)-1, high, low, close, atrPeriod, factor, out, trend)
	return align(out, r, err)
}
