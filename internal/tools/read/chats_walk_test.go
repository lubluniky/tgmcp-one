package readtools_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/toolkit"
)

// A dialog the server orders by something no field tells, like the ones the
// real server was seen to misplace: latest message long ago, no draft, joined
// long ago, a channel ID above 10^12. It stands where a chat with a message
// at date key would.
func oddChat(channelID int64, key int) *fakeChat {
	c := fakeChannel(channelID).at(77, fakeNow-31_000_000)
	c.joined = fakeNow - 40_000_000
	c.key = key
	return c
}

// oddChannelID and the IDs right above it are the channels of oddChat: above
// 10^12, past the IDs of ordinary channels (constant.MaxTDLibChannelID), in
// the range gotd counts as monoforums. Any value of that range would do.
const oddChannelID int64 = 1_200_000_000_000

// walkCase is a chat list to walk through with every page size.
type walkCase struct {
	name  string
	build func() *fakeServer
	// slow: the server answers with so few chats per request that a page
	// takes several requests; only the outcome is checked, not the cost.
	slow bool
	// dated: the list has drafts or channels joined after their latest
	// message. Whether the real server orders chats by those dates is not
	// known, so the list is walked both ways.
	dated bool
}

var walkCases = []walkCase{
	{name: "plain list", build: func() *fakeServer {
		return &fakeServer{chats: fakeList(47)}
	}},
	{name: "pinned chats with old messages", build: func() *fakeServer {
		chats := fakeList(47)
		// Pinned chats are ordered by hand: the date of one says nothing
		// about the list below.
		chats[40].pin, chats[12].pin, chats[30].pin = 1, 2, 3
		return &fakeServer{chats: chats}
	}},
	{name: "a chat ordered by a hidden key", build: func() *fakeServer {
		return &fakeServer{chats: append(fakeList(47), oddChat(oddChannelID, fakeNow-450))}
	}},
	{name: "two chats ordered by hidden keys, next to each other", build: func() *fakeServer {
		return &fakeServer{chats: append(fakeList(47), oddChat(oddChannelID, fakeNow-1250), oddChat(oddChannelID+1, fakeNow-1260))}
	}},
	{name: "chats ordered by hidden keys all over the list", build: func() *fakeServer {
		chats := fakeList(47)
		chats[3].pin = 1
		for i := 0; i < 9; i++ {
			chats = append(chats, oddChat(oddChannelID+int64(i), fakeNow-50-500*i))
		}
		return &fakeServer{chats: chats}
	}},
	{name: "a chat ordered by a hidden key is the last of the list", build: func() *fakeServer {
		return &fakeServer{chats: append(fakeList(47), oddChat(oddChannelID, fakeNow-100*47))}
	}},
	{name: "the whole list is answered as a slice", build: func() *fakeServer {
		chats := append(fakeList(47), oddChat(oddChannelID, fakeNow-100*47), oddChat(oddChannelID+1, fakeNow-2050))
		chats[5].pin = 1
		return &fakeServer{chats: chats, alwaysSlice: true, countExtra: 1}
	}},
	{name: "a chat with a draft", dated: true, build: func() *fakeServer {
		chats := fakeList(47)
		// Latest message long ago, a draft written between the messages of
		// chats 6 and 7.
		chats[33].draft = fakeNow - 650
		chats[20].draft = chats[20].topDate - 5
		return &fakeServer{chats: chats}
	}},
	{name: "a draft in the newest chat", dated: true, build: func() *fakeServer {
		chats := fakeList(47)
		chats[0].draft = fakeNow + 500
		chats[1].draft = fakeNow + 400
		return &fakeServer{chats: chats}
	}},
	{name: "a channel joined recently, with old messages", dated: true, build: func() *fakeServer {
		chats := fakeList(47)
		chats[34].joined = fakeNow - 850
		chats[46].joined = fakeNow - 10
		return &fakeServer{chats: chats}
	}},
	{name: "chats whose latest message is not sent along", dated: true, build: func() *fakeServer {
		chats := fakeList(47)
		// A user, a group and a channel; for the channel the date of
		// joining is still known.
		chats[9].noTop, chats[11].noTop, chats[13].noTop = true, true, true
		chats[21].noTop, chats[22].noTop, chats[23].noTop, chats[24].noTop = true, true, true, true
		chats[46].noTop = true
		return &fakeServer{chats: chats}
	}},
	{name: "chats without messages", build: func() *fakeServer {
		chats := fakeList(47)
		// A chat whose history was cleared: nothing dates it, so it is the
		// last of the list.
		chats = append(chats, fakeUser(5001), fakeUser(5002), fakeGroup(5003))
		return &fakeServer{chats: chats}
	}},
	{name: "latest messages of the same second", build: func() *fakeServer {
		chats := fakeList(47)
		for i := 10; i < 22; i++ {
			chats[i].topDate = fakeNow - 1000
		}
		chats = append(chats, oddChat(oddChannelID, fakeNow-1000))
		return &fakeServer{chats: chats}
	}},
	{name: "the archive entry in the main list", build: func() *fakeServer {
		chats := append(fakeList(47), oddChat(oddChannelID, fakeNow-2250))
		chats[2].pin = 1
		chats[22].archived = true
		chats[40].archived = true
		return &fakeServer{chats: chats, archiveEntry: true, alwaysSlice: true}
	}},
	{name: "everything at once", dated: true, build: func() *fakeServer {
		chats := fakeList(60)
		chats[50].pin, chats[7].pin = 1, 2
		chats[33].draft = fakeNow - 650
		chats[34].joined = fakeNow - 850
		chats[9].noTop, chats[21].noTop, chats[22].noTop = true, true, true
		for i := 40; i < 46; i++ {
			chats[i].topDate = fakeNow - 4000
		}
		chats = append(chats,
			oddChat(oddChannelID, fakeNow-450), oddChat(oddChannelID+1, fakeNow-1250), oddChat(oddChannelID+2, fakeNow-1260),
			oddChat(oddChannelID+3, fakeNow-100*60), fakeUser(5001))
		return &fakeServer{chats: chats, alwaysSlice: true}
	}},
	{name: "the server answers with at most 20 chats", slow: true, build: func() *fakeServer {
		chats := append(fakeList(70), oddChat(oddChannelID, fakeNow-1850), oddChat(oddChannelID+1, fakeNow-3950))
		return &fakeServer{chats: chats, pageCap: 20, alwaysSlice: true}
	}},
	{name: "the server answers with at most 3 chats", slow: true, build: func() *fakeServer {
		chats := append(fakeList(30), oddChat(oddChannelID, fakeNow-450), oddChat(oddChannelID+1, fakeNow-1250))
		chats[4].pin = 1
		return &fakeServer{chats: chats, pageCap: 3, alwaysSlice: true}
	}},
}

