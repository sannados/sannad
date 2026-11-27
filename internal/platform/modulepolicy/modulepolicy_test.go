package modulepolicy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/getkayan/kayan/core/tenant"
	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/sannados/sannad/internal/app/migrations"
	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
	"github.com/sannados/sannad/pkg/config"
	"github.com/sannados/sannad/pkg/modulekit"
)

// The fixture graph: consumer C consumes capability X from provider P, and
// extension E subscribes a fail_closed validator to hook H owned by P.
var (
	capX  = modulekit.CapabilityRef{Name: "fixture.x", Version: "v1"}
	hookH = modulekit.HookRef{Name: "fixture.before_write", Version: "v1"}
)

const (
	modP = "com.fixture.provider"
	modC = "com.fixture.consumer"
	modE = "com.fixture.extension"
)

type fixtureCatalog struct{}

func (fixtureCatalog) Modules() []modulekit.Descriptor {
	return []modulekit.Descriptor{
		{ID: modC, Consumes: []modulekit.CapabilityRef{capX}},
		{ID: modE},
		{ID: modP, Provides: []modulekit.CapabilityRef{capX}},
	}
}

func (fixtureCatalog) CapabilityOwner(ref modulekit.CapabilityRef) (string, bool) {
	if ref == capX {
		return modP, true
	}
	return "", false
}

func (fixtureCatalog) Subscriptions() []hooks.SubscriptionInfo {
	return []hooks.SubscriptionInfo{{ModuleID: modE, Hook: hookH, Kind: modulekit.KindValidator,
		Policy: modulekit.FailClosed, Owner: modP}}
}

type recorder struct {
	mu      sync.Mutex
	changes []Change
}

func (r *recorder) audit(_ context.Context, c Change) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changes = append(r.changes, c)
}

func (r *recorder) last(t *testing.T) Change {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.changes) == 0 {
		t.Fatal("no change was audited")
	}
	return r.changes[len(r.changes)-1]
}

// openDB opens the engine under test: PostgreSQL when SANNAD_TEST_POSTGRES_DSN
// is set (a fresh schema per test), SQLite otherwise. The policy store's
// concurrency guard is engine-sensitive, so both must pass.
func openDB(t *testing.T) (*gorm.DB, modulekit.Store) {
	t.Helper()
	dsn := pgtest.Schema(t)
	var dialector gorm.Dialector
	if dsn != "" {
		dialector = postgres.Open(dsn)
	} else {
		dsn = filepath.Join(t.TempDir(), "policy.db")
		dialector = sqlite.Open(dsn + "?_pragma=busy_timeout(5000)")
	}
	db, err := gorm.Open(dialector, storage.GormConfig())
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.RunMigrations(sqlDB, dsn); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterIsolation(db); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterScopedModels(db, &Entry{}, &Revision{}); err != nil {
		t.Fatal(err)
	}
	return db, storage.NewGormStore(db)
}

func newService(t *testing.T, mode config.ModulePolicy) (*Service, *recorder, *gorm.DB) {
	t.Helper()
	db, store := openDB(t)
	rec := &recorder{}
	return New(store, mode, time.Minute, fixtureCatalog{}, rec.audit), rec, db
}

func tctx(id string) context.Context { return tenant.WithTenantID(context.Background(), id) }

