package readtools

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

func registerPeopleTools(r *toolkit.Registry) {
	toolkit.Register(r, readSpec("list_contacts", "List contacts",
		`List the contacts saved in the account's Telegram address book, sorted by name: user ID (also the chat ID of the private chat), name, @username, phone number, last-seen status. Filter by a part of the name, username or phone with "query". To find someone who is not a contact, or a group or channel, use search_chats.`),
		listContacts)

	toolkit.Register(r, readSpec("get_user", "Get user profile",
		`Get the full profile of a user or bot: name, @username, phone number (if visible to the account), bio, last-seen status, whether they are a contact or blocked, birthday, and the groups the account has in common with them. For a bot it also returns the description and the command list. Use get_chat for groups and channels.`),
		getUser)

	toolkit.Register(r, readSpec("list_chat_members", "List chat members",
		`List the members of a group, supergroup or channel with their role (creator, admin, member, restricted, banned), custom title and join date. "filter" selects a subset: "all" (default), "admins", "bots", "banned" (removed users) or "restricted"; "query" searches members by name or username. Channels and large groups show their member list only to administrators (see "can_view_members" in get_chat), and Telegram never returns more than the first few thousand members. Results are paged with "next_cursor"; a page can hold fewer members than "limit" and still have one.`),
		listChatMembers)
}

// UserProfile is the full profile of a user.
type UserProfile struct {
	toolkit.User
	// Bio is the "about" text of the user.
	Bio string `json:"bio,omitempty"`
	// Blocked: the account has blocked this user.
	Blocked bool `json:"blocked,omitempty"`
	// Birthday is "MM-DD", or "YYYY-MM-DD" when the year is shared.
	Birthday string `json:"birthday,omitempty"`
	// PersonalChannelID is the channel the user shows on their profile.
	PersonalChannelID int64 `json:"personal_channel_id,omitempty"`
	// CommonChatsCount is the number of groups shared with the account;
	// CommonChats lists the first of them (get_user only).
	CommonChatsCount int             `json:"common_chats_count,omitempty"`
	CommonChats      []*toolkit.Chat `json:"common_chats,omitempty"`
	// BotDescription and BotCommands describe a bot.
	BotDescription string       `json:"bot_description,omitempty"`
	BotCommands    []BotCommand `json:"bot_commands,omitempty"`
}

// BotCommand is a command a bot understands.
type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description,omitempty"`
}

const (
	maxBotCommands = 50
	maxCommonChats = 20
)

// loadedProfile is a user profile with the chat-level facts get_chat shows.
type loadedProfile struct {
	*UserProfile
	pinnedMessageID   int
	autoDeleteSeconds int
}

// inputUserOf converts the input peer of a user.
func inputUserOf(p tg.InputPeerClass) tg.InputUserClass {
	if u, ok := p.(*tg.InputPeerUser); ok {
		return &tg.InputUser{UserID: u.UserID, AccessHash: u.AccessHash}
	}
	return &tg.InputUserSelf{}
}

// loadUserProfile requests the full profile of a user. It also returns the
// user object Telegram sent along, nil if it did not.
func loadUserProfile(ctx context.Context, acc core.Account, input tg.InputUserClass) (loadedProfile, *tg.User, error) {
	res, err := acc.API().UsersGetFullUser(ctx, input)
	if err != nil {
		return loadedProfile{}, nil, err
	}
	full := res.FullUser
	user := toolkit.EntitiesFrom(res.Users, nil).Users[full.ID]
	profile := &UserProfile{
		Blocked:          full.Blocked,
		CommonChatsCount: full.CommonChatsCount,
	}
	if user != nil {
		profile.User = *toolkit.RenderUser(user)
	} else {
		profile.User = toolkit.User{ID: full.ID}
	}
	profile.Bio, _ = toolkit.Truncate(full.About, maxAbout)
	if b := full.Birthday; b.Month != 0 && b.Day != 0 {
		profile.Birthday = fmt.Sprintf("%02d-%02d", b.Month, b.Day)
		if b.Year != 0 {
			profile.Birthday = fmt.Sprintf("%04d-%s", b.Year, profile.Birthday)
		}
	}
	if full.PersonalChannelID != 0 {
		profile.PersonalChannelID = toolkit.ChannelChatID(full.PersonalChannelID)
	}
	profile.BotDescription, _ = toolkit.Truncate(full.BotInfo.Description, maxAbout)
	for i, cmd := range full.BotInfo.Commands {
		if i == maxBotCommands {
			break
		}
		profile.BotCommands = append(profile.BotCommands, BotCommand{Command: "/" + cmd.Command, Description: cmd.Description})
	}
	return loadedProfile{
		UserProfile:       profile,
		pinnedMessageID:   full.PinnedMsgID,
		autoDeleteSeconds: full.TTLPeriod,
	}, user, nil
}

