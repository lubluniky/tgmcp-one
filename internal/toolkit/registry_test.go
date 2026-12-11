package toolkit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

type probeIn struct {
	toolkit.AccountArg
	Chat string `json:"chat,omitempty" jsonschema:"Chat to act on."`
}

type probeOut struct {
	Account string   `json:"account"`
	Items   []string `json:"items,omitempty"`
}

// registerProbes adds one tool per class; each resolves the account and
// reports its ID.
func registerProbes(r *toolkit.Registry) {
	for name, class := range map[string]core.ToolClass{
		"probe_read":    core.ClassRead,
		"probe_write":   core.ClassWrite,
		"probe_destroy": core.ClassDestructive,
	} {
		toolkit.Register(r, toolkit.Spec{Name: name, Title: name, Description: "Test tool.", Class: class},
			func(ctx context.Context, c *toolkit.Call, in probeIn) (probeOut, error) {
				acc, err := c.Account(in.Account)
				if err != nil {
					return probeOut{}, err
				}
				if in.Chat != "" {
					if _, err := c.Peer(ctx, acc, in.Chat); err != nil {
						return probeOut{}, err
					}
				}
				return probeOut{Account: acc.ID()}, nil
			})
	}
}

func principal(access core.Access, accounts ...string) toolkit.Principal {
	return toolkit.Principal{TokenID: "tok1", Name: "test token", Access: access, Accounts: accounts}
}

func TestInstallHidesToolsAboveAccessLevel(t *testing.T) {
	env := toolkittest.New(t, registerProbes)
	for access, want := range map[core.Access][]string{
		core.AccessRead:  {"probe_read"},
		core.AccessWrite: {"probe_read", "probe_write"},
		core.AccessFull:  {"probe_destroy", "probe_read", "probe_write"},
		"bogus":          nil,
	} {
		got := env.Tools(principal(access))
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("access %q sees %v, want %v", access, got, want)
		}
	}
}

func TestToolDefinition(t *testing.T) {
	env := toolkittest.New(t, registerProbes)
	for _, tool := range env.ToolDefinitions(toolkittest.LocalPrincipal()) {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var in struct {
			Properties           map[string]struct{ Description string } `json:"properties"`
			Required             []string                                `json:"required"`
			AdditionalProperties any                                     `json:"additionalProperties"`
		}
		if err := json.Unmarshal(schema, &in); err != nil {
			t.Fatal(err)
		}
		// The embedded AccountArg is flattened into an optional top-level
		// "account" property with a description.
		if in.Properties["account"].Description == "" || in.Properties["chat"].Description == "" {
			t.Errorf("%s: properties lack descriptions: %s", tool.Name, schema)
		}
		if len(in.Required) != 0 {
			t.Errorf("%s: required = %v, want none", tool.Name, in.Required)
		}
		if in.AdditionalProperties != false {
			t.Errorf("%s: additional properties are allowed: %s", tool.Name, schema)
		}

		ann := tool.Annotations
		if ann == nil || ann.DestructiveHint == nil {
			t.Fatalf("%s: no annotations", tool.Name)
		}
		if got, want := ann.ReadOnlyHint, tool.Name == "probe_read"; got != want {
			t.Errorf("%s: readOnlyHint = %v", tool.Name, got)
		}
		if got, want := *ann.DestructiveHint, tool.Name == "probe_destroy"; got != want {
			t.Errorf("%s: destructiveHint = %v", tool.Name, got)
		}
	}
}

func TestUnknownArgumentIsRejected(t *testing.T) {
	env := toolkittest.New(t, registerProbes)
	env.Call("probe_read", `{"acount":"main"}`).RequireError("acount")
}

