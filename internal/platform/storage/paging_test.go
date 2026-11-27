package storage_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/getkayan/kayan/core/tenant"
	"gorm.io/gorm"

	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/internal/platform/tenancy"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
	"github.com/sannados/sannad/pkg/modulekit"
)

type pageRow struct {
	ID       string `gorm:"primaryKey"`
	TenantID string
	Rank     int
	Label    string
	Opt      *int
	Born     time.Time
}

func (r *pageRow) GetTenantID() string   { return r.TenantID }
func (r *pageRow) SetTenantID(id string) { r.TenantID = id }
func (pageRow) TableName() string        { return "page_rows" }

// pageRole has a primary key that includes tenant_id, like role definitions.
type pageRole struct {
	Name     string `gorm:"primaryKey"`
	TenantID string `gorm:"primaryKey"`
	Rank     int
}

func (r *pageRole) GetTenantID() string   { return r.TenantID }
func (r *pageRole) SetTenantID(id string) { r.TenantID = id }
func (pageRole) TableName() string        { return "page_roles" }

func newPagingStore(t *testing.T) (*storage.GormStore, *gorm.DB) {
	t.Helper()
	dialector, _ := pgtest.Dialector(t, "paging-test.db")
	db, err := gorm.Open(dialector, storage.GormConfig())
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, ddl := range []string{
		`CREATE TABLE page_rows (id TEXT NOT NULL PRIMARY KEY, tenant_id TEXT NOT NULL,
			rank INTEGER NOT NULL, label TEXT NOT NULL, opt INTEGER NULL, born TIMESTAMP NOT NULL)`,
		`CREATE TABLE page_stamps (id TEXT NOT NULL PRIMARY KEY, tenant_id TEXT NOT NULL,
			created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE page_roles (name TEXT NOT NULL, tenant_id TEXT NOT NULL, rank INTEGER NOT NULL,
			PRIMARY KEY (name, tenant_id))`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := tenancy.RegisterIsolation(db); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RegisterScopedModels(db, &pageRow{}, &pageRole{}, &pageStamp{}); err != nil {
		t.Fatal(err)
	}
	return storage.NewGormStore(db), db
}

func tctx(id string) context.Context { return tenant.WithTenantID(context.Background(), id) }

func seedRows(t *testing.T, store modulekit.Store, tenantID string, n int) []pageRow {
	t.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var rows []pageRow
	for i := range n {
		r := pageRow{ID: fmt.Sprintf("%s-%02d", tenantID, i), Rank: i % 4, Label: string(rune('a' + i%7)), Born: base.Add(time.Duration(i) * time.Hour)}
		if err := store.Create(tctx(tenantID), &r); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, r)
	}
	return rows
}

func pageAll(t *testing.T, store modulekit.Store, ctx context.Context, order []modulekit.Sort, limit int, conds ...modulekit.Condition) []string {
	t.Helper()
	var ids []string
	req := modulekit.PageRequest{OrderBy: order, Limit: limit}
	for pages := 0; ; pages++ {
		if pages > 100 {
			t.Fatal("paging did not terminate")
		}
		var rows []pageRow
		info, err := modulekit.FindPage(ctx, store, &rows, req, conds...)
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		if len(rows) > limit {
			t.Fatalf("page of %d rows, limit %d", len(rows), limit)
		}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		if info.Next == "" {
			return ids
		}
		req.After = info.Next
	}
}

