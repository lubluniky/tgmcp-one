package readtools_test

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
)

// This file is a fake of the part of Telegram that list_chats talks to. It
// is the specification the paging of list_chats is tested against, so it
// models what the real server was seen to do with a large account, not what
// the tool expects:
//
//   - messages.getDialogs orders the chats that are not pinned by a key the
//     server keeps to itself. For almost every chat the key is the date of
//     the latest message; for a few it is something else that no field of
//     the response tells. An offset (date, message ID, peer) makes the answer
//     start strictly after that position.
//   - Pinned chats lead an answer from the top unless exclude_pinned is set.
//     Asked for the archive with pinned chats, the server puts the pinned
//     chats of the MAIN list first.
//   - An answer may hold fewer chats than asked for without being the end of
//     the list.
//
// Whether the server orders chats by the date of a draft and by the date the
// account joined a channel, as TDLib orders them locally, is not known:
// fakeServer.bumps chooses, and the paging must be exact both ways.

const (
	// fakeNow is the date of the newest message of the fake chat lists.
	fakeNow = 1_800_000_000
	// fakeSelf is the user ID of the account the fake serves.
	fakeSelf int64 = 424242
	// fakeAccount is the ID of that account: pass it as "account".
	fakeAccount = "fake"
)

// fakeChat is a chat of the fake account.
type fakeChat struct {
	peer tg.PeerClass
	// top is the ID of the latest message (0: the chat has no messages) and
	// topDate its date.
	top, topDate int
	// noTop: the latest message is not sent along with the dialog.
	noTop bool
	// draft is the date of an unsent draft, 0 for none.
	draft int
	// joined is the date the account joined a channel.
	joined int
	// key, when set, is the date the server orders the chat by: the hidden
	// part, which nothing in a response tells.
	key int
	// pin is the position among the pinned chats of its list, from 1; 0
	// for a chat that is not pinned.
	pin      int
	archived bool
	unread   int
	// hidden: the chat takes a row of a page (it counts towards the limit of
	// a request) but is left out of the answer, so answers come back short.
	hidden bool
	// unlisted: messages.getDialogs never returns the chat, only
	// messages.getPeerDialogs does. It stands for a chat that lies deeper in
	// the chat list than any test reads.
	unlisted bool
	// gone: the chat was deleted; a folder may still name it.
	gone bool
	// Kinds of users and channels, for the rules of chat folders.
	contact, bot, megagroup bool
}

func fakeUser(id int64) *fakeChat    { return &fakeChat{peer: &tg.PeerUser{UserID: id}} }
func fakeGroup(id int64) *fakeChat   { return &fakeChat{peer: &tg.PeerChat{ChatID: id}} }
func fakeChannel(id int64) *fakeChat { return &fakeChat{peer: &tg.PeerChannel{ChannelID: id}} }

// at gives the chat a latest message.
func (c *fakeChat) at(id, date int) *fakeChat {
	c.top, c.topDate = id, date
	return c
}

// id is the chat ID in the format of the tools.
func (c *fakeChat) id() int64 { return toolkit.PeerID(c.peer) }

// bare is the ID of the peer without its kind.
func (c *fakeChat) bare() int64 {
	switch p := c.peer.(type) {
	case *tg.PeerUser:
		return p.UserID
	case *tg.PeerChat:
		return p.ChatID
	case *tg.PeerChannel:
		return p.ChannelID
	}
	return 0
}

// hash is the access hash of the chat.
func (c *fakeChat) hash() int64 { return c.bare()*3 + 7 }

// input is the input peer of the chat, as a folder stores it.
func (c *fakeChat) input() tg.InputPeerClass {
	switch p := c.peer.(type) {
	case *tg.PeerUser:
		return &tg.InputPeerUser{UserID: p.UserID, AccessHash: c.hash()}
	case *tg.PeerChat:
		return &tg.InputPeerChat{ChatID: p.ChatID}
	case *tg.PeerChannel:
		return &tg.InputPeerChannel{ChannelID: p.ChannelID, AccessHash: c.hash()}
	}
	return &tg.InputPeerEmpty{}
}

