package app

import (
	"context"
	"testing"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

type memoryOrders struct {
	o      domain.ImageOrder
	paused bool
}

func (m *memoryOrders) CreateImage(_ context.Context, o domain.ImageOrder) (domain.ImageOrder, error) {
	m.o = o
	return o, nil
}
func (m *memoryOrders) ImageByID(_ context.Context, botID int64, id string) (domain.ImageOrder, error) {
	if id != m.o.ID || botID != m.o.BotID {
		return domain.ImageOrder{}, ErrOrderNotFound
	}
	o := m.o
	o.JPEG = nil
	return o, nil
}
func (m *memoryOrders) NextImage(_ context.Context, botID int64, now time.Time) (domain.ImageOrder, error) {
	if m.o.BotID != botID || m.o.State.Final() || now.Before(m.o.NextAt) {
		return domain.ImageOrder{}, ErrOrderNotFound
	}
	return m.o, nil
}
func (m *memoryOrders) SaveImage(_ context.Context, prev, next domain.ImageOrder, now func() time.Time) error {
	if m.o.Version != prev.Version || m.o.Owner != prev.Owner || next.Version != prev.Version+1 || prev.State != next.State && !prev.CanMove(next.State, now()) {
		return ErrOrderChanged
	}
	if next.JPEG == nil && !next.State.Final() && next.State != domain.RefundDue {
		next.JPEG = m.o.JPEG
	}
	m.o = next
	return nil
}
func (m *memoryOrders) ImagePaymentsPaused(context.Context, int64) (bool, error) {
	return m.paused, nil
}

func TestImageOrdersAuthor(t *testing.T) {
	ctx := t.Context()
	m := &memoryOrders{}
	orders := ImageOrders{Store: m, BotID: 10}
	in := domain.Incoming{Key: domain.ConversationKey{ChatID: -11, ThreadID: 1}, UpdateID: 3, MessageID: 2, Author: &domain.Author{ID: 1}, Text: "cat"}
	o, err := orders.Offer(ctx, in)
	if err != nil || o.State != domain.Draft || len(o.PublicNumber) != 6 || o.ChooseBy.Sub(o.CreatedAt) != domain.ChoiceWindow {
		t.Fatal(err)
	}
	m.o = transition(o, domain.Offering, o.CreatedAt)
	m.o.LeaseUntil = o.CreatedAt.Add(TelegramImageTimeout + ImageSaveMargin)
	action := domain.ImageAction{ID: o.ID, Key: o.Key, Version: m.o.Version + 1, AuthorID: 1, CardID: 3}
	if _, err = orders.Select(ctx, action, domain.Landscape); err != ErrOfferPending {
		t.Fatal("tap while sendMessage is pending", err)
	}
	m.o = transition(m.o, domain.Offered, o.CreatedAt)
	m.o.CardID = 3
	action.AuthorID = 2
	if _, err = orders.Select(ctx, action, domain.Landscape); err != ErrForeignOrder {
		t.Fatal(err)
	}
	if _, err = orders.Status(ctx, o.ID, 2, o.Key); err != ErrOrderNotFound {
		t.Fatal(err)
	}
	action.AuthorID = 1
	action.Key.ThreadID++
	if _, err = orders.Cancel(ctx, action); err == nil {
		t.Fatal("wrong topic")
	}
	action.Key = o.Key
	if _, err = orders.Select(ctx, action, domain.Portrait); err != nil {
		t.Fatal(err)
	}
	if _, err = orders.Select(ctx, action, domain.Landscape); err == nil || m.o.Orientation != domain.Portrait {
		t.Fatal("duplicate")
	}
	if _, err = orders.Status(ctx, o.ID, 1, domain.ConversationKey{ChatID: 1}); err != nil {
		t.Fatal(err)
	}
}
