package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
	"github.com/Seraf-seraf/yanineko/internal/observability"
)

const imageCallbackPrefix = "ynimg:"
const maxCallbackBytes = 64

type editMessageRequest struct {
	ChatID      int64                `json:"chat_id"`
	MessageID   int64                `json:"message_id"`
	Text        string               `json:"text"`
	ReplyMarkup inlineKeyboardMarkup `json:"reply_markup"`
}

type answerCallbackRequest struct {
	CallbackQueryID string `json:"callback_query_id"`
	Text            string `json:"text,omitempty"`
	ShowAlert       bool   `json:"show_alert,omitempty"`
}

// IsImageUpdate allows the webhook to skip the separate image-order store for
// unrelated chat messages. The callback prefix is private to this adapter.
func IsImageUpdate(update Update) bool {
	if update.CallbackQuery != nil {
		return update.CallbackQuery.Message != nil &&
			strings.HasPrefix(update.CallbackQuery.Data, imageCallbackPrefix)
	}
	if update.Message == nil {
		return false
	}
	command, _, _, ok := imageCommand(update.Message)
	return ok && (strings.EqualFold(command, "draw") || strings.EqualFold(command, "draw_status"))
}

// IsImageOffer is limited to commands that create a new order.
func IsImageOffer(update Update) bool {
	if update.Message == nil {
		return false
	}
	command, _, _, ok := imageCommand(update.Message)
	return ok && strings.EqualFold(command, "draw")
}

func imageCommand(message *Message) (string, string, string, bool) {
	if message == nil {
		return "", "", "", false
	}
	candidates := []Message{*message}
	if message.Caption != "" {
		candidate := *message
		candidate.Text = message.Caption
		candidate.Entities = message.CaptionEntities
		candidates = append(candidates, candidate)
	}
	for _, candidate := range candidates {
		command, target, ok := parseCommand(&candidate)
		if !ok || !strings.EqualFold(command, "draw") && !strings.EqualFold(command, "draw_status") {
			continue
		}
		for _, entity := range candidate.Entities {
			if entity.Type == "bot_command" && entity.Offset == 0 {
				if entity.Length <= len(candidate.Text) {
					return command, target, strings.TrimSpace(candidate.Text[entity.Length:]), true
				}
				return "", "", "", false
			}
		}
	}
	return "", "", "", false
}

// ProcessImage handles /draw, /draw_status, and callbacks from image cards.
// enabled only controls new orders and selection. Existing order recovery
// actions remain available.
func (c *Client) ProcessImage(ctx context.Context, update Update, username string, orders app.ImageOrders, enabled bool) (bool, error) {
	if !IsImageUpdate(update) {
		return false, nil
	}
	if update.CallbackQuery != nil {
		return true, c.processImageCallback(ctx, update, orders, enabled)
	}

	message := update.Message
	command, target, args, _ := imageCommand(message)
	stage := observability.Start(ctx, update.ID, "image_command")
	ignore := func(reason string) (bool, error) {
		stage.Outcome(ctx, "ignored", "reason", reason)
		return true, nil
	}
	if target != "" && !strings.EqualFold(target, username) {
		return ignore("command_for_other_bot")
	}
	if message.From == nil || message.From.IsBot || message.SenderChat != nil {
		return ignore("ineligible_sender")
	}
	if !eligibleImageChat(message) {
		return ignore("unsupported_chat_type")
	}
	if message.Chat.Type != "private" && target == "" {
		if at := textMentionIndex(args, username); at >= 0 {
			args = strings.TrimSpace(strings.TrimSpace(args[:at]) + " " + strings.TrimSpace(args[at+1+len(username):]))
		} else if !isReplyToBot(message, c.expectedBotID) {
			return ignore("group_command_not_addressed")
		}
	}

	switch strings.ToLower(command) {
	case "draw":
		if !enabled {
			return ignore("orders_disabled")
		}
		if message.Caption != "" || hasMedia(message) {
			stage.Outcome(ctx, "rejected", "reason", "attachment")
			return true, c.sendImageReply(ctx, message, "В команде /draw нельзя прикреплять файлы. Отправьте описание без вложений.")
		}
		if strings.TrimSpace(args) == "" {
			stage.Outcome(ctx, "rejected", "reason", "missing_prompt")
			return true, c.sendImageReply(ctx, message, "Что нарисовать? Например, /draw Кошка на крыше")
		}
		incoming := domain.Incoming{
			UpdateID:  update.ID,
			Key:       imageChatKey(message),
			MessageID: message.ID,
			Text:      args,
			Kind:      domain.MessageText,
			Author: &domain.Author{ID: message.From.ID, Username: message.From.Username,
				Name: strings.TrimSpace(message.From.FirstName + " " + message.From.LastName)},
		}
		order, err := orders.Offer(ctx, incoming)
		if err != nil {
			if errors.Is(err, app.ErrActiveOrder) {
				stage.Outcome(ctx, "rejected", "reason", "active_order")
				return true, c.sendImageReply(ctx, message, "У вас уже есть незавершённый заказ. Проверьте его командой /draw_status НОМЕР.")
			}
			stage.Fail(ctx, "offer_failed")
			return true, err
		}
		stage.Outcome(ctx, "stored", "order_id", order.ID, "state", order.State)
		return true, nil
	case "draw_status":
		stage.Outcome(ctx, "status_requested")
		orderID := strings.TrimSpace(args)
		if orderID == "" || strings.ContainsAny(orderID, " \t\r\n") {
			return true, c.sendImageReply(ctx, message, "Укажите номер заказа: /draw_status НОМЕР")
		}
		order, err := orders.Status(ctx, orderID, message.From.ID, imageChatKey(message))
		if errors.Is(err, app.ErrOrderNotFound) || errors.Is(err, app.ErrForeignOrder) {
			return true, c.sendImageReply(ctx, message, "Заказ не найден.")
		}
		if err != nil {
			return true, err
		}
		if order.State == domain.DeliveryUnknown {
			return true, c.sendImageReply(ctx, message, "Telegram не подтвердил доставку. Если файл не пришёл, нажмите «Отправить ещё раз» в карточке заказа.")
		}
		return true, c.sendImageReply(ctx, message, statusText(order, message.Chat.Type == "private"))
	default:
		return false, nil
	}
}

