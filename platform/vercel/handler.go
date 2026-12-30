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
	open := func(ctx context.Context) (*sqlite.Store, error) {
		return sqlite.Open(ctx, cfg.TursoDatabaseURL, cfg.TursoAuthToken)
	}
	build := func(store *sqlite.Store) app.Service {
		return chatService(cfg, store, telegramClient, responder, memory)
	}
	handler := webhook.Handler{
		Config:       cfg,
		BotUsername:  telegramClient.GetMe,
		LoadMedia:    telegramClient.LoadMedia,
		ProcessImage: imageUpdates(cfg, telegramClient, open, build),
		Process: func(ctx context.Context, incoming domain.Incoming) error {
			store, err := open(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "conversation store unavailable", "event", "stage_failed", "update_id", incoming.UpdateID, "phase", "storage_open", "code", "storage_open_failed")
				return err
			}
			defer store.Close()
			return build(store).Handle(ctx, incoming)
		},
	}
	handler.ServeHTTP(w, r)
}

func chatService(cfg config.Config, store *sqlite.Store, client *telegram.Client, responder *openaiadapter.Client, memory *knowledge.Index) app.Service {
	tools := []app.Tool{app.MemoryTool(memory.Lookup)}
	if cfg.ImageOrdersEnabled {
		orders := app.ImageOrders{Store: store, BotID: cfg.TelegramBotID}
		tools = append(tools, app.ImageTool(orders, store))
	}
	return app.Service{SystemPrompt: cfg.SystemPrompt, Persona: memory.Persona(), Store: store,
		Responder: responder, MediaDescriber: responder, Tools: tools, Messenger: client}
}

func imageUpdates(cfg config.Config, client *telegram.Client, open func(context.Context) (*sqlite.Store, error), build func(*sqlite.Store) app.Service) func(context.Context, telegram.Update, string) (bool, error) {
	return func(ctx context.Context, update telegram.Update, username string) (bool, error) {
		if !cfg.ImageOrdersEnabled && telegram.IsImageOffer(update) {
			observability.Start(ctx, update.ID, "image_command").Outcome(ctx, "ignored", "reason", "orders_disabled")
			return true, nil
		}
		store, err := open(ctx)
		if err != nil {
			observability.Start(ctx, update.ID, "image_command").Fail(ctx, "storage_open_failed")
			return true, err
		}
		defer store.Close()
		orders := app.ImageOrders{Store: store, BotID: cfg.TelegramBotID}
		return client.ProcessImage(ctx, update, username, orders, cfg.ImageOrdersEnabled, build(store).Handle)
	}
}
