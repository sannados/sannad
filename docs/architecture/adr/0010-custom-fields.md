# ADR 0010: Custom Fields on Module Entities

- Status: Accepted
- Date: 2026-11-27

## Context

The third customization gap. ADR 0009 lets a tenant tune how a module *behaves*. This
ADR lets a tenant record data the module's author did not anticipate: an extra
identifier type on a person, a sponsor reference on an enrolment, a cost centre on a
purchase order. Today the only routes are a fork, or a module author adding columns
for every tenant's wishes until the entity is a god-object. That is exactly the
`res_partner` path ADR 0004 §3 exists to avoid.

The task poses the central choice:

- **(a) a schema-validated extension column on the owning module's table**, or
- **(b) a kernel-owned extension store keyed by entity ref**, the Shopify-metafields
  shape.

It also requires that extension values commit in the same transaction as the entity
write.

Facts that constrain the choice:

1. **ADR 0006 §2.** A module gets a transaction over its own data only. A kernel-owned
   extension table is not the module's data.
2. **ADR 0004 §4 and ADR 0005.** No cross-module joins. The isolation callback refuses a
   join into a scoped table from an unscoped one, and module code never sees another
   table.
3. **`Descriptor.Storage` may be `own`** (ADR 0006 amendment). The module's data may not
   be in the kernel's database at all.
4. **The SDK forbids every `database/sql` import and every engine struct tag**
   (`boundary_test.go`). A value type cannot implement `driver.Valuer`.
5. **`modulekit.Store` has no ordering or pagination.** `Find` returns matches in engine
   order. This is a pre-existing limit, not one this ADR introduces; it gets its own
   ADR next.
6. **Custom fields will hold personal data.** A national ID, a guardian's phone number.
   Egyptian PDPL (Law 151/2020) and GDPR require that it be exportable and erasable, and
   it must not leak into places the tenant did not intend, such as event payloads that
   leave the process.

## Decision

### 1. Option (a): the extension values live in the owning module's row

A module that opts in adds one column to its own table, in its own migration:

```sql
ALTER TABLE contacts ADD COLUMN extensions TEXT NOT NULL DEFAULT '{}';
```

Its model carries the column as `modulekit.Extensions` and implements
`modulekit.Extensible`:

```go
type Contact struct {
    TenantID   string
    ID         string
    Name       string
    Extensions modulekit.Extensions // tenant-defined fields, JSON in one column
}

func (Contact) EntityType() string { return "contact" }
```

Why (a), weighed against (b):

| | (a) column on the module's row | (b) kernel store keyed by entity ref |
|---|---|---|
| Same-transaction commit (task requirement) | **by construction**: one row, one write | only if the kernel table shares the module's connection and engine. That is a cross-store transaction ADR 0006 §2 rules out, and impossible for `Storage: own` |
| Data ownership (ADR 0004) | the module owns all of its entity | part of every module's entity lives in one shared kernel table, the god-table ADR 0004 §3 calls the single most important thing to avoid |
| Delete, export, erasure | follow the row; the platform supplies the field-aware parts (§5) | a second place every module must remember to clean up |
| Filtering | a predicate on the module's own table (§7) | a join from the module's table into the kernel's, which ADR 0004 and the isolation callback both refuse; or a two-step ID lookup that breaks pagination |
| `Storage: own` modules | supported: the module stores the column itself and calls validation (§3) | unsupported |
| Module schema change needed | one column, once | none |

(b) suits Shopify because apps cannot alter Shopify's tables. Here the module owns its
schema, so the column costs one migration line, and (b)'s advantages do not apply.

**`modulekit.Extensions` is a string-backed type** holding a JSON object. A string maps
to a TEXT column with no driver interface and no struct tag, which satisfies the
boundary test. `MarshalJSON` and `UnmarshalJSON` embed it as a JSON object, not an
escaped string, so a capability response or event carries
`"extensions": {"national_id": "…"}`. It passes `AssertPortable`. Generic accessors read
it typed: `modulekit.Ext[T](e, key)`. A module never edits the JSON by hand.

