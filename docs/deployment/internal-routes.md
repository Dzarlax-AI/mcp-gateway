# Internal upstream routes

An internal route lets the gateway reach an HTTPS upstream through a private
address on the same host or private network instead of the endpoint's public
address. Use it when the upstream is served by a reverse proxy you run yourself
and the public path adds a round trip through an external edge.

This is an opt-in deployment feature. It is off until the operator sets
`GATEWAY_UPSTREAM_INTERNAL_ROUTES`. The example addresses below are
placeholders.

## What changes and what does not

- The endpoint URL, TLS certificate verification against the URL host name, SNI,
  Host header, endpoint pinning, credential handling, redirect rules and
  "no system proxy" rules stay the same.
- The gateway dials the exact address configured for the route name. It does
  not resolve the endpoint host name for that connection.
- Retries are not added. If the route is undefined, closed, times out or presents
  a certificate that does not match the URL host, the connection fails. The
  gateway does not fall back to the public path.
- The route is not part of the connection binding. Tools, client permissions,
  manual-read approvals and batch settings survive a route change. A new Check is
  needed after any change, because the earlier result no longer describes the
  current path.

## Trust boundary

With an internal route, requests no longer pass through the public edge. For
every host that the target proxy serves, any firewall, rate limit, access policy
or source-address control that exists only at the edge is bypassed. Define a
route only to a target whose hosts do not rely on edge-only protection. The
upstream also sees the gateway's private source address instead of the edge's
address. Do not build an IP allowlist on the upstream that depends on edge
addresses without testing the route first.

Any HTTPS server allowed in the registry can select a defined route. Treat
admin write access accordingly: choosing a route lets that server's credential
reach the private address the route defines.

The certificate must still match the endpoint host name, so the credential is
sent only to a server that holds that certificate. Routes are defined by the
deployment. The admin interface can only choose one of the defined names; it
has no address input.

## Configuration

```text
GATEWAY_UPSTREAM_INTERNAL_ROUTES=proxy=10.0.0.2:443
```

- A comma-separated list of `name=address:port` entries, at most 16.
- Name: `^[a-z][a-z0-9-]{0,31}$`. Names must be unique.
- Address: a canonical private IPv4 or IPv6 literal, or a Tailscale address
  (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`), written exactly as the gateway
  prints it (for IPv6 use brackets, for example `[fd00::2]:443`).
  Loopback, link-local, unspecified, IPv4-mapped and metadata addresses are
  refused. Host names are refused, because they would require DNS. Addresses must
  be unique.
- Empty or unset means disabled. Any server that refers to a route then fails
  closed.
- An invalid value stops the gateway before storage is opened. The error does
  not repeat the value. Fix the variable and start again.
- The variable is read at startup. Change it only with a gateway restart.

Only HTTPS endpoints can use a route. Loopback HTTP endpoints do not show the
route selector. Internationalized (non-ASCII) host names are not supported with
internal routes; those connections fail closed.

## Operating steps

1. Find the reverse proxy that serves the upstream host names and presents a
   publicly trusted certificate for them.
2. Connect the gateway and the proxy to a shared private network. Pin the
   proxy's address on that network (for example a fixed `ipv4_address` in
   Compose) so it does not change when containers are recreated.
3. Check from the gateway host, with the proxy address as the target:
   `curl --resolve <host>:443:<proxy-address> https://<host>/<path>`.
   The response and certificate must match the public ones.
4. Add `GATEWAY_UPSTREAM_INTERNAL_ROUTES=<name>=<proxy-address>:443` to the
   gateway environment and restart the gateway.
5. In the admin interface, open the server, go to Route, run **Compare routes**,
   then choose **Use internal route <name>** and confirm the change.
6. New servers behind the same proxy need only step 5; the admin hints when
   other servers on the same host already use a route. If the proxy address
   changes, update the address under the same name (steps 2 to 4). The registry
   does not change.
7. Rollback: set the server's Route to Public. This is immediate and keeps tools
   and approvals.

## Admin badges

| Badge | Meaning |
| --- | --- |
| `Public route` | The server connects through the endpoint's public DNS. This is the default. |
| `Internal route · <name>` | The server connects to the address that the deployment defines for `<name>`. The address is shown in the badge tooltip. |
| `Internal route not defined` | The saved name is missing from `GATEWAY_UPSTREAM_INTERNAL_ROUTES`. Connections fail until you choose Public or a defined route. |

The status line near a server's Check shows the route used and the duration,
for example `Checked 5 min ago via public route · 6.5 s`. The value is kept in
memory only. After a restart, or after a route change, it reads
`Not checked on the current route.`

Check failures on an internal route use one message for a closed port, a
timeout, a bad certificate and rejected authentication, so the admin cannot be used to probe the private
network. Details are written only to the local gateway log, without secrets.

## Rollback order

Roll back in this order. Each step needs its own authorization in production.

1. In the admin interface, set Route to Public on every server that uses an
   internal route. Servers keep their tools, grants and approvals.
2. Remove `GATEWAY_UPSTREAM_INTERNAL_ROUTES` from the gateway environment and
   restart. Do this only after step 1; otherwise servers that still use a route
   become unavailable.
3. Only then roll back the binary to a version that does not know the route
   field. Older binaries reject registry documents that contain
   `internal_route`, and the field is removed from the document once no server
   uses it.

Change the proxy address only together with the gateway environment: update
`GATEWAY_UPSTREAM_INTERNAL_ROUTES` under the same name and restart the gateway,
without editing server records. If the address changes alone, servers using the
route fail closed until the environment matches.

## Tailscale targets

A route may point at a tailnet address, for example a local MCP node. Reaching it
requires that the gateway's network namespace can route to the tailnet (for
example through the host's Tailscale). Tailscale identifies devices, not
processes: any process on the gateway host with a tailnet route can open the
same connection. Do not rely on the route alone; combine it with Tailscale ACL
grants, mutual TLS with pinned keys (see [upstream mTLS](upstream-mtls.md)) and
an upstream credential. Binaries before this change refuse tailnet route
addresses at startup; remove such routes before a rollback.
