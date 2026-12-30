package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

type imageOrderStore struct {
	order       domain.ImageOrder
	createCount int
	readErr     error
}

func (s *imageOrderStore) CreateImage(_ context.Context, order domain.ImageOrder) (domain.ImageOrder, error) {
	s.createCount++
	s.order = order
	return order, nil
}

func (s *imageOrderStore) ImageByID(_ context.Context, botID int64, id string) (domain.ImageOrder, error) {
	if s.readErr != nil {
		return domain.ImageOrder{}, s.readErr
	}
	if botID != s.order.BotID || id != s.order.ID && id != s.order.Number() {
		return domain.ImageOrder{}, app.ErrOrderNotFound
	}
	order := s.order
	order.JPEG = nil
	return order, nil
}

func (s *imageOrderStore) NextImage(context.Context, int64, time.Time) (domain.ImageOrder, error) {
	return domain.ImageOrder{}, app.ErrOrderNotFound
}

func (s *imageOrderStore) SaveImage(_ context.Context, previous, next domain.ImageOrder, now func() time.Time) error {
	if s.order.Version != previous.Version || s.order.State != previous.State ||
		next.Version != previous.Version+1 ||
		previous.State != next.State && !previous.CanMove(next.State, now()) {
		return app.ErrOrderChanged
	}
	s.order = next
	return nil
}

func (s *imageOrderStore) ImagePaymentsPaused(context.Context, int64) (bool, error) {
	return false, nil
}

func TestProcessImageRoutesDrawAndConsumesUnaddressedGroupCommand(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	store := &imageOrderStore{}
	orders := app.ImageOrders{Store: store, BotID: testBotID, Now: func() time.Time { return time.Unix(100, 0) }}
	client := newClient(testBotToken, testBotID, "http://telegram.invalid", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("draft creation must not call Telegram API")
		return nil, errors.New("unexpected request")
	})})
	private := Update{ID: 11, Message: &Message{
		ID: 22, Chat: Chat{ID: 55, Type: "private"}, From: &User{ID: 55, Username: "owner"},
		Text: "/draw@Yani_Neko_Bot Кошка на крыше", Entities: []Entity{{Type: "bot_command", Offset: 0, Length: len("/draw@Yani_Neko_Bot")}},
	}}
	var requests []domain.Incoming
	process := func(_ context.Context, in domain.Incoming) error { requests = append(requests, in); return nil }
	handled, err := client.ProcessImage(context.Background(), private, "yani_neko_bot", orders, true, process)
	if err != nil || !handled {
		t.Fatalf("ProcessImage(private) = (%t, %v)", handled, err)
	}
	if len(requests) != 1 || requests[0].RequestedTool != app.ImageToolName || requests[0].Author.ID != 55 || requests[0].Key.ChatID != 55 || !requests[0].AllowProposals || requests[0].Text != "Кошка на крыше" || store.createCount != 0 {
		t.Fatalf("draw not delegated: %+v", requests)
	}
	if strings.Contains(logs.String(), requests[0].Text) || strings.Contains(logs.String(), private.Message.From.Username) {
		t.Fatalf("unexpected log: %s", logs.String())
	}
	logs.Reset()

	group := Update{ID: 12, Message: &Message{
		ID: 23, Chat: Chat{ID: -1001, Type: "supergroup"}, From: &User{ID: 77},
		Text: "/draw без обращения", Entities: []Entity{{Type: "bot_command", Offset: 0, Length: 5}},
	}}
	handled, err = client.ProcessImage(context.Background(), group, "yani_neko_bot", orders, true, process)
	if err != nil || !handled || len(requests) != 1 {
		t.Fatalf("unaddressed group command = (%t, %v), created %d orders", handled, err, store.createCount)
	}
	if !strings.Contains(logs.String(), `"reason":"group_command_not_addressed"`) || strings.Contains(logs.String(), "без обращения") {
		t.Fatalf("unexpected group log: %s", logs.String())
	}
	group.ID++
	group.Message.ID++
	group.Message.Text = "/draw @Yani_Neko_Bot Кошка на крыше"
	group.Message.Entities = append(group.Message.Entities, Entity{Type: "mention", Offset: 6, Length: len("@Yani_Neko_Bot")})
	handled, err = client.ProcessImage(t.Context(), group, "yani_neko_bot", orders, true, process)
	if err != nil || !handled || len(requests) != 2 || requests[1].Text != "Кошка на крыше" || requests[1].Author.ID != 77 {
		t.Fatal("addressed group command", handled, err, requests)
	}
}

