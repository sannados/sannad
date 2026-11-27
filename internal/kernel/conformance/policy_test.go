// This file is the ADR 0008 conformance fixture: per-tenant module policy
// exercised against the hardest shape it claims to support. A real policy
// store with real tenant isolation drives a real registry and bus; the module
// graph mixes an embedded provider, a WASM guest that consumes it through
// ABI v2 host calls, a flow owner offering a fail_closed validator, and a third
// module vetoing that flow. Two tenants run different policies concurrently.
//
// Throwaway like the rest of this package. Domain-neutral on purpose.
package conformance_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/sannados/sannad/internal/app/migrations"
	"github.com/sannados/sannad/internal/kernel/bus"
	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/kernel/registry"
	"github.com/sannados/sannad/internal/kernel/wasmhost"
	"github.com/sannados/sannad/internal/platform/modulepolicy"
	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
	"github.com/sannados/sannad/pkg/config"
	"github.com/sannados/sannad/pkg/modulekit"
)

const (
	flowOwnerID = "com.sannad.conformance.flow"
	vetoID      = "com.sannad.conformance.veto"
	echoID      = "com.sannad.conformance.echo"
	wasmID      = "com.sannad.conformance.wasmcaller"
)

var (
	flowRef      = modulekit.CapabilityRef{Name: "conformance.flow.submit", Version: "v1"}
	beforeSubmit = modulekit.HookRef{Name: "conformance.flow.before_submit", Version: "v1"}
)

type submission struct {
	Amount int `json:"amount"`
}

// flowOwner offers a fail_closed validator and fires it from its capability.
type flowOwner struct{ dispatch modulekit.HookDispatcher }

func (*flowOwner) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{
		ID: flowOwnerID, Storage: modulekit.StorageNone,
		Provides: []modulekit.CapabilityRef{flowRef},
		Offers: []modulekit.HookPoint{{Ref: beforeSubmit, Kind: modulekit.KindValidator,
			Policy: modulekit.FailClosed, Timeout: time.Second}},
	}
}

func (f *flowOwner) Install(reg modulekit.Registrar) error {
	d, ok := modulekit.HookDispatcherFrom(reg)
	if !ok {
		return errors.New("no dispatcher")
	}
	f.dispatch = d
	return modulekit.HandleTyped(reg, flowRef, func(ctx context.Context, s submission) (submission, error) {
		if err := modulekit.ValidateTyped(ctx, f.dispatch, beforeSubmit, s); err != nil {
			return submission{}, err
		}
		return s, nil
	})
}
func (*flowOwner) Start(context.Context) error { return nil }
func (*flowOwner) Stop(context.Context) error  { return nil }

// vetoModule refuses every submission. It shares no code with flowOwner.
type vetoModule struct{}

func (vetoModule) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{ID: vetoID, Storage: modulekit.StorageNone}
}
func (vetoModule) Install(reg modulekit.Registrar) error {
	hr, _ := modulekit.HookRegistrarFrom(reg)
	return modulekit.SubscribeTyped(hr, beforeSubmit, vetoID, 0, func(context.Context, submission) (any, error) {
		return modulekit.Rejection{Reason: "vetoed"}, nil
	})
}
func (vetoModule) Start(context.Context) error { return nil }
func (vetoModule) Stop(context.Context) error  { return nil }

type registryCatalog struct{ reg *registry.Registry }

func (c registryCatalog) Modules() []modulekit.Descriptor { return c.reg.Modules() }
func (c registryCatalog) CapabilityOwner(ref modulekit.CapabilityRef) (string, bool) {
	return c.reg.CapabilityOwner(ref)
}
func (c registryCatalog) Subscriptions() []hooks.SubscriptionInfo {
	return c.reg.Hooks().Subscriptions()
}

type policyWorld struct {
	bus    *bus.Bus
	policy *modulepolicy.Service
}

