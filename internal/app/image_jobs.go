package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

const (
	TelegramImageTimeout = 20 * time.Second
	BillingTimeout       = 6 * time.Second
	ImageSaveMargin      = 10 * time.Second
	maxDeliveryRetries   = 3
)

type CommandMode int

const (
	Submit CommandMode = iota
	Reconcile
	LookupOnly
)

type PaymentStatus int

const (
	PaymentUnknown PaymentStatus = iota
	PaymentConfirmed
	PaymentRejected
	PaymentRefunded
	PaymentOpen
)

// PaymentRefunded refers to a verified reversal of a previously confirmed purchase.
type PaymentResult struct {
	Status              PaymentStatus
	OperationID         int64
	OriginalOperationID int64
	Code                string
	RetryAfter          time.Duration
	Invoice             domain.ImageInvoice
	Receipt             domain.ImageQuote
}

type Billing interface {
	Rate(context.Context) (string, error)
	InvoiceRate(context.Context) (string, error)
	Purchase(context.Context, domain.ImageOrder, CommandMode) PaymentResult
	Invoice(context.Context, domain.ImageOrder) PaymentResult
	Refund(context.Context, domain.ImageOrder, CommandMode) PaymentResult
	// CheckPurchase checks history, not the original command, for a linked refund.
	CheckPurchase(context.Context, domain.ImageOrder) PaymentResult
}

type ImageResult struct {
	JPEG                      []byte
	InputTokens, OutputTokens int64
}

// ImageGenerationError contains only a diagnostic code safe to store with an order.
type ImageGenerationError string

func (e ImageGenerationError) Error() string { return string(e) }

type ImageGenerator interface {
	Generate(context.Context, string, domain.ImageSpec, string) (ImageResult, error)
}

var (
	ErrImageDeliveryTemporary = errors.New("temporary image delivery rejection")
	ErrImageDeliveryRejected  = errors.New("image delivery rejected")
)

type ImageMessenger interface {
	ShowOffer(context.Context, domain.ImageOrder) (int64, error)
	UpdateOrder(context.Context, domain.ImageOrder) error
	SendImage(context.Context, domain.ImageOrder) (int64, error)
}

type ImageJobs struct {
	ImageOrders
	WorkerID   string
	ProviderID int64
	Billing    Billing
	Generator  ImageGenerator
	Messenger  ImageMessenger
}

// ProcessNext runs one due step. No database lock is held during an external call.
func (j ImageJobs) ProcessNext(ctx context.Context) (bool, error) {
	o, err := j.Store.NextImage(ctx, j.BotID, j.now())
	if errors.Is(err, ErrOrderNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	started := time.Now()
	err = j.runStep(ctx, o)
	if errors.Is(err, ErrOrderChanged) {
		return true, nil
	}
	if err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "image job failed", "order_id", o.ID, "phase", o.State, "code", "step_failed", "duration_ms", time.Since(started).Milliseconds())
	}
	return true, err
}

func (j ImageJobs) runStep(ctx context.Context, o domain.ImageOrder) error {
	now := j.now()
	switch o.State {
	case domain.Draft:
		return j.offer(ctx, o)
	case domain.Offering, domain.Offered:
		return j.finish(ctx, o, domain.Expired, "choice_expired")
	case domain.Queued:
		if !now.Before(o.StartBy) {
			return j.finish(ctx, o, domain.Expired, "start_expired")
		}
		paused, err := j.Store.ImagePaymentsPaused(ctx, j.BotID)
		if err != nil {
			return err
		}
		if paused {
			return j.delay(ctx, o, "billing_paused", 0)
		}
		cmd := j.claim(o, domain.Charging, TelegramImageTimeout+BillingTimeout)
		cmd.ProviderID = j.ProviderID
		cmd.Purchase = domain.ImageOperation{RequestID: "order_yn_" + o.ID, Attempt: 1}
		if err := j.save(ctx, o, cmd); err != nil {
			return err
		}
		j.notify(ctx, cmd)
		return j.charge(ctx, cmd, Submit)
	case domain.Charging, domain.ChargeUnknown:
		if !o.Invoice.ExpiresAt.IsZero() {
			return j.invoice(ctx, o)
		}
		if o.Purchase.Rejection != "" {
			return j.prepareInvoice(ctx, o)
		}
		mode := Reconcile
		if !now.Before(o.StartBy) {
			mode = LookupOnly
		}
		return j.charge(ctx, o, mode)
	case domain.Paid:
		return j.generate(ctx, o)
	case domain.Generating:
		if now.Before(o.GenerateBy) {
			return j.delay(ctx, o, "waiting", 0)
		}
		return j.finish(ctx, o, domain.RefundDue, "generation_timeout")
	case domain.Ready:
		return j.deliver(ctx, o)
	case domain.Sending:
		return j.unknownDelivery(ctx, o)
	case domain.DeliveryUnknown:
		return j.finish(ctx, o, domain.RefundDue, "delivery_timeout")
	case domain.RefundDue:
		cmd := j.claim(o, domain.Refunding, BillingTimeout)
		attempt := o.Refund.Attempt + 1
		cmd.Refund = domain.ImageOperation{RequestID: fmt.Sprintf("yn_refund_%d_%d", o.Purchase.OperationID, attempt), Attempt: attempt}
		if err := j.save(ctx, o, cmd); err != nil {
			return err
		}
		return j.refund(ctx, cmd, Submit)
	case domain.Refunding, domain.RefundUnknown:
		return j.refund(ctx, o, Reconcile)
	}
	return ErrInvalidOrder
}

