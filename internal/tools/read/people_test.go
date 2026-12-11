package readtools_test

import (
	"testing"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
)

func TestListContacts(t *testing.T) {
	contacts := &tg.ContactsContacts{
		Contacts: []tg.Contact{{UserID: 100}, {UserID: 102}, {UserID: 103}},
		Users: []tg.UserClass{
			&tg.User{ID: 103, FirstName: "Zed", Contact: true},
			alice,
			&tg.User{ID: 102, FirstName: "carol", LastName: "Alison", Username: "caz", Contact: true, Status: &tg.UserStatusRecently{}},
		},
	}
	type contactsOut struct {
		Contacts   []toolkit.User `json:"contacts"`
		Total      int            `json:"total"`
		NextCursor string         `json:"next_cursor"`
	}
	env := newEnv(t)

	env.Mock.ExpectCall(&tg.ContactsGetContactsRequest{}).ThenResult(contacts)
	var page contactsOut
	env.Call("list_contacts", map[string]any{"limit": 2}).Decode(&page)
	// Sorted by name, whatever the case.
	if page.Total != 3 || len(page.Contacts) != 2 || page.Contacts[0].ID != 100 || page.Contacts[1].ID != 102 || page.NextCursor == "" {
		t.Fatalf("first page = %+v (total %d, cursor %q)", page.Contacts, page.Total, page.NextCursor)
	}
	if c := page.Contacts[1]; c.Username != "caz" || c.Status != "recently" || !c.IsContact {
		t.Errorf("contact = %+v", c)
	}

	env.Mock.ExpectCall(&tg.ContactsGetContactsRequest{}).ThenResult(contacts)
	var rest contactsOut
	env.Call("list_contacts", map[string]any{"limit": 2, "cursor": page.NextCursor}).Decode(&rest)
	if len(rest.Contacts) != 1 || rest.Contacts[0].ID != 103 || rest.NextCursor != "" {
		t.Errorf("second page = %+v, cursor %q", rest.Contacts, rest.NextCursor)
	}

	// The query matches names, usernames and phone numbers.
	env.Mock.ExpectCall(&tg.ContactsGetContactsRequest{}).ThenResult(contacts)
	var found contactsOut
	env.Call("list_contacts", map[string]any{"query": "ALI"}).Decode(&found)
	if found.Total != 2 || found.Contacts[0].ID != 100 || found.Contacts[1].ID != 102 {
		t.Errorf("matches = %+v", found.Contacts)
	}
}

func TestGetUser(t *testing.T) {
	env := newEnv(t)
	env.Mock.ExpectCall(&tg.UsersGetFullUserRequest{ID: &tg.InputUser{UserID: 100, AccessHash: 1100}}).ThenResult(&tg.UsersUserFull{
		FullUser: tg.UserFull{
			ID: 100, About: "Coffee first", Blocked: true, CommonChatsCount: 2,
			Birthday: tg.Birthday{Day: 7, Month: 3, Year: 1990}, PersonalChannelID: 700,
		},
		Users: []tg.UserClass{&tg.User{
			ID: 100, AccessHash: 1100, FirstName: "Alice", LastName: "Doe", Username: "alice", Contact: true, MutualContact: true,
			Phone: "15550100", Status: &tg.UserStatusOffline{WasOnline: 1700000000},
		}},
	})
	env.Mock.ExpectCall(&tg.MessagesGetCommonChatsRequest{UserID: &tg.InputUser{UserID: 100, AccessHash: 1100}, Limit: 20}).
		ThenResult(&tg.MessagesChats{Chats: []tg.ChatClass{group, super}})

	var out readtools.UserProfile
	env.Call("get_user", map[string]any{"user": "@alice"}).Decode(&out)
	if out.ID != 100 || out.FirstName != "Alice" || out.Username != "alice" || out.Phone != "15550100" ||
		!out.IsContact || !out.MutualContact || out.Status != "offline" || out.LastSeen != "2023-11-14T22:13:20Z" {
		t.Errorf("user = %+v", out.User)
	}
	if out.Bio != "Coffee first" || !out.Blocked || out.Birthday != "1990-03-07" || out.PersonalChannelID != -1000000000700 {
		t.Errorf("profile = %+v", out)
	}
	if out.CommonChatsCount != 2 || len(out.CommonChats) != 2 || out.CommonChats[0].ID != -500 || out.CommonChats[1].ID != -1000000000900 {
		t.Errorf("common chats = %+v", out.CommonChats)
	}

	env.Call("get_user", map[string]any{"user": newsID}).RequireError("get_chat")
	env.Call("get_user", map[string]any{}).RequireError("user")
}

type membersOut struct {
	Chat       toolkit.Chat       `json:"chat"`
	Members    []readtools.Member `json:"members"`
	Total      int                `json:"total"`
	NextCursor string             `json:"next_cursor"`
}