func eligibleImageChat(message *Message) bool {
	switch message.Chat.Type {
	case "private", "group", "supergroup":
		return true
	default:
		return false
	}
}

// A reply to /draw can have a message_thread_id even in a group without topics.
// Only a topic changes where Telegram should send the card and the picture.
func imageChatKey(message *Message) domain.ConversationKey {
	key := domain.ConversationKey{ChatID: message.Chat.ID}
	if message.IsTopicMessage {
		key.ThreadID = message.ThreadID
	}
	return key
}

func (c *Client) sendImageReply(ctx context.Context, message *Message, text string) error {
	_, err := c.Send(ctx, domain.Outgoing{
		Key:              imageChatKey(message),
		ReplyToMessageID: message.ID,
		Text:             text,
	})
	return err
}

func (c *Client) processImageCallback(ctx context.Context, update Update, orders app.ImageOrders, enabled bool) error {
	query := update.CallbackQuery
	stage := observability.Start(ctx, update.ID, "image_callback")
	callback, err := parseImageCallback(query.Data)
	if err != nil {
		stage.Outcome(ctx, "rejected", "reason", "invalid_callback")
		_ = c.answerCallback(ctx, query.ID, "Кнопка устарела.", true)
		return nil
	}
	message := query.Message
	if message == nil || !eligibleImageChat(message) || message.From == nil ||
		message.Date <= 0 || !message.From.IsBot || message.From.ID != c.expectedBotID ||
		query.From == nil || query.From.ID <= 0 || query.From.IsBot {
		stage.Outcome(ctx, "rejected", "reason", "inaccessible_card")
		_ = c.answerCallback(ctx, query.ID, "Кнопка недоступна.", true)
		return nil
	}
	action := domain.ImageAction{
		ID:       callback.orderID,
		AuthorID: query.From.ID,
		Key:      imageChatKey(message),
		CardID:   message.ID,
		Version:  callback.version,
	}
	if (callback.action == 'l' || callback.action == 'p') && !enabled {
		_, err := orders.Status(ctx, callback.orderID, query.From.ID, action.Key)
		switch {
		case errors.Is(err, app.ErrForeignOrder), errors.Is(err, app.ErrOrderNotFound):
			stage.Outcome(ctx, "rejected", "reason", "foreign_order")
			_ = c.answerCallback(ctx, query.ID, "Это чужой заказ.", true)
		case err != nil:
			stage.Fail(ctx, "status_unavailable")
			return err
		default:
			stage.Outcome(ctx, "ignored", "reason", "orders_disabled")
			_ = c.answerCallback(ctx, query.ID, "Генерация изображений сейчас недоступна.", true)
		}
		return nil
	}

	var order domain.ImageOrder
	switch callback.action {
	case 'l':
		order, err = orders.Select(ctx, action, domain.Landscape)
	case 'p':
		order, err = orders.Select(ctx, action, domain.Portrait)
	case 'x':
		order, err = orders.Cancel(ctx, action)
		if err == nil {
			_ = c.UpdateOrder(ctx, order)
		}
	case 'r':
		order, err = orders.Redeliver(ctx, action)
	default:
		err = app.ErrInvalidOrder
	}
	if err != nil {
		switch {
		case errors.Is(err, app.ErrForeignOrder):
			stage.Outcome(ctx, "rejected", "reason", "foreign_order")
			_ = c.answerCallback(ctx, query.ID, "Это чужой заказ.", true)
		case errors.Is(err, app.ErrOrderChanged) && order.ID != "" && order.State != domain.Offered:
			stage.Outcome(ctx, "ignored", "reason", "already_processed", "state", order.State)
			_ = c.answerCallback(ctx, query.ID, statusText(order, message.Chat.Type == "private"))
		case errors.Is(err, app.ErrOrderNotFound), errors.Is(err, app.ErrOrderChanged), errors.Is(err, app.ErrInvalidOrder):
			stage.Outcome(ctx, "rejected", "reason", "stale_card", "state", order.State)
			_ = c.answerCallback(ctx, query.ID, "Кнопка устарела.", true)
		case errors.Is(err, app.ErrActiveOrder):
			stage.Outcome(ctx, "rejected", "reason", "active_order")
			_ = c.answerCallback(ctx, query.ID, "У вас уже есть незавершённый заказ.", true)
		case errors.Is(err, app.ErrOfferPending):
			stage.Outcome(ctx, "rejected", "reason", "card_pending")
			_ = c.answerCallback(ctx, query.ID, "Кнопки пока недоступны. Попробуйте ещё раз через пару секунд.")
		default:
			stage.Fail(ctx, "order_action_failed")
			return err
		}
		return nil
	}
	stage.Complete(ctx, "state", order.State, "topic", message.IsTopicMessage, "has_thread", message.ThreadID > 0)
	if callback.action == 'l' || callback.action == 'p' {
		_ = c.answerCallback(ctx, query.ID, "Проверяю оплату.")
		return nil
	}
	if callback.action == 'x' {
		_ = c.answerCallback(ctx, query.ID, "Заказ отменён.")
		return nil
	}
	_ = c.answerCallback(ctx, query.ID, "Повторно отправляю файл.")
	return nil
}

