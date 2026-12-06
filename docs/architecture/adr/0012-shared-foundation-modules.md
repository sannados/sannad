# ADR 0012: Shared Foundation Modules

- Status: Proposed
- Date: 2026-12-06

## Context

Sannad is to carry several products: university management first, then project
management, ERP and e-commerce (`product-model.md`, "Product direction"). The university
blueprint was written for one product. Its foundation modules are domain-shaped: its
`calendar` is "academic time" (terms, registration windows), and its `common/v1` mixes
general types (`PartyRef`, `Money`, `Period`) with university ones (`TermRef`,
`StudentRef`).

Built as written, every later product would either depend on university modules or
rebuild people, organizations and calendars from scratch. The first couples products; the
second multiplies maintenance and splits the ecosystem.

The opposite failure is known too. Odoo's shared models (`res_partner` most of all) grew
fields for every app until each app paid for all the others, which ADR 0004 §3 calls the
single most important thing to avoid.

Constraints carried in:

- **AGENTS.md:** the kernel ships no domain module. Foundation modules are not kernel.
- **ADR 0004:** one owner per entity, no cross-module joins or transactions.
- **ADR 0010:** tenants extend entities with custom fields; modules extend flows with
  hooks.
- **Product model guardrails:** rule of two, no universal entity, no domain words in
  shared contracts.

## Decision

### 1. Three module layers above the kernel

| Layer | What it holds | Depends on |
|---|---|---|
| **Foundation** | records and flows two or more products share: people and organizations, org structure, calendars, documents, notifications, workflow, numbering; later invoicing, payments, tax, accounting, products, inventory, orders | kernel, other foundation contracts |
| **Domain** | one product's concepts: enrollment, issues, checkout, manufacturing | kernel, foundation contracts, its own product's contracts |
| **Distribution** | a `main.go` and default configuration for one kind of customer | everything it wires |

A module depends on contracts, never on another module's implementation (product model,
"Module-to-module calls are optional"). A foundation module never depends on a domain
module or names a domain concept.

### 2. Admission to the foundation: the rule of two, in writing

A module or contract enters the foundation only when at least two products need it. For a
product not yet built, its need counts only as a written **needs sketch**: a page listing
what that product would ask of the module (records, fields, capabilities, events, hooks).
The module's contracts are reviewed against every sketch. A need only one product has
stays in that product's domain layer, reached through custom fields, hooks, or a domain
module that refers to the foundation record by ID.

### 3. How a domain builds on the foundation

In order of preference:

1. **Refer by ID.** The domain module owns its own record and holds a foundation ref:
   `academic-calendar` owns `Term` with a `PeriodRef` into `calendar`; `enrollment` owns
   `Student` with a `PartyRef`.
2. **Tenant-defined kinds.** Where a foundation record needs a classification (event
   kind, organization type, relationship type), the tenant defines the values as data,
   not the foundation as an enum of every product's words.
3. **Custom fields** (ADR 0010) on foundation entities, which declare `Extends`.
4. **Hooks** the foundation offers (validate, transform, observe), for domain rules on
   foundation flows (`locale-eg` validating a national ID on `parties`).
5. **Replace the contract** (product model, path 2) when a product needs different
   behaviour wholesale.

Growing a foundation record with a field one product needs is not on the list.

### 4. Naming

| Item | Foundation | Domain |
|---|---|---|
| Module ID | `foundation.sannad.<module>` | `<product>.sannad.<module>` (`edu.sannad.enrollment`) |
| Capability | `foundation.<module>.<noun>@vN` | `<product>.<module>.<noun>@vN` |
| Hook point | `foundation.<module>.<flow>.<stage>@vN` | `<product>.<module>.<flow>.<stage>@vN` |
| Event subject | `foundation.<module>.<entity>.<past-verb>` | `<product>.<module>.<entity>.<past-verb>` |
| Setting key | lower `snake_case` (the kernel refuses dots) | same |
| Permission | `<module>:<resource>:<action>` | same |

### 5. Where the code lives

| Repository | Contents |
|---|---|
| `sannad` | kernel and SDK; no foundation or domain module |
| `sannad-foundation` | one Go module per foundation module, plus one contracts module (`contracts/common/v1`, `contracts/<module>/v1`) |
| one repository per product (`sannad-edu` first) | that product's contracts, domain modules and distributions |

Foundation `common/v1` holds only product-neutral refs: `PartyRef`, `OrgUnitRef`,
`Money`, `Period`, `LocalizedText`, `DocumentRef`, `CalendarRef`, `PeriodRef`.
Product refs (`TermRef`, `StudentRef`, `SectionRef`) move to the product's own
`common/v1`.

Foundation modules compile against the public kernel surface only (`pkg/modulekit` and
the root `sannad` package), as community modules must. That keeps the SDK honest: if the
foundation needs a private kernel package, a community module would too.

### 6. Versioning and compatibility

- Foundation contracts follow semantic versioning per contract. Within `v1`, changes are
  additive only. A breaking change is a new `v2` offered alongside `v1`, with a stated
  deprecation window, as hook points already are (ADR 0003).
- Each foundation contract ships a **conformance test kit** in its contracts module, so a
  replacement provider (path 2) proves it honours the contract, and the official module
  runs the same kit.
- Foundation modules are agent-friendly from their first version (ADR 0013): every
  exposed capability declares its effect and a description.

### 7. First foundation modules

`parties`, `org` and `calendar`, built in the university's Phase 1, each with needs
sketches from the university, project management, ERP and e-commerce. The university
gets a thin `academic-calendar` domain module for terms and registration windows. The
rest of the foundation list in §1 is admitted later, one module at a time, under §2.

## Consequences

- Every product after the first starts with people, organizations and calendars working,
  customizable by the same means, and agents can operate them the same way.
- Foundation contracts become the most widely depended-on API after the kernel. They get
  the strictest review, conformance kits, and additive-only change.
- Phase 1 takes slightly longer: three general modules and needs sketches instead of three
  university modules.
- Some needs will be shaped wrong before a second product exists; the needs sketches and
  the rule of two limit, but do not remove, that risk.

## Alternatives considered

- **One suite with shared models (the Odoo shape).** Fastest to start; every app grows
  the shared models, and upgrades break across apps. Rejected by ADR 0004.
- **Each product builds its own people, organizations and calendars.** No coupling;
  duplicated work, inconsistent customization, and no shared ecosystem. Rejected.
- **A generic entity platform** (everything is a configurable entity, EAV). Maximum
  flexibility; poor performance, weak typing, and poor developer and agent experience.
  Rejected: it puts the abstraction in the data model, which the product model rules out.
- **Foundation modules inside the kernel repository.** Simpler releases; contradicts
  AGENTS.md (the kernel ships no domain module) and would let foundation code reach
  private kernel packages. Rejected.

## Decisions to revisit

1. **Repository layout** if multi-module releases in `sannad-foundation` prove painful
   (one repository per foundation module is the alternative).
2. **The `foundation.` prefix** if it proves too long in practice.
