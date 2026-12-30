package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/adapters/telegram"
	"github.com/Seraf-seraf/yanineko/internal/adapters/webhook"
	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/config"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

const integrationBotID int64 = 123456789
const integrationWebhookSecret = "local_integration_secret"

func TestWebhookToSQLiteServiceEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	db, err := sql.Open("turso", ":memory:")
	if err != nil {
		t.Fatalf("open local SQLite-compatible database: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		t.Fatalf("ping local SQLite-compatible database: %v", err)
	}
	store := newStore(db)
	t.Cleanup(func() { _ = store.Close() })
	if err := store.migrate(ctx); err != nil {
		t.Fatalf("migrate local SQLite-compatible database: %v", err)
	}

	responder := &integrationResponder{}
	messenger := &integrationMessenger{}
	botUsernameCalls := 0
	service := app.Service{
		SystemPrompt:   "test character prompt",
		Store:          store,
		Responder:      responder,
		MediaDescriber: integrationMediaDescriber{},
		Messenger:      messenger,
	}
	handler := webhook.Handler{
		Config: config.Config{
			TelegramBotID:         integrationBotID,
			TelegramWebhookSecret: integrationWebhookSecret,
		},
		BotUsername: func(context.Context) (string, error) {
			botUsernameCalls++
			return "YaniNeko", nil
		},
		LoadMedia: func(_ context.Context, update telegram.Update) (telegram.MediaResult, error) {
			if update.Message != nil && len(update.Message.Photo) > 0 {
				return telegram.MediaResult{Images: []domain.Image{{Data: []byte("transient-image-marker"), MIMEType: "image/png"}}, Source: telegram.MediaSourceOriginal}, nil
			}
			return telegram.MediaResult{}, nil
		},
		Process: func(ctx context.Context, incoming domain.Incoming) error {
			return service.Handle(ctx, incoming)
		},
	}

	invalidSecret := serveIntegrationUpdate(t, handler, "wrong_secret", integrationUpdate{
		UpdateID: 100,
		Message:  integrationMessage(1, telegram.Chat{ID: 101, Type: "private"}, "hello", nil, nil, 0),
	})
	if invalidSecret.Code != http.StatusUnauthorized || len(responder.calls) != 0 || len(messenger.sent) != 0 {
		t.Fatalf("invalid-secret request = (%d, AI calls %d, sends %d), want 401 with no side effects", invalidSecret.Code, len(responder.calls), len(messenger.sent))
	}

	private := integrationUpdate{
		UpdateID: 100,
		Message:  integrationMessage(1, telegram.Chat{ID: 101, Type: "private"}, "hello", nil, nil, 0),
	}
	if response := serveIntegrationUpdate(t, handler, integrationWebhookSecret, private); response.Code != http.StatusOK {
		t.Fatalf("private update status = %d, want 200", response.Code)
	}
	if len(responder.calls) != 1 || len(messenger.sent) != 1 || messenger.sent[0].Text != "reply-1" {
		t.Fatalf("private path = (AI calls %d, sends %#v), want one generated reply", len(responder.calls), messenger.sent)
	}
	if responder.calls[0].prompt != "test character prompt" {
		t.Fatalf("model prompt = %q, want configured system prompt", responder.calls[0].prompt)
	}

	groupMention := integrationUpdate{
		UpdateID: 101,
		Message: integrationMessage(
			2,
			telegram.Chat{ID: -1001, Type: "supergroup"},
			"Hey @yanineko",
			[]telegram.Entity{{Type: "mention", Offset: 4, Length: 9}},
			nil,
			0,
		),
	}
	groupMention.Message.From = &telegram.User{ID: 9876543210, Username: "alice", FirstName: "Алиса"}
	if response := serveIntegrationUpdate(t, handler, integrationWebhookSecret, groupMention); response.Code != http.StatusOK {
		t.Fatalf("group mention status = %d, want 200", response.Code)
	}
	if len(responder.calls) != 2 || len(messenger.sent) != 2 || botUsernameCalls != 1 {
		t.Fatalf("group mention path = (AI calls %d, sends %d, username lookups %d), want (2, 2, 1)", len(responder.calls), len(messenger.sent), botUsernameCalls)
	}
	groupHistory := responder.calls[1].history
	if len(groupHistory) != 1 || groupHistory[0].Author == nil || groupHistory[0].Author.ID != 9876543210 || groupHistory[0].Author.Username != "alice" || groupHistory[0].Author.Name != "Алиса" || groupHistory[0].Author.Order != 1 {
		t.Fatalf("group author after webhook and storage = %#v, want Telegram identity and first participant", groupHistory)
	}

	groupReply := integrationUpdate{
		UpdateID: 102,
		Message: integrationMessage(
			3,
			telegram.Chat{ID: -1001, Type: "supergroup"},
			"follow up",
			nil,
			&telegram.ReplyToMessage{From: &telegram.User{ID: integrationBotID, IsBot: true}},
			7,
		),
	}
	if response := serveIntegrationUpdate(t, handler, integrationWebhookSecret, groupReply); response.Code != http.StatusOK {
		t.Fatalf("group reply status = %d, want 200", response.Code)
	}
	if len(responder.calls) != 3 || len(messenger.sent) != 3 {
		t.Fatalf("group reply path = (AI calls %d, sends %d), want (3, 3)", len(responder.calls), len(messenger.sent))
	}
	if messenger.sent[2].Key != (domain.ConversationKey{ChatID: -1001, ThreadID: 7}) || messenger.sent[2].ReplyToMessageID != 3 {
		t.Fatalf("group response target = %#v, want same forum topic and source message", messenger.sent[2])
	}

	about := integrationUpdate{
		UpdateID: 103,
		Message: integrationMessage(
			4,
			telegram.Chat{ID: 101, Type: "private"},
			"/about",
			[]telegram.Entity{{Type: "bot_command", Offset: 0, Length: 6}},
			nil,
			0,
		),
	}
	if response := serveIntegrationUpdate(t, handler, integrationWebhookSecret, about); response.Code != http.StatusOK {
		t.Fatalf("about status = %d, want 200", response.Code)
	}
	if len(responder.calls) != 3 || len(messenger.sent) != 4 || messenger.sent[3].Text != app.AboutMessage {
		t.Fatalf("about path = (AI calls %d, sends %#v), want fixed response and no model call", len(responder.calls), messenger.sent)
	}

	if response := serveIntegrationUpdate(t, handler, integrationWebhookSecret, private); response.Code != http.StatusOK {
		t.Fatalf("duplicate update status = %d, want 200", response.Code)
	}
	if len(responder.calls) != 3 || len(messenger.sent) != 4 {
		t.Fatalf("duplicate update caused side effects: AI calls %d, sends %d", len(responder.calls), len(messenger.sent))
	}

	otherChat := integrationUpdate{
		UpdateID: 104,
		Message:  integrationMessage(5, telegram.Chat{ID: 202, Type: "private"}, "separate chat", nil, nil, 0),
	}
	if response := serveIntegrationUpdate(t, handler, integrationWebhookSecret, otherChat); response.Code != http.StatusOK {
		t.Fatalf("second-chat update status = %d, want 200", response.Code)
	}
	if history := responder.calls[len(responder.calls)-1].history; len(history) != 1 || history[0].Role != domain.RoleUser || history[0].Text != "separate chat" {
		t.Fatalf("second-chat model history = %#v, want only the current chat's input", history)
	}

	sameChatAgain := integrationUpdate{
		UpdateID: 105,
		Message:  integrationMessage(6, telegram.Chat{ID: 101, Type: "private"}, "continue", nil, nil, 0),
	}
	if response := serveIntegrationUpdate(t, handler, integrationWebhookSecret, sameChatAgain); response.Code != http.StatusOK {
		t.Fatalf("same-chat continuation status = %d, want 200", response.Code)
	}
	lastHistory := responder.calls[len(responder.calls)-1].history
	if len(lastHistory) != 1 || lastHistory[0].Role != domain.RoleUser || lastHistory[0].Text != "continue" {
		t.Fatalf("same-chat incremental model history = %#v, want only input after prior checkpoint", lastHistory)
	}
	var archiveCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM conversation_messages WHERE chat_id = 101 AND thread_id = 0`).Scan(&archiveCount); err != nil || archiveCount != 4 {
		t.Fatalf("same-chat archived messages = (%d, %v), want both full turns retained", archiveCount, err)
	}

	mediaUpdate := integrationUpdate{UpdateID: 106, Message: telegram.Message{
		ID: 7, Chat: telegram.Chat{ID: 203, Type: "private"}, From: &telegram.User{ID: 707},
		Caption: "Что изображено?", Photo: []telegram.PhotoSize{{FileID: "test-photo", Width: 100, Height: 100}},
	}}
	if response := serveIntegrationUpdate(t, handler, integrationWebhookSecret, mediaUpdate); response.Code != http.StatusOK {
		t.Fatalf("media update status = %d, want 200", response.Code)
	}
	mediaHistory := responder.calls[len(responder.calls)-1].history
	wantDescription := "Что изображено?\n\n[Описание изображения: На изображении чёрная кошка.]"
	if len(mediaHistory) != 1 || mediaHistory[0].Text != wantDescription {
		t.Fatalf("media model history = %#v, want textual visual description", mediaHistory)
	}
	var storedInput, archivedText string
	if err := db.QueryRowContext(ctx, `SELECT input_text FROM processed_updates WHERE update_id = 106`).Scan(&storedInput); err != nil || storedInput != mediaUpdate.Message.Caption {
		t.Fatalf("idempotency input = (%q, %v), want original caption", storedInput, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT content FROM conversation_messages WHERE update_id = 106 AND role = 'user'`).Scan(&archivedText); err != nil || archivedText != wantDescription {
		t.Fatalf("archived user input = (%q, %v), want image description", archivedText, err)
	}
	if strings.Contains(archivedText, "transient-image-marker") {
		t.Fatal("archived user input contains image bytes")
	}
}

