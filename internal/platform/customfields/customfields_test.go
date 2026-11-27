package customfields

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkayan/kayan/core/tenant"
	"gorm.io/gorm"

	"github.com/sannados/sannad/internal/app/migrations"
	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
	"github.com/sannados/sannad/pkg/modulekit"
)

const modID = "com.fixture.people"

// Person is the fixture Extensible model.
type Person struct {
	TenantID   string `gorm:"primaryKey"`
	ID         string `gorm:"primaryKey"`
	Name       string
	Extensions modulekit.Extensions
}

func (p *Person) GetTenantID() string   { return p.TenantID }
func (p *Person) SetTenantID(id string) { p.TenantID = id }
func (Person) TableName() string        { return "cf_people" }
func (Person) EntityType() string       { return "person" }

type world struct {
	db     *gorm.DB
	store  *storage.GormStore
	svc    *Service
	clock  *clock
	mu     sync.Mutex
	events []Event
}

func descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{ID: modID, Storage: modulekit.StorageKernel,
		Extends: []modulekit.ExtensibleType{{Name: "person", Description: "A person", MaxFields: 5}}}
}

func openWorld(t *testing.T) *world {
	t.Helper()
	dialector, dsn := pgtest.Dialector(t, "customfields.db")
	db, err := gorm.Open(dialector, storage.GormConfig())
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.RunMigrations(sqlDB, dsn); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS cf_people (
		tenant_id TEXT NOT NULL, id TEXT NOT NULL, name TEXT NOT NULL DEFAULT '',
		extensions TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (tenant_id, id))`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS cf_tagged (
		tenant_id TEXT NOT NULL, id TEXT NOT NULL,
		extensions TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (tenant_id, id))`).Error; err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterIsolation(db); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterScopedModels(db, &Field{}, &Revision{}, &Person{}, &PersonView{}, &PersonRaw{}, &Tagged{}); err != nil {
		t.Fatal(err)
	}
	w := &world{db: db, clock: &clock{t: time.Now().UTC()}}
	w.store, w.svc = w.process(t)
	return w
}

const testTTL = time.Minute

// process is one kernel process over the shared database: its own store and
// its own definitions cache, on the world's clock.
func (w *world) process(t *testing.T) (*storage.GormStore, *Service) {
	t.Helper()
	store := storage.NewGormStore(w.db)
	svc := New(Config{Store: store, Tables: store, Shape: store, TTL: testTTL,
		Audit: func(_ context.Context, e Event) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.events = append(w.events, e)
		}})
	svc.now = w.clock.Now
	store.SetExtensionPolicy(svc)
	if err := svc.Register(descriptor(), []any{&Person{}}, nil); err != nil {
		t.Fatal(err)
	}
	return store, svc
}

// clock is the processes' shared injectable clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// purgeAndFree purges key, then passes the quarantine and purges again so
// the key is freed. It returns the rows the first pass changed.
func (w *world) purgeAndFree(t *testing.T, ctx context.Context, svc *Service, module, entityType, key string) int {
	t.Helper()
	first, err := svc.Purge(ctx, "admin", module, entityType, key)
	if err != nil {
		t.Fatalf("purge %s: %v", key, err)
	}
	if first.Freed || first.FreeAfter == nil {
		t.Fatalf("purge %s freed the key inside the quarantine: %+v", key, first)
	}
	w.clock.Advance(2*testTTL + time.Second)
	second, err := svc.Purge(ctx, "admin", module, entityType, key)
	if err != nil || !second.Freed {
		t.Fatalf("purge %s after the quarantine: %+v %v", key, second, err)
	}
	return first.Rows
}

func tctx(id string) context.Context { return tenant.WithTenantID(context.Background(), id) }

func yes() *bool { v := true; return &v }
func no() *bool  { v := false; return &v }

func label(s string) modulekit.LocalizedText { return modulekit.LocalizedText{"en": s, "ar": s} }

