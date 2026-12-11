package tgcore

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/contrib/middleware/ratelimit"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// Request policy of an account. Telegram does not publish limits for user
// accounts; these values stay well below what official apps do.
const (
	// floodMaxWait is the longest FLOOD_WAIT that is slept transparently.
	// Longer waits are returned to the caller, so that an LLM is told how
	// long to wait instead of hanging.
	floodMaxWait = 30 * time.Second
	// floodMaxRetries limits retries of one request after flood waits.
	floodMaxRetries = 3
	// floodTick is how often the flood waiter sends the requests queued in
	// it. The waiter wakes up on every tick, idle or not, and every request
	// waits for the next one: the library's 1ms is a thousand wake-ups per
	// second per account for nothing, while a long tick slows file
	// transfers, whose parts pass the waiter one after another. 20ms adds
	// 10ms per request on average, small next to a round trip to Telegram.
	floodTick = 20 * time.Millisecond
	// requestRate and requestBurst limit the request rate of an account.
	requestRate  = 6 // per second
	requestBurst = 12
)

type directKey struct{}

// withDirect marks the requests of an interactive login: they skip the
// flood-wait and rate-limit middleware, so a FLOOD_WAIT is returned to the
// user at once instead of being slept on or queued.
func withDirect(ctx context.Context) context.Context {
	return context.WithValue(ctx, directKey{}, true)
}

func isDirect(ctx context.Context) bool {
	direct, _ := ctx.Value(directKey{}).(bool)
	return direct
}

// floodMiddleware waits out short flood waits, except for direct requests. A
// flood wait that is returned to the caller blocks the method in gate until
// it is over.
type floodMiddleware struct {
	waiter *floodwait.Waiter
	// gate may be nil: nothing is blocked then.
	gate *floodGate
}

// floodGate remembers until when Telegram refuses a method. The flood waiter
// returns a wait that is too long (or repeated too often) to the caller, and
// nothing in it stops the caller, typically an LLM, from sending the same
// method again at once. Telegram answers such a request with another flood
// wait and counts it against the account, so it is answered here instead,
// with the time that is left.
type floodGate struct {
	mu sync.Mutex
	// until maps the type ID of a method to the end of its flood wait.
	until map[uint32]time.Time
	// now is the clock, a variable for tests.
	now func() time.Time
}

func newFloodGate() *floodGate {
	return &floodGate{until: map[uint32]time.Time{}, now: time.Now}
}

// methodID returns the type ID of the request inside invokeWith* wrappers.
func methodID(input bin.Encoder) (uint32, bool) {
	t, ok := unwrapQuery(input).(interface{ TypeID() uint32 })
	if !ok {
		return 0, false
	}
	return t.TypeID(), true
}

// blocked returns the flood wait error of a method that Telegram still
// refuses, nil if it may be sent.
func (g *floodGate) blocked(id uint32) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	until, ok := g.until[id]
	if !ok {
		return nil
	}
	left := until.Sub(g.now())
	if left <= 0 {
		delete(g.until, id)
		return nil
	}
	seconds := int((left + time.Second - 1) / time.Second)
	return tgerr.New(420, tgerr.ErrFloodWait+"_"+strconv.Itoa(seconds))
}

// block records a flood wait of a method that was returned to the caller.
func (g *floodGate) block(id uint32, wait time.Duration) {
	until := g.now().Add(wait)
	g.mu.Lock()
	defer g.mu.Unlock()
	if until.After(g.until[id]) {
		g.until[id] = until
	}
}

func newFloodWaiter() *floodwait.Waiter {
	return floodwait.NewWaiter().WithMaxWait(floodMaxWait).WithMaxRetries(floodMaxRetries).WithTick(floodTick)
}

