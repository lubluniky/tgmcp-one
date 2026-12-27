package writetools

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/gotd/td/telegram/deeplink"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// Limits of chat properties.
const (
	maxChatTitle       = 128
	maxChatDescription = 255
	// archiveFolderID is the ID of the Archive folder; 0 is the main list.
	archiveFolderID = 1
)

// Values of the "type" argument of create_group.
const (
	chatTypeGroup      = "group"
	chatTypeSupergroup = "supergroup"
	chatTypeChannel    = "channel"
)

func registerChatTools(r *toolkit.Registry) {
	toolkit.Register(r, toolkit.Spec{
		Name:  "join_chat",
		Title: "Join chat",
		Description: "Join a group or a channel: a public one by @username or t.me link, or a private one by its invite link " +
			"(https://t.me/+…, https://t.me/joinchat/…). Returns the joined chat with its ID, or says that a join request was sent " +
			"when the chat requires approval by its admins. Joining is visible to the members of the chat.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, joinChat)

	toolkit.Register(r, toolkit.Spec{
		Name:  "create_group",
		Title: "Create group or channel",
		Description: "Create a new chat owned by the account: a basic group (\"group\", needs at least one other member), " +
			"a supergroup (\"supergroup\": large group with admin tools, can be created empty) or a broadcast channel (\"channel\"). " +
			"Optionally adds members right away. People whose privacy settings forbid adding them are reported in not_added. " +
			"Every call creates a new chat: never repeat a call that succeeded. Returns the new chat with its ID.",
		Class: core.ClassWrite,
	}, createGroup)

	toolkit.Register(r, toolkit.Spec{
		Name:  "edit_chat",
		Title: "Edit chat title or description",
		Description: "Change the title and/or the description of a group or a channel. Needs the right to change chat info. " +
			"Pass only what should change; an empty description removes it. A title change is announced in the chat.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, editChat)

	toolkit.Register(r, toolkit.Spec{
		Name:  "mute_chat",
		Title: "Mute chat",
		Description: "Turn off notifications of a chat for this account, forever or until a given time. " +
			"Messages still arrive; only the notifications on the user's devices are silenced. Use unmute_chat to undo.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, muteChat)

	toolkit.Register(r, toolkit.Spec{
		Name:        "unmute_chat",
		Title:       "Unmute chat",
		Description: "Turn notifications of a chat back on for this account (undo mute_chat).",
		Class:       core.ClassWrite,
		Idempotent:  true,
	}, unmuteChat)

	toolkit.Register(r, toolkit.Spec{
		Name:  "archive_chat",
		Title: "Archive chat",
		Description: "Move a chat to the Archive folder of the account. Nothing is deleted and nobody else sees it; " +
			"an archived chat that is not muted returns to the main list when a new message arrives. Use unarchive_chat to undo.",
		Class:      core.ClassWrite,
		Idempotent: true,
	}, archiveChat)

	toolkit.Register(r, toolkit.Spec{
		Name:        "unarchive_chat",
		Title:       "Unarchive chat",
		Description: "Move a chat from the Archive folder back to the main chat list of the account (undo archive_chat).",
		Class:       core.ClassWrite,
		Idempotent:  true,
	}, unarchiveChat)

	toolkit.Register(r, toolkit.Spec{
		Name:  "leave_chat",
		Title: "Leave chat",
		Description: "Leave a group or a channel: the account stops being a member and the chat disappears from its chat list. " +
			"HARD TO UNDO: returning to a private chat needs a new invitation, and admin rights are lost. " +
			"The members of a group see that the account left. Not for private chats with people — use delete_chat or block_user there.",
		Class: core.ClassDestructive,
	}, leaveChat)

	toolkit.Register(r, toolkit.Spec{
		Name:  "delete_chat_history",
		Title: "Delete chat history",
		Description: "Delete ALL messages of a chat while keeping the chat itself in the chat list. IRREVERSIBLE: the messages cannot be restored. " +
			"for_everyone=false clears the history only for this account; for_everyone=true also deletes it for the other side " +
			"(private chats; supergroups and channels where the account is the owner). In a basic group the history can only be cleared for this account. " +
			"To delete particular messages use delete_messages instead.",
		Class: core.ClassDestructive,
	}, deleteChatHistory)

	toolkit.Register(r, toolkit.Spec{
		Name:  "delete_chat",
		Title: "Delete chat",
		Description: "Remove a chat from the account together with its history. IRREVERSIBLE. " +
			"Private chat: the conversation is deleted for this account, and with for_everyone=true also for the other person. " +
			"Group or channel with for_everyone=false: the account leaves it (and deletes its copy of a basic group's history). " +
			"Group or channel with for_everyone=true: the chat is DELETED FOR ALL MEMBERS — only the owner can do that, and nothing can restore it.",
		Class: core.ClassDestructive,
	}, deleteChat)
}

type joinChatIn struct {
	toolkit.AccountArg
	Chat string `json:"chat" jsonschema:"What to join: an @username or a https://t.me/name link of a public group or channel, or an invite link (https://t.me/+HASH or https://t.me/joinchat/HASH)."`
}

func joinChat(ctx context.Context, c *toolkit.Call, in joinChatIn) (chatResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return chatResult{}, err
	}
	ref := strings.TrimSpace(in.Chat)
	if ref == "" {
		return chatResult{}, toolkit.UserError("chat is required: an @username, a t.me link or an invite link.")
	}
	if hash, ok := inviteHash(ref); ok {
		// An invite link is a credential for the chat: keep it out of the
		// audit log.
		c.SetTarget("invite link")
		res, err := acc.API().MessagesImportChatInvite(ctx, hash)
		return joinResult(acc, nil, res, err)
	}
	peer, err := c.Peer(ctx, acc, ref)
	if err != nil {
		return chatResult{}, err
	}
	channel, ok := peer.(peers.Channel)
	if !ok {
		return chatResult{}, toolkit.UserError("%q is a %s: only public groups and channels can be joined by name. "+
			"A basic group is joined through its invite link.", ref, chatKind(peer))
	}
	res, err := acc.API().ChannelsJoinChannel(ctx, &tg.ChannelsJoinChannelRequest{Channel: channel.InputChannel()})
	return joinResult(acc, channel, res, err)
}

// inviteHash extracts the hash of an invite link.
func inviteHash(ref string) (string, bool) {
	if !deeplink.IsDeeplinkLike(ref) {
		return "", false
	}
	link, err := deeplink.Parse(ref)
	if err != nil || link.Type != deeplink.Join {
		return "", false
	}
	hash := link.Args.Get("invite")
	return hash, hash != ""
}

// joinResult turns the response of a join request into the result of
// join_chat. known is the chat that was joined, if it was resolved before.
func joinResult(acc core.Account, known peers.Peer, res tg.MessagesChatInviteJoinResultClass, err error) (chatResult, error) {
	switch {
	case tgerr.Is(err, "INVITE_REQUEST_SENT"):
		return chatResult{Chat: toolkit.RenderPeer(known), Status: "join request sent: the admins of the chat have to approve it"}, nil
	case tgerr.Is(err, "USER_ALREADY_PARTICIPANT"):
		return chatResult{Chat: toolkit.RenderPeer(known), Status: "the account is already a member of this chat"}, nil
	case tgerr.Is(err, "INVITE_HASH_EXPIRED", "INVITE_HASH_INVALID", "INVITE_HASH_EMPTY"):
		return chatResult{}, toolkit.UserError("the invite link is invalid, expired or revoked: ask for a new one.")
	case tgerr.Is(err, "CHANNELS_TOO_MUCH"):
		return chatResult{}, toolkit.UserError("the account is a member of too many groups and channels: leave some before joining new ones.")
	case err != nil:
		return chatResult{}, err
	}
	ok, isOK := res.(*tg.MessagesChatInviteJoinResultOk)
	if !isOK {
		return chatResult{}, toolkit.UserError("this chat asks to complete a form in a Telegram app before joining: the user has to join it manually.")
	}
	chat, _ := renderCreatedChat(acc, ok.Updates)
	if chat == nil {
		chat = toolkit.RenderPeer(known)
	}
	return chatResult{Chat: chat, Status: "joined"}, nil
}

type createGroupIn struct {
	toolkit.AccountArg
	Title       string   `json:"title" jsonschema:"Name of the new chat, at most 128 characters."`
	Type        string   `json:"type,omitempty" jsonschema:"Kind of chat: \"group\" (default, basic group), \"supergroup\" or \"channel\" (broadcast channel)."`
	Members     []string `json:"members,omitempty" jsonschema:"Users to add: user IDs, @usernames or phone numbers of contacts, at most 50. Required for a basic group (at least one), optional otherwise."`
	Description string   `json:"description,omitempty" jsonschema:"Description of a supergroup or a channel, at most 255 characters. Not available for a basic group at creation."`
}

type createGroupResult struct {
	// Chat is the new chat.
	Chat *toolkit.Chat `json:"chat,omitempty"`
	// Status says what happened.
	Status string `json:"status"`
	// NotAdded lists the user IDs that could not be added, usually because
	// of their privacy settings: send them an invite link instead.
	NotAdded []int64 `json:"not_added,omitempty"`
}

func createGroup(ctx context.Context, c *toolkit.Call, in createGroupIn) (createGroupResult, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return createGroupResult{}, err
	}
	title, err := chatTitle(in.Title)
	if err != nil {
		return createGroupResult{}, err
	}
	if n := textLength(in.Description); n > maxChatDescription {
		return createGroupResult{}, toolkit.UserError("description is %d characters long, the limit is %d.", n, maxChatDescription)
	}
	members, err := resolveUsers(ctx, acc, "members", in.Members)
	if err != nil {
		return createGroupResult{}, err
	}
	kind := cmp.Or(in.Type, chatTypeGroup)
	switch kind {
	case chatTypeGroup, chatTypeSupergroup, chatTypeChannel:
		// A new chat has no ID yet: the audit log records what was created.
		c.SetTarget("new " + kind)
	default:
		return createGroupResult{}, toolkit.UserError("type must be \"group\", \"supergroup\" or \"channel\", not %q.", in.Type)
	}

	if kind == chatTypeGroup {
		if len(members) == 0 {
			return createGroupResult{}, toolkit.UserError("a basic group needs at least one other member: pass members, or create a \"supergroup\", which can be empty.")
		}
		if in.Description != "" {
			return createGroupResult{}, toolkit.UserError("a basic group has no description at creation: create a \"supergroup\", or set it afterwards with edit_chat.")
		}
		res, err := acc.API().MessagesCreateChat(ctx, &tg.MessagesCreateChatRequest{Users: inputUsers(members), Title: title})
		if err != nil {
			return createGroupResult{}, unconfirmed(err)
		}
		out := createGroupResult{Status: "group created", NotAdded: missingInvitees(res.MissingInvitees)}
		out.Chat, _ = renderCreatedChat(acc, res.Updates)
		return out, nil
	}

	upd, err := acc.API().ChannelsCreateChannel(ctx, &tg.ChannelsCreateChannelRequest{
		Megagroup: kind == chatTypeSupergroup,
		Broadcast: kind == chatTypeChannel,
		Title:     title,
		About:     in.Description,
	})
	if err != nil {
		return createGroupResult{}, unconfirmed(err)
	}
	out := createGroupResult{Status: kind + " created"}
	chat, peer := renderCreatedChat(acc, upd)
	out.Chat = chat
	channel, ok := peer.(peers.Channel)
	if len(members) == 0 {
		return out, nil
	}
	if !ok {
		out.Status += ", but the members were not added: Telegram did not return the new chat. Find it with list_chats and use add_chat_members"
		return out, nil
	}
	// The chat exists now: a failure to add members is reported in
	// the result, not as an error, so that the call is not repeated.
	invited, err := acc.API().ChannelsInviteToChannel(ctx, &tg.ChannelsInviteToChannelRequest{
		Channel: channel.InputChannel(),
		Users:   inputUsers(members),
	})
	if err != nil {
		out.Status += fmt.Sprintf(", but adding the members failed (%v): use add_chat_members", toolkit.TranslateError(err))
		return out, nil
	}
	out.NotAdded = missingInvitees(invited.MissingInvitees)
	return out, nil
}

// chatTitle validates the title of a chat.
func chatTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", toolkit.UserError("title is required and must not be empty.")
	}
	if n := textLength(title); n > maxChatTitle {
		return "", toolkit.UserError("title is %d characters long, the limit is %d.", n, maxChatTitle)
	}
	return title, nil
}

func inputUsers(users []peers.User) []tg.InputUserClass {
	out := make([]tg.InputUserClass, len(users))
	for i, u := range users {
		out[i] = u.InputUser()
	}
	return out
}

// missingInvitees returns the IDs of the users Telegram refused to add.
func missingInvitees(missing []tg.MissingInvitee) []int64 {
	var ids []int64
	for _, m := range missing {
		ids = append(ids, m.UserID)
	}
	return ids
}

type editChatIn struct {
	toolkit.AccountArg
	Chat        string  `json:"chat" jsonschema:"Group or channel to edit: a chat ID from list_chats, an @username or a t.me link."`
	Title       string  `json:"title,omitempty" jsonschema:"New title, at most 128 characters. Omit to keep the current one."`
	Description *string `json:"description,omitempty" jsonschema:"New description, at most 255 characters; an empty string removes it. Omit to keep the current one."`
}

func editChat(ctx context.Context, c *toolkit.Call, in editChatIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	if _, isUser := peer.(peers.User); isUser {
		return chatResult{}, toolkit.UserError("a private chat has no title or description to edit: edit_chat works on groups and channels.")
	}
	if in.Title == "" && in.Description == nil {
		return chatResult{}, toolkit.UserError("nothing to change: pass title and/or description.")
	}
	var title string
	if in.Title != "" {
		if title, err = chatTitle(in.Title); err != nil {
			return chatResult{}, err
		}
	}
	if in.Description != nil {
		if n := textLength(*in.Description); n > maxChatDescription {
			return chatResult{}, toolkit.UserError("description is %d characters long, the limit is %d.", n, maxChatDescription)
		}
	}

	var changed []string
	if title != "" {
		switch v := peer.(type) {
		case peers.Channel:
			_, err = acc.API().ChannelsEditTitle(ctx, &tg.ChannelsEditTitleRequest{Channel: v.InputChannel(), Title: title})
		default:
			_, err = acc.API().MessagesEditChatTitle(ctx, &tg.MessagesEditChatTitleRequest{ChatID: peer.ID(), Title: title})
		}
		// Setting the value the chat already has is not a failure.
		if err != nil && !tgerr.Is(err, "CHAT_NOT_MODIFIED") {
			return chatResult{}, err
		}
		changed = append(changed, "title")
	}
	if in.Description != nil {
		_, err = acc.API().MessagesEditChatAbout(ctx, &tg.MessagesEditChatAboutRequest{Peer: peer.InputPeer(), About: *in.Description})
		if err != nil && !tgerr.Is(err, "CHAT_ABOUT_NOT_MODIFIED") {
			if len(changed) > 0 {
				return chatResult{}, fmt.Errorf("the title was changed, but the description was not: %w", toolkit.TranslateError(err))
			}
			return chatResult{}, err
		}
		changed = append(changed, "description")
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: strings.Join(changed, " and ") + " updated"}, nil
}

type muteChatIn struct {
	toolkit.AccountArg
	Chat  string `json:"chat" jsonschema:"Chat to mute: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	Until string `json:"until,omitempty" jsonschema:"Mute until this time, in RFC 3339 format, e.g. 2030-01-31T18:00:00Z (a time without a zone is UTC). Omit to mute forever."`
}

func muteChat(ctx context.Context, c *toolkit.Call, in muteChatIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	// Telegram treats a date far in the future as "forever".
	until, status := math.MaxInt32, "muted forever"
	if in.Until != "" {
		t, err := toolkit.ParseTime("until", in.Until)
		if err != nil {
			return chatResult{}, err
		}
		if !t.After(now()) {
			return chatResult{}, toolkit.UserError("until is in the past: pass a future time, or omit it to mute forever.")
		}
		if t.Unix() < math.MaxInt32 {
			until, status = int(t.Unix()), "muted until "+toolkit.FormatTime(int(t.Unix()))
		}
	}
	if err := setMuteUntil(ctx, acc, peer, until); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: status}, nil
}

type chatIn struct {
	toolkit.AccountArg
	Chat string `json:"chat" jsonschema:"The chat: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
}

func unmuteChat(ctx context.Context, c *toolkit.Call, in chatIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	if err := setMuteUntil(ctx, acc, peer, 0); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: "unmuted"}, nil
}

// setMuteUntil sets the time until which a chat is muted; 0 unmutes it.
func setMuteUntil(ctx context.Context, acc core.Account, peer peers.Peer, until int) error {
	var settings tg.InputPeerNotifySettings
	// The setter marks the field as present even when it is 0: an absent
	// field would leave the setting unchanged.
	settings.SetMuteUntil(until)
	_, err := acc.API().AccountUpdateNotifySettings(ctx, &tg.AccountUpdateNotifySettingsRequest{
		Peer:     &tg.InputNotifyPeer{Peer: peer.InputPeer()},
		Settings: settings,
	})
	return err
}

func archiveChat(ctx context.Context, c *toolkit.Call, in chatIn) (chatResult, error) {
	return moveToFolder(ctx, c, in, archiveFolderID, "archived")
}

func unarchiveChat(ctx context.Context, c *toolkit.Call, in chatIn) (chatResult, error) {
	return moveToFolder(ctx, c, in, 0, "moved back to the main chat list")
}

func moveToFolder(ctx context.Context, c *toolkit.Call, in chatIn, folderID int, status string) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	if _, err := acc.API().FoldersEditPeerFolders(ctx, []tg.InputFolderPeer{{Peer: peer.InputPeer(), FolderID: folderID}}); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: status}, nil
}

