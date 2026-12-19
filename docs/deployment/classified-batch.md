# Classified read batches and admin workspace

`GATEWAY_READ_BATCH_POLICY_MODE=classified` (or empty, which means the same) is the only batch policy. It uses the effective operation type of each enabled tool on every enabled server. It requires `GATEWAY_TOOL_SEARCH_ENABLED=true` and `GATEWAY_READ_BATCH_ENABLED=true`. The former `file` and `registry` modes and `GATEWAY_READ_BATCH_ALLOWLIST` were removed; a non-empty allowlist or those modes fail startup. Legacy `batch_read_*` registry fields are accepted and dropped.

The classified mode also enables the compact graphite admin workspace at `/admin/servers` and `/admin/servers/<id>`, with the configured external prefix. No automatic production switch, registry import, or SQL migration takes place.

## Classification

- `readOnlyHint: true` means automatic read eligibility. Operators explicitly trust the connected server's declaration; the gateway does not prove its implementation is side-effect free.
- Missing or false hints are unclassified. The pinned Go SDK represents `readOnlyHint` as a plain boolean and cannot distinguish those two cases.
- An explicit manual `write` override denies batch regardless of annotations.
- An explicit manual `read` override permits batch only while its saved approval binding matches. Input/output schema, name, read-only declaration, exact endpoint, credential source/value and this server's own HTTPS approval are bound; editorial descriptions and titles are excluded. Other servers' allowlist entries are not bound, so adding, changing or removing another server does not invalidate approvals. Binaries before this change bound the whole registry allowlist: the first deploy of this change makes every existing manual read stale once.
- Changed manual-read bindings become unclassified and require review. They never silently fall back to the automatic hint. Restoring automatic mode is an explicit operator action. The admin workspace shows a banner and a per-server count of stale approvals, and a denied batch item is audited with reason `manual_read_stale` (or the other classification reason) instead of a bare `denied`.
- An item rejected by the upstream input schema has status `invalid_arguments`, is never dispatched and carries a value-free `detail` (for example `/since: type (expected string, got null)`); its `batch_item` audit event has `violation` such as `type:/since`. `invoke_tool` returns the same text and audits reason `invalid_arguments` with the same code.

Optional tool fields `operation_kind` (`read` or `write`, absent means automatic) and `operation_contract_hash` (required only for `read`) persist through the existing versioned JSON/CAS store. When the admin page shows a definition, the submitted hash must equal the current one, otherwise the save is rejected (409, nothing saved). When the page had no catalog and submitted no hash, the server binds the manual read to the current definition from a fresh cached catalog or one live check (never a stale cache or retained review metadata); a tool missing from that catalog still fails. Mixed selections apply this per tool. Afterwards a schema or connection change clears the manual read as before. Registry document version stays 2; SQL schema stays 2. New tools are still disabled. Classification does not add ACL entries or bypass argument grants.

Before every dispatch, including after initialize, current client identity, ACL, switches, argument validation, connection and operation classification are rechecked. The existing item/worker/deadline/output budgets and no-retry behavior remain. Classified mode follows the upstream InputSchema, including its declared additional-property semantics.

## Workspace and selected tools

The left navigation searches server names, descriptions and endpoints. Each server row lists what needs review: an undefined route, a failed check, stale manual reads and unclassified tools (a stale read is counted once). The Needs attention filter shows only those servers, and actions refresh the list and the stale banner in place. Tools whose catalog is not loaded are not flagged. A selected server opens Unclassified first when it has tools there. Add a server starts with the endpoint and suggests an ID from it. The HTTPS approval appears only for a new HTTPS address and is still required. The header name and secret appear only for the authentication type that uses them, and keywords are under More options. Hidden fields are not submitted; without JavaScript all fields stay visible. A selected server has searchable tool groups: Read operations, Write operations and Unclassified. Labels show both type and source, such as `Read · automatic` or `Read · manual`.

Group selection applies to matching rows. Changing search or status filters clears selection. Bulk Enable/Disable submit exact unique tool names (1–500) and save with one CAS. Homogeneous group selections include their expected type and are revalidated before saving. Bulk Enable may make one bounded catalog check; Disable never contacts the upstream. Failures commit nothing, except an explicitly unknown acknowledgement can follow an already committed transaction and requires read-back rather than retry.

The workspace reads an isolated metadata snapshot from the same cache as MCP. Display reads do not extend its TTL or trigger checks across all servers. Stale display metadata is labelled; it never authorizes dispatch. Manual-read saving records the definition hash the operator reviewed. It is accepted when it matches the cached catalog, even past the TTL, without contacting the upstream or extending the TTL: the hash pins the definition and connection binding, and every dispatch rechecks it against the live catalog, so a changed definition becomes `manual_read_stale` and is never batched. A fresh catalog that does not match is rejected; an absent cache, or a stale one that does not match, is fetched from the upstream, and when the save is then rejected that fetch is kept for up to 15 minutes in the admin process only, so the refreshed page shows the definitions to review; it is never published to the shared catalog, which changes only after a successful registry CAS. Management checks close the upstream session in the background.

## Recovery and downgrade

There is no startup migration. The old binary rejects the new optional tool fields once overrides have been saved. Image-only rollback after that point is unsafe.

For an explicitly authorized downgrade, use the new binary's existing private export/CAS import workflow to remove only `operation_kind` and `operation_contract_hash`, preserve all other current server/tool/principal settings and encrypted credentials. Review the exact export and expected revision before importing. Do not restore an old whole database over newer state, and do not auto-retry an unknown write.

Production rollout must separately back up the current registry, ciphertext, deployment inputs and environment, then select the classified mode explicitly. No real tool invocation is needed to classify a tool.

### Bulk operation classification

The selected-tool toolbar also provides Read, Write and Automatic. These actions use `POST /admin/servers/<id>/bulk-operation` with the same CSRF/revision checks and 1–500 exact selected names, committing once for the whole selection. Enabled switches and ACL entries are preserved. Mixed operation groups are allowed.

Read verifies every selected definition and connection-bound hash against one current catalog; one missing or changed definition rejects the whole request. Write and Automatic work without contacting upstream and clear previous manual-read hashes. Native forms submit the chosen `operation_kind` button value; JavaScript includes that submitter value explicitly and updates the groups after a confirmed save. Unknown acknowledgements require read-back and are never automatically retried.