// Handle implements telegram.Middleware.
func (m floodMiddleware) Handle(next tg.Invoker) telegram.InvokeFunc {
	waited := m.waiter.Handle(next)
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		if isDirect(ctx) {
			return next.Invoke(ctx, input, output)
		}
		id, known := methodID(input)
		known = known && m.gate != nil
		if known {
			if err := m.gate.blocked(id); err != nil {
				return err
			}
		}
		err := waited(ctx, input, output)
		if known {
			// Only FLOOD_WAIT and FLOOD_PREMIUM_WAIT: they limit the method,
			// other waits (e.g. SLOWMODE_WAIT) one chat.
			if wait, ok := tgerr.AsFloodWait(err); ok && wait > 0 {
				m.gate.block(id, wait)
			}
		}
		return err
	}
}

// rateMiddleware limits the request rate. File parts are exempt: transfers
// are paced by the uploader and the downloader, and one file is hundreds of
// requests.
type rateMiddleware struct {
	limiter *ratelimit.RateLimiter
}

func newRateMiddleware() rateMiddleware {
	return rateMiddleware{limiter: ratelimit.New(rate.Limit(requestRate), requestBurst)}
}

// Handle implements telegram.Middleware.
func (m rateMiddleware) Handle(next tg.Invoker) telegram.InvokeFunc {
	limited := m.limiter.Handle(next)
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		if isDirect(ctx) || isFileTransfer(input) {
			return next.Invoke(ctx, input, output)
		}
		return limited(ctx, input, output)
	}
}

// unwrapQuery returns the request inside invokeWith* wrappers.
func unwrapQuery(input bin.Encoder) bin.Encoder {
	for range 8 {
		w, ok := input.(interface{ GetQuery() bin.Object })
		if !ok {
			break
		}
		q := w.GetQuery()
		if q == nil {
			break
		}
		input = q
	}
	return input
}

func isFileTransfer(input bin.Encoder) bool {
	switch unwrapQuery(input).(type) {
	case *tg.UploadGetFileRequest, *tg.UploadGetCDNFileRequest, *tg.UploadGetWebFileRequest,
		*tg.UploadSaveFilePartRequest, *tg.UploadSaveBigFilePartRequest:
		return true
	}
	return false
}

// harvestMiddleware feeds the users and chats found in API responses to sink.
type harvestMiddleware struct {
	sink func(ctx context.Context, users []tg.UserClass, chats []tg.ChatClass)
}

// Handle implements telegram.Middleware.
func (m harvestMiddleware) Handle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		if err := next.Invoke(ctx, input, output); err != nil {
			return err
		}
		if users, chats := entitiesOf(output); len(users) > 0 || len(chats) > 0 {
			m.sink(ctx, users, chats)
		}
		return nil
	}
}

// entitiesOf extracts the users and chats that came with an API response.
//
// The generated client decodes responses into *tg.XxxBox wrappers around the
// class interface, into vectors, or into plain structs, so the response is
// unwrapped before looking for the GetUsers / GetChats accessors.
func entitiesOf(output any) (users []tg.UserClass, chats []tg.ChatClass) {
	v := unwrapBox(output)
	switch r := v.(type) {
	case *tg.UserClassVector:
		return r.Elems, nil
	case *tg.User:
		return []tg.UserClass{r}, nil
	}
	if g, ok := v.(interface{ GetUsers() []tg.UserClass }); ok {
		users = g.GetUsers()
	}
	if g, ok := v.(interface{ GetChats() []tg.ChatClass }); ok {
		chats = g.GetChats()
	}
	if g, ok := v.(interface{ GetUser() tg.UserClass }); ok && len(users) == 0 {
		if u := g.GetUser(); u != nil {
			users = []tg.UserClass{u}
		}
	}
	return users, chats
}

// unwrapBox returns the value held by a generated *tg.XxxBox: a struct with
// a single interface field. Anything else is returned as it is.
func unwrapBox(output any) any {
	rv := reflect.ValueOf(output)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return output
	}
	el := rv.Elem()
	if el.Kind() != reflect.Struct || el.NumField() != 1 || !strings.HasSuffix(el.Type().Name(), "Box") {
		return output
	}
	field := el.Field(0)
	if field.Kind() != reflect.Interface || field.IsNil() {
		return output
	}
	return field.Interface()
}
