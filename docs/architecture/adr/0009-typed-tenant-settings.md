# ADR 0009: Typed Per-Tenant Settings

- Status: Accepted
- Date: 2026-11-27

## Context

This is the second customization gap. ADR 0008 decides *which* modules a tenant uses.
This ADR decides *how they behave* without code: one university caps credit hours at
18, another at 21; one rounds grades to one decimal, another to two. Today a module has
two ways to get such a value, and both are wrong. It can hard-code it, which means a
fork. Or it can invent its own per-tenant config table, which means every module
reimplements validation, caching, auditing and admin UI, each slightly differently and
each with its own tenant-isolation risk.

This is the first rung of the customization ladder: settings, then expressions
(gap 4), then code (hooks, WASM). A setting is the cheapest and safest rung. A tenant
admin changes a typed value whose meaning the module author already decided.

Constraints carried in:

- **ADR 0004.** A module owns its data. Settings are data about a module, so module A
  must not be able to read module B's settings, even though the kernel stores both.
- **ADR 0005.** Values are tenant-owned rows, isolated by the callback, never by a
  hand-written predicate.
- **ADR 0006.** No engine types and no struct tags in the SDK; schema lives in
  migrations.
- **ADR 0001 and ADR 0007.** Tier symmetry. A WASM guest must read its settings without
  an ABI change.
- **ADR 0008.** The registry already stamps the calling module on handler contexts and
  binds publishers to module identity. Settings reuse that identity.

## Decision

### 1. Modules declare a typed schema in `Descriptor.Settings`

```go
var MaxCredits = modulekit.IntSetting("max_credit_hours", 18,
    modulekit.Min(1), modulekit.Max(40),
    modulekit.OnInvalid(modulekit.SettingUseDefault),
    modulekit.Describe("Credit hours a person may hold in one term"))

func (m *Module) Descriptor() modulekit.Descriptor {
    return modulekit.Descriptor{
        // ...
        SettingsVersion: 1,
        Settings:        []modulekit.SettingDef{MaxCredits.Def()},
    }
}
```

Domain-shaped names appear only in this ADR's examples. The kernel and SDK name none.

`SettingDef` is plain data, portable under `AssertPortable`:

| Field | Meaning |
|---|---|
| `Key` | lower `snake_case`, unique within the module, 1–64 characters |
| `Type` | `bool`, `int` (int64), `decimal` (canonical string), `string`, `enum`, `duration`, `string_list` |
| `Default` | **required**: a value of `Type` that satisfies the constraints |
| `OnInvalid` | **required**: `use_default` or `fail` (§5) |
| `Constraints` | `Min`/`Max` (int, decimal, duration); `Scale` (decimal, required); `MinLength`/`MaxLength`/`Pattern` (string, RE2); `Values` (enum, required); `MaxItems` (string_list) |
| `Description` | shown to the tenant admin |
| `RenamedFrom` | optional previous key (§5) |

**A small typed subset, not JSON Schema, as the declaration.** JSON Schema was weighed
and rejected for four reasons:

1. *Typed reads need a closed type set.* `IntSetting` returns a `TypedSetting[int64]`,
   so `MaxCredits.Get(ctx, settings)` is checked at compile time, the property
   `CallTyped` gave capabilities.
2. *Schema evolution (§5) needs a decidable compatibility check.* Over seven types,
   "is this definition compatible with values stored under the old one" is a few rules.
   Over arbitrary JSON Schema it is hard enough that in practice it would not be
   checked.
3. *An admin UI must render any setting without knowing the module.* Seven types map
   to seven widgets.
4. *No new dependency* enters the validation path.

The declaration **is projected to JSON Schema** (draft 2020-12) on the admin API, so
the UI metadata contract (gap 7) consumes a standard format. JSON Schema is an output,
never an input.

**Decimals are strings.** Money-like values must not be `float64`. The SDK carries no
decimal library, so a decimal is a canonical string (`-?\d+(\.\d+)?`, with at most
`Scale` fractional digits). The kernel validates and compares it exactly; the module
parses it with whatever decimal type it uses.

**Declared, not defaulted.** `Default` and `OnInvalid` are mandatory, following the
pattern hook points use for `Policy`. Registration refuses any of these:

- a missing or wrong-typed default, or a default that violates its own constraints;
- a missing `OnInvalid`;
- a duplicate key, an unknown type, an enum without `Values`, or a decimal without
  `Scale`;
- `Settings` declared without a positive `SettingsVersion`.

A setting therefore always has a value, a module never handles "unset", and the admin
always sees what the module will do if nothing is changed.

### 2. Secrets are forbidden in settings

