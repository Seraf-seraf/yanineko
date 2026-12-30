package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/adapters/botx"
	openaiadapter "github.com/Seraf-seraf/yanineko/internal/adapters/openai"
	"github.com/Seraf-seraf/yanineko/internal/adapters/telegram"
	"github.com/Seraf-seraf/yanineko/internal/adapters/webhook"
	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/config"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

type testTelegramRoute struct {
	target    *url.URL
	transport http.RoundTripper
}

func (r testTelegramRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	request := req.Clone(req.Context())
	request.URL.Scheme, request.URL.Host = r.target.Scheme, r.target.Host
	return r.transport.RoundTrip(request)
}

type imageHTTP struct {
	responseCalls          int
	t                      *testing.T
	db                     *sql.DB
	scenario               string
	picture                []byte
	mu                     sync.Mutex
	events                 []string
	buttons                []string
	cancel                 string
	purchaseKey, refundKey string
	accessDenied           bool
	available              domain.BCMinor
	declined               bool
	invoice                map[string]any
	invoiceReads           int
	cardHeader             string
	statuses               []string
}

// Both shops compete for the same 250 BC. The HTTP fixture serializes
// the two debits in either order, just as a transaction would.
func (h *imageHTTP) spend() bool {
	if h.available < domain.ImagePrice {
		return false
	}
	h.available -= domain.ImagePrice
	return true
}

