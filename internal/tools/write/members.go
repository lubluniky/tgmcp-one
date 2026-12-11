package writetools

import (
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// addedHistoryLimit is how many recent messages of a basic group a newly
// added member gets to see.
const addedHistoryLimit = 100

func registerMemberTools(r *toolkit.Registry) {
	toolkit.Register(r, toolkit.Spec{
		Name:  "add_chat_members",
		Title: "Add members to chat",
		Description: "Add users to a group or a channel (the account needs the right to add members). " +
			"People whose privacy settings forbid adding them are returned in not_added: send them an invite link instead. " +
			"Adding people to chats they did not ask for is a common reason for spam reports — do it only on the user's explicit request.",
		Class: core.ClassWrite,
	}, addChatMembers)

	toolkit.Register(r, toolkit.Spec{
		Name:  "ban_chat_member",
		Title: "Ban chat member",
		Description: "Ban a user from a supergroup or a channel: the user is removed and cannot come back, even with an invite link, " +
			"until unbanned with unban_chat_member. Needs the admin right to ban users. Optionally temporary (until). " +
			"Basic groups have no ban list: use kick_chat_member there.",
		Class:      core.ClassDestructive,
		Idempotent: true,
	}, banChatMember)

	toolkit.Register(r, toolkit.Spec{
		Name:  "unban_chat_member",
		Title: "Unban chat member",
		Description: "Remove a user from the ban list of a supergroup or a channel, so that the user can join again. " +
			"It does not add the user back. Also lifts restrictions placed on a member.",
		Class:      core.ClassDestructive,
		Idempotent: true,
	}, unbanChatMember)

	toolkit.Register(r, toolkit.Spec{
		Name:  "kick_chat_member",
		Title: "Remove chat member",
		Description: "Remove a user from a group or a channel without banning: the user can join again later. " +
			"Needs admin rights (in a basic group: being the creator, or having added that member). " +
			"In a supergroup or a channel this is a ban immediately followed by an unban.",
		Class: core.ClassDestructive,
	}, kickChatMember)
}

type addChatMembersIn struct {
	toolkit.AccountArg
	Chat  string   `json:"chat" jsonschema:"Group or channel to add to: a chat ID from list_chats, an @username or a t.me link."`
	Users []string `json:"users" jsonschema:"Users to add: user IDs, @usernames or phone numbers of contacts, 1 to 50."`
}

type addChatMembersResult struct {
	// Chat is the chat the users were added to.
	Chat *toolkit.Chat `json:"chat"`
	// Added is the number of users Telegram accepted.
	Added int `json:"added"`
	// NotAdded lists the user IDs that could not be added because of their
	// privacy settings.
	NotAdded []int64 `json:"not_added,omitempty"`
	// Failed describes a failure that stopped the call part way through a
	// basic group, where users are added one by one.
	Failed string `json:"failed,omitempty"`
}

func addChatMembers(ctx context.Context, c *toolkit.Call, in addChatMembersIn) (addChatMembersResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return addChatMembersResult{}, err
	}
	if len(in.Users) == 0 {
		return addChatMembersResult{}, toolkit.UserError("users is required: pass at least one user.")
	}
	users, err := resolveUsers(ctx, acc, "users", in.Users)
	if err != nil {
		return addChatMembersResult{}, err
	}
	out := addChatMembersResult{Chat: toolkit.RenderPeer(peer)}
	switch v := peer.(type) {
	case peers.Channel:
		res, err := acc.API().ChannelsInviteToChannel(ctx, &tg.ChannelsInviteToChannelRequest{
			Channel: v.InputChannel(),
			Users:   inputUsers(users),
		})
		if err != nil {
			return addChatMembersResult{}, err
		}
		out.NotAdded = missingInvitees(res.MissingInvitees)
		out.Added = len(users) - len(out.NotAdded)
		return out, nil

	case peers.Chat:
		// A basic group takes one user per request. Each request is sent
		// once; after a failure the rest is not attempted.
		for i, user := range users {
			res, err := acc.API().MessagesAddChatUser(ctx, &tg.MessagesAddChatUserRequest{
				ChatID:   v.ID(),
				UserID:   user.InputUser(),
				FwdLimit: addedHistoryLimit,
			})
			switch {
			case tgerr.Is(err, "USER_ALREADY_PARTICIPANT"):
				continue
			case err != nil && i == 0:
				return addChatMembersResult{}, err
			case err != nil:
				out.Failed = fmt.Sprintf("stopped at user %d: %v; the users after it were not added", user.ID(), toolkit.TranslateError(err))
				return out, nil
			}
			if missing := missingInvitees(res.MissingInvitees); len(missing) > 0 {
				out.NotAdded = append(out.NotAdded, missing...)
				continue
			}
			out.Added++
		}
		return out, nil
	}
	return addChatMembersResult{}, toolkit.UserError("members can be added to groups and channels only, not to a private chat. " +
		"To start a group with this person use create_group.")
}

type banChatMemberIn struct {
	toolkit.AccountArg
	Chat  string `json:"chat" jsonschema:"Supergroup or channel: a chat ID from list_chats, an @username or a t.me link."`
	User  string `json:"user" jsonschema:"User to ban: a user ID, an @username or a phone number of a contact."`
	Until string `json:"until,omitempty" jsonschema:"Ban until this time, in RFC 3339 format (a time without a zone is UTC) (from 30 seconds to 366 days ahead). Omit to ban forever."`
}

