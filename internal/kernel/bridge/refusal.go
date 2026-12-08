package bridge

import (
	"errors"
	"net/http"

	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/pkg/modulekit"
	"google.golang.org/grpc/codes"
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

// refusals is checked in order; the first match wins. ErrModuleDisabled comes
// before ErrForbidden only for readability: neither wraps the other.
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
	{[]error{modulekit.ErrPrecondition}, http.StatusConflict, codes.FailedPrecondition,
		"precondition_failed", "the record's current state does not allow this; change it first, which may need a person"},
	{[]error{modulekit.ErrVersionConflict}, http.StatusConflict, codes.Aborted,
		"version_conflict", "the record changed since it was read; read it again and retry"},
	{[]error{modulekit.ErrDuplicate}, http.StatusConflict, codes.AlreadyExists,
		"duplicate", "a record with this key already exists"},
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
