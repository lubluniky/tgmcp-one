package tgcore

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/gotd/td/constant"
)

// refKind is the kind of a chat reference.
type refKind int

const (
	refSelf refKind = iota + 1
	refID
	refPhone
	refUsername
)

// peerRef is a parsed chat reference, see core.Account.ResolvePeer.
type peerRef struct {
	kind refKind
	// id is set for refID.
	id constant.TDLibPeerID
	// phone holds digits only, for refPhone.
	phone string
	// username is lower-case without "@", for refUsername.
	username string
}

const refFormats = `Pass a numeric chat ID from list_chats or search_chats, an @username, a t.me link, ` +
	`a phone number of a contact starting with "+", or "me" for Saved Messages.`

// telegramHosts are the hosts of public Telegram links.
var telegramHosts = map[string]bool{"t.me": true, "telegram.me": true, "telegram.dog": true}

// reservedLinkPaths are first path segments of t.me links that are not chats.
var reservedLinkPaths = map[string]bool{
	"addemoji": true, "addlist": true, "addstickers": true, "addtheme": true, "bg": true,
	"boost": true, "confirmphone": true, "contact": true, "giftcode": true, "invoice": true,
	"iv": true, "login": true, "m": true, "proxy": true, "setlanguage": true, "share": true,
	"socks": true,
	// The rest of the list in https://core.telegram.org/api/links; "a", "k"
	// and "z" are the web clients.
	"addstyle": true, "auction": true, "auth": true, "call": true, "nft": true, "web": true,
	"a": true, "k": true, "z": true,
}

// linkPhone returns the digits of the phone number of a phone number link
// (t.me/+<phone_number>, tg://resolve?phone=<phone_number>). An invite link
// has the same form, t.me/+<hash>, but its hash is never a plain number.
func linkPhone(s string) (string, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "+")
	if len(s) < 5 || len(s) > 15 || strings.Trim(s, "0123456789") != "" {
		return "", false
	}
	return s, true
}

// parsePeerRef parses a chat reference given by a human or an LLM. Errors are
// written for the LLM: they say how to fix the reference.
//
// They do not repeat the reference, which the caller knows. The text of a
// failed tool call is kept in the audit log, and a reference can be an invite
// link, which is a credential for the chat, or a phone number, which is
// personal data; a link or a string that could not be parsed can carry either.
// Only a reference that is a plain number is named: it is a chat ID.
func parsePeerRef(ref string) (peerRef, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return peerRef{}, errors.New("The chat reference is empty. " + refFormats)
	}
	switch strings.ToLower(ref) {
	case "me", "self":
		return peerRef{kind: refSelf}, nil
	}
	if strings.HasPrefix(ref, "+") {
		phone := normalizePhone(ref)
		if len(phone) < 5 || len(phone) > 15 || strings.Trim(ref, "+0123456789 ()-.") != "" {
			return peerRef{}, errors.New(`What was passed starts with "+" but is not a valid phone number. ` + refFormats)
		}
		return peerRef{kind: refPhone, phone: phone}, nil
	}
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		return idRef(id, strconv.Quote(ref))
	}
	if isNumeric(ref) {
		return peerRef{}, fmt.Errorf("%q is not a valid chat ID: the number is too large. %s", ref, refFormats)
	}
	if looksLikeLink(ref) {
		return parseLinkRef(ref)
	}
	return usernameRef(ref)
}

