package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

func TestNoImageBeforePurchase(t *testing.T) {
	now := time.Unix(1, 0)
	m := &memoryOrders{o: domain.ImageOrder{ID: "first", BotID: 3, State: domain.Queued, StartBy: now}}
	jobs := ImageJobs{ImageOrders: ImageOrders{Store: m, BotID: 3, Now: func() time.Time { return now }}}
	if ok, err := jobs.ProcessNext(t.Context()); !ok || err != nil || m.o.State != domain.Expired {
		t.Fatal(ok, err, m.o.State)
	}
}

type imageScenario struct {
	t   *testing.T
	now time.Time
	memoryOrders
	jobs                    ImageJobs
	calls                   []string
	charge, credit, history PaymentResult
	modelErr, deliveryErr   error
	advance                 time.Duration
}

func scenario(t *testing.T) *imageScenario {
	s := &imageScenario{t: t, now: time.Unix(1, 0)}
	s.charge = PaymentResult{Status: PaymentConfirmed, OperationID: 12}
	s.credit = PaymentResult{Status: PaymentConfirmed, OperationID: 13}
	s.history = s.charge
	s.jobs = ImageJobs{ImageOrders: ImageOrders{Store: s, BotID: 10, Now: func() time.Time { return s.now }}, ProviderID: 11, Billing: s, Generator: s, Messenger: s}
	_, err := s.jobs.Offer(t.Context(), domain.Incoming{Key: domain.ConversationKey{ChatID: 8}, UpdateID: 3, MessageID: 2, Author: &domain.Author{ID: 8}, Text: "cat"})
	if err != nil {
		t.Fatal(err)
	}
	s.step(domain.Offered)
	if _, err = s.jobs.Select(t.Context(), s.action(), domain.Landscape); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *imageScenario) action() domain.ImageAction {
	return domain.ImageAction{ID: s.o.ID, AuthorID: s.o.AuthorID, Key: s.o.Key, CardID: s.o.CardID, Version: s.o.Version}
}
func (s *imageScenario) step(state domain.ImageState) {
	s.t.Helper()
	ok, err := s.jobs.ProcessNext(s.t.Context())
	if !ok || err != nil || s.o.State != state {
		s.t.Fatalf("want %s, got %s, ok %v err %v", state, s.o.State, ok, err)
	}
}
func (s *imageScenario) Rate(context.Context) (string, error)        { return "0.5", nil }
func (s *imageScenario) InvoiceRate(context.Context) (string, error) { return "0.5", nil }
func (s *imageScenario) Invoice(context.Context, domain.ImageOrder) PaymentResult {
	s.t.Fatal("unexpected invoice")
	return PaymentResult{}
}
func (s *imageScenario) Purchase(_ context.Context, o domain.ImageOrder, m CommandMode) PaymentResult {
	if o.Purchase.RequestID != "order_yn_"+o.ID || o.Quote.Amount != 24876 || o.AuthorID != 8 || s.o.Purchase.RequestID != o.Purchase.RequestID {
		s.t.Fatal("purchase not fixed")
	}
	s.calls = append(s.calls, []string{"buy", "reconcile", "lookup"}[m])
	return s.charge
}
func (s *imageScenario) Refund(_ context.Context, o domain.ImageOrder, _ CommandMode) PaymentResult {
	if o.Purchase.OperationID != 12 || o.Refund.RequestID == "" || s.o.Refund.RequestID != o.Refund.RequestID || len(s.o.JPEG) != 0 {
		s.t.Fatal("invalid refund")
	}
	s.calls = append(s.calls, "refund")
	return s.credit
}
func (s *imageScenario) CheckPurchase(context.Context, domain.ImageOrder) PaymentResult {
	return s.history
}
func (s *imageScenario) Generate(_ context.Context, prompt string, spec domain.ImageSpec, identifier string) (ImageResult, error) {
	if s.o.State != domain.Generating || s.o.Purchase.OperationID != 12 || identifier == "" || identifier == "8" || spec != domain.Landscape.Spec() || prompt != "cat" {
		s.t.Fatal("unpaid or wrong input")
	}
	s.calls = append(s.calls, "generate")
	s.now = s.now.Add(s.advance)
	return ImageResult{JPEG: []byte("jpeg")}, s.modelErr
}
func (s *imageScenario) ShowOffer(_ context.Context, o domain.ImageOrder) (int64, error) {
	if o.Quote.Rate != "0.5" || o.State != domain.Offered || o.Version != s.o.Version+1 {
		s.t.Fatal("invalid card")
	}
	return 3, nil
}
func (s *imageScenario) UpdateOrder(context.Context, domain.ImageOrder) error { return nil }
func (s *imageScenario) SendImage(_ context.Context, o domain.ImageOrder) (int64, error) {
	if s.o.State != domain.Sending || string(s.o.JPEG) != "jpeg" || string(o.JPEG) != "jpeg" {
		s.t.Fatal("missing saved file")
	}
	s.calls = append(s.calls, "send")
	return 18, s.deliveryErr
}

