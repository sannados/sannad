# ADR 0013: Agent Access to Sannad Products

- Status: Accepted
- Date: 2026-12-06

## Context

AI agents are Sannad's third audience (`product-model.md`, "Three audiences"). This ADR
covers agents that **operate** a deployed product on behalf of a person or a service.
Agents that **build** modules are served by machine-checked rules, the generator,
`AGENTS.md` and the review loop, which need no new mechanism.

An operating agent today would have to scrape screens or call the HTTP API with a
person's full session. Neither tells the agent what an operation does, neither lets a
tenant limit what agents may do, and the audit trail cannot tell the person from the
agent acting for them.

Much of what agents need already exists:

- **Capabilities are typed, portable contracts** (ADR 0001, `AssertPortable`), and the
  external bridge exposes only those a module lists in `Descriptor.Exposed` (ADR 0002).
  `Registry.ListExposedFor` already filters them by the caller's tenant policy.
- **Identity is Kayan's**, the tenant comes from the signed token (ADR 0005), and service
  accounts exist.
- **Paged lists** (ADR 0011), **stable error codes** at the gateway, **idempotency**
  helpers in the SDK, and **personal-data flags** on custom fields (ADR 0010).

What is missing is what an agent needs before it acts: what an operation does, in words,
and whether it is safe to run without asking a human.

## Decision

### 1. Every exposed capability declares its effect and describes itself

```go
Descriptor{
    Exposed: []modulekit.CapabilityRef{StudentsReader, Register},
    Docs: []modulekit.CapabilityDoc{
        {Ref: StudentsReader, Effect: modulekit.EffectRead,
         Summary: "List students of a section, paged"},
        {Ref: Register, Effect: modulekit.EffectWrite,
         Summary: "Register a student in a section",
         Description: "Validated by the registration hook; may be refused by holds."},
    },
}
```

- `Effect` is one of `read`, `write` (changes state, reversible through the product) and
  `destructive` (deletes, erases, purges, pays, or otherwise cannot be undone through the
  product).
- **Declared, not defaulted.** An exposed capability without a `CapabilityDoc`, an
  effect, or a summary is refused at registration. There is no safe default: guessing
  `read` would let an agent run a destructive call unasked; guessing `destructive` would
  make everything need a human and teach users to click through.
- Capabilities that are not exposed may declare docs too, and should.
- New SDK types: `Descriptor.Docs`, `CapabilityDoc` and `Effect`. No existing field
  changes, but the registration rule is new: **an existing module that exposes a
  capability and declares no docs is refused after this change.** That is a breaking
  change for exposers, accepted by the human on 2026-12-06 (escalation answer 1). Every
  exposed capability in this repository (examples, tests, WASM fixtures) gets its docs in
  the same change, and the CHANGELOG carries an upgrade note.
- `CapabilityDoc` and `Effect` are plain data and pass `AssertPortable`; a test asserts it.
- **WASM modules** declare docs in the operator-approved manifest, beside `Exposed`
  (`ApprovedManifest.Docs`, and `WASMConfig.Manifest.Docs` in the public API), because a
  guest's descriptor is built from its manifest (`wasmhost.Module.Descriptor`). The same
  registration rule applies: an exposed guest capability without docs is refused.
- **External apps** expose nothing through the registry, so the rule does not reach them.

Field-level descriptions for request and response types come from an optional interface
on the contract type (`Describe() map[string]string`), because the SDK forbids struct
tags beyond what encoders need. Absent, the schema has types but no field descriptions. A
contract carried as raw JSON (`modulekit.RawPayload`, which WASM guests use) has no Go
type to generate a schema from; its tool lists the summary and description only, and the
request schema is an open object, until the manifest can carry a JSON Schema (gap 9).

### 2. Capabilities become agent tools through the gateway

