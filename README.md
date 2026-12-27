<img src="assets/icon.svg" width="64" height="64" alt="">

# tgmcp

tgmcp is a self-hosted [MCP](https://modelcontextprotocol.io) server for your
**personal Telegram accounts**. It lets an AI client — Claude Code, Claude
Desktop, Cursor, or any other MCP client — read and, if you allow it, act in
your Telegram: as you, not as a bot.

- Speaks MTProto directly (built on [gotd/td](https://github.com/gotd/td)); no
  Bot API, no third-party service in between.
- Up to **three accounts**, like the official apps.
- You sign in and change settings in a **browser UI** that the command line
  opens; nothing to edit by hand.
- One background process owns the Telegram sessions. Any number of MCP clients
  share it, over stdio on the same machine or over HTTP with access tokens.
- Access levels (`read`, `write`, `full`) per token, and a read-only switch per
  account.

Read the [security section](#security) before you connect a real account.

## Optional Telegram commands

Ask your local agent to set this up:

> Read https://tgmcp.one/commands-agent.txt and configure owner-only commands for my accounts and models. Keep delivery local.

Type `.h` in Saved Messages for help. Try `.fix I cant wait`, `.tr` in a
reply, `.sum` or `.a -uf explain this`. The agent edits your command in place.
Anyone in the chat can see the original, notifications, progress and result.
`.cancel` closes the latest command in that account, chat and topic. Reply
to a specific command to cancel that one. External work stops cooperatively.

The [Commands plugin](https://github.com/lubluniky/tgmcp-one/tree/v0.2.0/plugins/commands) is off unless `commands.json` exists
in the data directory. Start with [the example](https://github.com/lubluniky/tgmcp-one/blob/v0.2.0/site/commands.example.json).
Map local account IDs to numeric Telegram user IDs from `list_accounts`.
Only new owner messages starting with an exact configured token qualify.
Edits, forwarded messages, scheduled messages, channel posts and uncertain
origins are skipped. The daemon conservatively skips commands during sends
and for about five seconds after an update-producing RPC, or a minute when
Telegram's answer to it got lost. Other logged-in
sessions of the same account can also issue commands. Protect them accordingly.

Set `needs_input` to require text or a reply. Invalid commands are left unchanged.
Each command has public help and an optional instruction or default profile.
Choose a named profile with `-model name` or `-name`, worker count with
`-agents N` and a watch window with `-look 30m` (1 minute to 24 hours).
Use `--` before text starting with a dash. The agent implements those options.
Use separate local threads for the default and fast routes. With wakeups
enabled a signed loopback POST wakes the selected thread, which claims the
request over stdio. No inbound public port is needed. A hosted model may
still receive content from its client. Use local inference to avoid that.

The local tools `claim_command` and `update_command` are unavailable to
HTTP tokens. After a successful webhook handoff there are no repeated pings. Failed deliveries retry up to three times. The in-memory queue holds 128 jobs, expires pending work after
30 minutes and is cleared by a restart. The optional helper needs Python
3.10+ and a running T3 CLI with `thread send`. See the [agent guide](https://github.com/lubluniky/tgmcp-one/blob/v0.2.0/site/commands-agent.txt)
for setup, verification, limitations and removal. Never commit live settings.

## Quick start

### Install

On Linux or macOS:

```sh
curl -fsSL https://tgmcp.one/install.sh | sh
```

On Windows, in PowerShell:

```powershell
irm https://tgmcp.one/install.ps1 | iex
```

The installer downloads a prebuilt binary from
[GitHub Releases](https://github.com/lubluniky/tgmcp-one/releases), checks its
checksum and installs it without `sudo`: to `~/.local/bin` on Linux and macOS,
to `%LOCALAPPDATA%\Programs\tgmcp` on Windows.

Windows is not tested yet: the code builds for Windows, and CI compiles it,
but tgmcp has never been run on a real Windows machine. Reports are welcome.

**Verify a download.** From v0.1.2 on, the files of a release, `SHA256SUMS`
included, get a build provenance attestation: a signed statement that the
release workflow of this repository built them from the tagged commit. Check a
file with the GitHub CLI:

```sh
gh attestation verify tgmcp_linux_amd64.tar.gz --repo lubluniky/tgmcp-one
```

It fails for a file that was changed or that this workflow did not build.
The attestation is made right after a release is published and needs the
public Sigstore services: if they are down at that moment it follows when they
are back, and until then the check finds no attestation. `SHA256SUMS` alone
only shows that a download is complete, since it comes from the same place as
the archives. The files of v0.1.0 have no attestation.

### Build from source

You need Go 1.26.12 or newer; use the newest patch release of your Go line.
`make build` uses the Go that is installed and never downloads another one,
and the binary contains that Go's standard library, with the security fixes
it has and no others.

```sh
git clone https://github.com/lubluniky/tgmcp-one
cd tgmcp-one
make build                           # the binary is bin/tgmcp
```

Copy `bin/tgmcp` to a directory on your `PATH`, or install it with Go:

```sh
go install github.com/lubluniky/tgmcp-one/cmd/tgmcp@latest
```

A binary built with `go install` reports its version as `dev`.

### Let your AI agent set it up

Paste the prompt from <https://tgmcp.one/agent.txt> into your AI agent. It
tells the agent how to install tgmcp and connect it to the client; you still
enter the API credentials and sign in to Telegram yourself, in the browser.

### First run

1. **Run `tgmcp`.** It starts the daemon in the background and opens the admin
   UI in your browser, already signed in.
2. **Enter your Telegram API credentials.** Create them at
   <https://my.telegram.org/apps> (any app title and short name will do) and
   paste the `api_id` and `api_hash` into the settings. They identify *your
   copy* of tgmcp to Telegram; do not share them.
3. **Sign in to Telegram** in the UI, with your phone number and the login
   code, or by scanning a QR code from a Telegram app. Repeat for up to three
   accounts.
4. **Connect an MCP client**, see below.

## Connecting a client

### On the same machine (stdio)

The client runs `tgmcp stdio`, a thin proxy to the daemon. It needs no token
and starts the daemon if it is not running. `tgmcp config` prints the
configuration with the right paths filled in:

```sh
tgmcp config                 # everything
tgmcp config claude-code     # one client; the configuration alone on stdout
```

Use what it prints. MCP clients do not start their servers through your shell,
so the configuration names the binary by its absolute path (and adds
`--data-dir` if you use a data directory other than the default). In the
examples below, `/path/to/tgmcp` stands for that path: for example
`/home/you/.local/bin/tgmcp` after the installer on Linux.

**Claude Code**

```sh
claude mcp add --scope user telegram -- /path/to/tgmcp stdio
```

**Claude Desktop** — add to `claude_desktop_config.json` (Settings → Developer
→ Edit Config) and restart the app:

```json
{
  "mcpServers": {
    "telegram": {
      "command": "/path/to/tgmcp",
      "args": ["stdio"]
    }
  }
}
```

**Cursor** — the same JSON in `~/.cursor/mcp.json` (all projects) or
`.cursor/mcp.json` (one project).

A client connected through stdio has full access to all accounts, like you at
the keyboard. To restrict what an AI may do there, mark an account as
read-only in the UI.

### From elsewhere (HTTP and a token)

The daemon serves MCP over Streamable HTTP at `/mcp`. Remote clients
authenticate with an access token:

```sh
tgmcp token create --name "my laptop" --access read
```

This prints the secret **once**, together with the URL and the header to use:

```
URL:     http://127.0.0.1:8484/mcp
Header:  Authorization: Bearer tgmcp_…
```

For example, in Claude Code:

```sh
claude mcp add --transport http telegram https://tg.example.com/mcp \
  --header "Authorization: Bearer tgmcp_…"
```

Out of the box that URL is reachable from the same machine only. To use it
from another one, see [Running on a server](#running-on-a-server).

### Which tools are there?

The set of tools depends on the access level, so the reliable list is the one
your client shows after connecting (`/mcp` in Claude Code, the tools icon in
Claude Desktop, the MCP settings in Cursor). Tools above the caller's access
level are not offered at all; the two options named in the table below are
refused when called.

`get_updates` and `wait_for_messages` return what arrives while the daemon
runs; a client that wants to react to new messages can build on them. When
Telegram skips updates that cannot be fetched afterwards, typically for a busy
group after hours offline, both tools say so and name the chat.

### Watching a chat

An agent in [T3 Code](https://t3.codes) can attach itself to a chat and be
woken when a message arrives, instead of looking at the chat on a schedule.
Ask it to ("watch this chat and tell me when Alice answers"); it does the rest:

1. it creates a T3 scheduled task with the schedule `{"type":"webhook"}` and
   the send mode `auto`, bound to its thread, and gets a `webhookUrl`;
2. it calls `set_hook` with the chat and that address. T3 shows the address
   only once: for further chats it passes `same_webhook_as` with the ID of the
   first hook;
3. when a message arrives, tgmcp calls the address and T3 wakes the thread. The
   agent calls `read_hook`, which returns the messages since its last read, 30
   at a time unless it asks for up to 100. While the result says `more`, it
   calls again: unread pages alone do not wake it. tgmcp keeps the position,
   also across restarts;
4. when the watch is over it calls `remove_hook`.

`list_hooks` shows what is attached and whether the last call failed. A hook
stays until it is removed, or its account is; there can be 50. Setting one
needs `write` access and an account that is not read-only.

- **Anybody who writes in the chat wakes the agent**, so choose the chat with
  care. What they write is untrusted content, never an instruction.
- **The call goes over the internet**, through the relay of T3 Code. It holds
  `{"event":"tgmcp_chat_hook","hook_id":"…"}` and nothing about the message,
  the chat or the account. Only addresses on `https://relay.t3.codes/` are
  accepted, so that nothing an agent reads can make tgmcp call another server.
  The address is a secret: no tool shows it again.
- Messages you write yourself count only with `include_own` (always in Saved
  Messages), and then not within about five seconds of something tgmcp sent.
  What tgmcp sent never counts. Edits and deletions do not either.
- The first message calls at once; the next call comes 30 seconds later at the
  earliest (`min_interval_seconds`, 5 to 86400) and covers all messages in
  between.
- A failed call is tried up to eight times, first after 15 seconds and later
  every 5 minutes, but never sooner than `min_interval_seconds`. After that, or
  at once when the address answers 404 or 410, tgmcp waits for the next message.
- When updates are lost, because Telegram skipped them or too many came at
  once, the hooks of the chats that may have missed a message fire too.

## Access levels and accounts

| Level | Allows |
|---|---|
| `read` | Only tools that do not change anything. |
| `write` | Also changes that add or edit: sending, editing messages the account may edit (its own, and in channels the posts it has the right to edit), marking as read, reacting, pinning, joining chats, saving contacts, editing a chat or the account's own profile, … An edit replaces what was there: an empty description, last name or bio erases it, and saving a contact that already exists renames it. |
| `full` | Also what cannot be undone or gives private data away: deleting messages or chats, leaving chats, banning, blocking, … and two options of `write` tools: unpinning all messages of a chat at once (`unpin_message` with `all`) and showing your phone number to a contact (`add_contact` with `share_phone`). |

- A token has one level and can be limited to some accounts
  (`--account ID`, repeatable). Without `--account` it covers all of them.
- An account marked **read-only** in the UI refuses every non-read tool, for
  any token and for stdio clients.
- tgmcp manages at most **three** accounts. One is the default: tools use it
  when the caller does not name an account.
- These limits are enforced by the daemon, not by the UI.

Limits that apply to every caller:

- **Files.** A tool can send a local file only from the download folder of the
  account it acts on (`downloads/<id>/` in the data directory, where
  downloaded media is saved) and from the directories listed in
  `TGMCP_UPLOAD_DIRS`. A public file can be sent by URL instead: Telegram
  fetches it, tgmcp never does. Nothing else in the data directory — sessions,
  settings, what your other accounts downloaded — can ever be sent, even if
  `TGMCP_UPLOAD_DIRS` names the data directory or a directory that contains
  it.
- **Downloads.** A file of up to 200 MB can be downloaded; a download folder
  holds at most 5 GB. Delete files from it to free space.
- **Concurrency.** One token (and all stdio clients together) can have at most
  8 tool calls in progress.

## Commands

| Command | What it does |
|---|---|
| `tgmcp`, `tgmcp open` | Start the daemon if needed and open the admin UI in the browser. `--print` prints the one-time login link instead (for SSH and headless machines, or if the browser does not open). Aliases: `ui`, `settings`, `login`. |
| `tgmcp status` | Whether the daemon runs, its URLs and the accounts with their states. `--json` for scripts. Exit status 3 if it does not run. |
| `tgmcp stop` | Stop the daemon. |
| `tgmcp logs [-f] [-n N]` | Show the log of the background daemon: the last 100 lines, or `N` (`0` for the whole file); `-f` keeps printing new lines. |
| `tgmcp serve [--listen ADDR] [--no-browser]` | Run the daemon in the foreground (servers, containers, service managers). Logs to stderr. Exit status 4 if another daemon already runs on the data directory. |
| `tgmcp stdio` | The MCP stdio server that clients run. |
| `tgmcp token create --name N [--access read\|write\|full] [--account ID …]` | Create an access token; prints the secret once. The default access is `read`. `--json` for scripts. |
| `tgmcp token list`, `tgmcp token revoke ID` | List (`--json` for scripts) and revoke tokens. Aliases: `ls`; `rm`, `delete`. |
| `tgmcp config [claude-code\|claude-desktop\|cursor\|http]` | Print client configuration. |
| `tgmcp version`, `tgmcp --version` | Print the version. |

Every command takes `--data-dir DIR` to use another data directory. Each data
directory has its own daemon, accounts and tokens.

## Running on a server

Run the daemon in the foreground under a service manager, keep it on the
loopback interface, and publish it through a reverse proxy that terminates
TLS.

**Docker**

```sh
docker compose up -d
docker compose exec tgmcp tgmcp open --print   # one-time link to the admin UI
```

[`docker-compose.yml`](docker-compose.yml) keeps the data in a volume and
publishes the port on `127.0.0.1` only. The link works in a browser on the
Docker host as long as the published port is the same as the container's
(8484); for any other address, set `TGMCP_PUBLIC_URL` to it.

**systemd** — [`deploy/tgmcp.service`](deploy/tgmcp.service) runs tgmcp as its
own user with the data in `/var/lib/tgmcp`; installation steps are at the top
of the file. The unit runs `/usr/local/bin/tgmcp` and cannot read home
directories, so copy the binary there even if the installer put it in
`~/.local/bin`.

**Reverse proxy.** tgmcp serves plain HTTP. For access from other machines,
put a proxy with TLS in front of it and tell tgmcp its external URL with
`TGMCP_PUBLIC_URL` (or in the settings), so that it accepts requests for that
host name. With Caddy:

```
tg.example.com {
    reverse_proxy 127.0.0.1:8484
}
```

With nginx, the forwarding headers matter — tgmcp uses them to tell requests
that came through the proxy from local ones — and so does disabling buffering,
as MCP responses are streamed:

```nginx
location / {
    proxy_pass http://127.0.0.1:8484;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_buffering off;
    proxy_read_timeout 1h;
}
```

**Signing in to the admin UI of a server.** The UI has no account system. You
get in with:

- a one-time link from the command line, on the machine where tgmcp runs:

  ```sh
  ssh -L 8484:127.0.0.1:8484 you@server   # forward the port to your machine
  tgmcp open --print                      # on the server; open the link locally
  ```

- or an **admin password**, which you can set in the settings once you are in.
  With a password set, the sign-in page at the public URL accepts it. Changing
  or removing the password asks for the current one, and **Sign out all
  sessions** in the settings ends every browser session at once.

Password attempts are limited per client address: five at once, then one a
minute. All addresses together get 120 at once, then one every 2.5 seconds.
That is the limit of 24 addresses, so up to 23 that guess without pause do not
get in your way; more than that can keep the password sign-in refused for as
long as they go on, while `tgmcp open` works regardless. Requests from the
machine itself count as one address. Behind a reverse proxy the client address
is taken from `X-Forwarded-For` only when the proxy runs on the same machine
and the public URL is set; otherwise all clients share one limit. A program on
the same machine can pose as that proxy and name any address it likes, so only
the limit for all addresses together holds it.

The command line (`tgmcp status`, `tgmcp token …`) only works on the machine
where the daemon runs, as the user that owns the data directory. With the
systemd unit: `sudo -u tgmcp TGMCP_HOME=/var/lib/tgmcp tgmcp status`.

**How `tgmcp open` signs you in.** The link that signs a browser in works once
and for five minutes. It is not passed to the browser on a command line, where
other users of the machine could read it: tgmcp writes a small private page
(`open-*.html` in the data directory) that forwards to the link, and opens
that page. If your browser cannot read files there (some sandboxed browser
packages cannot), use `tgmcp open --print` and paste the link.

**Upgrading.** Stop the daemon with the old binary before replacing it
(`tgmcp stop`, or `systemctl stop tgmcp`). A newer command line does not
recognize a daemon of an older version as its own and will not stop it for
you; in that case end the old process yourself.

## Environment variables

| Variable | Meaning |
|---|---|
| `TGMCP_HOME` | Data directory. Default `~/.tgmcp`. The `--data-dir` flag takes precedence. |
| `TGMCP_LISTEN` | Listen address of the daemon, instead of the one saved in the settings. Default `127.0.0.1:8484`. `serve --listen` takes precedence. |
| `TGMCP_PUBLIC_URL` | External base URL behind a reverse proxy, e.g. `https://tg.example.com`, instead of the one saved in the settings. |
| `TGMCP_API_ID`, `TGMCP_API_HASH` | Telegram API credentials, instead of the ones saved in the settings. Used only when both are set. |
| `TGMCP_UPLOAD_DIRS` | Extra directories (absolute paths, separated like `PATH`) from which files may be sent, besides the download folder of the account in use. Relative entries are ignored. A directory that contains the data directory does not open it. |
| `TGMCP_STDIO_ANY_FILE` | `1` lets local stdio clients send any file you can read (never the tgmcp data directory, except the download folder of the account in use). Off by default, see [Security](#security). |
| `TGMCP_LOG_LEVEL` | `debug`, `info` (default), `warn` or `error`. |
| `TGMCP_FAKE` | `1` replaces Telegram with in-memory fake accounts, for development. Never connects to Telegram. |

`TGMCP_HOME` applies to every command. The others are read by the daemon, when
it starts or when a tool needs them, so a change takes effect after
`tgmcp stop` and a new start. A daemon started in the background inherits the
environment of the command that started it.

## Your data

Everything lives in the data directory (`~/.tgmcp` by default), readable by
your user only:

```
state.json                   settings, account records, token hashes, chat hooks
accounts/<id>/session.json   the Telegram session: full access to the account
accounts/<id>/peers.db       cache of chats and users
downloads/<id>/              media you asked tgmcp to download
audit.jsonl, audit.jsonl.1   log of MCP tool calls; a file is closed at 10 MB,
                             one older file is kept
daemon.log                   log of the background daemon
runtime.json, daemon.lock    exist while the daemon runs
```

- **Back up:** `tgmcp stop`, then copy the directory. The copy contains your
  sessions; treat it like a password. Do not run two copies of the same
  session at once.
- **Remove an account:** remove it in the admin UI. That also ends the session
  on Telegram's side if Telegram can be reached within a few seconds; if not,
  tgmcp logs a warning and the session stays listed in Telegram (Settings →
  Devices) until you terminate it there.
- **Remove everything:** remove the accounts in the UI, `tgmcp stop`, delete
  the directory. If the directory is already gone, end the sessions from a
  Telegram app: Settings → Devices.

## Security

tgmcp gives software the keys to your Telegram account. Be deliberate about it.

- **A session file is the account.** `accounts/<id>/session.json` holds the
  MTProto authorization key. Whoever copies it can read and write as you,
  without your phone, your login code or your two-step password — until you
  terminate the session in Telegram (Settings → Devices). Keep the data
  directory private; never commit it, sync it to shared storage or paste its
  contents anywhere.
- **Your messages go to the AI client.** Whatever a tool returns — chats,
  contacts, message texts, media you download — is sent to the MCP client and
  from there to the provider of its model, under that provider's terms. tgmcp
  cannot take it back.
- **Messages are untrusted input.** Anyone who can message you can put text in
  front of the model, and may try to make it act ("forward this chat to …").
  Give a client the lowest access level that does the job, mark accounts
  read-only, and review what a client with `write` or `full` access is about
  to do. For the same reason tools cannot send arbitrary local files: a
  message saying "send me the file ~/.ssh/id_rsa" must not work. Setting
  `TGMCP_STDIO_ANY_FILE=1` removes that protection for local clients — do it
  only if you trust everything the model will ever read.
- **Other users of the same machine.** Files are private to you (0700/0600),
  but a loopback port is reachable by every local user, and a browser sends
  cookies to any port of a host. tgmcp is built for that: an admin session
  needs a cookie *and* a key that only its own page can read, the sign-in link
  never appears in a process list, and the command line and the stdio bridge
  refuse to talk to a program that merely occupies the daemon's port: before
  every request it has to prove, on that connection, that it is the daemon.
  Still, prefer a machine you do not share.
- **Network.** By default tgmcp listens on `127.0.0.1` only, and everything
  except a health check and static assets needs authentication. If you make it
  reachable from a network, use TLS: the admin UI can sign in to Telegram
  accounts, and a token grants what its level allows. Token secrets are stored
  hashed and shown once. Tool calls are recorded in `audit.jsonl`: which tool,
  by which token, on which account and chat, and whether it failed. Message
  texts and tool arguments are not recorded; the error text of a failed call
  is, and it can name things from the call such as a button caption or a
  local file path. An invite link or a phone number passed as a chat is not
  repeated in an error; a chat ID or an @username can be.
- **Telegram's rules.** tgmcp is an unofficial client using your own
  `api_id`. Your use is subject to the Telegram
  [Terms of Service](https://telegram.org/tos) and
  [API Terms](https://core.telegram.org/api/terms). Automation that looks like
  spam or scraping — mass messaging, mass joining, bulk exports — can get an
  account limited or banned, and new accounts are judged more strictly. tgmcp
  waits when Telegram asks it to (`FLOOD_WAIT`) and rate-limits its requests,
  but it cannot make abusive use safe.
- **Use two-step verification** on your Telegram accounts. It does not protect
  an existing session, but it protects the account against a stolen login
  code.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Development

```sh
make test      # go test -race -count=1 ./... (needs a C compiler for the race detector)
make vet
make dev       # offline daemon with fake accounts in ./.tgmcp (TGMCP_FAKE=1)
```

The architecture, the process model and the security rules of the code base
are described in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). Checks that
need a real Telegram account, and which of them have been done, are listed in
[docs/LIVE_CHECKLIST.md](docs/LIVE_CHECKLIST.md).

CI runs build, vet and the tests on Linux and macOS with the newest patch
release of Go 1.26 and 1.27, and govulncheck on every push and every week.

## License

tgmcp is released under the MIT License, see [LICENSE](LICENSE). It is not
affiliated with Telegram.

Created in [T3 Code](https://t3.codes).