There is **no secret type**, and a key whose name marks it as a credential is refused at
registration: one containing `password`, `passwd`, `secret`, `api_key`, `apikey`,
`private_key`, `credential` or `access_token`. Settings values are readable by anyone
holding `settings:read`, recorded in full in the audit trail's before/after state,
projected into UI metadata, and cached in process memory. A credential stored here
would be disclosed by every one of those paths. The key-name check is a guard against
the obvious mistake, not a detection mechanism. The SDK documentation states the rule,
and the roadmap records that **a secrets ADR is required before any payment or
external-integration module**.

### 3. Scope: per tenant now; org units addable without module changes

Values are stored per `(tenant, module, scope, key)`, with `scope` always `''` for now.
The kernel has no org-unit concept, and inventing one here would define the org model
by accident. What this ADR guarantees is that adding one later changes no module code:

- **Reads take only a context.** `MaxCredits.Get(ctx, settings)` names no scope. A
  later ADR resolves the scope chain from `ctx` (for example an org unit carried in the
  signed session, as the tenant is) and walks `org unit → … → tenant`. Every existing
  call site keeps working.
- **The storage key already has the column.** The primary key includes `scope`, so
  adding scopes is new rows, not a migrated table.
- **The admin API addresses a module, not a scope.** A later version adds a scope
  selector to the same routes; nothing in today's request or response shape conflicts
  with one.
- **Validation and evolution are per definition, not per scope**, so §5 applies
  unchanged to scoped values.

The later ADR must still decide which ancestor wins, and whether a child scope may
loosen a constraint its parent tightened. Nothing here precludes either answer.

### 4. A module reads its own settings through a bound handle

```go
settings, err := modulekit.SettingsFrom(reg) // in Install, like PublisherFrom
max, err := MaxCredits.Get(ctx, settings)    // int64
```

- The handle is bound by the registry to the module being installed, exactly as ADR
  0008 binds publishers. It reads only that module's keys. No read API takes a module
  ID.
- The tenant comes from `ctx`. A read with no tenant fails with `ErrNoCallContext`, and
  so does a read under a system context, because there is no tenant whose value to
  return.
- Reading an undeclared key is `ErrUnknownSetting`. A type mismatch through the untyped
  `settings.Get` is `ErrTypeMismatch`.
- Values are cached per `(tenant, module)` with generation-guarded invalidation, for
  `SettingsTTL` (default 5 s). The writing process sees its own write at once; other
  processes see it within the TTL.
- A store failure returns an error, never the default. A default substituted during an
  outage would, for instance, silently reopen a limit a tenant had tightened.
- Reads do not consult module policy: a disabled module's code does not run for that
  tenant, so it has nothing to refuse.

### 5. Writes, evolution, and invalid stored values

**Writes.** `PUT /api/v1/settings/{module}` takes a partial map `{key: value}`. The map
is validated as a whole against the current definitions and then passed to the
`before_change` validator point (§6). It commits in one transaction behind a
per-`(tenant, module)` revision key, the concurrency guard ADR 0008 proved on
PostgreSQL. `DELETE /api/v1/settings/{module}/{key}` resets a key to its default.
Every write, committed or refused, is a Kayan audit event `settings.changed` with
actor, tenant, module, and before/after values.

**Authorization is per module.** `settings:read` covers reading. Writing a module's
settings requires `settings:write:<module ID>`, checked against the module in the path.
The default `admin` role holds `settings:read` and `settings:write:*` (every module),
and a tenant narrows it by replacing that grant with specific module IDs through
`PUT /api/v1/roles/{name}`. Role assignment and definition are guarded against
escalation: a caller may grant only permissions it holds. `owner`
holds everything. `modules:write` stays owner-only. A migration backfills the new grants
into existing `admin` roles still equal to the default catalog, as 00015 did.

Settings of a module disabled for the tenant (ADR 0008) remain readable and writable,
so a tenant can configure a module before enabling it.

`sannad.App.SetSettings(ctx, tenantID, moduleID, values)` gives entrypoint provisioning
code the same validated, audited write (actor `system:provisioning`), as
`SetModuleEnabled` does for module policy: a distribution gives a new tenant its
starting kinds, and a conformance kit configures the tenant it tests in. Added
2026-12-08.

**Evolution.** A key's type is a public contract with every tenant that stored a value.
The kernel records each module's last-registered definitions in the global table
`module_setting_schemas` and compares at registration:

