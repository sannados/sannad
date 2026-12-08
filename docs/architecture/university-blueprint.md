# Sannad University: Implementation Blueprint

How to build an all-in-one university and school management system on the Sannad OS kernel: architecture, module catalog with features, how modules connect, and the build order.

> **Superseded in part by [ADR 0012](adr/0012-commons-shared-modules.md) (2026-12-06), revision pending.** People, organizations and calendars become product-neutral `commons` modules (`sannados/commons`) shared with future products; the university keeps its domain modules in `sannados/edu`.
>
> **Status of the kernel this builds on (Nov 2026)**
> Done: capabilities and typed contracts, hooks (observer / validator / transformer), tenant isolation, storage boundary, sagas / idempotency / projections, WASM and external tiers, RBAC and audit, SSO, gap 1 (per-tenant module policy), gap 2 (typed per-tenant settings).
> In progress: gap 3 (custom fields).
> Planned: gap 4 (rules / CEL), gap 5 (number sequences), gap 6 (workflow), gap 7 (UI metadata), gap 8 (reporting), plus a secrets ADR.
> Where a module depends on a planned gap, it is marked **(needs gap N)**.

---

## Contents

1. [Principles](#1-principles)
2. [Architecture](#2-architecture)
3. [Repository layout](#3-repository-layout)
4. [Shared contracts](#4-shared-contracts)
5. [Conventions](#5-conventions)
6. [Module catalog](#6-module-catalog)
7. [How modules connect](#7-how-modules-connect)
8. [Key cross-module flows](#8-key-cross-module-flows)
9. [Cross-cutting concerns](#9-cross-cutting-concerns)
10. [Customization model](#10-customization-model)
11. [Distributions](#11-distributions)
12. [Build phases](#12-build-phases)
13. [Risks and how we handle them](#13-risks-and-how-we-handle-them)

---

## 1. Principles

These follow from the Sannad ADRs and are not negotiable inside the university product.

| # | Principle | Consequence |
|---|---|---|
| P1 | **The kernel ships no domain code.** | Everything below is built in separate repositories against `pkg/modulekit`. |
| P2 | **Modules depend on contracts, never on modules.** | A module imports `sannad-edu-contracts/...`, never another module's package. Any provider can be replaced. |
| P3 | **One owner per piece of data.** | Exactly one module writes each entity. Others hold a reference (`PartyRef`, `CourseRef`...) and resolve it, or keep a projection. |
| P4 | **One human, one party.** | A person is stored once in `parties`. "Student", "employee", "applicant", "guardian" and "alumnus" are records in other modules keyed by `PartyRef`. |
| P5 | **Extend through hooks, not edits.** | Billing blocks registration by subscribing to enrollment's validator hook, without enrollment knowing billing exists. |
| P6 | **Declared, not defaulted.** | Settings, hook policies, storage modes and consistency guarantees are declared explicitly in every module. |
| P7 | **A UMS is a distribution, not a module.** | `sannad-university` is a `main.go` plus default config that wires modules. `sannad-school` reuses most of the same modules. |
| P8 | **Batch from day one.** | Every capability that returns collections accepts a set of IDs (ADR 0004). |

---

## 2. Architecture

### 2.1 Layers

```mermaid
flowchart TB
    subgraph Clients
        ADM[Admin shell<br/>staff web app]
        SP[Student portal<br/>web + mobile]
        FP[Faculty portal]
        PP[Parent portal]
        EXT[External apps<br/>LMS, ministry, payment, SMS]
    end

    subgraph Edge
        GW[Sannad Gateway<br/>HTTP / gRPC / OpenAPI<br/>authn, tenant, RBAC, rate limit]
        BFF[Portal BFFs<br/>aggregation per portal]
    end

    subgraph Kernel["Sannad Kernel"]
        REG[Capability registry + bus]
        HK[Hook registry]
        POL[Module policy]
        SET[Settings]
        CF[Custom fields]
        SAGA[Sagas / idempotency / projections]
        AUD[Audit + RBAC]
    end

    subgraph Modules["Domain modules (separate repos)"]
        FND[Foundation<br/>parties, org, calendar,<br/>documents, notify, workflow]
        ACA[Academic<br/>catalog, admissions, enrollment,<br/>scheduling, attendance, assessment,<br/>exams, progression, credentials]
        FIN[Finance<br/>billing, aid, payments, ledger,<br/>procurement]
        PPL[People<br/>hr-core, payroll, faculty]
        CMP[Campus<br/>library, housing, transport,<br/>facilities, health, conduct]
        ENG[Engagement<br/>crm, helpdesk, careers,<br/>alumni, surveys, events]
        QLT[Quality + analytics<br/>outcomes, regulatory,<br/>reporting, insights]
    end

    subgraph Infra
        PG[(PostgreSQL)]
        NATS[(NATS JetStream)]
        OBJ[(Object storage)]
        RPT[(Reporting store)]
    end

    ADM & SP & FP & PP --> BFF --> GW
    EXT --> GW
    GW --> REG
    REG <--> Modules
    HK <--> Modules
    Modules --> PG
    Modules <--> NATS
    FND --> OBJ
    QLT --> RPT
```

### 2.2 Runtime shape

- **One binary per distribution**: `sannad-university` compiles the kernel and all first-party modules together, so module-to-module calls are in-process with no network latency.
- **PostgreSQL** is the kernel store and the default store for every module (`Storage: kernel`). SQLite is used only for development and tests.
- **NATS JetStream** carries events between modules and feeds projections, webhooks and reporting.
- **Object storage** (S3-compatible) holds documents, photos and generated PDFs. Only `documents` touches it.
- **Reporting store**: a separate PostgreSQL schema to start with, ClickHouse later if volume needs it. Fed only by events **(needs gap 8)**.
- **Marketplace / customer extensions** run as WASM (sandboxed) or external apps through the gateway, never as forks.

### 2.3 Tenancy model

| Concept | Meaning |
|---|---|
| **Tenant** | One institution (a university, a school, or a school group). Hard isolation, enforced by the kernel. |
| **Org unit** | Structure *inside* a tenant: campus → faculty/college → department → program. Owned by the `org` module. Used for scoping permissions, data and (later) settings. |
| **Multi-campus** | Many org units in one tenant, not many tenants, so cross-campus reports and student transfers still work. |
| **School group** | One tenant with one org unit per school, *or* one tenant per school when they must be legally separate. That's a per-customer choice made at provisioning. |

### 2.4 Data access pattern per relationship

| Need | Pattern | Example |
|---|---|---|
| Must be correct right now | Synchronous capability call (batch) | Enrollment checks that the course section exists and has seats |
| Another module may veto | Validator hook (`fail_closed`) | Billing blocks registration on a financial hold |
| Another module may adjust a value | Transformer hook | A scholarship module discounts the computed fee |
| React after the fact | Observer hook or event | Notify emails the student after grades publish |
| Lists, search, reports, joins | Event → local projection | Payroll keeps teaching load projected from scheduling |
| Multi-module business transaction | Saga with compensation | Offer accepted → student record → billing account → invoice → login |
| Per-institution behaviour | Swappable capability (strategy) | `edu.assessment.gpa-calculator@v1` replaced for a 5-point scale |

---

## 3. Repository layout

> **Superseded by ADR 0012 §5, revision pending:** repositories are `sannados/sannad` (kernel), `sannados/commons` (shared modules and their contracts) and `sannados/edu` (university contracts, modules and distribution), not the `sannad-*` names below.

```
github.com/sannados/
├── sannad                         # kernel (exists)
├── sannad-edu-contracts           # contract types only, no implementation
│   ├── common/v1                  # PartyRef, OrgUnitRef, TermRef, Money, Period...
│   ├── parties/v1
│   ├── org/v1
│   ├── calendar/v1
│   ├── catalog/v1
│   ├── enrollment/v1              # capabilities, hook points, event payloads
│   ├── assessment/v1
│   ├── billing/v1
│   └── ...
├── edu-modules/                   # one repo per module (or a monorepo with
│   ├── parties                    #  one Go module per directory — see 13)
│   ├── org
│   ├── calendar
│   ├── catalog
│   ├── admissions
│   ├── enrollment
│   ├── ...
│   └── locale-eg                  # Egypt localization pack
├── sannad-university              # distribution: main.go + default config
├── sannad-school                  # distribution: K-12
├── sannad-portals                 # web/mobile front-ends (admin, student, faculty, parent)
└── sannad-edu-docs                # product docs, module guides
```

Each module repo contains:

```
module.go          # Descriptor, Install, Start, Stop
contracts_impl.go  # HandleTyped for each provided capability
hooks.go           # offered hook points + subscriptions
events.go          # published / consumed events
settings.go        # SettingDefs
models.go          # tenant-aware models (no engine struct tags)
migrations/        # SQL, tested on SQLite and PostgreSQL
module_test.go     # generated guards from sannad-gen + domain tests
```

---

## 4. Shared contracts

The most important repository. Changing it is a breaking change for every module and every customer extension, so it gets the strictest review.

### 4.1 Common reference types (`common/v1`)

> **Superseded by ADR 0012 §5, revision pending:** product-neutral refs (`PartyRef`, `OrgUnitRef`, `Money`, `Period`, `LocalizedText`, `DocumentRef`, plus `CalendarRef`, `PeriodRef`) live in `sannados/commons` `contracts/common/v1`. University refs (`TermRef`, `ProgramRef`, `CourseRef`, `SectionRef`, `StudentRef`, `EmployeeRef`) stay in the university's own `common/v1`.

| Type | Fields | Notes |
|---|---|---|
| `PartyRef` | id, kind (PERSON / ORGANIZATION) | A tenant is never carried in a ref. It comes from the context. |
| `OrgUnitRef` | id, kind (CAMPUS, FACULTY, DEPARTMENT, PROGRAM_OFFICE...) | |
| `TermRef` | id | An academic period: semester, trimester, quarter, school year |
| `ProgramRef` / `CourseRef` / `SectionRef` | id | Owned by `catalog` and `scheduling` |
| `StudentRef` | id | Owned by `enrollment`; resolves to a `PartyRef` |
| `EmployeeRef` | id | Owned by `hr-core`; resolves to a `PartyRef` |
| `Money` | amount_minor (int64), currency (ISO 4217) | Never floats |
| `Period` | start, end (dates, timezone-aware) | |
| `LocalizedText` | map of language → string | Arabic and English at minimum |
| `DocumentRef` | id | Owned by `documents` |

### 4.2 Contract package contents

Each `<module>/v1` package holds, and nothing else:

- capability refs and request/response types
- hook point refs and their payload types
- event subjects and payload types
- enum types

All types must pass `modulekit.AssertPortable`.

---

## 5. Conventions

> **Superseded by ADR 0012 §4, revision pending:** capabilities are `<product>.<module>.<entity>.<operation>@vN`, one operation and one effect each (`edu.enrollment.registration.create@v1`); the names below are revised when edu starts. Module IDs are `edu.sannad.<module>` for university modules and `commons.sannad.<module>` for shared ones. Setting keys are lower `snake_case` (`registration_max_credit_hours`); the kernel refuses dots, so the `<area>.<name>` form below cannot be used.

| Item | Convention | Example |
|---|---|---|
| Module ID | `edu.sannad.<module>` | `edu.sannad.enrollment` |
| Capability | `edu.<module>.<noun>@vN` (a role, not a verb) | `edu.enrollment.students-reader@v1` |
| Hook point | `edu.<module>.<flow>.<stage>@vN` | `edu.enrollment.register.validate@v1` |
| Event subject | `edu.<module>.<entity>.<past-verb>` | `edu.assessment.grades.published` |
| Setting key | `<area>.<name>` within the module | `registration.max_credit_hours` |
| Permission | `<module>:<resource>:<action>` | `enrollment:registration:override` |
| Number sequence | `<module>.<entity>` | `enrollment.student_number` |

Every event payload carries: `id`, `occurred_at`, `sequence` (for projection ordering), the subject refs, and `actor` (`common/v1` `ActorRef`: the Kayan subject of the authorizing token, for a person or a service account; `commons/parties` resolves a person's subject to a `PartyRef`). The tenant comes from the envelope and the publisher identity from the kernel.

---

## 6. Module catalog

Each module lists: **Owns** (the data only it writes), **Features**, **Provides** (capabilities), **Offers** (hook points), **Emits** (events), **Uses** (what it consumes), **Settings** (examples), and **Extensible** (entities that accept custom fields, **needs gap 3**).

### 6.1 Foundation

#### parties: people and organizations

- **Owns:** Person, Organization, contact points, identifiers (national ID, passport), relationships (guardian-of, emergency-contact-of, sponsor-of), photo reference, account link.
- **Features:**
  - single person record across all roles, with merge and de-duplication
  - names in Arabic and Latin script, with transliteration
  - identity documents with expiry tracking
  - relationships with consent flags (for example, a parent may view grades)
  - links a Kayan account to a party, with self-service profile updates subject to approval
  - organizations: sponsors, employers, schools of origin, vendors
  - GDPR / Egyptian data-protection export and erasure, coordinated with every module
- **Provides:** `edu.parties.reader@v1` (batch), `edu.parties.writer@v1`, `edu.parties.relationships-reader@v1`, `edu.parties.account-link@v1`
- **Offers:** `edu.parties.person.validate@v1` (for example, national ID format, from `locale-eg`), `edu.parties.person.merged@v1` (observer)
- **Emits:** `person.created`, `person.updated`, `person.merged`, `relationship.changed`
- **Settings:** required identifier types, name format, duplicate-detection rules
- **Extensible:** Person, Organization

#### org: institutional structure

- **Owns:** org units and their hierarchy, positions, cost-center mapping.
- **Features:**
  - campus → faculty → department → program tree with effective dating
  - unit heads (dean, head of department)
  - cost centers for finance and budgeting
  - buildings and campus link to `facilities`
- **Provides:** `edu.org.units-reader@v1`, `edu.org.hierarchy-reader@v1` (ancestors / descendants), `edu.org.heads-reader@v1`
- **Emits:** `unit.created`, `unit.reorganized`, `head.changed`
- **Extensible:** OrgUnit

#### calendar: academic time

> **Superseded by ADR 0012, revision pending:** the general calendar (events, periods, working days, holidays) is the `commons` module `calendar`; terms and registration windows move to a thin university module, `academic-calendar`, that refers to calendar periods by ID.

- **Owns:** academic years, terms, sessions, key dates (registration window, add/drop, withdrawal deadline, exam period, grade submission deadline), holidays.
- **Features:**
  - supports semester, trimester, quarter, school year, and summer / intensive terms
  - per-program calendars where they differ
  - Gregorian and Hijri display; Ramadan schedule variants
  - "is this window open now?" queries used by every module
- **Provides:** `edu.calendar.terms-reader@v1`, `edu.calendar.windows-reader@v1`
- **Emits:** `term.created`, `window.opened`, `window.closed` (scheduled)
- **Settings:** week start day, calendar types shown, timezone

#### documents

- **Owns:** files, templates, generated documents, e-signature records.
- **Features:**
  - uploads with type checks and virus scanning
  - document templates (letters, certificates, ID cards) with merge fields, in Arabic (RTL) and English
  - PDF generation
  - QR-verifiable documents with a public verification page
  - retention policies per document type
  - e-signature integration
- **Provides:** `edu.documents.store@v1`, `edu.documents.render@v1`, `edu.documents.verify@v1`
- **Emits:** `document.generated`, `document.signed`
- **Settings:** retention per type, allowed formats, signature provider
- **Storage:** kernel store for metadata, object storage for bytes

#### notify

- **Owns:** templates, delivery log, per-person preferences.
- **Features:**
  - email, SMS, WhatsApp, push and in-app channels
  - Arabic and English templates
  - per-person preferences, quiet hours, digests
  - delivery tracking and retries
  - bulk announcements targeted by org unit, program, cohort or section
- **Provides:** `edu.notify.send@v1`, `edu.notify.announce@v1`
- **Uses:** events from all modules (configurable triggers); provider credentials **(needs secrets ADR)**
- **Settings:** enabled channels, sender identities, rate limits

#### workflow: approvals (built on gap 6)

- **Owns:** workflow definitions, instances, tasks, decisions.
- **Features:**
  - configurable approval chains per request type
  - approvers resolved by role, org-unit head or relationship (advisor, supervisor)
  - conditions **(needs gap 4)**
  - SLAs, escalation, delegation (out-of-office)
  - full audit trail
- **Used by:** student petitions, grade changes, leave requests, purchase requests, course proposals, admission decisions, refund approvals
- **Provides:** `edu.workflow.start@v1`, `edu.workflow.tasks-reader@v1`
- **Emits:** `instance.started`, `task.assigned`, `instance.approved`, `instance.rejected`

### 6.2 Academic

#### catalog: curriculum

- **Owns:** courses, programs (degrees, majors, minors, tracks), study plans, requirements, prerequisites and corequisites, equivalencies, catalog versions.
- **Features:**
  - course master data: code, title in Arabic and English, credit hours / contact hours, components (lecture / lab / tutorial)
  - program structures: required, elective groups, credit totals, track and minor rules
  - versioned catalogs, where students follow their year-of-entry version
  - prerequisite expressions (AND / OR / minimum grade / standing)
  - course equivalencies and transfer-credit mapping rules
  - learning outcomes per course and program (used by `outcomes`)
  - course and program proposal workflow
- **Provides:** `edu.catalog.courses-reader@v1`, `edu.catalog.programs-reader@v1`, `edu.catalog.requirements-reader@v1`, `edu.catalog.prerequisite-check@v1`
- **Emits:** `course.published`, `program.published`, `catalog.version-published`
- **Settings:** credit system (credit hours / ECTS / year-based), course code format
- **Extensible:** Course, Program

#### admissions

- **Owns:** application cycles, applications, application documents, test scores, interviews, evaluations, decisions, offers.
- **Features:**
  - configurable application forms per program and cycle
  - online applicant portal; agent / recruiter submissions
  - document checklist and verification
  - entrance exam and interview scheduling
  - scoring rubrics, ranking, quotas (for example, by nationality or school track)
  - decisions: admit, conditional admit, waitlist, reject, with an approval workflow
  - offer letters, acceptance, deposits
  - conversion to student via the saga in section 8.1
  - Egyptian Thanaweya Amma score import, coordinated with `locale-eg`
- **Provides:** `edu.admissions.applications-reader@v1`
- **Offers:** `edu.admissions.application.validate@v1`, `edu.admissions.score.transform@v1` (custom scoring), `edu.admissions.decision.validate@v1`
- **Emits:** `application.submitted`, `decision.made`, `offer.accepted`, `offer.declined`
- **Uses:** parties, catalog, calendar, documents, billing (application fee, deposit), workflow, crm (lead conversion)
- **Settings:** cycle dates, fee amounts, required documents per program, scoring weights
- **Extensible:** Application

#### enrollment: student records and registration

- **Owns:** student records (program, cohort, status, standing history), registrations (student × section), holds, petitions.
- **Features:**
  - **student records:** admission term, program / major / minor, catalog year, status lifecycle (active, on leave, suspended, withdrawn, graduated, dismissed) with effective dates
  - student number generation **(needs gap 5)**
  - program changes, double majors, minors
  - **registration:** windows, add/drop, waitlists with automatic promotion, section capacity, time-conflict check, credit load limits, override requests
  - **holds:** a generic hold framework that any module can place through a capability (for example "library", "finance", "conduct", "documents"), each blocking a configurable set of actions
  - **petitions:** withdrawal, leave of absence, readmission, overload, late registration, through workflow
  - **K-12 mode:** class / homeroom assignment and grade-level promotion instead of credit registration
- **Provides:** `edu.enrollment.students-reader@v1` (batch), `edu.enrollment.registrations-reader@v1`, `edu.enrollment.holds@v1` (place / release / check), `edu.enrollment.register@v1`
- **Offers:**
  - `edu.enrollment.register.validate@v1` (validator, fail_closed): billing, conduct, prerequisite, documents and custom rules subscribe here
  - `edu.enrollment.register.fee.transform@v1` (transformer): fee and discount adjustments
  - `edu.enrollment.status-change.validate@v1`
  - `edu.enrollment.registered@v1` (observer)
- **Emits:** `student.created`, `student.status-changed`, `registration.added`, `registration.dropped`, `hold.placed`, `hold.released`
- **Uses:** parties, catalog (prerequisite check), scheduling (sections, capacity), calendar (windows), workflow, numbering
- **Settings:** max / min credit hours by standing, waitlist rules, which holds block which actions, add/drop rules
- **Extensible:** Student, Registration

#### scheduling: timetable and space

- **Owns:** course offerings and sections per term, meeting patterns, room assignments, instructor assignments, room bookings.
- **Features:**
  - section creation from catalog offerings
  - instructor assignment with load checks
  - rooms: capacity, features (lab, projector, accessibility), campus
  - automatic timetable generation under constraints (clashes, instructor availability, room fit, cohort blocks)
  - manual adjustments with conflict detection
  - event and room booking for non-teaching use
  - publishes the student and faculty timetable
- **Provides:** `edu.scheduling.sections-reader@v1` (batch), `edu.scheduling.capacity@v1` (reserve / release seats; used inside the registration saga), `edu.scheduling.timetable-reader@v1`, `edu.scheduling.rooms-reader@v1`
- **Offers:** `edu.scheduling.assignment.validate@v1` (for example HR checks the instructor contract is active)
- **Emits:** `section.created`, `section.changed`, `section.cancelled`, `instructor.assigned`
- **Settings:** teaching periods / slot grid, solver constraints and weights

#### attendance

- **Owns:** sessions (generated from timetable), attendance marks, excuses.
- **Features:**
  - QR / NFC / geofenced mobile check-in; manual and bulk marking by the instructor
  - biometric device integration (external app)
  - excused absences with documents
  - threshold warnings and automatic bar-from-exam on exceeding the limit
  - parent alerts (K-12)
  - staff attendance stays in `hr-core` / timeclock, not here
- **Provides:** `edu.attendance.summary-reader@v1` (batch by student × section)
- **Offers:** `edu.attendance.threshold-reached@v1` (observer)
- **Emits:** `attendance.marked`, `threshold.warning`, `threshold.exceeded`
- **Uses:** scheduling (sessions), enrollment (rosters), enrollment holds (bar), notify
- **Settings:** absence limits per course type, warning levels, check-in window minutes

#### assessment: gradebook and grades

- **Owns:** assessment schemes per section, assessment items, raw scores, final grades, grade changes.
- **Features:**
  - per-section assessment structure (midterm, coursework, final, lab) with weights
  - gradebook for instructors; score import from the LMS
  - grading schemes (letter grades, points, pass/fail, percentage) per program
  - grade submission → review (head of department) → publish
  - incomplete grades, re-sits, grade appeals and changes through workflow
  - GPA / CGPA calculation as a **swappable capability**
- **Provides:** `edu.assessment.grades-reader@v1` (batch), `edu.assessment.gpa-calculator@v1` (strategy: default implementation included; replaceable), `edu.assessment.grade-scheme-reader@v1`
- **Offers:** `edu.assessment.grade.transform@v1` (for example rounding or curving rules), `edu.assessment.publish.validate@v1` (for example "all students graded")
- **Emits:** `grades.submitted`, `grades.published`, `grade.changed`
- **Uses:** scheduling, enrollment (roster), lms-bridge, workflow
- **Settings:** grading scheme, rounding rules, GPA scale (4.0 / 5.0 / percentage), repeat-course policy

#### exams

- **Owns:** exam timetable, seating plans, invigilation, exam eligibility, hall tickets.
- **Features:**
  - exam timetable generation without student clashes
  - room seating with spacing rules
  - invigilator assignment and duty balancing
  - eligibility (attendance bar, financial clearance) through a validator hook
  - hall tickets with QR codes
  - online exam integration with the LMS
- **Offers:** `edu.exams.eligibility.validate@v1`
- **Emits:** `exam.scheduled`, `seating.published`
- **Uses:** scheduling, enrollment, attendance, hr-core (invigilators), documents

#### progression: advising, standing, degree audit, graduation

- **Owns:** academic standing per term, advising assignments and notes, degree audit results, graduation applications and clearances.
- **Features:**
  - academic standing (good standing, warning, probation, dismissal, dean's list) computed at term end with configurable rules **(rules need gap 4)**
  - advisor assignment and caseloads; advising notes with privacy levels
  - **degree audit:** progress against the student's catalog-year program; "what-if" for a program change
  - graduation application → multi-department clearance (library, billing, housing, documents) through validator hooks
  - honours classification
- **Provides:** `edu.progression.audit@v1`, `edu.progression.standing-reader@v1`
- **Offers:** `edu.progression.graduation.validate@v1` (clearance subscribers), `edu.progression.standing.transform@v1`
- **Emits:** `standing.computed`, `graduation.approved`, `student.graduated`
- **Uses:** catalog, assessment, enrollment, workflow
- **Settings:** standing thresholds, honours bands, graduation clearance list

#### credentials: transcripts and certificates

- **Owns:** transcript requests, issued transcripts, degree certificates, verification records.
- **Features:**
  - official and unofficial transcripts (Arabic and English)
  - enrollment letters and other standard letters
  - degree certificates with QR verification
  - request portal with fees and holds
  - third-party verification API for employers and universities
- **Provides:** `edu.credentials.issue@v1`, `edu.credentials.verify@v1` (exposed externally)
- **Uses:** assessment, progression, enrollment, documents, billing
- **Emits:** `transcript.issued`, `certificate.issued`

#### lms-bridge

- **Owns:** mappings between sections and LMS courses, and sync state.
- **Features:**
  - LTI 1.3 and the vendor APIs for Moodle, Canvas and Google Classroom
  - roster sync (section → LMS course)
  - grade passback (LMS → assessment)
  - single sign-on
- **Storage:** `kernel` for mappings; a good candidate for the external tier for vendor-specific connectors

### 6.3 Finance

#### billing: student accounts

- **Owns:** fee structures, charge rules, invoices, the student ledger (account balance), payment plans, refunds, financial holds.
- **Features:**
  - fee structures by program, nationality, credit hours, year and residency
  - tuition calculated from registrations (per credit or flat band)
  - one-off and recurring charges (application, housing, transport, library fines from other modules)
  - installment plans with due dates and late fees
  - invoices and receipts (numbering **needs gap 5**), Egyptian e-invoice / e-receipt integration through `locale-eg`
  - refunds following the withdrawal refund schedule
  - financial holds placed into enrollment's hold framework
  - sponsor / third-party billing (an organization pays for a student)
  - statements and dunning
- **Provides:** `edu.billing.charge@v1` (other modules post charges), `edu.billing.balance-reader@v1` (batch), `edu.billing.account@v1`
- **Offers:** `edu.billing.charge.transform@v1` (discounts, scholarships), `edu.billing.refund.validate@v1`
- **Subscribes:** `edu.enrollment.register.validate@v1` (financial hold), `edu.progression.graduation.validate@v1` (clearance), `edu.credentials` requests
- **Emits:** `invoice.issued`, `payment.applied`, `account.overdue`, `refund.issued`
- **Uses:** enrollment, parties, payments, ledger
- **Settings:** fee tables, late-fee rules, hold thresholds, refund schedule
- **Extensible:** Invoice

#### aid: scholarships and financial aid

- **Owns:** scholarship programs, applications, awards, disbursements, conditions.
- **Features:**
  - merit, need-based, sibling, staff-child and sports scholarships
  - eligibility rules **(needs gap 4)** and renewal conditions (GPA kept)
  - awards applied as discounts through billing's transformer hook or as credits
  - sponsor reporting
- **Subscribes:** `edu.billing.charge.transform@v1`; `standing.computed` (renewal check)
- **Emits:** `award.granted`, `award.revoked`

#### payments

- **Owns:** payment intents, gateway transactions, reconciliation records.
- **Features:**
  - gateways: Paymob, Fawry, cards, bank transfer; a pluggable provider interface
  - reference codes for cash payment at outlets
  - webhook processing with idempotency
  - daily reconciliation
  - cashier desk payments (POS)
- **Requires:** **secrets ADR** before implementation
- **Emits:** `payment.succeeded`, `payment.failed`
- **Tier note:** each gateway connector is a candidate for its own small module or external app

#### ledger: accounting

- **Owns:** chart of accounts, journals, fiscal periods, budgets.
- **Features:**
  - double-entry general ledger with posting rules from billing, payroll and procurement events
  - receivables and payables, bank reconciliation
  - budgets by cost center (from `org`), with commitments
  - fiscal period close
  - financial statements
- **Provides:** `edu.ledger.post@v1`, `edu.ledger.balances-reader@v1`
- **Consumes events:** `invoice.issued`, `payment.applied`, `payroll.posted`, `po.received`
- **Note:** some customers keep their own ERP. Then this module is not installed and an external app maps the same events into their ERP.

#### procurement and inventory

- **Owns:** purchase requests, purchase orders, vendors (organizations in `parties`), receipts, stock, fixed assets.
- **Features:**
  - purchase request → approval (workflow) → purchase order → receiving → invoice matching
  - vendor management
  - stock for consumables (labs, stationery)
  - fixed-asset register with depreciation feeding `ledger`
- **Emits:** `po.approved`, `po.received`, `asset.registered`

### 6.4 People

#### hr-core

- **Owns:** employees (keyed by `PartyRef`), contracts, positions, leave, staff attendance, appraisals.
- **Features:**
  - employee lifecycle: recruitment → onboarding → contract changes → exit
  - positions linked to org units
  - leave types, balances and requests (workflow)
  - staff time clock and attendance
  - performance appraisals
  - document expiry (work permits, licences)
- **Provides:** `edu.hr.employees-reader@v1` (batch), `edu.hr.contracts-reader@v1`
- **Subscribes:** `edu.scheduling.assignment.validate@v1` (an instructor must have an active contract)
- **Emits:** `employee.hired`, `employee.terminated`, `leave.approved`
- **Extensible:** Employee

#### payroll

- **Owns:** pay rules, pay runs, payslips, deductions.
- **Features:**
  - salary structures, allowances, overtime, extra teaching hours
  - Egyptian income tax and social insurance through `locale-eg`
  - loans and advances
  - bank transfer files
  - payslips through the portal
  - posts to ledger
- **Uses:** hr-core; teaching load from `faculty` (projection)
- **Emits:** `payroll.posted`
- **Requires:** secrets ADR for bank integrations

#### faculty: academic staff profile and workload

- **Owns:** academic rank history, workload calculations, research profile, promotion files.
- **Features:**
  - teaching load from scheduling (projection), plus supervision and admin duties
  - overload / extra-hours calculation feeding payroll
  - publications, grants, research profile
  - promotion and tenure files through workflow
  - course evaluations summary (from `surveys`)
- **Consumes events:** `instructor.assigned`, `section.changed`
- **Emits:** `workload.computed`

### 6.5 Campus services

| Module | Owns | Key features | Connects through |
|---|---|---|---|
| **library** | catalog, items, loans, fines | circulation, reservations, fines, RFID, e-resource access, MARC import | places holds; posts fines to `billing.charge`; subscribes to graduation clearance |
| **housing** | buildings, rooms, beds, applications, assignments | application, allocation rules, check-in/out, inspections, maintenance tickets | charges to billing; graduation clearance; facilities tickets |
| **transport** | routes, stops, vehicles, subscriptions | route planning, subscriptions, GPS tracking (external), parent alerts (K-12) | charges to billing; notify |
| **facilities** | buildings, spaces, assets, work orders | maintenance tickets, preventive maintenance, space inventory (shared with scheduling rooms) | scheduling reads rooms; procurement for parts |
| **health** | clinic visits, medical records (restricted) | visits, immunization records, medical excuses for attendance | attendance excuses through a capability; strict RBAC |
| **conduct** | cases, sanctions | integrity and discipline cases, hearings (workflow), sanctions as holds or status changes | places holds; subscribes to the registration validator |

### 6.6 Engagement

| Module | Owns | Key features |
|---|---|---|
| **crm** | leads, campaigns, interactions | recruitment pipeline, campaigns, events and open days, lead scoring, conversion to applicant (→ admissions) |
| **helpdesk** | tickets, knowledge base | student and staff service desk, SLAs, routing by department |
| **careers** | employers, postings, internships, placements | job board, internship tracking, employer portal |
| **alumni** | alumni records (keyed by `PartyRef`), donations, chapters | directory, events, fundraising, mentorship |
| **surveys** | surveys, responses | course evaluations, satisfaction surveys, anonymous mode |
| **student-life** | clubs, memberships, events, activities | clubs, event registration, volunteering hours, co-curricular transcript |

### 6.7 Quality, compliance and analytics

#### outcomes: learning outcomes and accreditation

- **Features:**
  - map course outcomes → program outcomes → institutional outcomes
  - assessment evidence collection (link assessment items to outcomes)
  - attainment calculation
  - accreditation self-study evidence packs (NAQAAE for Egypt, ABET, AACSB...)
- **Uses:** catalog, assessment, surveys

#### regulatory: ministry and statutory reporting

- **Features:**
  - configurable report templates per authority
  - scheduled exports
  - validation before submission
  - submission log
- **Uses:** reporting projections. The Egyptian templates live in `locale-eg`.

#### reporting (built on gap 8)

- **Features:**
  - cross-module read models fed by events
  - standard dashboards: enrollment, retention, grades distribution, finance, HR
  - a report builder over the read models
  - scheduled reports
  - every report shows how current its data is
- **Storage:** separate reporting store. Never queries module tables.

#### insights: AI and predictive

- **Features:**
  - at-risk student scoring (attendance, grades, payments, LMS activity)
  - enrollment forecasting
  - timetable optimization suggestions
  - natural-language questions over the reporting store
  - an AI assistant for students and staff, answering only through capabilities the caller is allowed to use
- **Emits:** `risk.flagged` (advising and notify react)

### 6.8 Localization pack: `locale-eg`

A module with no domain data of its own. It only subscribes to hooks and supplies settings defaults and templates. This keeps every other module country-neutral.

- national ID validation and data extraction (birth date, governorate, gender)
- Thanaweya Amma and Al-Azhar certificate score import for admissions
- Egyptian grading scale presets
- Arabic document templates (transcripts, certificates, letters)
- Egyptian income tax and social insurance rules for payroll
- e-invoice / e-receipt (Egyptian Tax Authority) integration for billing **(needs secrets ADR)**
- ministry (MoHE / MoE) report templates for `regulatory`
- Egyptian public holidays and the Ramadan schedule for `calendar`

Other countries become `locale-sa`, `locale-ae` and so on.

---

## 7. How modules connect

### 7.1 Dependency map (synchronous capability use)

An arrow means "calls a capability of". Every edge goes through a contract, never through a module import.

```mermaid
flowchart LR
    parties
    org
    calendar
    catalog --> org
    admissions --> parties & catalog & calendar & documents & billing & workflow
    enrollment --> parties & catalog & scheduling & calendar & workflow
    scheduling --> catalog & calendar & org & facilities
    attendance --> scheduling & enrollment
    assessment --> scheduling & enrollment
    exams --> scheduling & enrollment
    progression --> catalog & assessment & enrollment
    credentials --> assessment & progression & documents & billing
    billing --> enrollment & parties & ledger
    aid --> billing
    payments --> billing
    hr-core --> parties & org
    payroll --> hr-core & ledger
    library --> enrollment & billing
    housing --> enrollment & billing
```

Rules:
- **No cycles in synchronous calls.** If two modules need each other, one side uses events or a hook instead.
- Foundation modules (`parties`, `org`, `calendar`, `documents`, `notify`, `workflow`) call nothing above them.

### 7.2 Hook subscriptions (who extends whom)

| Hook point (offered by) | Subscribers | Kind / policy |
|---|---|---|
| `enrollment.register.validate` | billing (financial hold), conduct (sanction), catalog prerequisite check, library (optional), custom rules (gap 4) | validator / fail_closed |
| `enrollment.register.fee.transform` | billing (tuition), aid (scholarship discount) | transformer / fail_closed |
| `progression.graduation.validate` | billing, library, housing, documents, conduct | validator / fail_closed |
| `exams.eligibility.validate` | attendance (bar), billing (clearance) | validator / fail_closed |
| `admissions.score.transform` | locale-eg (national scores), custom scoring (gap 4) | transformer / fail_closed |
| `assessment.grade.transform` | custom rounding / curving rules | transformer / fail_closed |
| `parties.person.validate` | locale-eg (national ID) | validator / fail_closed |
| `scheduling.assignment.validate` | hr-core (active contract), faculty (overload limit) | validator / fail_open or fail_closed per institution setting |
| `billing.charge.transform` | aid, sibling-discount extension | transformer / fail_closed |
| `attendance.threshold-reached` | enrollment (bar hold), notify, insights | observer |

### 7.3 Event flows (who reacts to whom)

| Event | Consumers |
|---|---|
| `parties.person.updated` | every module with a local name projection (rosters, reports) |
| `admissions.offer.accepted` | starts the matriculation saga (8.1) |
| `enrollment.registration.added/dropped` | billing (recalculate), lms-bridge (roster), attendance (sessions), reporting |
| `enrollment.student.status-changed` | billing (refund rules), housing, library, lms-bridge (suspend), notify |
| `scheduling.instructor.assigned` | faculty (workload), lms-bridge, notify |
| `assessment.grades.published` | progression (standing), credentials, notify, insights, outcomes, reporting |
| `progression.student.graduated` | alumni (create record), enrollment (status), lms-bridge, notify |
| `billing.invoice.issued` / `payment.applied` | ledger (post), notify, reporting |
| `hr.employee.hired` | parties (role), account provisioning, scheduling (eligible instructors) |
| `payroll.posted` | ledger |
| `insights.risk.flagged` | progression (advisor alert), notify |

### 7.4 Data ownership matrix (who writes what)

| Entity | Owner | Everyone else |
|---|---|---|
| Person, organization, relationship | parties | `PartyRef` + projection |
| Org unit | org | `OrgUnitRef` |
| Term, window | calendar | `TermRef` |
| Course, program, requirement | catalog | `CourseRef`, `ProgramRef` |
| Application, offer | admissions | — |
| Student record, registration, hold | enrollment | `StudentRef` |
| Section, room assignment | scheduling | `SectionRef` |
| Attendance mark | attendance | summary via capability |
| Score, grade | assessment | grades via capability / event |
| Standing, audit, graduation | progression | — |
| Invoice, balance | billing | balance via capability |
| Journal entry | ledger | — |
| Employee, contract | hr-core | `EmployeeRef` |
| Document bytes | documents | `DocumentRef` |

---

## 8. Key cross-module flows

### 8.1 Matriculation: offer accepted → enrolled student (saga)

```mermaid
sequenceDiagram
    participant ADM as admissions
    participant SAGA as matriculation saga
    participant PTY as parties
    participant ENR as enrollment
    participant BIL as billing
    participant ACC as account provisioning
    participant NTF as notify

    ADM->>SAGA: event offer.accepted
    SAGA->>PTY: ensure person (dedupe)
    SAGA->>ENR: create student record (student number via sequence)
    SAGA->>BIL: open student account
    SAGA->>BIL: post first-term charges
    SAGA->>ACC: create login + link account to party
    SAGA->>NTF: welcome message
    Note over SAGA: if any step fails, completed steps are compensated in reverse order<br/>(close account, deactivate student record...)
```

Owned by the `admissions` module (it starts the saga). Each step is idempotent. Recovery on restart uses `RecoverSaga` (the kernel work carried to before gap 6).

### 8.2 Course registration

```mermaid
sequenceDiagram
    participant ST as Student portal
    participant ENR as enrollment
    participant CAL as calendar
    participant SCH as scheduling
    participant HK as validators<br/>(billing, conduct, catalog, rules)
    participant TR as fee transformers<br/>(billing, aid)

    ST->>ENR: register(section)
    ENR->>CAL: window open?
    ENR->>SCH: section info + time conflicts (batch)
    ENR->>HK: Validate register.validate (all run, all reasons collected)
    HK-->>ENR: rejections (e.g. "billing: outstanding balance")
    alt rejected
        ENR-->>ST: refused with every reason, attributed per module
    else accepted
        ENR->>SCH: reserve seat (or waitlist)
        ENR->>TR: Transform fee
        ENR->>ENR: commit registration
        ENR-->>ST: confirmed
        ENR-)Events: registration.added
    end
```

### 8.3 Term end: grades → standing → notifications

1. Instructors submit grades (`assessment`), the head of department approves (workflow), and grades are published, emitting `grades.published`.
2. `progression` recomputes GPA through the `gpa-calculator` capability, applies the standing rules, and emits `standing.computed`.
3. `aid` checks scholarship renewal conditions on `standing.computed`.
4. `enrollment` places a probation hold if the configured standing requires it.
5. `notify` informs students, advisors and (for schools) parents.
6. `insights` refreshes risk scores, and `reporting` updates dashboards.

### 8.4 Graduation clearance

1. The student applies (`progression`), which starts a workflow.
2. `progression.graduation.validate` collects every veto at once: library (unreturned items), billing (balance), housing (room not cleared), documents (missing original certificate), conduct (open case).
3. The student sees every blocking reason in one list, each attributed to its department.
4. On approval, `student.graduated` → `credentials` issues the certificate, `alumni` creates the alumni record, and `enrollment` sets the status.

### 8.5 Teaching load → payroll

`scheduling.instructor.assigned` → `faculty` projection computes workload → `workload.computed` → `payroll` projection → the extra-hours allowance appears in the next pay run → `payroll.posted` → `ledger`.

---

## 9. Cross-cutting concerns

### 9.1 Identity and roles

- Login through the kernel (Kayan): password, OIDC, and SAML for universities with Microsoft / Google SSO.
- One account per person, linked to a `PartyRef`. A person who is both a TA and a student logs in once and sees both roles.
- Default roles shipped by the distribution (tenants can narrow and add, under the kernel's no-escalation rule):

| Role | Typical scope |
|---|---|
| Owner | the whole tenant (kept to a few people) |
| Admin | system configuration, settings |
| Registrar | enrollment, catalog, credentials |
| Admissions officer | admissions, crm |
| Dean / head of department | their org unit: approvals, grades review, reports |
| Instructor | their sections: rosters, attendance, gradebook |
| Advisor | their advisees |
| Bursar / accountant | billing, payments, ledger |
| HR officer | hr-core, payroll |
| Librarian, housing officer, ... | their module |
| Student | self-service |
| Guardian | linked students, with consent rules |
| Applicant | own application |

- **Org-unit scoping** of permissions (a dean sees only their faculty) is a module-level filter on `OrgUnitRef` until the kernel supports scoped grants. Plan a kernel ADR for scoped RBAC before Phase 2.

### 9.2 Privacy and compliance

- Egyptian Personal Data Protection Law (Law 151/2020) and GDPR for international students: consent records, export and erasure through the kernel's GDPR operations, coordinated by `parties`.
- Minors (K-12): guardian consent and stricter defaults.
- Health records and conduct cases: separate permissions, never in projections or reports without aggregation.
- Every write to a student record is audited by the kernel.
- An external security review before the first pilot.

### 9.3 Localization

- Arabic and English everywhere; RTL in every UI and generated document.
- `LocalizedText` for all user-facing master data (course titles, program names).
- Gregorian and Hijri display; local timezones; Arabic-Indic numerals as a display option.
- Country-specific rules only in `locale-*` modules.

### 9.4 Integrations

| Integration | Approach |
|---|---|
| LMS (Moodle, Canvas, Classroom) | `lms-bridge` with LTI 1.3 |
| Payment gateways | `payments` connectors (after the secrets ADR) |
| SMS / WhatsApp / email | `notify` providers |
| Biometric / turnstiles / RFID | external apps through the gateway, posting events |
| Ministry systems | `regulatory` exports; API connectors as external apps |
| Customer ERP (SAP, Oracle, Odoo) | external app consuming billing / payroll events instead of `ledger` |
| Identity providers | kernel SAML / OIDC |

### 9.5 User interfaces

- **Admin shell:** one web app that renders any installed module from the UI metadata contract **(needs gap 7)**. Until then, hand-built screens per module.
- **Portals:** student, faculty, parent and applicant. Separate front-ends with thin BFFs that aggregate capability calls.
- **Mobile app:** the student and parent portal with push notifications, digital ID and QR attendance check-in.
- A TypeScript client generated from the gateway's OpenAPI.

### 9.6 Operations

- Deployment: one container per distribution, plus PostgreSQL, NATS and object storage (the kernel's docker-compose is the base).
- Backups and disaster recovery: the kernel's backup scripts, plus object storage replication.
- Observability: kernel metrics and tracing, plus per-module business metrics (registrations per minute, payment failures).
- Load profile: plan for **registration day** (every student at once). Load-test the registration path (validators, seat reservation) before any pilot.

---

## 10. Customization model

What a university can change, from least to most effort. Every level survives upgrades.

| Level | Who | How | Examples |
|---|---|---|---|
| 1. Enable modules | Owner | module policy (gap 1) | no housing, no transport |
| 2. Settings | Admin | typed settings (gap 2) | max 21 credit hours, 4.0 GPA scale, late fee 5% |
| 3. Custom fields | Admin | gap 3 | "military status" on Student, "sponsor code" on Invoice |
| 4. Rules | Admin / analyst | expressions on hook points (gap 4) | "probation if CGPA < 2.0 for 2 terms", "block registration if 3+ absences unexcused" |
| 5. Workflows | Admin | workflow definitions (gap 6) | a grade change needs head of department + dean approval |
| 6. Extension module | Developer | hooks / WASM / external app | custom scoring formula, integration with a local bank |
| 7. Replace a module | Developer | provide the same contract | own GPA calculator, own billing |

**Rule for our own team:** a customer request is first answered at the lowest possible level. If it needs level 6 or 7, check whether the module should offer a new hook point or setting instead, so the next customer gets it at level 2–4.

---

## 11. Distributions

| Distribution | Modules | Differences |
|---|---|---|
| `sannad-university` | everything | credit-hour registration, degree audit, research / faculty, housing |
| `sannad-school` (K-12) | foundation, catalog (grade levels), enrollment (K-12 mode), scheduling, attendance, assessment, billing, payments, hr-core, payroll, transport, notify | homerooms instead of course registration, promotion between grade levels, parent portal first, transport and canteen |
| `sannad-training` | foundation, catalog, admissions-lite, enrollment, scheduling, attendance, assessment, credentials, billing, payments | short courses, cohorts, certificates |

Each distribution is a `main.go` that imports the modules, sets the module policy and default settings, and registers the localization pack for its market.

---

## 12. Build phases

Each phase ends with **exit criteria**. We don't start the next phase until they're met.

### Phase 0: kernel readiness (in progress)

> **Revision pending (ADR 0012):** the exit criterion now covers two contracts modules, `sannados/commons` `contracts/common/v1` and `sannados/edu` `contracts/common/v1`. Reviewers (human decision, 2026-12-06): the reviewer agent first, then the human approves. Gap 3 is merged, and ADR 0011 (paging) is implemented.

- Gaps 1–2 done; gap 3 (custom fields) in progress.
- Then **pause kernel gaps** and do Phase 1 before gaps 4–8.
- In parallel: `sannad-edu-contracts` common types (section 4.1).

**Exit:** gap 3 merged; contracts `common/v1` reviewed by two people.

### Phase 1: vertical slice (validates the architecture)

Modules: `parties`, `org`, `calendar`, `catalog` (minimal), `enrollment` (student records, registration, holds), `scheduling` (sections and capacity only), `billing` (fee calculation, balance, financial hold), `locale-eg` (national ID validator).

Proves:
- a validator hook from billing blocks registration, with enrollment unaware of billing
- a transformer hook calculates the fee
- settings (credit limits) and custom fields (one on Student) work end to end
- the registration path holds up under load (registration-day simulation)
- one person can be both a student and an employee (hr-core stub)

**Exit:** a demo university can be provisioned, students registered, holds enforced, fees calculated; the learnings are written up as feedback for kernel gaps 4–8.

### Phase 2: core SIS (first pilot)

Resume kernel gaps 4 (rules), 5 (sequences) and 6 (workflow), shaped by the Phase 1 learnings. Modules: full `enrollment`, `scheduling` (timetabling), `attendance`, `assessment`, `exams`, `progression`, `credentials`, `documents`, `notify`, `workflow`; student and faculty portals; secrets ADR → `payments` (Paymob / Fawry).

**Exit:** one pilot institution runs a full term (registration → attendance → grades → transcripts) on the system.

### Phase 3: admissions and finance

Kernel gaps 7 (UI metadata) and 8 (reporting). Modules: `admissions`, `crm`, `aid`, `ledger`, `reporting`, the parent portal, the mobile app, `lms-bridge`.

**Exit:** the pilot runs an admission cycle and closes a fiscal period.

### Phase 4: people and campus

`hr-core`, `payroll`, `faculty`, `library`, `housing`, `transport`, `facilities`, `procurement`, `helpdesk`.

### Phase 5: quality, engagement, AI

`outcomes`, `regulatory`, `surveys`, `careers`, `alumni`, `student-life`, `health`, `conduct`, `insights`; the `sannad-school` and `sannad-training` distributions; the marketplace for third-party extensions.

---

## 13. Risks and how we handle them

| Risk | Mitigation |
|---|---|
| Kernel designed without real load | Phase 1 vertical slice before gaps 4–8 |
| Contract churn breaks everyone | Strict review on `sannad-edu-contracts`; semver; old versions served alongside new ones; deprecation windows |
| Too many tiny modules → sagas everywhere | Split by data ownership, not by screen; merge modules that always change together |
| Synchronous call cycles | Enforced rule (7.1); a dependency check in CI |
| Cross-module reporting cost | Reporting from projections from Phase 3; budget for it explicitly |
| Eventual consistency confuses staff | Synchronous reads on screens where staff act right after a write; reports show data freshness |
| Registration-day load | Load tests in Phase 1; seat reservation designed for contention |
| Steep learning curve for module authors | `sannad-gen` templates for edu modules, a reference module, "first module in 30 minutes" guide |
| Many repos slow the team | Start with one monorepo containing one Go module per domain module (separate `go.mod` each), so boundaries stay real while tooling stays simple; split repos when external contributors arrive |
| Data protection (students, minors) | Privacy by default, audit everything, external security review before the pilot |
| Decisions owned by no one | Every ADR and contract change has a named human owner on the team |