func TestDrawInPhotoCaptionPromptsWithoutCreatingOrder(t *testing.T) {
	t.Parallel()

	store := &imageOrderStore{}
	var sent sendMessageRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":88}}`)
	}))
	defer server.Close()
	body := `{"update_id":31,"message":{"message_id":32,"date":1700000000,"chat":{"id":55,"type":"private"},"from":{"id":55,"is_bot":false},"caption":"/draw кот","caption_entities":[{"type":"bot_command","offset":0,"length":5}],"photo":[{"file_id":"photo"}]}}`
	update, supported, err := ParseUpdate(strings.NewReader(body))
	if err != nil || !supported || !IsImageOffer(update) {
		t.Fatalf("ParseUpdate() = (%#v, %t, %v)", update, supported, err)
	}
	handled, err := newTestClient(server).ProcessImage(context.Background(), update, "", app.ImageOrders{
		Store: store, BotID: testBotID,
	}, true, nil)
	if err != nil || !handled || store.createCount != 0 || !strings.Contains(sent.Text, "нельзя прикреплять файлы") {
		t.Fatalf("ProcessImage() = (%t, %v), created %d orders, sent %q", handled, err, store.createCount, sent.Text)
	}
}

func TestDrawStatusKeepsGroupDetailsPrivateAndReturnsStoreErrors(t *testing.T) {
	t.Parallel()

	order := domain.ImageOrder{
		ID: "abc", BotID: testBotID, AuthorID: 55, State: domain.Refunding,
		Failure: "insufficient_funds", Key: domain.ConversationKey{ChatID: -1001, ThreadID: 8},
	}
	for _, test := range []struct {
		name     string
		chatID   int64
		chatType string
		threadID int64
		wantText string
	}{
		{name: "group", chatID: -1001, chatType: "supergroup", threadID: 8, wantText: "Обрабатываю заказ."},
		{name: "private owner", chatID: 55, chatType: "private", wantText: "У бота пока не хватает BC"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			store := &imageOrderStore{order: order}
			var sent sendMessageRequest
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&sent)
				_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":88}}`)
			}))
			defer server.Close()
			update := Update{ID: 12, Message: &Message{
				ID: 23, Chat: Chat{ID: test.chatID, Type: test.chatType}, ThreadID: test.threadID, IsTopicMessage: test.threadID != 0,
				From: &User{ID: 55}, Text: "/draw_status@Yani_Neko_Bot abc",
				Entities: []Entity{{Type: "bot_command", Length: len("/draw_status@Yani_Neko_Bot")}},
			}}
			handled, err := newTestClient(server).ProcessImage(context.Background(), update, "yani_neko_bot", app.ImageOrders{
				Store: store, BotID: testBotID,
			}, true, nil)
			if err != nil || !handled || !strings.Contains(sent.Text, test.wantText) || test.chatID < 0 && strings.Contains(sent.Text, "BC") {
				t.Fatalf("ProcessImage() = (%t, %v), sent %q", handled, err, sent.Text)
			}
		})
	}

	readFailure := errors.New("storage unavailable")
	update := Update{ID: 13, Message: &Message{
		ID: 24, Chat: Chat{ID: 55, Type: "private"}, From: &User{ID: 55},
		Text: "/draw_status abc", Entities: []Entity{{Type: "bot_command", Length: len("/draw_status")}},
	}}
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("storage failure must not send a false not-found answer")
		return nil, errors.New("unexpected request")
	})
	_, err := newClient(testBotToken, testBotID, "https://api.telegram.org", &http.Client{Transport: transport}).
		ProcessImage(context.Background(), update, "", app.ImageOrders{
			Store: &imageOrderStore{readErr: readFailure}, BotID: testBotID,
		}, true, nil)
	if !errors.Is(err, readFailure) {
		t.Fatalf("storage error = %v, want preserved error", err)
	}
}

