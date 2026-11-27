// Package modulekittest holds test helpers for module authors.
//
// The kernel refuses a capability call or hook dispatch that carries neither a
// tenant nor a system context (ADR 0008). Production paths get the tenant from
// the signed session token; tests have to say which tenant they act for. These
// helpers make that one call instead of two imports.
//
// Never use this package outside tests. A tenant built from a string is exactly
// what an authenticated request path must not do (ADR 0005).
package modulekittest

import (
	"context"
	"testing"

	"github.com/getkayan/kayan/core/tenant"

	"github.com/sannados/sannad/pkg/modulekit"
)

// TenantContext returns a context acting for tenantID, with a caller attached so
// handlers reading modulekit.CallerFrom see the same tenant the storage layer
// does.
func TenantContext(tb testing.TB, tenantID string) context.Context {
	tb.Helper()
	return TenantContextFrom(context.Background(), tb, tenantID)
}

// TenantContextFrom is TenantContext on an existing parent context.
func TenantContextFrom(parent context.Context, tb testing.TB, tenantID string) context.Context {
	tb.Helper()
	if tenantID == "" {
		tb.Fatalf("modulekittest: TenantContext needs a non-empty tenant ID")
	}
	ctx := modulekit.WithCaller(parent, modulekit.CallerInfo{Subject: "test-subject", TenantID: tenantID})
	return tenant.WithTenantID(ctx, tenantID)
}

// SystemContext returns a deliberate cross-tenant context. On a kernel with
// policy wired, every capability call made under it is audited.
func SystemContext(tb testing.TB) context.Context {
	tb.Helper()
	return modulekit.WithSystemContext(context.Background())
}
