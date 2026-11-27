# Decisions log

Every decision made at a review checkpoint, newest last. The reviewer appends; the
human may overrule any entry by writing below it. Earlier decisions (before this log)
are recorded in the ADRs and the roadmap.

## Decisions made before the automated loop

- **Module policy** is required; `ModulePolicyAllEnabled()` is the explicit one-line
  opt-out. No environment-dependent defaulting.
- **Calls and hook dispatch** with neither a tenant nor a system context are refused.
  System-context calls are audited, and fail if the audit write fails.
- **RBAC:** a role can grant only what it holds; the last owner of a tenant is protected,
  except that a sole account may always erase itself.
- **Settings:** each setting declares `OnInvalid`; type never changes; writes need
  `settings:write:<module>`; no secrets in settings. Org-unit scope and secrets are
  deferred to their own ADRs. A secrets ADR is required before any payment or
  external-integration module.
- **Custom fields (ADR 0010):** JSON column on the owning row; deleted fields' values are
  hidden, covered by erasure and export, purgeable, and can never be resurrected under a
  reused key; required applies on create and on clearing; localized labels; per-module
  `customfields:write:<module>`; personal-data flag; event opt-out.
- **Storage:** retries go through `storage.Retry`, bounded by time. Every
  storage-touching test runs on SQLite and PostgreSQL.
- **Sequencing:** after gap 3, the next item is the Store ordering/pagination ADR. After
  that, kernel gaps pause and the university vertical slice (Phase 1 of the blueprint)
  starts. Starting Phase 1 is a human decision: escalate.
