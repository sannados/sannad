package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkayan/kayan/core/tenant"
	"gorm.io/gorm"

	"github.com/sannados/sannad/internal/app/migrations"
	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
	"github.com/sannados/sannad/pkg/modulekit"
)

const modA, modB = "com.fixture.alpha", "com.fixture.beta"

var (
	limitV1 = modulekit.IntSetting("limit", 18, modulekit.Min(1), modulekit.Max(40), modulekit.OnInvalid(modulekit.SettingUseDefault))
	modeV1  = modulekit.EnumSetting("mode", "strict", []string{"strict", "lenient", "legacy"}, modulekit.OnInvalid(modulekit.SettingFail))
	rateV1  = modulekit.DecimalSetting("rate", "2.50", 2, modulekit.OnInvalid(modulekit.SettingFail))
)

func descV1(id string) modulekit.Descriptor {
	return modulekit.Descriptor{ID: id, SettingsVersion: 1,
		Settings: []modulekit.SettingDef{limitV1.Def(), modeV1.Def(), rateV1.Def()}}
}

type recordingHooks struct {
	mu       sync.Mutex
	veto     bool
	notified []modulekit.SettingsChanged
	proposed []modulekit.SettingsChange
}

func (h *recordingHooks) Validate(_ context.Context, ref modulekit.HookRef, value any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.proposed = append(h.proposed, value.(modulekit.SettingsChange))
	if h.veto {
		return &hooks.RejectedError{Ref: ref, Rejections: []modulekit.Rejection{{ModuleID: modulekit.PlatformModuleID, Reason: "rule says no"}}}
	}
	return nil
}

func (h *recordingHooks) Notify(_ context.Context, _ modulekit.HookRef, value any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notified = append(h.notified, value.(modulekit.SettingsChanged))
	return nil
}

type world struct {
	db     *gorm.DB
	store  modulekit.Store
	svc    *Service
	hooks  *recordingHooks
	events []Event
	mu     sync.Mutex
}

func openWorld(t *testing.T) *world {
	t.Helper()
	dialector, dsn := pgtest.Dialector(t, "settings.db")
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
	if err := tenancy.RegisterScopedModels(db, &Value{}, &Revision{}); err != nil {
		t.Fatal(err)
	}
	w := &world{db: db, store: storage.NewGormStore(db), hooks: &recordingHooks{}}
	w.svc = w.newService()
	return w
}

// newService is a second process over the same database.
func (w *world) newService() *Service {
	return New(Config{Store: w.store, Hooks: w.hooks, TTL: time.Minute, Audit: func(_ context.Context, e Event) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.events = append(w.events, e)
	}})
}

func register(t *testing.T, svc *Service, desc modulekit.Descriptor, m modulekit.SettingsMigrator) Report {
	t.Helper()
	r, err := svc.Register(context.Background(), desc, m)
	if err != nil {
		t.Fatalf("register %s v%d: %v", desc.ID, desc.SettingsVersion, err)
	}
	return r
}

func tctx(id string) context.Context { return tenant.WithTenantID(context.Background(), id) }

func raw(v string) json.RawMessage { return json.RawMessage(v) }

func write(t *testing.T, svc *Service, tenantID, module string, kv map[string]string) {
	t.Helper()
	values := map[string]json.RawMessage{}
	for k, v := range kv {
		values[k] = raw(v)
	}
	if _, err := svc.Write(tctx(tenantID), "admin-1", module, values); err != nil {
		t.Fatalf("write %v: %v", kv, err)
	}
}