func TestPagesCoverEveryRowOnceInOrder(t *testing.T) {
	store, _ := newPagingStore(t)
	rows := seedRows(t, store, "t1", 23)
	seedRows(t, store, "t2", 9)

	want := append([]pageRow(nil), rows...)
	sort.Slice(want, func(i, j int) bool {
		a, b := want[i], want[j]
		if a.Rank != b.Rank {
			return a.Rank < b.Rank
		}
		if a.Label != b.Label {
			return a.Label > b.Label
		}
		return a.ID > b.ID // tie-break follows the last field's direction
	})
	var wantIDs []string
	for _, r := range want {
		wantIDs = append(wantIDs, r.ID)
	}
	for _, limit := range []int{1, 5, 23, 100} {
		got := pageAll(t, store, tctx("t1"), []modulekit.Sort{{Field: "rank"}, {Field: "label", Desc: true}}, limit)
		if strings.Join(got, ",") != strings.Join(wantIDs, ",") {
			t.Fatalf("limit %d:\n got %v\nwant %v", limit, got, wantIDs)
		}
	}
	// Empty order: primary key ascending.
	got := pageAll(t, store, tctx("t1"), nil, 4)
	if !sort.StringsAreSorted(got) || len(got) != 23 {
		t.Fatalf("primary key order: %v", got)
	}
	// Conditions apply on every page.
	got = pageAll(t, store, tctx("t1"), []modulekit.Sort{{Field: "born", Desc: true}}, 3, modulekit.Where("rank", 2))
	if len(got) != 6 {
		t.Fatalf("filtered pages: %v", got)
	}
}

func TestPageRequestValidation(t *testing.T) {
	store, _ := newPagingStore(t)
	seedRows(t, store, "t1", 3)
	ctx := tctx("t1")
	cases := map[string]struct {
		req modulekit.PageRequest
		err error
	}{
		"limit zero":      {modulekit.PageRequest{Limit: 0}, modulekit.ErrInvalidPage},
		"limit too large": {modulekit.PageRequest{Limit: modulekit.MaxPageSize + 1}, modulekit.ErrInvalidPage},
		"unknown column":  {modulekit.PageRequest{Limit: 2, OrderBy: []modulekit.Sort{{Field: "nope"}}}, modulekit.ErrUnsupportedOperator},
		"expression":      {modulekit.PageRequest{Limit: 2, OrderBy: []modulekit.Sort{{Field: "rank; drop"}}}, modulekit.ErrUnsupportedOperator},
		"custom field":    {modulekit.PageRequest{Limit: 2, OrderBy: []modulekit.Sort{{Field: modulekit.ExtField("x")}}}, modulekit.ErrUnsupportedOperator},
		"duplicate":       {modulekit.PageRequest{Limit: 2, OrderBy: []modulekit.Sort{{Field: "rank"}, {Field: "rank", Desc: true}}}, modulekit.ErrInvalidPage},
		"pk not last":     {modulekit.PageRequest{Limit: 2, OrderBy: []modulekit.Sort{{Field: "id"}, {Field: "rank"}}}, modulekit.ErrInvalidPage},
		"nullable column": {modulekit.PageRequest{Limit: 2, OrderBy: []modulekit.Sort{{Field: "opt"}}}, modulekit.ErrNullSortKey},
	}
	for name, c := range cases {
		var rows []pageRow
		if _, err := modulekit.FindPage(ctx, store, &rows, c.req); !errors.Is(err, c.err) {
			t.Errorf("%s: want %v, got %v", name, c.err, err)
		}
	}
	// The primary key as the last field is accepted, not appended twice.
	var rows []pageRow
	if _, err := modulekit.FindPage(ctx, store, &rows, modulekit.PageRequest{Limit: 2, OrderBy: []modulekit.Sort{{Field: "rank"}, {Field: "id", Desc: true}}}); err != nil {
		t.Fatalf("pk last: %v", err)
	}
	// A store without paging is refused, not given an unbounded Find.
	if _, err := modulekit.FindPage(ctx, struct{ modulekit.Store }{store}, &rows, modulekit.PageRequest{Limit: 2}); !errors.Is(err, modulekit.ErrPagingUnsupported) {
		t.Fatalf("store without Pager: %v", err)
	}
}