func newPolicyWorld(t *testing.T) policyWorld {
	t.Helper()
	// PostgreSQL when SANNAD_TEST_POSTGRES_DSN is set, SQLite otherwise.
	dbPath := pgtest.Schema(t)
	dialector := postgres.Open(dbPath)
	if dbPath == "" {
		dbPath = filepath.Join(t.TempDir(), "conformance-policy.db")
		dialector = sqlite.Open(dbPath + "?_pragma=busy_timeout(5000)")
	}
	db, err := gorm.Open(dialector, storage.GormConfig())
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.RunMigrations(sqlDB, dbPath); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterIsolation(db); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterScopedModels(db, &modulepolicy.Entry{}, &modulepolicy.Revision{}); err != nil {
		t.Fatal(err)
	}

	reg := registry.New()
	svc := modulepolicy.New(storage.NewGormStore(db), config.ModulePolicyAllEnabled, time.Minute, registryCatalog{reg: reg}, nil)
	reg.SetPolicy(svc, nil)
	b := bus.New(reg)

	wasmModule, err := wasmhost.NewModule(context.Background(), wasmhost.ModuleConfig{
		Manifest: wasmhost.ApprovedManifest{
			ID: wasmID, ABIVersion: wasmhost.CurrentABIVersion,
			Provides: []modulekit.CapabilityRef{wasmProvidedRef},
			Consumes: []modulekit.CapabilityRef{downstreamRef},
		},
		Wasm: crossTierGuestBytes(t), Caller: b, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []modulekit.Module{&flowOwner{}, vetoModule{}, embeddedEchoModule{}, wasmModule} {
		if err := reg.RegisterModule(m); err != nil {
			t.Fatalf("register %s: %v", m.Descriptor().ID, err)
		}
	}
	return policyWorld{bus: b, policy: svc}
}

func submit(w policyWorld, tenantID string) error {
	_, err := w.bus.Call(crossTierCtx(tenantID), flowRef, submission{Amount: 1})
	return err
}

func viaWASM(w policyWorld, tenantID string) error {
	payload, _ := json.Marshal(echoRequest{Amount: 3})
	_, err := w.bus.Call(crossTierCtx(tenantID), wasmProvidedRef, map[string]any{
		"call_capability": downstreamRef.Key(), "call_payload": json.RawMessage(payload),
	})
	return err
}

// TestPolicyConformance_TwoTenantsTwoGraphs is the central claim: one binary,
// two tenants, two different effective module graphs, at the same time.
func TestPolicyConformance_TwoTenantsTwoGraphs(t *testing.T) {
	w := newPolicyWorld(t)

	// alpha switches off the vetoing extension, and the WASM consumer with the
	// provider it consumes, as one set.
	if _, err := w.policy.Replace(crossTierCtx("alpha"), "conformance", modulepolicy.State{
		Modules: map[string]bool{vetoID: false, wasmID: false, echoID: false},
	}); err != nil {
		t.Fatalf("alpha policy: %v", err)
	}

	// The disabled fail_closed validator is skipped for alpha, and still vetoes
	// for beta, with the veto attributed to the module that made it.
	if err := submit(w, "alpha"); err != nil {
		t.Fatalf("alpha submit: %v", err)
	}
	err := submit(w, "beta")
	rejections, ok := hooks.RejectionsFrom(err)
	if !ok || len(rejections) != 1 || rejections[0].ModuleID != vetoID {
		t.Fatalf("beta submit: want one veto from %s, got %v", vetoID, err)
	}

	// The WASM tier is policed under its manifest ID.
	if err := viaWASM(w, "alpha"); !errors.Is(err, modulekit.ErrModuleDisabled) {
		t.Fatalf("alpha wasm: want ErrModuleDisabled, got %v", err)
	}
	if err := viaWASM(w, "beta"); err != nil {
		t.Fatalf("beta wasm: %v", err)
	}
}

// TestPolicyConformance_ADependencyCannotBeRemovedUnderAWASMConsumer: the WASM
// manifest's Consumes is a dependency like an embedded one's, so the state in
// which an enabled guest's host call reaches a disabled provider cannot be
// committed.
func TestPolicyConformance_ADependencyCannotBeRemovedUnderAWASMConsumer(t *testing.T) {
	w := newPolicyWorld(t)
	_, err := w.policy.SetModule(crossTierCtx("alpha"), "conformance", echoID, false)
	var dep *modulepolicy.DependencyError
	if !errors.As(err, &dep) || dep.Violations[0].Consumer != wasmID {
		t.Fatalf("want a dependency refusal naming %s, got %v", wasmID, err)
	}
	if err := viaWASM(w, "alpha"); err != nil {
		t.Fatalf("refused change still took effect: %v", err)
	}
}

// TestPolicyConformance_ConcurrentTenantsDoNotBleed hammers both tenants at
// once while alpha's policy flips. beta's outcome must never change, which is
// what a cache keyed or invalidated wrongly would break.
func TestPolicyConformance_ConcurrentTenantsDoNotBleed(t *testing.T) {
	w := newPolicyWorld(t)
	stop := make(chan struct{})
	var flipper sync.WaitGroup
	flipper.Go(func() {
		on := false
		for {
			select {
			case <-stop:
				return
			default:
			}
			_, _ = w.policy.SetModule(crossTierCtx("alpha"), "flipper", vetoID, on)
			on = !on
		}
	})

	var wg sync.WaitGroup
	errs := make(chan error, 200)
	for i := range 200 {
		wg.Go(func() {
			if i%2 == 0 {
				// beta never changed its policy: the veto always applies.
				if _, ok := hooks.RejectionsFrom(submit(w, "beta")); !ok {
					errs <- fmt.Errorf("beta call %d escaped the veto", i)
				}
				return
			}
			// alpha may see either state, but never a broken one.
			if err := submit(w, "alpha"); err != nil {
				if _, ok := hooks.RejectionsFrom(err); !ok {
					errs <- fmt.Errorf("alpha call %d: %v", i, err)
				}
			}
		})
	}
	wg.Wait()
	close(stop)
	flipper.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
