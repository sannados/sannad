package customfields

import (
	"errors"
	"testing"
	"time"

	"github.com/sannados/sannad/pkg/modulekit"
)

// PersonView is a second struct over Person's table, which the service does
// not know: protection is keyed by table, so it is held to the same rules.
type PersonView struct {
	TenantID   string `gorm:"primaryKey"`
	ID         string `gorm:"primaryKey"`
	Extensions modulekit.Extensions
}

func (p *PersonView) GetTenantID() string   { return p.TenantID }
func (p *PersonView) SetTenantID(id string) { p.TenantID = id }
func (PersonView) TableName() string        { return "cf_people" }

// PersonRaw maps the extensions column as a plain string.
type PersonRaw struct {
	TenantID string `gorm:"primaryKey"`
	ID       string `gorm:"primaryKey"`
	Blob     string `gorm:"column:extensions"`
}

func (p *PersonRaw) GetTenantID() string   { return p.TenantID }
func (p *PersonRaw) SetTenantID(id string) { p.TenantID = id }
func (PersonRaw) TableName() string        { return "cf_people" }

// TestStaleProcessCannotResurrectAPurgedValue: process B cached the
// definitions while the field was live and writes its key after A's first
// purge pass. The quarantine keeps the key reserved past B's cache, and the
// pass after it removes B's write, so a new field under the key starts empty.
// Negative control: free the key on the first pass (quarantine 0) and the new
// field shows B's value.
func TestStaleProcessCannotResurrectAPurgedValue(t *testing.T) {
	w := openWorld(t)
	storeB, _ := w.process(t)
	ctx := tctx("t1")
	w.put(t, ctx, "guardian_phone", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	// B caches the definitions: the field is live.
	if err := storeB.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{"guardian_phone": "0100"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, "admin", modID, "person", "guardian_phone"); err != nil {
		t.Fatal(err)
	}
	first, err := w.svc.Purge(ctx, "admin", modID, "person", "guardian_phone")
	if err != nil || first.Freed {
		t.Fatalf("first purge: %+v %v", first, err)
	}
	// B, still inside its TTL, accepts the key as live.
	if err := storeB.Create(ctx, &Person{ID: "p2", Extensions: ext(t, map[string]any{"guardian_phone": "0199"})}); err != nil {
		t.Fatalf("the stale process was expected to accept the write: %v", err)
	}
	w.clock.Advance(2*testTTL + time.Second)
	if res, err := w.svc.Purge(ctx, "admin", modID, "person", "guardian_phone"); err != nil || !res.Freed || res.Rows != 1 {
		t.Fatalf("purge after the quarantine: %+v %v", res, err)
	}
	// B's cache has expired too: it now refuses the key until it is reused.
	w.put(t, ctx, "guardian_phone", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	for _, id := range []string{"p1", "p2"} {
		if _, ok, _ := modulekit.Ext[string](w.get(t, ctx, id).Extensions, "guardian_phone"); ok {
			t.Fatalf("%s: a reused key shows a purged value", id)
		}
	}
}

// TestErasureIgnoresAStaleCache: process B cached the definitions while a
// field was not personal; A then marks it personal (false to true is
// allowed). B's erasure must still remove the value. Negative control: make
// the adapter's ErasePersonal use the cache and this fails.
func TestErasureIgnoresAStaleCache(t *testing.T) {
	w := openWorld(t)
	storeB, _ := w.process(t)
	ctx := tctx("t1")
	w.put(t, ctx, "cohort", FieldInput{Type: modulekit.SettingString})
	w.put(t, ctx, "phone", FieldInput{Type: modulekit.SettingString})
	if err := storeB.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{"cohort": "a", "phone": "0100"})}); err != nil {
		t.Fatal(err) // B caches: phone is not personal
	}
	w.put(t, ctx, "phone", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	if err := storeB.Update(ctx, &Person{}, map[string]any{"extensions": modulekit.ErasePersonalFields}, modulekit.Where("id", "p1")); err != nil {
		t.Fatal(err)
	}
	got := rawBlob(t, w, "t1", "p1")
	if _, ok := got["phone"]; ok {
		t.Fatalf("erasure through a stale cache left a personal value: %v", got)
	}
	if got["cohort"] != `"a"` {
		t.Fatalf("erasure removed a non-personal field: %v", got)
	}
}