func (h *imageHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	send := func(body any) {
		if err := json.NewEncoder(w).Encode(body); err != nil {
			h.t.Error(err)
		}
	}
	path := r.URL.Path
	type object = map[string]any
	quote := object{"amountMinor": "24876", "feeMinor": "124", "totalMinor": "25000", "rate": "0.5",
		"sender": object{"kind": "user", "id": "2"}, "recipient": object{"kind": "bot", "id": "87"}, "initiator": "bot", "initiatorId": "87"}
	purchase := func() {
		if h.declined {
			send(object{"kind": "transfer", "status": "rejected", "requestId": h.purchaseKey, "code": "insufficient_funds"})
			return
		}
		send(object{"requestId": h.purchaseKey, "kind": "transfer", "status": "confirmed", "operationId": "3", "quote": quote})
	}
	refund := func() {
		if h.scenario == "invoice rate changed" {
			send(object{"requestId": h.refundKey, "kind": "refund", "status": "confirmed", "operationId": "4", "originalOperationId": "3", "amountMinor": "24876", "rate": "1", "feeMinor": "249", "totalMinor": "25125"})
			return
		}
		send(object{"requestId": h.refundKey, "kind": "refund", "status": "confirmed", "operationId": "4", "originalOperationId": "3", "amountMinor": "24876", "rate": "0.5", "feeMinor": "124", "totalMinor": "25000"})
	}
	switch {
	case strings.HasSuffix(path, "/responses/input_tokens"):
		send(object{"input_tokens": 123})
	case strings.HasSuffix(path, "/responses"):
		var req struct {
			Instructions string                  `json:"instructions"`
			Input        json.RawMessage         `json:"input"`
			ToolChoice   string                  `json:"tool_choice"`
			Tools        []struct{ Name string } `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.t.Error(err)
			return
		}
		choice := "required"
		if h.scenario == "portrait" {
			choice = "auto"
		}
		if req.ToolChoice != choice || len(req.Tools) != 1 || req.Tools[0].Name != app.ImageToolName || !strings.Contains(req.Instructions, "Рыжая лётчица") ||
			strings.Count(string(req.Input), "с котом") != 1 {
			h.t.Errorf("wrong role, tool or input: %+v", req)
		}
		h.responseCalls++
		send(object{"id": "turn", "model": "test", "status": "completed", "output": []object{
			{"type": "function_call", "name": app.ImageToolName, "call_id": "proposal", "arguments": `{"scene":"Рыжая лётчица за столом с котом.","subject_ids":["self"]}`},
		}})
	case strings.HasSuffix(path, "/sendMessage"):
		var msg struct {
			Text   string
			Markup struct {
				Buttons [][]struct {
					Text string
					Data string `json:"callback_data"`
				} `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			h.t.Error(err)
		}
		if h.cardHeader != "" {
			h.t.Error("another message instead of a card edit")
		}
		h.cardHeader, _, _ = strings.Cut(msg.Text, "\n\n")
		for _, row := range msg.Markup.Buttons {
			for _, button := range row {
				if strings.Contains(button.Text, "250 BC") {
					h.buttons = append(h.buttons, button.Data)
				} else if button.Text == "Отменить заказ" {
					h.cancel = button.Data
				}
			}
		}
		send(object{"ok": true, "result": object{"message_id": 25}})
	case strings.HasSuffix(path, "/answerCallbackQuery"):
		send(object{"ok": true, "result": true})
	case strings.HasSuffix(path, "/editMessageText"):
		var edit struct {
			ID       int64 `json:"message_id"`
			Text     string
			Entities []telegram.Entity
			Markup   struct {
				Buttons [][]struct {
					Text, URL string
					Data      string `json:"callback_data"`
				} `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		if err := json.NewDecoder(r.Body).Decode(&edit); err != nil {
			h.t.Error(err)
			return
		}
		header, status, _ := strings.Cut(edit.Text, "\n\n")
		if edit.ID != 25 || header != h.cardHeader || len(edit.Entities) != 1 || edit.Entities[0].Type != "code" {
			h.t.Error("lost card or order number", edit)
		}
		h.statuses = append(h.statuses, status)
		if rows := edit.Markup.Buttons; len(rows) > 0 && h.invoice != nil {
			if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0].URL != "https://t.me/botxchange_bot?startapp=pay_51" ||
				rows[0][0].Data != "" || rows[0][0].Text != "Оплатить 250 BC" {
				h.t.Errorf("invoice keyboard = %+v", rows)
			}
			h.events = append(h.events, "button")
		}
		send(object{"ok": true, "result": object{"message_id": 25}})
	case path == "/api/bot/v1/wallet":
		send(object{"botId": "87", "username": "yanineko", "availableMinor": "0", "lockedMinor": "0"})
	case path == "/api/bot/v1/rates":
		send(object{"transfer": "0.5", "payment": "0.5"})
	case path == "/api/bot/v1/transfers":
		var cmd object
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
			h.t.Error(err)
		}
		recipient, _ := cmd["recipient"].(object)
		if recipient["kind"] != "bot" || recipient["id"] != "87" ||
			cmd["amountMinor"] != "24876" || cmd["expectedRate"] != "0.5" || cmd["userTelegramId"] != "300" ||
			cmd["message"] != "Генерация изображения "+strings.TrimPrefix(h.cardHeader, "Заказ №") {
			h.t.Error("incorrect terms")
		}
		key, _ := cmd["requestId"].(string)
		if key == "" {
			h.t.Error("empty request id")
		}
		if h.purchaseKey != "" {
			if key != h.purchaseKey || h.scenario != "unknown charge" && h.scenario != "access restored" {
				h.t.Error("second purchase")
			}
			purchase()
			return
		}
		h.purchaseKey = key
		h.events = append(h.events, "buy")
		if strings.HasPrefix(h.scenario, "invoice") {
			code := "permission_denied"
			if h.scenario == "invoice refund" {
				code = "permission_budget"
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			send(object{"kind": "transfer", "requestId": key, "status": "rejected", "code": code})
			return
		}
		if h.scenario == "spent elsewhere" {
			h.spend()
		}
		h.declined = !h.spend()
		if h.scenario == "landscape" && h.spend() {
			h.t.Error("the competing payment also succeeded")
		}
		if h.scenario == "unknown charge" || h.scenario == "access restored" || h.scenario == "spent elsewhere" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if h.declined {
			w.WriteHeader(http.StatusUnprocessableEntity)
		}
		purchase()
	case path == "/api/bot/v1/payment-requests":
		var cmd object
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
			h.t.Error(err)
		}
		orderID := strings.TrimPrefix(h.purchaseKey, "order_yn_")
		payer, _ := cmd["payer"].(object)
		if payer["kind"] != "user" || payer["telegramId"] != "300" || cmd["requestId"] != "yn_invoice_"+orderID ||
			cmd["amountMinor"] != "24876" || cmd["purpose"] != "Рисунок №"+strings.TrimPrefix(h.cardHeader, "Заказ №") || cmd["expiresAt"] == nil {
			h.t.Errorf("wrong invoice terms: %v", cmd)
		}
		if h.invoice == nil {
			h.events = append(h.events, "invoice")
			h.invoice = object{"id": "51", "providerBotId": "87", "payer": object{"kind": "user", "id": "2"},
				"amountMinor": "24876", "purpose": cmd["purpose"], "expiresAt": cmd["expiresAt"], "status": "open"}
			if h.scenario == "invoice" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		} else if cmd["expiresAt"] != h.invoice["expiresAt"] {
			h.t.Error("invoice expiry changed on retry")
		}
		send(object{"kind": "payment_create", "requestId": cmd["requestId"], "status": "confirmed", "payment": h.invoice})
	case path == "/api/bot/v1/payment-requests/51":
		h.invoiceReads++
		if h.scenario == "invoice expired" {
			h.invoice["status"] = "expired"
		} else if h.invoiceReads == 2 {
			if h.scenario == "invoice rate changed" {
				h.available -= 25125
			} else if !h.spend() {
				h.t.Error("money already spent before invoice confirmation")
			}
			h.events = append(h.events, "paid")
			h.invoice["status"], h.invoice["operationId"] = "paid", "3"
			h.invoice["rate"], h.invoice["feeMinor"], h.invoice["totalMinor"] = "0.5", "124", "25000"
			if h.scenario == "invoice rate changed" {
				h.invoice["rate"], h.invoice["feeMinor"], h.invoice["totalMinor"] = "1", "249", "25125"
			}
		}
		send(h.invoice)
	case path == "/api/bot/v1/operations/3":
		send(object{"operationId": "3", "kind": "transfer", "amountMinor": "24876", "feeMinor": "124", "transfer": quote})
	case path == "/api/bot/v1/requests/"+h.purchaseKey:
		if h.scenario == "access restored" && !h.accessDenied {
			h.accessDenied = true
			w.WriteHeader(http.StatusForbidden)
			send(object{"code": "forbidden"})
			return
		}
		purchase()
	case path == "/api/bot/v1/requests/"+h.refundKey:
		refund()
	case path == "/api/bot/v1/refunds":
		var cmd map[string]string
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
			h.t.Error(err)
		}
		if len(cmd) != 2 || cmd["operationId"] != "3" || cmd["requestId"] == "" {
			h.t.Error("refund without correct receipt")
		}
		h.events = append(h.events, "refund")
		h.refundKey = cmd["requestId"]
		if h.scenario == "unknown refund" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		refund()
	case strings.HasSuffix(path, "/images/generations"):
		var state string
		var op int
		if err := h.db.QueryRow("SELECT state,purchase_operation_id FROM image_orders").Scan(&state, &op); err != nil || state != "generating" || op != 3 {
			h.t.Errorf("generation before durable payment: %s %d %v", state, op, err)
		}
		h.events = append(h.events, "generate")
		var cmd object
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
			h.t.Error(err)
		}
		size := "1280x720"
		if h.scenario == "portrait" {
			size = "720x1280"
		}
		if cmd["size"] != size || cmd["prompt"] != "Рыжая лётчица за столом с котом." {
			h.t.Errorf("wrong specification: size=%v prompt=%v", cmd["size"], cmd["prompt"])
		}
		data := h.picture
		if h.scenario == "invalid image" || h.scenario == "unknown refund" || h.scenario == "invoice refund" {
			data = []byte("\x89PNG\r\n\x1a\n")
		}
		send(object{"data": []object{{"b64_json": base64.StdEncoding.EncodeToString(data)}}})
	case strings.HasSuffix(path, "/sendPhoto"):
		h.events = append(h.events, "send")
		var saved []byte
		if err := h.db.QueryRow("SELECT jpeg FROM image_orders WHERE state='sending'").Scan(&saved); err != nil || !bytes.Equal(saved, h.picture) {
			h.t.Error("file not persisted before send", err)
		}
		f, _, err := r.FormFile("photo")
		if err != nil {
			h.t.Error(err)
			return
		}
		defer f.Close()
		got, err := io.ReadAll(f)
		if err != nil || !bytes.Equal(got, h.picture) || r.FormValue("chat_id") != "-12" || r.FormValue("message_thread_id") != "6" || !strings.Contains(r.FormValue("reply_parameters"), `"message_id":50`) {
			h.t.Error("incorrect Telegram delivery")
		}
		if h.scenario == "unknown delivery" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if h.scenario == "throttled" && slices.Index(h.events, "send") == len(h.events)-1 {
			w.WriteHeader(http.StatusTooManyRequests)
			send(object{"ok": false, "error_code": 429, "parameters": object{"retry_after": 15}})
			return
		}
		send(object{"ok": true, "result": object{"message_id": 42}})
	default:
		h.t.Errorf("unexpected request %q", path)
		http.NotFound(w, r)
	}
}

type lateImage struct {
	app.ImageGenerator
	now *time.Time
}

func (g lateImage) Generate(ctx context.Context, prompt string, spec domain.ImageSpec, id string) (app.ImageResult, error) {
	result, err := g.ImageGenerator.Generate(ctx, prompt, spec, id)
	*g.now = g.now.Add(domain.GenerationWindow)
	return result, err
}

func TestImageOrderEndToEnd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		final  domain.ImageState
		events []string
	}{
		{"landscape", domain.Sent, []string{"buy", "generate", "send"}},
		{"portrait", domain.Sent, []string{"buy", "generate", "send"}},
		{"invoice", domain.Sent, []string{"buy", "invoice", "button", "paid", "generate", "send"}},
		{"invoice expired", domain.Declined, []string{"buy", "invoice", "button"}},
		{"invoice refund", domain.Refunded, []string{"buy", "invoice", "button", "paid", "generate", "refund"}},
		{"invoice rate changed", domain.Refunded, []string{"buy", "invoice", "button", "paid", "refund"}},
		{"declined", domain.Declined, []string{"buy"}},
		{"spent elsewhere", domain.Declined, []string{"buy"}},
		{"canceled", domain.Canceled, nil},
		{"unknown charge", domain.Sent, []string{"buy", "generate", "send"}},
		{"access restored", domain.Sent, []string{"buy", "generate", "send"}},
		{"invalid image", domain.Refunded, []string{"buy", "generate", "refund"}},
		{"late image", domain.Refunded, []string{"buy", "generate", "refund"}},
		{"unknown refund", domain.Refunded, []string{"buy", "generate", "refund"}},
		{"unknown delivery", domain.Refunded, []string{"buy", "generate", "send", "refund"}},
		{"throttled", domain.Sent, []string{"buy", "generate", "send", "send"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("turso", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxOpenConns(1)
			store := newStore(db)
			defer store.Close()
			ctx := t.Context()
			if err := store.migrate(ctx); err != nil {
				t.Fatal(err)
			}
			orientation := domain.Landscape
			if tc.name == "portrait" {
				orientation = domain.Portrait
			}
			spec := orientation.Spec()
			var picture bytes.Buffer
			if err := jpeg.Encode(&picture, image.NewGray(image.Rect(0, 0, spec.Width, spec.Height)), nil); err != nil {
				t.Fatal(err)
			}
			api := &imageHTTP{t: t, db: db, scenario: tc.name, picture: picture.Bytes(), available: domain.ImagePrice}
			if tc.name == "declined" {
				api.available--
			} else if tc.name == "invoice rate changed" {
				api.available = 25125
			}
			server := httptest.NewServer(api)
			defer server.Close()
			target, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Transport: testTelegramRoute{target: target, transport: server.Client().Transport}}
			tg, err := telegram.NewClientWithHTTP("123456789:test", integrationBotID, client)
			if err != nil {
				t.Fatal(err)
			}
			billing, err := botx.Open(ctx, server.URL+"/api/bot/v1", "test", "yanineko")
			if err != nil {
				t.Fatal(err)
			}
			defer billing.Close()
			generator, err := openaiadapter.NewImageGenerator("test", server.URL+"/v1")
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Millisecond)
			orders := app.ImageOrders{Store: store, BotID: integrationBotID, Now: func() time.Time { return now }}
			jobs := app.ImageJobs{ImageOrders: orders, WorkerID: "first", ProviderID: billing.ProviderID(), Generator: generator, Messenger: tg, Billing: billing}
			if tc.name == "late image" {
				jobs.Generator = lateImage{generator, &now}
			}
			enabled := true
			service := app.Service{
				SystemPrompt: "private rules",
				Persona:      domain.Persona{ID: "pilot", SelfID: "mira", Subject: "Мира", Summary: "Рыжая лётчица"},
				Store:        store, Messenger: tg, Responder: openaiadapter.New("test", "test", "low", server.URL+"/v1"),
				Tools: []app.Tool{app.ImageTool(orders, store)},
			}
			ordinary := 0
			handler := webhook.Handler{
				Config:      config.Config{TelegramBotID: integrationBotID, TelegramWebhookSecret: integrationWebhookSecret},
				BotUsername: func(context.Context) (string, error) { return "yanineko", nil },
				ProcessImage: func(ctx context.Context, u telegram.Update, name string) (bool, error) {
					return tg.ProcessImage(ctx, u, name, orders, enabled, service.Handle)
				},
				Process: func(ctx context.Context, in domain.Incoming) error {
					if enabled {
						return service.Handle(ctx, in)
					}
					ordinary++
					return nil
				},
			}
			post := func(body string) {
				t.Helper()
				req := httptest.NewRequest(http.MethodPost, "/api/webhook", strings.NewReader(body))
				req.Header.Set("X-Telegram-Bot-Api-Secret-Token", integrationWebhookSecret)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != 200 {
					t.Fatalf("webhook %d: %s", rec.Code, rec.Body.String())
				}
			}
			step := func() {
				t.Helper()
				ok, err := jobs.ProcessNext(ctx)
				if !ok || err != nil {
					t.Fatalf("worker step = %v err %v", ok, err)
				}
			}
			draw := `{"update_id":42,"message":{"message_id":50,"chat":{"type":"supergroup","id":-12},"from":{"id":300},"message_thread_id":6,"is_topic_message":true,"text":"/draw@yanineko себя с котом","entities":[{"type":"bot_command","offset":0,"length":14}]}}`
			if tc.name == "portrait" {
				draw = `{"update_id":42,"message":{"message_id":50,"chat":{"type":"supergroup","id":-12},"from":{"id":300},"message_thread_id":6,"is_topic_message":true,"text":"@yanineko нарисуй себя с котом","entities":[{"type":"mention","offset":0,"length":9}]}}`
			}
			post(draw)
			post(draw)
			service.Persona = domain.Persona{ID: "new", Subject: "Другой персонаж"}
			step()
			var id string
			if err := db.QueryRow("SELECT id FROM image_orders WHERE state='offered'").Scan(&id); err != nil {
				t.Fatal(err)
			}
			api.mu.Lock()
			if api.responseCalls != 1 || len(api.events) != 0 {
				t.Errorf("before confirmation: model turns %d events %v", api.responseCalls, api.events)
			}
			buttons := slices.Clone(api.buttons)
			cancel := api.cancel
			number := strings.TrimPrefix(api.cardHeader, "Заказ №")
			api.mu.Unlock()
			if len(number) != 6 || number == id {
				t.Fatalf("public number = %q, internal ID = %q", number, id)
			}
			if tc.name == "landscape" {
				if got, err := orders.Status(ctx, strings.ToLower(number), 300, domain.ConversationKey{ChatID: 300}); err != nil || got.ID != id {
					t.Fatalf("lookup by number = %q, %v", got.ID, err)
				}
			}
			if len(buttons) != 2 {
				t.Fatalf("expected two price buttons, got %d", len(buttons))
			}
			data := buttons[0]
			if orientation == domain.Portrait {
				data = buttons[1]
			}
			if tc.name == "canceled" {
				data = cancel
			}
			click := func(user int) {
				t.Helper()
				post(fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"cb%d","from":{"id":%d},"message":{"date":1,"message_id":25,"chat":{"id":-12,"type":"supergroup"},"message_thread_id":6,"is_topic_message":true,"from":{"id":123456789,"is_bot":true}},"data":%s}}`, user, user, user, strconv.Quote(data)))
			}
			click(301)
			if o, err := store.ImageByID(ctx, integrationBotID, id); err != nil || o.State != domain.Offered {
				t.Fatal("foreign choice accepted", o.State, err)
			}
			click(300)
			click(300)
			enabled = false
			post(`{"update_id":444,"message":{"message_id":67,"chat":{"type":"supergroup","id":-12},"from":{"id":300},"message_thread_id":6,"is_topic_message":true,"text":"@yanineko привет"}}`)
			if ordinary != 1 {
				t.Fatalf("ordinary messages processed %d times", ordinary)
			}
			for n := 0; n < 12; n++ {
				o, err := store.ImageByID(ctx, integrationBotID, id)
				if err != nil {
					t.Fatal(err)
				}
				if o.State.Final() {
					break
				}
				if o.State == domain.ChargeUnknown || o.State == domain.RefundUnknown {
					jobs.WorkerID = "restart"
				}
				if tc.name == "access restored" && (o.Failure == "forbidden" || o.State == domain.Paid) {
					paused, err := store.ImagePaymentsPaused(ctx, integrationBotID)
					if err != nil || paused != (o.State == domain.ChargeUnknown) {
						t.Fatalf("state=%s failure=%s paused=%v err=%v", o.State, o.Failure, paused, err)
					}
				}
				if tc.name == "throttled" && o.State == domain.Ready && o.Retries > 0 && o.NextAt.Sub(now) < 15*time.Second {
					t.Fatalf("delivery retried after %v despite Telegram retry_after=15", o.NextAt.Sub(now))
				}
				if o.NextAt.After(now) {
					now = o.NextAt
				}
				if o.AwaitingPayment() && jobs.WorkerID == "first" {
					jobs.WorkerID = "restart"
					now = o.StartBy.Add(time.Minute)
					if tc.name == "invoice expired" {
						now = o.Invoice.ExpiresAt
					}
				}
				step()
			}
			o, err := store.ImageByID(ctx, integrationBotID, id)
			if err != nil || o.State != tc.final || o.Prompt != "" {
				t.Fatalf("final %s, expected %s, failure %s err %v", o.State, tc.final, o.Failure, err)
			}
			if o.State == domain.Sent && o.DeliveryID != 42 || o.State == domain.Refunded && o.Refund.OperationID != 4 {
				t.Fatal("missing durable result")
			}
			if tc.name == "invalid image" && o.Failure != "generation_invalid_jpeg" {
				t.Fatalf("refund reason = %q", o.Failure)
			}
			var cleared bool
			if err := db.QueryRow("SELECT jpeg IS NULL AND prompt='' FROM image_orders").Scan(&cleared); err != nil || !cleared {
				t.Fatal("sensitive order data was retained", err)
			}
			api.mu.Lock()
			defer api.mu.Unlock()
			if !slices.Equal(api.events, tc.events) {
				t.Fatalf("events %v want %v", api.events, tc.events)
			}
			if tc.name == "landscape" && !slices.Equal(api.statuses, []string{"Проверяю оплату.", "Рисую.", "Готово."}) {
				t.Fatalf("unexpected edits: %v", api.statuses)
			}
			if api.invoice != nil {
				var rejected int
				if err := db.QueryRow("SELECT count(*) FROM image_order_operations WHERE purpose='purchase' AND attempt=1 AND status='rejected' AND rejection IN ('permission_denied','permission_budget')").Scan(&rejected); err != nil || rejected != 1 || o.Purchase.Attempt != 2 {
					t.Fatal("first refusal or invoice was lost", err)
				}
			}
		})
	}
}

