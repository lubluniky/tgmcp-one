package writetools

import (
	"context"
	"fmt"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// callbackTimeoutCode is the code of the "Timeout" error of
// messages.getBotCallbackAnswer ("Timeout while fetching data"): no answer
// came in time, so the press may have reached the bot.
const callbackTimeoutCode = -503

func registerButtonTools(r *toolkit.Registry) {
	toolkit.Register(r, toolkit.Spec{
		Name:  "click_button",
		Title: "Press inline button",
		Description: "Press a button of the inline keyboard attached to a message (usually a message of a bot) and return the bot's answer. " +
			"Choose the button by its text (button_text) or by its position (button_index, counting from 0, left to right, top to bottom). " +
			"A callback button is pressed for real: the bot receives it and may answer with a notification text, edit the message or send a new one — " +
			"read the chat afterwards to see that. A URL button is not opened: its link is returned instead. " +
			"Pressing a button is an action of the user (it can confirm an order, a payment step, a vote): press only what the user asked for, " +
			"and never repeat a call that succeeded. Buttons that ask for the account password are refused.",
		Class: core.ClassWrite,
	}, clickButton)
}

type clickButtonIn struct {
	toolkit.AccountArg
	Chat        string `json:"chat" jsonschema:"Chat of the message: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	MessageID   int    `json:"message_id" jsonschema:"ID of the message that has the inline keyboard."`
	ButtonText  string `json:"button_text,omitempty" jsonschema:"Text of the button to press, as shown on it (case-insensitive). Pass exactly one of button_text or button_index."`
	ButtonIndex *int   `json:"button_index,omitempty" jsonschema:"Position of the button, counting from 0 through all rows, left to right and top to bottom."`
}

type clickButtonResult struct {
	// Button is the text of the pressed button.
	Button string `json:"button"`
	// Kind is "callback", "game" or "url".
	Kind string `json:"kind"`
	// Status says what happened.
	Status string `json:"status"`
	// Message is the notification text the bot answered with, if any.
	Message string `json:"message,omitempty"`
	// Alert is true if the bot asked to show Message as a modal alert.
	Alert bool `json:"alert,omitempty"`
	// URL is the link of a URL button, or a link the bot asked to open. It
	// was not opened.
	URL string `json:"url,omitempty"`
}

func clickButton(ctx context.Context, c *toolkit.Call, in clickButtonIn) (clickButtonResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return clickButtonResult{}, err
	}
	if err := validateMessageID("message_id", in.MessageID); err != nil {
		return clickButtonResult{}, err
	}
	if (in.ButtonText == "") == (in.ButtonIndex == nil) {
		return clickButtonResult{}, toolkit.UserError("pass exactly one of button_text or button_index.")
	}
	msg, err := fetchMessage(ctx, acc, peer, in.MessageID)
	if err != nil {
		return clickButtonResult{}, err
	}
	buttons, err := inlineButtons(msg)
	if err != nil {
		return clickButtonResult{}, err
	}
	button, err := chooseButton(buttons, in.ButtonText, in.ButtonIndex)
	if err != nil {
		return clickButtonResult{}, err
	}

	out := clickButtonResult{Button: button.Text}
	req := &tg.MessagesGetBotCallbackAnswerRequest{Peer: peer.InputPeer(), MsgID: in.MessageID}
	switch kind := button.Type.(type) {
	case *tg.InlineButtonTypeURL:
		out.Kind, out.URL = "url", kind.URL
		out.Status = "this is a link button: the link was not opened, it is returned in url"
		return out, nil
	case *tg.InlineButtonTypeCallback:
		if kind.RequiresPassword {
			return clickButtonResult{}, toolkit.UserError("button %q asks for the two-step verification password of the account: "+
				"tgmcp never sends it. The user has to press this button in a Telegram app.", button.Text)
		}
		out.Kind = "callback"
		req.Data = kind.Data
	case *tg.InlineButtonTypeGame:
		out.Kind = "game"
		req.Game = true
	default:
		return clickButtonResult{}, toolkit.UserError("button %q is of a kind that cannot be pressed through tgmcp (%s): "+
			"the user has to press it in a Telegram app.", button.Text, buttonKind(button.Type))
	}

	// One request, never repeated: the bot acts on every press.
	answer, err := acc.API().MessagesGetBotCallbackAnswer(ctx, req)
	if tgerr.Is(err, "BOT_RESPONSE_TIMEOUT") {
		out.Status = "pressed; the bot did not answer in time, but it received the press and may still edit the message or send a new one: read the chat, do not press again"
		return out, nil
	}
	if rpc, ok := tgerr.As(err); ok && rpc.Code == callbackTimeoutCode {
		out.Status = "the press was sent, but Telegram got no answer in time: the bot may have received it and may still edit the message or send a new one: read the chat, do not press again"
		return out, nil
	}
	if err != nil {
		return clickButtonResult{}, unconfirmed(err)
	}
	out.Message, out.Alert, out.URL = answer.Message, answer.Alert, answer.URL
	out.Status = "pressed"
	if out.Message == "" && out.URL == "" {
		out.Status = "pressed; the bot gave no direct answer — it may have edited the message or sent a new one: read the chat"
	}
	return out, nil
}

// inlineButtons returns the buttons of the inline keyboard of a message, row
// by row.
func inlineButtons(msg *tg.Message) ([]tg.KeyboardInlineButton, error) {
	switch markup := msg.ReplyMarkup.(type) {
	case *tg.ReplyInlineMarkup:
		var buttons []tg.KeyboardInlineButton
		for _, row := range markup.Rows {
			buttons = append(buttons, row.Buttons...)
		}
		if len(buttons) > 0 {
			return buttons, nil
		}
	case *tg.ReplyKeyboardMarkup:
		return nil, toolkit.UserError("message %d has a reply keyboard, not inline buttons: "+
			"to press one of its buttons, send the text of the button with send_message.", msg.ID)
	}
	return nil, toolkit.UserError("message %d has no inline buttons.", msg.ID)
}

// chooseButton finds the button asked for by text or by index.
func chooseButton(buttons []tg.KeyboardInlineButton, text string, index *int) (tg.KeyboardInlineButton, error) {
	if index != nil {
		if *index < 0 || *index >= len(buttons) {
			return tg.KeyboardInlineButton{}, toolkit.UserError("button_index %d is out of range: the message has %s.", *index, describeButtons(buttons))
		}
		return buttons[*index], nil
	}
	var found []tg.KeyboardInlineButton
	for _, b := range buttons {
		if strings.EqualFold(strings.TrimSpace(b.Text), strings.TrimSpace(text)) {
			found = append(found, b)
		}
	}
	switch len(found) {
	case 0:
		return tg.KeyboardInlineButton{}, toolkit.UserError("no button with the text %q: the message has %s.", text, describeButtons(buttons))
	case 1:
		return found[0], nil
	}
	return tg.KeyboardInlineButton{}, toolkit.UserError("%d buttons have the text %q: choose one with button_index. The message has %s.",
		len(found), text, describeButtons(buttons))
}

// describeButtons lists the buttons of a keyboard for an error message.
func describeButtons(buttons []tg.KeyboardInlineButton) string {
	parts := make([]string, len(buttons))
	for i, b := range buttons {
		parts[i] = fmt.Sprintf("%d: %q", i, b.Text)
	}
	return fmt.Sprintf("%d button(s) — %s", len(buttons), strings.Join(parts, ", "))
}

// buttonKind names the kind of a button that cannot be pressed.
func buttonKind(t tg.InlineButtonTypeClass) string {
	switch t.(type) {
	case *tg.InlineButtonTypeSwitchInline:
		return "switch to inline mode"
	case *tg.InlineButtonTypeBuy:
		return "payment"
	case *tg.InlineButtonTypeURLAuth:
		return "log in to a website"
	case *tg.InlineButtonTypeWebView:
		return "open a mini app"
	case *tg.InlineButtonTypeUserProfile:
		return "open a user profile"
	case *tg.InlineButtonTypeCopy:
		return "copy text"
	case *tg.InlineButtonTypeDisabled:
		return "disabled"
	}
	return "unsupported"
}
