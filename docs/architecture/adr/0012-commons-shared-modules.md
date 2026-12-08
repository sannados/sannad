# ADR 0012: Shared Modules (commons)

- Status: Accepted
- Date: 2026-12-06

## Context

Sannad is to carry several products: university management first, then project
management, ERP and e-commerce (`product-model.md`, "Product direction"). The university
blueprint was written for one product. Its commons modules are domain-shaped: its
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

- **AGENTS.md:** the kernel ships no domain module. Commons modules are not kernel.
- **ADR 0004:** one owner per entity, no cross-module joins or transactions.
- **ADR 0010:** tenants extend entities with custom fields; modules extend flows with
  hooks.
- **Product model guardrails:** rule of two, no universal entity, no domain words in
  shared contracts.

## Decision

### 1. Three module layers above the kernel

| Layer | What it holds | Depends on |
|---|---|---|
| **Commons** | records and flows two or more products share: people and organizations, org structure, calendars, documents, notifications, workflow, numbering; later invoicing, payments, tax, accounting, products, inventory, orders | kernel, other commons contracts |
| **Domain** | one product's concepts: enrollment, issues, checkout, manufacturing | kernel, commons contracts, its own product's contracts |
| **Distribution** | a `main.go` and default configuration for one kind of customer | everything it wires |

A module depends on contracts, never on another module's implementation (product model,
"Module-to-module calls are optional"). A commons module never depends on a domain
module or names a domain concept.

### 2. Admission to commons: the rule of two, in writing

A module or contract enters commons only when at least two products need it. For a
product not yet built, its need counts only as a written **needs sketch**: a page listing
what that product would ask of the module (records, fields, capabilities, events, hooks).
The module's contracts are reviewed against every sketch. A need only one product has
stays in that product's domain layer, reached through custom fields, hooks, or a domain
module that refers to the commons record by ID.

### 3. How a domain builds on commons

In order of preference:

1. **Refer by ID.** The domain module owns its own record and holds a commons ref:
   `academic-calendar` owns `Term` with a `PeriodRef` into `calendar`; `enrollment` owns
   `Student` with a `PartyRef`.
2. **Tenant-defined kinds.** Where a commons record needs a classification (event
   kind, organization type, relationship type), the tenant defines the values as data,
   not commons as an enum of every product's words.
3. **Custom fields** (ADR 0010) on commons entities, which declare `Extends`.
4. **Hooks** commons offers (validate, transform, observe), for domain rules on
   commons flows (`locale-eg` validating a national ID on `parties`).
5. **Replace the contract** (product model, path 2) when a product needs different
   behaviour wholesale.

Growing a commons record with a field one product needs is not on the list.

### 4. Naming

| Item | Commons | Domain |
|---|---|---|
| Module ID | `commons.sannad.<module>` | `<product>.sannad.<module>` (`edu.sannad.enrollment`) |
| Capability | `commons.<module>.<entity>.<operation>@vN` (`commons.parties.party.merge@v1`) | `<product>.<module>.<entity>.<operation>@vN` |
| Hook point | `commons.<module>.<flow>.<stage>@vN` | `<product>.<module>.<flow>.<stage>@vN` |
| Event subject | `commons.<module>.<entity>.<past-verb>` | `<product>.<module>.<entity>.<past-verb>` |
| Setting key | lower `snake_case` (the kernel refuses dots) | same |
| Permission | `<module>:<resource>:<action>` | same |

A capability is one operation with one effect (ADR 0013 §1), so its name is the entity
and the operation, parallel to the event subject (`party.merge`, `party.merged`). Lower
`snake_case` segments. Amended 2026-12-08 (human decision) from `<module>.<noun>`, which
had no rule for a noun serving several effects.

These prefixes are for official Sannad modules. Community and customer modules keep the
reverse-DNS form they own (`com.acme.announcements`), which the kernel already derives
migration tables from; `commons.` and `<product>.` are reserved by convention, not by
the kernel.

### 5. Where the code lives

| Repository | Contents |
|---|---|
| `sannados/sannad` | kernel and SDK; no commons or domain module |
| `sannados/commons` | one Go module per commons module, plus one contracts module (`contracts/common/v1`, `contracts/<module>/v1`); each Go module tagged and versioned on its own (`parties/v1.2.0`) |
| `sannados/<product>` (`sannados/edu` first) | that product's contracts, domain modules and distributions |

Repositories are named `sannados/<name>`, never `sannad-<name>`: the kernel is
`sannados/sannad`, and a prefix would make every repository read as part of it. The
name `commons` was chosen over `core`, `base` and `foundation`, which all read as the
kernel.

`commons` starts as one repository, as Odoo's apps do, but without Odoo's lockstep
versioning: each module has its own semantic version. If a functional area grows its own
team or release pace, it moves to its own repository, split by area as the Odoo
Community Association does (`OCA/sale-workflow`), not one repository per module. A split
changes Go import paths, which is a breaking change for every user, unless imports use a
vanity path (decision to revisit 2).

Commons `common/v1` holds only product-neutral refs: `PartyRef`, `OrgUnitRef`,
`Money`, `Period`, `LocalizedText`, `DocumentRef`, `CalendarRef`, `PeriodRef`.
Product refs (`TermRef`, `StudentRef`, `SectionRef`) move to the product's own
`common/v1`.

Commons modules compile against the public kernel surface only (`pkg/modulekit` and
the root `sannad` package), as community modules must. That keeps the SDK honest: if the
commons needs a private kernel package, a community module would too.

### 6. Versioning and compatibility

- Commons contracts follow semantic versioning per contract. Within `v1`, changes are
  additive only. A breaking change is a new `v2` offered alongside `v1`, with a stated
  deprecation window, as hook points already are (ADR 0003).
- Each commons contract ships a **conformance test kit** in its contracts module, so a
  replacement provider (path 2) proves it honours the contract, and the official module
  runs the same kit.
- Commons modules are agent-friendly from their first version (ADR 0013): every
  exposed capability declares its effect and a description.

### 7. First commons modules

`parties`, `org` and `calendar`, built in the university's Phase 1, each with needs
sketches from the university, project management, ERP and e-commerce. The university
gets a thin `academic-calendar` domain module for terms and registration windows. The
rest of the commons list in §1 is admitted later, one module at a time, under §2.

## Consequences

- Every product after the first starts with people, organizations and calendars working,
  customizable by the same means, and agents can operate them the same way.
- Commons contracts become the most widely depended-on API after the kernel. They get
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
- **Commons modules inside the kernel repository.** Simpler releases; contradicts
  AGENTS.md (the kernel ships no domain module) and would let commons code reach
  private kernel packages. Rejected.

## Decisions to revisit

1. **Repository layout** if multi-module releases in `sannados/commons` prove painful
   (one repository per commons module is the alternative).
2. **Vanity import paths** (for example `sannad.dev/commons/parties`, served by a redirect
   page), which would let a repository split without changing imports. Needs a domain;
   undecided. Decide before the first tagged release of `commons`.
