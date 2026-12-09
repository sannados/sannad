# Review: `App.SetSettings` and the empty-list setting default

Date: 2026-12-09. Branch `feat/public-settings-write`, range `893aa69..d66b871`
(code commit `6577e6e`, report commit `d66b871`). Checkpoint report:
`docs/reviews/pending/public-settings-write.md`.

**Verdict: APPROVE.**

## What I verified

- `go build ./...` and `go vet . ./pkg/modulekit` are clean.
- `go test -count=1 -run TestPublicAppSetSettings .` passes, and so do
  `./pkg/modulekit/`, `./internal/kernel/settingschema/` and `./internal/platform/settings/`.
  I did not run the full suite (bounded run, as instructed). PostgreSQL was not run: no DSN
  is set, and this change adds no storage code. The write path is the existing
  `settings.Service`, which is already covered on both engines.

## Probes

**Where the tenant comes from.** `SetSettings` calls
`a.inner.Settings().Write(tenant.WithTenantID(ctx, tenantID), "system:provisioning", ...)`.
The tenant comes from the argument, which overrides any tenant already on the context.
`Service.change` → `requireTenant` refuses two cases with `ErrNeedsTenant`: an empty tenant,
and a system context. So `SetSettings` cannot be turned into a cross-tenant or system-wide
write. This matches `SetModuleEnabled` line for line.

**The same path as the HTTP write.** `settings_http.go:125` calls the same
`Service.Write`. Both go through the same steps:
- declaration validation (`ErrUnknownSetting` / `ErrSettingValue`);
- the `settings.before_change` validator hook;
- shared retry;
- the audit event `settings.changed` (with the actor, the keys, and the before/after
  values);
- cache invalidation;
- the `settings.changed` notification and event.

The only differences are deliberate. There is no `settings:write:<module>` permission
check: this is in-process entrypoint code, as with `SetModuleEnabled`. And the actor is
fixed at `system:provisioning`. Secrets cannot enter the audit before/after values,
because registration already refuses credential-like keys.

**Exposure on the public `App`.** This is acceptable and consistent with ADR 0009 and the
`SetModuleEnabled` precedent:
- Modules receive a `Registrar`, never `*App`. Only the entrypoint holds the App.
- The ADR 0009 §5 paragraph and the doc comment both say that `tenantID` must never come
  from request input.
- Nothing changes in the tenancy or security model.
- `settings.Service` gains no new capability.

**The `StringListSetting` fix.**
- *Other constructors with the same hole.* None of the other constructors takes a slice
  default. `EnumSetting` copies `values` with `append([]string(nil), ...)`, but that is a
  constraint, not a default. An empty enum is a separate declaration error, which
  `validateConstraints` reports.
- *A hand-built `SettingDef`.* A `SettingDef{Type: SettingStringList, Default: []string(nil)}`
  built by hand is still refused at registration with a clear message. That is acceptable.
- *Settings evolution.* No version bump is forced. Before the fix, a nil or empty default
  failed `ValidateDefinitions` ("default: want a list of strings"), so no
  `module_setting_schemas` row can hold a `null` list default. Non-empty defaults encode
  exactly as before. `MarshalDefinitions` stores the encoded default, so a comparison sees
  no change for any module that could register before.

## Negative controls (both run, both restored with `git checkout`)

1. I put the old `append([]string(nil), def...)` back in `StringListSetting`. As a result:
   - `TestStringListDefaultIsNeverNull` fails in both cases ("encodes as null, want []");
   - `TestPublicAppSetSettings` fails at `RegisterModule` ("default: want a list of
     strings").
2. I hardcoded the write tenant to `"shop"` instead of the argument. As a result,
   `TestPublicAppSetSettings` fails on both assertions. The `uni` tenant reads `[]`, and
   `shop` reads the written kinds ("settings leaked across tenants").

`git status` was clean afterwards, apart from this review and `decisions.md`.

## Non-blocking notes, carried forward

- **N1 (DX).** `SetSettings` JSON-encodes values without the declaration. A
  `time.Duration` value therefore encodes as integer nanoseconds and is refused with
  `ErrSettingValue` ("want a duration string such as \"90m\""). A nil `[]string` encodes
  as `null` and is also refused. The error tells the caller the fix. Two possible fixes:
  - one sentence in the doc comment ("pass durations as strings such as \"90m\"");
  - encoding through the declaration (`settingschema.Encode`) inside `Service.Write`'s
    caller.

  Do either the next time this file is touched.
- **N2 (testing).** Neither `SetSettings` nor `SetModuleEnabled` has a public-level test
  asserting the audit actor `system:provisioning`. The audit itself is tested in
  `internal/platform/settings`. Add an audit assertion when gap 9 or the next
  provisioning change touches this surface.
- **N3.** Like `SetModuleEnabled`, `SetSettings` does not check that `tenantID` names a
  registered tenant, so a typo writes rows for a tenant that does not exist. This is
  consistent with the existing precedent, so I am not asking for a change here.

## Decisions on open questions

The report raises none. The "Found, fixed elsewhere" item (`OnInvalid` missing in the
commons contracts) belongs to the commons checkpoint, not this branch.

## Process

The change is on a feature branch, in one buildable code commit and a report commit.
The report records the human's 2026-12-08 autonomy instruction ("push and go as u think
..."). Under it, merging and pushing after APPROVE is the worker's to do. Nothing in this
review needs an escalation.
