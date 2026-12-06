# Module Model

Modules expose versioned capabilities, not direct database access.

## Embedded modules

- Written in Go.
- Registered in-process by the kernel.
- Can live in this repo or separate GitHub repos.
- Compile against the public `pkg/modulekit` package.
- Can call each other through capability handlers with transport-neutral contracts.
- Applications register them through the root `sannad.App`; module implementations
  depend only on `pkg/modulekit`.
- A module with tenant-owned models implements `modulekit.ScopedModelProvider`, so
  registration enrolls its models in isolation automatically.

## Per-tenant enablement

Installing a module makes it available to the deployment; whether each tenant may use
it is per-tenant policy ([ADR 0008](adr/0008-per-tenant-module-policy.md)). The kernel
enforces it in the dispatch path: a capability of a module disabled for the caller's
tenant fails with `modulekit.ErrModuleDisabled` (HTTP 403, code `module_disabled`)
before its handler runs, and the module's hook subscriptions do not run for that
tenant. Modules write no check. A call with neither a tenant nor a system context is
refused with `modulekit.ErrNoCallContext`; tests use `modulekittest.TenantContext`.

A module publishes events through `modulekit.PublisherFrom(reg)`, taken in `Install`.
The kernel binds that publisher to the module's ID, stamps the ID on every event, and
refuses a publish for a tenant that has the module disabled. A publisher passed into a
module's constructor by the entrypoint carries neither guarantee.

## Per-tenant settings

A module declares typed configuration in `Descriptor.Settings` (with
`SettingsVersion`) and reads it through `modulekit.SettingsFrom(reg)`, taken in
`Install`:

```go
var Limit = modulekit.IntSetting("limit", 18, modulekit.Max(40),
    modulekit.OnInvalid(modulekit.SettingUseDefault))
// ...
max, err := Limit.Get(ctx, settings) // int64, for the tenant in ctx
```

The kernel stores, validates, caches, audits and serves the admin API for it. The
handle reads only this module's settings. Every definition declares a default and an
`OnInvalid` policy. A key's type is permanent; change it by declaring a new key with
`RenamedFrom`. A module that raises `SettingsVersion` may implement
`modulekit.SettingsMigrator` to map stored values. **Settings are not secrets**: they are
admin-readable and audited with before/after values, and credential-like keys are
refused. See [ADR 0009](adr/0009-typed-tenant-settings.md).

## Custom fields

A module lets tenants add fields to an entity by declaring it in `Descriptor.Extends`
(with a required `MaxFields`), adding one `extensions TEXT NOT NULL DEFAULT '{}'` column
in its own migration, and carrying it on the model as `modulekit.Extensions` with an
`EntityType()` method. The kernel store then validates every write, keeps deleted fields'
values hidden, and filters them from events; filter with `modulekit.ExtField(key)`, and
erase personal fields with `ErasePersonalFields`. Write the column only through the
registered model. See [ADR 0010](adr/0010-custom-fields.md).

## Exposed capabilities say what they do

A capability listed in `Descriptor.Exposed` is callable from outside the process,
including by AI agents. Each one needs a `CapabilityDoc` in `Descriptor.Docs`, or
registration refuses the module:

```go
Docs: []modulekit.CapabilityDoc{
    {Ref: StudentsReader, Effect: modulekit.EffectRead, Summary: "List students of a section"},
    {Ref: Register, Effect: modulekit.EffectWrite, Summary: "Register a student in a section"},
},
```

`EffectRead` changes nothing; `EffectWrite` changes state the product can reverse;
`EffectDestructive` deletes, erases, pays or sends, and cannot be undone through the
product. Choose honestly: agents decide from it whether to ask a person first. WASM
guests put the same list in their approved manifest's `Docs`. See
[ADR 0013](adr/0013-agent-access.md).

## Ordered lists and paging

`Find` is unordered and unbounded. A list a person pages through uses
`modulekit.FindPage` with a `PageRequest` (sort fields, a required `Limit` up to 500,
and the previous page's cursor):

```go
var page []Student
info, err := modulekit.FindPage(ctx, store, &page, modulekit.PageRequest{
    OrderBy: []modulekit.Sort{{Field: "enrolled_at", Desc: true}},
    Limit:   50,
    After:   cursorFromCaller,
}, modulekit.Where("section_id", sectionID))
// info.Next is the cursor for the following page; empty at the end.
```

Rules a module author owns:

- **Sort by keys fixed at insert** (`created_at`, a sequence, an enrolment number). A
  cursor names the last row; if its sort value changes, the next page repeats or skips.
- **Sort columns are `NOT NULL`** in the migration, or the page is refused
  (`ErrNullSortKey`). On SQLite that includes a non-`INTEGER` primary key.
- **Add the index** `(tenant_id, filter columns…, sort columns…, primary key)` in the
  module's migration.
- **Times are stored in UTC.** The kernel store converts every time it writes and every
  time it compares to UTC, on both engines, so on SQLite a time reads back in UTC rather
  than the offset it was written with. Write around the store and you must do the same.
- A cursor that no longer resolves (`ErrCursorStale`) means restart from the first page.

See [ADR 0011](adr/0011-store-ordering-and-pagination.md).

## First-party embedded modules

- Maintained by the Sannad project.
- Live in their own repositories, compiled against `pkg/modulekit`. Example
  modules under `examples/embedded/` show the shape; the kernel ships no domain
  module of its own.

## Community embedded modules

- Maintained in separate repositories.
- Imported as normal Go dependencies.
- Installed into the kernel with zero network latency.
- Versioned against the public module SDK.

**Trust warning.** Embedded Go modules run in-process with full process privileges.
They can terminate the host process, read process memory including session secrets,
and bypass the capability registry by importing packages directly. No install-time
review changes this. Anyone may publish an embedded module and self-hosted operators
may install any of them, at their own risk, exactly as with any Go dependency.
Sannad Cloud executes only published and verified embedded modules. See
[ADR 0001](adr/0001-module-tiers-and-trust.md).

## Sandboxed WASM modules

- Compiled to WebAssembly, executed in-process under memory and time limits with no
  ambient filesystem or network access.
- Intended for latency-critical extension by untrusted authors.
- Provided capabilities are implemented today through operator-approved manifests and
  `sannad.App.RegisterWASM`. Outbound capability/event calls and hook subscriptions remain
  later ABI work. See
  [ADR 0001](adr/0001-module-tiers-and-trust.md) and
  [ADR 0003](adr/0003-extension-points-and-hooks.md).

## External apps

- Written in any language.
- Installed per tenant.
- Call into Sannad through the gateway using generated clients or REST.
- Receive async events through webhooks or future event subscriptions.

## Cross-tier communication

The three tiers speak the same capability and hook contracts, so a caller does not
know — and cannot tell — which tier serves a capability. See
[Plugin tiers and cross-tier communication](plugin-tiers.md) for worked samples of
each tier and every pairing between them.

## Reference example

`examples/embedded/crm` exposes `crm.contacts.reader@v1` and shows how an embedded
module installs a capability through the public module SDK. It is an example, not a
kernel deliverable: the kernel ships no domain module of its own.
