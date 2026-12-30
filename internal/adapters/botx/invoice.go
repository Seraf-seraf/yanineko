package botx

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

type apiInvoice struct {
	ID                int64          `json:"id,string"`
	ProviderID        int64          `json:"providerBotId,string"`
	Payer             apiWalletRef   `json:"payer"`
	Purpose           string         `json:"purpose"`
	ExpiresAt         time.Time      `json:"expiresAt"`
	Status            string         `json:"status"`
	Amount            domain.BCMinor `json:"amountMinor,string"`
	Fee               domain.BCMinor `json:"feeMinor,string"`
	Total             domain.BCMinor `json:"totalMinor,string"`
	Rate              string         `json:"rate"`
	OperationID       int64          `json:"operationId,string"`
	RefundOperationID int64          `json:"refundOperationId,string"`
}

func invoicePurpose(o domain.ImageOrder) string { return "Рисунок №" + o.Number() }

func (p apiInvoice) matches(o domain.ImageOrder) bool {
	return p.ID > 0 && p.ProviderID == o.ProviderID && p.Amount == o.Quote.Amount &&
		p.Payer.Kind == "user" && positiveID(p.Payer.ID) && p.Purpose == invoicePurpose(o) &&
		p.ExpiresAt.Equal(o.Invoice.ExpiresAt)
}

func (c *Client) Invoice(ctx context.Context, o domain.ImageOrder) app.PaymentResult {
	if o.Invoice.ExpiresAt.IsZero() || !validPurchase(o, c.providerID) {
		return app.PaymentResult{Status: app.PaymentRejected, Code: "invalid_order"}
	}
	if o.Invoice.ID > 0 {
		return c.readInvoice(ctx, o)
	}
	// Replaying this exact body after a lost response retrieves the original invoice.
	body := struct {
		RequestID string `json:"requestId"`
		Payer     struct {
			Kind       string `json:"kind"`
			TelegramID int64  `json:"telegramId,string"`
		} `json:"payer"`
		Amount    domain.BCMinor `json:"amountMinor,string"`
		Purpose   string         `json:"purpose"`
		ExpiresAt time.Time      `json:"expiresAt"`
	}{
		RequestID: o.Purchase.RequestID, Amount: o.Quote.Amount,
		Purpose: invoicePurpose(o), ExpiresAt: o.Invoice.ExpiresAt,
	}
	body.Payer.Kind = "user"
	body.Payer.TelegramID = o.AuthorID
	result, err := c.post(ctx, "/payment-requests", body)
	if err != nil {
		var failure responseError
		if errors.As(err, &failure) && failure.rejected && failure.kind == "payment_create" &&
			failure.requestID == body.RequestID && failure.code != "idempotency_conflict" {
			return app.PaymentResult{Status: app.PaymentRejected, Code: failure.code}
		}
		return unknown(err)
	}
	p := result.Payment
	if result.Kind != "payment_create" || result.RequestID != body.RequestID ||
		p == nil || p.Status != "open" || !p.matches(o) {
		return app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_invoice"}
	}
	payerID, _ := positiveInt64(p.Payer.ID)
	return app.PaymentResult{Status: app.PaymentOpen, Invoice: domain.ImageInvoice{
		ID: p.ID, PayerID: payerID, ExpiresAt: p.ExpiresAt,
	}}
}

func (c *Client) readInvoice(ctx context.Context, o domain.ImageOrder) app.PaymentResult {
	var p apiInvoice
	if err := c.get(ctx, "/payment-requests/"+strconv.FormatInt(o.Invoice.ID, 10), &p); err != nil {
		return unknown(err)
	}
	invalid := app.PaymentResult{Status: app.PaymentUnknown, Code: "invalid_invoice"}
	if !p.matches(o) || p.ID != o.Invoice.ID || p.Payer.ID != strconv.FormatInt(o.Invoice.PayerID, 10) {
		return invalid
	}
	switch p.Status {
	case "open":
		return app.PaymentResult{Status: app.PaymentOpen, Invoice: o.Invoice}
	case "expired", "canceled":
		return app.PaymentResult{Status: app.PaymentRejected, Code: "invoice_" + p.Status}
	case "paid", "refunded":
		if p.OperationID <= 0 || p.Fee < 0 || p.Total != p.Amount+p.Fee || p.Rate == "" {
			return invalid
		}
		if o.Purchase.OperationID > 0 && (p.OperationID != o.Purchase.OperationID ||
			p.Fee != o.Quote.Fee || !o.Quote.MatchesRate(p.Rate)) {
			return invalid
		}
		receipt := domain.ImageQuote{Rate: p.Rate, Amount: p.Amount, Fee: p.Fee}
		if p.Status == "refunded" {
			if p.RefundOperationID <= 0 || p.RefundOperationID == p.OperationID {
				return invalid
			}
			return app.PaymentResult{Status: app.PaymentRefunded, OperationID: p.RefundOperationID,
				OriginalOperationID: p.OperationID, Receipt: receipt}
		}
		return app.PaymentResult{Status: app.PaymentConfirmed, OperationID: p.OperationID, Receipt: receipt}
	default:
		return invalid
	}
}
