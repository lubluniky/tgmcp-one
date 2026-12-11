package toolkit

import (
	"strings"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
)

// Chat types, the values of Chat.Type and PeerRef.Type.
const (
	TypeUser       = "user"
	TypeBot        = "bot"
	TypeGroup      = "group"
	TypeSupergroup = "supergroup"
	TypeChannel    = "channel"
)

// Roles of the account in a chat, the values of Chat.Role.
const (
	RoleCreator = "creator"
	RoleAdmin   = "admin"
	RoleMember  = "member"
	// RoleLeft: the account is not a member (it left, or only looked at a
	// public chat).
	RoleLeft = "left"
	// RoleBanned: the account has no access to the chat.
	RoleBanned = "banned"
)

// Chat is the LLM-facing description of a peer: a user, a basic group, a
// supergroup or a channel.
type Chat struct {
	// ID is the chat ID in the Bot API / TDLib format: positive for users,
	// negative for basic groups, -100… for channels and supergroups. It is
	// what every tool accepts as "chat".
	ID int64 `json:"id"`
	// Type is "user", "bot", "group", "supergroup" or "channel".
	Type string `json:"type"`
	// Title is the name of the chat: the full name of a user, or the title
	// of a group or channel.
	Title    string `json:"title"`
	Username string `json:"username,omitempty"`

	// For users.
	//
	// Phone is the phone number, if the account can see it.
	Phone string `json:"phone,omitempty"`
	// IsSelf marks the account's own user: the chat with it is Saved Messages.
	IsSelf    bool `json:"is_self,omitempty"`
	IsContact bool `json:"is_contact,omitempty"`
	// Deleted marks a deleted user account.
	Deleted bool `json:"deleted,omitempty"`

	// For groups and channels.
	//
	// MemberCount is the number of members or subscribers, when known.
	MemberCount int `json:"member_count,omitempty"`
	// Forum marks a supergroup that is split into topics (see list_topics).
	Forum bool `json:"forum,omitempty"`
	// Role is what the account is in the chat: "creator", "admin", "member",
	// "left" or "banned".
	Role string `json:"role,omitempty"`
	// CanSend tells whether the account may post text messages. It is nil
	// when unknown.
	CanSend *bool `json:"can_send,omitempty"`
	// Protected marks chats whose content cannot be forwarded or saved.
	Protected bool `json:"protected,omitempty"`
	// MigratedTo is the ID of the supergroup a basic group was upgraded to;
	// the basic group is then dead and the supergroup should be used.
	MigratedTo int64 `json:"migrated_to,omitempty"`

	Verified bool `json:"verified,omitempty"`
	// Scam and Fake are warnings set by Telegram.
	Scam bool `json:"scam,omitempty"`
	Fake bool `json:"fake,omitempty"`
}

// PeerRef is a short reference to a user or chat inside another object, e.g.
// the sender of a message.
type PeerRef struct {
	// ID is the chat ID, see Chat.ID.
	ID int64 `json:"id"`
	// Type is "user", "bot", "group", "supergroup" or "channel".
	Type string `json:"type,omitempty"`
	// Name is the full name of a user or the title of a chat. It is empty
	// when Telegram did not send the peer along.
	Name     string `json:"name,omitempty"`
	Username string `json:"username,omitempty"`
}

