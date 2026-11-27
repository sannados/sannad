# ADR 0008: Per-Tenant Module Policy

- Status: Accepted
- Date: 2026-11-26

## Context

One Sannad binary serves many tenants, and every installed module is currently live
for all of them. Installation is a build-time or bootstrap decision (ADR 0001: an
embedded module is compiled in, a WASM module is registered from an approved
manifest), so it cannot vary by tenant. Tenants do vary: one buys a module, another
does not; one trials an extension, another has it switched off after an incident.

Today the only way to give two tenants different module sets is two deployments.
That is the fork-shaped answer the product model rejects, and it does not scale to
a SaaS where module purchase is a per-tenant event.

The roadmap already names this as a known gap ("per-tenant module policy"). Three
facts about the current code shape the decision:

1. **Every synchronous call already funnels through one place.** The HTTP bridge,
   the gRPC bridge (`dispatchCapabilityCtx`), in-process `CallTyped`, and WASM ABI v2
   host calls all end in `bus.Bus.Call`, which resolves through
   `registry.ResolveCapability`. Every hook dispatch ends in
   `hooks.Registry.{Notify,Validate,Transform}`. There is no second dispatch path to
   forget.
2. **The registry does not record which module provides a capability.**
   `RegisterCapability` stores a handler keyed by ref. Subscriptions do record their
   module (`Subscription.ModuleID`, stamped by the registry, not trusted from the
   module). Capability ownership has to be recorded before policy can be checked.
3. **Modules do not consume events in-process.** `modulekit` exposes only
   `EventPublisher`; the sole consumer today is the platform webhook runner, whose
   endpoints are already tenant-configured. There is no module event subscriber for
   policy to gate yet.

## Decision

### 1. Policy is a kernel record, enforced at dispatch, invisible to modules

A tenant-scoped record states, per tenant, which installed modules are enabled, and
optionally which individual hook subscriptions of an enabled module are switched off.

Enforcement lives in the kernel dispatch path, not in modules:

- `Bus.Call` resolves the capability's **owning module** and refuses the call with
  `modulekit.ErrModuleDisabled` when that module is disabled for the tenant in
  context. The handler never runs.
- Hook dispatch skips subscribers whose module, or whose individual subscription, is
  disabled for the tenant.
- Dispatching a hook point **owned** by a disabled module is refused with
  `ErrModuleDisabled`. A disabled module's background goroutine therefore cannot
  drive its flows for that tenant, even though `Start` runs process-wide.

A module writes no check and cannot opt out. A module that forgot to check would be
the one that leaks, which is the same argument ADR 0005 makes for isolation.

`ErrModuleDisabled` is distinct from `ErrForbidden` and `ErrNotFound`. The gateway
maps it to HTTP 403 with error code `module_disabled`, and gRPC to
`PermissionDenied`. Not 404: the caller is inside its own tenant and is entitled to
know the module exists and is switched off, which is what an admin shell needs to
render "not enabled for your organisation" instead of a broken page.

### 2. Granularity: module and subscription, not capability

- **Module** is the unit of enablement. A module's capabilities, hook points, and
  data form one bounded context (ADR 0004); enabling half of one leaves its own
  internal calls failing in ways its author never tested.
- **Hook subscription** may additionally be disabled while its module stays enabled.
  This is the one finer grain with a real use: a tenant keeps a module but switches
  off one of its extensions to another module's flow. Keyed by
  `(module ID, hook ref)`.
- **Individual capabilities cannot be disabled.** A module wanting a tenant-variable
  feature declares it as a setting (ADR for gap 2) and branches on it itself, where
  the author can test both branches.

### 3. The default state is declared in code, never assumed

The application declares one policy, and an App without it refuses `RegisterModule`
and `Start` with `ErrModulePolicyUndeclared`:

| `cfg.ModulePolicy` | A tenant with no record for a module | Use |
|---|---|---|
| `sannad.ModulePolicyAllEnabled()` | enabled | self-hosted, single-tenant, behaviour before this ADR |
| `sannad.ModulePolicyExplicit()` | disabled | SaaS, where enablement follows purchase |

Explicit entries override the default in both directions. The refusal's message
names the line that migrates an existing entrypoint
(`cfg.ModulePolicy = sannad.ModulePolicyAllEnabled()`), so the breaking change costs
one copy-pasted line. `ConfigFromEnv` never sets it: nothing about which modules a
tenant may use depends on the environment a process happens to start in.

