package tgcore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// Key prefixes of peers.Manager in its storage (unexported there).
const (
	peerPrefixUsers    = "users_"
	peerPrefixChannels = "channel_"
)

func tdlibUserID(id int64) (r constant.TDLibPeerID) {
	r.User(id)
	return r
}

func tdlibChannelID(id int64) (r constant.TDLibPeerID) {
	r.Channel(id)
	return r
}

// activeUsernames returns the normalized usernames of a user or channel: the
// main one and the active additional (collectible) ones.
func activeUsernames(main string, list []tg.Username) []string {
	out := make([]string, 0, 1+len(list))
	if main != "" {
		out = append(out, peers.NormalizeUsername(main))
	}
	for _, u := range list {
		if u.Active && u.Username != "" {
			out = append(out, peers.NormalizeUsername(u.Username))
		}
	}
	return out
}

// peerHasUsername reports whether the peer currently owns the normalized
// username.
func peerHasUsername(p peers.Peer, name string) bool {
	var names []string
	switch p := p.(type) {
	case peers.User:
		raw := p.Raw()
		names = activeUsernames(raw.Username, raw.Usernames)
	case peers.Channel:
		raw := p.Raw()
		names = activeUsernames(raw.Username, raw.Usernames)
	}
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

const findChatHint = "Call list_chats or search_chats to find the chat and use the chat ID from the result, " +
	"or refer to the chat by its @username."

// resolve resolves a parsed chat reference. Errors that the caller can fix by
// choosing another reference are plain sentences for the LLM; Telegram errors
// such as FLOOD_WAIT are returned as they are.
func (rt *runtime) resolve(ctx context.Context, ref peerRef) (peers.Peer, error) {
	switch ref.kind {
	case refSelf:
		return rt.peers.Self(ctx)
	case refID:
		return rt.resolveID(ctx, ref.id)
	case refPhone:
		p, err := rt.peers.ResolvePhone(ctx, ref.phone)
		var notFound *peers.PhoneNotFoundError
		if errors.As(err, &notFound) {
			// The number is not repeated: it is personal data, and the text of
			// a failed tool call is kept in the audit log.
			return nil, errors.New("No contact has this phone number. Only contacts can be found by " +
				"phone number: use the @username or the chat ID instead.")
		}
		if err != nil {
			return nil, err
		}
		return p, nil
	case refUsername:
		return rt.resolveUsername(ctx, ref.username)
	}
	return nil, errors.New("The chat reference is not supported. " + refFormats)
}

// resolveID resolves a chat ID in the TDLib format. Users and channels need
// an access hash, which is only known for peers the account has seen.
func (rt *runtime) resolveID(ctx context.Context, id constant.TDLibPeerID) (peers.Peer, error) {
	unknown := fmt.Errorf("Chat %d is not known to this account yet. %s", int64(id), findChatHint)
	switch {
	case id.IsUser():
		if self, ok := rt.acc.selfUser(); (!ok || self.ID != id.ToPlain()) && !rt.store.hasAccessHash(peerPrefixUsers, id.ToPlain()) {
			return nil, unknown
		}
	case id.IsChannel():
		if !rt.store.hasAccessHash(peerPrefixChannels, id.ToPlain()) {
			return nil, unknown
		}
	}
	p, err := rt.peers.ResolveTDLibID(ctx, id)
	if err == nil {
		return p, nil
	}
	var notFound *peers.PeerNotFoundError
	if errors.As(err, &notFound) || tgerr.Is(err,
		tg.ErrUserIDInvalid, tg.ErrChannelInvalid, tg.ErrChannelPrivate, tg.ErrChatIDInvalid, tg.ErrPeerIDInvalid) {
		return nil, fmt.Errorf("Chat %d cannot be opened: it does not exist or this account has no access to it. %s",
			int64(id), findChatHint)
	}
	if _, isRPC := tgerr.As(err); !isRPC && ctx.Err() == nil && !errors.Is(err, core.ErrNotReady) {
		// gotd reports e.g. a group this account was removed from as an
		// "unexpected type" error, which says nothing to the caller.
		return nil, fmt.Errorf("Chat %d cannot be opened (%v). %s", int64(id), err, findChatHint)
	}
	return nil, err
}

// resolveUsername resolves a lower-case username. contacts.resolveUsername is
// one of the most strictly rate-limited methods, so it is the last resort
// after the persistent index and the in-memory cache of the peer manager.
func (rt *runtime) resolveUsername(ctx context.Context, name string) (peers.Peer, error) {
	key := peers.NormalizeUsername(name)
	now := time.Now()
	if id, ok := rt.store.findUsername(key, now); ok {
		// The peer is loaded by ID, which is cheap, and must still own the name.
		if p, err := rt.peers.ResolveTDLibID(ctx, id); err == nil && peerHasUsername(p, key) {
			return p, nil
		}
	}
	p, err := rt.peers.ResolveDomain(ctx, name)
	if err != nil {
		if tgerr.Is(err, "USERNAME_NOT_OCCUPIED", "USERNAME_INVALID") {
			return nil, fmt.Errorf("No user, group or channel has the username @%s. Check the spelling, "+
				"or call search_chats to find the chat by its name.", name)
		}
		var notFound *peers.PeerNotFoundError
		if errors.As(err, &notFound) {
			return nil, fmt.Errorf("The username @%s could not be resolved to a chat. %s", name, findChatHint)
		}
		return nil, err
	}
	rt.store.saveUsername(key, p.TDLibPeerID(), now)
	return p, nil
}

// cachedResolver is the peer resolver of the message sender: it resolves
// usernames through the caches before asking Telegram.
type cachedResolver struct {
	rt *runtime
}

// ResolveDomain implements peer.Resolver.
func (r cachedResolver) ResolveDomain(ctx context.Context, domain string) (tg.InputPeerClass, error) {
	p, err := r.rt.resolveUsername(ctx, strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "@")))
	if err != nil {
		return nil, err
	}
	return p.InputPeer(), nil
}

// ResolvePhone implements peer.Resolver.
func (r cachedResolver) ResolvePhone(ctx context.Context, phone string) (tg.InputPeerClass, error) {
	p, err := r.rt.peers.ResolvePhone(ctx, phone)
	if err != nil {
		return nil, err
	}
	return p.InputPeer(), nil
}
