package domain

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
)

type BCMinor int64

const (
	MinorPerBC           = 100
	ImagePrice   BCMinor = 250 * MinorPerBC
	maxRateBytes         = 64
)

func (b BCMinor) String() string {
	if b%MinorPerBC == 0 {
		return fmt.Sprintf("%d", int64(b)/MinorPerBC)
	}
	return fmt.Sprintf("%d,%02d", int64(b)/MinorPerBC, int64(b)%MinorPerBC)
}

type ImageQuote struct {
	Rate        string
	Amount, Fee BCMinor
}

var decimalRate = regexp.MustCompile("^[0-9]+([.][0-9]+)?$")
var ErrImagePrice = errors.New("cannot quote exact image price")

func parseRate(rate string) (*big.Rat, bool) {
	if len(rate) > maxRateBytes || !decimalRate.MatchString(rate) {
		return nil, false
	}
	return new(big.Rat).SetString(rate)
}

// MatchesRate compares percentages without depending on trailing decimal zeros.
func (q ImageQuote) MatchesRate(rate string) bool {
	expected, ok := parseRate(q.Rate)
	actual, valid := parseRate(rate)
	return ok && valid && expected.Cmp(actual) == 0
}

// QuoteForTotal preserves the rate string for BOTX expectedRate.
func QuoteForTotal(rate string) (ImageQuote, error) {
	pct, ok := parseRate(rate)
	if !ok {
		return ImageQuote{}, ErrImagePrice
	}
	for lo, hi := BCMinor(1), ImagePrice; lo <= hi; {
		amount := lo + (hi-lo)/2
		fee := feeFor(amount, pct)
		switch fee.Cmp(big.NewInt(int64(ImagePrice - amount))) {
		case -1:
			lo = amount + 1
		case 1:
			hi = amount - 1
		default:
			return ImageQuote{Rate: rate, Amount: amount, Fee: ImagePrice - amount}, nil
		}
	}
	return ImageQuote{}, ErrImagePrice
}

func feeFor(amount BCMinor, percent *big.Rat) *big.Int {
	r := new(big.Rat).Mul(percent, big.NewRat(int64(amount), 100))
	r.Add(r, big.NewRat(1, 2))
	return new(big.Int).Quo(r.Num(), r.Denom())
}