func TestListChatMembersOfChannel(t *testing.T) {
	env := newEnv(t)
	channel := &tg.InputChannel{ChannelID: 900, AccessHash: 1900}

	env.Mock.ExpectCall(&tg.ChannelsGetParticipantsRequest{Channel: channel, Filter: &tg.ChannelParticipantsRecent{}, Limit: 3}).
		ThenResult(&tg.ChannelsChannelParticipants{
			Count: 40,
			Participants: []tg.ChannelParticipantClass{
				&tg.ChannelParticipantCreator{UserID: 100, Rank: "Founder", AdminRights: tg.ChatAdminRights{AddAdmins: true}},
				&tg.ChannelParticipantAdmin{UserID: 300, PromotedBy: 100, Date: 1700000000, AdminRights: tg.ChatAdminRights{DeleteMessages: true, BanUsers: true}},
				&tg.ChannelParticipant{UserID: 101, Date: 1700000100},
			},
			Chats: allChats, Users: allUsers,
		})
	var out membersOut
	env.Call("list_chat_members", map[string]any{"chat": superID, "limit": 3}).Decode(&out)
	if out.Total != 40 || len(out.Members) != 3 || out.Chat.ID != -1000000000900 || out.NextCursor == "" {
		t.Fatalf("result = %+v", out)
	}
	if m := out.Members[0]; m.Role != "creator" || m.Title != "Founder" || m.User.Username != "alice" || len(m.AdminRights) != 1 {
		t.Errorf("creator = %+v", m)
	}
	if m := out.Members[1]; m.Role != "admin" || !m.User.Bot || m.PromotedBy != 100 || len(m.AdminRights) != 2 || m.Joined != "2023-11-14T22:13:20Z" {
		t.Errorf("admin = %+v", m)
	}
	if m := out.Members[2]; m.Role != "member" || m.User.FirstName != "Bob" {
		t.Errorf("member = %+v", m)
	}

	// The next page continues at the offset.
	env.Mock.ExpectCall(&tg.ChannelsGetParticipantsRequest{Channel: channel, Filter: &tg.ChannelParticipantsRecent{}, Offset: 3, Limit: 3}).
		ThenResult(&tg.ChannelsChannelParticipants{Count: 40, Chats: allChats, Users: allUsers})
	env.Call("list_chat_members", map[string]any{"chat": superID, "limit": 3, "cursor": out.NextCursor}).RequireOK()

	// Each filter maps to its Telegram filter.
	for name, tt := range map[string]struct {
		args map[string]any
		want tg.ChannelParticipantsFilterClass
	}{
		"admins":     {map[string]any{"filter": "admins"}, &tg.ChannelParticipantsAdmins{}},
		"bots":       {map[string]any{"filter": "bots"}, &tg.ChannelParticipantsBots{}},
		"banned":     {map[string]any{"filter": "banned", "query": "spam"}, &tg.ChannelParticipantsKicked{Q: "spam"}},
		"restricted": {map[string]any{"filter": "restricted"}, &tg.ChannelParticipantsBanned{}},
		"search":     {map[string]any{"query": "bo"}, &tg.ChannelParticipantsSearch{Q: "bo"}},
	} {
		t.Run(name, func(t *testing.T) {
			env.Mock.ExpectCall(&tg.ChannelsGetParticipantsRequest{Channel: channel, Filter: tt.want, Limit: 50}).
				ThenResult(&tg.ChannelsChannelParticipants{
					Count: 2,
					Participants: []tg.ChannelParticipantClass{
						&tg.ChannelParticipantBanned{Peer: &tg.PeerUser{UserID: 101}, KickedBy: 100, Date: 1700000000, BannedRights: tg.ChatBannedRights{ViewMessages: true, SendMessages: true}},
						&tg.ChannelParticipantBanned{Peer: &tg.PeerUser{UserID: 300}, KickedBy: 100, Date: 1700000000, BannedRights: tg.ChatBannedRights{SendMedia: true, UntilDate: 1900000000}},
					},
					Chats: allChats, Users: allUsers,
				})
			tt.args["chat"] = superID
			var res membersOut
			env.Call("list_chat_members", tt.args).Decode(&res)
			if m := res.Members[0]; m.Role != "banned" || m.RestrictedBy != 100 || len(m.Cannot) != 0 {
				t.Errorf("banned member = %+v", m)
			}
			if m := res.Members[1]; m.Role != "restricted" || len(m.Cannot) != 1 || m.Cannot[0] != "send_media" || m.Until != "2030-03-17T17:46:40Z" {
				t.Errorf("restricted member = %+v", m)
			}
			if res.NextCursor != "" {
				t.Error("a short page has a next_cursor")
			}
		})
	}

	env.Call("list_chat_members", map[string]any{"chat": superID, "filter": "vip"}).RequireError("all, admins, bots, banned or restricted")
	env.Call("list_chat_members", map[string]any{"chat": superID, "filter": "admins", "query": "x"}).RequireError("query")
	env.Call("list_chat_members", map[string]any{"chat": "100"}).RequireError("private chat")

	env.Mock.ExpectCall(&tg.ChannelsGetParticipantsRequest{Channel: &tg.InputChannel{ChannelID: 700, AccessHash: 1700}, Filter: &tg.ChannelParticipantsRecent{}, Limit: 50}).
		ThenRPCErr(tgErr(400, "CHAT_ADMIN_REQUIRED"))
	env.Call("list_chat_members", map[string]any{"chat": newsID}).RequireError("administrator rights", "CHAT_ADMIN_REQUIRED")
}

