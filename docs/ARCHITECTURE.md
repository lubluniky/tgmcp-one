# tgmcp architecture

tgmcp is a self-hosted MCP server that gives an AI client (Claude Code, Claude
Desktop, Cursor, any MCP client) access to **personal Telegram accounts** — up
to three, like the official apps — through MTProto, on top of
[gotd/td](https://github.com/gotd/td).

It is started from the command line. Sign-in to Telegram and all settings
happen in a browser UI that the CLI opens.

## Process model

A Telegram session (MTProto auth key) must be owned by one process. MCP clients,
on the other hand, spawn a fresh stdio server per session, often several at
once. So there is exactly one long-running **daemon** per data directory, and
everything else talks to it:

```
 MCP client (stdio) ── tgmcp stdio (bridge) ──┐
 MCP client (HTTP)  ──────────────────────────┤  /mcp          bearer token
 browser            ──────────────────────────┤  /, /api/v1    session cookie + key
 tgmcp CLI          ──────────────────────────┤  /internal/v1  admin secret
                                              ▼
                                    daemon (one listener, default 127.0.0.1:8484)
                                      ├─ web        admin UI + REST + control API
                                      ├─ mcpserver  MCP endpoint, tools
                                      └─ tgcore     ≤3 gotd clients ── Telegram
```

- `tgmcp` / `tgmcp open` starts the daemon in the background if needed and
  opens the admin UI in the browser, signed in through a one-time link.
- `tgmcp serve` runs the daemon in the foreground (servers, Docker, systemd).
- `tgmcp stdio` is the MCP stdio transport: a thin proxy to the daemon's `/mcp`,
  starting the daemon if needed.
- A daemon started in the background leaves the process tree of whatever
  started it, through two short-lived relay processes
  (`internal/daemon/spawn_unix.go`). An MCP host that kills every process it
  has seen below the agent it ran would otherwise take the daemon with it
  when the agent ends. The relays exist on Unix only; on Windows the daemon
  is a detached direct child (`internal/daemon/spawn_windows.go`). That path
  is compiled in CI but has never run on a real Windows machine.

## Packages and ownership

| Package | Role |
|---|---|
| `internal/core` | **Shared contract**: types, interfaces, control API shapes. |
| `internal/core/coretest` | In-memory fakes of `core.Manager` / `core.Account`. |
| `internal/config` | Data directory layout, environment variable names. |
| `internal/store` | Persistent state: settings, accounts, tokens, admin password. |
| `internal/audit` | Log of MCP tool calls. |
| `internal/tgcore` | Telegram layer: implements `core.Manager`, `core.Account`. |
| `internal/toolkit` | Framework for MCP tools: registry, access control, rendering. |
| `internal/tools/read` | Read-only MCP tools. |
| `internal/tools/write` | Write and destructive MCP tools. |
| `internal/chathooks` | Chat hooks: watches the event feeds, calls the webhooks of agents, and the tools that set, read and remove hooks. |
| `internal/mcpserver` | MCP server assembly, Streamable HTTP endpoint, bearer auth. |
| `internal/web` | Admin UI, REST API, control API, HTTP security. |
| `internal/daemon` | Process wiring, runtime file, lock, background start. |
| `internal/bridge` | `tgmcp stdio`: stdio ⇄ HTTP proxy. |
| `internal/proven` | HTTP requests to the daemon on a connection whose peer proved to be the daemon; used by the CLI and the bridge. |
| `internal/cli`, `cmd/tgmcp` | Command line. |

## Frozen contracts

These are fixed so that packages can be built independently. Read the doc
comments in the code — they are the specification:

- `internal/core/core.go` — `Manager`, `Account`, `EventFeed`, `AccountInfo`,
  `LoginStatus` and the login steps, `Access` / `ToolClass`, sentinel errors.
- `internal/core/control.go` — control API endpoints and JSON shapes.
- `internal/config/paths.go`, `internal/store/store.go`, `internal/audit/audit.go`.
- Constructors: `tgcore.New`, `mcpserver.NewHTTPHandler`, `web.New`,
  `readtools.Register`, `writetools.Register`, `daemon.Run`,
  `daemon.ReadRuntime`, `daemon.EnsureRunning`, `daemon.Runtime`, `bridge.Run`
  (its `Options.AdminSecret` is required, and `Options.Refresh` returns the
  admin secret too), `cli.Execute`.
- `internal/toolkit`: `Registry`, `Register`, `Spec`, `Handler`, `Call` and its
  methods, `Principal`, `UserError`, `TranslateError`, `EntitiesFrom`, `PeerID`,
  `FormatTime`, `RenderPeer`, `RenderMessage`, `RenderMessages`, `SentMessages`.

### HTTP routes (one listener)

| Route | Auth | Owner |
|---|---|---|
| `GET /healthz` | none; with `?nonce=` it proves knowledge of the admin secret | web |
| `GET /`, `/assets/…` | none: a static shell and assets, no data. The cookie only chooses between the app and the sign-in page | web |
| `GET /auth/exchange?token=…` | one-time login link → session cookie, and the session key in the fragment of the redirect | web |
| `POST /auth/login`, `POST /auth/logout` | admin password (if one is set) → cookie, and the session key in the JSON body | web |
| `/api/v1/…` | session cookie **and** session key (`X-Tgmcp-Session-Key`) + cross-origin protection | web |
| `/internal/v1/…` | `Authorization: Bearer <admin secret>`, loopback only | web |
| `/mcp` | `Authorization: Bearer <access token or local token>` | mcpserver |
| `/.well-known/…` | reserved for OAuth, 404 for now | web |

### MCP endpoint

- Streamable HTTP in **stateless** mode (`StreamableHTTPOptions.Stateless`): no
  `Mcp-Session-Id`, so a daemon restart never breaks a client. No
  server-initiated requests are used.
- The caller is a `toolkit.Principal` built from the access token: access level
  (`read` ⊂ `write` ⊂ `full`) and an optional list of allowed accounts. Tools
  above the caller's level are not installed, so the model never sees them.
- The local token (`daemon.Runtime.LocalToken`) is the stdio bridge: full
  access, all accounts, accepted only from loopback without forwarding headers.

### Chat IDs

Every tool takes and returns chat IDs in the Bot API / TDLib format: positive
for users, negative for basic groups, `-100…` for channels and supergroups
(`constant.TDLibPeerID` in gotd). `core.Account.ResolvePeer` accepts those,
`@usernames`, `t.me` links, phone numbers and `me`.

## Data directory

`--data-dir` flag, else `$TGMCP_HOME`, else `~/.tgmcp`. Directories 0700, files
0600.

```
state.json                 settings, account records, token hashes, chat hooks (with their secret webhook URLs)
runtime.json               pid, URL and per-process secrets of the running daemon
daemon.lock  daemon.log    single-instance lock, background log
open-*.html                launcher pages of `tgmcp open` (0600, removed within minutes)
audit.jsonl  audit.jsonl.1 MCP tool calls; rotated at 10 MB, one older file kept
accounts/<id>/session.json gotd session = full access to the account
accounts/<id>/peers.db     peer cache, updates state (bbolt)
downloads/<id>/            downloaded media
```

### Admin session

Cookies are not isolated by port: a browser sends the cookie of
`127.0.0.1:8484` to any other server on `127.0.0.1`. So the cookie alone
authenticates nothing. A session is a cookie (`HttpOnly`, `SameSite=Strict`)
plus a *session key* that only the JavaScript of this origin can hold: it is
delivered in a URL fragment or a response body, kept in `localStorage` (scoped
to scheme, host and port) and sent as a request header. The event stream and
the QR image are fetched with the header too, since `EventSource` and `<img>`
cannot send one. The server keeps only hashes of both.

### Trusting the daemon

`runtime.json` can be stale, and can turn stale at any moment: the daemon died
and another local program listens on its port. A check of the address says
nothing about the next connection to it. The CLI and the stdio bridge
therefore give every request a connection of its own (`internal/proven`), and
on that connection the peer first answers a challenge: `GET /healthz?nonce=…`
must return `core.HealthProof(admin secret, nonce)`. Only then is the request
written — the admin secret, the local token, the message of an MCP client — to
that same connection, and its response read from it; a second connection is
never opened for a request. A program that cannot answer gets the challenge
and nothing else. To the CLI it is "not running"; the bridge looks for the
daemon again and, if there is none, answers the MCP client with an error. A
message is sent again only if it certainly was not sent.

The proof shows that the peer can answer the challenge, not that the request
is bound to the secret: a program that could take connections meant for a
*living* daemon and pass the challenge on to it would get through. That is not
possible on a loopback listen address, which only the daemon holds while it
runs.

The one-time login link is never passed to another process as an argument
(`ps` shows arguments to every local user): `tgmcp open` writes a 0600
launcher page into the data directory and gives the browser its path.

## Security rules

A session file or a 2FA password is a full account takeover. These rules are
requirements, not suggestions.

1. Loopback by default. Nothing is reachable without authentication except
   `/healthz` and static assets — also on loopback.
2. Never log, echo, or store: login codes, 2FA passwords, token secrets,
   `api_hash`, admin/local secrets, session contents. `api_hash` is write-only
   in the UI.
3. Token secrets are stored only as SHA-256; shown once at creation.
4. Compare secrets in constant time. Generate them with `crypto/rand`.
5. Validate the `Host` header against an allow-list (loopback names, the listen
   host, the host of the public URL) to stop DNS rebinding. Reject cross-origin
   state-changing requests.
6. The account limit (3), token access levels, token account scope and the
   per-account read-only flag are enforced on the server, never only in the UI.
7. Tools must not read or write arbitrary local paths or fetch arbitrary URLs
   from the daemon host on behalf of an MCP caller — the stdio bridge included:
   the model behind it reads messages written by strangers. Files are sent
   only from the download directory of the account a call acts on and from
   `TGMCP_UPLOAD_DIRS`, downloads go only to the download directory (bounded
   by a quota), URLs are handed to Telegram. The rest of the data directory is
   never readable through a tool, whatever `TGMCP_UPLOAD_DIRS` lists; this
   holds for the file that is opened, not only for the path that was checked.
8. Be a good Telegram citizen: honor `FLOOD_WAIT`, rate-limit requests, never
   retry a non-idempotent request blindly — and never tell the model to: when
   the outcome of a sending tool is unknown, the error says so.
9. One token cannot exhaust the daemon or the account: calls in progress per
   token are bounded (`toolkit.MaxConcurrentCalls`), every call has a timeout,
   list tools have hard page limits.

## Conventions

- Go 1.26.12 or newer: `go.mod` names a patched release of the oldest Go line
  that gets security fixes, so that no older, unpatched Go builds the code,
  and CI tests the newest patch release of both supported lines. The
  Makefile and CI set `GOTOOLCHAIN=local`: the installed Go is used, never a
  downloaded one. Releases are built by `.github/workflows/release.yml` with
  the exact toolchain named in `.github/release-go-version`, after
  govulncheck found nothing reachable with it; CI repeats that check every
  week.
- Logging with `log/slog`. Errors wrapped with
  `%w`; messages lower-case, no trailing punctuation — except errors shown to
  the model or the user, which are full sentences that say what to do.
- No new module dependencies beyond `go.mod`.
- Tests never touch the real Telegram network or the real `~/.tgmcp`: use
  `t.TempDir()`, `httptest`, `coretest`, and gotd's `tgmock`.
- `TGMCP_FAKE=1` makes the daemon use `coretest.Manager` instead of Telegram,
  for UI development and end-to-end tests.