func leaveChat(ctx context.Context, c *toolkit.Call, in chatIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	switch v := peer.(type) {
	case peers.Channel:
		_, err = acc.API().ChannelsLeaveChannel(ctx, v.InputChannel())
	case peers.Chat:
		_, err = acc.API().MessagesDeleteChatUser(ctx, &tg.MessagesDeleteChatUserRequest{ChatID: v.ID(), UserID: &tg.InputUserSelf{}})
	default:
		return chatResult{}, toolkit.UserError("a private chat cannot be left: use delete_chat to remove the conversation, or block_user to stop messages from this person.")
	}
	if err != nil && !tgerr.Is(err, "USER_NOT_PARTICIPANT") {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: "left the " + chatKind(peer)}, nil
}

type deleteChatIn struct {
	toolkit.AccountArg
	Chat        string `json:"chat" jsonschema:"The chat: a chat ID from list_chats, an @username, a t.me link, a phone number of a contact, or \"me\"."`
	ForEveryone bool   `json:"for_everyone" jsonschema:"false: only for this account. true: also for the other participants (see the tool description for what that means for each kind of chat)."`
}

func deleteChatHistory(ctx context.Context, c *toolkit.Call, in deleteChatIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	scope := "for this account"
	if in.ForEveryone {
		scope = "for everyone"
	}
	out := chatResult{Chat: toolkit.RenderPeer(peer), Status: "history deleted " + scope}
	switch v := peer.(type) {
	case peers.Channel:
		// channels.deleteHistory deletes up to a message ID: find the
		// newest message first.
		top, err := topMessageID(ctx, acc, peer)
		if err != nil {
			return chatResult{}, err
		}
		if top == 0 {
			out.Status = "the chat has no messages: nothing to delete"
			return out, nil
		}
		if _, err := acc.API().ChannelsDeleteHistory(ctx, &tg.ChannelsDeleteHistoryRequest{
			Channel:     v.InputChannel(),
			MaxID:       top,
			ForEveryone: in.ForEveryone,
		}); err != nil {
			return chatResult{}, err
		}
		return out, nil
	case peers.Chat:
		if in.ForEveryone {
			return chatResult{}, toolkit.UserError("the history of a basic group can only be cleared for this account: pass for_everyone=false, " +
				"or delete particular messages for everyone with delete_messages.")
		}
	}
	if err := deleteHistory(ctx, acc, &tg.MessagesDeleteHistoryRequest{
		Peer:      peer.InputPeer(),
		JustClear: true,
		Revoke:    in.ForEveryone,
	}); err != nil {
		return chatResult{}, err
	}
	return out, nil
}