A gateway endpoint speaks the Model Context Protocol (MCP) over HTTP. It lists, as tools,
the exposed capabilities the caller may call, with JSON Schemas generated from the
contract types and the declared docs. Today the only filter available is
`ListExposedFor` (tenant module policy): capabilities declare no required permission in
the SDK, so the gateway cannot tell in advance which calls the caller's roles allow. Gap 9
either adds a per-capability permission declaration, so the list is filtered by the
caller's permissions, or lists all policy-enabled tools and lets refused calls fail with a
permission error. The endpoint accepts the same Kayan tokens as the gateway (§3).
A tool call goes through the bus exactly as a gateway call does: same token, tenant,
module policy, permissions, hooks and audit. No agent path bypasses anything a person's
call would meet.

Products therefore get an agent interface without writing one. A product that wants
richer agent behaviour (multi-step tools, prompts) builds it as an ordinary module.

### 3. Agents act as someone, and the audit says so

- An agent presents a Kayan token: a service account's own, or a **delegated** token
  issued to the agent for a person, carrying the person as subject and the agent as
  actor. Delegation is Kayan work (token exchange); if Kayan lacks it, it is added to
  Kayan, not built here.
- A delegated token can only narrow the person's permissions, never widen them.
- Audit records carry both: "agent X acting for person Y".
- **Tenant agent policy:** a tenant decides which effects agents may use: read only
  (default for new tenants), read and write, or all. A destructive tool is never callable
  by an identified agent unless the tenant allows it, and the gateway marks it as needing human
  confirmation in the tool listing.
- **What the policy can and cannot bind.** The gateway can only treat as an agent a
  caller whose token says so: a delegated token with an actor, or a service account
  marked as an agent. An agent that uses a person's own session, or an unmarked service
  account, is indistinguishable from that person or service, and the tenant agent policy
  does not apply to it; their ordinary permissions do. The MCP endpoint accepts any valid
  token, and applies the agent policy to those that identify an agent. Tenants who want
  every agent bound must issue agents delegated tokens or agent-marked service accounts,
  and the documentation says so plainly.

### 4. Safe writes

- **Idempotency:** write and destructive tools accept an idempotency key, so an agent
  retrying after a timeout does not act twice. This is **new gap 9 work**: the SDK's
  `modulekit.Idempotent` only deduplicates event deliveries per consumer
  (`consumer, eventID` in `modulekit_processed_events`), and nothing deduplicates requests
  today. Gap 9 adds a request-idempotency record keyed by (tenant, caller, capability,
  key), kept for a bounded time and storing the first response, checked by the gateway
  before the call reaches the bus.
- **Preview:** a module may offer a preview capability for a write (same request, returns
  what would change, `Effect: read`), linked in its `CapabilityDoc`. Agents and UIs use
  the same preview.
- **Approval:** where a tenant requires a human for a write, the call becomes a workflow
  approval request (blueprint `workflow`), not a refusal the agent retries.

### 5. Personal data

Tool results respect field-level personal-data flags: custom fields declare
`personal_data` (ADR 0010), and contract types may mark fields personal through the same
`Describe` mechanism. A token may carry a no-personal-data restriction, under which the
gateway redacts those fields. Erasure and export stay as ADR 0010 defines them.

### 6. Errors an agent can act on

Tool errors carry the gateway's stable error code and a message that states the fix, as
kernel errors already aim to (`ErrNullSortKey`: "declare it NOT NULL"). A refused call
says whether retrying, asking a human, or changing the request is the way forward.

The refusal codes come first, before Phase 1, because commons contracts name them and
their conformance kits assert them (ADR 0012 §6). A handler returns one of three SDK
sentinels for a well-formed call it refuses, wrapped with the detail:

| Sentinel | Code | HTTP / gRPC | Way forward |
|---|---|---|---|
| `ErrInvalidRequest` | `invalid_request` | 400 / `InvalidArgument` | change the request |
| `ErrPrecondition` | `precondition_failed` | 409 / `FailedPrecondition` | change the record's state first, which may need a person |
| `ErrVersionConflict` | `version_conflict` | 409 / `Aborted` | read again, reapply, retry |

Other sentinels gain codes on the same table:

