package writetools

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/stretchr/testify/assert"
)

// keyboardMessage is a bot message with two rows of inline buttons.
func keyboardMessage(id int, peer tg.PeerClass, url string) *tg.Message {
	return &tg.Message{
		ID: id, PeerID: peer, Message: "choose", Date: 1700000000,
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{
			{Buttons: []tg.KeyboardInlineButton{
				{Text: "Yes", Type: &tg.InlineButtonTypeCallback{Data: []byte("yes")}},
				{Text: "No", Type: &tg.InlineButtonTypeCallback{Data: []byte("no")}},
			}},
			{Buttons: []tg.KeyboardInlineButton{
				{Text: "Open site", Type: &tg.InlineButtonTypeURL{URL: url}},
				{Text: "Confirm", Type: &tg.InlineButtonTypeCallback{Data: []byte("pw"), RequiresPassword: true}},
				{Text: "Pay", Type: &tg.InlineButtonTypeBuy{}},
			}},
		}},
	}
}

func TestClickButton(t *testing.T) {
	botMessage := keyboardMessage(40, &tg.PeerUser{UserID: botID}, "https://example.com/")

	t.Run("callback by text", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(botMessage), func(req *tg.MessagesGetMessagesRequest) {
			assert.Equal(t, []tg.InputMessageClass{&tg.InputMessageID{ID: 40}}, req.ID)
		})
		expect(e, &tg.MessagesBotCallbackAnswer{Message: "Saved!", Alert: true}, func(req *tg.MessagesGetBotCallbackAnswerRequest) {
			assert.Equal(t, botPeer, req.Peer)
			assert.Equal(t, 40, req.MsgID)
			assert.Equal(t, []byte("no"), req.Data)
			assert.False(t, req.Game)
		})
		out := e.call("click_button", args{"chat": botRef, "message_id": 40, "button_text": " no "})
		assert.Equal(t, "No", out["button"])
		assert.Equal(t, "callback", out["kind"])
		assert.Equal(t, "Saved!", out["message"])
		assert.Equal(t, true, out["alert"])
	})

	t.Run("callback by index in a channel", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesChannelMessages{Messages: []tg.MessageClass{keyboardMessage(40, &tg.PeerChannel{ChannelID: superID}, "https://example.com/")}},
			func(req *tg.ChannelsGetMessagesRequest) {
				assert.Equal(t, superChannel, req.Channel)
			})
		expect(e, &tg.MessagesBotCallbackAnswer{}, func(req *tg.MessagesGetBotCallbackAnswerRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.Equal(t, []byte("yes"), req.Data)
		})
		out := e.call("click_button", args{"chat": superRef, "message_id": 40, "button_index": 0})
		assert.Equal(t, "Yes", out["button"])
		assert.Contains(t, out["status"], "no direct answer")
	})

	t.Run("bot timeout is a result, and the press is not repeated", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(botMessage), func(*tg.MessagesGetMessagesRequest) {})
		expectErr(e, "BOT_RESPONSE_TIMEOUT", func(*tg.MessagesGetBotCallbackAnswerRequest) {})
		out := e.call("click_button", args{"chat": botRef, "message_id": 40, "button_index": 1})
		assert.Contains(t, out["status"], "do not press again")
	})

	// messages.getBotCallbackAnswer reports a silent bot also as "Timeout"
	// with the code -503: an error result would invite a second press.
	t.Run("the other timeout of a bot is a result too", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(botMessage), func(*tg.MessagesGetMessagesRequest) {})
		e.Mock.ExpectFunc(typed(e, func(*tg.MessagesGetBotCallbackAnswerRequest) {})).
			ThenRPCErr(&tgerr.Error{Code: -503, Message: "Timeout", Type: "Timeout"})
		out := e.call("click_button", args{"chat": botRef, "message_id": 40, "button_index": 1})
		assert.Contains(t, out["status"], "do not press again")
	})

	t.Run("url button is returned, not opened", func(t *testing.T) {
		var hits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
		defer srv.Close()
		e := newEnv(t)
		expect(e, messagesOf(keyboardMessage(40, &tg.PeerUser{UserID: botID}, srv.URL)), func(*tg.MessagesGetMessagesRequest) {})
		out := e.call("click_button", args{"chat": botRef, "message_id": 40, "button_text": "Open site"})
		assert.Equal(t, "url", out["kind"])
		assert.Equal(t, srv.URL, out["url"])
		assert.Zero(t, hits.Load())
	})

	t.Run("password button is refused", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(botMessage), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("click_button", args{"chat": botRef, "message_id": 40, "button_text": "Confirm"}, "password")
	})

	t.Run("unsupported button", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(botMessage), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("click_button", args{"chat": botRef, "message_id": 40, "button_text": "Pay"}, "payment")
	})

	t.Run("unknown button lists the keyboard", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(botMessage), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("click_button", args{"chat": botRef, "message_id": 40, "button_text": "Maybe"}, `0: "Yes"`, `1: "No"`)

		expect(e, messagesOf(botMessage), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("click_button", args{"chat": botRef, "message_id": 40, "button_index": 5}, "out of range")
	})

	t.Run("message of another chat is not used", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(keyboardMessage(40, &tg.PeerUser{UserID: userID}, "https://example.com/")), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("click_button", args{"chat": botRef, "message_id": 40, "button_index": 0}, "not found in this chat")
	})

	t.Run("service message", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(&tg.MessageService{ID: 42, PeerID: &tg.PeerUser{UserID: botID}, Action: &tg.MessageActionHistoryClear{}}),
			func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("click_button", args{"chat": botRef, "message_id": 42, "button_index": 0}, "service message")
	})

	t.Run("message without buttons", func(t *testing.T) {
		e := newEnv(t)
		expect(e, messagesOf(&tg.Message{ID: 41, PeerID: &tg.PeerUser{UserID: botID}, Message: "plain"}), func(*tg.MessagesGetMessagesRequest) {})
		e.callErr("click_button", args{"chat": botRef, "message_id": 41, "button_index": 0}, "no inline buttons")
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("click_button", args{"chat": botRef, "message_id": 40}, "exactly one of button_text")
		e.callErr("click_button", args{"chat": botRef, "message_id": 40, "button_text": "Yes", "button_index": 0}, "exactly one of button_text")
	})
}