func TestDefaultsWritesAndTypedReads(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	h := w.svc.Handle(modA)

	if got, err := limitV1.Get(tctx("t1"), h); err != nil || got != 18 {
		t.Fatalf("default: %v %v", got, err)
	}
	write(t, w.svc, "t1", modA, map[string]string{"limit": "21", "rate": `"3.75"`})
	if got, _ := limitV1.Get(tctx("t1"), h); got != 21 {
		t.Fatalf("after write: %d", got)
	}
	if got, _ := rateV1.Get(tctx("t1"), h); got != "3.75" {
		t.Fatalf("decimal: %q", got)
	}
	if _, err := modulekit.BoolSetting("limit", false).Get(tctx("t1"), h); !errors.Is(err, modulekit.ErrTypeMismatch) {
		t.Fatalf("typed read of the wrong type: %v", err)
	}
	if _, err := h.Get(tctx("t1"), "undeclared"); !errors.Is(err, modulekit.ErrUnknownSetting) {
		t.Fatalf("undeclared key: %v", err)
	}
}

// TestSettingsAreTenantIsolated is the cross-tenant probe: t1's value never
// reaches t2, and an unscoped read of the table fails rather than returning
// every tenant's rows.
func TestSettingsAreTenantIsolated(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	write(t, w.svc, "t1", modA, map[string]string{"limit": "30"})

	if got, _ := limitV1.Get(tctx("t2"), w.svc.Handle(modA)); got != 18 {
		t.Fatalf("t2 read t1's value: %d", got)
	}
	view, err := w.svc.DescribeModule(tctx("t2"), modA)
	if err != nil || !view.Values[0].IsDefault {
		t.Fatalf("t2 admin view shows t1's value: %+v %v", view.Values, err)
	}
	var rows []Value
	if err := w.db.WithContext(context.Background()).Find(&rows).Error; !errors.Is(err, tenancy.ErrNoTenantContext) || len(rows) != 0 {
		t.Fatalf("unscoped read: %v rows=%d", err, len(rows))
	}
}

// TestModulesCannotReadEachOther: two modules declaring the same key keep
// separate values; a handle answers only for the module it was issued to.
func TestModulesCannotReadEachOther(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	register(t, w.svc, descV1(modB), nil)
	write(t, w.svc, "t1", modA, map[string]string{"limit": "33"})

	if got, _ := limitV1.Get(tctx("t1"), w.svc.Handle(modB)); got != 18 {
		t.Fatalf("module B read module A's value: %d", got)
	}
}

func TestReadsNeedATenantAndRefuseSystemContext(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	h := w.svc.Handle(modA)
	for name, ctx := range map[string]context.Context{
		"bare":   context.Background(),
		"system": modulekit.WithSystemContext(tctx("t1")),
	} {
		if _, err := h.Get(ctx, "limit"); !errors.Is(err, modulekit.ErrNoCallContext) {
			t.Fatalf("%s: want ErrNoCallContext, got %v", name, err)
		}
	}
}

func TestWriteValidationReportsEveryProblem(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	_, err := w.svc.Write(tctx("t1"), "a", modA, map[string]json.RawMessage{"limit": raw("99"), "mode": raw(`"chaotic"`)})
	var ve *ValueError
	if !errors.As(err, &ve) || len(ve.Problems) != 2 {
		t.Fatalf("want two problems, got %v", err)
	}
	if _, err := w.svc.Write(tctx("t1"), "a", modA, map[string]json.RawMessage{"nope": raw("1")}); !errors.Is(err, modulekit.ErrUnknownSetting) {
		t.Fatalf("unknown key: %v", err)
	}
	if got, _ := limitV1.Get(tctx("t1"), w.svc.Handle(modA)); got != 18 {
		t.Fatal("a refused write changed a value")
	}
	if last := w.events[len(w.events)-1]; last.Err == nil {
		t.Fatal("refused write not audited as a failure")
	}
}