func TestCursorRules(t *testing.T) {
	store, _ := newPagingStore(t)
	seedRows(t, store, "t1", 6)
	seedRows(t, store, "t2", 6)
	ctx := tctx("t1")
	order := []modulekit.Sort{{Field: "rank"}}
	var rows []pageRow
	info, err := modulekit.FindPage(ctx, store, &rows, modulekit.PageRequest{OrderBy: order, Limit: 2})
	if err != nil || info.Next == "" {
		t.Fatalf("first page: %v %v", info, err)
	}
	anchor := rows[1].ID
	try := func(c context.Context, req modulekit.PageRequest, conds ...modulekit.Condition) error {
		var out []pageRow
		_, err := modulekit.FindPage(c, store, &out, req, conds...)
		return err
	}
	if err := try(ctx, modulekit.PageRequest{OrderBy: order, Limit: 2, After: "not-a-cursor!"}); !errors.Is(err, modulekit.ErrInvalidCursor) {
		t.Errorf("malformed: %v", err)
	}
	if err := try(ctx, modulekit.PageRequest{OrderBy: []modulekit.Sort{{Field: "label"}}, Limit: 2, After: info.Next}); !errors.Is(err, modulekit.ErrInvalidCursor) {
		t.Errorf("other order: %v", err)
	}
	if strings.Contains(string(info.Next), "t1") {
		t.Errorf("cursor is not opaque: %s", info.Next)
	}
	// Another tenant, a filtered-out anchor and a deleted anchor are alike.
	if err := try(tctx("t2"), modulekit.PageRequest{OrderBy: order, Limit: 2, After: info.Next}); !errors.Is(err, modulekit.ErrCursorStale) {
		t.Errorf("cross-tenant cursor: %v", err)
	}
	if err := try(ctx, modulekit.PageRequest{OrderBy: order, Limit: 2, After: info.Next}, modulekit.Where("rank", 99)); !errors.Is(err, modulekit.ErrCursorStale) {
		t.Errorf("anchor outside conditions: %v", err)
	}
	if err := store.Delete(ctx, &pageRow{}, modulekit.Where("id", anchor)); err != nil {
		t.Fatal(err)
	}
	if err := try(ctx, modulekit.PageRequest{OrderBy: order, Limit: 2, After: info.Next}); !errors.Is(err, modulekit.ErrCursorStale) {
		t.Errorf("deleted anchor: %v", err)
	}
}

// TestSystemContextRefusesATenantScopedKey: page_roles' key is unique only
// within a tenant, so under a system context neither the tie-break nor the
// anchor is unique. Negative control (run by hand, see ADR 0011 note): with
// the refusal removed, two tenants sharing names make a system-context
// traversal repeat or skip rows.
func TestSystemContextRefusesATenantScopedKey(t *testing.T) {
	store, _ := newPagingStore(t)
	for _, tid := range []string{"t1", "t2"} {
		for i, name := range []string{"admin", "member", "owner"} {
			if err := store.Create(tctx(tid), &pageRole{Name: name, Rank: i}); err != nil {
				t.Fatal(err)
			}
		}
	}
	var roles []pageRole
	if _, err := modulekit.FindPage(modulekit.WithSystemContext(context.Background()), store, &roles, modulekit.PageRequest{Limit: 2}); !errors.Is(err, modulekit.ErrPagingUnsupported) {
		t.Fatalf("system context over a tenant-scoped key: want ErrPagingUnsupported, got %v", err)
	}
	if _, err := modulekit.FindPage(tctx("t1"), store, &roles, modulekit.PageRequest{Limit: 2}); err != nil {
		t.Fatalf("within a tenant: %v", err)
	}
}

// TestTimeSortKeysAreWrittenInUTC: two instants written with different
// offsets (either side of a daylight saving change) must page in instant
// order. SQLite compares the stored text, so without the adapter's UTC
// conversion they come back in the wrong order.
func TestTimeSortKeysAreWrittenInUTC(t *testing.T) {
	store, _ := newPagingStore(t)
	ctx := tctx("t1")
	summer, winter := time.FixedZone("EEST", 3*3600), time.FixedZone("EET", 2*3600)
	early := time.Date(2026, 10, 30, 0, 10, 0, 0, summer) // 21:10Z on the 29th
	late := time.Date(2026, 10, 29, 23, 50, 0, 0, winter) // 21:50Z on the 29th
	for id, born := range map[string]time.Time{"early": early, "late": late} {
		if err := store.Create(ctx, &pageRow{ID: id, Label: "x", Born: born}); err != nil {
			t.Fatal(err)
		}
	}
	got := pageAll(t, store, ctx, []modulekit.Sort{{Field: "born"}}, 1)
	if strings.Join(got, ",") != "early,late" {
		t.Fatalf("time order = %v, want early,late", got)
	}
	var r pageRow
	if err := store.First(ctx, &r, modulekit.Where("id", "early")); err != nil {
		t.Fatal(err)
	}
	if !r.Born.Equal(early) {
		t.Fatalf("round trip changed the instant: %v vs %v", r.Born, early)
	}
}

