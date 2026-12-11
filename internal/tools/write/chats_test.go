package writetools

import (
	"math"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJoinChat(t *testing.T) {
	t.Run("public chat by username", func(t *testing.T) {
		e := newEnv(t)
		joined := &tg.MessagesChatInviteJoinResultOk{Updates: &tg.Updates{
			Chats: []tg.ChatClass{&tg.Channel{ID: superID, AccessHash: superHash, Title: "Super", Megagroup: true, Photo: &tg.ChatPhotoEmpty{}}},
		}}
		expect(e, joined, func(req *tg.ChannelsJoinChannelRequest) {
			assert.Equal(t, superChannel, req.Channel)
		})
		out := e.call("join_chat", args{"chat": "@supergroup"})
		assert.Equal(t, "joined", out["status"])
		assert.EqualValues(t, -1000000000030, number(t, out, "chat", "id"))
	})

	t.Run("invite link", func(t *testing.T) {
		e := newEnv(t)
		joined := &tg.MessagesChatInviteJoinResultOk{Updates: &tg.Updates{
			Chats: []tg.ChatClass{&tg.Chat{ID: 55, Title: "Private group", Photo: &tg.ChatPhotoEmpty{}}},
		}}
		expect(e, joined, func(req *tg.MessagesImportChatInviteRequest) {
			assert.Equal(t, "AbCdEf123", req.Hash)
		})
		out := e.call("join_chat", args{"chat": "https://t.me/+AbCdEf123"})
		assert.EqualValues(t, -55, number(t, out, "chat", "id"))
		// The invite hash is a credential: it must not reach the audit log.
		entry := e.Audit.Recent(1)[0]
		assert.Equal(t, "invite link", entry.Target)
		assert.NotContains(t, toJSON(t, entry), "AbCdEf123")
	})

	t.Run("joinchat link", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesChatInviteJoinResultOk{Updates: &tg.Updates{}}, func(req *tg.MessagesImportChatInviteRequest) {
			assert.Equal(t, "XyZ", req.Hash)
		})
		out := e.call("join_chat", args{"chat": "https://t.me/joinchat/XyZ"})
		assert.Equal(t, "joined", out["status"])
		assert.Nil(t, out["chat"])
	})

	t.Run("join request", func(t *testing.T) {
		e := newEnv(t)
		expectErr(e, "INVITE_REQUEST_SENT", func(*tg.MessagesImportChatInviteRequest) {})
		out := e.call("join_chat", args{"chat": "t.me/+AbCdEf123"})
		assert.Contains(t, out["status"], "join request sent")
	})

	t.Run("already a member", func(t *testing.T) {
		e := newEnv(t)
		expectErr(e, "USER_ALREADY_PARTICIPANT", func(*tg.ChannelsJoinChannelRequest) {})
		out := e.call("join_chat", args{"chat": superRef})
		assert.Contains(t, out["status"], "already a member")
	})

	t.Run("form required", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesChatInviteJoinResultWebView{BotID: 1, QueryID: 2}, func(*tg.ChannelsJoinChannelRequest) {})
		e.callErr("join_chat", args{"chat": superRef}, "manually")
	})

	t.Run("expired invite and wrong kinds", func(t *testing.T) {
		e := newEnv(t)
		expectErr(e, "INVITE_HASH_EXPIRED", func(*tg.MessagesImportChatInviteRequest) {})
		e.callErr("join_chat", args{"chat": "https://t.me/+AbCdEf123"}, "expired")
		e.callErr("join_chat", args{"chat": userRef}, "only public groups and channels")
		e.callErr("join_chat", args{"chat": groupRef}, "invite link")
		e.callErr("join_chat", args{"chat": " "}, "chat is required")
	})
}