| Change | Rule |
|---|---|
| Definitions differ, `SettingsVersion` unchanged | **refused**: bump the version |
| Version decreased | refused |
| A key's `Type` changed | **refused**: declare a new key with `RenamedFrom` |
| Key added | allowed; tenants get its default |
| Key removed | allowed; stored values kept, ignored, reported as orphaned |
| Constraints loosened or tightened, enum value removed | allowed; stored values re-validated |
| `RenamedFrom: old` | a read of the new key falls back to `old`'s stored value while the new key is unset; writing the new key deletes the old row |

**Migration.** A module may implement `modulekit.SettingsMigrator`:

```go
MigrateSettings(ctx context.Context, fromVersion int, values map[string]json.RawMessage) (map[string]json.RawMessage, error)
```

When a module registers a higher `SettingsVersion`, the kernel walks every tenant's
stored values for that module under a system context and calls the migrator once per
version step, `v → v+1`, with that tenant's values at version `v`. The migrator returns
the values for `v+1`, so it can map a removed enum value, convert units, or move a value
to another key. Results are validated against the new definitions and written under the
tenant's own context. A migrator error leaves that tenant's rows at the old version and
reports them. The walk is idempotent: rows already at the current version are skipped,
so a crash mid-walk resumes on the next start. The migrator is Go, so only embedded
modules can provide one. A WASM module's values are re-validated and flagged but cannot
be mapped. That is a stated tier gap, not a silent one.

**Invalid stored values.** After the walk, every stored value is validated against its
current definition. A stored value can also be found invalid at read time, for instance
when a key was tightened in a version that had no migrator. Handling is the definition's
declared `OnInvalid`:

- `use_default`: the read returns the default, so the module never sees a value outside
  its own constraints. The stored value is **kept**, flagged `invalid` with the reason in
  `GET /api/v1/settings`, and audited once per tenant as `settings.invalidated`.
- `fail`: the read returns `ErrSettingInvalid`. For values where silently reverting is
  worse than stopping. The tenant admin sees the same flag and fixes the value.

Invalid values are reported at startup (log and the gauge `sannad_settings_invalid`, by
module and key) and through the admin API. Registration does not fail on invalid
*values*. Failing would lock an operator out over tenant data, the reasoning that keeps
the tenancy audit a warning. Registration does fail on invalid *definitions*.

### 6. Platform hook points and change notification

The kernel offers hook points under the reserved owner `sannad.platform`, as amended in
[ADR 0003](0003-extension-points-and-hooks.md). The reservation is enforced. A module
cannot have the ID `sannad.platform` or any ID beginning `sannad.platform.`, and cannot
offer a hook point or provide a capability named `sannad.platform.*`. Platform points
obey the same kind, policy, timeout and versioning rules as any point. Module policy
treats `sannad.platform` as always enabled: the platform cannot be switched off.

- **`sannad.platform.settings.changed@v1`**: observer, `fail_open`, 2 s. Fired after a
  write commits, with payload `{module, keys, revision}`: the keys that changed, **not
  their values**. A subscriber re-reads through its own handle, so it learns only its
  own module's values. A module learning that another module's settings changed learns
  a key name and nothing more. Embedded and WASM (ABI v2 hook grant) modules subscribe
  the ordinary way; module policy filters subscribers as for any point.
- **`sannad.platform.settings.before_change@v1`**: validator, `fail_closed`, 2 s. Fired
  before commit with `{module, keys, proposed}`. Because it carries proposed values,
  **only the platform may subscribe**: a module's subscription is refused. Otherwise any
  module could read any module's settings as they change. It exists as the seam
  tenant-editable rules (gap 4) bind to for cross-key invariants ("minimum ≤ maximum").
  In v1 it has no subscribers.
- **Event `platform.settings.changed`**, same payload as the observer, published as
  `sannad.platform` on the tenant's subject. Webhooks, external apps, and processes
  other than the writer learn of changes this way.

The observer fires only in the writing process. A module in another process learns of a
change from the event once a module-facing consumer exists, or otherwise within
`SettingsTTL`.

### 7. Tier coverage

| Tier | Declares | Reads | Notified |
|---|---|---|---|
| Embedded Go | `Descriptor.Settings` | bound handle | observer hook |
| WASM | `Settings`/`SettingsVersion` in the operator-approved manifest | platform capability `sannad.platform.settings.reader@v1` through ordinary ABI v2 `capability_call` | hook grant |
| External app | not applicable: configures itself | not applicable | `platform.settings.changed` webhook |
| External provider behind a bridge module | the bridge module | the bridge module | as embedded |

**WASM needs no ABI change.** The reader is a *platform capability*: registered only by
bootstrap, owned by `sannad.platform`, never policy-gated. It returns the settings of the
module on the caller's context. That is the guest's manifest ID, because the bus does not
restamp the caller when the callee is the platform. A guest lists the reader in
`Consumes` (ADR 0007 §2), so the operator approves the read. Only migrators are
unavailable to WASM (§5).