func TestAccountScope(t *testing.T) {
	env := toolkittest.New(t, registerProbes)
	env.AddAccount(core.AccountInfo{ID: "work", Label: "work", UserID: 2})
	env.AddAccount(core.AccountInfo{ID: "third", UserID: 3})

	call := func(p toolkit.Principal, account string) *toolkittest.Result {
		return env.CallAs(p, "probe_read", map[string]any{"account": account})
	}
	accountOf := func(r *toolkittest.Result) string {
		t.Helper()
		var out probeOut
		r.Decode(&out)
		return out.Account
	}

	// Unscoped token: default account, or any account by reference.
	if got := accountOf(call(principal(core.AccessRead), "")); got != "main" {
		t.Errorf("default account = %q, want main", got)
	}
	if got := accountOf(call(principal(core.AccessRead), "work")); got != "work" {
		t.Errorf("account by label = %q, want work", got)
	}

	// A token scoped to one account that is not the default: it is used when
	// no account is named, and the others look as if they did not exist.
	scoped := principal(core.AccessRead, "work")
	if got := accountOf(call(scoped, "")); got != "work" {
		t.Errorf("default account of a scoped token = %q, want work", got)
	}
	msg := call(scoped, "main").RequireError("ACCOUNT_NOT_FOUND")
	if strings.Contains(msg, "not allowed") {
		t.Errorf("error reveals that the account exists: %s", msg)
	}

	// Scoped to several accounts including the default: the default wins.
	if got := accountOf(call(principal(core.AccessRead, "work", "main"), "")); got != "main" {
		t.Errorf("default account = %q, want main", got)
	}
	// Scoped to several accounts without the default: the caller must choose.
	call(principal(core.AccessRead, "work", "third"), "").RequireError("account", "list_accounts")
}

func TestReadOnlyAccount(t *testing.T) {
	env := toolkittest.New(t, registerProbes)
	env.Account.Update(func(info *core.AccountInfo) { info.ReadOnly = true })

	env.Call("probe_read", nil).RequireOK()
	env.Call("probe_write", nil).RequireError("read-only", "probe_write")
	env.Call("probe_destroy", nil).RequireError("read-only")
}

func TestAccountNotReady(t *testing.T) {
	env := toolkittest.New(t, registerProbes)
	env.Account.Update(func(info *core.AccountInfo) { info.State = core.StateAuthRequired })
	env.Call("probe_read", nil).RequireError("ACCOUNT_NOT_READY", "sign in")
}

func TestAuditEntries(t *testing.T) {
	env := toolkittest.New(t, registerProbes)
	env.Seed([]tg.UserClass{&tg.User{ID: 42, AccessHash: 1, FirstName: "Alice"}}, nil)

	env.CallAs(principal(core.AccessWrite), "probe_write", map[string]any{"chat": "42"}).RequireOK()
	env.Account.Update(func(info *core.AccountInfo) { info.ReadOnly = true })
	env.CallAs(principal(core.AccessWrite), "probe_write", nil).RequireError("read-only")

	entries := env.Audit.Recent(10)
	if len(entries) != 2 {
		t.Fatalf("got %d audit entries, want 2", len(entries))
	}
	failed, ok := entries[0], entries[1]
	if !ok.OK || ok.Tool != "probe_write" || ok.Class != "write" || ok.Token != "test token" ||
		ok.TokenID != "tok1" || ok.Account != "main" || ok.Target != "42" || ok.Error != "" {
		t.Errorf("unexpected entry of the successful call: %+v", ok)
	}
	if failed.OK || failed.Account != "main" || !strings.Contains(failed.Error, "read-only") {
		t.Errorf("unexpected entry of the failed call: %+v", failed)
	}
	if ok.Time.IsZero() || ok.Time.Location() != time.UTC {
		t.Errorf("entry time %v is not a UTC timestamp", ok.Time)
	}
}

