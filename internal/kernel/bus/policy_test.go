package bus_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkayan/kayan/core/tenant"

	"github.com/sannados/sannad/internal/kernel/bus"
	"github.com/sannados/sannad/internal/kernel/policy"
	"github.com/sannados/sannad/internal/kernel/registry"
	"github.com/sannados/sannad/pkg/modulekit"
	"github.com/sannados/sannad/pkg/modulekit/modulekittest"
)

// fakeSource is a per-tenant policy table held in memory.
type fakeSource struct {
	mu       sync.Mutex
	byTenant map[string]policy.Snapshot
	err      error
	loads    atomic.Int64
}

func (f *fakeSource) Snapshot(_ context.Context, tenantID string) (policy.Snapshot, error) {
	f.loads.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return policy.Snapshot{}, f.err
	}
	if snap, ok := f.byTenant[tenantID]; ok {
		return snap, nil
	}
	return policy.Snapshot{Default: true}, nil
}

func (f *fakeSource) disable(tenantID, moduleID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byTenant == nil {
		f.byTenant = map[string]policy.Snapshot{}
	}
	snap := f.byTenant[tenantID]
	snap.Default = true
	if snap.Modules == nil {
		snap.Modules = map[string]bool{}
	}
	snap.Modules[moduleID] = false
	f.byTenant[tenantID] = snap
}

type systemCall struct{ capability, module string }

type countingModule struct {
	id    string
	ref   modulekit.CapabilityRef
	calls *atomic.Int64
	// next, when set, is called from inside this module's handler, so a test
	// can see what the kernel says about the calling module.
	next   *modulekit.CapabilityRef
	caller modulekit.Caller
}

func (m *countingModule) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{ID: m.id, Storage: modulekit.StorageNone, Provides: []modulekit.CapabilityRef{m.ref}}
}

func (m *countingModule) Install(reg modulekit.Registrar) error {
	return reg.RegisterCapability(m.ref, func(ctx context.Context, req any) (any, error) {
		m.calls.Add(1)
		if m.next != nil {
			return m.caller.Call(ctx, *m.next, req)
		}
		return req, nil
	})
}
func (m *countingModule) Start(context.Context) error { return nil }
func (m *countingModule) Stop(context.Context) error  { return nil }

var (
	alphaRef = modulekit.CapabilityRef{Name: "test.alpha", Version: "v1"}
	betaRef  = modulekit.CapabilityRef{Name: "test.beta", Version: "v1"}
)

type harness struct {
	bus         *bus.Bus
	src         *fakeSource
	alphaCalls  *atomic.Int64
	betaCalls   *atomic.Int64
	mu          sync.Mutex
	systemCalls []systemCall
	auditErr    error
}

func newGatedBus(t *testing.T) *harness {
	t.Helper()
	h := &harness{src: &fakeSource{}, alphaCalls: &atomic.Int64{}, betaCalls: &atomic.Int64{}}
	reg := registry.New()
	reg.SetPolicy(h.src, func(_ context.Context, capability, module string) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.auditErr != nil {
			return h.auditErr
		}
		h.systemCalls = append(h.systemCalls, systemCall{capability, module})
		return nil
	})
	h.bus = bus.New(reg)
	// alpha calls beta from inside its handler.
	alpha := &countingModule{id: "com.test.alpha", ref: alphaRef, calls: h.alphaCalls, next: &betaRef, caller: h.bus}
	beta := &countingModule{id: "com.test.beta", ref: betaRef, calls: h.betaCalls}
	for _, m := range []modulekit.Module{alpha, beta} {
		if err := reg.RegisterModule(m); err != nil {
			t.Fatalf("register %s: %v", m.Descriptor().ID, err)
		}
	}
	return h
}

func TestPolicy_DisabledModuleIsRefusedBeforeItsHandlerRuns(t *testing.T) {
	h := newGatedBus(t)
	h.src.disable("tenant-a", "com.test.beta")

	_, err := h.bus.Call(modulekittest.TenantContext(t, "tenant-a"), betaRef, "x")
	if !errors.Is(err, modulekit.ErrModuleDisabled) {
		t.Fatalf("want ErrModuleDisabled, got %v", err)
	}
	if errors.Is(err, modulekit.ErrForbidden) || errors.Is(err, modulekit.ErrNotFound) {
		t.Fatalf("ErrModuleDisabled must be distinct from forbidden/not-found, got %v", err)
	}
	if h.betaCalls.Load() != 0 {
		t.Fatalf("disabled handler ran %d times", h.betaCalls.Load())
	}
}

// TestPolicy_OneTenantsPolicyDoesNotReachAnother is the cross-tenant probe at
// the dispatch layer: disabling for one tenant leaves the other untouched.
func TestPolicy_OneTenantsPolicyDoesNotReachAnother(t *testing.T) {
	h := newGatedBus(t)
	h.src.disable("tenant-a", "com.test.beta")

	if _, err := h.bus.Call(modulekittest.TenantContext(t, "tenant-b"), betaRef, "x"); err != nil {
		t.Fatalf("tenant-b call: %v", err)
	}
	if h.betaCalls.Load() != 1 {
		t.Fatalf("beta ran %d times, want 1", h.betaCalls.Load())
	}
}