**Why there is no safe default.** The codebase has two precedents and this follows
`Storage`, not `Exposed`:

- `Exposed` defaults to empty because empty is safe in both directions that matter:
  an unexposed capability is still callable in-process, and the cost of the default
  is one missing endpoint that an author notices and adds. Nothing breaks and nothing
  leaks.
- `Storage` is refused when undeclared because both possible defaults are wrong for
  someone, silently. Module policy has the same shape. Defaulting to all-enabled gives
  every new SaaS tenant every module it never bought, with no error anywhere.
  Defaulting to explicit locks every existing self-hosted deployment out of its own
  modules on upgrade. Neither failure is visible at the moment the default is
  applied, so the decision has to be made by someone who is looking.

### 4. Dependency awareness: refused, not reported

`Descriptor.Consumes` is already a wiring-time promise checked by `validateConsumes`.
Per tenant it is checked again:

- **Disabling** module B is refused while any module enabled for the same tenant
  `Consumes` a capability whose registered provider is B. The error names every
  dependent.
- **Enabling** module A is refused while any provider of A's `Consumes` is disabled
  for that tenant.
- A change is therefore applied as a **set**: `PUT /api/v1/modules/policy` takes the
  tenant's complete desired state and validates it as a whole, so "enable A and its
  dependency B" is one atomic, valid change rather than an ordering puzzle.

Hook subscriptions are not dependencies. Hooks are optional participation by
design (ADR 0003), so disabling a module whose validator is subscribed to another
module's point is allowed, and the response lists the affected hook points as a
**report** so the admin sees which flows lose a participant.

Dependency checks use the provider registered **now**. Replacing a provider
(product model, path 2) changes which module a tenant must keep enabled, and the
check follows it without configuration.

### 5. A disabled `fail_closed` validator is skipped, not failed

`fail_closed` governs a subscriber that was meant to run and broke. A disabled
subscriber was deliberately not meant to run for this tenant. Treating disablement
as failure would make a `fail_closed` subscriber impossible to switch off without
also breaking the host flow, which turns "disable" into "brick".

The safety question — "a tenant admin disables the compliance validator to bypass
it" — is an authorization question, and it is answered by authorization:
`modules:write` is held only by `owner` in the default catalog, every change is
audited with before/after state, and the dependency report names the hook points
that lose a validator before the change is applied. A module whose veto must never
be bypassable within a tenant belongs in the flow owner's own code, not in a hook
another party may switch off.

### 6. Storage, caching, and failure

- Table `module_policies`: `tenant_id`, `module_id`, `hook_key` (empty for a module
  row), `enabled`, `updated_by`, `updated_at`; primary key
  `(tenant_id, module_id, hook_key)`. The model implements `tenant.TenantAware`, is
  registered as scoped, and goes through the isolation callback. **No hand-written
  tenant predicate.**
- Reads are cached per tenant for `ModulePolicyTTL` (default 5s) and invalidated
  in-process on write; a generation counter stops a read that raced a write from
  re-caching what it read before the write. Other processes see a change within the
  TTL, the same eventual bound
  `RevocationTTL` states. A deployment needing faster containment lowers it and pays
  the read.
- **A policy read that fails refuses the call.** An unreachable database answering
  "enabled" would let an outage silently re-enable every module an explicit-mode
  tenant never bought — the same reasoning that makes revocation fail closed.
- **No tenant in context:** a capability call carrying neither a tenant nor
  `WithSystemContext` is refused with `modulekit.ErrNoCallContext`, whose message
  names the capability. Hook dispatch is refused the same way, naming the hook: the
  hook dispatcher cannot evaluate policy without a tenant either, and a hook fired
  with no tenant from a background goroutine is exactly the path that must not
  escape policy. `modulekittest.TenantContext` and `SystemContext` make test
  updates one call.
- **System context:** skips tenant policy, as it skips isolation, and **every such
  capability call is audited** as `capability.system_call` with the capability and
  the calling module. The calling module comes from the kernel, not the module: the
  bus stamps the callee module on the handler's context, hook dispatch stamps the
  subscriber, and `StartAll` stamps the module being started, all under an
  unexported key in an internal package. A call from the entrypoint is recorded as
  `entrypoint`. **The audit write is synchronous and fails closed:** if the record
  cannot be written the call is refused with `ErrSystemCallNotAudited`, because a
  policy bypass nobody can review afterwards must not run. Volume is exported as
  `sannad_system_calls_total{capability, calling_module, result}` (`audited`,
  `audit_failed`); batching is deferred until that metric shows it is needed.
  Policy reads and writes themselves refuse a system context, because
  under one the isolation callback would lift the tenant predicate from the delete
  that replaces a tenant's rows.
