package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/adapters/botx"
	openaiadapter "github.com/Seraf-seraf/yanineko/internal/adapters/openai"
	"github.com/Seraf-seraf/yanineko/internal/adapters/storage/sqlite"
	"github.com/Seraf-seraf/yanineko/internal/adapters/telegram"
	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/config"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := start(ctx, os.Getenv); err != nil && ctx.Err() == nil {
		slog.Error("image worker startup failed", "code", err.Error())
		os.Exit(1)
	}
}

func start(ctx context.Context, getenv func(string) string) error {
	c, err := config.LoadImageWorker(getenv)
	if err != nil {
		return err
	}
	tg, err := telegram.NewClient(c.TelegramBotToken, c.TelegramBotID)
	if err != nil {
		return errors.New("telegram_configuration")
	}
	generator, err := openaiadapter.NewImageGenerator(c.OpenAIAPIKey, c.OpenAIBaseURL)
	if err != nil {
		return errors.New("image_configuration")
	}
	billing, err := openBilling(ctx, c, tg.GetMe)
	if err != nil {
		return err
	}
	defer billing.Close()
	store, err := sqlite.Open(ctx, c.TursoDatabaseURL, c.TursoAuthToken)
	if err != nil {
		return errors.New("storage_unavailable")
	}
	defer store.Close()
	jobs := app.ImageJobs{
		ImageOrders: app.ImageOrders{Store: store, BotID: c.TelegramBotID},
		WorkerID:    rand.Text(),
		ProviderID:  billing.ProviderID(),
		Billing:     billing,
		Generator:   generator,
		Messenger:   tg,
	}
	run(ctx, jobs.ProcessNext, sleep)
	return nil
}

func openBilling(ctx context.Context, c config.ImageWorker, getMe func(context.Context) (string, error)) (*botx.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, app.TelegramImageTimeout+2*app.BillingTimeout)
	defer cancel()
	username, err := getMe(ctx)
	if err != nil {
		return nil, errors.New("telegram_identity_unavailable")
	}
	billing, err := botx.Open(ctx, c.BotxBaseURL, c.BotxAPIKey, username)
	if err != nil {
		return nil, errors.New("botx_identity_unavailable")
	}
	pct, err := billing.Rate(ctx)
	if _, priceErr := domain.QuoteForTotal(pct); err != nil || priceErr != nil {
		slog.WarnContext(ctx, "new image orders unavailable", "code", "price_unavailable")
	}
	return billing, nil
}

func run(ctx context.Context, next func(context.Context) (bool, error), wait func(context.Context, time.Duration)) {
	const (
		idleDelay  = time.Second
		errorDelay = 5 * time.Second
	)
	for ctx.Err() == nil {
		worked, err := next(ctx)
		if ctx.Err() != nil {
			return
		}
		switch {
		case err != nil:
			if !worked {
				slog.ErrorContext(ctx, "image job lookup failed", "code", "storage_unavailable")
			}
			wait(ctx, errorDelay)
		case !worked:
			wait(ctx, idleDelay)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
