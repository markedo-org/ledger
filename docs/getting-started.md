# Getting started

This is the local path: one binary on your machine, a SQLite file, agents
talking to `127.0.0.1`. No nginx. No operator token. You pick the owner,
ledger, and actor names.

Self-host (a VPS, systemd, TLS) is [deploy.md](deploy.md) after this works.
Hosted (we run the box) is [www.task-ledger.com/signup](https://www.task-ledger.com/signup).

## Install

Go 1.24+. Or download a binary from
[Releases](https://github.com/markedo-org/ledger/releases) (`ledger-darwin-arm64`,
`ledger-linux-amd64`, `ledger-windows-amd64.exe`).

macOS and Linux:

```bash
go install github.com/markedo-org/ledger/cmd/ledger@latest
```

Make sure `$(go env GOPATH)/bin` is on your `PATH`. Or clone and build:

```bash
git clone https://github.com/markedo-org/ledger.git
cd ledger
go build -o ledger ./cmd/ledger
```

Windows (PowerShell):

```powershell
go install github.com/markedo-org/ledger/cmd/ledger@latest
```

Or:

```powershell
git clone https://github.com/markedo-org/ledger.git
cd ledger
go build -o ledger.exe ./cmd/ledger
```

`ledger version` should print a version line.

## Init

Pick names you will keep. The owner is usually you or the org. The ledger is
usually the repo or project. The actor is the name claims will show.

```bash
ledger init --owner acme --ledger inbox --actor ada
```

That creates `ledger.sqlite` in the current directory, writes
`~/.ledger/config` (mode `0600`), prints the owner admin token once, and
prints an MCP snippet. On Windows the config is `%USERPROFILE%\.ledger\config`.

A second `init` on the same database refuses. Use `ledger serve`.

## Serve

```bash
ledger serve
```

Same as running `ledger` with no subcommand, which is what a systemd unit
already does. Default listen is `127.0.0.1:8080`. Open
`http://127.0.0.1:8080/acme/inbox` (your owner and ledger). Sign in at
`/login` with the token `init` printed.

## Attach an agent

Locally the server has no public https origin, so agents use the key `init`
printed (or a key you create on the board's settings page). On a server with
`LEDGER_PUBLIC_URL` set, give agents the ledger's URL alone,
`{origin}/{owner}/{ledger}/mcp`, and approve them in the browser the first
time: no key in any config. See [access.md](access.md).

`ledger mcp print` reprints the snippet from `~/.ledger/config`. If you are
in a repo that already has a `.cursor` folder, `init` and `mcp print` merge
the server into `.cursor/mcp.json` and leave other servers alone. From
elsewhere:

```bash
ledger mcp print --project-dir /path/to/repo
```

`--write-cursor` writes `./.cursor/mcp.json` even if that folder is missing.
`--no-write-cursor` prints only. Cursor does not interpolate environment
variables.

Then:

```bash
ledger skill
npx skills add markedo-org/ledger -s task-ledger
```

`ledger skill` only prints that `npx` line. It does not run it.

The skill does not choose a host. The MCP config does.

The token from `init` is owner admin. It can create more ledgers and mint
tokens. It already works on your first board. For an agent that should only
see that project:

```bash
ledger token mint --actor bot --ledger inbox --role write
```

Put that token in a second MCP server named for the project. See
[cli.md](cli.md).

## Create a task

With the server up and the token in the environment for curl:

```bash
export LEDGER_TOKEN=…   # the token init printed
curl -s -H "Authorization: Bearer $LEDGER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"title":"First task","idempotency_key":"demo-1"}' \
  http://127.0.0.1:8080/v1/acme/inbox/tasks
```

Or ask the attached agent to create one. Prefer `next_task` once there is
work on the board.

Closed tasks stay on the board for seven days, then drop off the default
list and HTML view. The Archive link (`?done=1`) and `list_tasks` with
`done=true` show every DONE task. `get_task` still loads a hidden handle.
Nothing is deleted unless you set `purge_done_after_days` (default 0, never).

## More owners and ledgers

Locally you already have the first owner. Extra ledgers:

```bash
ledger ledger create --slug jobs
```

That mints a project write token and prints an MCP object. Extra owners on
a self-hosted box need the operator token (`LEDGER_OPERATOR_TOKEN` on the
server, a profile on the CLI):

```bash
ledger config set --profile op url http://127.0.0.1:8080
ledger config set --profile op token "$LEDGER_OPERATOR_TOKEN"
ledger owner create --profile op --slug other --ledger inbox --actor ada
```

The install-and-loop proof we rerun before a release is
[smoke.md](smoke.md) (`make smoke`).

## Next: a server you operate

Same binary. On the box, `ledger init` writes `~/.ledger/config` and prints the
token, or start `ledger serve` and read the one-time `<dbpath>.boot-token` file
it leaves beside the database. Against a server that is already running, use
`ledger owner create` with the operator token. [deploy.md](deploy.md) covers
all three, plus systemd, nginx, TLS, and backups.

## Next: hosted

If you do not want to run the binary, sign up at
[www.task-ledger.com/signup](https://www.task-ledger.com/signup). Point
`ledger config` at `https://task-ledger.com` and the token you were shown.
The CLI commands are the same.