- Disabling retains all data. It is not uninstall and not deletion; re-enabling
  restores the module exactly as it was. Erasure stays with the data-export and
  deletion path.

### 7. Admin and provisioning surface

| Route | Permission |
|---|---|
| `GET /api/v1/modules` — installed modules, effective state, dependencies, subscriptions | `modules:read` |
| `PUT /api/v1/modules/policy` — replace the tenant's explicit state, validated as a set | `modules:write` |
| `POST /api/v1/modules/:id/enable`, `.../disable` — single change, same validation | `modules:write` |
| `POST /api/v1/modules/:id/subscriptions/:hook/{enable,disable}` | `modules:write` |

Default catalog: `owner` holds both through `**`; `admin` gets `modules:read`; others
nothing. `SeedDefaultRoles` never overwrites an existing role, so migration 00015
backfills `modules:read` to every existing `admin` role still equal to the old
catalog entry; a customised `admin` is left to its owner. `modules:write` is not
backfilled. Every write records a Kayan audit event with actor, tenant, and the
before/after state, and a refused change is audited as a refused attempt.

`GET /api/v1/capabilities` and the gRPC `List` return only exposed capabilities whose
owning module is enabled for the caller's tenant, so a listing never offers a call
the dispatch path will refuse.

`sannad.App.SetModuleEnabled(ctx, tenantID, moduleID, enabled)` gives entrypoint
provisioning code (a SaaS billing hook enabling a purchased module) the same validated,
audited operation, so the SaaS does not call its own HTTP API. Refusals map to 409
(`module_dependency`, `concurrent_change`) and 404 (unknown module or subscription).

The tenant comes from the signed session token on every route; no route takes a
tenant parameter. The OpenAPI projection documents the routes.

### 8. Tier coverage

| Tier | Provides capabilities | Subscribes to hooks | Covered |
|---|---|---|---|
| Embedded Go | yes | yes | yes, at `Bus.Call` and hook dispatch |
| WASM | yes | yes (ABI v2) | yes; registered through `RegisterModule` under its manifest ID, so ownership is recorded the same way, and `event_publish` goes through a publisher bound to that ID |
| External app (inbound via gateway) | n/a | n/a | its calls are gated exactly like any caller's |
| External provider behind a bridge module | via that module | via that module | yes, as the bridge module |

The kernel's own platform services (auth, webhooks, and the settings and sequence
services from later gaps) are not modules and are not subject to module policy.

## Consequences

- One binary can serve tenants with different module sets, without code changes or
  forks.
- The registry gains a capability-to-module ownership map, taken from the module
  being installed. On a registry with policy wired, `RegisterCapability` outside a
  module's `Install` is refused, because a capability with no owner cannot be
  policed. The deprecated `pkg/kernel` façade registers ownerless handlers and has no
  policy source, so it keeps working unchanged.
- Every dispatch gains a cached policy lookup. Warm, it is a map read; cold, one
  indexed query per tenant per TTL.
- Policy changes are eventually consistent across processes, bounded by
  `ModulePolicyTTL`. In-flight requests finish under the policy they started with.
- Existing entrypoints must declare `ModulePolicy`. Tests that call the bus with a
  bare `context.Background()` must add a tenant or a system context.
- **Sagas:** a step or compensation that calls a now-disabled module fails with
  `ErrModuleDisabled`. A forward step failing triggers compensation as usual; a
  compensation failing leaves the saga in-flight, recoverable by `RecoverSaga` once
  the module is re-enabled. The draft promised that `GET /api/v1/modules` would list
  in-flight sagas per module; `SagaRecord` carries no owning module, so that report is
  not possible without an SDK schema change and is carried forward instead.
