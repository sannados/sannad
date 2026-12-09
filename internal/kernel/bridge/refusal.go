package bridge

import (
	"errors"
	"net/http"

	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/pkg/modulekit"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// refusal is how one SDK sentinel crosses a transport: the HTTP status, the
// gRPC code, the stable machine-readable code and the fixed public message.
//
// One table serves both transports, so HTTP and gRPC cannot disagree about what
// a sentinel means. The message is fixed per code because the wrapped error can
// carry internal state (a query, another tenant's identifier); it says what to
// do next, which is what a caller, person or agent, can act on (ADR 0013 §6).
type refusal struct {
	sentinels []error
	status    int
	grpc      codes.Code
	code      string
	message   string
}

// refusals is checked in order and the first match wins. An error should wrap
// exactly one sentinel; one that wraps several (fmt.Errorf("%w: %w", a, b)) is
// answered by whichever comes first here, while errors.Is in a caller or a
// conformance kit sees all of them. TestRefusalPrecedence pins the order.
var refusals = []refusal{
	{[]error{modulekit.ErrNotFound}, http.StatusNotFound, codes.NotFound,
		"not_found", "not found"},
	{[]error{modulekit.ErrModuleDisabled}, http.StatusForbidden, codes.PermissionDenied,
		ModuleDisabledCode, ModuleDisabledMessage},
	{[]error{modulekit.ErrForbidden}, http.StatusForbidden, codes.PermissionDenied,
		"forbidden", "forbidden"},
	// A body the contract does not accept, or one that breaks its rules, is a
	// malformed request, not a server fault: a 500 would send integrators
	// hunting a bug on the wrong side.
	{[]error{
		modulekit.ErrInvalidRequest, modulekit.ErrTypeMismatch,
		modulekit.ErrInvalidPage, modulekit.ErrInvalidCursor,
		modulekit.ErrExtensionValue, modulekit.ErrUnknownExtension,
	}, http.StatusBadRequest, codes.InvalidArgument,
		"invalid_request", "invalid request for this capability; change the request"},
	// A stale cursor is a request problem with a fixed remedy, so it gets its own
	// code rather than the generic invalid_request.
	{[]error{modulekit.ErrCursorStale}, http.StatusBadRequest, codes.InvalidArgument,
		"cursor_stale", "the cursor no longer resolves; restart from the first page"},
	{[]error{modulekit.ErrPrecondition}, http.StatusConflict, codes.FailedPrecondition,
		"precondition_failed", "the record's current state does not allow this; change it first, which may need a person"},
	{[]error{modulekit.ErrVersionConflict}, http.StatusConflict, codes.Aborted,
		"version_conflict", "the record changed since it was read; read it again and retry"},
	// A validator hook vetoed the call (ADR 0003). The request was well formed;
	// a tenant or module rule said no.
	{[]error{modulekit.ErrHookRejected}, http.StatusUnprocessableEntity, codes.FailedPrecondition,
		"rejected", "a validation rule rejected this; change the request, or ask a person about the rule"},
	{[]error{modulekit.ErrDuplicate}, http.StatusConflict, codes.AlreadyExists,
		"duplicate", "a record with this key already exists"},
	{[]error{modulekit.ErrBusy}, http.StatusServiceUnavailable, codes.Unavailable,
		"busy", "other writes to the same records are in progress; retry the same call shortly"},
	{[]error{tenancy.ErrNoTenantContext, modulekit.ErrNoCallContext}, http.StatusUnauthorized, codes.Unauthenticated,
		"unauthorized", "unauthorized"},
}

var internalRefusal = refusal{status: http.StatusInternalServerError, grpc: codes.Internal,
	code: "internal", message: "internal error"}

// refusalFor classifies a capability error. Anything unrecognised is internal.
func refusalFor(err error) refusal {
	for _, r := range refusals {
		for _, s := range r.sentinels {
			if errors.Is(err, s) {
				return r
			}
		}
	}
	return internalRefusal
}

// Refusals the bridge itself makes before or after a capability runs. They use
// the same codes, so a caller sees one error format whatever refused it.

// badRequest is a malformed name@version or an unreadable or oversize body.
// The message is the bridge's own text, never capability detail.
func badRequest(status int, message string) refusal {
	return refusal{status: status, grpc: codes.InvalidArgument, code: "invalid_request", message: message}
}

// unknownCapability is the same answer for a capability that does not exist
// and one that is not exposed, so the bridge cannot be used to enumerate what a
// deployment runs internally.
var unknownCapability = refusal{status: http.StatusNotFound, grpc: codes.NotFound,
	code: "not_found", message: "unknown capability"}

// writeHTTP writes a refusal as the HTTP error body {"error", "code"}.
func (r refusal) writeHTTP(w http.ResponseWriter) {
	writeErrorCode(w, r.status, r.message, r.code)
}

// grpcError renders a refusal as a gRPC status: the code, then the message.
func (r refusal) grpcError() error {
	return status.Error(r.grpc, r.code+": "+r.message)
}
