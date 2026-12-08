# Local MCP node

`mcp-node` runs local stdio MCP servers on a machine you control and exposes
them to the gateway over a dedicated Tailscale identity. The gateway reaches the
node through an internal route, verifies the node by its public key pin, and
authenticates to it with a client certificate and a bearer token. The node
starts child processes only when a permitted call needs them.

Example names used below are placeholders: node `example-node`, tailnet host
`mcp-node.tail-example.ts.net`, tailnet address `100.64.0.10`, paths under
`/absolute/path/to/`. Replace every placeholder with your own values.

## Purpose

Use a node when a stdio MCP server must run on a specific host (for example one
that needs local files or a local login) and must not be reachable from the
public internet or from other tailnet devices. Do not use a node to run
untrusted code: every configured server is executed with the node user's
privileges.

## Architecture

```text
MCP client -> gateway (/mcp, policy, ACL)
           -> gateway upstream dial to internal route (tailnet address:443)
           -> mcp-node tsnet listener (:443, TLS 1.3 mutual pin, bearer)
           -> per-server stdio child process (MCP over stdin/stdout)
```

- The gateway's server record is an HTTPS URL `https://<tailnet host>/mcp/<server>`
  with `internal_route` set to a name in `GATEWAY_UPSTREAM_INTERNAL_ROUTES`. The
  route defines the tailnet address. The gateway sends the URL host as SNI, but
  it does not check the node certificate's name; trust is the pin alone (see
  below).
- Node server IDs in the gateway are `<node_name>.<server>`, for example
  `example-node.docs`.
- `GET /manifest` lists the servers, tools and a config hash per server. It
  starts no process.
- Each stdio server has at most one lazily started child, shared by all callers
  (see concurrency below).

## Security layers

Each layer runs before the next one. A failure closes the connection or returns
an error without retrying.

| Order | Layer | What it protects |
| --- | --- | --- |
| 1 | Tailscale ACL grant (outside the node) | Only the gateway's tag can open TCP 443 to the node. |
| 2 | Peer guard (`WhoIs`) before any byte is read | The peer's stable node ID must be in `allowed_peer_node_ids` and at least one of its tags in `allowed_peer_tags`. Other peers are closed silently. |
| 3 | TLS 1.3 with a required client certificate, pinned | The gateway must present the client key whose SPKI SHA-256 is in `gateway_spki_sha256` (1 to 4 pins). The check runs in `VerifyConnection` on every handshake. Certificate name and expiry are not checked; the node certificate is self-signed and regenerated at start. Session tickets are disabled. |
| 4 | HTTP: `Origin` header | Any request with an `Origin` header is rejected with 403. |
| 5 | HTTP: bearer token | `/mcp/*` and `/manifest` need `Authorization: Bearer <token>`. The token is compared as a SHA-256 digest in constant time. `/healthz` needs layers 1 to 3 and the same bearer token, and returns `ok`. |
| 6 | Node allowlist | `tools/list` shows only tools in the server's `tools` list. `tools/call` for any other name is denied before a process starts. |

On the gateway side, the pin is checked on the node certificate before any
request or `Authorization` header is sent. A wrong pin therefore leaks nothing
to the node. The gateway's own client key is the only key the node trusts, and
the node key is the only key the gateway trusts.

## First trusted connection

Do these steps in order. Each step needs its own approval in production.

1. **Create the node key** on the node host:

   ```sh
   /absolute/path/to/bin/mcp-node keygen -out /absolute/path/to/mcp-node-state/tls.key
   ```

   The command prints `spki-sha256:<64 hex>`. Keep only the 64 hex characters
   (strip the `spki-sha256:` prefix). This is the **node pin**. The file is
   created with mode 0600 and the command refuses to overwrite an existing file.

2. **Create or identify the gateway client key** on the gateway host. The
   gateway reads one PKCS8 PEM key (ECDSA P-256 or Ed25519) from
   `GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE`. A key from `mcp-node keygen` is
   compatible. Set the variable to its absolute path and restart the gateway
   (mode 0600, never stored in the registry). Then obtain its pin:

   ```sh
   /absolute/path/to/bin/mcp-node spki -key /absolute/path/to/gateway-client.key
   ```

   The admin interface also displays this value (`upstream.ClientSPKI`). Use the
   64 hex characters only, without the `spki-sha256:` prefix.