func (c *fakeChat) dialog() *tg.Dialog {
	d := &tg.Dialog{Peer: c.peer, TopMessage: c.top, UnreadCount: c.unread, Pinned: c.pin > 0}
	if c.archived {
		d.FolderID = 1
	}
	if c.draft != 0 {
		d.Draft = &tg.DraftMessage{Message: "unsent", Date: c.draft}
	}
	return d
}

// fakeKey is a position in the chat list: chats are ordered by date, then by
// message ID, then by chat ID, all descending.
type fakeKey struct {
	date, id int
	peer     int64
}

// after reports whether the position lies strictly after other in the list.
func (k fakeKey) after(other fakeKey) bool {
	if k.date != other.date {
		return k.date < other.date
	}
	if k.id != other.id {
		return k.id < other.id
	}
	return k.peer < other.peer
}

// fakeRow is a row of the chat list: a chat, or the entry of the archive in
// the main list, which stands where the newest archived chat would.
type fakeRow struct {
	chat  *fakeChat
	entry bool
}

// fakeServer answers the requests of list_chats and list_folders.
type fakeServer struct {
	t     *testing.T
	chats []*fakeChat
	// filters are the chat folders of the account.
	filters []tg.DialogFilterClass

	// bumps: a draft and the date the account joined a channel move a chat
	// up the list, as TDLib orders chats locally. Not known for the real
	// server.
	bumps bool
	// pageCap is the most rows the server answers a request with, 0 for no
	// cap of its own.
	pageCap int
	// alwaysSlice: the whole list is answered as a slice too, so that the
	// kind of the answer does not tell the end of the list.
	alwaysSlice bool
	// countExtra is added to the count of a slice; countUnpinned leaves the
	// pinned chats out of it. What the real count includes is not known.
	countExtra    int
	countUnpinned bool
	// archiveEntry: the main list holds an entry for the archive.
	archiveEntry bool

	mu sync.Mutex
	// calls counts the requests by method.
	calls map[string]int
	// dialogRequests are the getDialogs requests, as they went over the wire.
	dialogRequests []*tg.MessagesGetDialogsRequest
}

// newFakeEnv returns an environment whose account fakeAccount is served by
// the fake.
func newFakeEnv(t *testing.T, s *fakeServer) *toolkittest.Env {
	t.Helper()
	s.t = t
	env := toolkittest.New(t, readtools.Register)
	env.Manager.AddAccount(core.AccountInfo{ID: fakeAccount, UserID: fakeSelf, FirstName: "Fake"}, s)
	return env
}

// requests returns how many requests of a method were made, and forgets them.
func (s *fakeServer) requests(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.calls[method]
	delete(s.calls, method)
	return n
}

// reset forgets the requests made so far.
func (s *fakeServer) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls, s.dialogRequests = nil, nil
}

func (s *fakeServer) Invoke(_ context.Context, input bin.Encoder, output bin.Decoder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	var res bin.Encoder
	switch req := input.(type) {
	case *tg.MessagesGetDialogsRequest:
		s.calls["getDialogs"]++
		// What counts is what goes over the wire: a folder ID of 0 is only
		// sent when it was set explicitly.
		var buf bin.Buffer
		var wire tg.MessagesGetDialogsRequest
		if err := req.Encode(&buf); err != nil {
			return err
		}
		if err := wire.Decode(&buf); err != nil {
			return err
		}
		s.dialogRequests = append(s.dialogRequests, &wire)
		res = s.getDialogs(&wire)
	case *tg.MessagesGetPinnedDialogsRequest:
		s.calls["getPinnedDialogs"]++
		res = s.peerDialogs(s.pinned(func(c *fakeChat) bool { return s.listed(c) && c.archived == (req.FolderID == 1) }))
	case *tg.MessagesGetPeerDialogsRequest:
		s.calls["getPeerDialogs"]++
		res = s.getPeerDialogs(req)
	case *tg.MessagesGetDialogFiltersRequest:
		s.calls["getDialogFilters"]++
		res = &tg.MessagesDialogFilters{Filters: s.filters}
	default:
		s.t.Errorf("fake Telegram: unexpected request %T: %+v", input, input)
		return fmt.Errorf("fake Telegram: unexpected request %T", input)
	}
	var buf bin.Buffer
	if err := res.Encode(&buf); err != nil {
		return err
	}
	return output.Decode(&buf)
}