func TestListChatMembersOfBasicGroup(t *testing.T) {
	full := &tg.MessagesChatFull{
		FullChat: &tg.ChatFull{ID: 500, Participants: &tg.ChatParticipants{ChatID: 500, Participants: []tg.ChatParticipantClass{
			&tg.ChatParticipantCreator{UserID: 100},
			&tg.ChatParticipantAdmin{UserID: 101, InviterID: 100, Date: 1700000000},
			&tg.ChatParticipant{UserID: 300, InviterID: 101, Date: 1700000100},
		}}},
		Chats: []tg.ChatClass{group},
		Users: allUsers,
	}
	env := newEnv(t)
	call := func(args map[string]any) membersOut {
		t.Helper()
		env.Mock.ExpectCall(&tg.MessagesGetFullChatRequest{ChatID: 500}).ThenResult(full)
		args["chat"] = "-500"
		var out membersOut
		env.Call("list_chat_members", args).Decode(&out)
		return out
	}

	all := call(map[string]any{})
	if all.Total != 3 || all.Members[0].Role != "creator" || all.Members[1].Role != "admin" || all.Members[2].InvitedBy != 101 {
		t.Errorf("members = %+v", all.Members)
	}
	if admins := call(map[string]any{"filter": "admins"}); len(admins.Members) != 2 {
		t.Errorf("admins = %+v", admins.Members)
	}
	if bots := call(map[string]any{"filter": "bots"}); len(bots.Members) != 1 || bots.Members[0].User.ID != 300 {
		t.Errorf("bots = %+v", bots.Members)
	}
	if found := call(map[string]any{"query": "bob"}); len(found.Members) != 1 || found.Members[0].User.ID != 101 {
		t.Errorf("search = %+v", found.Members)
	}
	if banned := call(map[string]any{"filter": "banned"}); len(banned.Members) != 0 {
		t.Errorf("banned = %+v", banned.Members)
	}
	page := call(map[string]any{"limit": 2})
	if len(page.Members) != 2 || page.NextCursor == "" {
		t.Fatalf("page = %+v", page)
	}
	if rest := call(map[string]any{"limit": 2, "cursor": page.NextCursor}); len(rest.Members) != 1 || rest.NextCursor != "" {
		t.Errorf("rest = %+v", rest)
	}
}

// A page of members shorter than the limit is not the end of the list:
// Telegram returns fewer members than requested, and the count tells that
// more exist.
func TestListChatMembersShortPage(t *testing.T) {
	env := newEnv(t)
	channel := &tg.InputChannel{ChannelID: 900, AccessHash: 1900}
	env.Mock.ExpectCall(&tg.ChannelsGetParticipantsRequest{Channel: channel, Filter: &tg.ChannelParticipantsRecent{}, Limit: 50}).
		ThenResult(&tg.ChannelsChannelParticipants{
			Count: 40,
			Participants: []tg.ChannelParticipantClass{
				&tg.ChannelParticipant{UserID: 100, Date: 1700000100},
				&tg.ChannelParticipant{UserID: 101, Date: 1700000100},
			},
			Chats: allChats, Users: allUsers,
		})
	var out membersOut
	env.Call("list_chat_members", map[string]any{"chat": superID}).Decode(&out)
	if len(out.Members) != 2 || out.NextCursor == "" {
		t.Fatalf("%d members, cursor %q: 38 members would be hidden", len(out.Members), out.NextCursor)
	}
	// An empty page ends the list, whatever the count says.
	env.Mock.ExpectCall(&tg.ChannelsGetParticipantsRequest{Channel: channel, Filter: &tg.ChannelParticipantsRecent{}, Offset: 2, Limit: 50}).
		ThenResult(&tg.ChannelsChannelParticipants{Count: 40, Chats: allChats, Users: allUsers})
	var end membersOut
	env.Call("list_chat_members", map[string]any{"chat": superID, "cursor": out.NextCursor}).Decode(&end)
	if len(end.Members) != 0 || end.NextCursor != "" {
		t.Errorf("%d members, cursor %q", len(end.Members), end.NextCursor)
	}
}