// A walk through the chat list returns every chat exactly once and in the
// order of the list, whatever the page size and wherever the page boundaries
// fall: also on a chat the server orders by a key of its own.
func TestListChatsWalk(t *testing.T) {
	for _, tc := range walkCases {
		// Whether the real server orders chats by drafts and join dates is
		// not known: the walk must be exact both ways. Without such dates
		// in the list the two are the same.
		for _, bumps := range []bool{false, true} {
			if bumps && !tc.dated {
				continue
			}
			t.Run(fmt.Sprintf("%s/bumps=%v", tc.name, bumps), func(t *testing.T) {
				// Every case has a server of its own.
				t.Parallel()
				s := tc.build()
				s.bumps = bumps
				env := newFakeEnv(t, s)
				want := s.list(false)
				for limit := 1; limit <= 30; limit++ {
					got, calls := walkChats(t, env, nil, limit, 4*len(want)+10)
					requests := s.requests("getDialogs")
					if diff := diffChats(got, want); diff != "" {
						t.Errorf("limit %d: %s", limit, diff)
						continue
					}
					if tc.slow {
						continue
					}
					// A page costs one request, the end of the list at most
					// two more; a call that could not fill its page is rare.
					pages := (len(want) + limit - 1) / limit
					if calls > pages+2 || requests > calls+pages/2+3 {
						t.Errorf("limit %d: %d calls and %d requests for %d chats (%d full pages)", limit, calls, requests, len(want), pages)
					}
				}
			})
		}
	}
}