// listed reports whether the chat is in the chat list at all.
func (s *fakeServer) listed(c *fakeChat) bool { return !c.gone && !c.unlisted }

// key is the position of a chat among the chats that are not pinned.
func (s *fakeServer) key(c *fakeChat) fakeKey {
	k := fakeKey{peer: c.id()}
	if c.top != 0 {
		k.date, k.id = c.topDate, c.top
	}
	if s.bumps {
		// TDLib: the order is the date shifted over the message ID, with
		// message ID 0 for the date of a draft or of joining.
		for _, date := range []int{c.draft, c.joined} {
			if date > k.date {
				k.date, k.id = date, 0
			}
		}
	}
	if c.key != 0 {
		k.date, k.id = c.key, 0
	}
	return k
}

// pinned returns the pinned chats that match, in their order.
func (s *fakeServer) pinned(match func(*fakeChat) bool) []*fakeChat {
	var out []*fakeChat
	for _, c := range s.chats {
		if c.pin > 0 && match(c) {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].pin < out[j].pin })
	return out
}

// unpinned returns the rows of the chats that match and are not pinned, in
// the order of the list. With entry, the archive is one of the rows.
func (s *fakeServer) unpinned(match func(*fakeChat) bool, entry bool) []fakeRow {
	var rows []fakeRow
	for _, c := range s.chats {
		if c.pin == 0 && match(c) {
			rows = append(rows, fakeRow{chat: c})
		}
	}
	if entry {
		// The archive stands where its newest chat would.
		var newest *fakeChat
		for _, c := range s.chats {
			if s.listed(c) && c.archived && (newest == nil || s.key(newest).after(s.key(c))) {
				newest = c
			}
		}
		if newest != nil {
			rows = append(rows, fakeRow{chat: newest, entry: true})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return s.key(rows[j].chat).after(s.key(rows[i].chat)) })
	return rows
}

// list returns the chat IDs of the main list (or of the archive) in the
// order of the chat list: what a complete walk through list_chats must
// return. Hidden chats are not part of it.
func (s *fakeServer) list(archived bool) []int64 {
	match := func(c *fakeChat) bool { return s.listed(c) && c.archived == archived }
	var ids []int64
	for _, c := range s.pinned(match) {
		ids = append(ids, c.id())
	}
	for _, r := range s.unpinned(match, false) {
		if !r.chat.hidden {
			ids = append(ids, r.chat.id())
		}
	}
	return ids
}

// inputChatID returns the chat ID an input peer names, 0 for none.
func inputChatID(p tg.InputPeerClass) int64 {
	switch v := p.(type) {
	case *tg.InputPeerSelf:
		return fakeSelf
	case *tg.InputPeerUser:
		return toolkit.PeerID(&tg.PeerUser{UserID: v.UserID})
	case *tg.InputPeerChat:
		return toolkit.PeerID(&tg.PeerChat{ChatID: v.ChatID})
	case *tg.InputPeerChannel:
		return toolkit.PeerID(&tg.PeerChannel{ChannelID: v.ChannelID})
	}
	return 0
}