// User is the LLM-facing description of a Telegram user.
type User struct {
	// ID is the user ID; it is also the chat ID of the private chat.
	ID        int64  `json:"id"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
	// Phone is the phone number, if the account can see it.
	Phone string `json:"phone,omitempty"`

	Bot    bool `json:"bot,omitempty"`
	IsSelf bool `json:"is_self,omitempty"`
	// IsContact: the user is in the contact list of the account.
	// MutualContact: the account is in theirs as well.
	IsContact     bool `json:"is_contact,omitempty"`
	MutualContact bool `json:"mutual_contact,omitempty"`
	Deleted       bool `json:"deleted,omitempty"`
	Premium       bool `json:"premium,omitempty"`
	Verified      bool `json:"verified,omitempty"`
	Scam          bool `json:"scam,omitempty"`
	Fake          bool `json:"fake,omitempty"`
	// Support marks official Telegram support accounts.
	Support bool `json:"support,omitempty"`

	// Status is the presence: "online", "offline", "recently", "last_week",
	// "last_month", or empty when hidden or unknown (always for bots).
	Status string `json:"status,omitempty"`
	// LastSeen is when the user was last online (Status "offline"), or until
	// when they are shown as online (Status "online").
	LastSeen string `json:"last_seen,omitempty"`
	// LangCode is the language of the user's app, when known.
	LangCode string `json:"lang_code,omitempty"`
}

// EntitiesFrom indexes the users and chats of an API response.
func EntitiesFrom(users []tg.UserClass, chats []tg.ChatClass) tg.Entities {
	ents := tg.Entities{
		Users:    map[int64]*tg.User{},
		Chats:    map[int64]*tg.Chat{},
		Channels: map[int64]*tg.Channel{},
	}
	for _, u := range users {
		if user, ok := u.(*tg.User); ok {
			ents.Users[user.ID] = user
		}
	}
	for _, c := range chats {
		switch chat := c.(type) {
		case *tg.Chat:
			ents.Chats[chat.ID] = chat
		case *tg.Channel:
			ents.Channels[chat.ID] = chat
		}
	}
	return ents
}

// PeerID converts a Telegram peer to the chat ID format used by the tools
// (see Chat.ID). It returns 0 for a nil peer.
func PeerID(p tg.PeerClass) int64 {
	var id constant.TDLibPeerID
	switch v := p.(type) {
	case *tg.PeerUser:
		id.User(v.UserID)
	case *tg.PeerChat:
		id.Chat(v.ChatID)
	case *tg.PeerChannel:
		id.Channel(v.ChannelID)
	default:
		return 0
	}
	return int64(id)
}

// UserChatID, GroupChatID and ChannelChatID convert bare Telegram IDs to the
// chat ID format used by the tools (see Chat.ID).
func UserChatID(userID int64) int64 { return PeerID(&tg.PeerUser{UserID: userID}) }

// GroupChatID converts the bare ID of a basic group to a chat ID.
func GroupChatID(chatID int64) int64 { return PeerID(&tg.PeerChat{ChatID: chatID}) }

// ChannelChatID converts the bare ID of a channel or supergroup to a chat ID.
func ChannelChatID(channelID int64) int64 { return PeerID(&tg.PeerChannel{ChannelID: channelID}) }

// RenderPeer describes a resolved peer.
func RenderPeer(p peers.Peer) *Chat {
	switch v := p.(type) {
	case peers.User:
		return RenderUserChat(v.Raw())
	case peers.Chat:
		return RenderChat(v.Raw())
	case peers.Channel:
		return RenderChat(v.Raw())
	case nil:
		return nil
	}
	c := &Chat{ID: int64(p.TDLibPeerID()), Title: p.VisibleName()}
	if username, ok := p.Username(); ok {
		c.Username = username
	}
	return c
}

// RenderUserChat describes a user as a chat (the private chat with them). It
// returns nil for a nil user.
func RenderUserChat(u *tg.User) *Chat {
	if u == nil {
		return nil
	}
	c := &Chat{
		ID:        UserChatID(u.ID),
		Type:      TypeUser,
		Title:     userName(u),
		Username:  primaryUsername(u.Username, u.Usernames),
		Phone:     u.Phone,
		IsSelf:    u.Self,
		IsContact: u.Contact,
		Deleted:   u.Deleted,
		Verified:  u.Verified,
		Scam:      u.Scam,
		Fake:      u.Fake,
	}
	if u.Bot {
		c.Type = TypeBot
	}
	canSend := !u.Deleted
	c.CanSend = &canSend
	return c
}

// RenderChat describes a basic group, a supergroup or a channel, including
// the ones the account cannot access any more. It returns nil for an empty
// chat.
func RenderChat(chat tg.ChatClass) *Chat {
	switch v := chat.(type) {
	case *tg.Chat:
		if v == nil {
			return nil
		}
		c := &Chat{
			ID:          GroupChatID(v.ID),
			Type:        TypeGroup,
			Title:       v.Title,
			MemberCount: v.ParticipantsCount,
			Protected:   v.Noforwards,
		}
		_, hasRights := v.GetAdminRights()
		admin := hasRights || v.AdminRights != (tg.ChatAdminRights{})
		switch {
		case v.Creator:
			c.Role = RoleCreator
		case v.Left || v.Deactivated:
			c.Role = RoleLeft
		case admin:
			c.Role = RoleAdmin
		default:
			c.Role = RoleMember
		}
		canSend := !v.Left && !v.Deactivated && (v.Creator || admin || !v.DefaultBannedRights.SendMessages)
		c.CanSend = &canSend
		if to, ok := v.MigratedTo.(*tg.InputChannel); ok {
			c.MigratedTo = ChannelChatID(to.ChannelID)
		}
		return c
	case *tg.ChatForbidden:
		canSend := false
		return &Chat{ID: GroupChatID(v.ID), Type: TypeGroup, Title: v.Title, Role: RoleBanned, CanSend: &canSend}
	case *tg.Channel:
		if v == nil {
			return nil
		}
		c := &Chat{
			ID:          ChannelChatID(v.ID),
			Type:        TypeChannel,
			Title:       v.Title,
			Username:    primaryUsername(v.Username, v.Usernames),
			MemberCount: v.ParticipantsCount,
			Forum:       v.Forum,
			Protected:   v.Noforwards,
			Verified:    v.Verified,
			Scam:        v.Scam,
			Fake:        v.Fake,
		}
		if v.Megagroup {
			c.Type = TypeSupergroup
		}
		_, hasRights := v.GetAdminRights()
		admin := hasRights || v.AdminRights != (tg.ChatAdminRights{})
		switch {
		case v.Creator:
			c.Role = RoleCreator
		case admin:
			c.Role = RoleAdmin
		case v.Left:
			c.Role = RoleLeft
		default:
			c.Role = RoleMember
		}
		// A min channel carries no rights of the account: leave CanSend unknown.
		if !v.Min {
			canSend := channelCanSend(v, admin)
			c.CanSend = &canSend
		}
		return c
	case *tg.ChannelForbidden:
		c := &Chat{ID: ChannelChatID(v.ID), Type: TypeChannel, Title: v.Title, Role: RoleBanned}
		if v.Megagroup {
			c.Type = TypeSupergroup
		}
		canSend := false
		c.CanSend = &canSend
		return c
	}
	return nil
}

// channelCanSend reports whether the account may post text in a channel or
// supergroup, as far as the channel object tells.
func channelCanSend(c *tg.Channel, admin bool) bool {
	switch {
	case c.Creator:
		return true
	case c.Broadcast:
		return admin && c.AdminRights.PostMessages
	case admin:
		return true
	case c.BannedRights.SendMessages || c.BannedRights.ViewMessages:
		return false
	case c.DefaultBannedRights.SendMessages:
		return false
	case c.Left:
		// Public groups accept messages from non-members unless they require
		// joining first; the discussion group of a channel is the usual case.
		return !c.JoinToSend && (c.Username != "" || c.HasLink)
	}
	return true
}

// RenderUser describes a user. It returns nil for a nil user.
func RenderUser(u *tg.User) *User {
	if u == nil {
		return nil
	}
	out := &User{
		ID:            u.ID,
		FirstName:     u.FirstName,
		LastName:      u.LastName,
		Username:      primaryUsername(u.Username, u.Usernames),
		Phone:         u.Phone,
		Bot:           u.Bot,
		IsSelf:        u.Self,
		IsContact:     u.Contact,
		MutualContact: u.MutualContact,
		Deleted:       u.Deleted,
		Premium:       u.Premium,
		Verified:      u.Verified,
		Scam:          u.Scam,
		Fake:          u.Fake,
		Support:       u.Support,
		LangCode:      u.LangCode,
	}
	out.Status, out.LastSeen = userStatus(u.Status)
	return out
}

func userStatus(s tg.UserStatusClass) (status, lastSeen string) {
	switch v := s.(type) {
	case *tg.UserStatusOnline:
		return "online", FormatTime(v.Expires)
	case *tg.UserStatusOffline:
		return "offline", FormatTime(v.WasOnline)
	case *tg.UserStatusRecently:
		return "recently", ""
	case *tg.UserStatusLastWeek:
		return "last_week", ""
	case *tg.UserStatusLastMonth:
		return "last_month", ""
	}
	return "", ""
}

// userName returns the display name of a user.
func userName(u *tg.User) string {
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	switch {
	case name != "":
		return name
	case u.Deleted:
		return "Deleted Account"
	case u.Username != "":
		return "@" + u.Username
	}
	return ""
}

// primaryUsername returns the main username of a peer that may have several
// (collectible usernames come in the list, without the single field).
func primaryUsername(username string, list []tg.Username) string {
	if username != "" {
		return username
	}
	for _, u := range list {
		if u.Active {
			return u.Username
		}
	}
	return ""
}

// RenderPeerRef describes a peer in short, e.g. the sender of a message. The
// peer is looked up in ents (see EntitiesFrom); self is the account's own
// user, used when it is not among them, and may be nil. A peer that is not
// found is described by its ID and kind only: rendering never makes requests
// to Telegram. It returns nil for a nil peer.
func RenderPeerRef(peer tg.PeerClass, ents tg.Entities, self *tg.User) *PeerRef {
	switch v := peer.(type) {
	case *tg.PeerUser:
		u := ents.Users[v.UserID]
		if u == nil && self != nil && self.ID == v.UserID {
			u = self
		}
		if u == nil {
			return &PeerRef{ID: UserChatID(v.UserID), Type: TypeUser}
		}
		ref := &PeerRef{
			ID:       UserChatID(u.ID),
			Type:     TypeUser,
			Name:     userName(u),
			Username: primaryUsername(u.Username, u.Usernames),
		}
		if u.Bot {
			ref.Type = TypeBot
		}
		return ref
	case *tg.PeerChat:
		ref := &PeerRef{ID: GroupChatID(v.ChatID), Type: TypeGroup}
		if c := ents.Chats[v.ChatID]; c != nil {
			ref.Name = c.Title
		}
		return ref
	case *tg.PeerChannel:
		ref := &PeerRef{ID: ChannelChatID(v.ChannelID), Type: TypeChannel}
		if c := ents.Channels[v.ChannelID]; c != nil {
			ref.Name = c.Title
			ref.Username = primaryUsername(c.Username, c.Usernames)
			if c.Megagroup {
				ref.Type = TypeSupergroup
			}
		}
		return ref
	}
	return nil
}

// RenderPeerChat describes the chat a peer refers to, from ents (see
// EntitiesFrom). It returns nil if the peer is not among them.
func RenderPeerChat(peer tg.PeerClass, ents tg.Entities) *Chat {
	switch v := peer.(type) {
	case *tg.PeerUser:
		return RenderUserChat(ents.Users[v.UserID])
	case *tg.PeerChat:
		if c := ents.Chats[v.ChatID]; c != nil {
			return RenderChat(c)
		}
	case *tg.PeerChannel:
		if c := ents.Channels[v.ChannelID]; c != nil {
			return RenderChat(c)
		}
	}
	return nil
}
