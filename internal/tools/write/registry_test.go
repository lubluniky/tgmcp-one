package writetools

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/toolkit"
	"github.com/lubluniky/tgmcp-one/internal/toolkit/toolkittest"
)

// writeTools and destructiveTools are the complete tool set of the package.
var (
	writeTools = []string{
		"send_message", "edit_message", "forward_messages", "mark_read", "send_reaction", "pin_message",
		"unpin_message", "save_draft", "send_file", "send_album", "click_button", "send_poll", "vote_poll", "join_chat",
		"create_group", "edit_chat", "mute_chat", "unmute_chat", "archive_chat", "unarchive_chat",
		"add_chat_members", "add_contact", "update_profile",
	}
	destructiveTools = []string{
		"delete_messages", "delete_scheduled_messages", "leave_chat", "delete_chat_history", "delete_chat",
		"ban_chat_member", "unban_chat_member", "kick_chat_member", "delete_contact", "block_user", "unblock_user",
	}
)

func TestToolSetAndClasses(t *testing.T) {
	e := newEnv(t)
	byClass := map[core.ToolClass][]string{}
	for _, spec := range e.Registry.Specs() {
		byClass[spec.Class] = append(byClass[spec.Class], spec.Name)
		assert.NotEmpty(t, spec.Title, spec.Name)
		assert.Greater(t, len(spec.Description), 60, "%s: the description is a prompt for the model", spec.Name)
	}
	assert.ElementsMatch(t, writeTools, byClass[core.ClassWrite])
	assert.ElementsMatch(t, destructiveTools, byClass[core.ClassDestructive])
	assert.Empty(t, byClass[core.ClassRead])
}

func TestAccessLevelsHideTools(t *testing.T) {
	e := newEnv(t)
	principal := func(access core.Access) toolkit.Principal {
		return toolkit.Principal{TokenID: "tok", Name: "token", Access: access}
	}
	assert.Empty(t, e.Tools(principal(core.AccessRead)), "a read token sees no tool of this package")
	assert.ElementsMatch(t, writeTools, e.Tools(principal(core.AccessWrite)), "a write token sees no destructive tool")
	assert.ElementsMatch(t, slices.Concat(writeTools, destructiveTools), e.Tools(principal(core.AccessFull)))
}

// TestToolSchemas checks what the model sees: every argument is described,
// "chat"-like arguments are required and "account" is optional.
func TestToolSchemas(t *testing.T) {
	e := newEnv(t)
	type schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	for _, tool := range e.ToolDefinitions(toolkittest.LocalPrincipal()) {
		raw, err := json.Marshal(tool.InputSchema)
		require.NoError(t, err)
		var in schema
		require.NoError(t, json.Unmarshal(raw, &in))
		require.NotEmpty(t, in.Properties, tool.Name)
		for name, prop := range in.Properties {
			assert.NotEmptyf(t, prop.Description, "%s: argument %q has no description", tool.Name, name)
		}
		assert.Containsf(t, in.Properties, "account", "%s: every tool takes the account argument", tool.Name)
		assert.NotContainsf(t, in.Required, "account", "%s: account must be optional", tool.Name)
		if _, ok := in.Properties["chat"]; ok {
			assert.Containsf(t, in.Required, "chat", "%s: chat must be required", tool.Name)
		}
		if slices.Contains(destructiveTools, tool.Name) {
			require.NotNil(t, tool.Annotations.DestructiveHint, tool.Name)
			assert.Truef(t, *tool.Annotations.DestructiveHint, "%s must be annotated as destructive", tool.Name)
		}
	}
}

func TestIrreversibleToolsSayIt(t *testing.T) {
	e := newEnv(t)
	irreversible := []string{"delete_messages", "delete_scheduled_messages", "delete_chat_history", "delete_chat"}
	for _, spec := range e.Registry.Specs() {
		if slices.Contains(irreversible, spec.Name) {
			assert.Truef(t, strings.Contains(spec.Description, "IRREVERSIBLE"), "%s must say that it is irreversible", spec.Name)
		}
	}
}