// Long lists, read with large pages: an answer holds 100 chats at most, and
// the chats the server leaves out of an answer make answers come back short
// in the middle of the list. A short answer must never be taken for the end.
func TestListChatsWalkLongList(t *testing.T) {
	build := func() *fakeServer {
		chats := fakeList(330)
		chats[3].pin, chats[200].pin = 1, 2
		chats = append(chats, oddChat(oddChannelID, fakeNow-9950), oddChat(oddChannelID+1, fakeNow-20050), oddChat(oddChannelID+2, fakeNow-100*330))
		return &fakeServer{chats: chats, alwaysSlice: true}
	}
	hide := func(s *fakeServer, rows ...int) *fakeServer {
		for _, i := range rows {
			s.chats[i].hidden = true
		}
		return s
	}
	run := func(lo, hi int) []int {
		var rows []int
		for i := lo; i < hi; i++ {
			rows = append(rows, i)
		}
		return rows
	}
	cases := map[string]func() *fakeServer{
		"nothing left out": build,
		"chats left out here and there": func() *fakeServer {
			var rows []int
			for i := 9; i < 330; i += 7 {
				rows = append(rows, i)
			}
			return hide(build(), rows...)
		},
		"runs of chats left out": func() *fakeServer {
			s := hide(build(), run(28, 37)...)
			hide(s, run(60, 71)...)
			hide(s, run(95, 104)...)
			hide(s, run(131, 175)...)
			hide(s, run(301, 330)...)
			return s
		},
		"the server answers with at most 40 chats": func() *fakeServer {
			s := hide(build(), run(100, 108)...)
			s.pageCap = 40
			return s
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := build()
			env := newFakeEnv(t, s)
			want := s.list(false)
			for _, limit := range []int{1, 5, 13, 30, 64, 90, 95, 96, 100} {
				got, calls := walkChats(t, env, nil, limit, 4*len(want)+10)
				requests := s.requests("getDialogs")
				if diff := diffChats(got, want); diff != "" {
					t.Errorf("limit %d: %s", limit, diff)
					continue
				}
				// A call makes three requests at most; it needs them
				// all only when answers come back short.
				if requests > 3*calls || (s.pageCap == 0 && requests > 2*calls+3) {
					t.Errorf("limit %d: %d requests in %d calls", limit, requests, calls)
				}
			}
			// Filters are applied by the tool to full batches.
			var channels, unread []int64
			for i, c := range s.chats {
				c.unread = i % 4
			}
			for _, id := range want {
				for _, c := range s.chats {
					if c.id() != id {
						continue
					}
					if _, ok := c.peer.(*tg.PeerChannel); ok {
						channels = append(channels, id)
					}
					if c.unread > 0 {
						unread = append(unread, id)
					}
				}
			}
			for _, limit := range []int{7, 100} {
				got, _ := walkChats(t, env, map[string]any{"type": "channel"}, limit, 4*len(want)+10)
				if diff := diffChats(got, channels); diff != "" {
					t.Errorf("channels, limit %d: %s", limit, diff)
				}
				got, _ = walkChats(t, env, map[string]any{"unread_only": true}, limit, 4*len(want)+10)
				if diff := diffChats(got, unread); diff != "" {
					t.Errorf("unread chats, limit %d: %s", limit, diff)
				}
			}
		})
	}
}

// Today a page that ends on a chat with no dated message anchors on an
// earlier chat; the chats in between must not come again on the next page.
func TestListChatsDoesNotRepeatChatsPassedOverByTheCursor(t *testing.T) {
	chats := fakeList(30)
	// Private chats, so that nothing but the latest message could date them;
	// the messages of two neighbours are not sent along.
	chats[5], chats[6] = fakeUser(7005).at(89995, fakeNow-500), fakeUser(7006).at(89994, fakeNow-600)
	chats[5].noTop, chats[6].noTop = true, true
	s := &fakeServer{chats: chats}
	env := newFakeEnv(t, s)
	want := s.list(false)

	var first, second listChatsOut
	env.Call("list_chats", map[string]any{"account": fakeAccount, "limit": 7}).Decode(&first)
	if got := chatIDs(first.Chats); !slices.Equal(got, want[:7]) || first.NextCursor == "" {
		t.Fatalf("first page = %v (cursor %q), want %v", got, first.NextCursor, want[:7])
	}
	env.Call("list_chats", map[string]any{"account": fakeAccount, "limit": 7, "cursor": first.NextCursor}).Decode(&second)
	if got := chatIDs(second.Chats); !slices.Equal(got, want[7:14]) {
		t.Errorf("second page = %v, want %v: the page starts after the last chat of the first", got, want[7:14])
	}
}

