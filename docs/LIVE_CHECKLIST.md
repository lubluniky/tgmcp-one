# Checks that need a real Telegram account

Automated tests run against mocks and an in-process fake server, and one manual
run reached Telegram's test servers (code sent, wrong code rejected, QR token
issued). Telegram's test servers no longer create accounts on demand, so the
items below need a real account. A ticked box was checked on real accounts on
the date given; an open box has never run against real Telegram. Work through
the open ones before trusting a release.

Ground rules: read with small limits; write only to Saved Messages (`me`);
use destructive tools only in a throwaway group or channel created for the
purpose; do not paste private messages into reports.

## Status on 2026-11-16

Checked on real accounts, reading any chat and writing to Saved Messages only.
Besides the ticked boxes:

- Partly checked: `get_messages` (`since` / `until` on the boundary second,
  page order), `list_topics` paging (not `list_chat_members`), `get_thread`
  (a post without comments gives a clear error), `get_updates` kinds
  (`out` is not set in Saved Messages; a reaction change arrives as an edit),
  `send_file` (a document from the download folder keeps its name), signing
  in a second account (not a third, a fourth or a duplicate).
- Reading every chat of a large account in one go makes Telegram throttle
  `messages.getDialogs` after about 15 fast requests; the waits are absorbed,
  no call fails, but the walk takes minutes.
- Rich messages: sending with `format: "rich"` was accepted from an account
  with Telegram Premium and refused with `RICH_MESSAGE_UNSUPPORTED` from an
  account without it; rich posts read back with headings, lists and tables.
- Never run: phone-code login to the end, everything destructive (section 4),
  network loss, a proxy, the Docker image and the systemd unit.

## 1. Sign-in (highest risk)

- [ ] `tgmcp` opens the browser on the admin UI (not an editor, not the sign-in
      page). Fallback: `tgmcp open --print`.
- [ ] API credentials are accepted; a wrong pair gives a clear error.
- [ ] Phone login: code arrives, wrong code keeps the step, right code signs in.
      Covers DC migration for a number that is not on DC 2.
- [ ] Two-step password: wrong password keeps the step, right one signs in.
      (A successful password check has never run at all.)
- [x] QR login, including an account with a two-step password. (2026-11-16)
- [ ] Second and third account; the fourth is refused; the same account twice
      is refused and leaves no extra session in Telegram → Settings → Devices.
- [x] Restart the daemon: accounts come back `ready` without a new login.
      (2026-11-16)
- [ ] Terminate the session from another device: the account becomes
      `auth_required` and can sign in again.
- [ ] Remove an account: its session disappears from Devices.

If a login fails midway, look at Settings → Devices for an orphaned "tgmcp"
session and terminate it.

## 2. Reading

- [x] `list_chats`: several pages, no chat skipped or repeated; pinned chats;
      `archived`; `folder`. (2026-11-16, on a large account: each chat
      listed once; a folder lists its chosen chats first, minus
      the ones the account no longer knows.)
- [ ] `get_messages`: latest page; `before_id` paging to the start of a chat;
      `after_id` / `from_start` forward paging up to the newest message (what
      does the server return when the window passes the newest message?);
      `around_id`; `since` / `until` including a message exactly on the
      boundary second.
- [ ] `get_messages` and `search_messages` with `topic_id` in a forum,
      including topic 1 ("General").
- [ ] `search_messages` in a chat with date filters (is `since` inclusive?) and
      globally over at least two pages (no gaps or repeats).
- [ ] `list_topics` paging; `list_chat_members` paging and the `banned` /
      `restricted` filters.
- [ ] `get_thread` on a channel post with and without comments.
- [ ] `download_media`: a photo (returned as an image), a document on another
      DC, a file name with non-ASCII characters.
- [ ] `get_updates` / `wait_for_messages`: an incoming message arrives once;
      no duplicates after a daemon restart; own messages in Saved Messages
      (Telegram does not set the `out` flag there).
- [ ] Sender, chat and reply attribution in a group, a channel, a private chat.

## 3. Writing (Saved Messages only)

- [ ] `send_message`: plain, Markdown with code blocks and nested lists, HTML;
      exactly one message per call.
- [ ] `edit_message`, `pin_message` / `unpin_message`, `save_draft`.
- [x] `send_reaction` with `❤️`. (2026-11-16: accepted with and without the
      variation selector; it is the same reaction.)
- [ ] `send_file`: a photo and a document from the download folder; a video
      (how is it shown without duration and dimensions?); by `url`.
- [ ] `send_album`: two photos with a caption; a photo and a video; two
      documents; a caption over 1024 characters from a Premium account.
- [ ] `send_message` with `schedule_at`, `list_scheduled_messages`,
      `delete_scheduled_messages`.
- [x] `forward_messages` to Saved Messages. (2026-11-16)
- [ ] `mark_read` in a private chat and in a channel.

## 4. Destructive and chat management (throwaway chats only)

- [ ] `create_group`, `edit_chat`, `add_chat_members`.
- [ ] `mute_chat` after setting a custom notification sound: is the sound kept?
- [ ] `delete_messages` for everyone and only for me; a message ID that belongs
      to another private chat must not be deleted.
- [ ] `edit_message` / `pin_message` / `forward_messages` with a message ID
      from another private chat: which message is affected?
- [ ] `delete_chat_history` in a basic group, a supergroup and a channel: what
      does the server answer, and does the tool report it truthfully?
- [ ] `kick_chat_member` on someone who is not a member; `ban_chat_member`
      with a date; `unban_chat_member`.
- [ ] `send_poll` in a group and in a private chat; `vote_poll`.
- [ ] `join_chat` by username and by invite link; `leave_chat`; `delete_chat`.
- [ ] `add_contact` by phone number, twice.

## 5. Rate limits and resilience

- [ ] A burst of read calls stays within Telegram's limits (no `FLOOD_WAIT`).
- [ ] After a `FLOOD_WAIT`, the method is refused locally until the wait ends.
- [ ] Network loss and return: the account goes `connecting` → `ready`.
- [ ] A SOCKS5 proxy, if you use one.

## 6. Clients and deployment

- [x] A real MCP client over stdio (`tgmcp config claude-code`) lists and calls
      tools. (2026-11-16)
- [x] A remote client over HTTP with a `read` token sees only read tools.
      (2026-11-16)
- [x] A daemon started in the background by the stdio bridge of an agent
      outlives that agent. (2026-11-17, in an MCP host that kills every
      process it has seen below the agent it ran: a daemon started without
      the relays was killed when the session ended, without a line in its
      log; one started through the relays stayed and stopped on request.)
- [ ] Docker image, systemd unit and CI workflow: not exercised since the
      session, launcher and health-proof changes.
- [ ] `get_updates` after hours offline: a busy supergroup gives a
      `missed_updates` event and a note; late messages carry their own
      `time`. Checked against gotd's fake Telegram only.
- [ ] Account lifecycle under a real connection: cancel a login while it
      signs in, remove an account that is still connecting, reload the
      settings while a client is slow to stop. Checked against gotd's fake
      Telegram only.
- [ ] Windows: install with `install.ps1`, sign in, connect a stdio client,
      restart and stop the daemon. tgmcp has never run on a real Windows
      machine.