func (w *world) put(t *testing.T, ctx context.Context, key string, in FieldInput) {
	t.Helper()
	if in.Label == nil {
		in.Label = label(key)
	}
	if in.PersonalData == nil {
		in.PersonalData = no()
	}
	if _, err := w.svc.Put(ctx, "admin", modID, "person", key, in); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func ext(t *testing.T, values map[string]any) modulekit.Extensions {
	t.Helper()
	e, err := modulekit.NewExtensions(values)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (w *world) get(t *testing.T, ctx context.Context, id string) Person {
	t.Helper()
	var p Person
	if err := w.store.First(ctx, &p, modulekit.Where("id", id)); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return p
}

func rawBlob(t *testing.T, w *world, tenantID, id string) map[string]any {
	t.Helper()
	var row struct{ Extensions string }
	// Unfiltered by the adapter: what is really stored. Scoped by the callback.
	if err := w.db.WithContext(tctx(tenantID)).Model(&Person{}).Select("extensions").
		Where("id = ?", id).Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	m, err := modulekit.Extensions(row.Extensions).Map()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}

func TestCreateIsValidatedAndProblemsNeverNameValues(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "national_id", FieldInput{Type: modulekit.SettingString, Required: true,
		Constraints: modulekit.SettingConstraints{Pattern: `^[0-9]{14}$`}, PersonalData: yes()})
	w.put(t, ctx, "credits", FieldInput{Type: modulekit.SettingInt, Constraints: modulekit.SettingConstraints{Min: "0", Max: "40"}})

	err := w.store.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{
		"national_id": "SECRET-VALUE-123", "credits": 99, "nickname": "x"})})
	if !errors.Is(err, modulekit.ErrExtensionValue) {
		t.Fatalf("want ErrExtensionValue, got %v", err)
	}
	for _, want := range []string{"national_id", "credits", "nickname"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "SECRET-VALUE-123") || strings.Contains(err.Error(), "99") {
		t.Fatalf("error discloses a value: %v", err)
	}

	err = w.store.Create(ctx, &Person{ID: "p2", Extensions: ext(t, map[string]any{"credits": 3})})
	if !errors.Is(err, modulekit.ErrExtensionValue) || !strings.Contains(err.Error(), "national_id: required") {
		t.Fatalf("missing required field: want refusal, got %v", err)
	}
	if err := w.store.Create(ctx, &Person{ID: "p3", Extensions: ext(t, map[string]any{"national_id": "29001011234567"})}); err != nil {
		t.Fatalf("valid create: %v", err)
	}
}

// Negative control for the adapter's validation: without the policy wired,
// the same invalid write goes through.
func TestCreateWithoutPolicyIsNotValidated(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "credits", FieldInput{Type: modulekit.SettingInt})
	bare := storage.NewGormStore(w.db)
	if err := bare.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{"credits": "lots"})}); err != nil {
		t.Fatalf("control: the unwired store should not validate: %v", err)
	}
	if err := w.store.Create(ctx, &Person{ID: "p2", Extensions: ext(t, map[string]any{"credits": "lots"})}); !errors.Is(err, modulekit.ErrExtensionValue) {
		t.Fatalf("wired store must refuse: %v", err)
	}
}

func TestDeletedFieldIsHiddenKeptAcrossUpdatesExportedAndRestorable(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "sponsor", FieldInput{Type: modulekit.SettingString})
	w.put(t, ctx, "cohort", FieldInput{Type: modulekit.SettingString})
	if err := w.store.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{"sponsor": "acme", "cohort": "2026"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, "admin", modID, "person", "sponsor"); err != nil {
		t.Fatal(err)
	}
	p := w.get(t, ctx, "p1")
	if _, ok, _ := modulekit.Ext[string](p.Extensions, "sponsor"); ok {
		t.Fatalf("deleted field visible on read: %s", p.Extensions)
	}
	// The module rewrites the entity it loaded (which lacks the hidden value).
	next, _ := p.Extensions.With("cohort", "2027")
	if err := w.store.Update(ctx, &Person{}, map[string]any{"extensions": next}, modulekit.Where("id", "p1")); err != nil {
		t.Fatal(err)
	}
	if got := rawBlob(t, w, "t1", "p1"); got["sponsor"] != `"acme"` || got["cohort"] != `"2027"` {
		t.Fatalf("hidden value not carried forward: %v", got)
	}
	// Writing the deleted key is refused.
	bad, _ := next.With("sponsor", "other")
	if err := w.store.Update(ctx, &Person{}, map[string]any{"extensions": bad}, modulekit.Where("id", "p1")); !errors.Is(err, modulekit.ErrExtensionValue) {
		t.Fatalf("write of a deleted key: want refusal, got %v", err)
	}
	// Export sees hidden values.
	var exported Person
	if err := w.store.First(modulekit.IncludeHiddenFields(ctx), &exported, modulekit.Where("id", "p1")); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := modulekit.Ext[string](exported.Extensions, "sponsor"); !ok || v != "acme" {
		t.Fatalf("export lacks the hidden value: %s", exported.Extensions)
	}
	// Restore brings it back.
	if _, err := w.svc.Restore(ctx, "admin", modID, "person", "sponsor"); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := modulekit.Ext[string](w.get(t, ctx, "p1").Extensions, "sponsor"); !ok || v != "acme" {
		t.Fatal("restore did not bring the value back")
	}
}

