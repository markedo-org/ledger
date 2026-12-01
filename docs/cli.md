# CLI

The `ledger` binary is the server and the provision tool. Agents still use
MCP. This CLI is for humans: first owner, extra ledgers, tokens, MCP
snippets.

## Serve

No subcommand, or `ledger serve`, starts the HTTP/MCP process. Flags are
unchanged: `-listen`, `-db`, `-boot-owner`, `-boot-ledger`, `-boot-actor`,
`-version`. Existing systemd units keep working.

`ledger init` is the only command that writes SQLite itself. Everything
else talks HTTP to a running server.

## Config

File: `~/.ledger/config` (Windows: `%USERPROFILE%\.ledger\config`). Override
with `LEDGER_CONFIG`. Mode `0600`. AWS-style profiles.

```
[default]
url = http://127.0.0.1:8080
token = lgr_…
owner = acme
ledger = inbox

[hosted]
url = https://task-ledger.com
token = lgr_…
owner = acme
```

```bash
ledger config path
ledger config show [--profile name]
ledger config set [--profile name] url|token|owner|ledger <value>
```

`--profile` or `LEDGER_PROFILE` selects a profile. `LEDGER_URL` and
`LEDGER_TOKEN` override the file (useful in CI). Do not commit the file.

A token typed as an argument is kept by your shell's history file and is
visible in the process list while the command runs. Two ways to avoid that:

```bash
ledger config set token @/path/to/token.txt   # read the file
ledger token mint --actor bot | ledger config set token -   # read stdin
```

Both trim surrounding whitespace, so a file with a trailing newline is fine.

## Commands

| Command | What |
| --- | --- |
| `ledger init --owner --ledger --actor` | Empty DB: boot those names, write config, print token and MCP. Writes `.cursor/mcp.json` if `.cursor` exists, or with `--project-dir` |
| `ledger serve` | Run the server |
| `ledger mcp print` | Print Cursor/Claude MCP JSON from the profile. Writes `.cursor/mcp.json` if `.cursor` exists |
| `ledger mcp print --project-dir PATH` | Write `PATH/.cursor/mcp.json` (creates `.cursor` if needed) |
| `ledger mcp print --name KEY` | MCP server key in the JSON (default `task-ledger-admin`, or `task-ledger-<ledger>`) |
| `ledger mcp print --write-cursor` | Write `./.cursor/mcp.json` even if `.cursor` is missing |
| `ledger mcp print --no-write-cursor` | Print only |
| `ledger skill` | Print `npx skills add markedo-org/ledger -s task-ledger` (does not run it) |
| `ledger version` | Print version, commit, and build date |
| `ledger owner create --slug` | Operator. Optional `--max-ledgers`, `--ledger`, `--title`, `--actor`, `--email` mint owner admin |
| `ledger owner list` | Operator |
| `ledger owner set-max --max-ledgers N` | Operator. `0` is unlimited |
| `ledger ledger create --slug` | Owner admin. Mints a bound write token and returns `mcp` |
| `ledger ledger list` | Owner admin or operator |
| `ledger ledger set --slug [--title] [--archive-done-after-days N] [--purge-done-after-days N]` | Owner admin. Title and per-ledger DONE retention. `0` means never |
| `ledger ledger reset --slug --confirm owner/ledger` | Owner admin. Wipes tasks and restarts every series at 001. Tokens stay. |
| `ledger ledger series list --slug` | Series on the ledger, the next handle each allocates, and the default. Any token on the ledger. |
| `ledger ledger series add --slug --prefix M [--default]` | Owner admin. Adds a one-letter series numbered from 001, at most five per ledger. `--default` also makes it the default. |
| `ledger ledger series default --slug --prefix M` | Owner admin. Which existing series a create or next without a prefix uses. |
| `ledger token mint --actor [--ledger] [--role write] [--email]` | Owner admin. Role is `write`, `read`, or `admin`. `read` requires `--ledger`. Operator may mint write or read, not admin. Returns plaintext and id once. |
| `ledger token list [--owner slug] [--profile name]` | Owner admin. Id and metadata only. |
| `ledger token revoke --id <token id> [--owner slug] [--profile name]` | Owner admin. Irreversible. A token cannot revoke itself. |

`init --write-cursor` also merges the admin MCP server into
`./.cursor/mcp.json`.
