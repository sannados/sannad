package modulekit

import "errors"

// ErrForbidden is returned by a capability handler when the caller does not
// have permission to access the requested resource (e.g. tenant mismatch).
// Gateway handlers should map this to HTTP 403.
var ErrForbidden = errors.New("modulekit: forbidden")

// ErrNotFound is returned by a capability handler when the requested resource
// does not exist. Gateway handlers should map this to HTTP 404.
var ErrNotFound = errors.New("modulekit: not found")

// ErrUnconditional is returned when a Delete or Update is issued with no
// conditions. Rewriting or emptying a whole table is far more often a forgotten
// predicate than an intended operation, so the unconditional form is refused.
// Deliberate bulk work belongs in a migration.
var ErrUnconditional = errors.New("modulekit: write without conditions")

// ErrUnsupportedOperator is returned when a Condition names an operator the
// adapter does not implement.
var ErrUnsupportedOperator = errors.New("modulekit: unsupported operator")

// ErrInvalidHookPoint is returned when a hook point declaration is malformed —
// missing a name or version, an unknown kind, no failure policy, or a
// non-positive timeout. Refused at registration rather than discovered when a
// subscriber misbehaves.
var ErrInvalidHookPoint = errors.New("modulekit: invalid hook point")

// ErrHookNotOffered is returned when a module subscribes to a hook point no
// module offers. Subscribing into silence is almost always a typo or a missing
// dependency, and failing loudly at wiring time is cheaper than a hook that
// never fires.
var ErrHookNotOffered = errors.New("modulekit: hook point not offered")

// ErrHookAlreadyOffered is returned when two modules offer the same hook ref.
// A hook point has exactly one owner; two owners means two different contracts
// behind one name.
var ErrHookAlreadyOffered = errors.New("modulekit: hook point already offered")

// ErrHookRejected is returned by a validator dispatch when at least one
// subscriber vetoed. The error carries every rejection, not only the first.
var ErrHookRejected = errors.New("modulekit: operation rejected by hook subscriber")

// ErrHookSubscriberFailed is returned when a subscriber on a fail_closed hook
// point returns an error, times out, or panics.
var ErrHookSubscriberFailed = errors.New("modulekit: hook subscriber failed")

// ErrTypeMismatch is returned when a typed handler or subscriber receives a
// value of the wrong type. This is a wiring error — two modules disagreeing
// about a contract — and is reported rather than silently skipped.
var ErrTypeMismatch = errors.New("modulekit: type mismatch")

// ErrDuplicate is returned when a write violates a primary-key or unique
// constraint. Adapters translate their engine's constraint violation into this,
// the same way they translate a missing row into ErrNotFound, so a module can
// recognise the condition without naming a driver's error type.
var ErrDuplicate = errors.New("modulekit: duplicate key")

// ErrModuleDisabled is returned when a capability call or hook dispatch reaches
// a module that the tenant in context has not enabled. It is distinct from
// ErrForbidden: the caller may act in its tenant, the module is simply switched
// off there. Gateways map it to HTTP 403 with code "module_disabled" and to
// gRPC PermissionDenied. See ADR 0008.
var ErrModuleDisabled = errors.New("modulekit: module not enabled for this tenant")

// ErrNoCallContext is returned when a capability call or hook dispatch carries
// neither a tenant nor a system context, on a kernel where module policy is
// wired. Per-tenant policy cannot be evaluated without a tenant, and treating
// "no tenant" as "every module enabled" would make forgetting the tenant the
// way to escape policy. The wrapped message names the capability or hook.
// Deliberate cross-tenant work uses WithSystemContext. See ADR 0008.
var ErrNoCallContext = errors.New("modulekit: call has neither a tenant nor a system context")

// ErrInvalidSetting is returned at registration for a malformed settings
// declaration: a missing default or OnInvalid, a default of the wrong type or
// violating its own constraints, a duplicate key, a credential-like key, or an
// incompatible change to a previously registered schema. See ADR 0009.
var ErrInvalidSetting = errors.New("modulekit: invalid setting declaration")

// ErrUnknownSetting is returned when a module reads or a tenant writes a key
// the module did not declare.
var ErrUnknownSetting = errors.New("modulekit: unknown setting")

// ErrSettingValue is returned when a written value does not satisfy its
// setting's type or constraints.
var ErrSettingValue = errors.New("modulekit: setting value does not satisfy its declaration")

// ErrSettingInvalid is returned by a read when the stored value no longer
// satisfies the current definition and the definition declared
// OnInvalid(SettingFail).
var ErrSettingInvalid = errors.New("modulekit: stored setting value is invalid under the current definition")

// The three refusals below are how a capability says "no" to a well-formed call.
// Each tells the caller, person or agent, a different way forward (ADR 0013 §6),
// so a contract names which one it returns and a conformance kit checks it with
// errors.Is. Wrap them with the detail: fmt.Errorf("%w: kind %q is not in
// identifier_kinds", modulekit.ErrInvalidRequest, kind). The transports return
// only the code and a fixed message; the wrapped detail is logged, never sent.
//
// Wrap exactly one sentinel. An error wrapping several passes errors.Is for
// each, but the bridge answers with the first in its table order (not_found,
// module_disabled, forbidden, invalid_request, cursor_stale,
// precondition_failed, version_conflict, rejected, duplicate, busy, unauthorized),
// so a caller across a transport would see a different refusal.

// ErrInvalidRequest is returned when the request itself breaks the contract's
// rules: a kind the tenant has not configured, more IDs than a call accepts, a
// date range that is too long. The way forward is to change the request.
// Gateways map it to HTTP 400 and gRPC InvalidArgument, code "invalid_request".
var ErrInvalidRequest = errors.New("modulekit: invalid request")

// ErrPrecondition is returned when the request is valid but the current state
// of a record forbids it: the parent unit is closed, the party was merged, the
// position already has its holders. Retrying the same call fails the same way;
// the state must change first, which may need a person. Gateways map it to
// HTTP 409 and gRPC FailedPrecondition, code "precondition_failed".
var ErrPrecondition = errors.New("modulekit: precondition failed")

// ErrVersionConflict is returned when a write names an expected version and the
// record has moved on since. The way forward is to read the record again,
// reapply the change and retry. Gateways map it to HTTP 409 and gRPC Aborted,
// code "version_conflict".
var ErrVersionConflict = errors.New("modulekit: version conflict")

// ErrBusy is returned when a write lost to other writers for longer than the
// store retries: a burst of contention on the same rows. Nothing was
// written. The way forward is to retry the same call shortly. Gateways map it
// to HTTP 503 and gRPC Unavailable, code "busy".
var ErrBusy = errors.New("modulekit: busy with concurrent writes")
