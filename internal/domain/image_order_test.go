package domain

import (
	"testing"
	"time"
)

func TestImageRules(t *testing.T) {
	for orientation, want := range map[Orientation]ImageSpec{Landscape: {1280, 720}, Portrait: {720, 1280}} {
		if orientation.Spec() != want {
			t.Error(orientation)
		}
	}
	now := time.Unix(1, 0)
	o := ImageOrder{ID: "first", BotID: 5, AuthorID: 2, Key: ConversationKey{ChatID: -1}, CardID: 7, State: Offered, Version: 3, ChooseBy: now.Add(time.Minute)}
	a := ImageAction{ID: o.ID, AuthorID: 2, Key: o.Key, CardID: 7, Version: 3}
	if !o.Matches(a) || !o.CanMove(Queued, now) || o.CanMove(Queued, o.ChooseBy) {
		t.Fatal("choice")
	}
	a.AuthorID++
	if o.Matches(a) {
		t.Fatal("unauthorized")
	}
}

func TestImageOrderDeadlines(t *testing.T) {
	at := time.Unix(100, 0)
	for _, tc := range []struct{ from, to ImageState }{
		{Offered, Canceled}, {Offered, Queued}, {Queued, Charging}, {Paid, Generating},
		{Generating, Ready}, {Ready, Sending}, {DeliveryUnknown, Ready},
	} {
		order := ImageOrder{State: tc.from, ChooseBy: at, StartBy: at, GenerateBy: at, DeliverBy: at}
		if tc.from == DeliveryUnknown {
			order.RetryBy = at
		}
		for _, delta := range []time.Duration{-time.Microsecond, 0, time.Microsecond} {
			if order.CanMove(tc.to, at.Add(delta)) != (delta < 0) {
				t.Errorf("%s to %s at offset %s", tc.from, tc.to, delta)
			}
		}
	}
}