External apps calling through the gateway have no module identity, so the reader
refuses them. An external app that needs Sannad-managed configuration is fronted by a
bridge module, which owns it.

### 8. Storage

- `module_settings(tenant_id, module_id, scope, key, value, schema_version, updated_by,
  updated_at)`, primary key `(tenant_id, module_id, scope, key)`. `TenantAware`,
  registered scoped, clean in `AuditScopedModels`, no hand-written predicate.
- `module_settings_revisions(tenant_id, module_id, revision, actor, created_at)`: the
  concurrency guard. Scoped.
- `module_setting_schemas(module_id, version, definitions, registered_at)`: global,
  because it describes code, not tenant data. No tenant column, so the scoped-model audit
  has nothing to flag.

## Consequences

- A module gets validated, cached, audited, UI-renderable per-tenant configuration by
  declaring it. It writes no table, no endpoint and no cache.
- Adding a setting is cheap. Changing one's type is deliberately expensive: a new key.
  That keeps stored tenant values meaningful across upgrades, which is the settings form
  of not repeating Odoo's upgrade breakage.
- `Descriptor` grows `Settings` and `SettingsVersion`. Modules declaring no settings are
  unaffected.
- The kernel owns its first hook points and its first platform capability under a
  reserved, enforced owner.
- Settings are not secrets. Until a secrets ADR exists, credentials stay outside Sannad.
- Reads are a cache hit in the common case. A cold read is one indexed query per
  `(tenant, module)` per TTL.

## Failure modes

| Failure | Behaviour |
|---|---|
| Malformed definition (no default, no `OnInvalid`, wrong-typed or self-violating default, duplicate key, enum without values, decimal without scale, credential-like key) | registration refused, naming module and key |
| Definitions changed without a version bump; version decreased; a key's type changed | registration refused |
| Module ID, hook point or capability under `sannad.platform` | registration refused |
| Module subscribes to `settings.before_change` | subscription refused |
| Write violates type or constraints | whole write refused (400), nothing committed, audited as refused |
| Write without `settings:write:<module>` | 403 |
| Write names an undeclared key or an uninstalled module | 404 |
| Concurrent writes to one module's settings | revision key, bounded jittered retry; the loser is re-validated against the winner |
| Read with no tenant, or under a system context | `ErrNoCallContext` |
| Read of an undeclared key | `ErrUnknownSetting` |
| Store unreachable on read | error returned; never the default |
| Stored value invalid under the current definition | `use_default`: default returned, value kept, flagged, audited once; `fail`: `ErrSettingInvalid` |
| Migrator fails for a tenant | that tenant's rows stay at the old version and are reported; others proceed |
| Settings reader called with no module identity | refused |
| A `settings.changed` observer fails | `fail_open`: logged; the write stands |

## Alternatives considered

- **JSON Schema as the declaration.** Rejected for typed reads, decidable evolution and
  a renderable UI; kept as the published projection.
- **Settings in each module's own tables.** Rejected: every module reimplements
  validation, cache, audit and admin API, and the UI contract cannot discover them.
- **Settings as a module rather than a kernel service.** Rejected: settings are not
  domain, other gaps depend on them, and a replaceable settings module could be swapped
  for one that does not isolate tenant configuration.
- **Optional defaults with an explicit unset state.** Rejected for v1: every read site
  must handle unset, and the common bug is the one that forgot to.
- **Notification carrying values.** Rejected: any subscriber could read any module's
  settings.
- **A single fixed policy for invalid stored values.** The draft proposed always using
  the default. Replaced by a required per-definition `OnInvalid`, because whether
  reverting is safe depends on the value, and only its author knows.
- **A context-ambient `Setting[T](ctx, key)`.** Rejected for a bound handle: the module
  identity must come from the registry, and a module's background goroutine started
  outside a handler has none in context.

## Decisions recorded on acceptance (2026-11-27)

- `OnInvalid` (`use_default` | `fail`) is required per definition, with stored values
  re-validated when a new `SettingsVersion` registers, an optional per-version
  migrator, and invalid values reported at startup and through the admin API.
- Platform hook points under `sannad.platform` are approved, formalised as an
  amendment to ADR 0003, with the prefix reserved and enforced.
- Org-unit scope and secrets are deferred. The ADR shows org-unit scope can be added
  without module changes. Secrets are explicitly forbidden, and a secrets ADR is required
  before any payment or external-integration module.
- `admin` may write settings, authorized per module as `settings:write:<module ID>`
  (default grant `settings:write:*`), with a backfill for existing default admin roles.