// The date a chat is ordered by is the newest of its latest message, its
// draft and, for a channel, the date of joining: when the server orders
// chats like that, such a chat is the position the next page starts after,
// with message ID 0 unless the latest message is the newest of the three.
func TestListChatsOffsetOfDraftsAndJoinDates(t *testing.T) {
	type offset struct {
		date, id int
		peer     int64
	}
	for name, tc := range map[string]struct {
		change func(c *fakeChat)
		want   func(c *fakeChat) offset
	}{
		"latest message": {
			change: func(c *fakeChat) {},
			want:   func(c *fakeChat) offset { return offset{c.topDate, c.top, c.id()} },
		},
		"draft newer than the latest message": {
			change: func(c *fakeChat) { c.topDate, c.draft = fakeNow-90_000, fakeNow-650 },
			want:   func(c *fakeChat) offset { return offset{fakeNow - 650, 0, c.id()} },
		},
		"draft older than the latest message": {
			change: func(c *fakeChat) { c.draft = c.topDate - 3000 },
			want:   func(c *fakeChat) offset { return offset{c.topDate, c.top, c.id()} },
		},
		"channel joined after its latest message": {
			change: func(c *fakeChat) { c.topDate, c.joined = fakeNow-90_000, fakeNow-650 },
			want:   func(c *fakeChat) offset { return offset{fakeNow - 650, 0, c.id()} },
		},
		"latest message not sent along, joined date known": {
			change: func(c *fakeChat) { c.noTop, c.topDate, c.joined = true, fakeNow-90_000, fakeNow-650 },
			want:   func(c *fakeChat) offset { return offset{fakeNow - 650, 0, c.id()} },
		},
	} {
		t.Run(name, func(t *testing.T) {
			chats := fakeList(30)
			// Chat 7 is a channel; it is the last of a page of 8 chats.
			c := chats[7]
			tc.change(c)
			s := &fakeServer{chats: chats, bumps: true}
			if want := s.list(false); want[7] != c.id() {
				t.Fatalf("the chat is not the 8th of the list: %v", want)
			}
			env := newFakeEnv(t, s)
			var first listChatsOut
			env.Call("list_chats", map[string]any{"account": fakeAccount, "limit": 8}).Decode(&first)
			env.Call("list_chats", map[string]any{"account": fakeAccount, "limit": 8, "cursor": first.NextCursor}).RequireOK()
			if len(s.dialogRequests) != 2 {
				t.Fatalf("%d getDialogs requests, want 2", len(s.dialogRequests))
			}
			req, want := s.dialogRequests[1], tc.want(c)
			got := offset{req.OffsetDate, req.OffsetID, inputChatID(req.OffsetPeer)}
			if got != want || !req.ExcludePinned {
				t.Errorf("offset of the second page = %+v (exclude_pinned %v), want %+v", got, req.ExcludePinned, want)
			}
			if peer, ok := req.OffsetPeer.(*tg.InputPeerChannel); !ok || peer.AccessHash != c.hash() {
				t.Errorf("offset peer = %+v, want the channel with its access hash", req.OffsetPeer)
			}
		})
	}
}

// The archive lists the chats of the archive only, its own pinned chats
// first: asked for the archive with pinned chats, Telegram answers with the
// pinned chats of the main list in front.
func TestListChatsArchive(t *testing.T) {
	build := func() *fakeServer {
		chats := fakeList(40)
		// Eight pinned chats in the main list.
		for i := 0; i < 8; i++ {
			chats[3+4*i].pin = i + 1
		}
		for _, i := range []int{1, 5, 9, 12, 13, 20, 21, 22, 30, 33, 37, 38} {
			chats[i].archived = true
		}
		chats[30].pin, chats[9].pin, chats[37].pin = 1, 2, 3
		return &fakeServer{chats: chats}
	}

	t.Run("only the chats of the archive", func(t *testing.T) {
		s := build()
		env := newFakeEnv(t, s)
		want := s.list(true)
		if len(want) != 12 || want[0] != s.chats[30].id() || want[1] != s.chats[9].id() || want[2] != s.chats[37].id() {
			t.Fatalf("archive of the fake = %v", want)
		}
		var out listChatsOut
		env.Call("list_chats", map[string]any{"account": fakeAccount, "archived": true, "limit": 40}).Decode(&out)
		if diff := diffChats(chatIDs(out.Chats), want); diff != "" {
			t.Fatalf("archive: %s", diff)
		}
		if out.NextCursor != "" {
			t.Error("the whole archive has a next_cursor")
		}
		for i, chat := range out.Chats {
			if !chat.Archived || chat.Pinned != (i < 3) {
				t.Errorf("chat %d (%d): archived %v, pinned %v", i, chat.Chat.ID, chat.Archived, chat.Pinned)
			}
		}
	})

	for name, change := range map[string]func(s *fakeServer){
		"whole list in one answer": func(s *fakeServer) {},
		"answered as slices":       func(s *fakeServer) { s.alwaysSlice = true },
		// Were the pinned chats counted as chats of the answer, the list
		// would be taken for complete two chats early.
		"the count leaves out pinned chats": func(s *fakeServer) { s.alwaysSlice, s.countUnpinned, s.pageCap = true, true, 7 },
		"short answers":                     func(s *fakeServer) { s.alwaysSlice, s.pageCap = true, 4 },
		"a chat ordered by a hidden key": func(s *fakeServer) {
			odd := oddChat(oddChannelID, fakeNow-1250)
			odd.archived = true
			s.chats = append(s.chats, odd)
			s.alwaysSlice = true
		},
		"no pinned chats in the archive": func(s *fakeServer) {
			for _, c := range s.chats {
				if c.archived {
					c.pin = 0
				}
			}
		},
		"only pinned chats in the archive": func(s *fakeServer) {
			for _, c := range s.chats {
				if c.archived && c.pin == 0 {
					c.archived = false
				}
			}
		},
	} {
		t.Run("walk/"+name, func(t *testing.T) {
			t.Parallel()
			s := build()
			change(s)
			env := newFakeEnv(t, s)
			want := s.list(true)
			for limit := 1; limit <= 15; limit++ {
				got, _ := walkChats(t, env, map[string]any{"archived": true}, limit, 4*len(want)+10)
				if diff := diffChats(got, want); diff != "" {
					t.Errorf("limit %d: %s", limit, diff)
				}
			}
			// With a filter too.
			var users []int64
			for _, id := range want {
				if id > 0 {
					users = append(users, id)
				}
			}
			for _, limit := range []int{1, 2, 30} {
				got, _ := walkChats(t, env, map[string]any{"archived": true, "type": "user"}, limit, 4*len(want)+10)
				if diff := diffChats(got, users); diff != "" {
					t.Errorf("users, limit %d: %s", limit, diff)
				}
			}
		})
	}

	// The main list is requested as before: with its pinned chats, in one
	// request.
	t.Run("main list", func(t *testing.T) {
		s := build()
		env := newFakeEnv(t, s)
		want := s.list(false)
		for _, limit := range []int{1, 3, 8, 9, 30} {
			got, _ := walkChats(t, env, nil, limit, 4*len(want)+10)
			if diff := diffChats(got, want); diff != "" {
				t.Errorf("limit %d: %s", limit, diff)
			}
		}
		if n := s.requests("getPinnedDialogs"); n != 0 {
			t.Errorf("%d getPinnedDialogs requests for the main list", n)
		}
	})
}