| Sentinel | Code | HTTP / gRPC |
|---|---|---|
| `ErrNotFound` (and an unknown or unexposed capability, answered alike) | `not_found` | 404 / `NotFound` |
| `ErrForbidden` | `forbidden` | 403 / `PermissionDenied` |
| `ErrModuleDisabled` | `module_disabled` | 403 / `PermissionDenied` |
| `ErrTypeMismatch`, `ErrInvalidPage`, `ErrInvalidCursor`, `ErrExtensionValue`, `ErrUnknownExtension`, a malformed reference or oversize body | `invalid_request` | 400 (413 for size) / `InvalidArgument` |
| `ErrCursorStale` | `cursor_stale` | 400 / `InvalidArgument` |
| `ErrHookRejected` (a validator veto, ADR 0003) | `rejected` | 422 / `FailedPrecondition` |
| `ErrDuplicate` | `duplicate` | 409 / `AlreadyExists` |
| `ErrBusy` (contention outlasting the store's retries) | `busy` | 503 / `Unavailable` |
| `ErrNoCallContext`, no tenant context | `unauthorized` | 401 / `Unauthenticated` |
| anything else | `internal` | 500 / `Internal` |

One table in the bridge maps every sentinel for both transports. The public message is
fixed per code; the wrapped detail is logged, never returned, because it can name another
tenant's data. A handler wraps exactly one sentinel: errors.Is sees every wrapped
sentinel, but the bridge answers with the first in table order. The 401 and 429 answered by the shared authentication and rate-limit step in front
of the bridge carry no code yet; they gain one with gap 9.


### 7. Sequencing

- **Before Phase 1:** §1 only (effects and summaries in the SDK, checked at
  registration), because adding it after modules exist means touching every one.
- **Before Phase 1, with the commons conformance kits:** the §6 refusal codes (added
  2026-12-08).
- **After Phase 1, as kernel gap 9:** §2 to §6 (MCP bridge, delegated identity, tenant
  agent policy, safe writes, redaction), shaped by what the vertical slice exposes.

## Consequences

- Every Sannad product is operable by agents through one mechanism, with the same
  permissions, tenant isolation and audit as a person.
- Module authors write one more declaration per exposed capability. The registration
  check makes it impossible to forget.
- Tenants get a single switch for what agents may do.
- Kayan gains token exchange (delegation) if it lacks it.

## Alternatives considered

- **Leave agents to each product.** Every product builds its own agent API, with its own
  safety rules. Rejected: the kernel already has the typed contracts that make a shared
  one cheap.
- **OpenAPI only.** Agents can read OpenAPI, but it has no notion of effect, delegation or
  tenant agent policy, and the HTTP routes are not the capability contracts. OpenAPI stays
  for HTTP clients; it is not the agent interface.
- **Infer effects from names or HTTP verbs.** Unreliable (`register` is a write, `purge`
  is destructive, both could be POST), and a wrong guess is a safety failure. Rejected for
  "declared, not defaulted".
- **A separate agent permission model.** Duplicates RBAC and Kayan. Rejected: agents use
  the same permissions, narrowed by delegation and the tenant's agent policy.

## Decisions to revisit

1. **Effect granularity.** Three values may prove too coarse (for example, "write that
   notifies a person" or "write that costs money"); add values additively if needed.
2. **The default tenant agent policy** (read only) once real tenants use agents.

## Implementation notes

1. **§1 implemented** (2026-12-06): `modulekit.Effect`, `modulekit.CapabilityDoc`,
   `Descriptor.Docs`, and `modulekit.ValidateDocs`, called by `Registry.RegisterModule`.
   Refused: an exposed capability without a doc, a missing or unknown effect, an empty
   summary, a doc for a capability the module does not provide, and a capability
   documented twice. WASM: `wasmhost.ApprovedManifest.Docs` and
   `sannad.WASMManifest.Docs`, copied into the guest's descriptor. Tests:
   `TestExposedCapabilitiesMustBeDocumented`, `TestUndocumentedExposedGuestCapabilityIsRefused`,
   `TestCapabilityDocsArePortable`. Negative control: without the `ValidateDocs` call,
   both refusal tests fail.
   The optional `Describe()` interface for field descriptions (§1) is not built here: only
   the gap 9 schema generator reads it, so it arrives with that generator. The public
   `sannad.App.RegisterWASM` path is covered by `TestPublicAppWASMExposureNeedsDocs`.