func TestCreateGroup(t *testing.T) {
	t.Run("basic group", func(t *testing.T) {
		e := newEnv(t)
		answer := &tg.MessagesInvitedUsers{
			Updates:         &tg.Updates{Chats: []tg.ChatClass{&tg.Chat{ID: 77, Title: "Team", Photo: &tg.ChatPhotoEmpty{}}}},
			MissingInvitees: []tg.MissingInvitee{{UserID: botID}},
		}
		expect(e, answer, func(req *tg.MessagesCreateChatRequest) {
			assert.Equal(t, "Team", req.Title)
			assert.Equal(t, []tg.InputUserClass{userInput, botInput}, req.Users)
		})
		out := e.call("create_group", args{"title": " Team ", "members": []string{"@alice", botRef, userRef}})
		assert.EqualValues(t, -77, number(t, out, "chat", "id"))
		assert.Equal(t, []any{float64(botID)}, out["not_added"])
	})

	t.Run("supergroup with members", func(t *testing.T) {
		e := newEnv(t)
		created := &tg.Updates{Chats: []tg.ChatClass{&tg.Channel{ID: 88, AccessHash: 8888, Title: "Big", Megagroup: true, Photo: &tg.ChatPhotoEmpty{}}}}
		expect(e, created, func(req *tg.ChannelsCreateChannelRequest) {
			assert.True(t, req.Megagroup)
			assert.False(t, req.Broadcast)
			assert.Equal(t, "Big", req.Title)
			assert.Equal(t, "About us", req.About)
		})
		expect(e, &tg.MessagesInvitedUsers{Updates: &tg.Updates{}}, func(req *tg.ChannelsInviteToChannelRequest) {
			assert.Equal(t, &tg.InputChannel{ChannelID: 88, AccessHash: 8888}, req.Channel)
			assert.Equal(t, []tg.InputUserClass{userInput}, req.Users)
		})
		out := e.call("create_group", args{"title": "Big", "type": "supergroup", "description": "About us", "members": []string{userRef}})
		assert.EqualValues(t, -1000000000088, number(t, out, "chat", "id"))
		assert.Equal(t, "supergroup created", out["status"])
	})

	t.Run("channel is not created twice when adding members fails", func(t *testing.T) {
		e := newEnv(t)
		created := &tg.Updates{Chats: []tg.ChatClass{&tg.Channel{ID: 89, AccessHash: 8989, Title: "News", Broadcast: true, Photo: &tg.ChatPhotoEmpty{}}}}
		expect(e, created, func(req *tg.ChannelsCreateChannelRequest) {
			assert.True(t, req.Broadcast)
			assert.False(t, req.Megagroup)
		})
		expectErr(e, "USER_PRIVACY_RESTRICTED", func(*tg.ChannelsInviteToChannelRequest) {})
		out := e.call("create_group", args{"title": "News", "type": "channel", "members": []string{userRef}})
		assert.EqualValues(t, -1000000000089, number(t, out, "chat", "id"))
		assert.Contains(t, out["status"], "adding the members failed")
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("create_group", args{"title": " "}, "title is required")
		e.callErr("create_group", args{"title": "Team"}, "at least one other member")
		e.callErr("create_group", args{"title": "Team", "type": "forum"}, "type must be")
		e.callErr("create_group", args{"title": "Team", "members": []string{groupRef}}, "not a user")
		e.callErr("create_group", args{"title": "Team", "members": []string{userRef}, "description": "x"}, "no description")
		many := make([]string, 51)
		for i := range many {
			many[i] = userRef
		}
		e.callErr("create_group", args{"title": "Team", "members": many}, "at most 50")
	})
}

func TestEditChat(t *testing.T) {
	t.Run("basic group", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesEditChatTitleRequest) {
			assert.EqualValues(t, groupID, req.ChatID)
			assert.Equal(t, "New name", req.Title)
		})
		expect(e, &tg.BoolTrue{}, func(req *tg.MessagesEditChatAboutRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.Equal(t, "", req.About)
		})
		out := e.call("edit_chat", args{"chat": groupRef, "title": "New name", "description": ""})
		assert.Equal(t, "title and description updated", out["status"])
	})

	t.Run("channel", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ChannelsEditTitleRequest) {
			assert.Equal(t, broadcastChannel, req.Channel)
			assert.Equal(t, "Daily news", req.Title)
		})
		e.call("edit_chat", args{"chat": broadcastRef, "title": "Daily news"})
	})

	t.Run("unchanged value is not an error", func(t *testing.T) {
		e := newEnv(t)
		expectErr(e, "CHAT_ABOUT_NOT_MODIFIED", func(req *tg.MessagesEditChatAboutRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.Equal(t, "Same", req.About)
		})
		e.call("edit_chat", args{"chat": superRef, "description": "Same"})
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("edit_chat", args{"chat": userRef, "title": "x"}, "groups and channels")
		e.callErr("edit_chat", args{"chat": groupRef}, "nothing to change")
	})
}