func TestImageJobs(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		s := scenario(t)
		s.step(domain.Paid)
		s.step(domain.Ready)
		s.step(domain.Sent)
		if !slices.Equal(s.calls, []string{"buy", "generate", "send"}) || s.o.DeliveryID != 18 || s.o.Prompt != "" || s.o.JPEG != nil {
			t.Fatal(s.calls)
		}
	})
	for _, code := range []string{"insufficient_funds", "quote_changed"} {
		t.Run(code, func(t *testing.T) {
			s := scenario(t)
			s.charge = PaymentResult{Status: PaymentRejected, Code: code}
			s.step(domain.Declined)
			if len(s.calls) != 1 || s.o.Purchase.Rejection != code {
				t.Fatal(s.calls)
			}
		})
	}
	t.Run("lost purchase and late receipt", func(t *testing.T) {
		s := scenario(t)
		s.charge = PaymentResult{}
		s.step(domain.ChargeUnknown)
		s.now = s.o.StartBy
		s.charge = s.history
		s.step(domain.Paid)
		s.step(domain.RefundDue)
		s.step(domain.Refunded)
		if !slices.Equal(s.calls, []string{"buy", "lookup", "refund"}) {
			t.Fatal(s.calls)
		}
	})
	t.Run("expired generator", func(t *testing.T) {
		s := scenario(t)
		s.step(domain.Paid)
		s.advance = domain.GenerationWindow
		s.step(domain.RefundDue)
		s.credit = PaymentResult{}
		s.step(domain.RefundUnknown)
		id := s.o.Refund.RequestID
		s.now = s.o.NextAt
		s.credit = PaymentResult{Status: PaymentConfirmed, OperationID: 13}
		s.step(domain.Refunded)
		if id != s.o.Refund.RequestID || s.o.Refund.OperationID != 13 || s.o.JPEG != nil {
			t.Error("wrong reimbursement")
		}
	})
	t.Run("funds restored after saved refusal", func(t *testing.T) {
		s := scenario(t)
		s.step(domain.Paid)
		s.modelErr = errors.New("moderation")
		s.step(domain.RefundDue)
		s.credit = PaymentResult{Status: PaymentRejected, Code: "insufficient_funds"}
		s.step(domain.RefundDue)
		id := s.o.Refund.RequestID
		s.now = s.o.NextAt
		s.credit = PaymentResult{Status: PaymentConfirmed, OperationID: 13}
		s.step(domain.Refunded)
		if id == s.o.Refund.RequestID || s.o.Refund.Attempt != 2 {
			t.Error("saved rejection reused")
		}
	})
	t.Run("already refunded", func(t *testing.T) {
		s := scenario(t)
		s.step(domain.Paid)
		s.history = PaymentResult{Status: PaymentRefunded, OperationID: 13}
		s.step(domain.Refunded)
		if len(s.calls) != 1 {
			t.Fatal(s.calls)
		}
	})
	t.Run("recovery after generator exit", func(t *testing.T) {
		s := scenario(t)
		s.step(domain.Paid)
		s.o = s.jobs.claim(s.o, domain.Generating, domain.GenerationWindow-ImageSaveMargin)
		s.o.GenerateBy = s.o.LeaseUntil
		s.now = s.o.GenerateBy
		s.step(domain.RefundDue)
		s.step(domain.Refunded)
		if !slices.Equal(s.calls, []string{"buy", "refund"}) {
			t.Fatal(s.calls)
		}
	})
	for _, retry := range []bool{false, true} {
		s := scenario(t)
		s.step(domain.Paid)
		s.step(domain.Ready)
		s.deliveryErr = ErrDeliveryUnknown
		s.step(domain.DeliveryUnknown)
		a := s.action()
		if retry {
			s.deliveryErr = nil
			if _, err := s.jobs.Redeliver(t.Context(), a); err != nil {
				t.Fatal(err)
			}
			s.step(domain.Sent)
			if !slices.Equal(s.calls, []string{"buy", "generate", "send", "send"}) {
				t.Fatal(s.calls)
			}
		} else {
			s.now = s.o.RetryBy
			if _, err := s.jobs.Redeliver(t.Context(), a); !errors.Is(err, ErrOrderChanged) {
				t.Fatal(err)
			}
			s.step(domain.RefundDue)
			s.step(domain.Refunded)
			if !slices.Equal(s.calls, []string{"buy", "generate", "send", "refund"}) {
				t.Fatal(s.calls)
			}
		}
	}
}

