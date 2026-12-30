# MCP Gateway contributor instructions

## Commands
- `go test ./...`
- `go test -race ./...`
- `go vet ./...`
- `go build -o /tmp/mcp-gateway ./cmd/mcp-gateway`
- `go build -o /tmp/mcp-gateway-registry ./cmd/registry`
- `python3 -m unittest discover -s scripts -p 'test_*.py'`
- `node scripts/test_connection_actions.cjs`

## Architecture
Four fixed MCP tools on `/mcp`. Registry/auth in `internal/config`, authorization in `internal/policy`, native HTTP upstream transport in `internal/upstream`, MCP handlers in `internal/gateway`, SQLite/PostgreSQL snapshots and encrypted credentials in `internal/store`, optional web admin in `internal/admin`.

`GATEWAY_TOOL_SEARCH_ENABLED=true` adds `search_tools` with matching schemas and enables the shared bounded catalog in `internal/catalog`. Admin checks publish only after successful registry CAS; current authorization is checked on every operation. TTL is 60 seconds and toggles never extend it. New enabled upstream tools must become visible in an existing MCP client session. Upstream notifications and session pooling are deferred. Use a separate empty database via `TEST_CATALOG_POSTGRES_DSN` for the PostgreSQL session acceptance test.

## Rules
Preserve unrelated changes. Never log or commit credentials. Use synthetic data and disposable databases in tests. Runtime startup must not migrate storage. New servers/tools default to disabled. Preserve MCP result types and do not retry invocations automatically. Read docs/security-model.md before changing auth, proxy trust or credential storage. No deployment, publication or Git mutation without corresponding authorization.

## Admin auth
Admin auth modes are `token` and `cloudflare`; `GATEWAY_ADMIN_AUTH_MODE=authentik` and its trusted-proxy/user/group variables fail startup when set.

## Read batches
`GATEWAY_READ_BATCH_ENABLED=true` adds `invoke_read_batch` only with tool search and `GATEWAY_READ_BATCH_POLICY_MODE` empty or `classified`; classified is the only mode. A tool is batch-eligible only through its effective operation type (trusted read-only annotation or approved manual read), never granting ACL or enabling a tool. Normal access and classification are rechecked before each dispatch, including after initialization. `file`/`registry` modes and a non-empty `GATEWAY_READ_BATCH_ALLOWLIST` fail startup. Legacy `batch_read_*` registry fields are accepted, dropped on decode and not written back. The feature requires no registry or SQL migration.

Route classified reads, including a single read, through `invoke_read_batch`. Use `invoke_tool` for other operations. Batches allow 1-8 independent reads, three workers per batch, eight globally and four active batches. Queue and initial admission count toward the ten-second deadline. Preserve input IDs/order and complete MCP results. Known omissions and unknown dispatched outcomes are explicit. Batch connections disable SDK multi-round-trip continuation; do not broaden ordinary invocation semantics implicitly. Final serialized results including SDK metadata stay below 256 KiB. Use `TEST_READ_BATCH_POSTGRES_DSN` only for a separate empty disposable database.

Server instructions prefer direct known invocations and one search for unknown upstream tools. `search_tools` does not discover gateway tools. Model guidance does not replace runtime policy.


## Secret rotation (approved local revision 1, 2026-10-14)
- Explicit `registry rotate-secret-key` validates both encrypted tables and preserves exact registry document/client hashes/upstream plaintext; one transaction, revision+1, no migration/startup rotation. SQLite writer/PostgreSQL registry+table locks; fresh nonce and existing AAD. Unknown commit must be inspected before recovery.
- Optional PostgreSQL role/password rotation shares that transaction, requires privileged maintenance access, client-side SCRAM verifier and transaction-local sensitive-statement logging protection; detected pgaudit is refused. Do not broaden runtime privileges.
- `scripts/rotate_gateway_secrets.py prepare|apply` uses private input files and a private phase journal, seals a schema/env/old-key recovery bundle under an independent key, verifies new physical runtime login, then fsync/rename installs env. Quiescence is an explicit operator assertion; no service/SSH actions are automatic.
- Local synthetic implementation and rehearsal only. Production env/password/ciphertext, Git commit/push, CI publication and deployment remain unmodified and separately authorized. See docs/deployment/secret-rotation.md and docs/ai-plans/2026-10-14-gateway-secret-rotation.html.