func TestMuteChat(t *testing.T) {
	fixClock(t, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))

	t.Run("forever", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.BoolTrue{}, func(req *tg.AccountUpdateNotifySettingsRequest) {
			assert.Equal(t, &tg.InputNotifyPeer{Peer: superPeer}, req.Peer)
			until, ok := req.Settings.GetMuteUntil()
			assert.True(t, ok)
			assert.Equal(t, math.MaxInt32, until)
		})
		out := e.call("mute_chat", args{"chat": superRef})
		assert.Equal(t, "muted forever", out["status"])
	})

	t.Run("until a time", func(t *testing.T) {
		e := newEnv(t)
		at := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)
		expect(e, &tg.BoolTrue{}, func(req *tg.AccountUpdateNotifySettingsRequest) {
			until, _ := req.Settings.GetMuteUntil()
			assert.EqualValues(t, at.Unix(), until)
		})
		out := e.call("mute_chat", args{"chat": userRef, "until": "2030-01-01T08:00:00Z"})
		assert.Equal(t, "muted until 2030-01-01T08:00:00Z", out["status"])
	})

	t.Run("unmute sends an explicit zero", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.BoolTrue{}, func(req *tg.AccountUpdateNotifySettingsRequest) {
			assert.Equal(t, &tg.InputNotifyPeer{Peer: groupPeer}, req.Peer)
			until, ok := req.Settings.GetMuteUntil()
			assert.True(t, ok, "mute_until must be present in the request, or Telegram keeps the old value")
			assert.Zero(t, until)
		})
		out := e.call("unmute_chat", args{"chat": groupRef})
		assert.Equal(t, "unmuted", out["status"])
	})

	t.Run("past time", func(t *testing.T) {
		newEnv(t).callErr("mute_chat", args{"chat": userRef, "until": "2029-01-01T00:00:00Z"}, "in the past")
	})
}

func TestArchiveChat(t *testing.T) {
	e := newEnv(t)
	expect(e, &tg.Updates{}, func(req *tg.FoldersEditPeerFoldersRequest) {
		assert.Equal(t, []tg.InputFolderPeer{{Peer: userPeer, FolderID: 1}}, req.FolderPeers)
	})
	assert.Equal(t, "archived", e.call("archive_chat", args{"chat": userRef})["status"])

	expect(e, &tg.Updates{}, func(req *tg.FoldersEditPeerFoldersRequest) {
		assert.Equal(t, []tg.InputFolderPeer{{Peer: superPeer, FolderID: 0}}, req.FolderPeers)
	})
	e.call("unarchive_chat", args{"chat": superRef})
}

func TestLeaveChat(t *testing.T) {
	t.Run("basic group", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesDeleteChatUserRequest) {
			assert.EqualValues(t, groupID, req.ChatID)
			assert.Equal(t, &tg.InputUserSelf{}, req.UserID)
			assert.False(t, req.RevokeHistory)
		})
		out := e.call("leave_chat", args{"chat": groupRef})
		assert.Equal(t, "left the basic group", out["status"])
	})

	t.Run("channel", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ChannelsLeaveChannelRequest) {
			assert.Equal(t, broadcastChannel, req.Channel)
		})
		out := e.call("leave_chat", args{"chat": broadcastRef})
		assert.Equal(t, "left the channel", out["status"])
	})

	t.Run("private chat", func(t *testing.T) {
		newEnv(t).callErr("leave_chat", args{"chat": userRef}, "cannot be left")
	})
}