type imageCallback struct {
	orderID string
	version int64
	action  byte
}

func imageCallbackData(order domain.ImageOrder, action byte) (string, error) {
	if order.ID == "" || order.Version <= 0 || !validCallbackAction(action) {
		return "", ErrInvalidTelegramRequest
	}
	value := imageCallbackPrefix + order.ID + ":" + strconv.FormatInt(order.Version, 10) + ":" + string(action)
	if len(value) > maxCallbackBytes || !validImageOrderID(order.ID) {
		return "", ErrInvalidTelegramRequest
	}
	return value, nil
}

func parseImageCallback(value string) (imageCallback, error) {
	if len(value) > maxCallbackBytes || !strings.HasPrefix(value, imageCallbackPrefix) {
		return imageCallback{}, ErrInvalidTelegramRequest
	}
	parts := strings.Split(strings.TrimPrefix(value, imageCallbackPrefix), ":")
	if len(parts) != 3 || !validImageOrderID(parts[0]) {
		return imageCallback{}, ErrInvalidTelegramRequest
	}
	version, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || version <= 0 || len(parts[2]) != 1 || !validCallbackAction(parts[2][0]) {
		return imageCallback{}, ErrInvalidTelegramRequest
	}
	return imageCallback{orderID: parts[0], version: version, action: parts[2][0]}, nil
}

func validImageOrderID(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '_' || character == '-' {
			continue
		}
		return false
	}
	return true
}

func validCallbackAction(action byte) bool {
	return action == 'l' || action == 'p' || action == 'x' || action == 'r'
}

