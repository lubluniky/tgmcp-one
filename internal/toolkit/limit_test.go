package toolkit

import (
	"context"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/core"
)

// TestConcurrentCallsPerTokenAreBounded checks that one access token cannot
// keep more than MaxConcurrentCalls calls in progress, that the refusal says
// nothing was done, and that another token is not affected.
func TestConcurrentCallsPerTokenAreBounded(t *testing.T) {
	log, err := audit.New("")
	require.NoError(t, err)
	reg := NewRegistry(Deps{Audit: log})

	type in struct{}
	type out struct {
		OK bool `json:"ok"`
	}
	started := make(chan struct{}, MaxConcurrentCalls*2)
	release := make(chan struct{})
	// A sending tool: its errors are normally reported as "outcome unknown".
	Register(reg, Spec{Name: "slow_send", Description: "blocks until released", Class: core.ClassWrite},
		func(ctx context.Context, _ *Call, _ in) (out, error) {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return out{OK: true}, nil
		})

	session := func(p Principal) *mcp.ClientSession {
		server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		reg.Install(server, p)
		st, ct := mcp.NewInMemoryTransports()
		_, err := server.Connect(context.Background(), st, nil)
		require.NoError(t, err)
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(context.Background(), ct, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = cs.Close() })
		return cs
	}
	call := func(cs *mcp.ClientSession) *mcp.CallToolResult {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "slow_send", Arguments: map[string]any{}})
		require.NoError(t, err)
		return res
	}

	busy := session(Principal{TokenID: "tok-a", Name: "a", Access: core.AccessFull})
	other := session(Principal{TokenID: "tok-b", Name: "b", Access: core.AccessFull})

	var wg sync.WaitGroup
	results := make(chan *mcp.CallToolResult, MaxConcurrentCalls)
	for range MaxConcurrentCalls {
		wg.Go(func() { results <- call(busy) })
	}
	for range MaxConcurrentCalls {
		<-started
	}

	// The token is at its limit: one more call is refused at once.
	refused := call(busy)
	require.True(t, refused.IsError)
	text := refused.Content[0].(*mcp.TextContent).Text
	require.Contains(t, text, "BUSY")
	require.Contains(t, text, "Nothing was done")
	require.NotContains(t, text, "may have", "a refused call did nothing: it must not be reported as an uncertain outcome")

	// Another token still gets through.
	otherDone := make(chan *mcp.CallToolResult, 1)
	go func() { otherDone <- call(other) }()
	<-started

	close(release)
	wg.Wait()
	close(results)
	for res := range results {
		require.False(t, res.IsError)
	}
	require.False(t, (<-otherDone).IsError)

	// The slots are free again.
	require.False(t, call(busy).IsError)

	var refusals int
	for _, e := range log.Recent(100) {
		if !e.OK {
			refusals++
			require.Equal(t, "tok-a", e.TokenID)
		}
	}
	require.Equal(t, 1, refusals, "the refusal is audited")
}