func TestImageRequestEndsWithoutOrder(t *testing.T) {
	for _, scenario := range []string{"refusal in chat", "refusal on command", "short deadline"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/input_tokens") {
					_, _ = io.WriteString(w, `{"input_tokens":100}`)
					return
				}
				calls.Add(1)
				_, _ = io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"provider message"}]}]}`)
			}))
			defer server.Close()
			store := openImageTestStore(t, ":memory:")
			messenger := &integrationMessenger{}
			service := app.Service{SystemPrompt: "test", Persona: domain.Persona{ID: "default", Subject: "Мира"}, Store: store, Messenger: messenger,
				Responder: openaiadapter.New("test", "model", "low", server.URL+"/v1"), Tools: []app.Tool{app.ImageTool(app.ImageOrders{Store: store, BotID: 123}, store)}}
			in := sampleIncoming(81, 11, domain.MessageText, "нарисуй себя")
			in.AllowProposals = true
			in.Author = &domain.Author{ID: 22}
			if scenario != "refusal in chat" {
				in.RequestedTool = app.ImageToolName
			}
			ctx := t.Context()
			expected := int32(1)
			if scenario == "short deadline" {
				short, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				ctx = short
				expected = 0
			}
			for range 2 {
				if err := service.Handle(ctx, in); err != nil {
					t.Errorf("retry requested: %v", err)
				}
			}
			if calls.Load() != expected || len(messenger.sent) != 1 || strings.Contains(messenger.sent[0].Text, "provider message") {
				t.Fatalf("model calls %d messages %v", calls.Load(), messenger.sent)
			}
			var n int
			if err := store.db.QueryRow("SELECT COUNT(*) FROM image_orders").Scan(&n); err != nil || n != 0 {
				t.Fatalf("orders=%d err=%v", n, err)
			}
		})
	}
}
