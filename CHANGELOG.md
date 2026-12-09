# Changelog

Notable changes to Sannad OS. Security fixes are listed first in each release.

## Unreleased

### Security

- **Privilege escalation through role assignment (fixed).** Any holder of `roles:write`
  could assign any role, so a default `admin` could assign itself `owner` and gain every
  owner-only permission (`modules:write`, `identities:write`, `audit:read`). Assigning,
  revoking, and defining a role now require the caller to hold every permission the role
  grants, including through inheritance. Redefining a role also requires holding what it
  grants today. **Upgrade note:** a custom role holding `roles:write` can no longer hand
  out permissions it does not itself hold.
- **A tenant can no longer be left without an owner.** Revoking the `owner` role from its
  last holder, redefining `owner` to grant less than everything, and deleting the last
  owner's account while other active accounts remain (including a self-service
  `DELETE /api/v1/me`) are refused with 409. Assign `owner` to another account first. A
  tenant's only account can still delete itself, because nobody is left ownerless. On PostgreSQL the check locks the owner rows,
  so two owners revoking each other at the same time cannot both succeed; the losing
  revoke is retried through `storage.Retry` and gets the last-owner 409, not a lock or
  `SQLITE_BUSY` error.
- **PostgreSQL timestamps were stored shifted by the server's UTC offset.** On a host
  east of UTC an expired OIDC state was accepted. On a host west of UTC, revocation
  entries could be pruned early and a revoked session become valid again. Timestamps are
  now written as UTC on every PostgreSQL connection.
- **Session revocations are scoped to the verified token's tenant**, and expired entries
  are swept. The sweep had never run.

### Breaking

- **Exposed capabilities must be documented (ADR 0013 §1).** Registration refuses a module
  (embedded or WASM) that lists a capability in `Exposed` without a matching
  `Descriptor.Docs` entry giving its `Effect` (`read`, `write` or `destructive`) and a
  `Summary`. **Upgrade note:** add a `modulekit.CapabilityDoc` for every exposed
  capability; WASM manifests gain a `Docs` field beside `Exposed`. Unexposed capabilities
  need no doc but may declare one.
- `Config.ModulePolicy` is required; `RegisterModule` and `Start` refuse an App without it.
  Add `cfg.ModulePolicy = sannad.ModulePolicyAllEnabled()` to keep previous behaviour.
- A capability call or hook dispatch with neither a tenant nor a system context is refused
  with `modulekit.ErrNoCallContext`. Tests use `modulekittest.TenantContext`.
- `RevocationStore.IsRevoked` takes the token's tenant.
- **Bridge errors carry a stable code (ADR 0013 §6).** Every HTTP bridge error body from
  dispatch, including the bridge's own refusals (malformed reference, unreadable or oversize body,
  unknown capability, unencodable result), is `{"error": <message>, "code": <code>}`;
  every gRPC bridge status message is `<code>: <message>`, as `module_disabled` already
  was. Codes: `not_found`, `forbidden`, `module_disabled`, `invalid_request`,
  `cursor_stale`, `precondition_failed`, `version_conflict`, `rejected`, `duplicate`,
  `unauthorized`, `internal`. Messages are fixed per code and state the way forward; the
  `invalid_request` text is now "invalid request for this capability; change the
  request". Status changes, all previously 500 / `Internal`: `ErrDuplicate` is 409 /
  `AlreadyExists`; `ErrInvalidPage`, `ErrInvalidCursor`, `ErrExtensionValue` and
  `ErrUnknownExtension` are 400 / `InvalidArgument` (`invalid_request`); `ErrCursorStale`
  is 400 / `InvalidArgument` (`cursor_stale`); `ErrHookRejected` (a validator veto) is
  422 / `FailedPrecondition` (`rejected`). An oversize body stays 413 on HTTP and is
  `InvalidArgument` on gRPC, both `invalid_request`. Not yet coded: the HTTP 401 and 429 from the
  shared authentication and rate-limit step in front of the bridge, and the gRPC
  `Unauthenticated` from its auth interceptor; they gain codes with gap 9. **Upgrade note:** match on the code,
  not on the message text.


### Added

- `Store.Transact` retries the whole transaction on transient contention (SQLite busy,
  PostgreSQL deadlock, serialization failure or lock timeout), with backoff for up to 3 s,
  at the outermost level only. Contention that outlasts it is `modulekit.ErrBusy`, HTTP
  503 / gRPC `Unavailable`, code `busy`. `fn` may therefore run more than once: keep it to
  reads and writes through `tx`.
- `modulekit.Capability[Req, Resp]` and `modulekit.NewCapability`: a capability reference
  that carries its request and response types, with `Call` and `Handle`, so a contract
  states what each call returns and both sides compile against it. `modulekit.Empty` is
  the response of a call with nothing to return.
- `sannad.App.SetSettings(ctx, tenantID, moduleID, values)`: provisioning code sets a
  tenant's module settings, validated and audited as one write, as
  `SetModuleEnabled` does for module policy. Distributions use it for a new tenant's
  starting kinds; conformance kits use it to configure the tenant they test in.
- Refusal sentinels `modulekit.ErrInvalidRequest` (change the request),
  `ErrPrecondition` (the record's state forbids it) and `ErrVersionConflict` (stale
  `ExpectedVersion`: read again and retry), so contracts and conformance kits can name
  which refusal a call returns (ADR 0013 §6).
- Per-tenant module policy (ADR 0008) and typed per-tenant settings (ADR 0009).
- Module-bound event publishers (`modulekit.PublisherFrom`).
- Role definition API: `GET /api/v1/roles`, `PUT /api/v1/roles/{name}`.
- Tenant-defined custom fields on module entities (ADR 0010). A module opts in with
  `Descriptor.Extends`, an `Extensions` column and an `Extensible` model; the kernel
  store validates every write, keeps deleted fields' values hidden but exportable and
  erasable, filters them from events, and supports `modulekit.ExtField` filters. Admin
  API under `/api/v1/custom-fields`. **Upgrade note:** migration 00021 gives an
  unmodified default `admin` role `customfields:read` and `customfields:write:*`.
- Ordered, keyset-paged reads: `modulekit.FindPage` over the optional `Pager` interface
  (ADR 0011). Cursors carry a primary key, never row values. Webhook delivery history
  pages in the database instead of sorting every delivery in memory (index in migration
  00022).
- **Behaviour change:** the kernel store now writes and compares every time value in UTC
  on both engines. On SQLite a time reads back in UTC rather than the offset it was
  written with; the instant is unchanged. **Upgrade note:** an existing SQLite database
  holding times written with a non-UTC offset compares them wrongly against new rows;
  SQLite is for development, so recreate it. PostgreSQL connections already wrote UTC.
- A hook dispatch whose value carries custom fields is refused on a transformer point,
  and when the `Extensions` field sits in a struct that is not `Extensible`
  (`customfields.ErrUnfilterableHookValue`).

### Fixed

- `modulekit.StringListSetting` with a nil or empty default was refused at registration
  ("default: want a list of strings"), because the default encoded as JSON null. It now
  encodes as `[]`.
- `modulekit.AssertPortable` refused `time.Time` (its fields are unexported), so no contract
  could carry a date or time. A type that encodes and decodes itself (JSON or text) is now
  portable when it encodes on the value receiver (as `time.Time` does); one that can only
  encode, or encodes only through a pointer receiver, stays refused.
- Kernel migrations now apply on PostgreSQL. 00011 and 00013 used SQLite-only syntax;
  00016 and 00017 complete the PostgreSQL schema.
