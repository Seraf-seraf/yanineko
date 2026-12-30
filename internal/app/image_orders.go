package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

var (
	ErrOrderNotFound    = errors.New("image order not found")
	ErrOrderNumberTaken = errors.New("image order number already taken")
	ErrOrderChanged     = errors.New("image order already changed")
	ErrOfferPending     = errors.New("image order card not yet saved")
	ErrForeignOrder     = errors.New("image order belongs to another author")
	ErrActiveOrder      = errors.New("author already has an active image order")
	ErrInvalidOrder     = errors.New("invalid image order")
)

type ImageOrderStore interface {
	CreateImage(context.Context, domain.ImageOrder) (domain.ImageOrder, error)
	// ImageByID accepts the internal ID or the public number and omits the JPEG.
	ImageByID(context.Context, int64, string) (domain.ImageOrder, error)
	NextImage(context.Context, int64, time.Time) (domain.ImageOrder, error)
	// SaveImage compares version and owner, and samples the clock after acquiring the write lock.
	// A nil JPEG preserves stored bytes unless the order is closing.
	SaveImage(context.Context, domain.ImageOrder, domain.ImageOrder, func() time.Time) error
	ImagePaymentsPaused(context.Context, int64) (bool, error)
}

type ImageOrders struct {
	Store ImageOrderStore
	BotID int64
	Now   func() time.Time
	NewID func() string
}

func (s ImageOrders) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s ImageOrders) id() string {
	if s.NewID != nil {
		return s.NewID()
	}
	const idBytes = 12
	var b [idBytes]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s ImageOrders) Offer(ctx context.Context, in domain.Incoming) (domain.ImageOrder, error) {
	return s.offer(ctx, in, strings.TrimSpace(in.Text), s.Store.CreateImage)
}

func (s ImageOrders) offer(ctx context.Context, in domain.Incoming, prompt string, save func(context.Context, domain.ImageOrder) (domain.ImageOrder, error)) (domain.ImageOrder, error) {
	if s.BotID <= 0 || in.Author == nil || in.Author.ID <= 0 || in.Key.ChatID == 0 || in.MessageID <= 0 || in.UpdateID <= 0 || prompt == "" || len(in.Images) > 0 || in.MediaUnavailable {
		return domain.ImageOrder{}, ErrInvalidOrder
	}
	now := s.now()
	order := domain.ImageOrder{
		ID: s.id(), BotID: s.BotID, AuthorID: in.Author.ID, Key: in.Key, SourceID: in.MessageID, UpdateID: in.UpdateID, Prompt: prompt,
		CreatedAt: now, ChooseBy: now.Add(domain.ChoiceWindow), State: domain.Draft, Version: 1, NextAt: now,
	}
	const (
		numberChars       = 6
		maxNumberAttempts = 3
	)
	for range maxNumberAttempts {
		order.PublicNumber = rand.Text()[:numberChars]
		created, err := save(ctx, order)
		if !errors.Is(err, ErrOrderNumberTaken) {
			return created, err
		}
	}
	return domain.ImageOrder{}, ErrOrderNumberTaken
}

func (s ImageOrders) Status(ctx context.Context, id string, authorID int64, key domain.ConversationKey) (domain.ImageOrder, error) {
	o, err := s.Store.ImageByID(ctx, s.BotID, id)
	if err != nil {
		return domain.ImageOrder{}, err
	}
	if authorID <= 0 || o.AuthorID != authorID || key != o.Key && key.ChatID != authorID {
		return domain.ImageOrder{}, ErrOrderNotFound
	}
	return o, nil
}

func (s ImageOrders) Select(ctx context.Context, a domain.ImageAction, orientation domain.Orientation) (domain.ImageOrder, error) {
	if orientation.Spec().Width == 0 {
		return domain.ImageOrder{}, ErrInvalidOrder
	}
	return s.act(ctx, a, domain.Queued, orientation)
}

func (s ImageOrders) Cancel(ctx context.Context, a domain.ImageAction) (domain.ImageOrder, error) {
	return s.act(ctx, a, domain.Canceled, "")
}

func (s ImageOrders) Redeliver(ctx context.Context, a domain.ImageAction) (domain.ImageOrder, error) {
	return s.act(ctx, a, domain.Ready, "")
}

func (s ImageOrders) act(ctx context.Context, a domain.ImageAction, to domain.ImageState, orientation domain.Orientation) (domain.ImageOrder, error) {
	o, err := s.Store.ImageByID(ctx, s.BotID, a.ID)
	if err != nil {
		return domain.ImageOrder{}, err
	}
	if a.AuthorID != o.AuthorID {
		return domain.ImageOrder{}, ErrForeignOrder
	}
	now := s.now()
	// Telegram can deliver the first tap before sendMessage returns its message ID.
	if o.State == domain.Offering && a.Key == o.Key && now.Before(o.LeaseUntil) {
		return domain.ImageOrder{}, ErrOfferPending
	}
	if o.CardID != a.CardID || a.Key != o.Key {
		return domain.ImageOrder{}, ErrOrderNotFound
	}
	if !o.Matches(a) || !o.CanMove(to, now) || to == domain.Ready && o.State != domain.DeliveryUnknown {
		return o, ErrOrderChanged
	}
	next := transition(o, to, now)
	if to == domain.Queued {
		next.Orientation = orientation
		next.StartBy = now.Add(domain.StartWindow)
	}
	if err := s.Store.SaveImage(ctx, o, next, s.now); err != nil {
		return domain.ImageOrder{}, err
	}
	return next, nil
}

func transition(o domain.ImageOrder, to domain.ImageState, now time.Time) domain.ImageOrder {
	o.State = to
	o.Version++
	o.NextAt = now
	o.Owner = ""
	o.LeaseUntil = time.Time{}
	o.Retries = 0
	if to.Final() || to == domain.RefundDue {
		o.Prompt = ""
		o.JPEG = nil
	}
	return o
}
