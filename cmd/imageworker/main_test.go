package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunWorker(t *testing.T) {
	for _, test := range []struct {
		name   string
		busy   bool
		failed bool
		waits  int
	}{
		{"empty", false, false, 1}, {"busy", true, false, 0}, {"storage error", true, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls, waits := 0, 0
			next := func(context.Context) (bool, error) {
				calls++
				if calls > 1 {
					cancel()
					return false, nil
				}
				if test.failed {
					return false, errors.New("temporary")
				}
				return test.busy, nil
			}
			wait := func(_ context.Context, d time.Duration) {
				if d <= 0 {
					t.Fatal("busy loop")
				}
				waits++
				cancel()
			}
			run(ctx, next, wait)
			if waits != test.waits || calls < 1 || calls > 2 {
				t.Fatal(calls, waits)
			}
		})
	}
}

func TestReadiness(t *testing.T) {
	ok := func(context.Context) (string, error) { return "yanineko", nil }
	bad := func(context.Context) (string, error) { return "", errors.New("wrong identity") }
	verify := func(_ context.Context, name string) error {
		if name != "yanineko" {
			return errors.New("wrong name")
		}
		return nil
	}
	mismatch := func(context.Context, string) error { return errors.New("wrong bot") }
	rate := func(context.Context) (string, error) { return "0.5", nil }
	for _, check := range []struct {
		tg      func(context.Context) (string, error)
		bot     func(context.Context, string) error
		allowed bool
	}{
		{ok, verify, true}, {bad, verify, false}, {ok, mismatch, false},
	} {
		if err := checkIdentity(t.Context(), check.tg, check.bot, rate); (err == nil) != check.allowed {
			t.Fatal(err)
		}
	}
	// Disabling new prices cannot disable recovery of paid orders.
	noRate := func(context.Context) (string, error) { return "", errors.New("rate disabled") }
	if err := checkIdentity(t.Context(), ok, verify, noRate); err != nil {
		t.Fatal(err)
	}
}

func TestStartupRequiresConfig(t *testing.T) {
	if err := start(t.Context(), func(string) string { return "" }); err == nil {
		t.Fatal("no config accepted")
	}
}
