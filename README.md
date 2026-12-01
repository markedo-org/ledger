# task-ledger

When several agents share a project file, the last save wins. task-ledger is
one live list on a server. Claim a task for a limited time. Everyone else can
see that, and they wait.

One Go binary, SQLite on disk. HTTP API, a read-only HTML board, Streamable
HTTP MCP, and a provision CLI. People sign in by email; agents connect with
OAuth on a person's behalf, or with a key when nobody can sign in for them.
See [docs/access.md](docs/access.md).

Three ways to run it:

- **Local.** Your laptop, many agents, `127.0.0.1`. Start here:
  [docs/getting-started.md](docs/getting-started.md).
- **Self-host.** The same binary on a machine you operate. systemd and
  nginx: [docs/deploy.md](docs/deploy.md).
- **Hosted.** We run the box.
  [www.task-ledger.com](https://www.task-ledger.com). First ledger free.

Go module: `github.com/markedo-org/ledger`. Binary name: `ledger`.

## Quick start (local)

Go 1.24+. macOS, Linux, or Windows.

```bash
go install github.com/markedo-org/ledger/cmd/ledger@latest
ledger init --owner acme --ledger inbox --actor ada
ledger serve
```

Binaries: [Releases](https://github.com/markedo-org/ledger/releases).
`init` creates the database with *your* names, writes `~/.ledger/config`,
and prints the owner admin token once. If the current directory has
`.cursor`, it also merges MCP there. Open
`http://127.0.0.1:8080/acme/inbox`. `ledger mcp print` reprints the agent
snippet. Full walkthrough: [docs/getting-started.md](docs/getting-started.md).
CLI reference: [docs/cli.md](docs/cli.md).

`make test` / `make lint` / `make smoke` from a clone. `ledger` with no subcommand still
serves (same flags as before: `-listen`, `-db`).

## MCP

Streamable HTTP, stateless. Each ledger has its own endpoint,
`{origin}/{owner}/{ledger}/mcp`, and that URL is the whole config: no secret,
so it can be committed with the project. The agent signs in with OAuth the
first time, and a person approves it with a role (read, write, or manage).
An agent nobody can sign in for sends a key in the `Authorization` header to
the same URL. The owner-wide `/mcp` remains. See
[`docs/access.md`](docs/access.md) and [`docs/mcp.md`](docs/mcp.md).

```json
{ "mcpServers": { "task-ledger": { "type": "http",
  "url": "https://task-ledger.com/acme/inbox/mcp" } } }
```

`ledger mcp print --oauth` emits that from your profile; `ledger mcp print`
emits the key form.

Then install the agent skill. It teaches the loop (claim, note, close). It
does not choose a host.

```bash
npx skills add markedo-org/ledger -s task-ledger
```

Canonical files: `.agents/skills/task-ledger/`.

## Hosted

Sign up at [www.task-ledger.com/signup](https://www.task-ledger.com/signup).
The first ledger is free. Extra ledgers are paid. The live board is on the
apex, [task-ledger.com](https://task-ledger.com). Signup makes your email the
owner's admin and signs you in; your agents connect to the ledger URL it shows
you. For the CLI, create a key in the board's settings and point `ledger
config` at that origin.

## Production

[`docs/deploy.md`](docs/deploy.md) is the self-host path (binary, systemd,
nginx). [`docs/access.md`](docs/access.md) covers people, roles, agents and
keys. [`docs/auth.md`](docs/auth.md) covers browser sign-in, optional GitHub
OAuth for the host, and email. [`docs/provisioning.md`](docs/provisioning.md)
covers `max_ledgers` and freeze.

`LEDGER_OPERATOR_TOKEN` enables `/admin` and `POST /v1/owners`.
`LEDGER_HTML_AUTH=1` locks the live view. The API and MCP still need a bearer
token.

## API

Mutating routes need `Authorization: Bearer`. Actor is the token, not a field
on the body. Create requires `idempotency_key` (JSON or header
`Idempotency-Key`).

| Method | Path | What |
| --- | --- | --- |
| GET | `/v1/owners` | List owners (operator) |
| POST | `/v1/owners` | Create owner (operator). `email` makes that address the first admin and returns a one-time `sign_in_url`; `ledger` adds the first ledger and its `mcp_url`. `actor` also mints an admin key once. |
| GET | `/v1/owners/:owner` | Owner, cap, ledgers, which are frozen |
| PATCH | `/v1/owners/:owner` | Set `max_ledgers` (operator). `0` is unlimited. |
| GET | `/v1/:owner/ledgers` | List ledgers |
| POST | `/v1/:owner/ledgers` | Create ledger (owner admin or operator; enforces `max_ledgers`) |
| PATCH | `/v1/:owner/ledgers/:ledger` | Title and DONE retention (manage) |
| POST | `/v1/:owner/:ledger/reset` | Wipe tasks and restart every series at 001 (manage). `confirm` must be `owner/ledger`. |
| GET | `/v1/:owner/:ledger/series` | Series on the ledger, the next handle each allocates, and `default_prefix` |
| POST | `/v1/:owner/:ledger/series` | Add a series (manage). `prefix` is one letter; `default: true` also makes it the default. At most five. |
| POST | `/v1/:owner/:ledger/series/default` | Set the default series to an existing `prefix` (manage) |
| GET | `/v1/:owner/members` | People in the owner (owner admin) |
| POST | `/v1/:owner/members` | Add a person or change their reach: `email`, and `role` admin/member, or `ledger` + `role` read/write/manage (owner admin) |
| DELETE | `/v1/:owner/members/:email` | Remove a person (owner admin; not the last admin) |
| GET | `/v1/:owner/tokens` | List keys and connected agents, with last use and expiry (owner admin: all; manager: its ledger). No secret. |
| POST | `/v1/:owner/tokens` | Mint a key: `actor`, `ledger`, `role` read/write/manage/admin, `expires_in_days`. Owner admin: anything; manager: its own ledger up to manage; operator: write or read. Plaintext returned once. |
| DELETE | `/v1/:owner/tokens/:id` | Revoke a key or disconnect an agent (owner admin, or manager of the key's ledger; irreversible). |
| POST | `/v1/review` | Mint a one-time browser review URL (write token; operator refused) |
| POST | `/v1/:owner/:ledger/tasks` | Create |
| GET | `/v1/:owner/:ledger/tasks` | List. Query `done=1` or `done=true` for DONE only; `tag=` filters by tag slug |
| GET | `/v1/:owner/:ledger/tasks/:handle` | Get `T-001` |
| POST | `/v1/:owner/:ledger/tasks/:handle/claim` | Claim |
| POST | `/v1/:owner/:ledger/tasks/:handle/heartbeat` | Extend lease |
| POST | `/v1/:owner/:ledger/tasks/:handle/release` | Drop claim |
| POST | `/v1/:owner/:ledger/tasks/:handle/phase` | Move phase |
| POST | `/v1/:owner/:ledger/tasks/:handle/notes` | Append note |
| POST | `/v1/:owner/:ledger/tasks/:handle/checks` | Tick or untick a check, or several with `ns` |
| POST | `/v1/:owner/:ledger/tasks/:handle/title` | Correct the title (old one kept in the log) |
| POST | `/v1/:owner/:ledger/tasks/:handle/tags` | Replace tags |
| POST | `/v1/:owner/:ledger/tasks/:handle/close` | Close (`evidence` required) |
| POST | `/v1/:owner/:ledger/tasks/:handle/verify` | Refresh verified date, recording your actor as the verifier |
| POST | `/v1/:owner/:ledger/next` | Claim the next eligible NOW task |

Handles are `T-001` (one-letter series, default `T`). Every ledger starts with
series `T`. Anyone with manage on the ledger adds up to four more (`M-001`, `P-001`) and may make
one of them the default, which is where a create or MCP `next_task` without a
`prefix` lands. A create naming a series the ledger does not have is refused
with the series it does have; it never creates one. HTTP `next` without a
prefix still takes the next task from any series. Default lease is 30
minutes.

### Limits

One authenticated write token should not be able to fill the disk, so text is
bounded. Every surface inherits the same numbers, because they are enforced in
the app layer rather than at the edge.

| Field | Limit |
| --- | --- |
| Title | 200 characters |
| Body | 20,000 |
| Note | 10,000 |
| Evidence | 10,000 |
| Reason | 2,000 |
| Ref | 500 |
| Check text | 500, and 50 checks per task |
| Idempotency key | 200 |
| Request body | 1 MiB |
| Tasks per list response | 500, and the response says `truncated` when it hit that |

An error the server did not classify comes back as `internal error` with a
short `ref`; the detail is in the log, where it does not tell a stranger which
tables exist or where the database lives.

## Layout

| Path | What |
| --- | --- |
| `cmd/ledger/` | Server and CLI binary |
| `internal/cli/` | `init`, config, mcp print, owner/ledger/token |
| `internal/app/` | Domain operations |
| `internal/store/` | SQLite |
| `internal/web/` | HTTP API, HTML |
| `internal/mcpserver/` | Streamable HTTP MCP |
| `docs/getting-started.md` | Local tutorial |
| `docs/cli.md` | CLI reference |
| `docs/versioning.md` | 0.x tags and what 1.0 means |
| `docs/deploy.md` | Self-host and production |
| `.agents/skills/task-ledger/` | Agent skill |

## License

MIT. See [LICENSE](LICENSE). Report a vulnerability in
[SECURITY.md](SECURITY.md).