### 2. Modules opt in per entity type: a public API commitment

```go
Descriptor{
    // ...
    Extends: []modulekit.ExtensibleType{
        {Name: "contact", Description: "A person or organisation", MaxFields: 50},
    },
}
```

- `Name` is the entity type, matching `EntityType()` on the model. `MaxFields` is
  required, so a tenant cannot add unbounded fields; it is not defaulted. It counts live
  fields and deleted fields whose values are not yet purged (states `deleted` and
  `purging`, §4), since both occupy rows.
- Declaring a type promises tenants that their fields survive upgrades. **Removing a
  declared type is a breaking change**, versioned like a hook point.
- At registration, every model in `ScopedModels()` that implements `Extensible` must name
  a declared type, and every declared type must have such a model. A mismatch is refused:
  a type nobody stores, or a model whose extensions nothing validates.
- Only `Storage: kernel` and `Storage: own` modules may declare types. `none` has no rows.
- A `Storage: own` module that declares a type must also implement
  `modulekit.CustomFieldPurger` (§4). Registration refuses it otherwise: the platform
  cannot purge rows it does not store, and there is no safe default.

### 3. Field definitions and write-time validation

**Field definitions** are per tenant, managed through the admin API (§8), and stored by
the kernel in `custom_fields`:

| Property | |
|---|---|
| `key` | lower `snake_case`, 1–64 characters; credential-like keys refused, as for settings (ADR 0009 §2) |
| `type` | the settings types (`bool`, `int`, `decimal`, `string`, `enum`, `duration`, `string_list`) plus `date` (ISO 8601 `YYYY-MM-DD`), validated by the same `settingschema` decoder |
| `required` | a value must be present on create, and may not be cleared (§6) |
| `constraints` | as settings: bounds, scale, length, pattern, enum values, max items |
| `label`, `description` | **localized**: the blueprint's `LocalizedText` shape, a map from BCP 47 language tag to text, e.g. `{"ar": "الرقم القومي", "en": "National ID"}`. `label` needs at least one entry. The kernel stores and returns the map; choosing a language and falling back is the UI's and the `locale-*` modules' concern, not the kernel's |
| `personal_data` | **required, not defaulted**: whether values identify or describe a person (§5). A definition without it is refused. It may change from `false` to `true`; `true` to `false` is refused (`ErrPersonalDataDowngrade`): delete the field and create a new one instead, so values once declared personal stay covered by erasure until purged |
| `in_events` | optional, default `true`. `false` removes the field from event and hook payloads (§5) |
| `backfill` | optional, only with `required`: a value written into existing entities that lack the field (§6) |

Secrets are forbidden in custom fields as in settings: credential-like keys are refused,
and the description says so. A custom field is tenant data shown in admin UIs and
carried in responses; it is the wrong place for a password or an API key.

**On the kernel store, validation cannot be forgotten.** The storage adapter checks every
`Create`, and every `Update` whose changes include the `extensions` column, for any value
implementing `Extensible`. It validates against the tenant's definitions for that
module and entity type, read from a per-tenant cache. The checks:

