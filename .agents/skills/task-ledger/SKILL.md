---
name: task-ledger
description: >
  Use the shared task-ledger for multi-agent work. Claim, update, and close
  tasks through MCP. Never edit a generated markdown snapshot. Use whenever
  creating, listing, claiming, deferring, verifying, or closing tasks, when
  more than one agent shares a ledger, or when the user mentions task-ledger,
  the live ledger, or T- handles.
---

# task-ledger

The live MCP server is the write path. Use the task-ledger tools already
attached to this session. Do not pick a URL. Do not wrap the `ledger` binary
as stdio MCP. Do not call the HTTP API unless the human gave you a base URL
and said MCP is down.

The harness config is where the server lives. For one ledger it is a URL
and nothing else, `{origin}/{owner}/{ledger}/mcp`, safe to commit: the
harness signs in with OAuth and keeps the credential itself. An agent nobody
can sign in for (CI, a server) sends a key in an `Authorization` header to the
same URL. This skill does not name a host.

## If the tools are missing, or every call is 401

Stop. Ask the human to connect this harness to the server:

- Claude Code: `/mcp`, pick the task-ledger server, Authenticate.
- Codex: `codex mcp login <server>`.
- OpenClaw: `openclaw mcp login <server>` (the entry needs `"auth": "oauth"`).
- Cursor: Settings → MCP → Connect.

A browser opens and the human approves you, choosing your role. Do not guess
`task-ledger.com` or localhost. Do not invent a token. If this session cannot
open a browser, say so: the human signs in once from an interactive session
on this machine, or gives you a key from the ledger's settings page.

## What you are allowed to do

Your role is set by whoever approved you (or whoever made your key). The
tool list follows it: you are not shown tools you would be refused on.

| Role | You can |
| --- | --- |
| read | list and read tasks |
| write | work tasks: create, claim, note, close |
| manage | everything on your ledger: series (`create_series`, `set_default_series`), title and retention (`set_ledger`), keys and connected agents (`create_token`, `list_tokens`, `revoke_token`), `reset_ledger` |
| owner admin | every ledger, `create_ledger`, people (`list_members`, `put_member`, `remove_member`) |

With manage you run your board: if the humans want series `M-`, add it with
`create_series` (`default: true` so bare creates land there) instead of
asking someone else. Still ask before anything destructive or outward:
`reset_ledger`, a purge setting, revoking another agent, adding a person.

On a per-ledger endpoint every tool defaults to that ledger and refuses any
other. On the owner-wide `/mcp`, pass `ledger` when the owner has several.

`list_tasks` is a thin index (handle, title, phase, size, tags, claimant).
Default list hides DONE older than the ledger's archive window. Pass
`done=true` for every DONE task, and only those. Pass `tag` to keep tasks
with that slug. `get_task` still works on a hidden handle. Do not delete
DONE tasks.

## Tags

A tag is an optional filter chip. It is not a project, not a folder, and
not a ledger. Do not invent a second "project" field.

- At most three. Lowercase slugs, same charset as owner slugs
  (`^[a-z0-9][a-z0-9-]{0,62}$`). Duplicates and blanks are dropped.
  Empty `set_tags` clears.
- Set them on `create_task`. Replace later with `set_tags`. Filter with
  **one** tag only: `list_tasks` `tag=` or the HTML `?tag=` chips. No
  AND, no OR, no colours.
- Isolation (who may write, which agent) is the **ledger** an agent is
  connected to and its role there, never a tag. Extra ledgers are a paid hosted
  feature; do not create one to stand in for a tag.

When to tag:

- **Mixed-purpose board** (several products or hats on one ledger): tag
  on create so a human can filter. Reuse a slug that already appears on
  the board before minting a new one. Examples: `ledger`, `site`,
  `finance`.
- **Dedicated product ledger**: skip a product-name tag. The ledger *is*
  the product. Tag only if that board itself is mixed (for example
  `docs` vs `billing` on that product).

When not to tag:

- Phase, size, claimant, handle, or a file path in a large repo. Those
  already have fields, or they are too fine to filter on.
- A substitute for claiming, for a second series, or for a second board.

If this session's `create_task` has no `tags` field (or a tool this skill
names is missing for your role), the MCP schema is stale. Ask the human to
refresh MCP settings and start a **new chat**. Do not skip the tag.