// The archive is asked for without pinned chats, its own pinned chats are
// fetched apart, and a chat of another list that comes anyway is dropped.
func TestListChatsArchiveRequests(t *testing.T) {
	env := newEnv(t)
	env.Mock.ExpectCall(&tg.MessagesGetPinnedDialogsRequest{FolderID: 1}).ThenResult(&tg.MessagesPeerDialogs{
		// The group is pinned in the main list: not a chat of the archive.
		Dialogs:  []tg.DialogClass{pinned(archived(botDialog)), pinned(groupDialog)},
		Messages: dialogMessages, Chats: allChats, Users: allUsers,
	})
	expect(t, env.Mock, func(req *tg.MessagesGetDialogsRequest) {
		if folder, set := req.GetFolderID(); !set || folder != 1 || !req.ExcludePinned || req.OffsetDate != 0 {
			t.Errorf("unexpected request: %+v", req)
		}
	}).ThenResult(&tg.MessagesDialogs{
		Dialogs:  []tg.DialogClass{aliceDialog, archived(newsDialog)},
		Messages: dialogMessages, Chats: allChats, Users: allUsers,
	})
	var out listChatsOut
	env.Call("list_chats", map[string]any{"archived": true}).Decode(&out)
	if got := chatIDs(out.Chats); len(got) != 2 || got[0] != 300 || got[1] != -1000000000700 {
		t.Fatalf("archive = %v, want the pinned bot and the channel", got)
	}
	if !out.Chats[0].Pinned || out.Chats[1].Pinned || out.NextCursor != "" {
		t.Errorf("pinned %v, %v; cursor %q", out.Chats[0].Pinned, out.Chats[1].Pinned, out.NextCursor)
	}
	// The pinned chat has its preview: the answers were merged.
	if p := out.Chats[0].LastMessage; p == nil || p.Text != "/start" {
		t.Errorf("preview of the pinned chat = %+v", p)
	}
}