func (s *fakeServer) getDialogs(req *tg.MessagesGetDialogsRequest) tg.MessagesDialogsClass {
	folder, named := req.GetFolderID()
	_, noPeer := req.OffsetPeer.(*tg.InputPeerEmpty)
	fromTop := noPeer && req.OffsetDate == 0 && req.OffsetID == 0
	if req.Limit < 1 || req.Limit > 100 {
		s.t.Errorf("fake Telegram: getDialogs with limit %d", req.Limit)
	}
	if !fromTop && !req.ExcludePinned {
		s.t.Errorf("fake Telegram: getDialogs with an offset asks for the pinned chats again: %+v", req)
	}
	// Without a peer folder the main list and the archive are listed
	// together.
	match := func(c *fakeChat) bool { return s.listed(c) && (!named || c.archived == (folder == 1)) }

	var rows []fakeRow
	if fromTop && !req.ExcludePinned {
		if named && folder == 1 {
			// As observed: the pinned chats of the main list lead the
			// archive.
			for _, c := range s.pinned(func(c *fakeChat) bool { return s.listed(c) && !c.archived }) {
				rows = append(rows, fakeRow{chat: c})
			}
		}
		for _, c := range s.pinned(match) {
			rows = append(rows, fakeRow{chat: c})
		}
	}
	offset := fakeKey{date: req.OffsetDate, id: req.OffsetID, peer: inputChatID(req.OffsetPeer)}
	for _, r := range s.unpinned(match, s.archiveEntry && named && folder == 0) {
		if fromTop || s.key(r.chat).after(offset) {
			rows = append(rows, r)
		}
	}

	count := s.countExtra
	for _, c := range s.chats {
		if match(c) && !c.hidden && !(s.countUnpinned && c.pin > 0) {
			count++
		}
	}
	limit := req.Limit
	if s.pageCap > 0 && limit > s.pageCap {
		limit = s.pageCap
	}
	page := rows
	if len(page) > limit {
		page = page[:limit]
	}
	var (
		dialogs []tg.DialogClass
		answer  []*fakeChat
	)
	for _, r := range page {
		switch {
		case r.entry:
			dialogs = append(dialogs, &tg.DialogFolder{Folder: tg.Folder{ID: 1, Title: "Archive"}, Peer: r.chat.peer, TopMessage: r.chat.top})
			answer = append(answer, r.chat)
		case !r.chat.hidden:
			dialogs = append(dialogs, r.chat.dialog())
			answer = append(answer, r.chat)
		}
	}
	messages, chats, users := s.describe(answer)
	if fromTop && len(page) == len(rows) && !s.alwaysSlice {
		return &tg.MessagesDialogs{Dialogs: dialogs, Messages: messages, Chats: chats, Users: users}
	}
	return &tg.MessagesDialogsSlice{Count: count, Dialogs: dialogs, Messages: messages, Chats: chats, Users: users}
}

func (s *fakeServer) getPeerDialogs(req *tg.MessagesGetPeerDialogsRequest) *tg.MessagesPeerDialogs {
	if len(req.Peers) == 0 || len(req.Peers) > 100 {
		s.t.Errorf("fake Telegram: getPeerDialogs with %d peers", len(req.Peers))
	}
	var found []*fakeChat
	// The answer is in reverse: nothing promises the order of the request.
	for i := len(req.Peers) - 1; i >= 0; i-- {
		p, ok := req.Peers[i].(*tg.InputDialogPeer)
		if !ok {
			s.t.Errorf("fake Telegram: getPeerDialogs with %T", req.Peers[i])
			continue
		}
		id := inputChatID(p.Peer)
		for _, c := range s.chats {
			if c.id() != id || c.gone {
				continue
			}
			if _, self := p.Peer.(*tg.InputPeerSelf); !self && !sameInput(p.Peer, c.input()) {
				s.t.Errorf("fake Telegram: getPeerDialogs with a wrong access hash: %+v", p.Peer)
				continue
			}
			found = append(found, c)
		}
	}
	return s.peerDialogs(found)
}

func sameInput(a, b tg.InputPeerClass) bool {
	switch v := a.(type) {
	case *tg.InputPeerUser:
		w, ok := b.(*tg.InputPeerUser)
		return ok && *v == *w
	case *tg.InputPeerChat:
		w, ok := b.(*tg.InputPeerChat)
		return ok && *v == *w
	case *tg.InputPeerChannel:
		w, ok := b.(*tg.InputPeerChannel)
		return ok && *v == *w
	}
	return false
}

func (s *fakeServer) peerDialogs(found []*fakeChat) *tg.MessagesPeerDialogs {
	res := &tg.MessagesPeerDialogs{}
	for _, c := range found {
		res.Dialogs = append(res.Dialogs, c.dialog())
	}
	res.Messages, res.Chats, res.Users = s.describe(found)
	return res
}