func TestDeleteChatHistory(t *testing.T) {
	t.Run("private chat for both sides, in batches", func(t *testing.T) {
		e := newEnv(t)
		check := func(req *tg.MessagesDeleteHistoryRequest) {
			assert.Equal(t, userPeer, req.Peer)
			assert.True(t, req.JustClear, "the chat itself stays in the list")
			assert.True(t, req.Revoke)
			assert.Zero(t, req.MaxID)
		}
		expect(e, &tg.MessagesAffectedHistory{Offset: 100}, check)
		expect(e, &tg.MessagesAffectedHistory{}, check)
		out := e.call("delete_chat_history", args{"chat": userRef, "for_everyone": true})
		assert.Equal(t, "history deleted for everyone", out["status"])
	})

	t.Run("basic group for this account", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesAffectedHistory{}, func(req *tg.MessagesDeleteHistoryRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.True(t, req.JustClear)
			assert.False(t, req.Revoke)
		})
		e.call("delete_chat_history", args{"chat": groupRef, "for_everyone": false})
	})

	t.Run("basic group for everyone is impossible", func(t *testing.T) {
		newEnv(t).callErr("delete_chat_history", args{"chat": groupRef, "for_everyone": true}, "only be cleared for this account")
	})

	t.Run("supergroup", func(t *testing.T) {
		e := newEnv(t)
		top := &tg.MessagesChannelMessages{Messages: []tg.MessageClass{
			&tg.Message{ID: 321, PeerID: &tg.PeerChannel{ChannelID: superID}, Message: "last", Date: 1700000000},
		}}
		expect(e, top, func(req *tg.MessagesGetHistoryRequest) {
			assert.Equal(t, superPeer, req.Peer)
			assert.Equal(t, 1, req.Limit)
		})
		expect(e, &tg.Updates{}, func(req *tg.ChannelsDeleteHistoryRequest) {
			assert.Equal(t, superChannel, req.Channel)
			assert.Equal(t, 321, req.MaxID)
			assert.True(t, req.ForEveryone)
		})
		e.call("delete_chat_history", args{"chat": superRef, "for_everyone": true})
	})

	t.Run("empty supergroup", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesChannelMessages{}, func(*tg.MessagesGetHistoryRequest) {})
		out := e.call("delete_chat_history", args{"chat": superRef, "for_everyone": false})
		assert.Contains(t, out["status"], "nothing to delete")
	})

	t.Run("for_everyone is required", func(t *testing.T) {
		newEnv(t).callErr("delete_chat_history", args{"chat": userRef}, "for_everyone")
	})
}

func TestDeleteChat(t *testing.T) {
	t.Run("private chat", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesAffectedHistory{}, func(req *tg.MessagesDeleteHistoryRequest) {
			assert.Equal(t, userPeer, req.Peer)
			assert.False(t, req.JustClear, "the chat is removed from the list")
			assert.False(t, req.Revoke)
		})
		out := e.call("delete_chat", args{"chat": userRef, "for_everyone": false})
		assert.Equal(t, "private chat deleted for this account", out["status"])
	})

	t.Run("basic group: leave and remove", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesDeleteChatUserRequest) {
			assert.EqualValues(t, groupID, req.ChatID)
			assert.Equal(t, &tg.InputUserSelf{}, req.UserID)
		})
		expect(e, &tg.MessagesAffectedHistory{}, func(req *tg.MessagesDeleteHistoryRequest) {
			assert.Equal(t, groupPeer, req.Peer)
			assert.False(t, req.JustClear)
		})
		e.call("delete_chat", args{"chat": groupRef, "for_everyone": false})
	})

	t.Run("basic group for all members", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.BoolTrue{}, func(req *tg.MessagesDeleteChatRequest) {
			assert.EqualValues(t, groupID, req.ChatID)
		})
		out := e.call("delete_chat", args{"chat": groupRef, "for_everyone": true})
		assert.Equal(t, "basic group deleted for all members", out["status"])
	})

	t.Run("channel: leave", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ChannelsLeaveChannelRequest) {
			assert.Equal(t, superChannel, req.Channel)
		})
		e.call("delete_chat", args{"chat": superRef, "for_everyone": false})
	})

	t.Run("channel for all members", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ChannelsDeleteChannelRequest) {
			assert.Equal(t, broadcastChannel, req.Channel)
		})
		out := e.call("delete_chat", args{"chat": broadcastRef, "for_everyone": true})
		require.Equal(t, "channel deleted for all members", out["status"])
	})
}
