package vercel

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/Seraf-seraf/go-toolkit/pkg/logx"
	openaiadapter "github.com/Seraf-seraf/yanineko/internal/adapters/openai"
	"github.com/Seraf-seraf/yanineko/internal/adapters/storage/sqlite"
	"github.com/Seraf-seraf/yanineko/internal/adapters/telegram"
	"github.com/Seraf-seraf/yanineko/internal/adapters/webhook"
	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/config"
	"github.com/Seraf-seraf/yanineko/internal/domain"
	"github.com/Seraf-seraf/yanineko/internal/knowledge"
	"github.com/Seraf-seraf/yanineko/internal/observability"
)

func init() {
	slog.SetDefault(newLogger(os.Stdout))
}

func newLogger(writer io.Writer) *slog.Logger {
	return logx.Must(logx.Config{
		Level:   "info",
		Format:  "json",
		Service: "yanineko",
		Writer:  writer,
	})
}

func Handler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		slog.ErrorContext(r.Context(), "configuration unavailable", "event", "stage_failed", "phase", "config", "code", "config_invalid")
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if cfg.InvalidImageOrdersFlag {
		slog.WarnContext(r.Context(), "image orders disabled", "code", "invalid_image_orders_flag")
	}
	telegramClient, err := telegram.NewClient(cfg.TelegramBotToken, cfg.TelegramBotID)
	if err != nil {
		slog.ErrorContext(r.Context(), "configuration unavailable", "event", "stage_failed", "phase", "config", "code", "config_invalid")
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	responder := openaiadapter.New(cfg.OpenAIAPIKey, cfg.OpenAIModel, cfg.OpenAIReasoningEffort, cfg.OpenAIBaseURL)
	memory, err := knowledge.Default()
	if err != nil {
		slog.ErrorContext(r.Context(), "world memory unavailable", "event", "stage_failed", "phase", "knowledge", "code", "knowledge_invalid")
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	handler := webhook.Handler{
		Config:      cfg,
		BotUsername: telegramClient.GetMe,
		LoadMedia:   telegramClient.LoadMedia,
		ProcessImage: imageUpdates(cfg, telegramClient, func(ctx context.Context) (app.ImageOrderStore, func(), error) {
			store, err := sqlite.Open(ctx, cfg.TursoDatabaseURL, cfg.TursoAuthToken)
			if err != nil {
				return nil, nil, err
			}
			return store, func() { _ = store.Close() }, nil
		}),
		Process: func(ctx context.Context, incoming domain.Incoming) error {
			store, err := sqlite.Open(ctx, cfg.TursoDatabaseURL, cfg.TursoAuthToken)
			if err != nil {
				slog.ErrorContext(ctx, "conversation store unavailable", "event", "stage_failed", "update_id", incoming.UpdateID, "phase", "storage_open", "code", "storage_open_failed")
				return err
			}
			defer store.Close()
			service := app.Service{
				SystemPrompt:   cfg.SystemPrompt,
				Store:          store,
				Responder:      responder,
				MediaDescriber: responder,
				Tools: []app.Tool{app.MemoryTool(func(ctx context.Context, q string) (domain.ToolOutput, error) {
					text, err := memory.Search(ctx, q)
					return domain.ToolOutput{Text: text}, err
				})},
				Messenger: telegramClient,
			}
			return service.Handle(ctx, incoming)
		},
	}
	handler.ServeHTTP(w, r)
}

func imageUpdates(cfg config.Config, client *telegram.Client, open func(context.Context) (app.ImageOrderStore, func(), error)) func(context.Context, telegram.Update, string) (bool, error) {
	return func(ctx context.Context, update telegram.Update, username string) (bool, error) {
		if !cfg.ImageOrdersEnabled && telegram.IsImageOffer(update) {
			observability.Start(ctx, update.ID, "image_command").Outcome(ctx, "ignored", "reason", "orders_disabled")
			return true, nil
		}
		store, closeStore, err := open(ctx)
		if err != nil {
			observability.Start(ctx, update.ID, "image_command").Fail(ctx, "storage_open_failed")
			return true, err
		}
		defer closeStore()
		orders := app.ImageOrders{Store: store, BotID: cfg.TelegramBotID}
		return client.ProcessImage(ctx, update, username, orders, cfg.ImageOrdersEnabled)
	}
}