func TestChangeNotificationsCarryKeysNotValues(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	write(t, w.svc, "t1", modA, map[string]string{"limit": "25"})

	if len(w.hooks.notified) != 1 {
		t.Fatalf("notified %d times", len(w.hooks.notified))
	}
	encoded, _ := json.Marshal(w.hooks.notified[0])
	if strings.Contains(string(encoded), "25") || !strings.Contains(string(encoded), `"limit"`) {
		t.Fatalf("changed payload must name keys, not values: %s", encoded)
	}
	// The platform-only validator does see the proposed value.
	if string(w.hooks.proposed[0].Proposed["limit"]) != "25" {
		t.Fatalf("before_change did not carry the proposed value")
	}
	// Audit records before/after.
	last := w.events[len(w.events)-1]
	if string(last.Before["limit"]) != "18" || string(last.After["limit"]) != "25" {
		t.Fatalf("audit before/after = %s / %s", last.Before["limit"], last.After["limit"])
	}
}

func TestBeforeChangeVetoRefusesTheWrite(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	w.hooks.veto = true
	_, err := w.svc.Write(tctx("t1"), "a", modA, map[string]json.RawMessage{"limit": raw("20")})
	if _, ok := hooks.RejectionsFrom(err); !ok {
		t.Fatalf("want an attributed rejection, got %v", err)
	}
	if got, _ := limitV1.Get(tctx("t1"), w.svc.Handle(modA)); got != 18 {
		t.Fatal("vetoed write committed")
	}
}

func TestResetReturnsToDefault(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	write(t, w.svc, "t1", modA, map[string]string{"limit": "25"})
	if _, err := w.svc.Reset(tctx("t1"), "a", modA, "limit"); err != nil {
		t.Fatal(err)
	}
	if got, _ := limitV1.Get(tctx("t1"), w.svc.Handle(modA)); got != 18 {
		t.Fatalf("after reset: %d", got)
	}
}

// --- evolution -----------------------------------------------------------------

func TestIncompatibleSchemaChangesAreRefused(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)

	changed := descV1(modA)
	changed.Settings[0] = modulekit.IntSetting("limit", 19, modulekit.Min(1), modulekit.Max(40), modulekit.OnInvalid(modulekit.SettingUseDefault)).Def()
	if _, err := w.newService().Register(context.Background(), changed, nil); !errors.Is(err, modulekit.ErrInvalidSetting) {
		t.Fatalf("changed without version bump: %v", err)
	}
	retyped := descV1(modA)
	retyped.SettingsVersion = 2
	retyped.Settings[0] = modulekit.StringSetting("limit", "18", modulekit.OnInvalid(modulekit.SettingUseDefault)).Def()
	if _, err := w.newService().Register(context.Background(), retyped, nil); !errors.Is(err, modulekit.ErrInvalidSetting) {
		t.Fatalf("type change: %v", err)
	}
	if _, err := w.newService().Register(context.Background(), modulekit.Descriptor{ID: modA, SettingsVersion: 1,
		Settings: descV1(modA).Settings}, nil); err != nil {
		t.Fatalf("re-registering the same v1 must pass: %v", err)
	}
}

// tightened is v2: limit's max drops to 20 (use_default), mode loses "legacy"
// (fail).
func tightened() modulekit.Descriptor {
	return modulekit.Descriptor{ID: modA, SettingsVersion: 2, Settings: []modulekit.SettingDef{
		modulekit.IntSetting("limit", 18, modulekit.Min(1), modulekit.Max(20), modulekit.OnInvalid(modulekit.SettingUseDefault)).Def(),
		modulekit.EnumSetting("mode", "strict", []string{"strict", "lenient"}, modulekit.OnInvalid(modulekit.SettingFail)).Def(),
		rateV1.Def(),
	}}
}