func TestDeliveryAfterPaymentOutage(t *testing.T) {
	s := scenario(t)
	s.jobs.WorkerID = "same-process"
	s.step(domain.Paid)
	s.step(domain.Ready)
	s.history = PaymentResult{Status: PaymentUnknown}
	s.step(domain.Sent)

	restart := scenario(t)
	restart.jobs.WorkerID = "first"
	restart.step(domain.Paid)
	restart.step(domain.Ready)
	restart.jobs.WorkerID = "second"
	restart.history = PaymentResult{Status: PaymentRefunded, OperationID: 13}
	restart.step(domain.Refunded)
	if len(restart.calls) != 2 {
		t.Fatal("delivery after refund")
	}
}

func TestChargeReconciliationCannotSpendPastDeadline(t *testing.T) {
	s := scenario(t)
	s.charge = PaymentResult{Status: PaymentUnknown}
	s.step(domain.ChargeUnknown)
	s.now = s.o.StartBy.Add(-time.Second)
	s.jobs.Billing = deadlineBilling{imageScenario: s}
	s.step(domain.ChargeUnknown)
}

type deadlineBilling struct{ *imageScenario }

func (d deadlineBilling) Purchase(ctx context.Context, o domain.ImageOrder, m CommandMode) PaymentResult {
	until, ok := ctx.Deadline()
	if m != Reconcile || !ok || time.Until(until) > time.Second {
		d.t.Error("command may start after deadline")
	}
	return PaymentResult{Status: PaymentUnknown}
}

type failedCommit struct {
	*memoryOrders
	committed bool
}

func (f failedCommit) SaveImage(ctx context.Context, old, next domain.ImageOrder, now func() time.Time) error {
	if next.State != domain.Ready {
		return f.memoryOrders.SaveImage(ctx, old, next, now)
	}
	if f.committed {
		if err := f.memoryOrders.SaveImage(ctx, old, next, now); err != nil {
			return err
		}
	}
	return errors.New("no commit response")
}

func TestJPEGCommitRecovery(t *testing.T) {
	for _, committed := range []bool{false, true} {
		s := scenario(t)
		s.step(domain.Paid)
		s.jobs.Store = failedCommit{&s.memoryOrders, committed}
		if _, err := s.jobs.ProcessNext(t.Context()); err == nil {
			t.Error("expected commit failure")
		}
		s.jobs.Store = &s.memoryOrders
		s.now = s.o.NextAt
		if committed {
			s.step(domain.Sent)
		} else {
			s.step(domain.RefundDue)
			s.step(domain.Refunded)
		}
		if len(s.calls) != 3 || s.calls[1] != "generate" {
			t.Fatal(s.calls)
		}
	}
}
