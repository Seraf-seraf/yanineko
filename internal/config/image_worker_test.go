package config

import (
	"strings"
	"testing"
)

func TestLoadImageWorker(t *testing.T) {
	values := validValues()
	delete(values, "SYSTEM_PROMPT")
	delete(values, "TELEGRAM_WEBHOOK_SECRET")
	values["BOTX_API_KEY"] = "test-worker-key"
	values["BOTX_BOT_ID"] = "1"
	cfg, err := LoadImageWorker(lookup(values))
	if err != nil || cfg.TelegramBotID != 123456789 || cfg.BotxBotID != 1 || cfg.BotxBaseURL != "https://botx.charm-by-sylora.ru/api/bot/v1" {
		t.Fatal("valid worker settings rejected", err)
	}
	for _, test := range []struct{ name, value string }{
		{"TELEGRAM_BOT_TOKEN", "x"},
		{"OPENAI_API_KEY", ""},
		{"OPENAI_BASE_URL", "http://example.test/v1"},
		{"TURSO_DATABASE_URL", "file:db"},
		{"TURSO_AUTH_TOKEN", ""},
		{"BOTX_API_KEY", ""},
		{"BOTX_BOT_ID", "0"},
		{"BOTX_BOT_ID", "x"},
		{"BOTX_BASE_URL", "http://example.test/api/bot/v1"},
		{"BOTX_BASE_URL", "https://secret@botx.test/api/bot/v1"},
		{"BOTX_BASE_URL", "https://botx.test/wrong"},
		{"BOTX_BASE_URL", "https://botx.test/api/bot/v1?x=y"},
	} {
		old := values[test.name]
		values[test.name] = test.value
		_, err := LoadImageWorker(lookup(values))
		if err == nil || strings.Contains(err.Error(), "test-worker-key") {
			t.Error(test.name)
		}
		values[test.name] = old
	}
	values["BOTX_BASE_URL"] = "http://127.0.0.1:8081/api/bot/v1"
	if cfg, err = LoadImageWorker(lookup(values)); err != nil || cfg.BotxBaseURL != values["BOTX_BASE_URL"] {
		t.Fatal(err)
	}
}