func TestReusedKeyNeverResurrectsValues(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "guardian_phone", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	if err := w.store.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{"guardian_phone": "0100"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, "admin", modID, "person", "guardian_phone"); err != nil {
		t.Fatal(err)
	}
	_, err := w.svc.Put(ctx, "admin", modID, "person", "guardian_phone",
		FieldInput{Type: modulekit.SettingString, Label: label("x"), PersonalData: yes()})
	if !errors.Is(err, ErrFieldKeyPending) {
		t.Fatalf("reuse before purge: want ErrFieldKeyPending, got %v", err)
	}
	res, err := w.svc.Purge(ctx, "admin", modID, "person", "guardian_phone")
	if err != nil || res.Rows != 1 || res.Freed {
		t.Fatalf("purge: %+v %v", res, err)
	}
	if _, ok := rawBlob(t, w, "t1", "p1")["guardian_phone"]; ok {
		t.Fatal("purge left the value in the row")
	}
	// Quarantined: the values are gone but the key is not yet free.
	if _, err := w.svc.Put(ctx, "admin", modID, "person", "guardian_phone",
		FieldInput{Type: modulekit.SettingString, Label: label("x"), PersonalData: yes()}); !errors.Is(err, ErrFieldKeyPending) {
		t.Fatalf("reuse inside the quarantine: want ErrFieldKeyPending, got %v", err)
	}
	w.clock.Advance(2*testTTL + time.Second)
	if res, err := w.svc.Purge(ctx, "admin", modID, "person", "guardian_phone"); err != nil || !res.Freed {
		t.Fatalf("purge after the quarantine: %+v %v", res, err)
	}
	w.put(t, ctx, "guardian_phone", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	if _, ok, _ := modulekit.Ext[string](w.get(t, ctx, "p1").Extensions, "guardian_phone"); ok {
		t.Fatal("a reused key resurrected the purged value")
	}
}

func TestRequiredIsEnforcedOnCreateAndOnClearingOnly(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "note", FieldInput{Type: modulekit.SettingString})
	for _, id := range []string{"has", "lacks"} {
		values := map[string]any{"note": "n"}
		if err := w.store.Create(ctx, &Person{ID: id, Extensions: ext(t, values)}); err != nil {
			t.Fatal(err)
		}
	}
	// "has" gets the soon-required field before it becomes required.
	w.put(t, ctx, "level", FieldInput{Type: modulekit.SettingInt})
	if err := w.store.Update(ctx, &Person{}, map[string]any{"extensions": ext(t, map[string]any{"note": "n", "level": 2})}, modulekit.Where("id", "has")); err != nil {
		t.Fatal(err)
	}
	w.put(t, ctx, "level", FieldInput{Type: modulekit.SettingInt, Required: true})

	// An entity that never had it may still be written without it.
	if err := w.store.Update(ctx, &Person{}, map[string]any{"extensions": ext(t, map[string]any{"note": "m"})}, modulekit.Where("id", "lacks")); err != nil {
		t.Fatalf("entity lacking a newly required field must stay writable: %v", err)
	}
	// One that has it cannot clear it.
	err := w.store.Update(ctx, &Person{}, map[string]any{"extensions": ext(t, map[string]any{"note": "m"})}, modulekit.Where("id", "has"))
	if !errors.Is(err, modulekit.ErrExtensionValue) || !strings.Contains(err.Error(), "cannot be cleared") {
		t.Fatalf("clearing a required field: want refusal, got %v", err)
	}
	page, err := w.svc.Missing(ctx, modID, "person", "level", "", 10)
	if err != nil || len(page.IDs) != 1 || page.IDs[0] != "lacks" {
		t.Fatalf("missing listing: %+v %v", page, err)
	}
	stats, err := w.svc.Stats(ctx, modID, "person")
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range stats {
		if st.Key == "level" && st.Missing != 1 {
			t.Fatalf("stats: %+v", stats)
		}
	}
	// Backfill fills the missing one only.
	res, err := w.svc.Put(ctx, "admin", modID, "person", "level", FieldInput{Type: modulekit.SettingInt, Required: true,
		Label: label("level"), PersonalData: no(), Backfill: []byte("1")})
	if err != nil || res.Backfilled != 1 {
		t.Fatalf("backfill: %+v %v", res, err)
	}
	if got := rawBlob(t, w, "t1", "has"); got["level"] != "2" {
		t.Fatalf("backfill overwrote an existing value: %v", got)
	}
}