## Working repository and export
- Edit this permanent Git checkout; root `AGENTS.md` and `.gitignore` are authoritative. Historical `docs/repository/` templates are not export inputs.
- `python3 scripts/prepare_github.py --output <new-directory>` creates a reviewed allowlist export with a checksum manifest and performs no Git or deployment actions.
- Preserve embedded JSON contracts and reviewed scripts when extending the export. Test real output builds and deterministic re-export; never treat export omissions as instructions to delete checkout files.
- Keep private operator files, approval plans, credentials and receipts outside Git. Ignore rules do not remove already tracked files or history. Local operator context may be referenced from ignored `docs/local/`.

## Optional MCP Access OAuth
- `GATEWAY_MCP_ACCESS_ENABLED` defaults false. Enabling requires `GATEWAY_PUBLIC_ORIGIN`, `GATEWAY_MCP_ACCESS_ISSUER`, `GATEWAY_MCP_ACCESS_AUD` and strict `GATEWAY_MCP_ACCESS_USER_MAP`.
- `/mcp/oauth` verifies signed Access assertions and maps exact identities to existing principals. Native `/mcp` key authentication remains independent; no fallback from invalid assertions to native keys.
- Synthetic tests are in `internal/accessauth` and `internal/gateway/access_oauth_test.go`. Public setup guidance and a variable-only Compose example are linked from `docs/deployment/chatgpt-oauth.md`; actual provider/client settings and deployment state require separate verification and authorization.

## Agent ACL R1 (local implementation, 2026-10-24)
- Registry JSON requires registry_version=2 and each principal's explicit access_policy and tool_allowlist. New keys are restricted and empty; migration preserves existing principals as legacy_shared. SQL schema stays2.
- Restricted policy checks exact ACL before shared enablement. Legacy tool modes also require existing argument grants. Current identity, globals, endpoint and credential binding are checked before dispatch, including after initialize.
- Explicit registry migrate-agent-acl defaults to dry-run; SQL apply requires expected revision, file apply requires offline mode and expected SHA-256. Runtime never upgrades documents. Unknown outcomes require inspection, never automatic retry.
- Connection permission forms share existing auth/CSRF/Origin/CAS. Endpoint/delete and verified tool removal clear applicable ACL. Ordinary enable preserves legacy constraints.
- GATEWAY_AUDIT_ENABLED defaults false; enabled mode requires private GATEWAY_AUDIT_DIR (0700/0600). Bounded local audit status is disabled/ok/degraded; sink failure does not undo or retry saved work. No payloads or credential material in events.
- ACL PostgreSQL parity uses a separate disposable TEST_ACL_POSTGRES_DSN. Run node scripts/test_permission_actions.cjs alongside existing checks. Export includes ACL runbook/assets/tests, excludes private plans and operational state.
- Approved scope is local implementation and synthetic checks only. No commit, push, deployment, Hermes or live client/provider changes are authorized. Runbook: docs/deployment/agent-acl.md.

## Classified batch and admin workspace
- `GATEWAY_READ_BATCH_POLICY_MODE=classified` is the only batch mode (file/registry removed). It exposes the compact admin workspace and per-tool automatic/manual operation types.
- True read-only annotations are trusted server declarations, false/missing are unknown in the pinned SDK. Manual read binds invocation schemas and connection identity. A tool saved without a reviewed definition (page had no catalog) is bound to the fresh definition at save time (fresh cache or one live check, never a stale one); a definition that differs from one shown is rejected with 409. Later schema or connection changes still clear it and require review. Manual write always denies batch. No classification grants ACL or enables a tool.
- Tools absent from the loaded catalog are display-only `Removed`: never selectable. `tool-remove` deletes settings, ACL and grants for one tool, only after a live check confirms absence. Rejected saves name the affected tools.
- Bulk tool changes commit one bounded selection with one CAS; disabling never contacts upstream. Display-only catalog peek never refreshes or extends TTL.
- New optional Tool fields are not understood by older binaries: remove them with a reviewed, revision-bound export/import before rollback. No SQL/startup migration. See docs/deployment/classified-batch.md.

