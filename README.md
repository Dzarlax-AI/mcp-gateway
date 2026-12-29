# MCP Gateway

[![CI](https://github.com/Dzarlax-AI/mcp-gateway/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Dzarlax-AI/mcp-gateway/actions/workflows/ci.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/Dzarlax-AI/mcp-gateway)](go.mod)
[![License: MIT](https://img.shields.io/github/license/Dzarlax-AI/mcp-gateway)](LICENSE)

One self-hosted endpoint between your AI clients and all your MCP servers.
Connect Codex, Claude Code or another client once, then add servers, choose what
each client may use, and keep credentials in one place.

![Servers page of the admin, with demo data](docs/screenshots/servers.jpg)

[Quick start](#quick-start) · [How it works](#how-it-works) ·
[Configuration](#configuration) · [Documentation](#documentation) ·
[Security](#security)

## Why

Without a gateway, every AI client needs the address and credentials of every MCP
server, and loads all their tool definitions into its context before it knows
what it needs. The gateway keeps the servers in one registry and shows each
client a small, fixed set of tools for finding and calling the rest.

I built it for my own collection of MCP servers after reading Uber Engineering's
[Designing MCP Gateway](https://www.uber.com/re/en/blog/designing-mcp-gateway/).

## Features

- **Add servers without reconnecting clients.** A new server is available in open
  sessions as soon as you enable it and grant its tools.
- **Schemas on demand.** Clients search for a tool and load its schema only when
  they need it.
- **Permissions per client.** Each client gets its own key and an exact list of
  tools. New keys, servers and tools start with no access. Clients migrated from
  an older version keep shared access until you
  [restrict them](docs/deployment/agent-acl.md).
- **Credentials stay on the server.** Upstream secrets are encrypted in SQLite or
  PostgreSQL. Clients never see them.
- **Parallel reads.** Up to eight independent read operations in one request.
- **Local stdio servers.** [`mcp-node`](docs/deployment/mcp-node.md) runs them on
  your own machine and connects it to the gateway privately over Tailscale.
- **Shared Agent Skills.** Serve [skills](docs/deployment/skills.md) from one
  directory and choose which client sees which.
- **OAuth for web clients.** Claude and ChatGPT can connect through
  [Cloudflare Access](docs/deployment/chatgpt-oauth.md).

## Quick start

Both options run the gateway on your computer with SQLite and make it available
only there. The commands work in bash and zsh and need OpenSSL.

### With Docker

Needs Docker Compose 2.23 or newer.

```sh
mkdir mcp-gateway && cd mcp-gateway
curl -fsSLo compose.yml https://raw.githubusercontent.com/Dzarlax-AI/mcp-gateway/v0.1.0/examples/local/compose.yml
(umask 077; cat > .env <<EOF
GATEWAY_SECRET_KEY=$(openssl rand -base64 32)
GATEWAY_ADMIN_TOKEN=$(openssl rand -hex 32)
GATEWAY_CODEX_TOKEN=$(openssl rand -hex 32)
EOF
)
docker compose run --rm setup
docker compose up -d
```

Create `.env` only once and keep it: without `GATEWAY_SECRET_KEY`, stored credentials
cannot be decrypted. Open <http://127.0.0.1:8091/admin/servers>, sign in with
`GATEWAY_ADMIN_TOKEN` from `.env` and add a remote MCP server. Then create a key on
**Connection**, choose its tools and [connect your client](#connect-a-client).

MCP servers that listen on your computer's `127.0.0.1` are not reachable from the
container. For those, build from source.

To delete this installation with all its data, run
`docker compose --profile setup down -v`.

### From source, with a demo server

This also starts a demo MCP server, so you can try the gateway before connecting
anything real. You need Git and the Go version from [go.mod](go.mod) or newer.

**1. Build**

```sh
git clone https://github.com/Dzarlax-AI/mcp-gateway.git
cd mcp-gateway
go build -o .runtime/ ./cmd/mcp-gateway ./cmd/registry ./cmd/demo
```

**2. Create settings and the database.** Run this step once. It writes new secrets
to `.runtime/gateway.env`, which Git ignores.

```sh
chmod 700 .runtime
cat > .runtime/gateway.env <<EOF
export GATEWAY_STORAGE=sqlite
export GATEWAY_SQLITE_PATH=$(printf %q "$PWD/.runtime/gateway.db")
export GATEWAY_SECRET_KEY="$(openssl rand -base64 32)"
export GATEWAY_CODEX_TOKEN="$(openssl rand -hex 32)"
export GATEWAY_ADMIN_TOKEN="$(openssl rand -hex 32)"
export GATEWAY_ADMIN_ADDR=127.0.0.1:8091
export GATEWAY_TOOL_SEARCH_ENABLED=true
export GATEWAY_READ_BATCH_ENABLED=true
export DEMO_UPSTREAM_TOKEN="$(openssl rand -hex 32)"
EOF
chmod 600 .runtime/gateway.env

. .runtime/gateway.env
.runtime/registry migrate
.runtime/registry import --file config/bootstrap.json
```

> [!IMPORTANT]
> Keep `GATEWAY_SECRET_KEY`. Without it, stored credentials cannot be decrypted.

**3. Start the gateway and the demo server**

```sh
.runtime/demo &
.runtime/mcp-gateway
```

**4. Add the demo server.** Open <http://127.0.0.1:8091/admin/servers> and sign in
with `GATEWAY_ADMIN_TOKEN` from `.runtime/gateway.env`.

1. Under **Add a server**, enter the endpoint `http://127.0.0.1:8081/mcp`, the ID
   `demo` and the description `Echo test server`. Select **Bearer token**, paste
   `DEMO_UPSTREAM_TOKEN` as the secret and create the server.
2. Press **Check**, then switch on the server and its `echo` tool in the
   **Unclassified** group.
3. On **Connection**, create a key under **New client**, tick `echo` and save the
   permissions. Press **Copy key** under **Connect this client**.

**5. Call it.** In a second terminal, in the same directory, paste the client key
at the hidden prompt:

```sh
. .runtime/gateway.env
read -rs MCP_GATEWAY_TOKEN && export MCP_GATEWAY_TOKEN
GATEWAY_DEMO_TOKEN="$MCP_GATEWAY_TOKEN" .runtime/demo -mode client
```

The demo client finds the server, reads the tool's schema and prints the echoed
text. Next, [connect your AI client](#connect-a-client) and add your own servers.

To start again later, run `. .runtime/gateway.env` and repeat step 3.
For PostgreSQL and public HTTPS, follow the
[self-hosting guide](docs/self-hosting.md).

## Connect a client

Create a separate key for each client on the **Connection** page and set it as
`MCP_GATEWAY_TOKEN` in the environment that starts the client. The same page has
ready-made setup for Codex and Claude Code with your gateway's address. The
examples below use the local one.

<details open>
<summary><b>Codex</b></summary>

Add to `~/.codex/config.toml`:

```toml
[mcp_servers.gateway]
url = "http://127.0.0.1:8080/mcp"
bearer_token_env_var = "MCP_GATEWAY_TOKEN"
```

</details>

<details>
<summary><b>Claude Code</b></summary>

Add to `.mcp.json` in your project. Claude Code fills in the variable itself, so
leave it as written:

```json
{
  "mcpServers": {
    "gateway": {
      "type": "http",
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer ${MCP_GATEWAY_TOKEN}"
      }
    }
  }
}
```

See the [Claude Code guide](docs/claude.md) for a smoke test and troubleshooting.

</details>

<details>
<summary><b>Claude and ChatGPT on the web</b></summary>

These need a public HTTPS address and OAuth through Cloudflare Access. See
[connecting Claude and ChatGPT](docs/deployment/chatgpt-oauth.md#connect-claude-and-chatgpt).

</details>

<details>
<summary><b>Any other client</b></summary>

Use Streamable HTTP with exactly one of these headers: `Authorization: Bearer <key>`
or `X-API-Key: <key>`.

</details>

## How it works

```mermaid
flowchart LR
    clients["AI clients"] -->|"client key or OAuth"| gw
    you["You"] -->|"admin"| gw
    subgraph gw["MCP Gateway"]
        direction TB
        policy["Permissions<br/>checked on every call"] --> tools["Find, describe, invoke"]
        registry[("Registry and<br/>encrypted credentials")]
    end
    gw --> remote["Remote MCP servers"]
    gw -->|"Tailscale"| node["mcp-node on your machine"] --> stdio["Local stdio servers"]
```

Clients see only the gateway's own tools:

| Tool | What it does | Available |
| --- | --- | --- |
| `discover_server` | Finds servers the client can use | Always |
| `discover_tools` | Lists a server's tools | Always |
| `get_tool_schema` | Returns the current schema of a tool | Always |
| `invoke_tool` | Checks arguments and calls a tool | Always |
| `search_tools` | Finds tools and returns their schemas in one step | Tool search |
| `invoke_read_batch` | Runs 1–8 independent reads | Read batches |
| `list_skills`, `read_skill` | Offer skills to clients without native support | Skill tools |

An agent that already knows a tool calls it directly. Otherwise it searches once
and reuses the schema. Finding a tool takes an extra round trip, so a smaller
context does not always mean a faster answer.

Permissions are set per client in the admin. Turning a server or tool off applies
to every client.

![Permissions of one client, with demo data](docs/screenshots/clients.jpg)

## Configuration

The gateway is configured with environment variables and does not read `.env` files
by itself. The quick start shows the basic set. These features are off by default:

| Feature | Turn on with | Guide |
| --- | --- | --- |
| Admin | `GATEWAY_ADMIN_ADDR`, needs SQLite or PostgreSQL | [Self-hosting](docs/self-hosting.md) |
| Tool search | `GATEWAY_TOOL_SEARCH_ENABLED=true` | [Tool search](docs/self-hosting.md#optional-tool-search-and-catalog-cache) |
| Read batches | `GATEWAY_READ_BATCH_ENABLED=true`, needs tool search | [Read batches](docs/deployment/classified-batch.md) |
| Skills | `GATEWAY_SKILLS_ENABLED=true`, `GATEWAY_SKILLS_DIR` | [Skills](docs/deployment/skills.md) |
| Skill tools | `GATEWAY_SKILLS_TOOLS_ENABLED=true`, needs skills | [Skills](docs/deployment/skills.md) |
| OAuth for web clients | `GATEWAY_MCP_ACCESS_ENABLED=true` and Access settings | [OAuth](docs/deployment/chatgpt-oauth.md) |
| Admin sign-in through Cloudflare Access | `GATEWAY_ADMIN_AUTH_MODE=cloudflare` and Access settings | [Cloudflare Access](docs/self-hosting.md#cloudflare-access) |
| Private routes to servers | `GATEWAY_UPSTREAM_INTERNAL_ROUTES` | [Internal routes](docs/deployment/internal-routes.md) |
| Local audit log | `GATEWAY_AUDIT_ENABLED=true`, `GATEWAY_AUDIT_DIR` | [Permissions and audit](docs/deployment/agent-acl.md) |

## Documentation

| Topic | Guides |
| --- | --- |
| Install and operate | [Self-hosting](docs/self-hosting.md) · [Secret rotation](docs/deployment/secret-rotation.md) |
| Clients and access | [Claude Code](docs/claude.md) · [Claude and ChatGPT OAuth](docs/deployment/chatgpt-oauth.md) · [Permissions and audit](docs/deployment/agent-acl.md) |
| Servers | [Read batches and the admin](docs/deployment/classified-batch.md) · [Local node](docs/deployment/mcp-node.md) · [macOS menu bar app](macos/MCPNodeBar/README.md) · [Internal routes](docs/deployment/internal-routes.md) · [Pinned mutual TLS](docs/deployment/upstream-mtls.md) |
| Skills | [Serving skills](docs/deployment/skills.md) |
| Project | [Security model](docs/security-model.md) · [Development](docs/development.md) · [Changelog](CHANGELOG.md) |

## Security

The gateway holds credentials for everything behind it, so read the
[security model](docs/security-model.md) before exposing it to the internet.
In particular:

- Put it behind an HTTPS reverse proxy and protect the admin separately.
- Connect only servers you trust. The gateway accepts their `readOnlyHint` as
  given and does not verify that such a tool has no side effects.
- Permissions limit which tools an agent may call. They do not ask for approval
  before a destructive action.
- Calls are never retried automatically. After a timeout, check whether the action
  happened before you repeat it.

To report a vulnerability, follow [SECURITY.md](SECURITY.md).

## Limitations

- Remote servers must use Streamable HTTP. Legacy SSE is not supported, and stdio
  servers need `mcp-node`.
- Upstream servers can use a Bearer token, a custom header or no authentication.
  The gateway does not run an OAuth sign-in to them.
- A normal call has ten seconds to finish.
- Before 1.0, a minor version can contain breaking changes. Read the
  [changelog](CHANGELOG.md) before upgrading.

## Contributing

Issues and pull requests are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first,
then run the main checks:

```sh
go vet ./...
go test -race ./...
```

[Development](docs/development.md) covers the remaining checks and the PostgreSQL
tests.

## License

[MIT](LICENSE) © 2026 Alexey Panfilov