func (c *Client) ShowOffer(ctx context.Context, order domain.ImageOrder) (int64, error) {
	if c == nil || order.Key.ChatID == 0 || order.SourceID <= 0 || order.Version <= 0 {
		return 0, ErrInvalidTelegramRequest
	}
	text := "Не удалось определить цену генерации. Попробуйте позже."
	var keyboard *inlineKeyboardMarkup
	if order.State != domain.Declined {
		text = imageOfferText(order)
		landscape, err := imageCallbackData(order, 'l')
		if err != nil {
			return 0, err
		}
		portrait, err := imageCallbackData(order, 'p')
		if err != nil {
			return 0, err
		}
		cancel, err := imageCallbackData(order, 'x')
		if err != nil {
			return 0, err
		}
		price := domain.ImagePrice.String() + " BC"
		keyboard = &inlineKeyboardMarkup{InlineKeyboard: [][]inlineKeyboardButton{
			{{Text: "Горизонтальная · " + price, CallbackData: landscape}},
			{{Text: "Вертикальная · " + price, CallbackData: portrait}},
			{{Text: "Отмена", CallbackData: cancel}},
		}}
	}
	request := sendMessageRequest{
		ChatID:          order.Key.ChatID,
		Text:            text,
		ReplyParameters: replyParameters{MessageID: order.SourceID, AllowSendingWithoutReply: true},
		ReplyMarkup:     keyboard,
	}
	if order.Key.ThreadID > 0 {
		request.MessageThreadID = order.Key.ThreadID
	}
	var result sentMessage
	stage := observability.Start(ctx, order.UpdateID, "image_card")
	if err := c.call(ctx, "sendMessage", request, &result); err != nil {
		var status apiStatusError
		if errors.As(err, &status) {
			stage.Fail(ctx, "telegram_api", "http_status", status.statusCode)
		} else {
			stage.Fail(ctx, "telegram_send_failed")
		}
		return 0, err
	}
	if result.MessageID <= 0 {
		stage.Fail(ctx, "telegram_invalid_response")
		return 0, ErrTelegramResponse
	}
	stage.Complete(ctx, "state", order.State)
	return result.MessageID, nil
}

func imageOfferText(order domain.ImageOrder) string {
	text := fmt.Sprintf("При выборе формата спишу %s BC. Из них %s BC — комиссия.", domain.ImagePrice, order.Quote.Fee)
	if order.Key.ChatID < 0 {
		text += " Картинку отправлю в эту группу."
	}
	return text + "\n\nПри ошибке верну всю сумму. BOTX всё равно учтёт покупку в лимите.\n\nЗаказ №" + order.ID
}

func statusText(order domain.ImageOrder, privateRequest bool) string {
	group := order.Key.ChatID < 0 && !privateRequest
	switch order.State {
	case domain.Draft, domain.Offering:
		return "Готовлю карточку заказа."
	case domain.Offered:
		if group {
			return "Выберите формат картинки. Её увидят все участники чата."
		}
		return imageOfferText(order)
	case domain.Queued, domain.Charging, domain.ChargeUnknown:
		if group {
			return "Проверяю заказ №" + order.ID + "."
		}
		return "Проверяю оплату.\n\nСтатус заказа — /draw_status " + order.ID
	case domain.Paid, domain.Generating:
		return "Рисую картинку по заказу №" + order.ID + "."
	case domain.Ready, domain.Sending:
		return "Отправляю картинку по заказу №" + order.ID + "."
	case domain.DeliveryUnknown:
		return "Заказ №" + order.ID + "\n\nФайл мог уже прийти. Отправить ещё раз бесплатно?"
	case domain.RefundDue, domain.Refunding, domain.RefundUnknown:
		if group {
			return "Обрабатываю заказ №" + order.ID + "."
		}
		switch order.Failure {
		case "insufficient_funds":
			return "Возврат по заказу №" + order.ID + " в обработке. У бота пока не хватает BC. Повторю автоматически."
		case "insufficient_reserve":
			return "Возврат по заказу №" + order.ID + " в обработке. В резерве BOTX пока не хватает BC. Повторю автоматически."
		case "generation_timeout":
			return "Заказ №" + order.ID + "\n\nНе успел нарисовать за 2 минуты. Возвращаю " + domain.ImagePrice.String() + " BC."
		case "generation_failed", "file_unavailable", "delivery_timeout", "delivery_failed":
			return "Заказ №" + order.ID + "\n\nНе удалось отправить картинку. Возвращаю " + domain.ImagePrice.String() + " BC."
		}
		return "Возврат " + domain.ImagePrice.String() + " BC по заказу №" + order.ID + " в обработке."
	case domain.Refunded:
		if group {
			return "Заказ №" + order.ID + " завершён."
		}
		return domain.ImagePrice.String() + " BC по заказу №" + order.ID + " вернулись в кошелёк BOTX."
	case domain.Sent:
		return "Картинка по заказу №" + order.ID + " отправлена."
	case domain.Canceled:
		return "Заказ №" + order.ID + " отменён."
	case domain.Declined:
		if group {
			return "Не удалось выполнить заказ №" + order.ID + "."
		}
		switch order.Failure {
		case "permission_denied":
			return "В BOTX откройте «Баланс» → «Разрешения ботам» → «Выдать разрешение». Выберите @yanineko_cat_bot и разрешите автоматические списания. Затем повторите /draw."
		case "permission_limit", "permission_budget":
			return "Лимита списаний не хватает. Проверьте разрешение в BOTX."
		case "insufficient_funds":
			return "Для заказа нужно " + domain.ImagePrice.String() + " BC."
		case "quote_changed":
			return "Комиссия изменилась. Деньги не списаны. Отправьте /draw ещё раз."
		}
		return "Покупка по заказу №" + order.ID + " не прошла. Деньги не списаны."
	case domain.Expired:
		return "Срок заказа №" + order.ID + " истёк."
	default:
		return "Проверяю статус заказа №" + order.ID + "."
	}
}

