# Checkpoint: `App.SetSettings` and the empty-list setting default

Branch `feat/public-settings-write`, commit `6577e6e`, base `main` `893aa69`.

Autonomy note: on 2026-12-08 the human said "push and go as u think, don't wait for my
answer ... dont bother me unless it is very critical decision". The worker now merges
and pushes after APPROVE and decides non-critical escalations itself, recording them.

## Why

The commons conformance kits (ADR 0012 §6) must configure the tenant they test in: every
commons kind list (`identifier_kinds`, `unit_kinds`, `period_kinds`, ...) defaults to
empty, so a kit cannot create anything without setting kinds. The public `App` had no
way to write settings except the authenticated HTTP API. Distributions need the same
thing for a new tenant's starting kinds.

## What changed

- `sannad.go`: `App.SetSettings(ctx, tenantID, moduleID, values map[string]any)`. Each
  value is JSON-encoded; the map goes to `settings.Service.Write` as one validated,
  audited write under actor `system:provisioning`, tenant from the argument (the
  `SetModuleEnabled` pattern).
- `pkg/modulekit/settings.go`: `StringListSetting` stores a non-nil copy of its default.
  A nil or empty default used to encode as JSON `null`, which the schema refuses, so the
  declaration failed at registration ("default: want a list of strings"). Every commons
  contract declares its kind lists with a nil default, so none could register.
- Tests: `sannad_settings_test.go` (write, read back per tenant, no cross-tenant leak,
  ErrSettingValue, ErrUnknownSetting); `pkg/modulekit/settings_list_test.go` (nil and
  empty encode as `[]`; default is copied).
- Docs: ADR 0009 §5 paragraph, CHANGELOG Added and Fixed.

## Verification

- `go build ./...`, `go vet . ./pkg/modulekit`.
- `go test -count=1 -run TestPublicAppSetSettings .`, `./pkg/modulekit/`,
  `./internal/kernel/settingschema/`, `./internal/platform/settings/` green.
- Negative control: restoring `append([]string(nil), def...)` fails
  `TestStringListDefaultIsNeverNull` for both cases; restored.

## Found, fixed elsewhere

The commons contracts also omit `OnInvalid` on every setting, which registration
requires. That is fixed in commons (next checkpoint), with a `contracttest` check.
