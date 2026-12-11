// Package toolkit is the framework MCP tools are written with: registration
// with access control and audit logging, account and peer resolution, error
// translation, and the LLM-facing rendering of Telegram objects.
//
// Tool packages (internal/tools/...) only depend on this package and on
// internal/core, never on the MCP server assembly.
//
// # Writing a tool
//
// A tool is a Spec plus a Handler[In, Out] added with Register. In is a
// struct of arguments, Out a struct with the result. The handler resolves the
// account with Call.Account, the chat with Call.Peer, talks to Telegram
// through core.Account.API and returns DTOs built by the Render functions.
// It returns errors as they are: UserError for bad arguments, raw Telegram
// errors otherwise — TranslateError is applied by the framework.
//
// # Conventions shared by all tools
//
// Every tool follows these rules, so that a model which learned one tool can
// use the others:
//
//   - Account. Every tool that acts on an account embeds AccountArg in its
//     input, which adds the optional "account" argument (ID, label,
//     @username or phone number; empty selects the default account), and
//     passes it to Call.Account.
//   - Chats are referenced by a string argument named "chat" (or "from_chat",
//     "to_chat", …), resolved with Call.Peer: a chat ID as returned by the
//     tools, an @username, a t.me link, a phone number or "me". Results always
//     carry the numeric chat ID in the Bot API / TDLib format (see Chat.ID).
//   - Lists take "limit" (resolve it with Limit: a default when omitted, a hard
//     maximum) and return "next_cursor" when more is available; the caller
//     passes it back as "cursor". Cursors are opaque: build them with
//     EncodeCursor and read them with DecodeCursor. A tool never loops over a
//     whole history or member list on its own.
//   - Times in results are RFC 3339 in UTC (FormatTime). Time arguments are
//     parsed with ParseTime, which also accepts a plain date.
//   - Results are bounded. Long free text is capped with Truncate and the
//     result says that it was cut (a "…_truncated" flag); lists are capped by
//     the limit and say whether more exists.
//   - Empty fields are omitted from results: every optional field of an
//     output struct has `omitempty`.
//   - Every argument has a description in its `jsonschema:"…"` tag. Optional
//     arguments have `omitempty` in their json tag, which is what makes them
//     optional in the schema.
//   - Message texts, names and other content never go to logs or to the audit
//     log: Call.SetTarget takes identifiers only.
//   - Be a good Telegram citizen: one call makes a small, bounded number of
//     requests and never retries a failed one.
//
// # Rules for input and output types
//
// The JSON schemas of In and Out are inferred from the Go types when the tool
// is installed, and results are validated against the output schema. A
// violation is a programming error that surfaces as a panic at installation
// or as a protocol error at call time, so:
//
//   - No recursive types: a struct must not contain itself, directly or
//     through pointers and slices (e.g. no Message inside Message).
//   - No interface or map[non-string] fields; use concrete structs.
//   - Unknown arguments are rejected: the input schema of a struct does not
//     allow additional properties. Arguments without `omitempty` are required;
//     a call that lacks one is refused before the handler runs.
//   - Nil slices and nil pointers may be returned in fields without
//     `omitempty`: they validate, and are sent as null.
//
// # Limits a handler runs under
//
// The context of a call is canceled after Spec.Timeout (DefaultCallTimeout
// when zero); the model is then told that the call timed out. A panic in a
// handler is logged and reported as an internal error. Both are recorded in
// the audit log like any other failure.
//
// A handler can return an image next to its structured output with
// Call.AttachImage, for models that can look at pictures.
//
// # Testing
//
// The toolkittest package runs a tool through a real MCP server with a fake
// account and a mocked Telegram API.
package toolkit
