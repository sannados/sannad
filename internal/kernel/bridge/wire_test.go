package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kernelV1 "github.com/sannados/sannad/contracts/gen/go/sannad/kernel/v1"
	"github.com/sannados/sannad/pkg/modulekit"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type oneExposed struct{ ref modulekit.CapabilityRef }

func (o oneExposed) IsExposed(ref modulekit.CapabilityRef) bool { return ref == o.ref }
func (o oneExposed) ListExposed() []modulekit.CapabilityRef     { return []modulekit.CapabilityRef{o.ref} }
func (o oneExposed) ListExposedFor(context.Context) ([]modulekit.CapabilityRef, error) {
	return o.ListExposed(), nil
}

var wireRef = modulekit.CapabilityRef{Name: "commons.org.unit.update", Version: "v1"}

// failWith is a capability that refuses with err, wrapped with detail that must
// not reach the caller.
func failWith(err error) func(context.Context) (any, error) {
	return func(context.Context) (any, error) {
		return nil, fmt.Errorf("%w: unit u-secret is at version 7", err)
	}
}

func httpCall(t *testing.T, path, body string, fn func(context.Context) (any, error)) (int, map[string]string) {
	t.Helper()
	h := Dispatch(oneExposed{wireRef}, func(r *http.Request, _ modulekit.CapabilityRef, _ modulekit.RawPayload) (any, error) {
		return fn(r.Context())
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	var out map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q is not JSON: %v", rec.Body.String(), err)
	}
	return rec.Code, out
}

func grpcCall(t *testing.T, capability string, payload []byte, fn func(context.Context) (any, error)) (codes.Code, string) {
	t.Helper()
	svc := NewGRPCService(oneExposed{wireRef}, func(ctx context.Context, _ modulekit.CapabilityRef, _ modulekit.RawPayload) (any, error) {
		return fn(ctx)
	}, json.Marshal)
	_, err := svc.Call(context.Background(), &kernelV1.CallRequest{Capability: capability, Payload: payload})
	st, _ := status.FromError(err)
	return st.Code(), st.Message()
}

func ok(context.Context) (any, error) { return map[string]string{}, nil }

// Every refusal reaches both wires with its code, and never with the detail.
func TestRefusalsOnTheWire(t *testing.T) {
	big := strings.Repeat("x", MaxRequestBytes+1)
	cases := []struct {
		name       string
		capability string
		body       string
		fn         func(context.Context) (any, error)
		status     int
		grpc       codes.Code
		code       string
	}{
		{"version conflict", wireRef.Key(), "{}", failWith(modulekit.ErrVersionConflict), http.StatusConflict, codes.Aborted, "version_conflict"},
		{"precondition", wireRef.Key(), "{}", failWith(modulekit.ErrPrecondition), http.StatusConflict, codes.FailedPrecondition, "precondition_failed"},
		{"hook rejected", wireRef.Key(), "{}", failWith(modulekit.ErrHookRejected), http.StatusUnprocessableEntity, codes.FailedPrecondition, "rejected"},
		{"unknown capability", "commons.org.unit.nope@v1", "{}", ok, http.StatusNotFound, codes.NotFound, "not_found"},
		{"bad ref", "no-version", "{}", ok, http.StatusBadRequest, codes.InvalidArgument, "invalid_request"},
		{"oversize body", wireRef.Key(), big, ok, http.StatusRequestEntityTooLarge, codes.InvalidArgument, "invalid_request"},
		{"unencodable result", wireRef.Key(), "{}", func(context.Context) (any, error) { return func() {}, nil },
			http.StatusInternalServerError, codes.Internal, "internal"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st, body := httpCall(t, "/"+c.capability, c.body, c.fn)
			if st != c.status || body["code"] != c.code || body["error"] == "" {
				t.Errorf("HTTP: got %d %v, want %d code %q", st, body, c.status, c.code)
			}
			code, msg := grpcCall(t, c.capability, []byte(c.body), c.fn)
			if code != c.grpc || !strings.HasPrefix(msg, c.code+": ") {
				t.Errorf("gRPC: got %s %q, want %s prefix %q", code, msg, c.grpc, c.code+": ")
			}
			if strings.Contains(body["error"], "u-secret") || strings.Contains(msg, "u-secret") {
				t.Errorf("detail leaked: HTTP %q, gRPC %q", body["error"], msg)
			}
		})
	}
}