- every key is a live field (a deleted field's key is refused, §4);
- every value satisfies its type and constraints;
- on `Create`, every `required` field is present;
- on `Update`, no `required` field that the stored row has is removed or set to null;
- the stored blob, hidden values included, is at most 16 KiB.

Any failure refuses the write with `modulekit.ErrExtensionValue`, listing every problem.
The check runs inside the module's own `Create` or `Update`, so it is part of the write,
and a refusal rolls back the module's transaction. This is the same posture as tenant
isolation (ADR 0005): a callback, not a call the module author must remember.

An `Update` that changes `extensions` is a per-row read-modify-write inside the adapter:
it reads each matched row in the module's transaction, checks the required rule against
that row's stored value, keeps its hidden values (§4), and writes the merged blob. A
module therefore never deletes hidden values by rewriting an entity it loaded.

**The read locks the row.** Without a lock, an `Update` could read a row still holding a
hidden key, a purge or an erasure could then commit, and the `Update` would write the
key back: a purged value resurrected under a key about to be freed, or an erasure
undone. One mechanism closes both races, on one path: the adapter reads the rows it will
merge with `SELECT … FOR UPDATE` on PostgreSQL, and purge (§4), backfill (§6) and
`ErasePersonalFields` (§5) all go through the same locked read-modify-write. On SQLite
transactions are serializable in every journal mode: a merge whose read went stale
before it writes fails rather than overwriting, as `SQLITE_BUSY` in rollback-journal
mode or `SQLITE_BUSY_SNAPSHOT` in WAL mode. The deployer supplies the DSN, so the mode
is not assumed. Either way the engine gives the same guarantee, and the conflict
surfaces as a `storage.IsConflict` error. Purge and backfill batches run under `storage.Retry`; a
module's own `Update` returns the conflict like any other write conflict.

`TestCustomFieldMergeCannotResurrectPurgedValues` and
`TestCustomFieldMergeCannotUndoErasure` run an `Update` and a purge (respectively an
erasure) against the same row concurrently, over many rounds, and assert the key is
absent afterwards. Both run on SQLite and PostgreSQL. A test seam pauses the `Update`
between its read and its write, so the interleaving is forced rather than left to
scheduling. Negative control: removing `FOR UPDATE` makes both fail on PostgreSQL. On
SQLite the guarantee is the engine's and there is no adapter mechanism to remove; the
tests there show the race surfaces as a conflict, never as a resurrected value.

**On `Storage: own`, validation is a call**: `cf, _ := modulekit.CustomFieldsFrom(reg)`,
then `cf.Validate(ctx, "contact", stored, next)` before the module writes, and
`cf.Merge(ctx, "contact", stored, next)` to carry hidden values forward. As with
isolation under `own`, this is the author's claim, not a mechanism. The startup report
names such modules, as it already names their storage.

### 4. Definition evolution: deletion hides, purge destroys, nothing resurrects

- A field's **type is permanent** for a tenant, as a setting's is. Changing it is
  refused; delete the field and create a new key.
- **States.** A definition is `live`, `deleted` or `purging`. Every transition is
  revision-guarded under `storage.Retry`, so two admins acting at once see one outcome
  and a 409 for the other.

  | From | Delete | Restore | Purge |
  |---|---|---|---|
  | `live` | to `deleted` | 409 | 409 (delete first) |
  | `deleted` | no-op | to `live` | to `purging` |
  | `purging` | no-op | **409**: values are partly destroyed | resumes the purge |

- **Deleting** a field marks its definition `deleted`. The values stay in the rows as
  **hidden values**: the adapter strips them from every ordinary read, response and
  event, and refuses writes of the key. Hidden values remain the tenant's data about a
  person, so they stay covered by export and erasure (§5).
- **Restore** brings a deleted, unpurged field back exactly as it was, values included.
  This is the mis-click recovery, and it is the same definition, not a reuse.
- **Purge** destroys a deleted field's values. Starting it moves the definition to
  `purging`; from then on it cannot be restored. The platform removes the key from every
  row in batches through the locked read-modify-write (§3), each batch its own
  transaction under `storage.Retry`, keyed by primary key so it is resumable and
  idempotent. A purge resumes only from `purging`. **Before freeing the key**, the
  platform counts the rows that still hold it, in the same transaction that drops the
  definition; if any remain, it runs another pass instead of freeing the key. Under
  `Storage: own` the platform calls the module's `CustomFieldPurger.PurgeCustomField(ctx, entityType, key)` and frees the key
  only when it returns success.
- **No resurrection under a reused key.** Creating a field whose key belongs to a deleted
  field whose values are not yet purged (state `deleted` or `purging`) is refused (`ErrFieldKeyPending`, 409) naming
  restore and purge as the two ways forward. A reused key therefore always starts empty:
  values written for one field never appear under another field that happens to share
  its name.
- **Tightening** constraints applies to future writes. Existing values are returned as
  stored, and the next write of that entity's extensions must satisfy the new
  definition. The admin API reports how many stored values violate it (§8).
- Field definitions are cached per tenant with the same TTL and generation-guarded
  invalidation as settings, and changes are revision-guarded (shared `storage.Retry`).

### 5. Personal data, export, erasure and events

**Export.** A module's data-export path reads with `modulekit.IncludeHiddenFields(ctx)`,
which makes the kernel store return hidden values too, and calls
`cf.Describe(ctx, type)` to label every key live or deleted, personal or not. The
person's export therefore contains everything the tenant holds about them, including
values of fields the admin has since deleted. The context option affects only the
module's own rows in its own tenant; it widens no isolation boundary.

**Erasure.** A module that anonymizes an entity rather than deleting its row clears its
custom fields through the adapter: `tx.Update(ctx, &Contact{}, map[string]any{
"extensions": modulekit.ErasePersonalFields}, ...)` removes every `personal_data` key,
live and hidden, in the module's own erasure transaction. Deleting the row removes them
by construction. Under `Storage: own`, `cf.ErasePersonal(ctx, type, stored)` returns the
blob with those keys removed. The `personal_data` flag is required precisely so that this
set is never a guess.

**What this ADR does not provide.** The kernel's GDPR operations today export and erase
Kayan accounts only. The kernel does not yet coordinate export and erasure of
module-owned entities across modules; in the university blueprint that is the `parties`
module's job. This ADR gives each module the field-aware pieces (export view,
personal-field erasure, purge) that whatever coordinates erasure relies on.