func (j ImageJobs) claim(o domain.ImageOrder, state domain.ImageState, timeout time.Duration) domain.ImageOrder {
	now := j.now()
	n := transition(o, state, now)
	n.Owner = j.id()
	n.LeaseUntil = now.Add(timeout + ImageSaveMargin)
	n.NextAt = n.LeaseUntil
	return n
}

func (j ImageJobs) save(ctx context.Context, old, next domain.ImageOrder) error {
	err := j.Store.SaveImage(ctx, old, next, j.now)
	if err == nil && next.Failure != "" && next.Failure != old.Failure {
		slog.WarnContext(ctx, "image order interrupted", "order_id", old.ID, "phase", old.State, "code", next.Failure, "duration_ms", j.now().Sub(old.CreatedAt).Milliseconds())
	}
	return err
}

func (j ImageJobs) notify(ctx context.Context, o domain.ImageOrder) {
	if o.CardID > 0 && j.Messenger != nil {
		ctx, cancel := context.WithTimeout(ctx, TelegramImageTimeout)
		defer cancel()
		_ = j.Messenger.UpdateOrder(ctx, o)
	}
}

func (j ImageJobs) finish(ctx context.Context, o domain.ImageOrder, state domain.ImageState, reason string) error {
	next := transition(o, state, j.now())
	next.Failure = reason
	if err := j.save(ctx, o, next); err != nil {
		return err
	}
	j.notify(ctx, next)
	return nil
}

func retryDelay(retries int, minimum time.Duration) time.Duration {
	const maxDelay = 5 * time.Minute
	return max(minimum, min(time.Second<<min(retries, 9), maxDelay))
}

func (j ImageJobs) delay(ctx context.Context, o domain.ImageOrder, reason string, minimum time.Duration) error {
	next := transition(o, o.State, j.now())
	next.Failure = reason
	next.Retries = o.Retries + 1
	next.NextAt = next.NextAt.Add(retryDelay(o.Retries, minimum))
	return j.save(ctx, o, next)
}

func (j ImageJobs) offer(ctx context.Context, o domain.ImageOrder) error {
	if !j.now().Before(o.ChooseBy) {
		return j.finish(ctx, o, domain.Expired, "choice_expired")
	}
	api, cancel := context.WithTimeout(ctx, BillingTimeout)
	rate, err := j.Billing.Rate(api)
	cancel()
	quote, priceErr := domain.QuoteForTotal(rate)
	if err != nil || priceErr != nil {
		if err := j.finish(ctx, o, domain.Declined, "price_unavailable"); err != nil {
			return err
		}
		o.State = domain.Declined
		o.Failure = "price_unavailable"
		_, _ = j.Messenger.ShowOffer(ctx, o)
		return nil
	}
	pending := j.claim(o, domain.Offering, TelegramImageTimeout)
	pending.NextAt = o.ChooseBy
	pending.Quote = quote
	if err := j.save(ctx, o, pending); err != nil {
		return err
	}
	card := transition(pending, domain.Offered, j.now())
	card.NextAt = o.ChooseBy
	api, cancel = context.WithTimeout(ctx, TelegramImageTimeout)
	defer cancel()
	id, err := j.Messenger.ShowOffer(api, card)
	// A missing response cannot justify posting a second card.
	if err != nil || id <= 0 {
		return nil
	}
	card.CardID = id
	return j.save(ctx, pending, card)
}