func TestHandlerOutcomes(t *testing.T) {
	type in struct {
		Mode string `json:"mode" jsonschema:"What the tool does."`
	}
	type out struct {
		Path string `json:"path,omitempty"`
		// Rows and Extra have no omitempty on purpose: a nil slice and a nil
		// pointer must still pass the validation of the output schema.
		Rows  []string  `json:"rows"`
		Extra *probeOut `json:"extra"`
	}
	image := []byte{0xff, 0xd8, 0xff, 0x00, 0x01}
	register := func(r *toolkit.Registry) {
		toolkit.Register(r, toolkit.Spec{
			Name: "outcome", Description: "Test tool.", Class: core.ClassRead, Timeout: 50 * time.Millisecond,
		}, func(ctx context.Context, c *toolkit.Call, in in) (out, error) {
			switch in.Mode {
			case "image":
				if err := c.AttachImage("image/jpeg", image); err != nil {
					return out{}, err
				}
				return out{Path: "photo.jpg"}, nil
			case "too_big":
				return out{}, c.AttachImage("image/jpeg", make([]byte, toolkit.MaxImageBytes+1))
			case "panic":
				panic("boom")
			case "hang":
				<-ctx.Done()
				return out{}, ctx.Err()
			case "flood":
				return out{}, tgerr.New(420, "FLOOD_WAIT_30")
			}
			return out{}, nil
		})
	}
	env := toolkittest.New(t, register)
	call := func(mode string) *toolkittest.Result {
		return env.Call("outcome", map[string]any{"mode": mode})
	}

	t.Run("plain output", func(t *testing.T) {
		res := call("")
		res.RequireOK()
		if string(res.JSON) != res.Text {
			t.Errorf("text content %q differs from structured output %q", res.Text, res.JSON)
		}
	})
	t.Run("image attachment keeps the JSON text first", func(t *testing.T) {
		res := call("image")
		var got out
		res.Decode(&got)
		if got.Path != "photo.jpg" {
			t.Errorf("structured output = %+v", got)
		}
		if !strings.Contains(res.Text, `"path":"photo.jpg"`) {
			t.Errorf("first text block = %q, want the JSON output", res.Text)
		}
		images := res.Images()
		if len(images) != 1 || images[0].MIMEType != "image/jpeg" || !bytes.Equal(images[0].Data, image) {
			t.Errorf("unexpected images: %+v", images)
		}
	})
	t.Run("oversized image", func(t *testing.T) {
		call("too_big").RequireError("exceeds the limit")
	})
	t.Run("panic becomes an error", func(t *testing.T) {
		msg := call("panic").RequireError("internal error")
		if strings.Contains(msg, "boom") {
			t.Errorf("panic value leaked to the caller: %s", msg)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		call("hang").RequireError("TIMEOUT")
	})
	t.Run("telegram error is translated", func(t *testing.T) {
		call("flood").RequireError("FLOOD_WAIT", "30 seconds")
	})

	entries := env.Audit.Recent(10)
	if len(entries) != 6 {
		t.Fatalf("got %d audit entries, want 6", len(entries))
	}
	if entries[1].OK || !strings.Contains(entries[1].Error, "TIMEOUT") {
		t.Errorf("the timed out call was audited as %+v", entries[1])
	}
}

func TestRegisterRejectsBadSpecs(t *testing.T) {
	handler := func(context.Context, *toolkit.Call, probeIn) (probeOut, error) { return probeOut{}, nil }
	valid := toolkit.Spec{Name: "tool", Description: "Test tool.", Class: core.ClassRead}
	for name, spec := range map[string]toolkit.Spec{
		"no name":        {Description: "x", Class: core.ClassRead},
		"no description": {Name: "tool2", Class: core.ClassRead},
		"bad class":      {Name: "tool2", Description: "x", Class: "admin"},
		"duplicate":      valid,
	} {
		t.Run(name, func(t *testing.T) {
			r := toolkit.NewRegistry(toolkit.Deps{})
			toolkit.Register(r, valid, handler)
			defer func() {
				if recover() == nil {
					t.Error("Register did not panic")
				}
			}()
			toolkit.Register(r, spec, handler)
		})
	}
}

// A scoped token must not learn about, or reach, accounts outside its scope
// through the ways the manager matches account references.
func TestAccountScopeIsNotWidenedByReferences(t *testing.T) {
	env := toolkittest.New(t, registerProbes)
	env.AddAccount(core.AccountInfo{ID: "work", UserID: 2})
	// Another account labeled like the ID of "work": the reference "work" is
	// ambiguous for the manager.
	env.AddAccount(core.AccountInfo{ID: "third", Label: "work", UserID: 3})
	// An account labeled like the ID of an account that no longer exists.
	env.AddAccount(core.AccountInfo{ID: "fourth", Label: "gone", UserID: 4})

	call := func(p toolkit.Principal, account string) *toolkittest.Result {
		return env.CallAs(p, "probe_read", map[string]any{"account": account})
	}
	// "Matches several accounts" would reveal the account "third".
	msg := call(principal(core.AccessRead, "work"), "work").RequireError("ACCOUNT_NOT_FOUND")
	if strings.Contains(msg, "several") || strings.Contains(msg, "AMBIGUOUS") {
		t.Errorf("error reveals another account: %s", msg)
	}
	// An unscoped token still gets the precise error.
	call(principal(core.AccessRead), "work").RequireError("ACCOUNT_AMBIGUOUS")

	// A token whose only account was removed must not fall through to an
	// account that is merely labeled like the removed account's ID.
	res := call(principal(core.AccessRead, "gone"), "")
	res.RequireError("ACCOUNT_NOT_FOUND")
	if entries := env.Audit.Recent(1); len(entries) != 1 || entries[0].Account != "" {
		t.Errorf("the call acted on an account outside of the scope: %+v", entries)
	}
}

// After a timeout, a cancellation or an internal error of Telegram nobody
// knows whether a request was carried out. A tool that changes something and
// is not safe to repeat must not tell the model to try again: that sends a
// message twice.
func TestUncertainOutcomeOfNonIdempotentTools(t *testing.T) {
	type in struct {
		Mode string `json:"mode" jsonschema:"What the tool does."`
	}
	handler := func(ctx context.Context, _ *toolkit.Call, in in) (probeOut, error) {
		switch in.Mode {
		case "hang":
			<-ctx.Done()
			return probeOut{}, ctx.Err()
		case "internal":
			return probeOut{}, tgerr.New(500, "RPC_CALL_FAIL")
		case "timeout_rpc":
			return probeOut{}, tgerr.New(-503, "Timeout")
		}
		return probeOut{}, tgerr.New(400, "MESSAGE_EMPTY")
	}
	register := func(r *toolkit.Registry) {
		for name, spec := range map[string]toolkit.Spec{
			"send":      {Class: core.ClassWrite},
			"mark_read": {Class: core.ClassWrite, Idempotent: true},
			"read":      {Class: core.ClassRead},
		} {
			spec.Name, spec.Description, spec.Timeout = name, "Test tool.", 50*time.Millisecond
			toolkit.Register(r, spec, handler)
		}
	}
	env := toolkittest.New(t, register)
	call := func(tool, mode string) string {
		return env.Call(tool, map[string]any{"mode": mode}).RequireError()
	}

	for mode, code := range map[string]string{"hang": "TIMEOUT", "internal": "RPC_CALL_FAIL", "timeout_rpc": "Timeout"} {
		msg := call("send", mode)
		if !strings.Contains(msg, code) || !strings.Contains(msg, "unknown whether the action took effect") || strings.Contains(msg, "try again") {
			t.Errorf("send, %s: %s", mode, msg)
		}
		// Reads and repeatable changes keep the advice to try again.
		for _, tool := range []string{"mark_read", "read"} {
			if msg := call(tool, mode); !strings.Contains(msg, "try again") {
				t.Errorf("%s, %s: %s", tool, mode, msg)
			}
		}
	}
	// An error that says the request was refused is not touched.
	if msg := call("send", "refused"); !strings.Contains(msg, "MESSAGE_EMPTY") || strings.Contains(msg, "unknown whether") {
		t.Errorf("send, refused: %s", msg)
	}
}
