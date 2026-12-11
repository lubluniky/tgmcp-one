# Security policy

tgmcp holds the keys to personal Telegram accounts, so security problems in it
matter. Thank you for reporting them.

## What to report

Anything that lets someone do more than the documentation says they can, for
example:

- reading or acting in a Telegram account without a valid access token, admin
  session or local stdio connection;
- a token or an MCP client doing more than its access level, its account scope
  or a read-only account allows;
- a session file, an access token, the `api_hash`, the admin password, a login
  code or a two-step password reaching a log, an error message, a tool result
  or another process;
- a tool reading or sending a local file, or fetching a URL from the host, that
  it should not;
- a way around the protections of the admin UI (DNS rebinding, cross-origin
  requests, cookies shared between ports).

The [security section of the README](README.md#security) describes the threat
model: what tgmcp protects against and what it leaves to you. Behaviour it
already describes as a known limit is not a vulnerability, but a better way to
handle it is welcome as an ordinary issue.

## How to report

Report privately through GitHub: on the
[repository page](https://github.com/lubluniky/tgmcp-one), open the
**Security** tab and choose **Report a vulnerability**. Do not open a public
issue or pull request for a vulnerability before it is fixed.

Describe what you found, the version (`tgmcp version`) and the steps that show
it. Do not attach session files, access tokens, API credentials or the
contents of real Telegram messages; a reproduction with placeholder data, or
with the fake accounts of `TGMCP_FAKE=1`, is enough.