// folderEnv is a chat list with folders:
//
//	28: seven chats named explicitly (two of them pinned in the folder) and
//	    no rules by kind; none of the chats is near the top of the chat list.
//	29: the same, as a shared folder.
//	30: groups by rule, plus three chats named explicitly.
//	31: nothing but rules.
func folderEnv(t *testing.T) (*fakeServer, map[string]*fakeChat) {
	t.Helper()
	chats := fakeList(260)
	for i, c := range chats {
		c.unread = i % 3
	}
	named := map[string]*fakeChat{
		"self":    fakeUser(fakeSelf).at(80001, fakeNow-1_000_300),
		"user":    fakeUser(6001).at(80002, fakeNow-1_000_100),
		"bot":     fakeUser(6002).at(80003, fakeNow-1_000_700),
		"group":   fakeGroup(6003).at(80004, fakeNow-1_000_500),
		"channel": fakeChannel(6004).at(15, fakeNow-1_000_200),
		"super":   fakeChannel(6005).at(16, fakeNow-1_000_600),
		"old":     fakeChannel(6006).at(17, fakeNow-1_000_400),
		"deleted": fakeUser(6007).at(80005, fakeNow-1_000_000),
	}
	named["bot"].bot = true
	named["super"].megagroup = true
	named["user"].unread, named["super"].unread, named["old"].unread = 2, 1, 4
	named["old"].archived = true
	named["deleted"].gone = true
	for _, c := range named {
		// They lie far below anything a test reads from the chat list.
		c.unlisted = true
		chats = append(chats, c)
	}
	peers := func(names ...string) []tg.InputPeerClass {
		var out []tg.InputPeerClass
		for _, name := range names {
			if name == "self" {
				out = append(out, &tg.InputPeerSelf{})
				continue
			}
			out = append(out, named[name].input())
		}
		return out
	}
	s := &fakeServer{chats: chats, alwaysSlice: true}
	// Groups 3002 and 3005 of the chat list are named by folder 30 too, and
	// its rule would take them as well.
	inList := []tg.InputPeerClass{chats[5].input(), chats[2].input(), chats[1].input()}
	s.filters = []tg.DialogFilterClass{
		&tg.DialogFilterDefault{},
		&tg.DialogFilter{
			ID: 28, Title: tg.TextWithEntities{Text: "Picked"},
			PinnedPeers:  peers("old", "group"),
			IncludePeers: peers("user", "deleted", "self", "bot", "channel", "super", "group"),
		},
		&tg.DialogFilterChatlist{
			ID: 29, Title: tg.TextWithEntities{Text: "Shared"},
			PinnedPeers:  peers("old", "group"),
			IncludePeers: peers("user", "deleted", "self", "bot", "channel", "super"),
		},
		&tg.DialogFilter{ID: 30, Title: tg.TextWithEntities{Text: "Groups"}, Groups: true, IncludePeers: inList},
		&tg.DialogFilter{ID: 31, Title: tg.TextWithEntities{Text: "Channels"}, Broadcasts: true},
	}
	return s, named
}

// A folder names chats explicitly: they are fetched directly instead of
// being looked for in the chat list, where they may lie thousands of chats
// deep.
func TestListChatsFolderExplicitChats(t *testing.T) {
	s, named := folderEnv(t)
	env := newFakeEnv(t, s)
	ids := func(names ...string) []int64 {
		out := make([]int64, len(names))
		for i, name := range names {
			out[i] = named[name].id()
		}
		return out
	}
	// The pinned chats in the order of the folder, then the others by
	// latest activity, newest first; the deleted chat is not there.
	want := ids("old", "group", "user", "channel", "self", "super", "bot")

	for _, folder := range []int{28, 29} {
		t.Run(fmt.Sprintf("folder %d", folder), func(t *testing.T) {
			s.reset()
			var out listChatsOut
			env.Call("list_chats", map[string]any{"account": fakeAccount, "folder": folder, "limit": 10}).Decode(&out)
			if got := chatIDs(out.Chats); !slices.Equal(got, want) {
				t.Fatalf("chats = %v, want %v", got, want)
			}
			if out.NextCursor != "" {
				t.Error("a folder of explicit chats only has a next_cursor after its last chat")
			}
			if n := s.requests("getDialogs"); n != 0 {
				t.Errorf("%d getDialogs requests: the chat list was scanned", n)
			}
			if n := s.requests("getPeerDialogs"); n != 1 {
				t.Errorf("%d getPeerDialogs requests, want 1", n)
			}
			// The chats are described like those of the chat list.
			if c := out.Chats[0]; !c.Archived || c.UnreadCount != 4 || c.LastMessage == nil || c.LastMessage.ID != 17 || c.Chat.Type != "channel" {
				t.Errorf("first chat = %+v (%+v, %+v)", c, c.Chat, c.LastMessage)
			}
			if c := out.Chats[4]; !c.Chat.IsSelf {
				t.Errorf("Saved Messages = %+v", c.Chat)
			}

			for limit := 1; limit <= 8; limit++ {
				got, calls := walkChats(t, env, map[string]any{"folder": folder}, limit, 20)
				if diff := diffChats(got, want); diff != "" {
					t.Errorf("limit %d: %s", limit, diff)
				}
				if pages := (len(want) + limit - 1) / limit; calls > pages {
					t.Errorf("limit %d: %d calls for %d pages", limit, calls, pages)
				}
			}
			if n := s.requests("getDialogs"); n != 0 {
				t.Errorf("%d getDialogs requests: the chat list was scanned", n)
			}

			// The filters of the tool apply to the explicit chats too.
			for _, tc := range []struct {
				args map[string]any
				want []int64
			}{
				{map[string]any{"type": "channel"}, ids("old", "channel")},
				{map[string]any{"type": "group"}, ids("group", "super")},
				{map[string]any{"type": "private"}, ids("user", "self", "bot")},
				{map[string]any{"type": "bot"}, ids("bot")},
				{map[string]any{"unread_only": true}, ids("old", "user", "super")},
				{map[string]any{"unread_only": true, "type": "private"}, ids("user")},
				{map[string]any{"archived": true}, ids("old")},
				{map[string]any{"archived": true, "unread_only": true}, ids("old")},
				{map[string]any{"archived": true, "type": "supergroup"}, nil},
				{map[string]any{"unread_only": true, "type": "channels"}, ids("old")},
			} {
				call := map[string]any{"folder": folder}
				for k, v := range tc.args {
					call[k] = v
				}
				for _, limit := range []int{1, 2, 30} {
					got, _ := walkChats(t, env, call, limit, 20)
					if diff := diffChats(got, tc.want); diff != "" {
						t.Errorf("%v, limit %d: %s", tc.args, limit, diff)
					}
				}
			}
		})
	}
}