HTML `/login` is for humans. Agents use MCP, not the session cookie.

When the human wants to see the live board in a browser (Cursor Browser or
otherwise), call `review_url` and open the returned URL. Do not paste the
key into `/login`. Do not put the URL in a task note. The link works once
and expires in 15 minutes, and the browser gets your role on the board.

## TASKS.md in a git repo

If a repo still has a hand-written `TASKS.md`, that is not a ledger snapshot.
Do not treat it as the write path once this server is in use. Do not edit a
file the server generated (`/{owner}/{ledger}.md`). Until the humans migrate,
ask which write path they mean.

If they do ask you to carry that file's items onto the ledger, do not carry its
IDs. The file's `T-NNN` numbering is its own and collides with the handles this
server allocates, so a title like `T-042: fix the webhook` shows two unrelated
IDs on one row and, per rule 11, can never be tidied up. Put the old ID in the
body when provenance matters, or leave it in git history where it already is.
Ask before creating in bulk: duplicates cannot be deleted either, they can only
be closed, so a mistaken import is permanent clutter in DONE.

## Identity

You are the actor the human named when approving you (or the key's actor).
Do not send an impersonation header or an `actor=` field. Two connections
with the same actor name look like one agent on the board, so each agent
gets its own name.

Your OAuth connection renews itself. Keys can expire; if yours stops working
with 401, ask for a new one rather than hunting for an old one.

Cursor chats in one window share one MCP process and one connection. Extra
servers in `.cursor/mcp.json` do not isolate chats. Isolation there is
`claim_id` from `claim_task` / `next_task`, kept in that chat only.

## Rules

1. Claim before you work. Keep `claim_id` from `claim_task` or
   `next_task` in this chat. Pass it on heartbeat, re-claim, release,
   close, phase, `set_check`, and `set_tags` while the lease is live. Do
   not put it in a note or share it. Heartbeat if you will run past the
   lease. Pass `ttl_seconds` when you already know it will be long (max
   24h, default 30m). `add_note` stays open: notes are append-only, so a
   reviewer can comment on a task you hold. If you lose the `claim_id`,
   which happens when a chat is compacted, take the lease back with
   `claim_task` `steal: true` and a reason saying so. That works on your
   own actor, mints a fresh id, and is written to the event log.
2. Intent-shaped operations only. No whole-object PUT.
3. Actor is the token, not a prefix. A series (`T-`, `M-`) is a workstream.
   Omit `prefix` to use the ledger's default series. Pass one only when the
   humans gave you a series to use. `list_series` shows which exist. If a
   create is refused because the series does not exist: with manage, add it
   (`create_series`) if the humans asked for that series; otherwise stop and
   ask someone with manage to add it. Handles cannot be renumbered later, so
   do not fall back to another series without telling the human.
4. `idempotency_key` on every create. Agents retry.
5. Closing needs `evidence`. All checks must be ticked (`set_check`).
6. Moving a task later needs `reason`. A fourth silent deferral is refused
   unless you pass `force`.
7. Prefer `next_task` over list-then-claim.
8. `list_tasks` is a thin index. `get_task` before you act.
9. `verified_at` is set when someone verifies, not at create.
10. Do not delete DONE tasks. Use `list_tasks` with `done=true` to see the archive.
11. The title is a short human summary and nothing else. No handle, no series
    prefix, no ID carried in from somewhere else. The server allocates the
    handle, so `T-042: fix the webhook` puts two different IDs on one row.
    `set_title` corrects a mistake and keeps the old title in the log, but do
    not use it to repurpose a task: create a new one, since a create cannot be
    undone.

## Tools

Tasks: `list_tasks`, `get_task`, `create_task`, `claim_task`, `next_task`,
`add_note`, `set_check`, `set_title`, `set_tags`, `set_phase`, `close_task`,
`verify_task`, `heartbeat_task`, `release_task`, `review_url`, `list_series`,
`list_ledgers`.

Manage: `create_series`, `set_default_series`, `set_ledger`, `reset_ledger`
(`confirm` must be `owner/ledger`; irreversible), `create_token`,
`list_tokens`, `revoke_token`.

Owner admin: `create_ledger`, `list_members`, `put_member`, `remove_member`.
Operator: `create_owner`, `set_max_ledgers`.

Resource `ledger://live` is a markdown snapshot. Read-only.