// TestPolicy_NestedCallIsGatedToo: an enabled module calling a disabled one
// from inside its handler is refused, so policy cannot be bypassed by routing a
// call through an enabled module.
func TestPolicy_NestedCallIsGatedToo(t *testing.T) {
	h := newGatedBus(t)
	h.src.disable("tenant-a", "com.test.beta")

	_, err := h.bus.Call(modulekittest.TenantContext(t, "tenant-a"), alphaRef, "x")
	if !errors.Is(err, modulekit.ErrModuleDisabled) {
		t.Fatalf("want ErrModuleDisabled from the nested call, got %v", err)
	}
	if h.alphaCalls.Load() != 1 || h.betaCalls.Load() != 0 {
		t.Fatalf("alpha=%d beta=%d, want 1 and 0", h.alphaCalls.Load(), h.betaCalls.Load())
	}
}

// TestPolicy_BareContextIsRefusedNamingTheCapability is the negative control
// for decision 2: remove the refusal in policy.Evaluate and this fails, because
// the call reaches the handler.
func TestPolicy_BareContextIsRefusedNamingTheCapability(t *testing.T) {
	h := newGatedBus(t)

	_, err := h.bus.Call(context.Background(), betaRef, "x")
	if !errors.Is(err, modulekit.ErrNoCallContext) {
		t.Fatalf("want ErrNoCallContext, got %v", err)
	}
	if !strings.Contains(err.Error(), betaRef.Key()) {
		t.Fatalf("error %q does not name the capability", err)
	}
	if h.betaCalls.Load() != 0 {
		t.Fatalf("handler ran on a bare context")
	}
	if h.src.loads.Load() != 0 {
		t.Fatalf("policy was loaded with no tenant")
	}
}

// TestPolicy_UngatedRegistryAllowsBareContext documents that the refusal comes
// from the gate, not from somewhere else in the bus.
func TestPolicy_UngatedRegistryAllowsBareContext(t *testing.T) {
	b := newTestBus(t)
	if _, err := b.Call(context.Background(), echoRef, "x"); err != nil {
		t.Fatalf("ungated bus refused a bare context: %v", err)
	}
}

func TestPolicy_SystemContextSkipsPolicyAndIsAudited(t *testing.T) {
	h := newGatedBus(t)
	h.src.disable("tenant-a", "com.test.beta")

	// Under a system context, even with a tenant present, policy is skipped.
	ctx := modulekit.WithSystemContext(tenant.WithTenantID(context.Background(), "tenant-a"))
	if _, err := h.bus.Call(ctx, alphaRef, "x"); err != nil {
		t.Fatalf("system call: %v", err)
	}
	if h.betaCalls.Load() != 1 {
		t.Fatalf("beta ran %d times, want 1", h.betaCalls.Load())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	want := []systemCall{
		{capability: alphaRef.Key(), module: ""},              // from the entrypoint
		{capability: betaRef.Key(), module: "com.test.alpha"}, // nested, from alpha's handler
	}
	if len(h.systemCalls) != len(want) {
		t.Fatalf("audited %+v, want %+v", h.systemCalls, want)
	}
	for i := range want {
		if h.systemCalls[i] != want[i] {
			t.Fatalf("audit[%d] = %+v, want %+v", i, h.systemCalls[i], want[i])
		}
	}
}

// TestPolicy_UnauditedSystemCallIsRefused: a system call whose audit record
// cannot be written does not run. Remove the error check in Authorize and the
// handler runs, failing this test.
func TestPolicy_UnauditedSystemCallIsRefused(t *testing.T) {
	h := newGatedBus(t)
	h.auditErr = errors.New("audit store unreachable")

	_, err := h.bus.Call(modulekittest.SystemContext(t), betaRef, "x")
	if !errors.Is(err, policy.ErrSystemCallNotAudited) {
		t.Fatalf("want ErrSystemCallNotAudited, got %v", err)
	}
	if h.betaCalls.Load() != 0 {
		t.Fatal("handler ran although its system call was not audited")
	}
}

func TestPolicy_SourceFailureRefusesTheCall(t *testing.T) {
	h := newGatedBus(t)
	h.src.err = errors.New("database unreachable")

	_, err := h.bus.Call(modulekittest.TenantContext(t, "tenant-a"), betaRef, "x")
	if err == nil {
		t.Fatal("a policy read failure was treated as enabled")
	}
	if h.betaCalls.Load() != 0 {
		t.Fatal("handler ran although policy could not be read")
	}
}

func TestPolicy_OwnerlessCapabilityIsRefusedOnAGatedRegistry(t *testing.T) {
	reg := registry.New()
	reg.SetPolicy(&fakeSource{}, nil)
	err := reg.RegisterCapability(echoRef, func(context.Context, any) (any, error) { return nil, nil })
	if !errors.Is(err, registry.ErrOwnerlessCapability) {
		t.Fatalf("want ErrOwnerlessCapability, got %v", err)
	}
}

// startProbe records which module the kernel says is running in Start.
type startProbe struct{ seen string }

func (p *startProbe) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{ID: "com.test.probe", Storage: modulekit.StorageNone}
}
func (p *startProbe) Install(modulekit.Registrar) error { return nil }
func (p *startProbe) Start(ctx context.Context) error {
	p.seen = policy.ModuleFrom(ctx)
	return nil
}
func (p *startProbe) Stop(context.Context) error { return nil }

func TestPolicy_StartContextNamesTheModule(t *testing.T) {
	reg := registry.New()
	probe := &startProbe{}
	if err := reg.RegisterModule(probe); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := reg.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	if probe.seen != "com.test.probe" {
		t.Fatalf("Start saw module %q", probe.seen)
	}
}
