# MCPNodeBar

macOS menu bar app (SwiftUI `MenuBarExtra`, no Dock icon) for the local
`mcp-node`: status, start/stop/restart, logs, launch at login and a server
editor (add, edit, remove stdio servers).

## Build and test

```sh
cd macos/MCPNodeBar
swift build
swift test
scripts/build-app.sh      # release build -> build/MCPNodeBar.app, ad-hoc signed
```

Requires macOS 14+ and the Swift toolchain from Xcode. No third-party dependencies.

## Install

Copy `build/MCPNodeBar.app` to `/Applications` and open it. "Launch at login"
(`SMAppService.mainApp`) may only work from `/Applications`; the menu and
Settings window show its status and any error. Approve it in System Settings,
Login Items if it reports "requires approval".

## Settings

Open "Settings..." from the menu (stored in UserDefaults):

| Setting | Default |
| --- | --- |
| Config path | `~/.local/share/mcp-node/config.json` |
| Status socket path | empty (feature off: grey dashed icon) |
| launchd label | `local.mcp-node` |
| Plist path | `~/Library/LaunchAgents/local.mcp-node.plist` |
| mcp-node binary (absolute) | `~/.local/share/mcp-node/bin/mcp-node` (empty = default; used for `probe` and `check`) |
| Gateway admin import URL | empty ("Open gateway import" disabled) |
| Log directory | `~/.local/share/mcp-node/logs` |

Set the status socket path to the node's `status_socket` value to get status.

## Behavior

- Icon: green running, yellow degraded (errors or crashes in the last 15 min),
  grey filled stopped or unreachable, grey dashed socket not configured.
- Status is read with `GET /status` (contract v1) over the Unix socket, 2 s
  timeout, every 5 s while the menu is open and every 30 s otherwise. Other
  versions are rejected and shown as an error.
- Start, Stop and Restart run `/bin/launchctl` with argument arrays
  (`bootstrap gui/<uid> <plist>`, `bootout gui/<uid>/<label>`,
  `kickstart -k gui/<uid>/<label>`); Stop asks for confirmation.
- Logs window tails the last 500 lines of `launchd.err.log` and `*.stderr.log`.

## Security notes

- The status socket is mode 0600 and same-UID only; the app only reads it.
- The app never reads the node token, TLS keys or env files. It reads and
  rewrites `config.json` only through the server editor below.
- Child stderr logs are unfiltered and may contain secrets. The Logs window only
  displays them; it has no copy or export feature beyond text selection.
- The build is ad-hoc signed (`codesign -s -`), with no Developer ID or
  notarization. Gatekeeper can block a quarantined copy on another Mac, and
  that Mac may need manual approval before the app opens.

## Server editor

Menu, "Servers..." lists the servers in `config.json` (name, command, tool count,
description) with Add, Edit and Remove. The form covers description, command
(with "Choose..."), arguments (one per line), plain env (`KEY=VALUE` lines),
secret env (key plus secure value rows), call timeout and max concurrency.

Flow:

1. "Discover tools" runs `mcp-node probe -server-file <file>` (20 s limit, whole
   process group killed on timeout). The candidate and, if you entered secrets, a
   temporary 0600 env file live in a fresh 0700 temp directory that is always
   deleted; stale `mcpnodebar-probe-*` directories are removed at app start. No
   tool is ever called. All tools start unchecked; use "Select all" or add names
   manually. Discover is disabled while command, args or env are invalid. A new
   server needs at least one checked tool; an existing server may keep an empty list
   (the editor warns that it then allows nothing).
2. Save asks for confirmation (shared or existing secrets files are listed there as
   warnings and Save then replaces them), then writes a candidate `config.json.tmp-*`
   (0600, fsync) next to the live file and runs `mcp-node check -config <candidate>`.
   New secrets are first written to a 0600 temp file next to their target; the
   candidate points at it for the check. Only after the check passes are the
   secrets renamed into place and the candidate renamed over `config.json`
   (directory fsync). A copy of the previous file is kept as
   `config.json.bak-<UTC timestamp>` (0600); the newest 10 such backups are kept.
3. If `check` fails (or the mcp-node binary is missing), the live config and any
   existing secrets file were never touched: temp files are deleted and the check
   message is shown.
4. On success the app offers "Restart node now?" (launchctl kickstart) and then
   "Next: import in gateway". New servers are imported disabled; run Check and
   enable them in the gateway admin.

Binary: the editor runs `check` and `probe` with `ProgramArguments[0]` of the
configured launchd plist when readable; if it differs from the Settings binary the
Servers window shows a warning. Otherwise the Settings path is used.

Remove deletes the entry from `config.json` through the same candidate, check and
backup path. It does not delete the server's env file, and the gateway record
must be deleted in the admin.

Safety:

- Secrets are written only to an env file (default `<config dir>/<server>.env`,
  created 0600) and referenced by `env_file`. They never go into `config.json`,
  the UI after saving, or logs. Existing secret values are never shown; adding
  secret rows on edit replaces the whole file after confirmation. An unreadable
  existing secrets file aborts the save. The node trims whitespace around each
  env-file line, so trailing spaces in a secret value are lost.
- Launcher refusal (`npx`, `pnpx`, `bunx`, `uvx`, `npm exec`/`x`, `pnpm dlx`,
  `yarn dlx`, `bun x`, `uv tool run`, `uv run --with`, `env <launcher>`,
  `sh|bash|zsh -c`, also via symlinks and in any letter case) is an advisory policy
  reminder, not a security boundary: the node documentation requires pinned
  executables, and the node itself does not enforce this.
- Args and plain env are edited as structured rows, so empty and multi-line
  arguments and env values with surrounding spaces are written back unchanged.
  `call_timeout` and `max_concurrency` are left as they were unless edited; empty or
  0 concurrency omits the key (node default 1). Durations accept everything Go's
  `time.ParseDuration` accepts.
- Only `servers` is edited. All other fields are written back unchanged. A config
  with any field this app does not know (top level or per server) opens read-only
  with the reason shown, so nothing is dropped silently.
- Editing the config does not restart the node; the running node keeps its old
  config until restarted.
