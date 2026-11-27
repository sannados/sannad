// Package policy is the kernel side of per-tenant module policy (ADR 0008).
//
// It defines what the dispatch path asks — is this module, or this module's
// subscription to this hook, enabled for the tenant in context — and nothing
// about where the answer is stored. The platform layer supplies a Source.
package policy

import (
	"context"
	"errors"
	"fmt"

	"github.com/getkayan/kayan/core/tenant"

	"github.com/sannados/sannad/pkg/modulekit"
)

// Snapshot is one tenant's effective policy at one moment.
//
// Default is what a module with no explicit entry gets: true under
// ModulePolicyAllEnabled, false under ModulePolicyExplicit. Entries override it
// in both directions.
type Snapshot struct {
	Default       bool
	Modules       map[string]bool
	Subscriptions map[string]bool
}

// SubscriptionKey identifies one module's subscription to one hook point.
func SubscriptionKey(moduleID, hookKey string) string {
	return moduleID + "|" + hookKey
}

// ModuleEnabled reports whether moduleID is enabled in this snapshot.
func (s Snapshot) ModuleEnabled(moduleID string) bool {
	// The platform cannot be disabled (ADR 0003 amendment, rule 3).
	if moduleID == modulekit.PlatformModuleID {
		return true
	}
	if enabled, ok := s.Modules[moduleID]; ok {
		return enabled
	}
	return s.Default
}

// SubscriptionEnabled reports whether moduleID's subscription to hookKey runs.
// A subscription of a disabled module never runs, whatever its own entry says.
func (s Snapshot) SubscriptionEnabled(moduleID, hookKey string) bool {
	if !s.ModuleEnabled(moduleID) {
		return false
	}
	if enabled, ok := s.Subscriptions[SubscriptionKey(moduleID, hookKey)]; ok {
		return enabled
	}
	return true
}

// Source answers policy questions for one tenant.
//
// An error must refuse the dispatch. A source that cannot read its store and
// answers "enabled" would let an outage switch on every module an
// explicit-policy tenant never bought.
type Source interface {
	Snapshot(ctx context.Context, tenantID string) (Snapshot, error)
}

// SystemCallAuditor records a capability call made under a system context.
// Such calls skip tenant policy, so they are the part of the dispatch path
// that has to be reviewable after the fact. callingModule is empty when the
// call came from the entrypoint rather than from a module.
//
// A non-nil error refuses the call. A system call that could not be recorded
// is a policy bypass nobody can review, so it does not run (fail closed).
type SystemCallAuditor func(ctx context.Context, capability, callingModule string) error

// ErrSystemCallNotAudited is returned when a system-context call is refused
// because its audit record could not be written.
var ErrSystemCallNotAudited = errors.New("policy: system-context call refused: audit record could not be written")

// Decision is the outcome of evaluating the call context.
type Decision struct {
	// System is true when the call carries a system context and policy does
	// not apply.
	System   bool
	TenantID string
	Snapshot Snapshot
}

// Evaluate decides how a dispatch to target proceeds.
//
// A system context bypasses policy, as it bypasses isolation. A call with no
// tenant and no system context is refused with ErrNoCallContext naming target,
// because "no tenant" must not be the way out of policy. Otherwise the tenant's
// snapshot is loaded, and a load failure is returned for the caller to refuse.
func Evaluate(ctx context.Context, src Source, target string) (Decision, error) {
	if modulekit.IsSystemContext(ctx) {
		return Decision{System: true}, nil
	}
	tenantID := tenant.IDFromContext(ctx)
	if tenantID == "" {
		return Decision{}, fmt.Errorf("%w: %s", modulekit.ErrNoCallContext, target)
	}
	snap, err := src.Snapshot(ctx, tenantID)
	if err != nil {
		return Decision{}, fmt.Errorf("policy: cannot load module policy for %s, refusing: %w", target, err)
	}
	return Decision{TenantID: tenantID, Snapshot: snap}, nil
}

// Disabled builds the error returned when target belongs to a disabled module.
func Disabled(moduleID, target string) error {
	return fmt.Errorf("%w: module %s (%s)", modulekit.ErrModuleDisabled, moduleID, target)
}

type moduleContextKey struct{}

// WithModule records the module whose code is running in ctx.
//
// The kernel sets it, never a module: the key is unexported and this package is
// internal. Bus.Call stamps the callee before running its handler, hook
// dispatch stamps the subscriber, and StartAll stamps the module being started,
// so a nested call can always say which module made it.
func WithModule(ctx context.Context, moduleID string) context.Context {
	return context.WithValue(ctx, moduleContextKey{}, moduleID)
}

// ModuleFrom returns the module whose code is running in ctx, or "" for the
// entrypoint.
func ModuleFrom(ctx context.Context) string {
	id, _ := ctx.Value(moduleContextKey{}).(string)
	return id
}