func TestProcessImageCallbackChecksOwnerVersionAndFeatureFlag(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name       string
		userID     int64
		version    int64
		enabled    bool
		wantState  domain.ImageState
		wantAnswer string
		wantAlert  bool
	}{
		{name: "owner", userID: 55, version: 3, enabled: true, wantState: domain.Queued},
		{name: "reply in a group without topics", userID: 55, version: 3, enabled: true, wantState: domain.Queued},
		{name: "other user", userID: 56, version: 3, enabled: true, wantState: domain.Offered, wantAnswer: "Это чужой заказ.", wantAlert: true},
		{name: "double tap", userID: 55, version: 3, enabled: true, wantState: domain.Queued},
		{name: "disabled", userID: 55, version: 3, enabled: false, wantState: domain.Offered, wantAnswer: "Генерация изображений сейчас недоступна.", wantAlert: true},
		{name: "inaccessible message", userID: 55, version: 3, enabled: true, wantState: domain.Offered, wantAnswer: "Кнопка недоступна.", wantAlert: true},
		{name: "first tap while card is sending", userID: 55, version: 3, enabled: true, wantState: domain.Offering, wantAnswer: "Нажми ещё раз через пару секунд."},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			store := &imageOrderStore{order: domain.ImageOrder{
				ID: "abc", BotID: testBotID, AuthorID: 55, Key: domain.ConversationKey{ChatID: -1001, ThreadID: 8},
				CardID: 88, Version: 3, State: domain.Offered, ChooseBy: time.Now().Add(time.Minute),
			}}
			switch test.name {
			case "reply in a group without topics":
				store.order.Key.ThreadID = 0
				store.order.SourceID = 8
			case "first tap while card is sending":
				store.order.State, store.order.Version, store.order.CardID = domain.Offering, 2, 0
				store.order.LeaseUntil = time.Now().Add(app.TelegramImageTimeout)
			case "double tap":
				store.order.State, store.order.Version, store.order.Orientation = domain.Queued, 4, domain.Landscape
			}
			var answer answerCallbackRequest
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/bot"+testBotToken+"/answerCallbackQuery" {
					t.Errorf("request path = %q", r.URL.Path)
				}
				if err := json.NewDecoder(r.Body).Decode(&answer); err != nil {
					t.Errorf("decode answer: %v", err)
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			}))
			defer server.Close()
			client := newTestClient(server)
			from := &User{ID: test.userID}
			date := int64(1700000000)
			if test.name == "inaccessible message" {
				date = 0
			}
			update := Update{CallbackQuery: &CallbackQuery{
				ID: "callback-1", From: from,
				Message: &Message{ID: 88, Date: date, Chat: Chat{ID: -1001, Type: "supergroup"}, ThreadID: 8,
					From: &User{ID: testBotID, IsBot: true}},
				Data: "ynimg:abc:" + strconv.FormatInt(test.version, 10) + ":p",
			}}
			if test.name == "reply in a group without topics" {
				update.CallbackQuery.Message.ReplyToMessage = &Message{ID: store.order.SourceID}
			} else {
				update.CallbackQuery.Message.IsTopicMessage = true
			}
			handled, err := client.ProcessImage(context.Background(), update, "", app.ImageOrders{
				Store: store, BotID: testBotID,
			}, test.enabled, nil)
			if err != nil || !handled || store.order.State != test.wantState || answer.CallbackQueryID != "callback-1" || answer.Text != test.wantAnswer || answer.ShowAlert != test.wantAlert {
				t.Fatalf("ProcessImage = (%t, %v), state %s, answer %#v", handled, err, store.order.State, answer)
			}
			if test.name == "owner" && store.order.Orientation != domain.Portrait {
				t.Fatalf("orientation = %s", store.order.Orientation)
			}
		})
	}
}