type getUserIn struct {
	toolkit.AccountArg
	User string `json:"user" jsonschema:"The user or bot, as a string: a user ID from another tool, '@username', a t.me link, a contact's phone number, or 'me' for the account itself."`
}

func getUser(ctx context.Context, c *toolkit.Call, in getUserIn) (UserProfile, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return UserProfile{}, err
	}
	if strings.TrimSpace(in.User) == "" {
		return UserProfile{}, toolkit.UserError("user is required: pass a user ID, an @username, a phone number, or \"me\"")
	}
	peer, err := c.Peer(ctx, acc, in.User)
	if err != nil {
		return UserProfile{}, err
	}
	user, ok := peer.(peers.User)
	if !ok {
		return UserProfile{}, toolkit.UserError("%q is a group or channel, not a user: use get_chat for it", in.User)
	}
	loaded, _, err := loadUserProfile(ctx, acc, user.InputUser())
	if err != nil {
		return UserProfile{}, err
	}
	profile := *loaded.UserProfile
	if profile.CommonChatsCount > 0 && !profile.IsSelf {
		res, err := acc.API().MessagesGetCommonChats(ctx, &tg.MessagesGetCommonChatsRequest{
			UserID: user.InputUser(),
			Limit:  maxCommonChats,
		})
		if err != nil {
			return UserProfile{}, err
		}
		for _, chat := range res.GetChats() {
			if rendered := toolkit.RenderChat(chat); rendered != nil {
				profile.CommonChats = append(profile.CommonChats, rendered)
			}
		}
	}
	return profile, nil
}

type listContactsIn struct {
	toolkit.AccountArg
	Query  string `json:"query,omitempty" jsonschema:"Only contacts whose name, @username or phone number contains this text."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum number of contacts to return: 1-200, default 50."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The next_cursor of the previous call, to get the following page. Keep the other arguments the same."`
}

