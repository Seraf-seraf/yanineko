package config

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

const defaultBotxAPI = "https://botx.charm-by-sylora.ru/api/bot/v1"

type ImageWorker struct {
	TelegramBotToken                 string
	TelegramBotID                    int64
	TursoDatabaseURL, TursoAuthToken string
	OpenAIAPIKey, OpenAIBaseURL      string
	BotxAPIKey, BotxBaseURL          string
	BotxBotID                        int64
}

// LoadImageWorker never reads chat instructions, webhook secrets, or the feature flag.
// The worker must be able to finish accepted orders after new offers are disabled.
func LoadImageWorker(getenv func(string) string) (ImageWorker, error) {
	if getenv == nil {
		return ImageWorker{}, errors.New("environment reader is required")
	}
	c := ImageWorker{
		TelegramBotToken: getenv("TELEGRAM_BOT_TOKEN"),
		TursoDatabaseURL: getenv("TURSO_DATABASE_URL"),
		TursoAuthToken:   getenv("TURSO_AUTH_TOKEN"),
		OpenAIAPIKey:     getenv("OPENAI_API_KEY"),
		OpenAIBaseURL:    getenv("OPENAI_BASE_URL"),
		BotxAPIKey:       getenv("BOTX_API_KEY"),
		BotxBaseURL:      getenv("BOTX_BASE_URL"),
	}
	id, err := telegramBotID(c.TelegramBotToken)
	if err != nil {
		return ImageWorker{}, err
	}
	c.TelegramBotID = id
	const maxTokenBytes = 4096
	if !validTursoURL(c.TursoDatabaseURL) || !validSingleLineValue(c.TursoAuthToken) || len(c.TursoAuthToken) > maxTokenBytes {
		return ImageWorker{}, errors.New("invalid Turso settings")
	}
	if !validSingleLineValue(c.OpenAIAPIKey) || c.OpenAIBaseURL != "" && !validBaseURL(c.OpenAIBaseURL) {
		return ImageWorker{}, errors.New("invalid image API settings")
	}
	if c.BotxBaseURL == "" {
		c.BotxBaseURL = defaultBotxAPI
	}
	botID, err := strconv.ParseInt(getenv("BOTX_BOT_ID"), 10, 64)
	if err != nil || botID <= 0 || strconv.FormatInt(botID, 10) != getenv("BOTX_BOT_ID") {
		return ImageWorker{}, errors.New("invalid BOTX_BOT_ID")
	}
	c.BotxBotID = botID
	if !validSingleLineValue(c.BotxAPIKey) || len(c.BotxAPIKey) > maxTokenBytes {
		return ImageWorker{}, errors.New("invalid BOTX_API_KEY")
	}
	u, err := url.Parse(c.BotxBaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(c.BotxBaseURL, "?#") || u.EscapedPath() != "/api/bot/v1" || !(u.Scheme == "https" || u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return ImageWorker{}, errors.New("invalid BOTX_BASE_URL")
	}
	return c, nil
}