func TestShowOfferUsesVersionedButtonsAndThread(t *testing.T) {
	t.Parallel()

	var request sendMessageRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode offer: %v", err)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":91}}`)
	}))
	defer server.Close()
	order := domain.ImageOrder{
		ID: "ab12", State: domain.Offered, Version: 8, Key: domain.ConversationKey{ChatID: -1001, ThreadID: 7},
		SourceID: 22, Quote: domain.ImageQuote{Rate: "0.5", Amount: 24876, Fee: 124},
	}
	id, err := newTestClient(server).ShowOffer(context.Background(), order)
	if err != nil || id != 91 {
		t.Fatalf("ShowOffer = (%d, %v)", id, err)
	}
	if request.ChatID != order.Key.ChatID || request.MessageThreadID != order.Key.ThreadID ||
		request.ReplyParameters.MessageID != order.SourceID || !strings.Contains(request.Text, "250 BC") ||
		!strings.Contains(request.Text, "комиссию 1,24 BC") ||
		!strings.Contains(request.Text, "все в группе") || request.ReplyMarkup == nil {
		t.Fatalf("offer request = %#v", request)
	}
	copiedOrderNumber(t, request.Text, request.Entities, order.ID)
	buttons := request.ReplyMarkup.InlineKeyboard
	if len(buttons) != 3 || len(buttons[0]) != 1 || len(buttons[1]) != 1 || len(buttons[2]) != 1 {
		t.Fatalf("keyboard rows = %#v", buttons)
	}
	for _, row := range buttons {
		button := row[0]
		parsed, err := parseImageCallback(button.CallbackData)
		if err != nil || parsed.orderID != order.ID || parsed.version != order.Version || len(button.CallbackData) > maxCallbackBytes {
			t.Errorf("button %#v parsed as %#v, %v", button, parsed, err)
		}
	}
}

func TestDeclinedOfferHasNoKeyboard(t *testing.T) {
	t.Parallel()

	var request sendMessageRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&request)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":92}}`)
	}))
	defer server.Close()
	_, err := newTestClient(server).ShowOffer(context.Background(), domain.ImageOrder{
		ID: "ab13", State: domain.Declined, Version: 4, Key: domain.ConversationKey{ChatID: 10}, SourceID: 20,
	})
	if err != nil || request.ReplyMarkup != nil || !strings.Contains(request.Text, "Не удалось определить цену") {
		t.Fatalf("declined offer = %#v, %v", request, err)
	}
}

func TestRefundStatusExplainsFailedGenerationPrivately(t *testing.T) {
	t.Parallel()

	order := domain.ImageOrder{
		Key: domain.ConversationKey{ChatID: -1001}, State: domain.Refunded, Failure: "generation_failed",
		Quote: domain.ImageQuote{Rate: "0.5", Amount: 24876, Fee: 124},
	}
	if text := statusText(order, true); !strings.Contains(text, "нарисовать") || !strings.Contains(text, "250 BC вернулись") {
		t.Fatalf("refund status = %q", text)
	}
	if text := statusText(order, false); strings.Contains(text, "BC") || strings.Contains(text, "автосписан") {
		t.Fatalf("group status = %q", text)
	}
}

func TestDeclinedGroupOrderNumberOpensPrivateStatus(t *testing.T) {
	t.Parallel()

	store := &imageOrderStore{order: domain.ImageOrder{
		ID: "ab12cd34ef56ab12cd34ef56", PublicNumber: "Q6K7TN", BotID: testBotID, AuthorID: 55, CardID: 88,
		Key: domain.ConversationKey{ChatID: -1001}, State: domain.Declined, Failure: "permission_denied",
		Quote: domain.ImageQuote{Rate: "0.5", Amount: 24876, Fee: 124},
	}}
	var card editMessageRequest
	var reply sendMessageRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var dst any = &reply
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			dst = &card
		}
		if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":88}}`)
	}))
	defer server.Close()
	client := newTestClient(server)
	if err := client.UpdateOrder(t.Context(), store.order); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(card.Text, "/draw_status") || strings.Contains(card.Text, "разрешен") || strings.Contains(card.Text, "248,76") {
		t.Fatalf("group status = %q", card.Text)
	}
	if len(card.ReplyMarkup.InlineKeyboard) != 0 {
		t.Fatalf("declined order buttons = %+v", card.ReplyMarkup)
	}
	number := copiedOrderNumber(t, card.Text, card.Entities, store.order.PublicNumber)

	for _, userID := range []int64{55, 56} {
		update := Update{ID: userID, Message: &Message{
			ID: 42, Chat: Chat{ID: userID, Type: "private"}, From: &User{ID: userID},
			Text: "/draw_status " + number, Entities: []Entity{{Type: "bot_command", Length: len("/draw_status")}},
		}}
		orders := app.ImageOrders{Store: store, BotID: testBotID}
		if _, err := client.ProcessImage(t.Context(), update, "", orders, true, nil); err != nil {
			t.Fatal(err)
		}
		if userID == store.order.AuthorID {
			if !strings.Contains(reply.Text, "BOTX") || strings.Contains(reply.Text, number) || strings.Contains(reply.Text, "248,76") {
				t.Fatalf("owner status = %q", reply.Text)
			}
		} else if reply.Text != "Заказ не найден." {
			t.Fatalf("other user status = %q", reply.Text)
		}
	}
}

func copiedOrderNumber(t *testing.T, text string, entities []Entity, want string) string {
	t.Helper()
	if strings.Count(text, want) != 1 || len(entities) != 1 || entities[0].Type != "code" {
		t.Fatalf("order number entities = %+v", entities)
	}
	number, ok := entityText(text, entities[0].Offset, entities[0].Length)
	if !ok || number != want {
		t.Fatalf("copied %q from %q, want %q", number, text, want)
	}
	return number
}

