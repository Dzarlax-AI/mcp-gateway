# Upstream mutual TLS and key pinning (node mode)

Channel to a local MCP node on a tailnet. The server is trusted by its public key
only, and the gateway proves itself with a client certificate. This is a security
boundary: every failure closes the connection, with no retry and no fallback to
public DNS or CA-verified HTTPS.

## Registry fields

A server is in node mode when it sets all three of these, and not otherwise:

| Field | Meaning |
| --- | --- |
| `internal_route` | Name of a route in `GATEWAY_UPSTREAM_INTERNAL_ROUTES` (see [internal routes](internal-routes.md)) |
| `tls_server_spki_sha256` | 64 lowercase hex: SHA-256 of the server leaf certificate's SubjectPublicKeyInfo |
| `tls_client_auth` | `true`: present the gateway client certificate |

The URL must be https. Validation rejects any partial combination (pin without
client auth, client auth without pin, either without a route, uppercase or
malformed hex). A server with none of the fields behaves as before; its connection
binding and catalog fingerprint are unchanged.

## Gateway client key

`GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE` names one gateway-wide key file (empty = off).
Requirements, checked at startup (startup fails otherwise; the error never contains
file contents):

- regular file, mode no wider than 0600;
- PKCS8 PEM (`PRIVATE KEY`), ECDSA P-256 or Ed25519.

The gateway builds a self-signed client certificate in memory (CN `mcp-gateway`, one
year, regenerated per process and before expiry). Only the public key identifies the
gateway, so configure the node with its SPKI hash. `upstream.ClientSPKI()` returns
that hash for display. If a server needs client auth and no key is configured, the
connection fails before dialing. The key is not stored in the registry, the store or
exports.

## Verification rules

- TLS 1.3 only. SNI is the URL host name.
- Trust is the SPKI pin alone, compared in constant time in `VerifyConnection`
  (it also runs on resumed sessions). Certificate name and expiry are deliberately
  not checked: the node certificate is self-signed and regenerated at start. A wrong
  pin fails even if a CA would accept the certificate.
- No session cache: every connection performs a full handshake and verification.
- A wrong pin is rejected during the handshake, so the node receives no HTTP request
  and no `Authorization` header.
- Redirects and proxies stay disabled; timeouts are unchanged.

## Changes and approvals

The pin and the client-auth flag are part of the connection binding, the catalog
fingerprint and the admin connection digest. Changing either invalidates cached
tools and manual-read approvals (unlike `internal_route`, which is excluded). Rotate
a node key by setting the new pin and running a new Check.

## Rollback

Older binaries reject registry documents containing these fields as unknown fields.
Before rolling back the binary, delete every node server in the admin interface.
Node mode is all-or-nothing, so clearing only the route is rejected, and
`registry import` only accepts an empty registry; deletion removes the record,
its credential and permissions in one revision-bound save. Confirm with
`registry export` that no record still has `tls_server_spki_sha256` or
`tls_client_auth`, then follow the rollback
order in [internal routes](internal-routes.md). Remove
`GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE` only after no server needs it. Production
changes need their own authorization.