func TestOnInvalidUseDefaultAndFail(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	write(t, w.svc, "t1", modA, map[string]string{"limit": "35", "mode": `"legacy"`})

	next := w.newService()
	report := register(t, next, tightened(), nil)
	if len(report.Invalid) != 2 {
		t.Fatalf("walk found %d invalid values, want 2: %+v", len(report.Invalid), report.Invalid)
	}
	h := next.Handle(modA)
	if got, err := modulekit.IntSetting("limit", 0).Get(tctx("t1"), h); err != nil || got != 18 {
		t.Fatalf("use_default: got %d, %v", got, err)
	}
	if _, err := h.Get(tctx("t1"), "mode"); !errors.Is(err, modulekit.ErrSettingInvalid) {
		t.Fatalf("fail: want ErrSettingInvalid, got %v", err)
	}
	view, _ := next.DescribeModule(tctx("t1"), modA)
	for _, e := range view.Values {
		if (e.Key == "limit" || e.Key == "mode") && (e.Invalid == "" || string(e.Stored) == "") {
			t.Fatalf("invalid value not flagged with its stored value kept: %+v", e)
		}
	}
	audited := false
	for _, e := range w.events {
		if e.Type == "settings.invalidated" && e.TenantID == "t1" {
			audited = true
		}
	}
	if !audited {
		t.Fatal("invalid values not audited")
	}
}

type enumMigrator struct{ calls []int }

// MigrateSettings maps the removed "legacy" mode to "lenient" and halves a
// limit above the new maximum.
func (m *enumMigrator) MigrateSettings(_ context.Context, from int, values map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	m.calls = append(m.calls, from)
	if string(values["mode"]) == `"legacy"` {
		values["mode"] = raw(`"lenient"`)
	}
	if string(values["limit"]) == "35" {
		values["limit"] = raw("17")
	}
	return values, nil
}

func TestMigratorMapsValuesAndTheWalkResumes(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	write(t, w.svc, "t1", modA, map[string]string{"limit": "35", "mode": `"legacy"`})
	write(t, w.svc, "t2", modA, map[string]string{"limit": "10"})

	m := &enumMigrator{}
	next := w.newService()
	report := register(t, next, tightened(), m)
	if len(report.Invalid) != 0 || report.Migrated != 2 {
		t.Fatalf("report = %+v", report)
	}
	if got, _ := next.Handle(modA).Get(tctx("t1"), "mode"); got != "lenient" {
		t.Fatalf("mode = %v", got)
	}
	if got, _ := limitV1.Get(tctx("t1"), next.Handle(modA)); got != 17 {
		t.Fatalf("limit = %d", got)
	}
	// A restart at the same version walks nothing.
	again := &enumMigrator{}
	register(t, w.newService(), tightened(), again)
	if len(again.calls) != 0 {
		t.Fatalf("re-registration re-ran the migrator: %v", again.calls)
	}
}

type failingMigrator struct{}

func (failingMigrator) MigrateSettings(context.Context, int, map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	return nil, errors.New("cannot map")
}

func TestMigratorFailureLeavesValuesAndFlagsThem(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	write(t, w.svc, "t1", modA, map[string]string{"mode": `"legacy"`})
	report := register(t, w.newService(), tightened(), failingMigrator{})
	if len(report.Invalid) != 1 || report.Invalid[0].Key != "mode" {
		t.Fatalf("report = %+v", report)
	}
}

func TestRenamedFromFallsBackThenRetires(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	write(t, w.svc, "t1", modA, map[string]string{"limit": "22"})

	renamed := modulekit.IntSetting("max_items", 18, modulekit.Min(1), modulekit.Max(40),
		modulekit.OnInvalid(modulekit.SettingUseDefault), modulekit.RenamedFrom("limit"))
	v2 := modulekit.Descriptor{ID: modA, SettingsVersion: 2, Settings: []modulekit.SettingDef{renamed.Def(), modeV1.Def(), rateV1.Def()}}
	next := w.newService()
	register(t, next, v2, nil)
	if got, _ := renamed.Get(tctx("t1"), next.Handle(modA)); got != 22 {
		t.Fatalf("fallback to the old key: %d", got)
	}
	if _, err := next.Write(tctx("t1"), "a", modA, map[string]json.RawMessage{"max_items": raw("23")}); err != nil {
		t.Fatal(err)
	}
	view, _ := next.DescribeModule(tctx("t1"), modA)
	if len(view.Orphaned) != 0 {
		t.Fatalf("old key not retired: %v", view.Orphaned)
	}
}