// TestErasureRemovesUnownedKeys: a key no definition owns is erased too.
func TestErasureRemovesUnownedKeys(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	// Written around the adapter, as a pre-existing row might be.
	if err := w.db.WithContext(ctx).Create(&Person{ID: "p1", Extensions: `{"orphan":"x"}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.store.Update(ctx, &Person{}, map[string]any{"extensions": modulekit.ErasePersonalFields}, modulekit.Where("id", "p1")); err != nil {
		t.Fatal(err)
	}
	if got := rawBlob(t, w, "t1", "p1"); len(got) != 0 {
		t.Fatalf("unowned key survived erasure: %v", got)
	}
}

// TestSecondStructOverTheTableIsHeldToTheRules: protection is keyed by table.
func TestSecondStructOverTheTableIsHeldToTheRules(t *testing.T) {
	w := openWorld(t)
	ctx := tctx("t1")
	w.put(t, ctx, "old_id", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	w.put(t, ctx, "cohort", FieldInput{Type: modulekit.SettingString})
	if err := w.store.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{"old_id": "secret", "cohort": "a"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, "admin", modID, "person", "old_id"); err != nil {
		t.Fatal(err)
	}
	var view PersonView
	if err := w.store.First(ctx, &view, modulekit.Where("id", "p1")); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := modulekit.Ext[string](view.Extensions, "old_id"); ok {
		t.Fatalf("a second struct read a hidden value: %s", view.Extensions)
	}
	if v, _, _ := modulekit.Ext[string](view.Extensions, "cohort"); v != "a" {
		t.Fatalf("a second struct lost a live field: %s", view.Extensions)
	}
	var raw PersonRaw
	if err := w.store.First(ctx, &raw, modulekit.Where("id", "p1")); !errors.Is(err, modulekit.ErrInvalidExtensible) {
		t.Fatalf("reading the column as a plain string: want ErrInvalidExtensible, got %v", err)
	}
	if err := w.store.Update(ctx, &PersonView{}, map[string]any{"extensions": modulekit.Extensions(`{"undefined":"x"}`)}, modulekit.Where("id", "p1")); !errors.Is(err, modulekit.ErrInvalidExtensible) {
		t.Fatalf("writing the column through a second struct: want ErrInvalidExtensible, got %v", err)
	}
	if err := w.store.Update(ctx, &PersonRaw{}, map[string]any{"extensions": "{}"}, modulekit.Where("id", "p1")); !errors.Is(err, modulekit.ErrInvalidExtensible) {
		t.Fatalf("writing the column through a struct without Extensions: want ErrInvalidExtensible, got %v", err)
	}
	if err := w.store.Create(ctx, &PersonView{ID: "p2", Extensions: modulekit.NoExtensions}); !errors.Is(err, modulekit.ErrInvalidExtensible) {
		t.Fatalf("create through a second struct: want ErrInvalidExtensible, got %v", err)
	}
	// The hidden value survives, so restore still recovers it.
	if got := rawBlob(t, w, "t1", "p1"); got["old_id"] != `"secret"` {
		t.Fatalf("hidden value lost: %v", got)
	}
}

// Tagged is a registered Extensible model whose Extensions field is named
// differently from its column.
type Tagged struct {
	TenantID string               `gorm:"primaryKey"`
	ID       string               `gorm:"primaryKey"`
	Ext      modulekit.Extensions `gorm:"column:extensions"`
}

func (p *Tagged) GetTenantID() string   { return p.TenantID }
func (p *Tagged) SetTenantID(id string) { p.TenantID = id }
func (Tagged) TableName() string        { return "cf_tagged" }
func (Tagged) EntityType() string       { return "tagged" }

// TestUpdateByGoFieldNameIsGoverned: GORM's Updates(map) accepts a Go field
// name as well as a column name. Keyed by the Go name, a registered model's
// update is still validated and merged, and a foreign struct's is refused.
// Negative control: compare keys with the column name only (as before C7)
// and both halves fail.
func TestUpdateByGoFieldNameIsGoverned(t *testing.T) {
	w := openWorld(t)
	const tagMod = "com.fixture.tagged"
	if err := w.svc.Register(modulekit.Descriptor{ID: tagMod, Storage: modulekit.StorageKernel,
		Extends: []modulekit.ExtensibleType{{Name: "tagged", MaxFields: 3}}}, []any{&Tagged{}}, nil); err != nil {
		t.Fatal(err)
	}
	ctx := tctx("t1")
	for _, key := range []string{"keep", "gone"} {
		if _, err := w.svc.Put(ctx, "admin", tagMod, "tagged", key, FieldInput{Type: modulekit.SettingString, Label: label(key), PersonalData: yes()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.store.Create(ctx, &Tagged{ID: "a", Ext: ext(t, map[string]any{"keep": "1", "gone": "secret"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, "admin", tagMod, "tagged", "gone"); err != nil {
		t.Fatal(err)
	}
	if err := w.store.Update(ctx, &Tagged{}, map[string]any{"Ext": ext(t, map[string]any{"undefined": "x"})}, modulekit.Where("id", "a")); !errors.Is(err, modulekit.ErrExtensionValue) {
		t.Fatalf("update by Go field name skipped validation: %v", err)
	}
	if err := w.store.Update(ctx, &Tagged{}, map[string]any{"Ext": ext(t, map[string]any{"keep": "2"})}, modulekit.Where("id", "a")); err != nil {
		t.Fatal(err)
	}
	var row struct{ Extensions string }
	if err := w.db.WithContext(ctx).Model(&Tagged{}).Select("extensions").Where("id = ?", "a").Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	if got, _ := modulekit.Extensions(row.Extensions).Map(); string(got["gone"]) != `"secret"` || string(got["keep"]) != `"2"` {
		t.Fatalf("update by Go field name did not merge: %s", row.Extensions)
	}

	// A foreign struct keyed by its Go field name is refused too.
	w.put(t, ctx, "old_id", FieldInput{Type: modulekit.SettingString, PersonalData: yes()})
	if err := w.store.Create(ctx, &Person{ID: "p1", Extensions: ext(t, map[string]any{"old_id": "secret"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Delete(ctx, "admin", modID, "person", "old_id"); err != nil {
		t.Fatal(err)
	}
	if err := w.store.Update(ctx, &PersonRaw{}, map[string]any{"Blob": `{"undefined":"x"}`}, modulekit.Where("id", "p1")); !errors.Is(err, modulekit.ErrInvalidExtensible) {
		t.Fatalf("foreign update by Go field name: want ErrInvalidExtensible, got %v", err)
	}
	if got := rawBlob(t, w, "t1", "p1"); got["old_id"] != `"secret"` {
		t.Fatalf("hidden value lost: %v", got)
	}
}

// TestUpdateWithTwoKeysForTheColumnIsRefused: which key GORM writes would
// depend on map order.
func TestUpdateWithTwoKeysForTheColumnIsRefused(t *testing.T) {
	w := openWorld(t)
	const tagMod = "com.fixture.tagged"
	if err := w.svc.Register(modulekit.Descriptor{ID: tagMod, Storage: modulekit.StorageKernel,
		Extends: []modulekit.ExtensibleType{{Name: "tagged", MaxFields: 3}}}, []any{&Tagged{}}, nil); err != nil {
		t.Fatal(err)
	}
	ctx := tctx("t1")
	if _, err := w.svc.Put(ctx, "admin", tagMod, "tagged", "keep", FieldInput{Type: modulekit.SettingString, Label: label("k"), PersonalData: no()}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.Create(ctx, &Tagged{ID: "a", Ext: ext(t, map[string]any{"keep": "1"})}); err != nil {
		t.Fatal(err)
	}
	err := w.store.Update(ctx, &Tagged{}, map[string]any{
		"extensions": ext(t, map[string]any{"keep": "2"}),
		"Ext":        ext(t, map[string]any{"undefined": "x"}),
	}, modulekit.Where("id", "a"))
	if !errors.Is(err, modulekit.ErrExtensionValue) {
		t.Fatalf("two keys for one column: want ErrExtensionValue, got %v", err)
	}
}