// A folder with rules by kind lists its explicit chats first and then the
// chats of the chat list its rules take, none of them twice.
func TestListChatsFolderExplicitChatsThenRules(t *testing.T) {
	s, _ := folderEnv(t)
	env := newFakeEnv(t, s)
	// Explicit: by latest activity. Then every other group of the chat list.
	want := []int64{s.chats[1].id(), s.chats[2].id(), s.chats[5].id()}
	for _, id := range s.list(false) {
		if id < 0 && id > -1_000_000_000_000 && !slices.Contains(want, id) {
			want = append(want, id)
		}
	}
	if len(want) != 3+86-2 {
		t.Fatalf("%d chats expected in the folder", len(want))
	}
	for _, limit := range []int{1, 2, 3, 4, 5, 7, 10, 25, 30, 86, 87, 88, 100} {
		got, _ := walkChats(t, env, map[string]any{"folder": 30}, limit, 400)
		if diff := diffChats(got, want); diff != "" {
			t.Errorf("limit %d: %s", limit, diff)
		}
	}
	// The explicit chats are fetched once per call while they are listed,
	// and not at all once the listing went on to the chat list.
	var first, second listChatsOut
	s.reset()
	env.Call("list_chats", map[string]any{"account": fakeAccount, "folder": 30, "limit": 3}).Decode(&first)
	if got := chatIDs(first.Chats); !slices.Equal(got, want[:3]) || first.NextCursor == "" {
		t.Fatalf("first page = %v, cursor %q", got, first.NextCursor)
	}
	if peer, dialogs := s.requests("getPeerDialogs"), s.requests("getDialogs"); peer != 1 || dialogs != 0 {
		t.Errorf("first page: %d getPeerDialogs and %d getDialogs requests, want 1 and 0", peer, dialogs)
	}
	env.Call("list_chats", map[string]any{"account": fakeAccount, "folder": 30, "limit": 3, "cursor": first.NextCursor}).Decode(&second)
	if got := chatIDs(second.Chats); !slices.Equal(got, want[3:6]) {
		t.Fatalf("second page = %v, want %v", got, want[3:6])
	}
	if peer := s.requests("getPeerDialogs"); peer != 0 {
		t.Errorf("second page: %d getPeerDialogs requests, want none", peer)
	}

	// With the filters of the tool.
	var unread []int64
	for _, id := range want {
		for _, c := range s.chats {
			if c.id() == id && c.unread > 0 {
				unread = append(unread, id)
			}
		}
	}
	for _, limit := range []int{1, 6, 30} {
		got, _ := walkChats(t, env, map[string]any{"folder": 30, "unread_only": true}, limit, 400)
		if diff := diffChats(got, unread); diff != "" {
			t.Errorf("unread, limit %d: %s", limit, diff)
		}
	}

	// A folder of rules only is read from the chat list, as before.
	s.reset()
	var channels []int64
	for _, id := range s.list(false) {
		if id < -1_000_000_000_000 {
			channels = append(channels, id)
		}
	}
	for _, limit := range []int{1, 30, 100} {
		got, _ := walkChats(t, env, map[string]any{"folder": 31}, limit, 400)
		if diff := diffChats(got, channels); diff != "" {
			t.Errorf("folder of rules, limit %d: %s", limit, diff)
		}
	}
	if n := s.requests("getPeerDialogs"); n != 0 {
		t.Errorf("%d getPeerDialogs requests for a folder without explicit chats", n)
	}
}

