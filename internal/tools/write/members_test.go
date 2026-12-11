package writetools

import (
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
)

func TestAddChatMembers(t *testing.T) {
	t.Run("channel: one request", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesInvitedUsers{Updates: &tg.Updates{}, MissingInvitees: []tg.MissingInvitee{{UserID: botID}}},
			func(req *tg.ChannelsInviteToChannelRequest) {
				assert.Equal(t, superChannel, req.Channel)
				assert.Equal(t, []tg.InputUserClass{userInput, botInput}, req.Users)
			})
		out := e.call("add_chat_members", args{"chat": superRef, "users": []string{userRef, "@somebot"}})
		assert.EqualValues(t, 1, number(t, out, "added"))
		assert.Equal(t, []any{float64(botID)}, out["not_added"])
	})

	t.Run("basic group: one request per user, stops at a failure", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.MessagesInvitedUsers{Updates: &tg.Updates{}}, func(req *tg.MessagesAddChatUserRequest) {
			assert.EqualValues(t, groupID, req.ChatID)
			assert.Equal(t, userInput, req.UserID)
			assert.Equal(t, 100, req.FwdLimit)
		})
		expectErr(e, "USER_PRIVACY_RESTRICTED", func(req *tg.MessagesAddChatUserRequest) {
			assert.Equal(t, botInput, req.UserID)
		})
		out := e.call("add_chat_members", args{"chat": groupRef, "users": []string{userRef, botRef}})
		assert.EqualValues(t, 1, number(t, out, "added"))
		assert.Contains(t, out["failed"], "stopped at user 11")
	})

	t.Run("validation", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("add_chat_members", args{"chat": userRef, "users": []string{botRef}}, "groups and channels only")
		e.callErr("add_chat_members", args{"chat": groupRef, "users": []string{}}, "at least one user")
		e.callErr("add_chat_members", args{"chat": groupRef, "users": []string{superRef}}, "not a user")
	})
}

func TestBanChatMember(t *testing.T) {
	fixClock(t, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))

	t.Run("ban forever", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ChannelsEditBannedRequest) {
			assert.Equal(t, superChannel, req.Channel)
			assert.Equal(t, tg.InputPeerClass(userPeer), req.Participant)
			assert.True(t, req.BannedRights.ViewMessages)
			assert.True(t, req.BannedRights.SendMessages)
			assert.Zero(t, req.BannedRights.UntilDate)
		})
		out := e.call("ban_chat_member", args{"chat": superRef, "user": userRef})
		assert.Equal(t, "user 10 banned forever", out["status"])
	})

	t.Run("temporary ban", func(t *testing.T) {
		e := newEnv(t)
		at := time.Date(2030, 1, 8, 0, 0, 0, 0, time.UTC)
		expect(e, &tg.Updates{}, func(req *tg.ChannelsEditBannedRequest) {
			assert.EqualValues(t, at.Unix(), req.BannedRights.UntilDate)
		})
		e.call("ban_chat_member", args{"chat": broadcastRef, "user": "@alice", "until": "2030-01-08"})
	})

	t.Run("longest temporary ban", func(t *testing.T) {
		e := newEnv(t)
		at := time.Date(2031, 1, 2, 0, 0, 0, 0, time.UTC) // 366 days ahead
		expect(e, &tg.Updates{}, func(req *tg.ChannelsEditBannedRequest) {
			assert.EqualValues(t, at.Unix(), req.BannedRights.UntilDate)
		})
		out := e.call("ban_chat_member", args{"chat": superRef, "user": userRef, "until": "2031-01-02T00:00:00Z"})
		assert.Contains(t, out["status"], "banned until")
	})

	t.Run("refusals", func(t *testing.T) {
		e := newEnv(t)
		e.callErr("ban_chat_member", args{"chat": groupRef, "user": userRef}, "kick_chat_member")
		e.callErr("ban_chat_member", args{"chat": userRef, "user": userRef}, "block_user")
		e.callErr("ban_chat_member", args{"chat": superRef, "user": groupRef}, "not a user")
		e.callErr("ban_chat_member", args{"chat": superRef, "user": userRef, "until": "2030-01-01T00:00:10Z"}, "at least 30 seconds")
		// Telegram treats a ban of more than 366 days as permanent: the tool
		// must not report it as temporary.
		e.callErr("ban_chat_member", args{"chat": superRef, "user": userRef, "until": "2031-01-03T00:00:00Z"}, "at most 366 days")
	})

	t.Run("unban clears every restriction", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ChannelsEditBannedRequest) {
			assert.Equal(t, superChannel, req.Channel)
			assert.Equal(t, tg.InputPeerClass(userPeer), req.Participant)
			assert.Equal(t, tg.ChatBannedRights{}, req.BannedRights)
		})
		e.call("unban_chat_member", args{"chat": superRef, "user": userRef})
		e.callErr("unban_chat_member", args{"chat": groupRef, "user": userRef}, "ban list")
	})
}

func TestKickChatMember(t *testing.T) {
	t.Run("basic group", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.MessagesDeleteChatUserRequest) {
			assert.EqualValues(t, groupID, req.ChatID)
			assert.Equal(t, userInput, req.UserID)
		})
		out := e.call("kick_chat_member", args{"chat": groupRef, "user": userRef})
		assert.Contains(t, out["status"], "removed")
	})

	t.Run("channel: ban then unban", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(req *tg.ChannelsEditBannedRequest) {
			assert.True(t, req.BannedRights.ViewMessages)
		})
		expect(e, &tg.Updates{}, func(req *tg.ChannelsEditBannedRequest) {
			assert.Equal(t, tg.ChatBannedRights{}, req.BannedRights)
		})
		e.call("kick_chat_member", args{"chat": superRef, "user": userRef})
	})

	t.Run("channel: a failed unban is reported, the ban is not repeated", func(t *testing.T) {
		e := newEnv(t)
		expect(e, &tg.Updates{}, func(*tg.ChannelsEditBannedRequest) {})
		expectErr(e, "CHAT_ADMIN_REQUIRED", func(*tg.ChannelsEditBannedRequest) {})
		out := e.call("kick_chat_member", args{"chat": superRef, "user": userRef})
		assert.Contains(t, out["status"], "still BANNED")
	})

	t.Run("private chat", func(t *testing.T) {
		newEnv(t).callErr("kick_chat_member", args{"chat": userRef, "user": userRef}, "groups and channels")
	})
}
