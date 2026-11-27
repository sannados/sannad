// ADR 0009 conformance fixture: typed per-tenant settings across tiers. A
// WASM guest declares settings in its operator-approved manifest and reads
// them through the platform reader with an ordinary ABI v2 capability_call —
// no settings-specific ABI — while an embedded module observes changes, and
// two tenants write different values concurrently.
package conformance_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/sannados/sannad/internal/app/migrations"
	"github.com/sannados/sannad/internal/kernel/bus"
	"github.com/sannados/sannad/internal/kernel/registry"
	"github.com/sannados/sannad/internal/kernel/wasmhost"
	"github.com/sannados/sannad/internal/platform/settings"
	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
	"github.com/sannados/sannad/pkg/modulekit"
)

const settingsGuestID = "com.sannad.conformance.settingsguest"

var guestLimit = modulekit.IntSetting("limit", 7, modulekit.Min(1), modulekit.Max(100),
	modulekit.OnInvalid(modulekit.SettingUseDefault))

// changeObserver is an embedded module watching settings changes it does not
// own. It must learn keys, never values.
type changeObserver struct {
	mu   sync.Mutex
	seen []modulekit.SettingsChanged
}

func (*changeObserver) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{ID: "com.sannad.conformance.observer", Storage: modulekit.StorageNone}
}
func (o *changeObserver) Install(reg modulekit.Registrar) error {
	hr, _ := modulekit.HookRegistrarFrom(reg)
	return modulekit.SubscribeTyped(hr, modulekit.SettingsChangedHook, "", 0, func(_ context.Context, c modulekit.SettingsChanged) (any, error) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.seen = append(o.seen, c)
		return nil, nil
	})
}
func (*changeObserver) Start(context.Context) error { return nil }
func (*changeObserver) Stop(context.Context) error  { return nil }

type settingsWorld struct {
	bus      *bus.Bus
	settings *settings.Service
	observer *changeObserver
}

func newSettingsWorld(t *testing.T, grantReader bool) settingsWorld {
	t.Helper()
	dialector, dsn := pgtest.Dialector(t, "conformance-settings.db")
	db, err := gorm.Open(dialector, storage.GormConfig())
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.RunMigrations(sqlDB, dsn); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterIsolation(db); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterScopedModels(db, &settings.Value{}, &settings.Revision{}); err != nil {
		t.Fatal(err)
	}

	reg := registry.New()
	b := bus.New(reg)
	svc := settings.New(settings.Config{Store: storage.NewGormStore(db), Hooks: reg, TTL: time.Minute})
	if err := settings.Wire(reg, svc); err != nil {
		t.Fatal(err)
	}

	consumes := []modulekit.CapabilityRef{}
	if grantReader {
		consumes = append(consumes, modulekit.SettingsReader)
	}
	guest, err := wasmhost.NewModule(context.Background(), wasmhost.ModuleConfig{
		Manifest: wasmhost.ApprovedManifest{
			ID: settingsGuestID, ABIVersion: wasmhost.CurrentABIVersion,
			Provides: []modulekit.CapabilityRef{wasmProvidedRef},
			Consumes: consumes,
			Settings: []modulekit.SettingDef{guestLimit.Def()}, SettingsVersion: 1,
		},
		Wasm: crossTierGuestBytes(t), Caller: b, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	observer := &changeObserver{}
	for _, m := range []modulekit.Module{guest, observer} {
		if _, err := svc.Register(context.Background(), m.Descriptor(), nil); err != nil {
			t.Fatal(err)
		}
		if err := reg.RegisterModule(m); err != nil {
			t.Fatal(err)
		}
	}
	return settingsWorld{bus: b, settings: svc, observer: observer}
}

// guestReads asks the guest to read its own settings through capability_call.
func guestReads(w settingsWorld, tenantID string) (modulekit.SettingsReadResponse, error) {
	payload, _ := json.Marshal(modulekit.SettingsReadRequest{Keys: []string{"limit"}})
	out, err := w.bus.Call(crossTierCtx(tenantID), wasmProvidedRef, map[string]any{
		"call_capability": modulekit.SettingsReader.Key(), "call_payload": json.RawMessage(payload),
	})
	if err != nil {
		return modulekit.SettingsReadResponse{}, err
	}
	var resp modulekit.SettingsReadResponse
	err = json.Unmarshal(out.(modulekit.RawPayload), &resp)
	return resp, err
}

func TestSettingsConformance_WASMGuestReadsItsOwnSettings(t *testing.T) {
	w := newSettingsWorld(t, true)
	if _, err := w.settings.Write(crossTierCtx("alpha"), "admin", settingsGuestID,
		map[string]json.RawMessage{"limit": json.RawMessage("42")}); err != nil {
		t.Fatal(err)
	}
	alpha, err := guestReads(w, "alpha")
	if err != nil {
		t.Fatalf("guest read: %v", err)
	}
	beta, err := guestReads(w, "beta")
	if err != nil {
		t.Fatalf("guest read (beta): %v", err)
	}
	if string(alpha.Values["limit"]) != "42" || string(beta.Values["limit"]) != "7" {
		t.Fatalf("alpha=%s beta=%s, want 42 and the default 7", alpha.Values["limit"], beta.Values["limit"])
	}
	// The embedded observer learned which keys changed, not the value.
	w.observer.mu.Lock()
	defer w.observer.mu.Unlock()
	if len(w.observer.seen) != 1 || w.observer.seen[0].Module != settingsGuestID || w.observer.seen[0].Keys[0] != "limit" {
		t.Fatalf("observer saw %+v", w.observer.seen)
	}
	encoded, _ := json.Marshal(w.observer.seen[0])
	if strings.Contains(string(encoded), "42") {
		t.Fatalf("change notification leaked the value: %s", encoded)
	}
}

// TestSettingsConformance_ReaderNeedsAnApprovedGrant: the reader is an ordinary
// capability under ADR 0007, so a guest whose manifest does not consume it is
// refused by the host-call allow-list.
func TestSettingsConformance_ReaderNeedsAnApprovedGrant(t *testing.T) {
	w := newSettingsWorld(t, false)
	if _, err := guestReads(w, "alpha"); err == nil {
		t.Fatal("a guest without the reader in Consumes read its settings")
	}
}

// TestSettingsConformance_ConcurrentTenants: two tenants write and the guest
// reads at the same time; each tenant only ever sees its own values, which is
// what a cache keyed or invalidated wrongly would break.
func TestSettingsConformance_ConcurrentTenants(t *testing.T) {
	w := newSettingsWorld(t, true)
	var wg sync.WaitGroup
	errs := make(chan error, 200)
	for i := range 60 {
		wg.Go(func() {
			tenantID, value := "alpha", 10+i%5
			if i%2 == 1 {
				tenantID, value = "beta", 50+i%5
			}
			if i%3 == 0 {
				if _, err := w.settings.Write(crossTierCtx(tenantID), "admin", settingsGuestID,
					map[string]json.RawMessage{"limit": json.RawMessage(fmt.Sprint(value))}); err != nil {
					errs <- fmt.Errorf("write %s: %w", tenantID, err)
				}
				return
			}
			resp, err := guestReads(w, tenantID)
			if err != nil {
				errs <- err
				return
			}
			var got int
			_ = json.Unmarshal(resp.Values["limit"], &got)
			if tenantID == "alpha" && got >= 50 || tenantID == "beta" && got >= 10 && got < 50 {
				errs <- fmt.Errorf("%s read another tenant's value %d", tenantID, got)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