func TestUpdateUnknownDeliveryUsesCurrentVersion(t *testing.T) {
	t.Parallel()

	var request editMessageRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&request)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":88}}`)
	}))
	defer server.Close()
	err := newTestClient(server).UpdateOrder(context.Background(), domain.ImageOrder{
		ID: "abc", State: domain.DeliveryUnknown, Version: 9, CardID: 88,
		Key: domain.ConversationKey{ChatID: -1001, ThreadID: 4},
	})
	if err != nil || len(request.ReplyMarkup.InlineKeyboard) != 1 {
		t.Fatalf("UpdateOrder() error = %v, request %#v", err, request)
	}
	button := request.ReplyMarkup.InlineKeyboard[0][0]
	parsed, err := parseImageCallback(button.CallbackData)
	if err != nil || parsed.version != 9 || parsed.action != 'r' {
		t.Fatalf("retry button = %#v, parsed %#v, %v", button, parsed, err)
	}
}

func TestSendImageRepliesToDrawWithPhotoInTopic(t *testing.T) {
	t.Parallel()

	order := domain.ImageOrder{
		ID: "ab14", State: domain.Sending, Orientation: domain.Landscape,
		Key: domain.ConversationKey{ChatID: -1001, ThreadID: 7}, SourceID: 12, JPEG: testJPEG(t, 1280, 720),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendPhoto") {
			t.Errorf("method = %q", r.URL.Path)
		}
		photo, _, err := r.FormFile("photo")
		if err != nil {
			t.Error(err)
			return
		}
		defer photo.Close()
		data, err := io.ReadAll(photo)
		if err != nil || !bytes.Equal(data, order.JPEG) {
			t.Error("wrong photo", err)
		}
		var reply replyParameters
		if err := json.Unmarshal([]byte(r.FormValue("reply_parameters")), &reply); err != nil ||
			reply.MessageID != order.SourceID || reply.AllowSendingWithoutReply || r.FormValue("chat_id") != "-1001" ||
			r.FormValue("message_thread_id") != "7" || r.FormValue("caption") != "" {
			t.Errorf("unexpected photo parameters = %v", r.MultipartForm.Value)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":93}}`)
	}))
	defer server.Close()
	if id, err := newTestClient(server).SendImage(t.Context(), order); err != nil || id != 93 {
		t.Fatalf("SendImage = (%d, %v)", id, err)
	}
}

func TestSendImageOnlyClassifiesTelegram429AsSafeRetry(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusBadRequest} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": status})
			}))
			defer server.Close()
			order := domain.ImageOrder{
				ID: "ab15", Orientation: domain.Landscape, Key: domain.ConversationKey{ChatID: 1},
				SourceID: 2, JPEG: testJPEG(t, 1280, 720),
			}
			_, err := newTestClient(server).SendImage(context.Background(), order)
			switch status {
			case http.StatusTooManyRequests:
				if !errors.Is(err, app.ErrImageDeliveryTemporary) {
					t.Fatalf("429 error = %v", err)
				}
			case http.StatusBadRequest:
				if !errors.Is(err, app.ErrImageDeliveryRejected) {
					t.Fatalf("400 error = %v", err)
				}
			default:
				if errors.Is(err, app.ErrImageDeliveryTemporary) || errors.Is(err, app.ErrImageDeliveryRejected) {
					t.Fatalf("502 delivery outcome was classified as known: %v", err)
				}
			}
		})
	}
}

func TestNewClientWithHTTPUsesOnlyInjectedTransport(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":123456789,"is_bot":true,"username":"Yani_Neko_Bot"}}`)
	}))
	defer server.Close()
	local, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		clone := request.Clone(request.Context())
		clone.URL.Scheme = local.Scheme
		clone.URL.Host = local.Host
		clone.Host = local.Host
		return server.Client().Transport.RoundTrip(clone)
	})
	client, err := NewClientWithHTTP(testBotToken, testBotID, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetMe(context.Background()); err != nil {
		t.Fatalf("GetMe() through test transport: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y += 24 {
		for x := 0; x < width; x += 24 {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 100, A: 255})
		}
	}
	var data bytes.Buffer
	if err := jpeg.Encode(&data, img, &jpeg.Options{Quality: 60}); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
