# Access: people, agents, keys

Settled 2026-12-01 (0.29.0). This replaces "a token is the account".

> [!IMPORTANT]
> People sign in. Agents connect with OAuth on behalf of a person. A
> project's MCP config is a URL with no secret in it, so it can be committed.
> Bearer keys remain for machines nobody can sign in for, and a person
> creates and revokes them in the browser.

## Why

Before 0.29 a bearer token *was* the identity: actor, owner, ledger and role
in one secret, shown once. Lose the owner admin token and nobody could run
the account. Every ledger needed its own MCP server entry with its own
secret in every harness's config format. Rotating meant editing all of them,
and a missed one failed silently. An agent given a board could not add a
series to it, because only the owner admin could.

## Roles

| Role | Reach | Can |
| --- | --- | --- |
| `read` | one ledger | list and get tasks |
| `write` | one ledger (old keys: every ledger) | work tasks: create, claim, note, close |
| `manage` | one ledger | everything about that ledger: tasks, series, title and retention, reset, and the keys and agents bound to it |
| `admin` | the whole owner | every ledger, new ledgers, people, owner-wide keys |
| operator | the host | provision owners and caps; inside no owner |

`manage` is what lets an agent run the board it was given without holding
authority over the owner's other boards. A manager mints and revokes keys
for its own ledger only, up to `manage`, and cannot revoke an admin's key.

An admin token stored with a ledger binding (the bootstrap token is one) is
an owner admin: it could always mint itself an owner-wide key, so the binding
is only the default ledger for its direct task calls. New ledger-scoped
requests for `admin` become `manage`.

## People

A **member** is an email address in an owner with a role: `admin` (every
board) or `member` with a role per ledger. No password, no profile.

- Sign in with a one-time link to the address (`/login`). The link opens a
  confirm page; pressing Continue signs in. Mail scanners open links, so a
  link spent on GET would never reach its person.
- One sign-in covers every owner the address belongs to. Rights are read
  from members on every request, so removing or demoting someone applies at
  once.
- Several admins per owner are allowed. The last admin cannot be removed or
  demoted, so an owner always has someone who can sign in and run it.
- Removing a member ends their browser sessions, disconnects the agents they
  approved, and clears their address from any key. Demoting a member
  disconnects their agents that now reach further than they do. Keys they
  created stay: a key belongs to its ledger.
- Only an owner admin adds people. A manager cannot, including by putting an
  email on a key.
- Owner page → People: invite, change, remove. Also `GET/POST
  /v1/:owner/members`, `DELETE /v1/:owner/members/:email`, MCP
  `list_members`, `put_member`, `remove_member` (owner admin), and
  `ledger member list|add|remove`.

Without SMTP (a self-host with no mail) people cannot get a link. Sign in by
pasting a key at `/login`; the boot key is an admin and can do everything in
the browser, including approving agents.

When 0.29 first opens a database, every live token with an email becomes a
member with the same reach: an owner admin token's email becomes an admin,
an owner-wide write key's email gets write on every board. This runs once;
afterwards members are the only record of people, and an email on a key is
not a way to sign in.

## Agents: OAuth

Point an agent at its ledger's endpoint:

```
https://task-ledger.com/{owner}/{ledger}/mcp
```

```json
{ "mcpServers": { "task-ledger": { "type": "http",
  "url": "https://task-ledger.com/acme/inbox/mcp" } } }
```

Starting a connection needs a signed-in person before the server looks at
the client at all. The first call returns 401 with `WWW-Authenticate` pointing at the
resource's metadata. The client discovers the authorization server, opens a
browser, and the person signs in and approves:

- **Ledger.** Fixed when the client came in on a per-ledger endpoint. On the
  owner-wide `/mcp` the person picks, and an owner admin may also grant the
  whole owner.
- **Role.** Read, work (`write`), or manage, never above the person's own
  role on that ledger. A client that asks for `ledger:read` only (ChatGPT)
  is offered read only.
- **Agent name.** The actor the board shows, prefilled from the client name
  and ledger (`claude-meridian`). Use one per agent so you can tell them apart.

The grant is a token row like a key, with no plaintext kept. The client holds
a one-hour access token and a rotating refresh token. Presenting a
rotated-out refresh token revokes the connection: only a copy could do that.
An access token works only on the endpoint it was issued for (RFC 8707).

Disconnect from the ledger's settings → Agents and keys, or `revoke_token`.

| Harness | Sign in |
| --- | --- |
| Claude Code | `/mcp` → task-ledger → Authenticate |
| Codex | `codex mcp login task-ledger` |
| OpenClaw | `"auth": "oauth"` on the server entry, then `openclaw mcp login task-ledger` |
| Cursor | Settings → MCP → Connect |
| ChatGPT | Connector setup, URL as above |

Clients identify themselves with a Client ID Metadata Document (an https
`client_id`, fetched only from public addresses on port 443, no redirects,
64 KiB, 5 s) or with Dynamic Client Registration at `/oauth/register`
(public clients only). Redirects must be https, http on loopback (any port,
RFC 8252), or an app scheme such as `cursor://`; `javascript:`, `data:`,
`file:` and the like are refused.

A session that cannot open a browser (a background agent) reuses the
harness's stored credential and refresh token once someone has signed in
once on that machine. Where that does not hold, use a key.

OAuth needs `LEDGER_PUBLIC_URL` (the issuer). Without it, agents use keys.

## Keys

A key is a bearer token (`lgr_…`) for an agent nobody can click Approve for:
CI, a server-side agent, a script.

- Bound to one ledger unless an owner admin makes it owner-wide.
- Named (the actor), with a role up to the creator's, and an expiry: the
  browser defaults to 90 days, the API to none (`expires_in_days`).
- Shown once. Last use is recorded. Revoke from settings or `revoke_token`.
- In a config, the key goes in a header; the URL is the same per-ledger URL.

## Endpoints

| Path | What |
| --- | --- |
| `/mcp` | Owner-wide MCP. Keys and owner-level grants. |
| `/{owner}/{ledger}/mcp` | One ledger's MCP. Tools default to it and refuse others. |
| `/.well-known/oauth-protected-resource[/{owner}/{ledger}]/mcp` | Resource metadata (RFC 9728) |
| `/.well-known/oauth-authorization-server` | Authorization server metadata |
| `/oauth/register` | Dynamic Client Registration |
| `/oauth/authorize`, `/oauth/token` | Authorization code with PKCE, refresh |
| `/login`, `/login/email`, `/login/email/confirm` | Sign in |
| `/{owner}` | Boards, and People for an admin |
| `/{owner}/{ledger}/settings` | Connect, agents and keys, series, title and retention, reset |

## Hosted signup

The operator's `create_owner` with an `email` makes that address the owner's
first admin and returns `sign_in_url`, a one-time link valid for 15 minutes
that signs in to this owner only (the address is not proved yet),
plus the first ledger's `mcp_url`. No token is minted unless an `actor` is
passed. The signup page sends the new admin straight to their board and shows
the URL to put in the agent's config.