type integrationUpdate struct {
	UpdateID int64            `json:"update_id"`
	Message  telegram.Message `json:"message"`
}

type integrationResponseCall struct {
	cache   domain.ModelContext
	prompt  string
	history []domain.Message
}

type integrationResponder struct {
	calls   []integrationResponseCall
	fail    bool
	offered []bool
}

type integrationMediaDescriber struct{ err error }

func (d integrationMediaDescriber) Describe(_ context.Context, _ int64, _ []domain.Image) (string, error) {
	if d.err != nil {
		return "", d.err
	}
	return "На изображении чёрная кошка.", nil
}

func (r *integrationResponder) Respond(ctx context.Context, request domain.AgentRequest, tools domain.AgentTools) (domain.AgentResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.AgentResult{}, err
	}
	r.calls = append(r.calls, integrationResponseCall{
		cache:   request.Context,
		prompt:  request.Instructions,
		history: append([]domain.Message(nil), request.Messages...),
	})
	hasProposal := false
	for _, spec := range tools.Specs() {
		hasProposal = hasProposal || spec.Proposal
	}
	r.offered = append(r.offered, hasProposal)
	if r.fail {
		return domain.AgentResult{}, errors.New("temporary response error")
	}
	return domain.AgentResult{Text: "reply-" + strconv.Itoa(len(r.calls)), ItemsJSON: []byte("[]")}, nil
}