func isNumeric(s string) bool {
	s = strings.TrimPrefix(s, "-")
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// idRef checks a chat ID. what names the ID in the error: the number itself
// in quotes, or where it was found.
func idRef(id int64, what string) (peerRef, error) {
	peerID := constant.TDLibPeerID(id)
	if id == 0 || !(peerID.IsUser() || peerID.IsChat() || peerID.IsChannel()) {
		return peerRef{}, fmt.Errorf(
			"%s is not a valid chat ID. IDs are positive for users, negative for groups and start with -100 "+
				"for channels and supergroups. Call list_chats or search_chats to get the ID of the chat.", what)
	}
	return peerRef{kind: refID, id: peerID}, nil
}

func usernameRef(name string) (peerRef, error) {
	name = strings.ToLower(strings.TrimPrefix(name, "@"))
	if !validUsername(name) {
		return peerRef{}, errors.New("What was passed is not a valid chat reference. " + refFormats)
	}
	return peerRef{kind: refUsername, username: name}, nil
}

// validUsername mirrors the rules gotd applies before resolving a username:
// latin letters, digits and single underscores, starting with a letter.
func validUsername(name string) bool {
	if name == "" || len(name) > 32 || name[0] < 'a' || name[0] > 'z' || name[len(name)-1] == '_' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '_' && name[i-1] != '_':
		default:
			return false
		}
	}
	return true
}

func looksLikeLink(ref string) bool {
	lower := strings.ToLower(ref)
	if strings.Contains(lower, "://") || strings.HasPrefix(lower, "tg:") {
		return true
	}
	host, _, found := strings.Cut(lower, "/")
	if !found {
		return false
	}
	host = strings.TrimPrefix(host, "www.")
	return telegramHosts[host] || strings.HasSuffix(host, ".t.me")
}

func parseLinkRef(ref string) (peerRef, error) {
	notChat := errors.New("The link does not point to a chat. " + refFormats)

	raw := ref
	lower := strings.ToLower(ref)
	switch {
	case strings.HasPrefix(lower, "tg:"):
		// tg:resolve?domain=name and tg://resolve?domain=name
		rest := strings.TrimPrefix(raw[len("tg:"):], "//")
		action, query, _ := strings.Cut(rest, "?")
		values, err := url.ParseQuery(query)
		if err != nil || !strings.EqualFold(strings.TrimSuffix(action, "/"), "resolve") {
			return peerRef{}, notChat
		}
		if phone, ok := linkPhone(values.Get("phone")); ok && values.Get("domain") == "" {
			return peerRef{kind: refPhone, phone: phone}, nil
		}
		if values.Get("domain") == "" {
			return peerRef{}, notChat
		}
		return usernameRef(values.Get("domain"))
	case !strings.Contains(lower, "://"):
		raw = "https://" + raw
	}

	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return peerRef{}, notChat
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	segments := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	if sub, ok := strings.CutSuffix(host, ".t.me"); ok && sub != "" {
		// https://username.t.me
		return usernameRef(sub)
	}
	if !telegramHosts[host] || len(segments) == 0 {
		return peerRef{}, notChat
	}

	first := segments[0]
	if phone, ok := linkPhone(first); ok && strings.HasPrefix(first, "+") {
		return peerRef{kind: refPhone, phone: phone}, nil
	}
	switch {
	case strings.HasPrefix(first, "+"), strings.EqualFold(first, "joinchat"):
		return peerRef{}, errors.New("This is an invite link, which cannot be used as a chat reference. " +
			"Join the chat first, then use its numeric chat ID from list_chats.")
	case first == "c":
		// https://t.me/c/1234567890/42: a message in a private channel.
		if len(segments) < 2 {
			return peerRef{}, notChat
		}
		bare, err := strconv.ParseInt(segments[1], 10, 64)
		if err != nil || bare <= 0 {
			return peerRef{}, notChat
		}
		var id constant.TDLibPeerID
		id.Channel(bare)
		return idRef(int64(id), "The number after /c/ in the link")
	case first == "s":
		// https://t.me/s/username: the web preview of a channel.
		if len(segments) < 2 {
			return peerRef{}, notChat
		}
		return usernameRef(segments[1])
	case reservedLinkPaths[strings.ToLower(first)], strings.HasPrefix(first, "$"):
		return peerRef{}, notChat
	}
	return usernameRef(first)
}