func enabled(t *testing.T, s *Service, tenantID, module string) bool {
	t.Helper()
	snap, err := s.Snapshot(tctx(tenantID), tenantID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return snap.ModuleEnabled(module)
}

func TestModeIsTheDefaultForModulesWithoutAnEntry(t *testing.T) {
	open, _, _ := newService(t, config.ModulePolicyAllEnabled)
	if !enabled(t, open, "t1", modP) {
		t.Fatal("all_enabled: module without an entry is disabled")
	}
	explicit, _, _ := newService(t, config.ModulePolicyExplicit)
	if enabled(t, explicit, "t1", modP) {
		t.Fatal("explicit: module without an entry is enabled")
	}
}

func TestDisablingAConsumedProviderIsRefusedAndAudited(t *testing.T) {
	s, rec, _ := newService(t, config.ModulePolicyAllEnabled)
	_, err := s.SetModule(tctx("t1"), "owner-1", modP, false)
	var dep *DependencyError
	if !errors.As(err, &dep) || !errors.Is(err, ErrDependency) {
		t.Fatalf("want DependencyError, got %v", err)
	}
	if len(dep.Violations) != 1 || dep.Violations[0] != (Violation{Consumer: modC, Capability: capX.Key(), Provider: modP}) {
		t.Fatalf("violations = %+v", dep.Violations)
	}
	if !enabled(t, s, "t1", modP) {
		t.Fatal("refused change was applied")
	}
	if got := rec.last(t); got.Err == nil || got.Actor != "owner-1" || got.TenantID != "t1" {
		t.Fatalf("refusal not audited correctly: %+v", got)
	}
}

func TestASetChangeAppliesAtomically(t *testing.T) {
	s, rec, _ := newService(t, config.ModulePolicyExplicit)
	// Enabling the consumer alone is refused in explicit mode.
	if _, err := s.SetModule(tctx("t1"), "o", modC, true); !errors.Is(err, ErrDependency) {
		t.Fatalf("want ErrDependency, got %v", err)
	}
	report, err := s.Replace(tctx("t1"), "o", State{Modules: map[string]bool{modC: true, modP: true}})
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if report.Revision != 1 {
		t.Fatalf("revision = %d, want 1 (refusals do not consume revisions)", report.Revision)
	}
	if !enabled(t, s, "t1", modC) || !enabled(t, s, "t1", modP) {
		t.Fatal("set change not applied")
	}
	if got := rec.last(t); got.Err != nil || got.Report.After.Modules[modC] != true {
		t.Fatalf("commit not audited with after-state: %+v", got)
	}
}

func TestUnknownTargetsAreRefused(t *testing.T) {
	s, _, _ := newService(t, config.ModulePolicyAllEnabled)
	if _, err := s.SetModule(tctx("t1"), "o", "com.not.installed", false); !errors.Is(err, ErrUnknownModule) {
		t.Fatalf("want ErrUnknownModule, got %v", err)
	}
	if _, err := s.SetSubscription(tctx("t1"), "o", modC, hookH.Key(), false); !errors.Is(err, ErrUnknownSubscription) {
		t.Fatalf("want ErrUnknownSubscription for a subscription C does not hold, got %v", err)
	}
}

func TestLosingAValidatorIsReportedNotRefused(t *testing.T) {
	s, _, _ := newService(t, config.ModulePolicyAllEnabled)
	report, err := s.SetModule(tctx("t1"), "o", modE, false)
	if err != nil {
		t.Fatalf("disabling an extension must be allowed: %v", err)
	}
	if len(report.LostSubscribers) != 1 || report.LostSubscribers[0].Subscriber != modE ||
		report.LostSubscribers[0].Policy != modulekit.FailClosed {
		t.Fatalf("lost subscribers = %+v", report.LostSubscribers)
	}
	snap, _ := s.Snapshot(tctx("t1"), "t1")
	if snap.SubscriptionEnabled(modE, hookH.Key()) {
		t.Fatal("subscription of a disabled module reported enabled")
	}
}

// TestPolicyIsTenantIsolated is the adversarial cross-tenant probe: tenant t1's
// rows are invisible to t2 through the service and through the store, and a
// read with no tenant fails rather than returning everyone's rows.
func TestPolicyIsTenantIsolated(t *testing.T) {
	s, _, db := newService(t, config.ModulePolicyAllEnabled)
	if _, err := s.SetModule(tctx("t1"), "o", modE, false); err != nil {
		t.Fatal(err)
	}
	if !enabled(t, s, "t2", modE) {
		t.Fatal("t1's policy reached t2")
	}
	current, err := s.Current(tctx("t2"))
	if err != nil || len(current.Modules) != 0 {
		t.Fatalf("t2 sees %+v (%v)", current, err)
	}
	var rows []Entry
	err = db.WithContext(context.Background()).Find(&rows).Error
	if !errors.Is(err, tenancy.ErrNoTenantContext) || len(rows) != 0 {
		t.Fatalf("unscoped read: err=%v rows=%d", err, len(rows))
	}
	// Asking for another tenant's snapshot under your own tenant is refused.
	if _, err := s.Snapshot(tctx("t2"), "t1"); !errors.Is(err, ErrNeedsTenant) {
		t.Fatalf("cross-tenant snapshot: %v", err)
	}
}

// A write under a system context would lift isolation from the delete that
// replaces a tenant's rows. It must be refused, and other tenants' rows must
// survive.
func TestSystemContextWritesAreRefused(t *testing.T) {
	s, _, _ := newService(t, config.ModulePolicyAllEnabled)
	if _, err := s.SetModule(tctx("t1"), "o", modE, false); err != nil {
		t.Fatal(err)
	}
	sys := modulekit.WithSystemContext(tctx("t2"))
	if _, err := s.Replace(sys, "o", State{Modules: map[string]bool{}}); !errors.Is(err, ErrNeedsTenant) {
		t.Fatalf("system-context write: %v", err)
	}
	if _, err := s.Snapshot(sys, "t2"); !errors.Is(err, ErrNeedsTenant) {
		t.Fatalf("system-context snapshot: %v", err)
	}
	if enabled(t, s, "t1", modE) {
		t.Fatal("t1's row was lost")
	}
}

// TestCacheIsInvalidatedOnWriteAndBoundedByTTL: the writing process sees its
// change at once; another process sees it within the TTL.
func TestCacheIsInvalidatedOnWriteAndBoundedByTTL(t *testing.T) {
	_, store := openDB(t)
	writer := New(store, config.ModulePolicyAllEnabled, time.Minute, fixtureCatalog{}, nil)
	reader := New(store, config.ModulePolicyAllEnabled, time.Minute, fixtureCatalog{}, nil)
	clock := time.Now()
	reader.now = func() time.Time { return clock }

	if !enabled(t, writer, "t1", modE) || !enabled(t, reader, "t1", modE) {
		t.Fatal("precondition")
	}
	if _, err := writer.SetModule(tctx("t1"), "o", modE, false); err != nil {
		t.Fatal(err)
	}
	if enabled(t, writer, "t1", modE) {
		t.Fatal("writer served its stale cache after its own write")
	}
	if !enabled(t, reader, "t1", modE) {
		t.Fatal("reader should still be inside its TTL")
	}
	clock = clock.Add(2 * time.Minute)
	if enabled(t, reader, "t1", modE) {
		t.Fatal("reader served a stale policy past its TTL")
	}
}

func TestStoreFailureRefusesRatherThanEnables(t *testing.T) {
	db, store := openDB(t)
	s := New(store, config.ModulePolicyAllEnabled, time.Minute, fixtureCatalog{}, nil)
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := s.Snapshot(tctx("t1"), "t1"); err == nil {
		t.Fatal("unreadable policy store produced a snapshot")
	}
}

// TestConcurrentWritesCannotCombineIntoABrokenState is the classic race: with
// C disabled and P enabled, "disable P" and "enable C" are each valid, and
// together they leave C consuming from a disabled P. Whatever interleaving
// the engine picks, the committed state must never be that.
func TestConcurrentWritesCannotCombineIntoABrokenState(t *testing.T) {
	s, _, _ := newService(t, config.ModulePolicyAllEnabled)
	kinds := map[string]int{}
	var retryMu sync.Mutex
	retries := map[string]int{}
	s.onRetry = func(err error) {
		retryMu.Lock()
		defer retryMu.Unlock()
		retries[err.Error()]++
	}
	// 40 rounds: on PostgreSQL the revision-key guard is what catches the
	// interleaving where the loser's delete runs after the winner commits, and
	// with 15 rounds removing that guard was caught only one run in three.
	for round := range 40 {
		tid := fmt.Sprintf("race-%02d", round)
		if _, err := s.Replace(tctx(tid), "o", State{Modules: map[string]bool{modC: false, modP: true}}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, 2)
		for i, op := range []func() error{
			func() error { _, err := s.SetModule(tctx(tid), "a", modP, false); return err },
			func() error { _, err := s.SetModule(tctx(tid), "b", modC, true); return err },
		} {
			wg.Go(func() {
				<-start
				errs[i] = op()
			})
		}
		close(start)
		wg.Wait()
		if errs[0] == nil && errs[1] == nil {
			t.Fatalf("round %d: both conflicting changes committed", round)
		}
		for _, err := range errs {
			switch {
			case err == nil:
			case errors.Is(err, ErrDependency):
				kinds["dependency"]++
			case errors.Is(err, ErrConcurrentChange):
				kinds["concurrent"]++
			default:
				kinds["engine: "+err.Error()]++
			}
		}

		s.invalidate(tid)
		snap, err := s.Snapshot(tctx(tid), tid)
		if err != nil {
			t.Fatal(err)
		}
		if snap.ModuleEnabled(modC) && !snap.ModuleEnabled(modP) {
			t.Fatalf("round %d: committed C enabled with P disabled", round)
		}
	}
	t.Logf("engine=%s refusal kinds across rounds: %v", engineName(), kinds)
	t.Logf("engine=%s errors that triggered a retry: %v", engineName(), retries)
	for kind := range kinds {
		if kind != "dependency" && kind != "concurrent" {
			// Found by this test: before writes retried, the loser of the race
			// surfaced SQLITE_BUSY, which the admin API would report as a 500.
			t.Fatalf("a losing writer saw an engine error instead of a refusal: %s", kind)
		}
	}
}

func TestPolicyTablesPassTheScopedModelAudit(t *testing.T) {
	db, _ := openDB(t)
	findings, err := tenancy.AuditScopedModels(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Table == "module_policies" || f.Table == "module_policy_revisions" {
			t.Fatalf("policy table not scoped: %s", f)
		}
	}
}

func engineName() string {
	if pgtest.Enabled() {
		return "postgres"
	}
	return "sqlite"
}

// TestStaleWriterCannotCommit forces the interleaving the revision key exists
// for: writer B reads, writer A commits a change, then B writes a state it
// validated against what it read. On PostgreSQL (READ COMMITTED) B's delete
// runs after A's commit and its own rows may not collide with A's, so without
// the (tenant, revision) key B commits a dependency-broken state. With it, B's
// first attempt fails with ErrConcurrentChange and its retry is refused on
// the dependency. Remove the revision insert and this fails every time.
//
// PostgreSQL only: SQLite serialises the two writers on its database lock
// before the guard is reached, so the interleaving cannot be produced there.
func TestStaleWriterCannotCommit(t *testing.T) {
	if !pgtest.Enabled() {
		t.Skip("needs PostgreSQL: SQLite cannot produce this interleaving")
	}
	s, _, _ := newService(t, config.ModulePolicyAllEnabled)
	if _, err := s.Replace(tctx("t1"), "o", State{Modules: map[string]bool{modC: false, modP: true}}); err != nil {
		t.Fatal(err)
	}
	bRead := make(chan struct{})
	aDone := make(chan struct{})
	var once sync.Once
	s.afterLoad = func(actor string) {
		if actor != "b" {
			return
		}
		once.Do(func() {
			close(bRead)
			<-aDone
		})
	}
	var retried []error
	s.onRetry = func(err error) { retried = append(retried, err) }

	bErr := make(chan error, 1)
	go func() {
		_, err := s.SetModule(tctx("t1"), "b", modC, true)
		bErr <- err
	}()
	<-bRead
	if _, err := s.SetModule(tctx("t1"), "a", modP, false); err != nil {
		t.Fatalf("writer A: %v", err)
	}
	close(aDone)

	err := <-bErr
	if !errors.Is(err, ErrDependency) {
		t.Fatalf("writer B: want a dependency refusal after retry, got %v", err)
	}
	if len(retried) == 0 || !errors.Is(retried[0], ErrConcurrentChange) {
		t.Fatalf("writer B's stale attempt was not caught as a concurrent change: %v", retried)
	}
	s.invalidate("t1")
	snap, _ := s.Snapshot(tctx("t1"), "t1")
	if snap.ModuleEnabled(modC) && !snap.ModuleEnabled(modP) {
		t.Fatal("stale writer committed C enabled with P disabled")
	}
}