// --- caching, failure, concurrency ---------------------------------------------

func TestCacheInvalidatedOnWriteAndBoundedByTTL(t *testing.T) {
	w := openWorld(t)
	writer, reader := w.svc, w.newService()
	register(t, writer, descV1(modA), nil)
	register(t, reader, descV1(modA), nil)
	clock := time.Now()
	reader.now = func() time.Time { return clock }

	if got, _ := limitV1.Get(tctx("t1"), reader.Handle(modA)); got != 18 {
		t.Fatal("precondition")
	}
	write(t, writer, "t1", modA, map[string]string{"limit": "30"})
	if got, _ := limitV1.Get(tctx("t1"), writer.Handle(modA)); got != 30 {
		t.Fatal("writer served a stale value after its own write")
	}
	if got, _ := limitV1.Get(tctx("t1"), reader.Handle(modA)); got != 18 {
		t.Fatal("reader should still be inside its TTL")
	}
	clock = clock.Add(2 * time.Minute)
	if got, _ := limitV1.Get(tctx("t1"), reader.Handle(modA)); got != 30 {
		t.Fatal("reader served a stale value past its TTL")
	}
}

func TestStoreFailureIsAnErrorNotTheDefault(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	sqlDB, _ := w.db.DB()
	_ = sqlDB.Close()
	if _, err := limitV1.Get(tctx("t1"), w.svc.Handle(modA)); err == nil {
		t.Fatal("unreadable store answered with the default")
	}
}

func TestConcurrentWritesSerialise(t *testing.T) {
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		wg.Go(func() {
			_, err := w.svc.Write(tctx("t1"), fmt.Sprint("w", i), modA, map[string]json.RawMessage{"limit": raw(fmt.Sprint(i + 1))})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("a concurrent writer surfaced an error instead of retrying: %v", err)
		}
	}
	var revs int64
	revs, _ = w.store.Count(tctx("t1"), &Revision{}, modulekit.Where("module_id", modA))
	if revs != 20 {
		t.Fatalf("%d revisions for 20 writes", revs)
	}
}

// TestStaleWriterIsCaught forces the interleaving the revision key exists for
// (PostgreSQL only; SQLite serialises writers before the guard is reached).
// Remove the revision insert in attempt and this fails.
func TestStaleWriterIsCaught(t *testing.T) {
	if !pgtest.Enabled() {
		t.Skip("needs PostgreSQL")
	}
	w := openWorld(t)
	register(t, w.svc, descV1(modA), nil)
	bRead, aDone := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.svc.afterLoad = func(actor string) {
		if actor == "b" {
			once.Do(func() { close(bRead); <-aDone })
		}
	}
	var retried []error
	w.svc.onRetry = func(err error) { retried = append(retried, err) }
	done := make(chan error, 1)
	go func() {
		_, err := w.svc.Write(tctx("t1"), "b", modA, map[string]json.RawMessage{"mode": raw(`"lenient"`)})
		done <- err
	}()
	<-bRead
	write(t, w.svc, "t1", modA, map[string]string{"limit": "12"})
	close(aDone)
	if err := <-done; err != nil {
		t.Fatalf("writer B after retry: %v", err)
	}
	if len(retried) == 0 || !errors.Is(retried[0], ErrConcurrentChange) {
		t.Fatalf("stale attempt not caught: %v", retried)
	}
	if got, _ := limitV1.Get(tctx("t1"), w.svc.Handle(modA)); got != 12 {
		t.Fatalf("writer B's stale attempt lost writer A's value: %d", got)
	}
}

func TestSettingsTablesPassTheScopedModelAudit(t *testing.T) {
	w := openWorld(t)
	findings, err := tenancy.AuditScopedModels(context.Background(), w.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if strings.HasPrefix(f.Table, "module_setting") {
			t.Fatalf("settings table not scoped: %s", f)
		}
	}
}