func (j ImageJobs) charge(ctx context.Context, o domain.ImageOrder, mode CommandMode) error {
	if j.ProviderID != o.ProviderID {
		return j.delay(ctx, o, "provider_changed", 0)
	}
	remaining := o.StartBy.Sub(j.now())
	timeout := BillingTimeout
	if remaining <= 0 {
		if mode == Submit {
			return j.finish(ctx, o, domain.Declined, "start_expired")
		}
		mode = LookupOnly
	} else {
		// A reconciliation may include a new POST after a missing lookup.
		timeout = min(timeout, remaining)
	}
	api, cancel := context.WithTimeout(ctx, timeout)
	r := j.Billing.Purchase(api, o, mode)
	cancel()
	switch {
	case r.Status == PaymentRejected:
		switch r.Code {
		case "permission_denied", "permission_limit", "permission_budget":
			// Persist the definitive refusal before starting a separate, payer-approved invoice.
			next := transition(o, o.State, j.now())
			next.Purchase.Rejection = r.Code
			next.Failure = ""
			return j.save(ctx, o, next)
		}
		return j.declinePayment(ctx, o, r.Code)
	case r.Status == PaymentConfirmed && r.OperationID > 0:
		next := transition(o, domain.Paid, j.now())
		next.Purchase.OperationID = r.OperationID
		next.Failure = ""
		return j.save(ctx, o, next)
	default:
		return j.uncertain(ctx, o, domain.ChargeUnknown, r)
	}
}

func (j ImageJobs) declinePayment(ctx context.Context, o domain.ImageOrder, code string) error {
	next := transition(o, domain.Declined, j.now())
	next.Purchase.Rejection = code
	next.Failure = code
	if err := j.save(ctx, o, next); err != nil {
		return err
	}
	j.notify(ctx, next)
	return nil
}

func (j ImageJobs) uncertain(ctx context.Context, o domain.ImageOrder, state domain.ImageState, r PaymentResult) error {
	n := transition(o, state, j.now())
	n.Retries = o.Retries + 1
	n.NextAt = n.NextAt.Add(retryDelay(o.Retries, r.RetryAfter))
	n.Failure = r.Code
	if err := j.save(ctx, o, n); err != nil {
		return err
	}
	if o.State != state {
		j.notify(ctx, n)
	}
	return nil
}

func (j ImageJobs) verify(ctx context.Context, o domain.ImageOrder) (bool, error) {
	if j.ProviderID != o.ProviderID {
		return false, j.delay(ctx, o, "provider_changed", 0)
	}
	api, cancel := context.WithTimeout(ctx, BillingTimeout)
	r := j.Billing.CheckPurchase(api, o)
	cancel()
	if r.Status == PaymentRefunded && r.OperationID > 0 {
		return false, j.refunded(ctx, o, r.OperationID)
	}
	if r.Status != PaymentConfirmed || r.OperationID != o.Purchase.OperationID || r.OperationID <= 0 {
		code := "history_unknown"
		if r.Code == "forbidden" || r.Code == "unauthorized" {
			code = r.Code
		}
		return false, j.delay(ctx, o, code, r.RetryAfter)
	}
	return true, nil
}

func (j ImageJobs) generate(ctx context.Context, o domain.ImageOrder) error {
	if o.Quote.Amount+o.Quote.Fee != domain.ImagePrice {
		return j.finish(ctx, o, domain.RefundDue, "quote_changed")
	}
	if !j.now().Before(o.StartBy) {
		return j.finish(ctx, o, domain.RefundDue, "start_expired")
	}
	if ok, err := j.verify(ctx, o); !ok {
		return err
	}
	running := j.claim(o, domain.Generating, domain.GenerationWindow-ImageSaveMargin)
	running.Failure = ""
	running.GenerateBy = running.LeaseUntil
	if err := j.save(ctx, o, running); err != nil {
		return err
	}
	j.notify(ctx, running)
	remaining := running.GenerateBy.Sub(j.now()) - ImageSaveMargin
	if remaining <= 0 {
		return j.finish(ctx, running, domain.RefundDue, "generation_timeout")
	}
	api, cancel := context.WithTimeout(ctx, remaining)
	identifier := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("yanineko/%d/%d", o.BotID, o.AuthorID))))
	result, err := j.Generator.Generate(api, o.Prompt, o.Orientation.Spec(), identifier)
	timedOut := errors.Is(err, context.DeadlineExceeded) || api.Err() != nil || !j.now().Before(running.GenerateBy)
	cancel()
	if timedOut {
		return j.finish(ctx, running, domain.RefundDue, "generation_timeout")
	}
	var failure ImageGenerationError
	if errors.As(err, &failure) {
		return j.finish(ctx, running, domain.RefundDue, string(failure))
	}
	if err != nil || len(result.JPEG) == 0 || len(result.JPEG) > domain.MaxJPEGBytes {
		return j.finish(ctx, running, domain.RefundDue, "generation_failed")
	}
	next := transition(running, domain.Ready, j.now())
	next.Prompt = ""
	next.JPEG = result.JPEG
	next.PreparedBy = j.WorkerID
	next.DeliverBy = j.now().Add(domain.DeliveryWindow)
	// If commit is ambiguous the next selection reads the database before any refund.
	return j.save(ctx, running, next)
}