func TestErasePersonalFieldsRemovesLiveAndHidden(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "phone", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	w.put(t, ctx, "old_id", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	w.put(t, ctx, "cohort", FieldInput{Type: modulekit.SettingString})
	if err := w.store.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{"phone": "1", "old_id": "2", "cohort": "c"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, "admin", modID, "person", "old_id"); err != nil {
		t.Fatal(err)
	}
	if err := w.store.Update(ctx, &Person{}, map[string]any{"extensions": modulekit.ErasePersonalFields}, modulekit.Where("id", "p1")); err != nil {
		t.Fatal(err)
	}
	got := rawBlob(t, w, "t1", "p1")
	if _, ok := got["phone"]; ok {
		t.Fatalf("live personal field survived erasure: %v", got)
	}
	if _, ok := got["old_id"]; ok {
		t.Fatalf("hidden personal field survived erasure: %v", got)
	}
	if got["cohort"] != `"c"` {
		t.Fatalf("non-personal field removed: %v", got)
	}
}

func TestDefinitionRules(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "flag", FieldInput{Type: modulekit.SettingBool, PersonalData: yes()})
	cases := map[string]struct {
		key string
		in  FieldInput
		err error
	}{
		"personal_data undeclared":  {"x1", FieldInput{Type: modulekit.SettingBool, Label: label("x")}, ErrInvalidDefinition},
		"no label":                  {"x2", FieldInput{Type: modulekit.SettingBool, PersonalData: no()}, ErrInvalidDefinition},
		"credential key":            {"api_key", FieldInput{Type: modulekit.SettingString, Label: label("x"), PersonalData: no()}, ErrInvalidDefinition},
		"type change":               {"flag", FieldInput{Type: modulekit.SettingString, Label: label("x"), PersonalData: yes()}, ErrTypeChange},
		"personal downgrade":        {"flag", FieldInput{Type: modulekit.SettingBool, Label: label("x"), PersonalData: no()}, ErrPersonalDataDowngrade},
		"backfill without required": {"x3", FieldInput{Type: modulekit.SettingInt, Label: label("x"), PersonalData: no(), Backfill: []byte("1")}, ErrInvalidDefinition},
	}
	for name, c := range cases {
		if _, err := w.svc.Put(ctx, "admin", modID, "person", c.key, c.in); !errors.Is(err, c.err) {
			t.Errorf("%s: want %v, got %v", name, c.err, err)
		}
	}
	for i := 0; i < 4; i++ {
		w.put(t, ctx, "f"+string(rune('a'+i)), FieldInput{Type: modulekit.SettingBool})
	}
	if _, err := w.svc.Put(ctx, "admin", modID, "person", "overflow", FieldInput{Type: modulekit.SettingBool, Label: label("x"), PersonalData: no()}); !errors.Is(err, ErrTooManyFields) {
		t.Fatalf("MaxFields: %v", err)
	}
	// A deleted, unpurged field still counts.
	if _, err := w.svc.Delete(ctx, "admin", modID, "person", "fa"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Put(ctx, "admin", modID, "person", "overflow", FieldInput{Type: modulekit.SettingBool, Label: label("x"), PersonalData: no()}); !errors.Is(err, ErrTooManyFields) {
		t.Fatalf("MaxFields must count deleted fields: %v", err)
	}
	if _, err := w.svc.Purge(ctx, "admin", modID, "person", "flag"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("purge of a live field: %v", err)
	}
	if _, err := w.svc.Restore(ctx, "admin", modID, "person", "flag"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("restore of a live field: %v", err)
	}
}

func TestDefinitionsAreTenantScoped(t *testing.T) {
	w := openWorld(t)
	w.put(t, tctx("t1"), "only_t1", FieldInput{Type: modulekit.SettingString})
	err := w.store.Create(tctx("t2"), &Person{ID: "p1", Extensions: ext(t, map[string]any{"only_t1": "x"})})
	if !errors.Is(err, modulekit.ErrExtensionValue) {
		t.Fatalf("t2 wrote a field only t1 defined: %v", err)
	}
	views, err := w.svc.Types(tctx("t2"))
	if err != nil || len(views) != 1 || len(views[0].Fields) != 0 {
		t.Fatalf("t2 sees t1's definitions: %+v %v", views, err)
	}
}

func TestFilteringByCustomField(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "code", FieldInput{Type: modulekit.SettingString})
	w.put(t, ctx, "credits", FieldInput{Type: modulekit.SettingInt})
	w.put(t, ctx, "born", FieldInput{Type: modulekit.FieldDate})
	w.put(t, ctx, "active", FieldInput{Type: modulekit.SettingBool})
	w.put(t, ctx, "fee", FieldInput{Type: modulekit.SettingDecimal, Constraints: modulekit.SettingConstraints{Scale: new(int)}})
	rows := []Person{
		{ID: "a", Extensions: ext(t, map[string]any{"code": "x", "credits": 5, "born": "2001-02-03", "active": true})},
		{ID: "b", Extensions: ext(t, map[string]any{"code": "y", "credits": 12, "born": "1999-12-31", "active": false})},
		{ID: "c", Extensions: ext(t, map[string]any{"code": "x", "credits": 20})},
	}
	for i := range rows {
		if err := w.store.Create(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	// Another tenant's matching row must not appear, and another tenant holding a
	// non-integer under the same key must not break the int cast (PostgreSQL
	// does not promise to apply the tenant predicate first).
	w.put(t, tctx("t2"), "code", FieldInput{Type: modulekit.SettingString})
	w.put(t, tctx("t2"), "credits", FieldInput{Type: modulekit.SettingString})
	if err := w.store.Create(tctx("t2"), &Person{ID: "z", Extensions: ext(t, map[string]any{"code": "x", "credits": "abc"})}); err != nil {
		t.Fatal(err)
	}
	ids := func(conds ...modulekit.Condition) string {
		t.Helper()
		var out []Person
		if err := w.store.Find(ctx, &out, conds...); err != nil {
			t.Fatalf("find %v: %v", conds, err)
		}
		var s []string
		for _, p := range out {
			s = append(s, p.ID)
		}
		sortStrings(s)
		return strings.Join(s, ",")
	}
	checks := map[string]struct {
		conds []modulekit.Condition
		want  string
	}{
		"string eq":  {[]modulekit.Condition{modulekit.Where(modulekit.ExtField("code"), "x")}, "a,c"},
		"string in":  {[]modulekit.Condition{modulekit.In(modulekit.ExtField("code"), []string{"y"})}, "b"},
		"int range":  {[]modulekit.Condition{modulekit.Compare(modulekit.ExtField("credits"), modulekit.OpGreaterEqual, 10)}, "b,c"},
		"date range": {[]modulekit.Condition{modulekit.Compare(modulekit.ExtField("born"), modulekit.OpLessThan, "2000-01-01")}, "b"},
		"bool eq":    {[]modulekit.Condition{modulekit.Where(modulekit.ExtField("active"), true)}, "a"},
		"combined":   {[]modulekit.Condition{modulekit.Where(modulekit.ExtField("code"), "x"), modulekit.Compare(modulekit.ExtField("credits"), modulekit.OpLessThan, 10)}, "a"},
	}
	for name, c := range checks {
		if got := ids(c.conds...); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	var out []Person
	if err := w.store.Find(ctx, &out, modulekit.Compare(modulekit.ExtField("fee"), modulekit.OpGreaterThan, "1")); !errors.Is(err, modulekit.ErrUnsupportedOperator) {
		t.Errorf("decimal range: want ErrUnsupportedOperator, got %v", err)
	}
	if err := w.store.Find(ctx, &out, modulekit.Where(modulekit.ExtField("nope"), "x")); !errors.Is(err, modulekit.ErrUnknownExtension) {
		t.Errorf("unknown key: want ErrUnknownExtension, got %v", err)
	}
	if _, err := w.svc.Delete(ctx, "admin", modID, "person", "code"); err != nil {
		t.Fatal(err)
	}
	if err := w.store.Find(ctx, &out, modulekit.Where(modulekit.ExtField("code"), "x")); !errors.Is(err, modulekit.ErrUnknownExtension) {
		t.Errorf("filter on a deleted field's hidden values: want ErrUnknownExtension, got %v", err)
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// ownModule is a Storage: own fixture whose purger can be made to fail.
type ownModule struct {
	fail   bool
	purged []string
}

func (m *ownModule) PurgeCustomField(_ context.Context, entityType, key string) error {
	if m.fail {
		return errors.New("own store unavailable")
	}
	m.purged = append(m.purged, entityType+"."+key)
	return nil
}

func TestPurgeStatesAndOwnStoragePurger(t *testing.T) {
	w := openWorld(t)
	own := &ownModule{fail: true}
	desc := modulekit.Descriptor{ID: "com.fixture.own", Storage: modulekit.StorageOwn,
		Extends: []modulekit.ExtensibleType{{Name: "thing", MaxFields: 3}}}
	if err := w.svc.Register(desc, nil, own); err != nil {
		t.Fatal(err)
	}
	ctx := tctx("t1")
	if _, err := w.svc.Put(ctx, "admin", desc.ID, "thing", "tag", FieldInput{Type: modulekit.SettingString, Label: label("t"), PersonalData: no()}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, "admin", desc.ID, "thing", "tag"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Purge(ctx, "admin", desc.ID, "thing", "tag"); err == nil {
		t.Fatal("purge with a failing purger must fail")
	}
	// Now purging: restore refused, key still pending, purge resumes.
	if _, err := w.svc.Restore(ctx, "admin", desc.ID, "thing", "tag"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("restore while purging: %v", err)
	}
	if _, err := w.svc.Put(ctx, "admin", desc.ID, "thing", "tag", FieldInput{Type: modulekit.SettingString, Label: label("t"), PersonalData: no()}); !errors.Is(err, ErrFieldKeyPending) {
		t.Fatalf("reuse while purging: %v", err)
	}
	own.fail = false
	w.purgeAndFree(t, ctx, w.svc, desc.ID, "thing", "tag")
	// Called again after the quarantine: the purger must be idempotent.
	if len(own.purged) != 2 {
		t.Fatalf("purger calls: %v", own.purged)
	}
	if _, err := w.svc.Put(ctx, "admin", desc.ID, "thing", "tag", FieldInput{Type: modulekit.SettingString, Label: label("t"), PersonalData: no()}); err != nil {
		t.Fatalf("reuse after purge: %v", err)
	}
}

func TestRegistrationRefusesMismatches(t *testing.T) {
	w := openWorld(t)
	cases := map[string]struct {
		desc   modulekit.Descriptor
		models []any
		module any
	}{
		"undeclared type": {modulekit.Descriptor{ID: "m1", Storage: modulekit.StorageKernel}, []any{&Person{}}, nil},
		"declared type without model": {modulekit.Descriptor{ID: "m2", Storage: modulekit.StorageKernel,
			Extends: []modulekit.ExtensibleType{{Name: "person", MaxFields: 1}, {Name: "ghost", MaxFields: 1}}}, []any{&Person{}}, nil},
		"no MaxFields": {modulekit.Descriptor{ID: "m3", Storage: modulekit.StorageKernel,
			Extends: []modulekit.ExtensibleType{{Name: "person"}}}, []any{&Person{}}, nil},
		"storage none": {modulekit.Descriptor{ID: "m4", Storage: modulekit.StorageNone,
			Extends: []modulekit.ExtensibleType{{Name: "person", MaxFields: 1}}}, nil, nil},
		"own without purger": {modulekit.Descriptor{ID: "m5", Storage: modulekit.StorageOwn,
			Extends: []modulekit.ExtensibleType{{Name: "person", MaxFields: 1}}}, nil, struct{}{}},
	}
	for name, c := range cases {
		if err := w.svc.Register(c.desc, c.models, c.module); !errors.Is(err, modulekit.ErrInvalidExtensible) {
			t.Errorf("%s: want ErrInvalidExtensible, got %v", name, err)
		}
	}
}