3. **Write the node configuration** (see the reference below) with the gateway
   pin in `gateway_spki_sha256`, the gateway's tailnet tag in
   `allowed_peer_tags` and the gateway's stable node ID in
   `allowed_peer_node_ids`. Run the check:

   ```sh
   /absolute/path/to/bin/mcp-node check -config /absolute/path/to/mcp-node-state/config.json
   ```

   `check` verifies the token file, the TLS key and the configured servers, and
   prints `<server> tools=<n>`. It does not start the tailnet or any child.

4. **Add the Tailscale grant.** Allow only the gateway tag to reach the node on
   TCP 443. Example grant (Tailscale grants syntax, placeholder tags):

   ```json
   {
     "src": ["tag:mcp-gateway"],
     "dst": ["tag:mcp-node"],
     "ip": ["tcp:443"]
   }
   ```

   Nothing else should reach the node. Tailscale identifies devices, not
   processes, so this grant is one layer among several.

5. **Start the node** with `serve` (see the launchd example). On first start,
   the tailnet node registers using `tsnet_auth_key_file` if that file exists.
   After registration the key file is optional. The auth key is read once and
   cleared from memory.

6. **Define the route** on the gateway host and restart the gateway:

   ```text
   GATEWAY_UPSTREAM_INTERNAL_ROUTES=mcp-node=100.64.0.10:443
   ```

   The address must be a literal Tailscale address (`100.64.0.0/10` or
   `fd7a:115c:a1e0::/48`). The gateway's network namespace must be able to
   reach the tailnet (see [internal routes](internal-routes.md#tailscale-targets)).

7. **Import the node in the admin interface.** Open `/admin/nodes/import`
   (GET). Enter:

   - the node DNS name only, `mcp-node.tail-example.ts.net`;
   - the route `mcp-node`;
   - the node pin from step 1, typed manually (64 lowercase hex);
   - the node token. It is the contents of the node `token_file`, must be a
     single line of at least 32 bytes, and must differ from every gateway client
     key. Leave it blank only to reuse the stored token of an existing server on
     the same node host.

   Submit **preview** (POST `/admin/nodes/import/preview`), read the plan, then
   **apply** (POST `/admin/nodes/import/apply`). The apply step requires the
   registry revision and plan hash from the preview. Created servers are
   disabled with no tools enabled. Run Check on each, then enable it and grant
   clients access.

Generate the token with a CSPRNG, for example `openssl rand -hex 32`, and write
it to `token_file` (mode 0600). Do not print it into logs or chat.

## Configuration reference

The file is strict JSON: unknown fields and trailing data are rejected. Error
messages name the field and never echo its value. Relative paths are rejected;
every path must be clean and absolute.

Top level:

| Field | Required | Default | Rules |
| --- | --- | --- | --- |
| `node_name` | yes | none | Must match `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$` (no dots or spaces), the same rule the gateway importer applies. Prefixes server IDs in the gateway. |
| `tailnet_hostname` | yes | none | One DNS label, 1 to 63 characters, letters, digits and hyphens. |
| `tsnet_state_dir` | yes | none | Directory, mode 0700 or stricter, owned by the node user. Holds tailnet state. |
| `tsnet_auth_key_file` | no | empty | Mode 0600 or stricter if the file exists. Needed only for first registration. |
| `allowed_peer_tags` | yes | none | At least one `tag:name` entry. |
| `allowed_peer_node_ids` | yes | none | At least one stable node ID of an allowed peer. |
| `tls_key_file` | yes | none | Mode 0600 or stricter, PKCS8 ECDSA P-256 (from `keygen`). |
| `gateway_spki_sha256` | yes | none | 1 to 4 pins, each 64 lowercase hex characters (bare, no prefix). |
| `token_file` | yes | none | Mode 0600 or stricter, one line, at least 32 bytes after trimming the trailing newline. |
| `log_dir` | no | `<parent of tsnet_state_dir>/logs` | Mode 0700 or stricter. The default directory is created with mode 0700 if missing. An explicit `log_dir` must already exist. |
| `idle_timeout` | no | `10m` | Positive Go duration string. A child with no calls and no calls in flight is stopped after this time. |
| `max_processes` | no | `8` | 1 to 64. Global limit on live children across all servers. |
| `status_socket` | no | empty (off) | Clean absolute path of a read-only local status socket, at most 100 bytes. The parent directory must be 0700 and owned by the node user. `serve` replaces a stale socket of the same user (never another file type, never a live socket), creates it with mode 0600, serves only `GET /status` and closes connections from other UIDs without a response. The JSON holds server names, running state, counters, tool names and call status only: no arguments, results, token, pins or env values. Older binaries reject a config that contains this field; remove it before rolling back. |
| `servers` | yes | none | At least one entry. Names match `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`. |

Per server (`servers.<name>`):

| Field | Required | Default | Rules |
| --- | --- | --- | --- |
| `description` | no | empty | Shown in the manifest and the admin preview. |
| `command` | yes | none | Clean absolute path to an existing executable regular file. Use a pinned, pre-installed binary. Do not use `npx -y` or any launcher that downloads code at run time. |
| `args` | no | empty | Strings; NUL is rejected. |
| `env` | no | empty | Map. Names match `^[A-Za-z_][A-Za-z0-9_]*$`; values may not contain NUL. |
| `env_file` | no | empty | Clean absolute path, mode 0600 or stricter. Lines `KEY=VALUE`; blank lines and `#` comments are ignored. Parse errors report only a line number. Values here override `env`. |
| `tools` | yes | none | Allowlist of upstream tool names. Must be present; an empty list allows nothing. Entries are unique, 1 to 128 characters. |
| `call_timeout` | no | `30s` | Positive Go duration. Covers the whole call, including waiting for a slot. |
| `max_concurrency` | no | `1` | 1 to 64. Number of calls the node will run at once for this server. |

The child process gets only `env` and `env_file`. Nothing is inherited from the
node process. Its working directory is `/`, and it runs in its own process group.

### Why `max_concurrency` defaults to 1

All callers share one upstream stdio session per server. With the default of 1,
calls are serialized, so the server never sees overlapping requests. Raise it
only for a server that handles concurrent calls safely and whose calls can be
cancelled without disturbing other calls. Calls wait up to 5 seconds for a free
slot; after that the caller gets `server busy`.

With `max_concurrency` 1, a call that is cancelled or times out may still be
running inside the child, so the node kills the child's process group, reaps it
and only then frees the slot. The next call starts a fresh child (any state the
child kept in memory is lost). With `max_concurrency` above 1 the node does not
restart the child; it keeps the slot of an abandoned call reserved for 2 seconds.

## File permissions

Run the node as a dedicated or at least a non-shared user. Keep this layout
(all paths are placeholders):

```text
/absolute/path/to/mcp-node-state/        0700
  config.json                            0600
  tls.key                                0600
  token                                  0600
  tsnet/                                 0700   (tsnet_state_dir)
  logs/                                  0700   (default log_dir)
  gateway-client.key (gateway host only) 0600
```

Every secret file must be a regular file owned by the node user, with no group
or other permission bits. Directories must be 0700 or stricter and owned by the
node user. `serve` and `check` refuse to start otherwise.

## Operation

- `keygen -out FILE`: create a P-256 key (mode 0600, no overwrite).
- `spki -key FILE`: print the pin of a key file.
- `check -config FILE`: validate the configuration and secret files; print the
  server list.
- `probe -server-file FILE`: start one candidate server (file in the
  `servers.<name>` schema, mode 0600, `tools` optional), run `initialize` and
  `tools/list` only (never `tools/call`), kill its process group and print
  `{"tools":[{"name":..,"description":..}]}`. It starts no tailnet and times out
  after 15 seconds. The child gets only `env` and `env_file`.
- `serve -config FILE`: start the tailnet node. Stops cleanly on SIGTERM or
  SIGINT: stops accepting connections, gives in-flight requests 5 seconds, then
  stops all children.

The configuration is read once at start. Restart the node after any change.

## Re-import semantics

The admin import (`/admin/nodes/import`) compares the node manifest with the
registry. It writes nothing until you apply a previewed plan. Each manifest
server falls into one of these actions:

| Action | When | Effect |
| --- | --- | --- |
| `create` | No server with that ID exists | Created disabled, with no tools enabled. Run Check, then enable. |
| `unchanged` | Same endpoint, route, pin and credential source; same description | Not written. |
| `update` | Description changed, or the credential was replaced | Description updated. A replaced credential disables the server, turns off batch read and clears manual read approvals. Tools and client permissions are kept. |
| `reset` | Endpoint URL, internal route or node pin changed | Identity change. Requires explicit confirmation. The server is disabled, batch read is off, tool settings are removed and client permissions for it are cleared. Run Check again afterwards. |
| `conflict` | A record with that ID exists but is not a node-mode server on this host, or it uses a custom credential source (`auth_header` or `token_env`) | Left unchanged. |

Servers whose derived ID is invalid are skipped. Node-owned records that are no
longer in the manifest are listed as removed in the preview. The import does
not change them.

### Update notice

When the servers page is opened, the admin checks the manifest of each known
node in the background, at most every 5 minutes (a change to that node's own
records also triggers a check), and shows a banner when a node has new, changed,
identity-changed or conflicting servers (or could not be read). A node is known only from the registry, and its stored
token is used only under the same reuse rule as the import preview (every record
of the host shares the route, pin and one valid credential). The check never
writes anything; starting an import aborts a check in flight, so an import never
waits for it. The banner links
to the import page prefilled with host, route and pin; you still run Preview and
Apply yourself and the token field stays empty.

## Pin rotation

- **Gateway client key:** the node accepts up to four pins, so rotate with
  overlap. (1) Generate the new gateway key and get its pin. (2) Add the new pin
  to `gateway_spki_sha256` and restart the node. (3) Point
  `GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE` at the new key and restart the gateway.
  (4) Remove the old pin and restart the node. Verify with a Check after each
  step.
- **Node key:** the gateway stores one node pin per server, so there is no
  overlap. Rotating `tls.key` changes the pin, which is an identity change in the
  import. Plan a maintenance window: generate the new key, update the node
  config, restart the node, preview the import with the new pin, and confirm the
  reset. Then run Check and enable each server again.

Changing a pin or the client-auth flag invalidates cached tools and manual read
approvals (see [upstream mTLS](upstream-mtls.md#changes-and-approvals)).

## Logs

The node writes structured text logs to stderr. Under launchd, stderr goes to the
file named in the plist (see the example). The node logs:

- peer rejections: category (`whois_error`, `node_not_allowed`, `tag_not_allowed`)
  and the peer node ID only;
- one `call` line per request: method, server name, tool name, duration in
  milliseconds and a status category (`ok`, `tool_error`, `denied`, `busy`,
  `process_limit`, `restart_delay`, `timeout`, `canceled`, `process_error`);
- child lifecycle: started, stopped (idle), exited (crash), start failed.

It does not log tool arguments, tool results, the token, pins, environment
values or the content of `env_file`.

Each child's stderr goes to `<log_dir>/<server>.stderr.log`, created with mode
0600 and appended. Child output is not filtered, so a server that prints secrets
to stderr will write them there. When the file would exceed 5 MiB, it is
truncated to zero and writing continues. Treat these files as sensitive.

## Failure behavior

- **No retries.** A failed call is returned to the caller once. The node never
  re-sends a call to a child, and the gateway does not retry invocations.
- **Unknown outcome.** If a child dies during a call, the caller gets
  `upstream process failed`. The tool may already have run. Inspect the
  upstream system before you invoke the same operation again.
- **Timeouts.** A call that exceeds `call_timeout` is cancelled. The child is
  sent a cancellation notification and keeps running.
- **Crashes and restarts.** A crashed child fails its in-flight calls. The next
  start is delayed by 2 seconds (`restart later` for calls in that window).
  Start failures use the same delay.
- **Process limits.** Starting a child beyond `max_processes` returns
  `process limit reached`. No process is started.
- **Unauthorized tools.** A call for a tool outside the allowlist is denied before
  any process starts.
- **Gateway pin mismatch.** The gateway closes the connection during the
  handshake. No request or credential is sent. Check the node pin and the
  gateway client key, then run Check.

## Rollback

Roll back in this order. Each production step needs its own authorization.

1. In the admin interface, disable every node server (`<node_name>.*`).
   Disabling does not contact the node.
2. Delete the node servers in the admin interface. Node mode is
   all-or-nothing, so never try to clear only the route: the gateway rejects a
   record that keeps `tls_server_spki_sha256` or `tls_client_auth` without
   `internal_route`. Deleting removes the record, its credential and its
   permissions in one revision-bound save. Older binaries reject the TLS
   fields, and there is no supported in-place import into a non-empty
   registry, so deletion is the rollback path. Note tool selections and
   permissions first if you plan to import the node again later.
3. Confirm with `registry export` that no record still has node-mode fields.
4. Remove the tailnet address from `GATEWAY_UPSTREAM_INTERNAL_ROUTES`, then
   restart the gateway. Binaries before this change refuse tailnet route
   addresses at startup. Remove `GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE` only after
   no server needs it.
5. Stop the node service (see the launchd example) and remove the Tailscale grant
   for the gateway tag.
6. Only then start an older gateway binary.

See also [internal routes: rollback order](internal-routes.md#rollback-order)
and [upstream mTLS: rollback](upstream-mtls.md#rollback).
