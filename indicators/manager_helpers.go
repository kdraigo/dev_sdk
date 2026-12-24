package indicators

import (
	"errors"
	"math"
)

// badParams is the requirement of a call whose parameters TA-Lib refuses.
const badParams = math.MaxInt

// lookback takes the result of one of TA-Lib's Lookback functions: the number
// of bars before an indicator's first value.
func lookback(bars int, err error) int {
	if err != nil {
		return badParams
	}
	return bars
}

// checkHistory reports whether an indicator that needs more than required bars
// has a value on the newest of n bars.
func checkHistory(n, required int) error {
	if required == badParams {
		return errors.New("invalid indicator parameters")
	}
	if n <= required {
		return errors.New("not enough data for indicator calculation")
	}
	return nil
}

func (im *indicatorManager) getPoints(exchange, symbol, pointType string, requiredPeriod int) ([]float64, error) {
	im.guard.RLock()
	defer im.guard.RUnlock()

	exhangeSymbols, exists := im.pairCandlePoints[exchange]
	if !exists {
		return nil, errors.New("invalid exchange")
	}

	symbolPoints, exists := exhangeSymbols[symbol]
	if !exists {
		return nil, errors.New("invalid symbol")
	}

	points := symbolPoints.Close
	if pointType == "high" {
		points = symbolPoints.High
	} else if pointType == "low" {
		points = symbolPoints.Low
	} else if pointType == "open" {
		points = symbolPoints.Open
	} else if pointType == "volume" {
		points = symbolPoints.Volume
	}

	if err := checkHistory(len(points), requiredPeriod); err != nil {
		return nil, err
	}

	return points, nil
}

func (im *indicatorManager) getOHLC(exchange, symbol string, requiredPeriod int) ([]float64, []float64, []float64, []float64, error) {
	im.guard.RLock()
	defer im.guard.RUnlock()

	exhangeSymbols, exists := im.pairCandlePoints[exchange]
	if !exists {
		return nil, nil, nil, nil, errors.New("invalid exchange")
	}

	symbolPoints, exists := exhangeSymbols[symbol]
	if !exists {
		return nil, nil, nil, nil, errors.New("invalid symbol")
	}

	if err := checkHistory(len(symbolPoints.Close), requiredPeriod); err != nil {
		return nil, nil, nil, nil, err
	}

	return symbolPoints.Open, symbolPoints.High, symbolPoints.Low, symbolPoints.Close, nil
}

func (im *indicatorManager) getHLC(exchange, symbol string, requiredPeriod int) ([]float64, []float64, []float64, error) {
	im.guard.RLock()
	defer im.guard.RUnlock()

	exhangeSymbols, exists := im.pairCandlePoints[exchange]
	if !exists {
		return nil, nil, nil, errors.New("invalid exchange")
	}

	symbolPoints, exists := exhangeSymbols[symbol]
	if !exists {
		return nil, nil, nil, errors.New("invalid symbol")
	}

	if err := checkHistory(len(symbolPoints.Close), requiredPeriod); err != nil {
		return nil, nil, nil, err
	}

	return symbolPoints.High, symbolPoints.Low, symbolPoints.Close, nil
}

func (im *indicatorManager) getHL(exchange, symbol string, requiredPeriod int) ([]float64, []float64, error) {
	im.guard.RLock()
	defer im.guard.RUnlock()

	exhangeSymbols, exists := im.pairCandlePoints[exchange]
	if !exists {
		return nil, nil, errors.New("invalid exchange")
	}

	symbolPoints, exists := exhangeSymbols[symbol]
	if !exists {
		return nil, nil, errors.New("invalid symbol")
	}

	if err := checkHistory(len(symbolPoints.Close), requiredPeriod); err != nil {
		return nil, nil, err
	}

	return symbolPoints.High, symbolPoints.Low, nil
}

func (im *indicatorManager) getHLCV(exchange, symbol string, requiredPeriod int) ([]float64, []float64, []float64, []float64, error) {
	im.guard.RLock()
	defer im.guard.RUnlock()

	exhangeSymbols, exists := im.pairCandlePoints[exchange]
	if !exists {
		return nil, nil, nil, nil, errors.New("invalid exchange")
	}

	symbolPoints, exists := exhangeSymbols[symbol]
	if !exists {
		return nil, nil, nil, nil, errors.New("invalid symbol")
	}

	if err := checkHistory(len(symbolPoints.Close), requiredPeriod); err != nil {
		return nil, nil, nil, nil, err
	}

	return symbolPoints.High, symbolPoints.Low, symbolPoints.Close, symbolPoints.Volume, nil
}

func (im *indicatorManager) getOHLCV(exchange, symbol string, requiredPeriod int) ([]float64, []float64, []float64, []float64, []float64, error) {
	im.guard.RLock()
	defer im.guard.RUnlock()

	exhangeSymbols, exists := im.pairCandlePoints[exchange]
	if !exists {
		return nil, nil, nil, nil, nil, errors.New("invalid exchange")
	}

	symbolPoints, exists := exhangeSymbols[symbol]
	if !exists {
		return nil, nil, nil, nil, nil, errors.New("invalid symbol")
	}

	if err := checkHistory(len(symbolPoints.Close), requiredPeriod); err != nil {
		return nil, nil, nil, nil, nil, err
	}

	return symbolPoints.Open, symbolPoints.High, symbolPoints.Low, symbolPoints.Close, symbolPoints.Volume, nil
}
