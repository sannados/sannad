package bridge

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/pkg/modulekit"
	"google.golang.org/grpc/codes"
)

// Every SDK sentinel a handler may return reaches the caller as the same
// status, gRPC code and stable code on both transports, also when wrapped.
func TestRefusalTable(t *testing.T) {
	cases := []struct {
		err    error
		status int
		grpc   codes.Code
		code   string
	}{
		{modulekit.ErrNotFound, http.StatusNotFound, codes.NotFound, "not_found"},
		{modulekit.ErrModuleDisabled, http.StatusForbidden, codes.PermissionDenied, ModuleDisabledCode},
		{modulekit.ErrForbidden, http.StatusForbidden, codes.PermissionDenied, "forbidden"},
		{modulekit.ErrInvalidRequest, http.StatusBadRequest, codes.InvalidArgument, "invalid_request"},
		{modulekit.ErrTypeMismatch, http.StatusBadRequest, codes.InvalidArgument, "invalid_request"},
		{modulekit.ErrInvalidPage, http.StatusBadRequest, codes.InvalidArgument, "invalid_request"},
		{modulekit.ErrInvalidCursor, http.StatusBadRequest, codes.InvalidArgument, "invalid_request"},
		{modulekit.ErrExtensionValue, http.StatusBadRequest, codes.InvalidArgument, "invalid_request"},
		{modulekit.ErrUnknownExtension, http.StatusBadRequest, codes.InvalidArgument, "invalid_request"},
		{modulekit.ErrPrecondition, http.StatusConflict, codes.FailedPrecondition, "precondition_failed"},
		{modulekit.ErrVersionConflict, http.StatusConflict, codes.Aborted, "version_conflict"},
		{modulekit.ErrCursorStale, http.StatusBadRequest, codes.InvalidArgument, "cursor_stale"},
		{modulekit.ErrHookRejected, http.StatusUnprocessableEntity, codes.FailedPrecondition, "rejected"},
		{modulekit.ErrDuplicate, http.StatusConflict, codes.AlreadyExists, "duplicate"},
		{modulekit.ErrBusy, http.StatusServiceUnavailable, codes.Unavailable, "busy"},
		{tenancy.ErrNoTenantContext, http.StatusUnauthorized, codes.Unauthenticated, "unauthorized"},
		{modulekit.ErrNoCallContext, http.StatusUnauthorized, codes.Unauthenticated, "unauthorized"},
		{errors.New("disk on fire"), http.StatusInternalServerError, codes.Internal, "internal"},
	}
	for _, c := range cases {
		wrapped := fmt.Errorf("capability x@v1: %w: tenant t2 row 9", c.err)
		r := refusalFor(wrapped)
		if r.status != c.status || r.grpc != c.grpc || r.code != c.code {
			t.Errorf("%v: got (%d, %s, %q), want (%d, %s, %q)", c.err, r.status, r.grpc, r.code, c.status, c.grpc, c.code)
		}
		if StatusFor(wrapped) != c.status || grpcCodeFor(wrapped) != c.grpc {
			t.Errorf("%v: StatusFor/grpcCodeFor disagree with the table", c.err)
		}
		if r.message == "" {
			t.Errorf("%v: no public message", c.err)
		}
	}
}

// The public message is fixed per code: wrapped detail never reaches it.
func TestRefusalMessageHidesDetail(t *testing.T) {
	r := refusalFor(fmt.Errorf("%w: unit u-secret of tenant other", modulekit.ErrPrecondition))
	if r.message != "the record's current state does not allow this; change it first, which may need a person" {
		t.Errorf("message = %q", r.message)
	}
}

// An error wrapping two sentinels is answered by the first in table order.
// Handlers should wrap exactly one; this pins what happens when they do not.
func TestRefusalPrecedence(t *testing.T) {
	both := fmt.Errorf("%w: %w", modulekit.ErrPrecondition, modulekit.ErrNotFound)
	if got := refusalFor(both).code; got != "not_found" {
		t.Errorf("precondition+not_found answered %q, want not_found (table order)", got)
	}
	both = fmt.Errorf("%w: %w", modulekit.ErrVersionConflict, modulekit.ErrInvalidRequest)
	if got := refusalFor(both).code; got != "invalid_request" {
		t.Errorf("version_conflict+invalid_request answered %q, want invalid_request", got)
	}
}

// A validator veto ranks after the three refusals: a handler that wraps both
// is answered with the refusal, which tells the caller more.
func TestRejectedRanksAfterRefusals(t *testing.T) {
	for want, other := range map[string]error{
		"invalid_request":     modulekit.ErrInvalidRequest,
		"precondition_failed": modulekit.ErrPrecondition,
	} {
		err := fmt.Errorf("%w: %w", modulekit.ErrHookRejected, other)
		if got := refusalFor(err).code; got != want {
			t.Errorf("rejected+%s answered %q, want %q", want, got, want)
		}
	}
}
