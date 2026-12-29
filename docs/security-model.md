# Security model

The gateway is a privileged bridge to upstream tools. Restricted principals require exact server/tool ACL entries, current authentication, enabled global switches and input validation. Migrated legacy_shared principals retain old shared access until restricted. ACL is not an approval engine for destructive actions.

## Boundaries

- Client requests select registered server/tool IDs, never arbitrary endpoints.
- Remote upstreams require exact HTTPS consent. TLS validation stays enabled; redirects and system HTTP proxies are disabled. Literal loopback HTTP is supported for local upstreams.
- Internal routes are operator-defined private or Tailscale (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`) addresses (`GATEWAY_UPSTREAM_INTERNAL_ROUTES`) selected by name. A tailnet route is reachable by every process on the gateway host that can route to the tailnet, so tailnet targets also need ACL grants, pinned mutual TLS and a credential. The URL, certificate name check and pinning are unchanged; DNS is not used for that connection; an undefined or failing route fails closed without a public fallback. Any HTTPS server allowed in the registry can select a route. For every host the target proxy serves, traffic bypasses edge access policies and edge source-address controls, and the upstream sees the gateway's private address, so define routes only to targets that do not rely on edge-only protection; treat admin write access accordingly. Internationalized host names fail closed. See [internal routes](deployment/internal-routes.md).
- Incoming credentials use exactly one Bearer or X-API-Key header. Client credentials are never forwarded to upstreams.
- Registered upstream servers may share a credential, including environment-backed and encrypted values. Upstream credentials must differ from all gateway client keys. Each encrypted server credential remains bound to its own server ID; updating one saved credential does not update other servers. Revoking the shared value at its provider affects every upstream that uses it.
- Upstream secrets and recoverable client keys use AES-256-GCM with distinct associated data: the server ID for upstream secrets and `client-key:<principal>` for client keys. Server IDs starting with `client-key:` are rejected by registry validation so the two namespaces cannot collide. Client authentication uses a digest; normal registry snapshots do not decrypt client keys.
- Admin authentication is separate. Sessions require CSRF and Origin/Host validation. Reveal is protected POST with no-store responses. Normal list/GET/create responses contain no full client key.
- Upstream schemas/content are untrusted. Arguments are schema-validated; external schema references are not loaded. Tool annotations do not expand access.
- A schema violation is reported to the already-authorized caller as up to three issues naming the field path, the JSON Schema keyword and, for `type`/`required`, the expected/actual JSON type or missing names. Paths include only property names the schema declares (other keys become `*`); argument values are never echoed. Audit events record only the first issue as `violation` (for example `type:/since`).
- Requests, results and operation duration are bounded. Invocation has no automatic retries.

## Direct Access administration

Optional `GATEWAY_ADMIN_AUTH_MODE=cloudflare` uses a verifier and identity allowlist
separate from MCP OAuth. Every request requires one signed application assertion;
local cookies never replace signature/issuer/audience/time/email validation.
Sessions and CSRF bind to subject and email. No token or legacy identity-header
fallback exists. JWKS cache expiry fails closed on fetch failure; rotation uses a
bounded refresh cooldown. An otherwise valid assertion is not checked against an
online revocation endpoint. Native MCP key authentication is unchanged.

Token mode retains its own login, rate limit, session and CSRF flow independently
of SSO headers. The former trusted-proxy header mode was removed.
See [self-hosting](self-hosting.md#cloudflare-access) for settings, edge logout
limits, migration and rollback requirements.

## Optional Access OAuth route

The default-off `/mcp/oauth` route accepts signed Cloudflare Access application
assertions and maps exact configured identities to existing gateway principals.
It does not authenticate opaque forwarded OAuth bearer values as gateway keys.
Native key authentication remains separate. OAuth inherits the principal's
exact ACL or explicit legacy compatibility policy, including applicable legacy argument constraints.
Multiple clients mapped to the same principal have the same effective rights.
The route validates assertions on requests; deleting a principal denies later
admissions. Ordinary and batch calls recheck current access before dispatch; already dispatched operations may finish. No instantaneous identity-provider
revocation guarantee is made for an otherwise valid assertion.

See [the OAuth guide](deployment/chatgpt-oauth.md) for required settings,
origin/edge boundaries and acceptance limits. Keep actual identity mappings and
rendered deployment configuration outside Git.

## Skills

With `GATEWAY_SKILLS_ENABLED=true` the gateway serves operator-owned files from `GATEWAY_SKILLS_DIR` as MCP skills. A skill is an instruction to an agent: write access to that directory is control over every agent that uses it, so mount it read-only and review changes as code. Upstream servers cannot contribute skills.

- Each principal has an exact `skill_allowlist`, empty by default for both access policies. It grants no tools. The current registry is checked on every `skills/list`, `skills/get`, `resources/read`, `list_skills` and `read_skill`.
- Forbidden, unknown and malformed addresses return the same `-32602` answer. Results are marked `cacheScope: private`. The resource template and, with `GATEWAY_SKILLS_TOOLS_ENABLED=true`, the two skill tools are visible to every authenticated client and name no skill. `read_skill` answers forbidden and unknown skills alike with `skill unavailable`; arguments outside its schema fail earlier with `invalid gateway arguments`, whatever skills exist.
- The loader never follows symlinks or leaves the directory, bounds counts and sizes, and publishes the size, digest and content of one read. Anything it cannot represent exactly is refused, not repaired. An unreadable directory serves nothing.
- Server instructions tell models to treat upstream content as data. With the skill tools enabled they make one exception, for text returned by the gateway's own `read_skill`, and state that it never overrides the user, safety rules, confirmations or permissions. Models may still misjudge it, so runtime authorization does not depend on it.
- Digests let clients detect a change between list and read. They are not signatures and do not prove who wrote a skill.
- Anyone allowed to use a skill can read all of its files, so a skill must not contain secrets. Revocation does not remove text a client has already loaded.

See [serving skills](deployment/skills.md).

## Operations

Keep the encryption key outside the database and its backup. Back up both securely; losing either may make stored secrets unrecoverable. Never commit tokens, `.env` files, databases, private keys, or authentication callback URLs. A copied key stays in the system clipboard until another item replaces it; automatic hiding clears only the browser display.

Deleting a key affects later requests, including established sessions, but admitted operations may finish. Environment-managed keys cannot be displayed or deleted in the UI. Existing hash-only keys still authenticate but cannot be recovered.

Reverting to an image older than storage schema v2 is not supported: old binaries expect schema v1 and reject registry document v2. Restore a matching backup instead, and review the actual target version and take a current backup before any rollback.

## Reporting

Do not put secrets or private production data in a public issue. Until a private vulnerability-reporting channel is enabled for the GitHub repository, contact the repository maintainer through a private channel you already have. No specific support SLA or security audit is claimed.

See [Agent ACL](deployment/agent-acl.md) for required document migration, lifecycle invalidation, audit failure semantics and compatible rollback.

## Classified batch mode

The opt-in classified policy trusts `readOnlyHint: true` from the configured upstream. An operator can override the operation type. Manual-read approvals are bound to tool invocation schemas and exact connection identity; stale approvals deny batch, and manual writes override annotations. Missing/false hints are unclassified in the pinned SDK. These decisions never bypass client ACL, enabled switches, argument validation or endpoint binding. Classified is the only batch policy; the earlier file and registry modes were removed. See [classified batch administration](deployment/classified-batch.md) for persistence and safe downgrade.

## Upstream pinned mutual TLS

A server in node mode (`internal_route` + `tls_server_spki_sha256` + `tls_client_auth`, https only, all or none) trusts the upstream by SPKI SHA-256 pin instead of CA verification and presents a client certificate derived from the gateway-wide key in `GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE` (0600, PKCS8 ECDSA P-256 or Ed25519, never logged or stored). TLS 1.3 only, no session resumption, pin checked in `VerifyConnection` in constant time; certificate name and expiry are deliberately not checked. A mismatch or missing key fails closed before any request or credential is sent, without retry or public fallback. The pin and client-auth flag are in the connection binding, so changing them invalidates cached catalogs and manual-read approvals. The key file is as sensitive as the store encryption key: anyone holding it can impersonate the gateway to nodes. See [upstream mTLS](deployment/upstream-mtls.md).

- Local MCP nodes (tailnet `mcp-node` with pinned mutual TLS, bearer and peer allowlists) are documented in [the node runbook](deployment/mcp-node.md).
- Opening the admin servers page may trigger a read-only background manifest fetch to known nodes with their stored token, only under the import's token reuse rule (every record of the host shares route, pin and credential). Nothing is written and nothing is logged; starting an import aborts a fetch in flight.
