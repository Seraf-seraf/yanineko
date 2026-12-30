package app

import (
	"context"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

const invoicePollInterval = 5 * time.Second

func (j ImageJobs) prepareInvoice(ctx context.Context, o domain.ImageOrder) error {
	if j.ProviderID != o.ProviderID {
		return j.delay(ctx, o, "provider_changed", 0)
	}
	if !j.now().Before(o.StartBy) {
		return j.finish(ctx, o, domain.Declined, "start_expired")
	}
	api, cancel := context.WithTimeout(ctx, BillingTimeout)
	rate, err := j.Billing.InvoiceRate(api)
	cancel()
	if err != nil {
		return j.delay(ctx, o, "price_unavailable", 0)
	}
	quote, err := domain.QuoteForTotal(rate)
	if err != nil {
		return j.finish(ctx, o, domain.Declined, "price_unavailable")
	}
	next := j.claim(o, domain.Charging, BillingTimeout)
	next.Purchase = domain.ImageOperation{RequestID: "yn_invoice_" + o.ID, Attempt: 2}
	next.Quote = quote
	next.Invoice.ExpiresAt = j.now().UTC().Truncate(time.Second).Add(domain.InvoiceWindow)
	next.Failure = ""
	if err := j.save(ctx, o, next); err != nil {
		return err
	}
	return j.invoice(ctx, next)
}

func (j ImageJobs) invoice(ctx context.Context, o domain.ImageOrder) error {
	if j.ProviderID != o.ProviderID {
		return j.delay(ctx, o, "provider_changed", 0)
	}
	// Even after expiry, only BOTX can tell whether the payer confirmed in time.
	api, cancel := context.WithTimeout(ctx, BillingTimeout)
	r := j.Billing.Invoice(api, o)
	cancel()
	now := j.now()
	switch r.Status {
	case PaymentOpen:
		next := transition(o, domain.Charging, now)
		next.Invoice = r.Invoice
		next.Failure = ""
		next.NextAt = now.Add(invoicePollInterval)
		if err := j.save(ctx, o, next); err != nil {
			return err
		}
		if o.Invoice.ID == 0 && now.Before(next.Invoice.ExpiresAt) {
			j.notify(ctx, next)
		}
		return nil
	case PaymentConfirmed, PaymentRefunded:
		next := transition(o, domain.Paid, now)
		next.Purchase.OperationID = r.OperationID
		if r.Status == PaymentRefunded {
			next.Purchase.OperationID = r.OriginalOperationID
		}
		next.Quote = r.Receipt
		next.StartBy = now.Add(domain.StartWindow)
		next.Failure = ""
		if err := j.save(ctx, o, next); err != nil {
			return err
		}
		if r.Status == PaymentRefunded {
			return j.refunded(ctx, next, r.OperationID)
		}
		return nil
	case PaymentRejected:
		return j.declinePayment(ctx, o, r.Code)
	default:
		return j.delay(ctx, o, r.Code, r.RetryAfter)
	}
}
