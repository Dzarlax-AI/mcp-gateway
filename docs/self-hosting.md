# Self-hosting

## Local SQLite with web admin

Build from the repository root:

```sh
go build -o /tmp/mcp-gateway ./cmd/mcp-gateway
go build -o /tmp/mcp-gateway-registry ./cmd/registry
mkdir -p .runtime
chmod 700 .runtime
export GATEWAY_STORAGE=sqlite
export GATEWAY_SQLITE_PATH="$PWD/.runtime/gateway.db"
export GATEWAY_SECRET_KEY="$(openssl rand -base64 32)"
export GATEWAY_CODEX_TOKEN="$(openssl rand -hex 32)"
export GATEWAY_ADMIN_TOKEN="$(openssl rand -hex 32)"
export GATEWAY_ADMIN_ADDR=127.0.0.1:8091
export GATEWAY_ADMIN_ORIGIN=http://127.0.0.1:8091
export GATEWAY_MCP_EXTERNAL_URL=http://127.0.0.1:8080/mcp
/tmp/mcp-gateway-registry migrate
/tmp/mcp-gateway-registry import --file config/bootstrap.json
/tmp/mcp-gateway
```

`registry migrate` is the only command that creates the SQLite directory and file (mode 0600, WAL journal). The gateway, `registry import/export` and `rotate-secret-key` open only an existing regular owner-only file and never create it or change its journal mode, so run `registry migrate` before the first start. Concurrent writers (gateway and CLI) are serialized with `BEGIN IMMEDIATE`; a writer that cannot take the lock within five seconds fails with a revision conflict and can be retried after re-reading.

Open `http://127.0.0.1:8091/admin/servers`, sign in with the separate admin token, then use `/admin/connection` to issue named client keys. A key can be renamed later under **Client settings**; its value and permissions do not change. The bootstrap's `codex` principal uses `GATEWAY_CODEX_TOKEN`.

The generated environment variables last only for the current shell. Before a persistent installation, retain the encryption key and environment-managed tokens in an owner-only secret file or secret manager. Reuse them when restarting; regenerating the encryption key makes stored secrets unreadable. The process does not load `.env` files automatically. This example binds both listeners to loopback.

### Setup guide and demo server

Until the first client is connected, the admin shows a guide with the next step. Its
first three steps follow the registry. The last one completes on the first
authenticated MCP request of a client that can use at least one tool. The gateway
remembers such clients in memory only, so after a restart a client older than a day
counts as connected. A client whose key comes from the environment has no age: if it is
the only one, the guide returns after a restart until its next request.

`GATEWAY_DEMO_SERVER_URL` is optional. Set it to the loopback address of a running demo
server (`cmd/demo`, or `/demo` in the image) and the guide offers to add that server
while no other is configured. The demo server listens only on loopback, has one tool that
repeats text, and needs no token unless `DEMO_UPSTREAM_TOKEN` is set for it. Leave the
variable unset on a real installation.

## PostgreSQL

Set `GATEWAY_STORAGE=postgres` and `GATEWAY_DATABASE_URL` instead of the SQLite path. Use a dedicated schema `mcp_gateway`, a migration owner and a runtime role. Apply `/registry migrate` explicitly as the owner, then import only into an empty registry. Runtime must have:

- `USAGE` on schema `mcp_gateway`.
- `SELECT` on `mcp_gateway.schema_version`.
- `SELECT, INSERT, UPDATE, DELETE` on `registry_state`, `upstream_secrets` and `client_key_secrets`.

Runtime needs no DDL or unrelated schema access. `CREATE SCHEMA IF NOT EXISTS` in the migration also requires CREATE on the selected database; grant it only during migration and revoke it afterward. Arrange role ownership and connection credentials before executing the migration. Choose TLS settings appropriate to your database network; do not copy a production DSN into source.

Schema v2 is required. A v1-to-v2 migration retains the registry document, revision and upstream ciphertext, and creates the client-key table. Back up the database and original encryption key before upgrades. `registry export` includes hashes and metadata, but is not a complete credential backup.

## Docker

Releases are published as `ghcr.io/dzarlax-ai/mcp-gateway-server` for `linux/amd64`
and `linux/arm64`. To build your own image:

```sh
docker build -t mcp-gateway:local .
```