// deleteHistory runs messages.deleteHistory until Telegram reports that the
// whole history is processed: it works in batches and asks to be called again
// through AffectedHistory.Offset.
func deleteHistory(ctx context.Context, acc core.Account, req *tg.MessagesDeleteHistoryRequest) error {
	return readAll(ctx, func(ctx context.Context) (*tg.MessagesAffectedHistory, error) {
		return acc.API().MessagesDeleteHistory(ctx, req)
	})
}

// topMessageID returns the ID of the newest message of a chat, or 0 if it has
// none.
func topMessageID(ctx context.Context, acc core.Account, peer peers.Peer) (int, error) {
	res, err := acc.API().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer.InputPeer(), Limit: 1})
	if err != nil {
		return 0, err
	}
	modified, ok := res.AsModified()
	if !ok {
		return 0, fmt.Errorf("unexpected response %T to a request for the chat history", res)
	}
	top := 0
	for _, m := range modified.GetMessages() {
		top = max(top, m.GetID())
	}
	return top, nil
}

func deleteChat(ctx context.Context, c *toolkit.Call, in deleteChatIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	out := chatResult{Chat: toolkit.RenderPeer(peer)}
	api := acc.API()
	switch v := peer.(type) {
	case peers.Channel:
		if in.ForEveryone {
			if _, err := api.ChannelsDeleteChannel(ctx, v.InputChannel()); err != nil {
				return chatResult{}, err
			}
			out.Status = chatKind(peer) + " deleted for all members"
			return out, nil
		}
		if _, err := api.ChannelsLeaveChannel(ctx, v.InputChannel()); err != nil && !tgerr.Is(err, "USER_NOT_PARTICIPANT") {
			return chatResult{}, err
		}
		out.Status = "left the " + chatKind(peer) + " and removed it from the chat list"
		return out, nil

	case peers.Chat:
		if in.ForEveryone {
			if _, err := api.MessagesDeleteChat(ctx, v.ID()); err != nil {
				return chatResult{}, err
			}
			out.Status = "basic group deleted for all members"
			return out, nil
		}
		_, err := api.MessagesDeleteChatUser(ctx, &tg.MessagesDeleteChatUserRequest{ChatID: v.ID(), UserID: &tg.InputUserSelf{}})
		if err != nil && !tgerr.Is(err, "USER_NOT_PARTICIPANT") {
			return chatResult{}, err
		}
		if err := deleteHistory(ctx, acc, &tg.MessagesDeleteHistoryRequest{Peer: peer.InputPeer()}); err != nil {
			return chatResult{}, fmt.Errorf("the account left the group, but removing it from the chat list failed: %w", toolkit.TranslateError(err))
		}
		out.Status = "left the basic group and removed it from the chat list"
		return out, nil
	}
	if err := deleteHistory(ctx, acc, &tg.MessagesDeleteHistoryRequest{Peer: peer.InputPeer(), Revoke: in.ForEveryone}); err != nil {
		return chatResult{}, err
	}
	out.Status = "private chat deleted for this account"
	if in.ForEveryone {
		out.Status = "private chat deleted for both sides"
	}
	return out, nil
}