// TestOptionsThatNeedFullAccessSayIt checks that the model is told before it
// calls: a caller with write access sees these tools, and the options that
// are refused to it are named in the description of the tool and of the
// argument.
func TestOptionsThatNeedFullAccessSayIt(t *testing.T) {
	e := newEnv(t)
	options := map[string]string{"unpin_message": "all", "add_contact": "share_phone"}
	seen := 0
	for _, tool := range e.ToolDefinitions(writePrincipal) {
		option, ok := options[tool.Name]
		if !ok {
			continue
		}
		seen++
		assert.Containsf(t, tool.Description, option, "%s: the description must name the option", tool.Name)
		assert.Containsf(t, tool.Description, "full access", "%s: the description must say what the option needs", tool.Name)
		raw, err := json.Marshal(tool.InputSchema)
		require.NoError(t, err)
		var in struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(raw, &in))
		assert.Containsf(t, in.Properties[option].Description, "full access", "%s: argument %q must say what it needs", tool.Name, option)
	}
	assert.Equal(t, len(options), seen, "a caller with write access sees both tools")
}

// TestReadOnlyAccountRejectsEveryTool checks that every tool resolves the
// account first: on a read-only account nothing reaches Telegram.
func TestReadOnlyAccountRejectsEveryTool(t *testing.T) {
	e := newEnv(t)
	e.Account.Update(func(info *core.AccountInfo) { info.ReadOnly = true })
	declared := declaredArgs(t, e)
	for _, name := range slices.Concat(writeTools, destructiveTools) {
		// The arguments are valid enough to pass the schema; no request is
		// scripted, so reaching Telegram would fail the test as well.
		a := map[string]any{
			"chat": userRef, "from_chat": userRef, "to_chat": userRef, "user": userRef, "users": []string{userRef},
			"message_id": 1, "message_ids": []int{1}, "text": "x", "for_everyone": true, "title": "x",
			"first_name": "x", "question": "q", "options": []string{"a", "b"},
			"files": []map[string]any{{"url": "https://example.com/a.png"}, {"url": "https://example.com/b.png"}},
		}
		if name == "vote_poll" {
			a["options"] = []int{0}
		}
		for arg := range a {
			if !slices.Contains(declared[name], arg) {
				delete(a, arg)
			}
		}
		e.CallAs(toolkittest.LocalPrincipal(), name, a).RequireError("read-only")
	}
}

// TestAccountScope checks that a token limited to other accounts cannot use
// the tools on this one.
func TestAccountScope(t *testing.T) {
	e := newEnv(t)
	scoped := toolkit.Principal{TokenID: "tok", Name: "token", Access: core.AccessFull, Accounts: []string{"other"}}
	e.CallAs(scoped, "send_message", map[string]any{"account": "main", "chat": userRef, "text": "x"}).RequireError("account")
}

// declaredArgs returns the argument names of every installed tool.
func declaredArgs(t *testing.T, e *env) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, def := range e.ToolDefinitions(toolkittest.LocalPrincipal()) {
		raw, err := json.Marshal(def.InputSchema)
		require.NoError(t, err)
		var in struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(raw, &in))
		for name := range in.Properties {
			out[def.Name] = append(out[def.Name], name)
		}
	}
	return out
}

// TestNullableResultsPassTheOutputSchema covers results whose optional parts
// are absent: the MCP server validates every result against the schema.
func TestNullableResultsPassTheOutputSchema(t *testing.T) {
	e := newEnv(t)
	// A send whose answer carries no message at all.
	expect(e, &tg.Updates{}, func(*tg.MessagesSendMessageRequest) {})
	out := e.call("send_message", args{"chat": superRef, "text": "x"})
	assert.Nil(t, out["message"])

	// A forward whose answer carries no messages.
	expect(e, &tg.Updates{}, func(*tg.MessagesForwardMessagesRequest) {})
	out = e.call("forward_messages", args{"from_chat": userRef, "to_chat": superRef, "message_ids": []int{1}})
	assert.Empty(t, out["messages"])
}