func (c *Client) UpdateOrder(ctx context.Context, order domain.ImageOrder) error {
	if c == nil || order.Key.ChatID == 0 || order.CardID <= 0 {
		return ErrInvalidTelegramRequest
	}
	markup := inlineKeyboardMarkup{InlineKeyboard: [][]inlineKeyboardButton{}}
	if order.State == domain.DeliveryUnknown {
		retry, err := imageCallbackData(order, 'r')
		if err != nil {
			return err
		}
		markup.InlineKeyboard = [][]inlineKeyboardButton{{{Text: "Отправить ещё раз", CallbackData: retry}}}
	}
	request := editMessageRequest{
		ChatID: order.Key.ChatID, MessageID: order.CardID, Text: statusText(order, order.Key.ChatID > 0), ReplyMarkup: markup,
	}
	return c.call(ctx, "editMessageText", request, &sentMessage{})
}

func (c *Client) SendImage(ctx context.Context, order domain.ImageOrder) (int64, error) {
	// The generator decoded the JPEG and storage checked its digest on read.
	if c == nil || order.Key.ChatID == 0 || order.SourceID <= 0 || order.ID == "" ||
		len(order.JPEG) == 0 || len(order.JPEG) > domain.MaxJPEGBytes {
		return 0, app.ErrImageDeliveryRejected
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	fields := map[string]string{
		"chat_id": strconv.FormatInt(order.Key.ChatID, 10),
		"caption": "Заказ №" + order.ID,
		"reply_parameters": mustJSON(replyParameters{
			MessageID: order.SourceID, AllowSendingWithoutReply: true,
		}),
	}
	if order.Key.ThreadID > 0 {
		fields["message_thread_id"] = strconv.FormatInt(order.Key.ThreadID, 10)
	}
	for name, value := range fields {
		if err := writer.WriteField(name, value); err != nil {
			return 0, ErrInvalidTelegramRequest
		}
	}
	part, err := writer.CreateFormFile("document", "image.jpg")
	if err != nil {
		return 0, ErrInvalidTelegramRequest
	}
	if _, err := part.Write(order.JPEG); err != nil {
		return 0, ErrInvalidTelegramRequest
	}
	if err := writer.Close(); err != nil {
		return 0, ErrInvalidTelegramRequest
	}
	var result sentMessage
	if err := c.callWithReader(ctx, "sendDocument", &body, writer.FormDataContentType(), &result, app.TelegramImageTimeout); err != nil {
		var status apiStatusError
		if errors.As(err, &status) && status.statusCode == http.StatusTooManyRequests {
			return 0, errors.Join(app.ErrImageDeliveryTemporary, status)
		}
		if errors.Is(err, ErrTelegramAPI) && errors.As(err, &status) {
			if status.statusCode >= http.StatusBadRequest && status.statusCode < http.StatusInternalServerError {
				return 0, app.ErrImageDeliveryRejected
			}
		}
		return 0, err
	}
	if result.MessageID <= 0 {
		return 0, ErrTelegramResponse
	}
	return result.MessageID, nil
}

func (c *Client) answerCallback(ctx context.Context, id, text string, alert ...bool) error {
	if strings.TrimSpace(id) == "" || len(id) > 256 || !utf8.ValidString(id) {
		return ErrInvalidTelegramRequest
	}
	var result bool
	request := answerCallbackRequest{CallbackQueryID: id, Text: text}
	if len(alert) != 0 {
		request.ShowAlert = alert[0]
	}
	return c.call(ctx, "answerCallbackQuery", request, &result)
}

func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// Keep this compile-time assertion close to the Telegram boundary.
var _ app.ImageMessenger = (*Client)(nil)