type integrationMessenger struct {
	sent []domain.Outgoing
}

func (m *integrationMessenger) Send(ctx context.Context, outgoing domain.Outgoing) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.sent = append(m.sent, outgoing)
	return int64(900 + len(m.sent)), nil
}

func serveIntegrationUpdate(t *testing.T, handler webhook.Handler, secret string, update integrationUpdate) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(update)
	if err != nil {
		t.Fatalf("marshal update: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/webhook", bytes.NewReader(body))
	request.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func integrationMessage(messageID int64, chat telegram.Chat, text string, entities []telegram.Entity, reply *telegram.ReplyToMessage, threadID int64) telegram.Message {
	return telegram.Message{
		ID:             messageID,
		Chat:           chat,
		From:           &telegram.User{ID: 700 + messageID},
		Text:           text,
		Entities:       entities,
		ReplyToMessage: reply,
		ThreadID:       threadID,
		IsTopicMessage: threadID != 0,
	}
}

func TestProfileSwitchKeepsSeparateHistories(t *testing.T) {
	store := openImageTestStore(t, ":memory:")
	responder := &integrationResponder{}
	messenger := &integrationMessenger{}
	service := app.Service{Store: store, Messenger: messenger, Responder: responder, SystemPrompt: "system"}
	for n, id := range []string{"first", "second", "first"} {
		service.Persona = domain.Persona{ID: id, Subject: id}
		if err := service.Handle(t.Context(), sampleIncoming(int64(n+1), 44, domain.MessageText, id)); err != nil {
			t.Fatal(err)
		}
		call := responder.calls[n]
		if !strings.Contains(call.prompt, id) {
			t.Fatalf("missing role in instructions: %s", call.prompt)
		}
		if n == 1 && len(call.history) != 1 {
			t.Fatalf("previous history: %v", call.history)
		}
		if n == 2 && (!call.cache.Initialized || call.cache.ThroughMessageOrder != 2 || len(call.history) != 1 || call.history[0].UpdateID != 3) {
			t.Fatalf("lost compacted context: %+v, history: %+v", call.cache, call.history)
		}
	}
	pending := sampleIncoming(4, 44, domain.MessageText, "old private command")
	pending.RequestedTool = "propose_image"
	pending.AllowProposals = true
	pending.ProfileID = "first"
	beginClaimed(t, t.Context(), store, pending)
	if _, err := store.db.Exec("UPDATE conversations SET lease_until=0"); err != nil {
		t.Fatal(err)
	}
	next := sampleIncoming(5, 44, domain.MessageText, "after switch")
	service.Persona = domain.Persona{ID: "second", Subject: "second"}
	if err := service.Handle(t.Context(), next); err != app.ErrBusy {
		t.Fatalf("want retry for new update, got %v", err)
	}
	if len(responder.calls) != 3 || messenger.sent[3].ReplyToMessageID != pending.MessageID {
		t.Fatal("stale request was regenerated or not closed")
	}
	if err := service.Handle(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	if err := service.Handle(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	if len(responder.calls) != 4 {
		t.Fatal("duplicate notice or stuck chat")
	}
	var raw string
	if err := store.db.QueryRow("SELECT input_text FROM processed_updates WHERE update_id=4").Scan(&raw); err != nil || raw != "" {
		t.Fatalf("unredacted command: %q %v", raw, err)
	}
}

func TestRetryAfterReplyThreadNormalization(t *testing.T) {
	store := openImageTestStore(t, ":memory:")
	message := sampleIncoming(150, -222, domain.MessageText, "привет")
	message.Author = &domain.Author{ID: 55}
	message.Key.ThreadID = 13
	claim := beginClaimed(t, t.Context(), store, message)
	if err := store.CommitResponse(t.Context(), claim, "привет", testModelContext()); err != nil {
		t.Fatal(err)
	}
	message.Key.ThreadID = 0
	repeated, err := store.Begin(t.Context(), message, app.ConversationLeaseDuration)
	if err != nil || repeated.Status != app.BeginReady || repeated.Claim.Incoming.Key != claim.Incoming.Key {
		t.Fatalf("lost existing delivery %+v %v", repeated, err)
	}
}

func TestResumeAfterModelFailure(t *testing.T) {
	for _, scenario := range []string{"changed profile", "orders enabled", "second failure"} {
		t.Run(scenario, func(t *testing.T) {
			store := openImageTestStore(t, ":memory:")
			responder := &integrationResponder{fail: true}
			messenger := &integrationMessenger{}
			service := app.Service{Store: store, Responder: responder, Messenger: messenger, SystemPrompt: "app", Persona: domain.Persona{ID: "first", Subject: "Первая"}}
			in := sampleIncoming(101, 7, domain.MessageText, "нарисуй себя")
			in.Author = &domain.Author{ID: 65}
			in.AllowProposals = true
			if err := service.Handle(t.Context(), in); err == nil {
				t.Fatal("first failure must allow Telegram to retry")
			}
			if scenario == "changed profile" {
				service.Persona = domain.Persona{ID: "second", Subject: "Вторая"}
			}
			responder.fail = scenario == "second failure"
			service.Tools = []app.Tool{app.ImageTool(app.ImageOrders{Store: store, BotID: 123}, store)}
			if err := service.Handle(t.Context(), in); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if len(messenger.sent) != 1 || messenger.sent[0].ReplyToMessageID != in.MessageID {
				t.Fatalf("retry reply: %+v", messenger.sent)
			}
			if scenario == "changed profile" {
				if len(responder.calls) != 1 || !strings.Contains(messenger.sent[0].Text, "Роль сменилась") {
					t.Fatal("old request reached a new character")
				}
			} else if len(responder.calls) != 2 || responder.offered[1] || len(responder.calls[1].history) != 1 || responder.calls[1].history[0].Text != in.Text {
				t.Fatalf("lost original request or changed permissions: %+v", responder)
			}
			responder.fail = false
			in.UpdateID++
			in.MessageID++
			in.Text = "новый запрос"
			if err := service.Handle(t.Context(), in); err != nil || !responder.offered[len(responder.offered)-1] {
				t.Fatalf("next request blocked: %v", err)
			}
		})
	}
}

func TestResumeAfterPhotoDescriptionFailure(t *testing.T) {
	for _, first := range []string{"next message", "photo retry", "second failure"} {
		t.Run(first, func(t *testing.T) {
			store := openImageTestStore(t, ":memory:")
			responder := &integrationResponder{}
			messenger := &integrationMessenger{}
			service := app.Service{
				Store: store, Responder: responder, Messenger: messenger,
				MediaDescriber: integrationMediaDescriber{err: errors.New("temporary failure")},
			}
			photo := sampleIncoming(101, 7, domain.MessageText, "Что на фото?")
			photo.Images = []domain.Image{{Data: []byte("photo bytes"), MIMEType: "image/png"}}
			next := sampleIncoming(102, 7, domain.MessageText, "Как дела?")
			ctx := t.Context()
			if err := service.Handle(ctx, photo); err == nil {
				t.Fatal("first failure must allow retry")
			}
			if first != "second failure" {
				service.MediaDescriber = integrationMediaDescriber{}
			}
			if first == "next message" {
				if err := service.Handle(ctx, next); !errors.Is(err, app.ErrBusy) {
					t.Fatalf("expected retry of next message, got %v", err)
				}
			}
			if err := service.Handle(ctx, photo); err != nil {
				t.Fatal(err)
			}
			if len(messenger.sent) != 1 || messenger.sent[0].ReplyToMessageID != photo.MessageID {
				t.Fatalf("photo replies: %+v", messenger.sent)
			}
			if first == "second failure" {
				if len(responder.calls) != 0 || !strings.Contains(messenger.sent[0].Text, "вложение") {
					t.Fatal("expected a single notice without asking the model to guess")
				}
			} else {
				want := "[Описание изображения: На изображении чёрная кошка.]"
				if first == "next message" {
					want = "[Вложение не удалось загрузить или разобрать.]"
				}
				if len(responder.calls) != 1 || len(responder.calls[0].history) != 1 || !strings.Contains(responder.calls[0].history[0].Text, want) {
					t.Fatalf("missing media context: %+v", responder.calls)
				}
			}
			if err := service.Handle(ctx, next); err != nil || len(messenger.sent) != 2 || messenger.sent[1].ReplyToMessageID != next.MessageID {
				t.Fatalf("next message blocked: %v, replies: %+v", err, messenger.sent)
			}
		})
	}
}