type listContactsOut struct {
	Contacts []*toolkit.User `json:"contacts"`
	// Total is the number of contacts that match.
	Total      int    `json:"total"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// offsetCursor is the paging state of lists paged by position.
type offsetCursor struct {
	Offset int `json:"o"`
}

const (
	defaultPeoplePage = 50
	maxPeoplePage     = 200
)

func listContacts(ctx context.Context, c *toolkit.Call, in listContactsIn) (listContactsOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return listContactsOut{}, err
	}
	var cur offsetCursor
	if in.Cursor != "" {
		if err := toolkit.DecodeCursor(in.Cursor, &cur); err != nil {
			return listContactsOut{}, err
		}
	}
	res, err := acc.API().ContactsGetContacts(ctx, 0)
	if err != nil {
		return listContactsOut{}, err
	}
	out := listContactsOut{Contacts: []*toolkit.User{}}
	contacts, ok := res.(*tg.ContactsContacts)
	if !ok {
		return out, nil
	}
	// Telegram returns the whole address book at once; page it here.
	query := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.Query), "@")))
	var users []*toolkit.User
	for _, u := range contacts.Users {
		user, ok := u.(*tg.User)
		if !ok || !matchesUser(user, query) {
			continue
		}
		users = append(users, toolkit.RenderUser(user))
	}
	sort.SliceStable(users, func(i, j int) bool {
		return strings.ToLower(users[i].FirstName+" "+users[i].LastName) < strings.ToLower(users[j].FirstName+" "+users[j].LastName)
	})
	out.Total = len(users)
	out.Contacts, out.NextCursor = pageByOffset(users, cur.Offset, toolkit.Limit(in.Limit, defaultPeoplePage, maxPeoplePage))
	return out, nil
}

// matchesUser reports whether a user matches a lower-case search text.
func matchesUser(u *tg.User, query string) bool {
	if query == "" {
		return true
	}
	for _, field := range []string{u.FirstName + " " + u.LastName, u.Username, u.Phone} {
		if strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}
	return false
}

// pageByOffset cuts one page out of a list and returns the cursor of the
// next page, empty at the end.
func pageByOffset[T any](items []T, offset, limit int) ([]T, string) {
	if offset < 0 || offset >= len(items) {
		return []T{}, ""
	}
	end := min(offset+limit, len(items))
	next := ""
	if end < len(items) {
		next = toolkit.EncodeCursor(offsetCursor{Offset: end})
	}
	return items[offset:end], next
}

// Member is a member of a group or channel.
type Member struct {
	// User is the member. It is absent when a channel or group itself is
	// banned; Chat names it then.
	User *toolkit.User    `json:"user,omitempty"`
	Chat *toolkit.PeerRef `json:"chat,omitempty"`
	// Role is "creator", "admin", "member", "restricted" (still a member
	// with fewer rights), "banned" (removed and not allowed back) or "left".
	Role string `json:"role"`
	// Title is the custom title shown next to the name.
	Title string `json:"title,omitempty"`
	// Joined is when the user joined, or when they were promoted or
	// restricted.
	Joined string `json:"joined,omitempty"`
	// InvitedBy is the user ID of who added them; PromotedBy who made them
	// an administrator; RestrictedBy who restricted or banned them.
	InvitedBy    int64 `json:"invited_by,omitempty"`
	PromotedBy   int64 `json:"promoted_by,omitempty"`
	RestrictedBy int64 `json:"restricted_by,omitempty"`
	// AdminRights lists what an administrator may do.
	AdminRights []string `json:"admin_rights,omitempty"`
	// Cannot lists what a restricted member may not do, until Until (empty:
	// forever).
	Cannot []string `json:"cannot,omitempty"`
	Until  string   `json:"until,omitempty"`
}

type listMembersIn struct {
	toolkit.AccountArg
	Chat   string `json:"chat" jsonschema:"The group, supergroup or channel, as a string: a chat ID from another tool (e.g. '-1001234567890'), '@username' or a t.me link."`
	Filter string `json:"filter,omitempty" jsonschema:"Which members: 'all' (default), 'admins', 'bots', 'banned' (removed users) or 'restricted'."`
	Query  string `json:"query,omitempty" jsonschema:"Only members whose name or @username matches this text. Works with the filters 'all', 'banned' and 'restricted'."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum number of members to return: 1-200, default 50."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The next_cursor of the previous call, to get the following page. Keep the other arguments the same."`
}

type listMembersOut struct {
	Chat    *toolkit.Chat `json:"chat"`
	Members []Member      `json:"members"`
	// Total is the number of members that match, as far as Telegram tells.
	Total      int    `json:"total,omitempty"`
	NextCursor string `json:"next_cursor,omitempty"`
}

func listChatMembers(ctx context.Context, c *toolkit.Call, in listMembersIn) (listMembersOut, error) {
	acc, err := c.Account(in.Account)
	if err != nil {
		return listMembersOut{}, err
	}
	peer, err := c.Peer(ctx, acc, in.Chat)
	if err != nil {
		return listMembersOut{}, err
	}
	filter := strings.ToLower(strings.TrimSpace(in.Filter))
	if filter == "" {
		filter = "all"
	}
	switch filter {
	case "all", "admins", "bots", "banned", "restricted":
	default:
		return listMembersOut{}, toolkit.UserError("filter %q is unknown: use all, admins, bots, banned or restricted", in.Filter)
	}
	query := strings.TrimSpace(in.Query)
	if query != "" && (filter == "admins" || filter == "bots") {
		return listMembersOut{}, toolkit.UserError("\"query\" does not work with the filter %q: use it with all, banned or restricted", filter)
	}
	var cur offsetCursor
	if in.Cursor != "" {
		if err := toolkit.DecodeCursor(in.Cursor, &cur); err != nil {
			return listMembersOut{}, err
		}
	}
	limit := toolkit.Limit(in.Limit, defaultPeoplePage, maxPeoplePage)
	out := listMembersOut{Chat: toolkit.RenderPeer(peer), Members: []Member{}}

	switch p := peer.(type) {
	case peers.Channel:
		var f tg.ChannelParticipantsFilterClass
		switch filter {
		case "admins":
			f = &tg.ChannelParticipantsAdmins{}
		case "bots":
			f = &tg.ChannelParticipantsBots{}
		case "banned":
			f = &tg.ChannelParticipantsKicked{Q: query}
		case "restricted":
			f = &tg.ChannelParticipantsBanned{Q: query}
		default:
			f = &tg.ChannelParticipantsRecent{}
			if query != "" {
				f = &tg.ChannelParticipantsSearch{Q: query}
			}
		}
		res, err := acc.API().ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
			Channel: p.InputChannel(),
			Filter:  f,
			Offset:  cur.Offset,
			Limit:   limit,
		})
		if err != nil {
			return listMembersOut{}, err
		}
		list, ok := res.(*tg.ChannelsChannelParticipants)
		if !ok {
			return out, nil
		}
		ents := toolkit.EntitiesFrom(list.Users, list.Chats)
		for _, participant := range list.Participants {
			out.Members = append(out.Members, channelMember(participant, ents, acc.Self()))
		}
		out.Total = list.Count
		// A page shorter than the limit is not the end (Telegram may return
		// fewer members than requested): the list ends at its count or with
		// an empty page.
		if next := cur.Offset + len(list.Participants); len(list.Participants) > 0 && next < list.Count {
			out.NextCursor = toolkit.EncodeCursor(offsetCursor{Offset: next})
		}
		return out, nil
	case peers.Chat:
		res, err := acc.API().MessagesGetFullChat(ctx, p.ID())
		if err != nil {
			return listMembersOut{}, err
		}
		full, ok := res.FullChat.(*tg.ChatFull)
		if !ok {
			return out, nil
		}
		participants, ok := full.Participants.(*tg.ChatParticipants)
		if !ok {
			return listMembersOut{}, toolkit.UserError("the account cannot see the members of this group: it is no longer a member")
		}
		ents := toolkit.EntitiesFrom(res.Users, res.Chats)
		lowerQuery := strings.ToLower(strings.TrimPrefix(query, "@"))
		var members []Member
		for _, participant := range participants.Participants {
			member := groupMember(participant, ents)
			user := ents.Users[participant.GetUserID()]
			switch {
			case filter == "admins" && member.Role == toolkit.RoleMember,
				filter == "bots" && (user == nil || !user.Bot),
				// Basic groups have no restricted or banned members.
				filter == "banned", filter == "restricted",
				lowerQuery != "" && (user == nil || !matchesUser(user, lowerQuery)):
				continue
			}
			members = append(members, member)
		}
		out.Total = len(members)
		out.Members, out.NextCursor = pageByOffset(members, cur.Offset, limit)
		return out, nil
	}
	return listMembersOut{}, toolkit.UserError("a private chat has no member list: use get_user for the other person")
}

func memberUser(id int64, ents tg.Entities) *toolkit.User {
	if u := ents.Users[id]; u != nil {
		return toolkit.RenderUser(u)
	}
	return &toolkit.User{ID: id}
}

func channelMember(p tg.ChannelParticipantClass, ents tg.Entities, self *tg.User) Member {
	switch v := p.(type) {
	case *tg.ChannelParticipant:
		return Member{User: memberUser(v.UserID, ents), Role: toolkit.RoleMember, Title: v.Rank, Joined: toolkit.FormatTime(v.Date)}
	case *tg.ChannelParticipantSelf:
		return Member{User: memberUser(v.UserID, ents), Role: toolkit.RoleMember, Title: v.Rank, Joined: toolkit.FormatTime(v.Date), InvitedBy: v.InviterID}
	case *tg.ChannelParticipantCreator:
		return Member{User: memberUser(v.UserID, ents), Role: toolkit.RoleCreator, Title: v.Rank, AdminRights: adminRights(v.AdminRights)}
	case *tg.ChannelParticipantAdmin:
		return Member{
			User: memberUser(v.UserID, ents), Role: toolkit.RoleAdmin, Title: v.Rank, Joined: toolkit.FormatTime(v.Date),
			InvitedBy: v.InviterID, PromotedBy: v.PromotedBy, AdminRights: adminRights(v.AdminRights),
		}
	case *tg.ChannelParticipantBanned:
		m := Member{
			Role: "restricted", Title: v.Rank, Joined: toolkit.FormatTime(v.Date), RestrictedBy: v.KickedBy,
			Cannot: bannedRights(v.BannedRights), Until: untilTime(v.BannedRights.UntilDate),
		}
		if v.BannedRights.ViewMessages {
			// Not allowed to even read the chat: removed from it.
			m.Role, m.Cannot = toolkit.RoleBanned, nil
		}
		m.setPeer(v.Peer, ents, self)
		return m
	case *tg.ChannelParticipantLeft:
		m := Member{Role: toolkit.RoleLeft}
		m.setPeer(v.Peer, ents, self)
		return m
	}
	return Member{Role: toolkit.RoleMember}
}

// setPeer fills the member from a peer, which is a user in most cases.
func (m *Member) setPeer(peer tg.PeerClass, ents tg.Entities, self *tg.User) {
	if user, ok := peer.(*tg.PeerUser); ok {
		m.User = memberUser(user.UserID, ents)
		return
	}
	m.Chat = toolkit.RenderPeerRef(peer, ents, self)
}

func groupMember(p tg.ChatParticipantClass, ents tg.Entities) Member {
	switch v := p.(type) {
	case *tg.ChatParticipantCreator:
		return Member{User: memberUser(v.UserID, ents), Role: toolkit.RoleCreator, Title: v.Rank}
	case *tg.ChatParticipantAdmin:
		return Member{User: memberUser(v.UserID, ents), Role: toolkit.RoleAdmin, Title: v.Rank, Joined: toolkit.FormatTime(v.Date), InvitedBy: v.InviterID}
	case *tg.ChatParticipant:
		return Member{User: memberUser(v.UserID, ents), Role: toolkit.RoleMember, Title: v.Rank, Joined: toolkit.FormatTime(v.Date), InvitedBy: v.InviterID}
	}
	return Member{User: memberUser(p.GetUserID(), ents), Role: toolkit.RoleMember}
}
