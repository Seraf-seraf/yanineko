package vercel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Seraf-seraf/yanineko/internal/adapters/storage/sqlite"
	"github.com/Seraf-seraf/yanineko/internal/adapters/telegram"
	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/config"
	"github.com/Seraf-seraf/yanineko/internal/knowledge"
)

func TestNewLoggerUsesJSONInfoLevelAndServiceName(t *testing.T) {
	var output bytes.Buffer
	logger := newLogger(&output)
	logger.Debug("hidden debug event")
	logger.Info("visible event", "phase", "bootstrap")

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("logger wrote %d records, want only the INFO record", len(lines))
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("parse JSON logger output: %v", err)
	}
	if record["level"] != "INFO" || record["msg"] != "visible event" || record["service"] != "yanineko" || record["phase"] != "bootstrap" {
		t.Fatalf("logger record = %#v, want INFO JSON with service and phase", record)
	}
	if slog.Default().Enabled(context.Background(), slog.LevelDebug) || !slog.Default().Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("process default logger does not use the INFO threshold")
	}
}

func TestImageHookDisabledAndEnabled(t *testing.T) {
	for _, test := range []struct {
		name      string
		enabled   bool
		wantOpens int
	}{
		{"disabled", false, 0}, {"enabled", true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			tg, err := telegram.NewClient("123456789:test", 123456789)
			if err != nil {
				t.Fatal(err)
			}
			opened := 0
			config := config.Config{TelegramBotID: 123456789, ImageOrdersEnabled: test.enabled}
			hook := imageUpdates(config, tg, func(context.Context) (*sqlite.Store, error) {
				opened++
				return nil, errors.New("test open")
			}, nil)
			update, _, err := telegram.ParseUpdate(strings.NewReader(`{"update_id":12,"message":{"message_id":1,"chat":{"type":"private","id":9},"from":{"id":9},"text":"/draw кот","entities":[{"type":"bot_command","offset":0,"length":5}]}}`))
			if err != nil {
				t.Fatal(err)
			}
			handled, err := hook(t.Context(), update, "")
			if !handled || opened != test.wantOpens || (err != nil) != test.enabled {
				t.Fatalf("handled=%t opened=%d err=%v", handled, opened, err)
			}
			update.Message.Text = "/draw_status 42"
			update.Message.Entities[0].Length = len("/draw_status")
			if handled, err = hook(t.Context(), update, ""); !handled || err == nil || opened != test.wantOpens+1 {
				t.Fatal("status route unavailable")
			}
		})
	}
}

func TestChatServiceFeatureFlag(t *testing.T) {
	memory, err := knowledge.Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		service := chatService(config.Config{ImageOrdersEnabled: enabled}, nil, nil, nil, memory)
		var draw, lookup bool
		for _, tool := range service.Tools {
			draw = draw || tool.Spec.Name == app.ImageToolName
			lookup = lookup || tool.Spec.Name == app.MemoryToolName
		}
		if !lookup || draw != enabled || service.Persona.SelfID == "" {
			t.Fatalf("enabled=%v lookup=%v draw=%v", enabled, lookup, draw)
		}
	}
}