## Internal upstream routes
- `GATEWAY_UPSTREAM_INTERNAL_ROUTES` (empty = off) maps route names to exact private `ip:port` literals; startup fails on invalid values without echoing them.
- A server's `internal_route` is a name only, valid for HTTPS endpoints. Dial uses the literal address without DNS; URL, SNI, certificate name, pinning, redirect and proxy rules are unchanged.
- Undefined or failing routes fail closed with no retry and no public fallback.
- Routes are not in `Fingerprint`/`ConnectionBinding`; manual-read approvals survive a route change, and a new Check is required.
- Admin never accepts an address. Clear routes to Public before a rollback to a binary without the field.
- Runbook: `docs/deployment/internal-routes.md`; threat boundary: `docs/security-model.md`.

## First-run guide
- `internal/admin/setup.go` derives the guide from the registry; nothing is persisted. `gateway.SeenClients` keeps IDs of principals that sent an authenticated request while able to use a tool, in process memory only.
- A managed client older than a day counts as connected, so established installations do not see the guide after a restart. Environment clients have no age and must send a request. It never changes access: servers, tools and keys still start disabled or empty.
- `GATEWAY_DEMO_SERVER_URL` accepts only a loopback http URL and only offers the ordinary create form. `cmd/demo` must keep refusing non-loopback listeners; it may run without a token.

## Local MCP node
- `cmd/mcp-node` and `internal/node`: local stdio MCP servers behind a tailnet (tsnet) listener. The gateway reaches it through an internal route plus node-mode server fields.
- Node mode is all-or-none: `internal_route`, `tls_server_spki_sha256`, `tls_client_auth`, https only. Gateway key: `GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE`.
- Pins are checked in `VerifyConnection` on every handshake. No CA trust, no retries, no public fallback. Unknown outcomes need inspection.
- Node config is strict JSON. Secret files are 0600 and directories 0700. Use pinned absolute executables, never `npx -y`. `max_concurrency` defaults to 1.
- Admin import at `/admin/nodes/import` is preview then apply. New servers start disabled. Foreign records are conflicts and are never overwritten.
- Rollback: delete node servers in the admin (node mode is all-or-none; registry import needs an empty registry), remove the tailnet route, then run an older binary.
- Runbook: `docs/deployment/mcp-node.md`. Launchd example: `docs/deployment/mcp-node.launchd.plist.example`.

## Skills over MCP
- `GATEWAY_SKILLS_ENABLED` (default false) with an absolute `GATEWAY_SKILLS_DIR` serves operator-owned Agent Skills through `skills/list`, `skills/get` and `resources/read`, on both `/mcp` and `/mcp/oauth`. With the flag off, responses are unchanged and the directory is ignored.
- `internal/skills` loads immutable snapshots, at most once per 60 seconds. Size, digest and content must come from one read. Never follow symlinks; reject ambiguous headers instead of guessing, because clients compare the header field by field.
- Principal `skill_allowlist` is empty by default for both access policies and grants no tools. Check it on every request. Forbidden and unknown skills must stay indistinguishable to clients.
- Custom method handlers get no request headers from the SDK: identity comes through the receiving middleware. Set `resultType`, `ttlMs` and private `cacheScope` explicitly. The resource template must not name skills.
- This repository is public: use invented skills in tests and docs. Export copies only `.go` and `.js` from `internal/`, so tests create skill files in temporary directories.
- `GATEWAY_SKILLS_TOOLS_ENABLED` (default false, ignored without skills) adds `list_skills` and `read_skill` for clients without the extension. They share `skillFile` rights and audit, return plain text, and name no skill in their definitions. `skillInstructions` is the only exception to treating results as data; keep its limits and the 2048-byte total.
- Clear `skill_allowlist` for every client before a rollback to a binary without the field. Runbook: `docs/deployment/skills.md`.
