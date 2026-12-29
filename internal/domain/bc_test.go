package domain

import (
	"math/big"
	"testing"
)

func TestQuoteForTotal(t *testing.T) {
	for _, tc := range []struct {
		rate        string
		amount, fee BCMinor
	}{
		{"0", 25000, 0}, {"0.5", 24876, 124}, {"0.5000", 24876, 124}, {"5", 0, 0}, {"-1", 0, 0}, {"", 0, 0},
	} {
		q, err := QuoteForTotal(tc.rate)
		if (err == nil) != (tc.amount != 0) || q.Amount != tc.amount || q.Fee != tc.fee || err == nil && (q.Rate != tc.rate || q.Amount+q.Fee != ImagePrice) {
			t.Errorf("%s: %+v %v", tc.rate, q, err)
		}
	}
	if feeFor(100, big.NewRat(5, 10)).Cmp(big.NewInt(1)) != 0 {
		t.Error("0.5 minor must round up")
	}
}
