package telegram

import (
	"strings"
	"testing"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

func TestClassifyPreservesAuthorFromTelegramUpdate(t *testing.T) {
	update, ok, err := ParseUpdate(strings.NewReader(`{"update_id":75,"message":{"message_id":9,"chat":{"id":-11,"type":"supergroup"},"from":{"id":9876543210123,"is_bot":false,"first_name":"Анна","last_name":"Иванова","username":"anna_name"},"caption":"@yanineko привет","photo":[{"file_id":"photo"}]}}`))
	if err != nil || !ok {
		t.Fatalf("ParseUpdate = %t, %v", ok, err)
	}
	incoming, accepted, _ := ClassifyWithReason(update, 99, "yanineko")
	if !accepted || incoming.Author == nil || incoming.Author.ID != 9876543210123 || incoming.Author.Username != "anna_name" || incoming.Author.Name != "Анна Иванова" {
		t.Fatalf("author = %#v, accepted %t", incoming.Author, accepted)
	}
	update.Message.SenderChat = &Chat{ID: -11}
	if _, accepted, _ := ClassifyWithReason(update, 99, "yanineko"); accepted {
		t.Fatal("sender_chat was accepted as a user")
	}
}

func TestParseUpdateRecognizesImageCallbackAndRejectsInlineForOrders(t *testing.T) {
	t.Parallel()

	body := `{"update_id":75,"callback_query":{"id":"query-1","from":{"id":55,"is_bot":false},"message":{"message_id":88,"date":1700000000,"chat":{"id":-11,"type":"supergroup"},"message_thread_id":9,"from":{"id":123456789,"is_bot":true}},"data":"ynimg:abc:3:p"}}`
	update, ok, err := ParseUpdate(strings.NewReader(body))
	if err != nil || !ok || update.CallbackQuery == nil || update.CallbackQuery.Message.ThreadID != 9 || !IsImageUpdate(update) {
		t.Fatalf("ParseUpdate() = (%#v, %t, %v)", update, ok, err)
	}
	inline := `{"update_id":76,"callback_query":{"id":"query-2","from":{"id":55,"is_bot":false},"inline_message_id":"inline-1","data":"ynimg:abc:3:p"}}`
	update, ok, err = ParseUpdate(strings.NewReader(inline))
	if err != nil || ok || update.CallbackQuery == nil || IsImageUpdate(update) {
		t.Fatalf("inline callback = (%#v, %t, %v)", update, ok, err)
	}
}

func TestImageUpdatePredicatesOnlyMatchExactCommands(t *testing.T) {
	t.Parallel()

	for _, update := range []Update{
		{Message: &Message{Text: "/about", Entities: []Entity{{Type: "bot_command", Length: 6}}}},
		{Message: &Message{Text: "нарисуй кота"}},
	} {
		if IsImageUpdate(update) || IsImageOffer(update) {
			t.Errorf("image predicate matched unrelated or malformed update %#v", update)
		}
	}
	draw := Update{Message: &Message{Text: "/draw кот", Entities: []Entity{{Type: "bot_command", Offset: 0, Length: 5}}}}
	status := Update{Message: &Message{Text: "/draw_status 123", Entities: []Entity{{Type: "bot_command", Offset: 0, Length: 12}}}}
	if !IsImageUpdate(draw) || !IsImageOffer(draw) || !IsImageUpdate(status) || IsImageOffer(status) {
		t.Fatal("draw/status predicates did not distinguish new order from status")
	}
}

func TestClassifyAcceptsPrivateMediaAndGroupCaptionMention(t *testing.T) {
	private := Update{ID: 1, Message: &Message{
		ID: 2, Chat: Chat{ID: 3, Type: "private"}, From: &User{ID: 4},
		Photo: []PhotoSize{{FileID: "photo-id", Width: 100, Height: 100}},
	}}
	incoming, accepted, reason := ClassifyWithReason(private, 99, "yanineko")
	if !accepted || reason != "private_message" || incoming.Kind != domain.MessageText || incoming.Text == "" {
		t.Fatalf("private media classification = (%#v, %t, %q)", incoming, accepted, reason)
	}

	group := Update{ID: 5, Message: &Message{
		ID: 6, Chat: Chat{ID: -10, Type: "supergroup"}, From: &User{ID: 4},
		Caption: "@yanineko что на этой картинке?", Photo: []PhotoSize{{FileID: "photo-id"}},
	}}
	if !NeedsBotUsername(group) {
		t.Fatal("caption mention must trigger bot username lookup")
	}
	incoming, accepted, reason = ClassifyWithReason(group, 99, "yanineko")
	if !accepted || reason != "group_mention" || incoming.Text != group.Message.Caption {
		t.Fatalf("group caption media classification = (%#v, %t, %q)", incoming, accepted, reason)
	}
}

func TestClassifyAcceptsImageDocumentWhenMIMETypeIsMissing(t *testing.T) {
	update := Update{ID: 7, Message: &Message{
		ID: 8, Chat: Chat{ID: 9, Type: "private"}, From: &User{ID: 10},
		Document: &MediaFile{FileID: "image-file", FileName: "photo.PNG"},
	}}
	incoming, accepted, reason := ClassifyWithReason(update, 99, "yanineko")
	if !accepted || reason != "private_message" || incoming.Text == "" {
		t.Fatalf("image document classification = (%#v, %t, %q), want accepted private media", incoming, accepted, reason)
	}
	refs := mediaReferences(update.Message)
	if len(refs) != 1 || refs[0].fileID != "image-file" || refs[0].kind != "image" {
		t.Fatalf("image document media references = %#v, want image file", refs)
	}
}

func TestClassifyIgnoresDocumentWithoutImageHints(t *testing.T) {
	update := Update{ID: 11, Message: &Message{
		ID: 12, Chat: Chat{ID: 13, Type: "private"}, From: &User{ID: 14},
		Document: &MediaFile{FileID: "untyped-file"},
	}}
	_, accepted, reason := ClassifyWithReason(update, 99, "yanineko")
	if accepted || reason != "empty_text" {
		t.Fatalf("untyped document classification = (%t, %q), want ignored empty_text", accepted, reason)
	}
}

func TestClassifyAcceptsReplyToBotAboutRepliedMedia(t *testing.T) {
	update := Update{ID: 10, Message: &Message{
		ID: 11, Chat: Chat{ID: -20, Type: "group"}, From: &User{ID: 12}, Text: "Что здесь происходит?",
		ReplyToMessage: &Message{
			ID: 9, Chat: Chat{ID: -20, Type: "group"}, From: &User{ID: 99, IsBot: true},
			Animation: &MediaFile{FileID: "reply-gif", MIMEType: "video/mp4"},
		},
	}}
	incoming, accepted, reason := ClassifyWithReason(update, 99, "yanineko")
	if !accepted || reason != "group_reply" || incoming.Text != update.Message.Text {
		t.Fatalf("group reply classification = (%#v, %t, %q)", incoming, accepted, reason)
	}
	refs := mediaReferences(update.Message.ReplyToMessage)
	if len(refs) != 1 || refs[0].fileID != "reply-gif" || refs[0].kind != "animation" {
		t.Fatalf("reply media references = %#v, want replied animation", refs)
	}
}

func TestClassifyIgnoresUnaddressedGroupSticker(t *testing.T) {
	update := Update{ID: 20, Message: &Message{
		ID: 21, Chat: Chat{ID: -30, Type: "group"}, From: &User{ID: 22},
		Sticker: &Sticker{FileID: "sticker-id"},
	}}
	_, accepted, reason := ClassifyWithReason(update, 99, "yanineko")
	if accepted || reason != "group_not_addressed" {
		t.Fatalf("unaddressed group sticker classification = (%t, %q), want ignored", accepted, reason)
	}
	if !strings.Contains(update.Message.Sticker.FileID, "sticker") {
		t.Fatal("test sticker setup is invalid")
	}
}

func TestReplyThreadOnlyScopesActualTopics(t *testing.T) {
	msg := &Message{ID: 20, ThreadID: 6, Chat: Chat{ID: -11, Type: "supergroup"}, From: &User{ID: 12}, Text: "нарисуй себя", ReplyToMessage: &Message{From: &User{ID: 99, IsBot: true}}}
	update := Update{ID: 24, Message: msg}
	in, ok := Classify(update, 99, "bot")
	if !ok || in.Key.ThreadID != 0 || !in.AllowProposals {
		t.Fatalf("ordinary reply: %+v", in)
	}
	msg.IsTopicMessage = true
	in, ok = Classify(update, 99, "bot")
	if !ok || in.Key.ThreadID != 6 {
		t.Fatalf("topic reply: %+v", in)
	}
	msg.Photo = []PhotoSize{{FileID: "photo"}}
	if in, ok = Classify(update, 99, "bot"); !ok || in.AllowProposals {
		t.Fatal("attachment enables a paid action")
	}
}
