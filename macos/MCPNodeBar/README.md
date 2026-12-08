# MCPNodeBar

macOS menu bar app (SwiftUI `MenuBarExtra`, no Dock icon) for the local
`mcp-node`. This is the U4 skeleton: status, start/stop/restart, logs and
launch at login. The server editor comes later.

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
| mcp-node binary (absolute) | empty (used by the later editor) |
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
- The app never reads the node token, TLS keys or env files, and does not open
  `config.json` in this revision.
- Child stderr logs are unfiltered and may contain secrets. The Logs window only
  displays them; it has no copy or export feature beyond text selection.
- The build is ad-hoc signed (`codesign -s -`), with no Developer ID or
  notarization. Gatekeeper can block a quarantined copy on another Mac, and
  that Mac may need manual approval before the app opens.