func banChatMember(ctx context.Context, c *toolkit.Call, in banChatMemberIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	channel, ok := peer.(peers.Channel)
	if !ok {
		if _, isGroup := peer.(peers.Chat); isGroup {
			return chatResult{}, toolkit.UserError("a basic group has no ban list: remove the member with kick_chat_member.")
		}
		return chatResult{}, toolkit.UserError("users are banned from supergroups and channels; to stop messages from a person in a private chat use block_user.")
	}
	user, err := resolveUser(ctx, acc, "user", in.User)
	if err != nil {
		return chatResult{}, err
	}
	rights := bannedRights()
	status := fmt.Sprintf("user %d banned forever", user.ID())
	if in.Until != "" {
		t, err := toolkit.ParseTime("until", in.Until)
		if err != nil {
			return chatResult{}, err
		}
		if !t.After(now().Add(bannedMinAhead)) {
			return chatResult{}, toolkit.UserError("until must be at least 30 seconds in the future: Telegram treats a shorter ban as permanent. Omit it to ban forever.")
		}
		if t.After(now().Add(bannedMaxAhead)) {
			return chatResult{}, toolkit.UserError("until must be at most 366 days in the future: Telegram treats a longer ban as permanent. Omit it to ban forever.")
		}
		rights.UntilDate = int(t.Unix())
		status = fmt.Sprintf("user %d banned until %s", user.ID(), toolkit.FormatTime(rights.UntilDate))
	}
	if _, err := acc.API().ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{
		Channel:      channel.InputChannel(),
		Participant:  user.InputPeer(),
		BannedRights: rights,
	}); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: status}, nil
}

type chatMemberIn struct {
	toolkit.AccountArg
	Chat string `json:"chat" jsonschema:"Group or channel: a chat ID from list_chats, an @username or a t.me link."`
	User string `json:"user" jsonschema:"The user: a user ID, an @username or a phone number of a contact."`
}

func unbanChatMember(ctx context.Context, c *toolkit.Call, in chatMemberIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	channel, ok := peer.(peers.Channel)
	if !ok {
		return chatResult{}, toolkit.UserError("only supergroups and channels have a ban list: this chat is a %s.", chatKind(peer))
	}
	user, err := resolveUser(ctx, acc, "user", in.User)
	if err != nil {
		return chatResult{}, err
	}
	if err := unban(ctx, acc, channel, user); err != nil {
		return chatResult{}, err
	}
	return chatResult{Chat: toolkit.RenderPeer(peer), Status: fmt.Sprintf("user %d unbanned: they can join again", user.ID())}, nil
}

func kickChatMember(ctx context.Context, c *toolkit.Call, in chatMemberIn) (chatResult, error) {
	acc, peer, err := open(ctx, c, in.Account, in.Chat)
	if err != nil {
		return chatResult{}, err
	}
	if _, isUser := peer.(peers.User); isUser {
		return chatResult{}, toolkit.UserError("members are removed from groups and channels, not from a private chat.")
	}
	user, err := resolveUser(ctx, acc, "user", in.User)
	if err != nil {
		return chatResult{}, err
	}
	out := chatResult{Chat: toolkit.RenderPeer(peer), Status: fmt.Sprintf("user %d removed; they can join again", user.ID())}
	switch v := peer.(type) {
	case peers.Chat:
		if _, err := acc.API().MessagesDeleteChatUser(ctx, &tg.MessagesDeleteChatUserRequest{ChatID: v.ID(), UserID: user.InputUser()}); err != nil {
			return chatResult{}, err
		}
	case peers.Channel:
		if _, err := acc.API().ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{
			Channel:      v.InputChannel(),
			Participant:  user.InputPeer(),
			BannedRights: bannedRights(),
		}); err != nil {
			return chatResult{}, err
		}
		if err := unban(ctx, acc, v, user); err != nil {
			// Not an error result: the user is out, and repeating the
			// call is not what fixes the remaining ban.
			out.Status = fmt.Sprintf("user %d was removed, but lifting the ban failed (%v): the user is still BANNED — call unban_chat_member to let them join again",
				user.ID(), toolkit.TranslateError(err))
		}
	}
	return out, nil
}

// bannedMinAhead and bannedMaxAhead bound a temporary ban: Telegram treats a
// ban that ends in less than 30 seconds or in more than 366 days as permanent.
const (
	bannedMinAhead = 30 * time.Second
	bannedMaxAhead = 366 * 24 * time.Hour
)

// bannedRights are the rights of a banned user: nothing is allowed, including
// reading the chat.
func bannedRights() tg.ChatBannedRights {
	return tg.ChatBannedRights{
		ViewMessages: true,
		SendMessages: true,
		SendMedia:    true,
		SendStickers: true,
		SendGifs:     true,
		SendGames:    true,
		SendInline:   true,
		EmbedLinks:   true,
	}
}

// unban clears the ban and the restrictions of a user in a channel.
func unban(ctx context.Context, acc core.Account, channel peers.Channel, user peers.User) error {
	_, err := acc.API().ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{
		Channel:      channel.InputChannel(),
		Participant:  user.InputPeer(),
		BannedRights: tg.ChatBannedRights{},
	})
	return err
}
