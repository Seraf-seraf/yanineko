package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/config"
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/bot/v1/wallet":
			io.WriteString(w, `{"botId":"42","username":"yanineko","availableMinor":"0","lockedMinor":"0"}`)
		case "/api/bot/v1/rates":
			// A disabled transfer rate must not block recovery of paid orders.
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected BOTX request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := config.ImageWorker{BotxBaseURL: server.URL + "/api/bot/v1", BotxAPIKey: "test"}
	unavailable := func(context.Context) (string, error) { return "", errors.New("unavailable") }
	if _, err := openBilling(t.Context(), cfg, unavailable); err == nil {
		t.Fatal("started without Telegram identity")
	}
	other := func(context.Context) (string, error) { return "other_bot", nil }
	if _, err := openBilling(t.Context(), cfg, other); err == nil {
		t.Fatal("accepted a BOTX key for another bot")
	}
	getMe := func(context.Context) (string, error) { return "yanineko", nil }
	billing, err := openBilling(t.Context(), cfg, getMe)
	if err != nil {
		t.Fatal(err)
	}
	defer billing.Close()
	if billing.ProviderID() != 42 {
		t.Fatalf("provider ID = %d, want 42", billing.ProviderID())
	}
}

func TestStartupRequiresConfig(t *testing.T) {
	if err := start(t.Context(), func(string) string { return "" }); err == nil {
		t.Fatal("no config accepted")
	}
}