// A folder may name more chats than one request can ask for.
func TestListChatsFolderWithManyExplicitChats(t *testing.T) {
	chats := fakeList(230)
	var peers []tg.InputPeerClass
	for _, c := range chats {
		c.unlisted = true
		peers = append(peers, c.input())
	}
	s := &fakeServer{chats: chats, filters: []tg.DialogFilterClass{
		&tg.DialogFilter{ID: 5, Title: tg.TextWithEntities{Text: "Big"}, PinnedPeers: peers[100:104], IncludePeers: peers},
	}}
	env := newFakeEnv(t, s)
	want := []int64{chats[100].id(), chats[101].id(), chats[102].id(), chats[103].id()}
	for i, c := range chats {
		if i < 100 || i > 103 {
			want = append(want, c.id())
		}
	}
	for _, limit := range []int{1, 3, 4, 5, 30, 99, 100} {
		got, calls := walkChats(t, env, map[string]any{"folder": 5}, limit, 400)
		if diff := diffChats(got, want); diff != "" {
			t.Errorf("limit %d: %s", limit, diff)
		}
		if requests := s.requests("getPeerDialogs"); requests > 3*calls {
			t.Errorf("limit %d: %d getPeerDialogs requests in %d calls", limit, requests, calls)
		}
	}
	if n := s.requests("getDialogs"); n != 0 {
		t.Errorf("%d getDialogs requests", n)
	}
}

// The cursor of list_chats is input from the caller: every field is checked.
func TestListChatsRejectsTamperedCursorFields(t *testing.T) {
	s, _ := folderEnv(t)
	env := newFakeEnv(t, s)
	for name, tc := range map[string]struct {
		cursor any
		args   map[string]any
	}{
		"phase of a folder without a folder":   {cursor: map[string]any{"f": "x"}},
		"scan phase without a folder":          {cursor: map[string]any{"f": "s", "s": 1}},
		"unknown phase":                        {cursor: map[string]any{"f": "zz"}, args: map[string]any{"folder": 28}},
		"cursor of the chat list for a folder": {cursor: map[string]any{"s": 2}, args: map[string]any{"folder": 28}},
		"negative skip in a folder":            {cursor: map[string]any{"f": "x", "s": -1}, args: map[string]any{"folder": 28}},
		"skip with an offset, too large":       {cursor: map[string]any{"s": 100, "d": fakeNow, "i": 5, "k": "u", "p": 1000}},
		"skip with an offset, negative":        {cursor: map[string]any{"s": -3, "d": fakeNow, "i": 5, "k": "u", "p": 1000}},
		"skip beyond the archive":              {cursor: map[string]any{"s": 100}, args: map[string]any{"archived": true}},
		"negative date":                        {cursor: map[string]any{"d": -5, "k": "u", "p": 1000}},
		"negative message ID":                  {cursor: map[string]any{"d": fakeNow, "i": -5, "k": "u", "p": 1000}},
		"unknown kind of peer":                 {cursor: map[string]any{"d": fakeNow, "i": 5, "k": "q", "p": 1000}},
		"offset without a peer":                {cursor: map[string]any{"d": fakeNow, "i": 5}},
		"unknown field":                        {cursor: map[string]any{"zz": 1}},
	} {
		args := map[string]any{"account": fakeAccount, "cursor": toolkit.EncodeCursor(tc.cursor)}
		for k, v := range tc.args {
			args[k] = v
		}
		if res := env.Call("list_chats", args); !res.IsError || !strings.Contains(res.Text, "next_cursor") {
			t.Errorf("%s: the cursor was accepted, or the error does not say what to do: %s%s", name, res.Text, res.JSON)
		}
	}
	// A skip with a date offset in range is a cursor the tool makes itself.
	env.Call("list_chats", map[string]any{
		"account": fakeAccount,
		"cursor":  toolkit.EncodeCursor(map[string]any{"s": 99, "d": fakeNow - 1000, "i": 89990, "k": "u", "p": 1009}),
	}).RequireOK()
}
