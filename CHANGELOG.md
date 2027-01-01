# Changelog

Notable changes to MCP Gateway. Versions follow [Semantic Versioning](https://semver.org).
Before 1.0, a minor version can contain breaking changes; they are listed here.

## [0.1.1]

Easier first setup. The registry format and database schema are unchanged.

### Added

- A setup guide in the admin names the next step until the first client is connected:
  add a server, turn on its tools, create a client, connect it. It appears on the
  workspace admin, which needs read batches, and on **Connection**. Installations with
  a working client older than a day do not see it.
- A demo server in the image and the local Compose file. With
  `GATEWAY_DEMO_SERVER_URL` set, the setup guide adds it with one button.

### Changed

- When the gateway confirms that a connection check failed before anything was saved,
  the reason appears next to **Check** and the page stays editable. If the outcome is
  unknown, for example after an error from a reverse proxy, a refresh is still needed.
- The page of a client shows its key buttons and the Codex and Claude Code setup
  under **Connect this client**. It is open until the client has tools.
- Startup errors for a missing, empty or unreadable database name the next step.

### Upgrade

Images for `linux/amd64` and `linux/arm64`:

```sh
docker pull ghcr.io/dzarlax-ai/mcp-gateway-server:0.1.1
```

If you use the local Compose file, download the
[new one](https://raw.githubusercontent.com/Dzarlax-AI/mcp-gateway/v0.1.1/examples/local/compose.yml)
into the same directory, keep your `.env` and run `docker compose up -d`. New
installations follow the
[quick start](https://github.com/Dzarlax-AI/mcp-gateway/blob/v0.1.1/README.md#quick-start).

## [0.1.0]

First public release.

### What it does

- One MCP endpoint for Codex, Claude Code and other Streamable HTTP clients, in
  front of all your MCP servers.
- Tools for finding, describing and calling upstream tools. New servers and tools
  become available in open client sessions.
- Optional tool search, batches of up to eight independent reads, and Agent Skills
  served from a directory you own.
- A separate key and an exact tool list for each client. New keys, servers and
  tools start with no access.
- Web admin for servers, tools, clients and permissions.
- Registry and encrypted credentials in SQLite or PostgreSQL.
- `mcp-node`, which connects local stdio servers over Tailscale with pinned mutual
  TLS, and a macOS menu bar app for it. Both are built from source.
- Optional OAuth for Claude and ChatGPT on the web, and admin sign-in, through
  Cloudflare Access.
- Optional local audit log without arguments, results or credentials.

### Install

Images for `linux/amd64` and `linux/arm64`:

```sh
docker pull ghcr.io/dzarlax-ai/mcp-gateway-server:0.1.0
```

Follow the [quick start](https://github.com/Dzarlax-AI/mcp-gateway/blob/v0.1.0/README.md#quick-start).

### Good to know

- Without HTTPS the gateway listens only on its own loopback address, so a plain
  `docker run -p` does not work. Use the Compose file from the quick start, or an
  HTTPS reverse proxy.
- The gateway does not sign in to upstream servers with OAuth, and does not support
  legacy SSE servers.
- Database migrations are explicit and never run at startup.

[0.1.1]: https://github.com/Dzarlax-AI/mcp-gateway/releases/tag/v0.1.1
[0.1.0]: https://github.com/Dzarlax-AI/mcp-gateway/releases/tag/v0.1.0