**Events and hooks.** The event publisher and hook dispatcher, the chokepoints that
already stamp the publishing module (ADR 0008), filter `modulekit.Extensions` values in
a payload before any subscriber, sink or webhook sees it: hidden values and fields with
`in_events: false` are removed. `Extensions` is a bare JSON string, so which definitions
apply must come from where it sits:

- **The resolution rule.** An `Extensions` value resolves when the struct that directly
  contains it implements `Extensible` and its `EntityType()` is a type the **publishing
  module** declares. The definitions are then the tenant's for (publishing module, that
  type). The publisher's identity is the one the chokepoint already stamps; it is never
  read from the payload.
- **Unresolvable values are stripped**, replaced by an empty object: an `Extensions`
  field in a struct that is not `Extensible`, or one naming a type the publisher does not
  declare (a module relaying another module's entity). Stripping is the safe choice; the
  publish still happens, and a relayed entity's custom fields do not travel. A
  subscriber that needs them asks the owning module through a capability.
- **Hook values that would always strip are refused at their first dispatch.** A value
  type with an `Extensions` field in a non-`Extensible` struct is refused before any
  subscriber runs, rather than discovered as missing data. (The decision said "at
  registration"; `HookPoint` declares no value type, so it is checked at dispatch, cached
  per type. Implementation note 1.)
- **Scope of the guarantee.** It covers `Extensions`-typed values in embedded payloads.
  A WASM guest's payload arrives as raw JSON with no Go types, and the filter cannot see
  extension values in it. `in_events` therefore limits what embedded publishers emit; it
  is not a confidentiality control over data a module has already received. Who may read
  a field is decided by authorization on the capability that returns it.

Which payload types contain `Extensions`, and where, is computed once per type, so a
payload without any costs one cache lookup. Capability responses are not filtered by `in_events`: a
capability call is an explicit, authorized request for the entity.

**Never logged.** Custom field values do not appear in logs, error messages or audit
records. `ErrExtensionValue` names the key and the rule violated, never the value.
Definition changes are audited with before/after definitions, which hold no values
except a `backfill`, and a `personal_data` field's backfill is recorded as present, not
by value.

### 6. Required fields and existing entities

- **Create**: every `required` field must be present.
- **Clearing**: an update that removes a `required` field, or sets it to null, is refused
  when the stored row has it.
- **Existing entities that lack the field** are not blocked: they can still be written
  without it, because otherwise adding a required field would freeze every existing
  entity until a data migration the tenant cannot run. They are **listable**: the admin
  API returns their entity IDs, paginated by primary key (§8).
- **Optional backfill.** A definition made required may carry a `backfill` value. The
  platform then writes it into every existing entity that lacks the field, in batches as
  for purge (§4), and audits the run. Without `backfill`, the missing entities stay
  missing and listable. Under `Storage: own`, backfill is not offered; the module's
  entities stay listable only if the module lists them.

### 7. Filtering and sorting: what is supported, and what is not

**Supported:** filtering on the kernel store, by extension field, through the ordinary
`Condition`:

```go
store.Find(ctx, &contacts, modulekit.Where(modulekit.ExtField("national_id"), "29001011234567"))
```

| Field type | Operators |
|---|---|
| `string`, `enum`, `bool`, `int`, `decimal`, `date` | `=`, `<>`, `IN` |
| `int`, `date` | also `<`, `<=`, `>`, `>=` |
| `duration`, `string_list` | none |

The adapter translates `ExtField` per engine: `extensions::jsonb ->> 'key'` on
PostgreSQL (with a numeric cast for `int`), `json_extract(extensions, '$.key')` on
SQLite. Results are identical on both engines and covered by tests on both. `date`
compares correctly as an ISO string. A key that is not a live field for the tenant is
refused (`ErrUnknownExtension`) rather than silently matching nothing, so a hidden value
cannot be found by filtering either.

**Decimal ranges are excluded.** Exact decimal ordering needs casts whose behaviour
differs between engines, and results that differ by engine are worse than no operator.
A tenant that needs ranges over money or measured quantities defines an `int` field
holding a **scaled integer**: amounts in minor units (piastres, cents), lengths in
millimetres, with the scale stated in the field's description. The documentation for
custom fields gives this pattern explicitly.

**Not supported, stated rather than discovered:**

- **Sorting** by any field. `Store` has no ordering at all (Context, fact 5). Adding
  ordering and pagination to `Store` is its own decision, not this one.
- **Indexes.** An extension predicate scans the module's tenant-scoped rows. An operator
  may add a PostgreSQL expression index for a hot field; the kernel creates none, because
  definitions change at runtime and DDL does not belong on the request path.
- **`LIKE`, containment on `string_list`, full-text search.** These belong in a search
  projection (gap 8), not in a row predicate.
- **Filtering on `Storage: own` modules**: those modules query their own data.

### 8. Admin surface and authorization

| Route | Permission |
|---|---|
| `GET /api/v1/custom-fields`: every extensible type of every installed module, with the tenant's fields | `customfields:read` |
| `GET /api/v1/custom-fields/{module}/{type}`: fields (live, deleted, purging) and the JSON Schema projection; no table scan | `customfields:read` |
| `GET /api/v1/custom-fields/{module}/{type}/stats`: per-field counts of entities missing a required field or violating the definition; up to one scan per field, so requested explicitly rather than on every page load | `customfields:read` |
| `GET /api/v1/custom-fields/{module}/{type}/fields/{key}/missing?after=&limit=`: IDs of entities missing a required field, by primary key | `customfields:read` |
| `PUT /api/v1/custom-fields/{module}/{type}/fields/{key}`: create or update, including `backfill` | `customfields:write:<module ID>` |
| `DELETE /api/v1/custom-fields/{module}/{type}/fields/{key}`: mark deleted, values hidden | `customfields:write:<module ID>` |
| `POST /api/v1/custom-fields/{module}/{type}/fields/{key}/restore`: undo a delete before purge | `customfields:write:<module ID>` |
| `POST /api/v1/custom-fields/{module}/{type}/fields/{key}/purge`: destroy a deleted field's values | `customfields:write:<module ID>` |

The default `admin` role gets `customfields:read` and `customfields:write:*`. A migration
backfills unmodified default admin roles, as 00015 and 00019 did, and role definitions
narrow it per module, as for settings (ADR 0009 §5). Every definition change, restore,
purge and backfill run is audited (§5 for what the record holds). Definitions of a
module disabled for the tenant (ADR 0008) remain manageable.

The counts, the missing-entity listing, purge and backfill are performed by the platform
under the tenant's context, over the module's own table through the kernel store. That
is the kernel reading and writing a module table it already mediates every query to,
scoped to one tenant. No module reads another's data. The missing-entity listing returns
IDs only, never values. Its keyset pagination by primary key is platform-internal and
does not depend on the `Store` ordering decision.

### 9. Tier coverage

| Tier | Extensible entities | Validation | Values |
|---|---|---|---|
| Embedded, `Storage: kernel` | yes | **enforced** by the storage adapter | on the entity; hidden values, erasure, purge and backfill by the platform |
| Embedded, `Storage: own` | yes | explicit `cf.Validate` and `cf.Merge` (claim) | on the entity; purge through the required `CustomFieldPurger` |
| WASM | **no**: a guest has `Storage: none` and no rows (ADR 0007) | the platform capability `sannad.platform.customfields.validator@v1` is offered, so a guest relaying writes to a store it reaches through capabilities can validate | carried through by contracts; a guest's own payloads are raw JSON and are **not** filtered (§5) |
| External app | its own entities are outside Sannad; it reads field definitions through the admin API | not applicable | received in responses and webhooks, after event filtering |

## Consequences

- A tenant adds fields without a schema change by the module, and the values commit
  atomically with the entity because they are part of it.
- An extensible module adds one column and one interface method, and declares the type
  as a public commitment. A `Storage: own` module also implements a purger.
- Data ownership is unchanged: no shared kernel entity table, no cross-store
  transaction.
- Deleting a field never destroys data by accident, and never lets old data reappear
  under a new field. Destroying it is an explicit, audited purge.
- Personal data in custom fields is declared per field, so export, erasure and event
  filtering act on a known set.
- Filtering by extension fields works for scalar equality and integer or date ranges on
  both engines. Decimal ranges, sorting and indexing are explicitly out. Queries on
  extension fields are scans within one tenant's rows of one table.
- The storage adapter gains a write-time validation and merge callback and a read-time
  filter for `Extensible` values, the second kernel-store mechanism after isolation that
  a module cannot opt out of. The event publisher and hook dispatcher gain a payload
  filter.

## Failure modes

| Failure | Behaviour |
|---|---|
| Write with an undefined or deleted key, wrong type, violated constraint, or missing required field (on create) | refused with `ErrExtensionValue` listing every problem (keys and rules, never values); the module's transaction rolls back |
| Update that clears a required field the row has | refused with `ErrExtensionValue` |
| Extensions blob over 16 KiB, hidden values included | refused; purging deleted fields frees space |
| Definition store unreachable during a write | write refused, never validated against nothing |
| Definition store unreachable during event publish | publish refused, never sent unfiltered |
| `Extensions` value in a payload that does not resolve (§5) | stripped to `{}`; the publish proceeds |
| Hook value whose type always strips, or carrying custom fields on a transformer point | dispatch refused before any subscriber runs (`ErrUnfilterableHookValue`; implementation notes 1 and 2) |
| `Update` racing a purge or an erasure on the same row | serialized by the row lock (PostgreSQL) or refused as a conflict (SQLite); the merge never carries a purged or erased value forward. A module that loaded an entity before an erasure and writes its visible personal values back afterwards has made its own lost update, as it would for its own columns; the adapter cannot tell that from a legitimate new entry |
| Purge finds rows still holding the key | another pass; the key is not freed |
| Restore while `purging` | 409 |
| Purge of a `live` field | 409; delete first |
| `personal_data` changed from `true` to `false` | `ErrPersonalDataDowngrade` |
| Tenant adds more fields than `MaxFields` (live plus unpurged) | refused |
| Field type change | refused |
| Definition without `personal_data` | refused |
| Create under the key of a deleted, unpurged field | `ErrFieldKeyPending` (409), naming restore and purge |
| `Extensible` model naming an undeclared type, or a declared type with no model | registration refused |
| `Storage: own` module declaring a type without `CustomFieldPurger` | registration refused |
| Filter on an undefined or deleted key | `ErrUnknownExtension` |
| Ordered comparison on a type that does not support it, `decimal` included | `ErrUnsupportedOperator` |
| Field deleted | values hidden from reads and events, included in export and erasure, restorable until purged |
| Purge or backfill interrupted | batches already committed stay; the run resumes from the last primary key; a purge only from `purging` |
| Required field added without `backfill` | existing entities unaffected; counted and listable in the admin API |

## Alternatives considered

- **(b) Kernel extension store keyed by entity ref.** Rejected (§1): no same-transaction
  commit without a cross-store transaction, a shared entity table, joins for filtering,
  and no support for `own` storage.
- **Modules add real columns per tenant request.** Rejected: that is the fork or the
  god-object, and per-tenant columns cannot differ between tenants of one table.
- **An EAV table (one row per value) owned by each module.** Indexable per key and
  type-safe in SQL. Rejected: every module would own a second table and a join, and the
  transaction and ownership benefits of (a) come from the value being in the row.
- **Validation as an explicit call for every module.** Simpler adapter. Rejected for the
  kernel store: a forgotten call is a silent bypass, the ADR 0005 argument again.
- **Hard deletion on field removal.** Simplest, and nothing is hidden. Rejected: one
  mis-click destroys every value of the field for the whole tenant, irrecoverably.
- **Re-creating a deleted key restores its values** (the earlier draft). Rejected: a new
  field that happens to share an old name would silently inherit old, possibly personal,
  data the admin believed gone.
- **`personal_data` defaulting to false.** Rejected: the unsafe choice, and the one that
  would make erasure miss data silently.
- **Required applies to every later write of an existing entity.** Rejected: an entity
  lacking a newly required field could not be edited at all until someone supplied it.
- **Sorting by extension fields via a kernel-specific Find variant.** Rejected here:
  `Store` has no ordering for any field, and adding it for extensions alone would make
  extension fields more capable than the module's own columns.

## Decisions to revisit

1. **No ordered comparisons on `decimal`.** Exact decimal ordering could be added on
   PostgreSQL only, which would make results engine-dependent. Scaled integers cover the
   need today.
2. **Sorting and pagination stay out of this ADR.** `Store` needs an ordering decision of
   its own, which gap 7's list views will press for. It is the next ADR.
3. **Backfill for `Storage: own` modules** is not offered. If such modules become common,
   a `CustomFieldBackfiller` interface mirrors the purger.

## Implementation notes (gap 3, 2026-11-27)

Where the code had to be more specific than the decision above, or found the decision's
wording did not match the code it rests on. None changes a decision; items 1 and 2 are
for review.

1. **Hook value types are checked at dispatch, not at registration.** §5 says a hook
   point's value type is known statically. It is not: `modulekit.HookPoint` declares no
   value type. The check (an `Extensions` field in a struct that is not `Extensible`)
   runs on every dispatch, cached per type, and refuses the dispatch with
   `customfields.ErrUnfilterableHookValue` before any subscriber runs. The failure is
   still loud and still before any data goes missing, but at the first dispatch rather
   than at startup.
2. **Transformer points refuse values that carry custom fields.** Filtering a
   transformer's input means its subscribers hand back a filtered value, which the flow
   then stores: an `in_events: false` field would be silently cleared. Rather than
   re-merge filtered keys into a subscriber's output, a transformer dispatch whose value
   type can hold `Extensions` is refused (`ErrUnfilterableHookValue`). Pass the entity's
   ID through a transformer instead. Observer and validator points are filtered.
3. **Definitions are read on the statement's own connection.** The adapter passes its
   handle (`storage.StoreFrom`) to the service, so a write inside a module's transaction
   reads definitions in that transaction. On SQLite, reading them on another pooled
   connection waits on the module's own transaction and deadlocks until the busy
   timeout; the race tests found it.
4. **`ExtField` is a prefixed `Condition.Field`.** `Condition` is unchanged:
   `ExtField(key)` returns `"$ext." + key`, which no column name can collide with.
5. **System-context access** to an extensible table resolves each row's definitions by
   the row's own tenant.
6. **Purge's final check** scans for holders inside the transaction that drops the
   definition, through the transactional handle. A purge also runs a further pass if one
   is found, up to three.
7. **Concurrency tests.** `TestCustomFieldMergeCannotUndoErasure` and
   `TestCustomFieldMergeCannotResurrectPurgedValues` are both negative controls for the
   row lock on PostgreSQL: with `FOR UPDATE` removed, both fail in round 0 (run
   2026-11-27 on PostgreSQL 18). With the quarantine (note 8), a purge pass leaves the
   field `purging`, so a merge that read the row before the pass writes the hidden value
   back unless the lock serializes it. On SQLite the guarantee is the engine's; the tests
   accept the stale write failing as a conflict.
8. **A purged key is quarantined before it is freed.** Another process may hold
   definitions cached while the field was live, for up to the TTL (ADR 0009's
   cross-process staleness bound), and accept a write of the key. So a purge frees the key
   only once twice the TTL has passed since the field entered `purging` (twice, to absorb
   clock skew). Until then it removes values, leaves the field `purging`, and reports
   `freed: false` with `free_after`; a later purge runs a further pass and frees it. Key
   reuse stays refused (`ErrFieldKeyPending`) throughout. `MaxFields` keeps counting the
   field. Residual case: a module transaction that wrote the key with stale definitions and
   is still uncommitted after the quarantine is invisible to the holder check; a
   transaction would have to stay open for more than twice the TTL.
   `TestStaleProcessCannotResurrectAPurgedValue` is the two-process test, on the injectable
   clock; with the quarantine at zero it fails. The quarantine is computed from the purging
   process's TTL, so it assumes every process runs with the same definitions TTL
   (`SettingsTTL`), or that the purging one has the longest configured.
9. **Erasure reads definitions uncached**, through the statement's handle, so a field
   made personal in another process within the TTL is still erased
   (`TestErasureIgnoresAStaleCache`, which fails with the cached read). Erasure also removes
   keys no definition owns: an unowned value's nature is unknown, and keeping it is the
   unsafe guess.
10. **Protection is keyed by table, as tenant isolation is.** Registering an `Extensible`
    model records its table. Another struct type over that table has hidden values filtered
    from reads if it maps the column as `Extensions`, and is refused
    (`ErrInvalidExtensible`) if it maps it as anything else, creates rows, or updates the
    column (`TestSecondStructOverTheTableIsHeldToTheRules`). A read into a map (no struct
    type) is not covered; module code reads through its models. An `Update` key names the
    column if it is the column name (any case) or a Go field name GORM resolves to it
    (`Schema.LookUpField`): `Updates(map)` accepts both, so both are governed, for the
    registered model and for any other struct (`TestUpdateByGoFieldNameIsGoverned`).
11. **The PostgreSQL `int` filter casts only JSON numbers.** PostgreSQL does not promise
    to apply the tenant predicate before the cast, and another tenant may hold a string
    under the same key. The cast is `CASE WHEN jsonb_typeof(…) = 'number' THEN …::numeric
    END`.
12. **Backfill skips an entity it would push over 16 KiB**, which then stays missing and
    listable, rather than leaving a row every later module write is refused on.