Without an HTTPS origin the gateway listens only on loopback inside the container, so
publishing its ports with `-p` is not enough. For use on one computer, take
[the local Compose file](../examples/local/compose.yml): a small forwarding container
shares the gateway's network, and Docker publishes the ports only on `127.0.0.1`.
For anything else, set up [public HTTPS](#public-https).

The image runs as UID/GID 65532, with `/mcp-gateway` as entrypoint and `/registry` included. To run an explicit migration, override the entrypoint: `--entrypoint /registry ... migrate`. Supply storage/env settings securely. A mounted SQLite directory must be writable by UID 65532 and database files must be owner-only. Use a read-only root filesystem and drop capabilities; grant writable storage only where needed.

## Public HTTPS

The service's listeners speak HTTP. Put a TLS-validating HTTPS reverse proxy in front of them; do not expose their ports directly to the Internet.

For a deployment at `https://mcp.example.com/gateway/mcp`:

```text
GATEWAY_LISTEN_ADDR=0.0.0.0:8080
GATEWAY_PUBLIC_ORIGIN=https://mcp.example.com
GATEWAY_ADMIN_ADDR=0.0.0.0:8081
GATEWAY_ADMIN_ORIGIN=https://mcp.example.com
GATEWAY_ADMIN_BASE_PATH=/gateway
GATEWAY_MCP_EXTERNAL_URL=https://mcp.example.com/gateway/mcp
```

Route the exact `/gateway/mcp` to port 8080 and `/gateway/admin/` to port 8081, stripping `/gateway` before forwarding. Preserve the canonical Host; Origin checks use explicit settings, not forwarded headers. Keep `/healthz` internal and use the image's `/mcp-gateway healthcheck`. Configure proxy body, concurrency and rate limits for your deployment.

`GATEWAY_MCP_EXTERNAL_URL` is an advertised address, not a routing configuration. Set it to the URL clients actually reach.

## Optional tool search and catalog cache

Set `GATEWAY_TOOL_SEARCH_ENABLED=true` on the gateway process to expose the fifth
`search_tools` tool. It searches enabled, accessible tools and returns matching
definitions and schemas. Existing discovery and invocation tools remain available.

The gateway and admin share an in-memory catalog. A successful **Check connection**
publishes the checked definitions after the registry commit. After explicitly
enabling a newly discovered tool, clients can find and invoke it in their existing
MCP session. Access switches are checked against the current registry on every
request; they do not extend cache freshness. A 60-second TTL refreshes upstream
changes made outside admin checks. Upstream notifications are not used.

Changing from the default four-tool interface to the five-tool interface may
require a one-time client catalog refresh. Subsequent upstream additions do not
require reconnecting. Disable this feature and restart to restore the old live
catalog path. No database migration is needed.


## Optional read batches

Server initialization instructions describe the shortest supported path: invoke
known tools directly, search unknown tools once, and reuse returned schemas.
With both `GATEWAY_TOOL_SEARCH_ENABLED=true` and
`GATEWAY_READ_BATCH_ENABLED=true`, the gateway exposes `invoke_read_batch`.
Classified mode is the only batch policy: `GATEWAY_READ_BATCH_POLICY_MODE` may be
empty or `classified`. A tool is batch-eligible only through its effective
operation type (trusted `readOnlyHint: true` or an operator-approved manual read);
see [classified batch administration](deployment/classified-batch.md). The
batch never grants normal tool access or enables a tool.

```json
{"operations": [
  {"id": "alpha", "server_id": "demo", "tool_name": "read_alpha", "arguments": {}},
  {"id": "beta", "server_id": "demo", "tool_name": "read_beta", "arguments": {}}
]}
```

**Upgrade note:** `file` and `registry` modes and `GATEWAY_READ_BATCH_ALLOWLIST`
were removed. A non-empty allowlist or either mode fails startup; an empty
allowlist is ignored. Switch to `classified` before upgrading. Registry documents
that still carry the legacy `batch_read_*` server fields load normally; the fields
are dropped on read and omitted at the next save, so older binaries can read the
saved document.

Use batches only for independent reads whose behavior the operator has verified.
A single such read can also use a batch. Each batch contains 1–8 unique operation IDs;
at most three operations run concurrently per batch, eight globally for batch
workloads, and four batches are admitted concurrently. Busy requests fail fast.
The ten-second request deadline includes queue waiting and upstream calls.
Current client authorization, switches, argument policy, allowlist and connection
inputs are checked again before each invocation. Already dispatched operations
can finish after revocation. No batch invocation is retried or deduplicated. Batch connections also disable
the SDK automatic multi-round-trip continuation middleware.

Results preserve input ID/order and contain per-item `status`, `dispatched` and
an original MCP `tool_result` when available. Inspect every item and `complete`:
a valid envelope with `isError=false` can contain failed operations.
`upstream_error` also covers unsupported input-required results; inspect the
original result rather than assuming its `isError` must be true. A dispatched
transport error or timeout has an unknown upstream outcome. Results over 64 KiB
per item or the 256 KiB total serialized response budget can be replaced with
`result_omitted`; omission is not success and must not trigger an automatic retry.

The feature is off by default and requires no registry change or SQL migration.
Changing the fixed tool set may require an initial client refresh. Generic `invoke_tool` remains capable of writes and is not marked
read-only. Disabling the batch flag restores the five-tool search interface.

## Cloudflare Access

Protect the browser-facing `/gateway/admin` and `/gateway/admin/*` routes with a
Cloudflare Access application and an explicit administrator access policy. Keep
the origin and admin listener private so requests cannot bypass Access.

The gateway supports two independent admin authentication modes:

- `token` (default): a separate `GATEWAY_ADMIN_TOKEN`, login form and local
  session. This remains available for local installations and recovery on an
  appropriately isolated listener. Access assertions do not authenticate this mode.
- `cloudflare`: direct verification of signed Access application assertions on
  every admin request, including assets, login and logout. No token fallback.

The former `authentik` trusted-proxy mode was removed. **Upgrade note:** switch
to `cloudflare` or `token` before upgrading. `GATEWAY_ADMIN_AUTH_MODE=authentik` or
a non-empty `GATEWAY_ADMIN_TRUSTED_PROXY_CIDRS`, `GATEWAY_ADMIN_ALLOWED_USERS` or
`GATEWAY_ADMIN_ALLOWED_GROUPS` fails startup; empty values are ignored.

For direct Access verification configure only these admin authentication settings
alongside the HTTPS admin origin/listener and optional base path:

```sh
GATEWAY_ADMIN_AUTH_MODE=cloudflare
GATEWAY_ADMIN_ACCESS_ISSUER=https://your-team.cloudflareaccess.com
GATEWAY_ADMIN_ACCESS_AUD=your-admin-application-audience
GATEWAY_ADMIN_ACCESS_ALLOWED_EMAILS=administrator@example.com
```

Use the exact Access application audience for the admin, independently of MCP
OAuth. Emails are exact, case-sensitive matches; a comma-separated list permits
multiple administrators. Duplicate or empty entries are rejected. Clear
`GATEWAY_ADMIN_TOKEN` in this mode.
Incomplete or mixed mode configuration fails startup. The admin listener
requires an HTTPS origin for Cloudflare mode.

The gateway requires exactly one `Cf-Access-Jwt-Assertion` and verifies RS256,
issuer, audience, application token type, expiry, issued-at time, subject and
allowed email. Plain identity headers and native MCP credentials cannot replace
it. JWKS is fetched from the configured issuer over verified HTTPS with redirects
and HTTP proxies disabled. Keys are cached for five minutes; unknown key IDs may
trigger a refresh after a ten-second fetch cooldown. Failed refreshes never
extend the cache. An outage denies requests without a valid cached key.

The local session and CSRF token bind to both signed subject and email, while
assertion validation remains mandatory on every request. A changed identity
cannot submit the previous identity's forms. The gateway does not perform online
revocation checks for otherwise valid assertions.

Sign out requires CSRF, removes the local session, and redirects to the fixed
same-origin `/cdn-cgi/access/logout` endpoint (outside the gateway base path).
Cloudflare handles this endpoint at the edge. Its
[session management documentation](https://developers.cloudflare.com/cloudflare-one/access-controls/access-settings/session-management/)
describes broader Access session revocation. The gateway does not guarantee
immediate global logout or logout from the upstream identity provider; an
existing identity-provider session may make a subsequent login automatic.
Actual edge logout and re-entry must be verified for each deployment.

Before switching an existing installation, verify its edge application, exact
issuer/audience, forwarded assertion and private origin routing. Keep the old
image and private configuration for a scoped rollback. No database migration or
registry reset is needed. A rollback must restore a supported authentication
mode and its matching configuration; do not leave the admin unauthenticated.

Keep browser Access protection separate from native `/gateway/mcp` authentication:
that endpoint accepts gateway Bearer or `X-API-Key` credentials. Optional
Cloudflare Managed OAuth uses a separate MCP route and gateway configuration;
see [MCP OAuth setup](deployment/chatgpt-oauth.md).

Verify browser login, an authenticated admin action, and native MCP connectivity
after changing access rules. Service health alone does not verify authentication.

## Agent permissions

Registry document v2 requires explicit per-principal policy and exact tool ACL. New keys start restricted with no access. OAuth and native credentials resolve to the same policy evaluator. Existing installations require a reviewed explicit migration; see the [ACL runbook](deployment/agent-acl.md). Local audit is opt-in and has explicit degraded status.

## Skills

Optional. `GATEWAY_SKILLS_ENABLED=true` with `GATEWAY_SKILLS_DIR` set to an absolute
path serves Agent Skills from that directory to clients that support them.
`GATEWAY_SKILLS_TOOLS_ENABLED=true` adds two tools for clients that do not. Mount it
read-only. Select skills per client on the Connection page, and clear them before
rolling back to an older binary. See [serving skills](deployment/skills.md).

## Internal upstream routes

Optional. `GATEWAY_UPSTREAM_INTERNAL_ROUTES` (empty by default) lists operator-approved
private addresses as `name=address:port`, for example
`GATEWAY_UPSTREAM_INTERNAL_ROUTES=proxy=10.0.0.2:443`. An HTTPS server may then
select a route by name in the admin Route setting. The endpoint URL and certificate
checks do not change; the public edge is bypassed for that server. An invalid
value stops startup. Set every server back to Public before removing the variable
or rolling back the binary. See [internal routes](deployment/internal-routes.md).
