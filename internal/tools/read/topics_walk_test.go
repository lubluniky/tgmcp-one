package readtools_test

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
	readtools "github.com/lubluniky/tgmcp-one/internal/tools/read"
)

// fakeForum answers messages.getForumTopics the way the real server does for
// a forum with some pinned topics among others:
//
//   - without an offset: every pinned topic, in the order they were pinned,
//     then the "limit" most recent topics that are not among them — so more
//     than "limit" topics;
//   - with an offset: the next "limit" topics by the date of their latest
//     message, pinned ones included, each at the place of its date.
type fakeForum struct {
	t      *testing.T
	topics []*tg.ForumTopic
	// dates maps the latest message of a topic to its date.
	dates map[int]int
	// limits are the limits of the requests made.
	limits []int
}

func (f *fakeForum) add(id, date int, pinned bool) {
	if f.dates == nil {
		f.dates = map[int]int{}
	}
	top := id * 10
	f.dates[top] = date
	f.topics = append(f.topics, &tg.ForumTopic{
		ID: id, Peer: &tg.PeerChannel{ChannelID: 800}, Title: fmt.Sprintf("topic %d", id),
		Pinned: pinned, Date: 1600000000 + id, TopMessage: top, FromID: &tg.PeerUser{UserID: 100},
	})
}

func (f *fakeForum) Invoke(_ context.Context, input bin.Encoder, output bin.Decoder) error {
	req, ok := input.(*tg.MessagesGetForumTopicsRequest)
	if !ok {
		f.t.Errorf("fake forum: unexpected request %T", input)
		return fmt.Errorf("fake forum: unexpected request %T", input)
	}
	f.limits = append(f.limits, req.Limit)
	byDate := slices.Clone(f.topics)
	sort.SliceStable(byDate, func(i, j int) bool { return f.dates[byDate[i].TopMessage] > f.dates[byDate[j].TopMessage] })

	var answer []*tg.ForumTopic
	if req.OffsetDate == 0 && req.OffsetID == 0 && req.OffsetTopic == 0 {
		for _, topic := range f.topics {
			if topic.Pinned {
				answer = append(answer, topic)
			}
		}
		for _, topic := range byDate[:min(req.Limit, len(byDate))] {
			if !topic.Pinned {
				answer = append(answer, topic)
			}
		}
	} else {
		for _, topic := range byDate {
			date := f.dates[topic.TopMessage]
			if date < req.OffsetDate || (date == req.OffsetDate && topic.TopMessage < req.OffsetID) {
				answer = append(answer, topic)
			}
			if len(answer) == req.Limit {
				break
			}
		}
	}
	res := &tg.MessagesForumTopics{Count: len(f.topics), Users: allUsers, Chats: allChats}
	for _, topic := range answer {
		res.Topics = append(res.Topics, topic)
		res.Messages = append(res.Messages, text(topic.TopMessage, &tg.PeerChannel{ChannelID: 800}, 100, f.dates[topic.TopMessage], "m"))
	}
	var buf bin.Buffer
	if err := res.Encode(&buf); err != nil {
		return err
	}
	return output.Decode(&buf)
}

// Every topic is listed exactly once whatever the page size, no page is
// longer than "limit", and the pinned topics come first.
func TestListTopicsWalk(t *testing.T) {
	type topicsOut struct {
		Topics     []readtools.Topic `json:"topics"`
		NextCursor string            `json:"next_cursor"`
	}
	forums := map[string]func(f *fakeForum){
		"pinned topics among the others": func(f *fakeForum) {
			// Pinned topics 3, 1 and 7 (in that order), with dates spread
			// over the list: one is the most recent topic, one the oldest.
			f.add(3, 1700000950, true)
			f.add(1, 1700000100, true)
			f.add(7, 1700000500, true)
			for id := 10; id < 30; id++ {
				f.add(id, 1700000000+id*37%900, false)
			}
		},
		"only pinned topics": func(f *fakeForum) {
			for id := 1; id <= 5; id++ {
				f.add(id, 1700000000+id, true)
			}
		},
		"no pinned topics": func(f *fakeForum) {
			for id := 1; id <= 12; id++ {
				f.add(id, 1700000000+id, false)
			}
		},
		"the most recent topics are all pinned": func(f *fakeForum) {
			for id := 1; id <= 5; id++ {
				f.add(id, 1700009000+id, true)
			}
			for id := 10; id < 18; id++ {
				f.add(id, 1700000000+id, false)
			}
		},
	}
	for name, build := range forums {
		for limit := 1; limit <= 9; limit++ {
			t.Run(fmt.Sprintf("%s/limit %d", name, limit), func(t *testing.T) {
				forum := &fakeForum{t: t}
				build(forum)
				env := toolkittest.New(t, readtools.Register)
				acc := env.Manager.AddAccount(core.AccountInfo{ID: "forum", UserID: 1, FirstName: "Fake"}, forum)
				env.SeedAccount(acc, allUsers, allChats)

				var got []int
				cursor := ""
				for call := 0; ; call++ {
					if call > 200 {
						t.Fatalf("the list does not end: %v", got)
					}
					args := map[string]any{"account": "forum", "chat": forumID, "limit": limit}
					if cursor != "" {
						args["cursor"] = cursor
					}
					var out topicsOut
					env.Call("list_topics", args).Decode(&out)
					if len(out.Topics) > limit {
						t.Fatalf("a page of %d topics, limit %d", len(out.Topics), limit)
					}
					for _, topic := range out.Topics {
						got = append(got, topic.ID)
					}
					if cursor = out.NextCursor; cursor == "" {
						break
					}
				}

				// Pinned topics first, in their order; then by date.
				var want []int
				for _, topic := range forum.topics {
					if topic.Pinned {
						want = append(want, topic.ID)
					}
				}
				rest := slices.Clone(forum.topics)
				sort.SliceStable(rest, func(i, j int) bool { return forum.dates[rest[i].TopMessage] > forum.dates[rest[j].TopMessage] })
				for _, topic := range rest {
					if !topic.Pinned {
						want = append(want, topic.ID)
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("topics = %v\n   want %v", got, want)
				}
				for _, l := range forum.limits {
					if l > 100 {
						t.Errorf("a request asked for %d topics", l)
					}
				}
			})
		}
	}
}

// A cursor that counts from the top cannot carry an offset as well.
func TestListTopicsRejectsTamperedCursor(t *testing.T) {
	env := newEnv(t)
	for _, cursor := range []string{
		"eyJzIjotMX0",                // {"s":-1}
		"eyJzIjo1MDB9",               // {"s":500}
		"eyJzIjoyLCJkIjoxLCJ0IjozfQ", // {"s":2,"d":1,"t":3}
	} {
		env.Call("list_topics", map[string]any{"chat": forumID, "cursor": cursor}).RequireError("cursor is invalid")
	}
}