func (j ImageJobs) deliver(ctx context.Context, o domain.ImageOrder) error {
	if !j.now().Before(o.DeliveryDeadline()) || len(o.JPEG) == 0 || len(o.JPEG) > domain.MaxJPEGBytes {
		return j.finish(ctx, o, domain.RefundDue, "file_unavailable")
	}
	// The worker which verified the charge and saved this file can finish
	// the initial delivery even if BOTX is now offline. Recovery needs history.
	if j.WorkerID == "" || o.PreparedBy != j.WorkerID || !o.RetryBy.IsZero() || o.ProviderID != j.ProviderID {
		if ok, err := j.verify(ctx, o); !ok {
			return err
		}
	}
	sending := j.claim(o, domain.Sending, TelegramImageTimeout)
	sending.Failure = ""
	sending.Retries = o.Retries
	if err := j.save(ctx, o, sending); err != nil {
		return err
	}
	api, cancel := context.WithTimeout(ctx, TelegramImageTimeout)
	id, err := j.Messenger.SendImage(api, sending)
	cancel()
	switch {
	case err == nil && id > 0:
		n := transition(sending, domain.Sent, j.now())
		n.DeliveryID = id
		if err := j.save(ctx, sending, n); err != nil {
			return err
		}
		j.notify(ctx, n)
		return nil
	case errors.Is(err, ErrImageDeliveryTemporary) && o.Retries < maxDeliveryRetries:
		n := transition(sending, domain.Ready, j.now())
		n.Retries = o.Retries + 1
		var minimum time.Duration
		var hint interface{ RetryAfter() time.Duration }
		if errors.As(err, &hint) {
			minimum = hint.RetryAfter()
		}
		n.NextAt = n.NextAt.Add(retryDelay(o.Retries, minimum))
		if deadline := n.DeliveryDeadline(); n.NextAt.After(deadline) {
			n.NextAt = deadline
		}
		return j.save(ctx, sending, n)
	case errors.Is(err, ErrImageDeliveryTemporary) || errors.Is(err, ErrImageDeliveryRejected):
		return j.finish(ctx, sending, domain.RefundDue, "delivery_failed")
	default:
		return j.unknownDelivery(ctx, sending)
	}
}

func (j ImageJobs) unknownDelivery(ctx context.Context, o domain.ImageOrder) error {
	n := transition(o, domain.DeliveryUnknown, j.now())
	if n.RetryBy.IsZero() {
		n.RetryBy = j.now().Add(domain.DeliveryWindow)
	}
	n.NextAt = n.RetryBy
	if err := j.save(ctx, o, n); err != nil {
		return err
	}
	j.notify(ctx, n)
	return nil
}

func (j ImageJobs) refund(ctx context.Context, o domain.ImageOrder, mode CommandMode) error {
	if j.ProviderID != o.ProviderID {
		return j.delay(ctx, o, "provider_changed", 0)
	}
	api, cancel := context.WithTimeout(ctx, BillingTimeout)
	r := j.Billing.Refund(api, o, mode)
	cancel()
	switch {
	case (r.Status == PaymentConfirmed || r.Status == PaymentRefunded) && r.OperationID > 0:
		return j.refunded(ctx, o, r.OperationID)
	case r.Status == PaymentRejected && (r.Code == "insufficient_funds" || r.Code == "insufficient_reserve"):
		n := transition(o, domain.RefundDue, j.now())
		n.Refund.Rejection = r.Code
		n.Failure = r.Code
		const base = 5 * time.Minute
		n.NextAt = n.NextAt.Add(min(time.Hour, base<<min(4, o.Refund.Attempt-1)))
		if err := j.save(ctx, o, n); err != nil {
			return err
		}
		j.notify(ctx, n)
		return nil
	default:
		return j.uncertain(ctx, o, domain.RefundUnknown, r)
	}
}

func (j ImageJobs) refunded(ctx context.Context, o domain.ImageOrder, id int64) error {
	if id == o.Purchase.OperationID {
		return ErrInvalidOrder
	}
	n := transition(o, domain.Refunded, j.now())
	n.Refund.OperationID = id
	n.Refund.Rejection = ""
	if err := j.save(ctx, o, n); err != nil {
		return err
	}
	j.notify(ctx, n)
	return nil
}
