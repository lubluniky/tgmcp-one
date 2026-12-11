package tgcore

import (
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

// clientGoroutines returns the stacks of goroutines that belong to this
// package or to a gotd client. The fake Telegram server and the test itself
// are not counted.
func clientGoroutines() []string {
	buf := make([]byte, 1<<22)
	buf = buf[:goruntime.Stack(buf, true)]
	var out []string
	for _, stack := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(stack, "testing.tRunner") || strings.Contains(stack, "newFakeTelegram") ||
			strings.Contains(stack, "tgtest") {
			continue
		}
		for _, marker := range []string{
			"internal/tgcore.", "td/telegram.", "td/telegram/", "td/mtproto.", "td/pool.", "td/rpc.",
			"contrib/middleware/", "go.etcd.io/bbolt",
		} {
			if strings.Contains(stack, marker) {
				out = append(out, stack)
				break
			}
		}
	}
	return out
}

func TestCloseLeavesNoGoroutines(t *testing.T) {
	env := newTestEnv(t)
	env.start()
	ctx := testCtx(t)

	// Every kind of background work: a signed-in account with updates, a
	// login waiting for a code, a QR flow, and a subscriber.
	ready := env.signIn("15550000001", testUser(1001, "15550000001"))
	eventually(t, "the updates manager to start", func() bool { return env.tg.count("updates.getState") > 0 })
	waiting, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	require.Equal(t, core.LoginStepStart, waiting.Step, waiting.Error)
	qr, err := env.m.LoginBegin(ctx, "")
	require.NoError(t, err)
	qr, err = env.m.LoginStartQR(ctx, qr.AccountID)
	require.NoError(t, err)
	require.Equal(t, core.LoginStepQR, qr.Step, qr.Error)
	events, cancel := env.m.Subscribe()
	defer cancel()
	require.NotEmpty(t, clientGoroutines())

	start := time.Now()
	require.NoError(t, env.m.Close())
	require.Less(t, time.Since(start), closeTimeout, "Close is bounded")
	for range events {
	}

	var left []string
	eventually(t, "the goroutines of the clients to stop", func() bool {
		left = clientGoroutines()
		if len(left) > 0 && time.Since(start) > 10*time.Second {
			t.Fatalf("%d goroutines left after Close:\n\n%s", len(left), strings.Join(left, "\n\n"))
		}
		return len(left) == 0
	})

	// The databases are closed: the files can be opened again at once.
	kv, err := openKV(env.paths.PeersDB(ready), discardLog())
	require.NoError(t, err)
	require.NoError(t, kv.close())
}