// pageStamp's timestamps are filled by GORM, not by the caller.
type pageStamp struct {
	ID        string `gorm:"primaryKey"`
	TenantID  string
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (r *pageStamp) GetTenantID() string   { return r.TenantID }
func (r *pageStamp) SetTenantID(id string) { r.TenantID = id }
func (pageStamp) TableName() string        { return "page_stamps" }

// TestAutoTimestampsAreUTC: CreatedAt and UpdatedAt filled by GORM must be
// written in UTC like any other time, or created_at, the key paged lists are
// told to sort by, orders wrongly on SQLite. The process's local zone is set to
// a non-UTC offset for the test, so the check means something on a UTC CI
// runner too. Negative control: drop NowFunc from storage.GormConfig and the
// stored text carries +02:00.
func TestAutoTimestampsAreUTC(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("EET", 2*3600)
	t.Cleanup(func() { time.Local = saved })

	store, db := newPagingStore(t)
	ctx := tctx("t1")
	for _, id := range []string{"a", "b", "c"} {
		if err := store.Create(ctx, &pageStamp{ID: id}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond) // distinct created_at values, in order
	}
	if err := store.Update(ctx, &pageStamp{}, map[string]any{"id": "a"}, modulekit.Where("id", "a")); err != nil {
		t.Fatal(err)
	}
	if db.Dialector.Name() != "postgres" {
		var stored []string
		if err := db.WithContext(modulekit.WithSystemContext(context.Background())).
			Raw(`SELECT CAST(created_at AS TEXT) || ' ' || CAST(updated_at AS TEXT) FROM page_stamps`).Scan(&stored).Error; err != nil {
			t.Fatal(err)
		}
		for _, s := range stored {
			if strings.Contains(s, "+02:00") {
				t.Fatalf("auto timestamp stored in local time: %s", s)
			}
		}
	}
	got := strings.Join(pageAllStamps(t, store, ctx, []modulekit.Sort{{Field: "created_at"}}, 1), ",")
	if got != "a,b,c" {
		t.Fatalf("created_at order = %s", got)
	}
	var recent []pageStamp
	if err := store.Find(ctx, &recent, modulekit.Compare("updated_at", modulekit.OpGreaterEqual, time.Now().Add(-time.Minute))); err != nil || len(recent) != 3 {
		t.Fatalf("filter by updated_at: %d rows, %v", len(recent), err)
	}
}

func pageAllStamps(t *testing.T, store modulekit.Store, ctx context.Context, order []modulekit.Sort, limit int) []string {
	t.Helper()
	var ids []string
	req := modulekit.PageRequest{OrderBy: order, Limit: limit}
	for range 20 {
		var rows []pageStamp
		info, err := modulekit.FindPage(ctx, store, &rows, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		if info.Next == "" {
			return ids
		}
		req.After = info.Next
	}
	t.Fatal("paging did not terminate")
	return nil
}

// TestPagingInsideATransaction: a module's Transact handle pages too, and sees
// its own uncommitted rows.
func TestPagingInsideATransaction(t *testing.T) {
	store, _ := newPagingStore(t)
	seedRows(t, store, "t1", 5)
	ctx := tctx("t1")
	err := store.Transact(ctx, func(tx modulekit.Store) error {
		if err := tx.Create(ctx, &pageRow{ID: "t1-99", Rank: 9, Label: "z", Born: time.Now()}); err != nil {
			return err
		}
		got := pageAll(t, tx, ctx, []modulekit.Sort{{Field: "rank", Desc: true}}, 2)
		if len(got) != 6 || got[0] != "t1-99" {
			return fmt.Errorf("pages in the transaction = %v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