// describe returns the latest messages and the users and chats of an answer.
func (s *fakeServer) describe(answer []*fakeChat) (messages []tg.MessageClass, chats []tg.ChatClass, users []tg.UserClass) {
	for _, c := range answer {
		if c.top != 0 && !c.noTop {
			messages = append(messages, &tg.Message{ID: c.top, PeerID: c.peer, Date: c.topDate, Message: "text"})
		}
		switch p := c.peer.(type) {
		case *tg.PeerUser:
			users = append(users, &tg.User{
				ID: p.UserID, AccessHash: c.hash(), FirstName: fmt.Sprintf("User %d", p.UserID),
				Self: p.UserID == fakeSelf, Contact: c.contact, Bot: c.bot,
			})
		case *tg.PeerChat:
			chats = append(chats, &tg.Chat{ID: p.ChatID, Title: fmt.Sprintf("Group %d", p.ChatID), ParticipantsCount: 3, Photo: &tg.ChatPhotoEmpty{}})
		case *tg.PeerChannel:
			chats = append(chats, &tg.Channel{
				ID: p.ChannelID, AccessHash: c.hash(), Title: fmt.Sprintf("Channel %d", p.ChannelID),
				Broadcast: !c.megagroup, Megagroup: c.megagroup, Date: c.joined, Photo: &tg.ChatPhotoEmpty{},
			})
		}
	}
	return messages, chats, users
}

// fakeList returns n chats, newest first: users, channels and basic groups in
// turn, the latest message of each 100 seconds older than that of the chat
// before. The account joined the channels long ago.
func fakeList(n int) []*fakeChat {
	chats := make([]*fakeChat, n)
	for i := range chats {
		var c *fakeChat
		switch i % 3 {
		case 0:
			c = fakeUser(int64(1000+i)).at(90000-i, fakeNow-100*i)
		case 1:
			// Message IDs of a channel are its own: they say nothing about
			// the order of chats.
			c = fakeChannel(int64(2000+i)).at(10+(i*37)%400, fakeNow-100*i)
			c.joined = fakeNow - 50_000_000
		default:
			c = fakeGroup(int64(3000+i)).at(90000-i, fakeNow-100*i)
		}
		chats[i] = c
	}
	return chats
}

// walkChats pages through list_chats with the given arguments and page size
// until no next_cursor comes back. It returns the chats of all pages in order
// and the number of calls.
func walkChats(t *testing.T, env *toolkittest.Env, args map[string]any, limit, maxCalls int) (ids []int64, calls int) {
	t.Helper()
	cursor := ""
	for {
		if calls == maxCalls {
			t.Fatalf("limit %d: the list did not end within %d calls (%d chats so far)", limit, maxCalls, len(ids))
		}
		call := map[string]any{"account": fakeAccount, "limit": limit}
		for k, v := range args {
			call[k] = v
		}
		if cursor != "" {
			call["cursor"] = cursor
		}
		var out listChatsOut
		env.Call("list_chats", call).Decode(&out)
		calls++
		if len(out.Chats) > limit {
			t.Fatalf("limit %d: a page of %d chats", limit, len(out.Chats))
		}
		ids = append(ids, chatIDs(out.Chats)...)
		if out.NextCursor == "" {
			return ids, calls
		}
		cursor = out.NextCursor
	}
}

// diffChats describes how a walk differs from the list it should equal: the
// chats that are missing, the ones that came twice, and whether the order
// differs. It returns "" when they are equal.
func diffChats(got, want []int64) string {
	count := map[int64]int{}
	for _, id := range got {
		count[id]++
	}
	var missing, repeated, unknown []int64
	wanted := map[int64]bool{}
	for _, id := range want {
		wanted[id] = true
		if count[id] == 0 {
			missing = append(missing, id)
		}
	}
	for _, id := range got {
		switch {
		case !wanted[id]:
			unknown = append(unknown, id)
		case count[id] > 1:
			repeated = append(repeated, id)
			count[id] = 1
		}
	}
	if len(missing)+len(repeated)+len(unknown) > 0 {
		return fmt.Sprintf("%d chats of %d: missing %v, repeated %v, not of the list %v", len(got), len(want), missing, repeated, unknown)
	}
	for i := range want {
		if got[i] != want[i] {
			return fmt.Sprintf("order differs from chat %d on:\n got  %v\n want %v", i, got, want)
		}
	}
	return ""
}