- **Events carry a kernel-stamped publisher.** A module obtains its publisher from
  `modulekit.PublisherFrom(reg)` during `Install`; the registry binds it to the
  installing module's ID, exactly as it binds subscriptions. Every publish through
  it is checked against the tenant's module policy (`ErrModuleDisabled`,
  `ErrNoCallContext`) and carries the module ID in the `Sannad-Publisher` message
  header, which the kernel writes from an internal context key and consumers read
  as `events.Delivery.Publisher`. WASM guests publish through a publisher bound to
  their manifest ID. `App.Events()` remains the entrypoint's own, unattributed and
  ungated publisher; an entrypoint that hands it to a module opts that module out of
  both guarantees, which is the entrypoint's trusted choice and is documented as
  such. Delivery-side gating — not delivering to a disabled module's consumer —
  arrives with the first module-facing consumer (reporting gap).
- The RBAC tables were converted from hand-written tenant predicates to scoped
  `TenantAware` models in the same hardening pass (roadmap), so no kernel table
  other than the declared exemptions (`accounts`, `service_accounts`,
  `audit_events`) scopes by hand.

## Failure modes

| Failure | Behaviour |
|---|---|
| Policy store unreachable | call refused, error logged; never treated as enabled |
| Undeclared `ModulePolicy` | `RegisterModule` and `Start` fail, naming the migration line |
| Disable breaks a `Consumes` dependency | change refused, dependents named |
| Policy names a module not installed | stored rows ignored for dispatch and reported by `GET /api/v1/modules` as orphaned; writes naming one are refused |
| Concurrent writes to one tenant's policy | each write validates inside its transaction and inserts the next revision under a `(tenant, revision)` primary key, so a writer validated against stale state cannot commit; a write that fails for a non-domain reason (SQLite's lock error, PostgreSQL's unique violation) is retried with jittered exponential backoff, bounded by total elapsed time (the shared `storage.Retry`), re-reading the winner's commit, so the loser gets a dependency refusal rather than an engine error. Verified on both engines |
| Capability call or hook dispatch with no tenant and no system context | refused with `ErrNoCallContext`, naming the target |
| Capability call under a system context | allowed, policy skipped, audited with capability and calling module |
| Audit write for a system-context call fails | call refused with `ErrSystemCallNotAudited` |
| Publish by a module disabled for the tenant | refused with `ErrModuleDisabled`; nothing reaches the broker |
| Policy read or write under a system context | refused |
| Hook point owner disabled | dispatch refused with `ErrModuleDisabled` |

## Alternatives considered

- **Modules check enablement themselves** (`if !modulekit.Enabled(ctx) {…}`).
  Rejected: the forgotten check is silent, and it is the ADR 0005 argument again.
- **Separate deployments per module set.** Works today. Rejected: it is the fork
  shape, and a purchase becomes a deploy.
- **Capability-level enablement.** More flexible. Rejected: half-enabled bounded
  contexts fail inside the module in ways its author never tested; tenant-variable
  behaviour inside a module is a settings concern.
- **Default to all-enabled without a declaration.** Zero migration cost. Rejected as the
  silent-default the codebase refuses elsewhere; on a SaaS it would give every new
  tenant every module.
- **Treat a disabled `fail_closed` validator as a failure.** Maximally conservative.
  Rejected: such a subscriber could never be switched off without breaking the host
  flow.
- **Report broken dependencies instead of refusing them.** Lets an admin proceed.
  Rejected: the result is a tenant whose enabled modules fail at runtime, which
  `validateConsumes` exists to prevent at boot.

## Decisions recorded on acceptance (2026-11-26)

- **Hook dispatch with neither a tenant nor a system context is refused** with
  `ErrNoCallContext` naming the hook, the same as a capability call. Approved on
  review of the implementation: a background goroutine firing a hook with no tenant
  is the path by which policy would otherwise be escaped.

- `ModulePolicy` is required, with no environment-dependent defaulting; the
  migration is the line the error message names.
- A capability call with neither a tenant nor a system context is refused with a
  distinct error naming the capability; system-context calls skip policy and are
  audited with the calling module.
- Before tests were updated, the non-request paths were audited for capability calls
  made without a tenant or system context. None was found: the webhook consumer sets
  the tenant from the event subject, the webhook drain runs under a system context and
  makes no capability call, the only `Start` that touches storage (`examples/embedded/crm`
  seeding) uses a system context, gRPC and HTTP bridges take the tenant from the signed
  token, and WASM host calls reuse the invocation context. Nothing in the tree calls
  `RecoverSaga`; see the roadmap's carried flags. The only test that broke was the
  external-consumer compile test, which called a capability with a bare context.
