package storage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/sannados/sannad/pkg/modulekit"
	"gorm.io/gorm/schema"
)

// Keyset paging (ADR 0011). The cursor names the last row by primary key and
// is resolved under the page's own conditions, so it carries no row values,
// cannot address another tenant's rows, and cannot probe rows outside the
// caller's view.

var _ modulekit.Pager = (*GormStore)(nil)

const cursorVersion = 1

type cursorBody struct {
	V int             `json:"v"`
	K json.RawMessage `json:"k"`
	F string          `json:"f"`
}

type orderKey struct {
	column string
	desc   bool
}

// FindPage implements modulekit.Pager.
func (s *GormStore) FindPage(ctx context.Context, dest any, page modulekit.PageRequest, conditions ...modulekit.Condition) (modulekit.PageInfo, error) {
	if page.Limit < 1 || page.Limit > modulekit.MaxPageSize {
		return modulekit.PageInfo{}, fmt.Errorf("%w: limit %d is outside 1..%d", modulekit.ErrInvalidPage, page.Limit, modulekit.MaxPageSize)
	}
	rv := reflect.ValueOf(dest)
	if rv.Kind() != reflect.Pointer || rv.Elem().Kind() != reflect.Slice {
		return modulekit.PageInfo{}, fmt.Errorf("%w: dest must be a pointer to a slice, got %T", modulekit.ErrInvalidPage, dest)
	}
	t := structType(dest)
	shape, err := s.shapeOf(t)
	if err != nil {
		return modulekit.PageInfo{}, err
	}
	pk, err := pagingKey(ctx, shape, t)
	if err != nil {
		return modulekit.PageInfo{}, err
	}
	order, err := pageOrder(shape, pk, page.OrderBy)
	if err != nil {
		return modulekit.PageInfo{}, err
	}
	if err := s.requireNotNull(ctx, shape.table, order); err != nil {
		return modulekit.PageInfo{}, err
	}
	fp := fingerprint(shape.table, order)

	query, err := s.apply(ctx, t, conditions)
	if err != nil {
		return modulekit.PageInfo{}, err
	}
	if page.After != "" {
		key, err := decodeCursor(page.After, fp, pk)
		if err != nil {
			return modulekit.PageInfo{}, err
		}
		anchor, err := s.anchorValues(ctx, t, pk, order, key, conditions)
		if err != nil {
			return modulekit.PageInfo{}, err
		}
		expr, args := keysetPredicate(order, anchor)
		query = query.Where(expr, args...)
	}
	parts := make([]string, len(order))
	for i, k := range order {
		dir := "ASC"
		if k.desc {
			dir = "DESC"
		}
		parts[i] = k.column + " " + dir
	}
	if err := translateError(query.Order(strings.Join(parts, ", ")).Limit(page.Limit + 1).Find(dest).Error); err != nil {
		return modulekit.PageInfo{}, err
	}

	slice := rv.Elem()
	var info modulekit.PageInfo
	if slice.Len() > page.Limit {
		slice.Set(slice.Slice(0, page.Limit))
		last := slice.Index(page.Limit - 1)
		for last.Kind() == reflect.Pointer {
			last = last.Elem()
		}
		next, err := encodeCursor(last.FieldByIndex(pk.StructField.Index).Interface(), fp)
		if err != nil {
			return modulekit.PageInfo{}, err
		}
		info.Next = next
	}
	if err := s.filterRead(ctx, dest); err != nil {
		return modulekit.PageInfo{}, err
	}
	if err := s.filterForeignRead(ctx, dest); err != nil {
		return modulekit.PageInfo{}, err
	}
	return info, nil
}

// pagingKey is the model's one primary key column besides tenant_id.
func pagingKey(ctx context.Context, shape *tableShape, t reflect.Type) (*schema.Field, error) {
	var keys []*schema.Field
	withTenant := false
	for _, f := range shape.schema.PrimaryFields {
		if f.DBName == "tenant_id" {
			withTenant = true
			continue
		}
		keys = append(keys, f)
	}
	if len(keys) != 1 {
		return nil, fmt.Errorf("%w: %s needs exactly one primary key column besides tenant_id", modulekit.ErrPagingUnsupported, t)
	}
	if withTenant && modulekit.IsSystemContext(ctx) {
		// Unique only within a tenant: with the tenant filter lifted, neither
		// the tie-break nor the anchor is unique.
		return nil, fmt.Errorf("%w: %s's primary key includes tenant_id, so it cannot be paged under a system context; page per tenant",
			modulekit.ErrPagingUnsupported, t)
	}
	return keys[0], nil
}

// pageOrder validates the requested order and makes it total with the
// primary key.
func pageOrder(shape *tableShape, pk *schema.Field, sorts []modulekit.Sort) ([]orderKey, error) {
	seen := map[string]bool{}
	order := make([]orderKey, 0, len(sorts)+1)
	for i, srt := range sorts {
		if _, ext := modulekit.ExtFieldKey(srt.Field); ext {
			return nil, fmt.Errorf("%w: sorting by a custom field (%s) is not supported", modulekit.ErrUnsupportedOperator, srt.Field)
		}
		if err := validateFieldName(srt.Field); err != nil {
			return nil, err
		}
		f := shape.schema.LookUpField(srt.Field)
		if f == nil || f.DBName == "" {
			return nil, fmt.Errorf("%w: %q is not a column of %s", modulekit.ErrUnsupportedOperator, srt.Field, shape.table)
		}
		if f.FieldType == extensionsType {
			return nil, fmt.Errorf("%w: the custom fields column %s cannot be sorted by", modulekit.ErrUnsupportedOperator, f.DBName)
		}
		if seen[f.DBName] {
			return nil, fmt.Errorf("%w: %s is sorted by twice", modulekit.ErrInvalidPage, f.DBName)
		}
		seen[f.DBName] = true
		if f.DBName == pk.DBName && i != len(sorts)-1 {
			return nil, fmt.Errorf("%w: the primary key %s must be the last sort field", modulekit.ErrInvalidPage, pk.DBName)
		}
		order = append(order, orderKey{column: f.DBName, desc: srt.Desc})
	}
	if !seen[pk.DBName] {
		desc := len(order) > 0 && order[len(order)-1].desc
		order = append(order, orderKey{column: pk.DBName, desc: desc})
	}
	return order, nil
}

// requireNotNull refuses a sort column the database reports as nullable: a
// keyset predicate never matches NULL, so such rows would silently vanish
// after the first page. Read from the engine's metadata and cached.
func (s *GormStore) requireNotNull(ctx context.Context, table string, order []orderKey) error {
	for _, k := range order {
		key := table + "." + k.column
		if v, ok := s.shared.notNull.Load(key); ok {
			if !v.(bool) {
				return nullableError(table, k.column)
			}
			continue
		}
		notNull, err := s.columnNotNull(ctx, table, k.column)
		if err != nil {
			return err
		}
		s.shared.notNull.Store(key, notNull)
		if !notNull {
			return nullableError(table, k.column)
		}
	}
	return nil
}

func nullableError(table, column string) error {
	return fmt.Errorf("%w: %s.%s is nullable; declare it NOT NULL in the module's migration (on SQLite this includes a non-INTEGER primary key)",
		modulekit.ErrNullSortKey, table, column)
}

// columnNotNull reads a column's nullability. The table and column are bind
// parameters, never SQL text, and the query reads engine metadata only.
func (s *GormStore) columnNotNull(ctx context.Context, table, column string) (bool, error) {
	db := s.db.WithContext(ctx)
	if db.Dialector.Name() == "postgres" {
		var nullable []string
		if err := db.Raw(`SELECT is_nullable FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`, table, column).
			Scan(&nullable).Error; err != nil {
			return false, err
		}
		if len(nullable) != 1 {
			return false, fmt.Errorf("storage: column %s.%s not found in the current schema", table, column)
		}
		return nullable[0] == "NO", nil
	}
	var rows []struct {
		NotNull int
		PK      int
		Type    string
	}
	if err := db.Raw(`SELECT "notnull" AS not_null, pk, type FROM pragma_table_info(?) WHERE name = ?`, table, column).
		Scan(&rows).Error; err != nil {
		return false, err
	}
	if len(rows) != 1 {
		return false, fmt.Errorf("storage: column %s.%s not found", table, column)
	}
	r := rows[0]
	// An INTEGER PRIMARY KEY is the rowid and can never be NULL, though
	// SQLite reports it as nullable.
	return r.NotNull == 1 || (r.PK > 0 && strings.EqualFold(r.Type, "INTEGER")), nil
}

func fingerprint(table string, order []orderKey) string {
	var b strings.Builder
	b.WriteString(table)
	for _, k := range order {
		b.WriteByte('|')
		b.WriteString(k.column)
		if k.desc {
			b.WriteString(":d")
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

func encodeCursor(key any, fp string) (modulekit.Cursor, error) {
	raw, err := json.Marshal(key)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(cursorBody{V: cursorVersion, K: raw, F: fp})
	if err != nil {
		return "", err
	}
	return modulekit.Cursor(base64.RawURLEncoding.EncodeToString(body)), nil
}

func decodeCursor(c modulekit.Cursor, fp string, pk *schema.Field) (any, error) {
	raw, err := base64.RawURLEncoding.DecodeString(string(c))
	if err != nil {
		return nil, fmt.Errorf("%w: not base64url", modulekit.ErrInvalidCursor)
	}
	var body cursorBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("%w: malformed", modulekit.ErrInvalidCursor)
	}
	if body.V != cursorVersion {
		return nil, fmt.Errorf("%w: unknown version %d", modulekit.ErrInvalidCursor, body.V)
	}
	if body.F != fp {
		return nil, fmt.Errorf("%w: issued for another table or order", modulekit.ErrInvalidCursor)
	}
	switch pk.FieldType.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseInt(string(body.K), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: key is not an integer", modulekit.ErrInvalidCursor)
		}
		return n, nil
	default:
		var key string
		if err := json.Unmarshal(body.K, &key); err != nil {
			return nil, fmt.Errorf("%w: key is not a string", modulekit.ErrInvalidCursor)
		}
		return key, nil
	}
}

// anchorValues reads the anchor row's sort values under the page's own
// conditions and the tenant filter. A row that is deleted, filtered out, or
// in another tenant is not found, and all three are ErrCursorStale.
func (s *GormStore) anchorValues(ctx context.Context, t reflect.Type, pk *schema.Field, order []orderKey,
	key any, conditions []modulekit.Condition) ([]any, error) {
	query, err := s.apply(ctx, t, conditions)
	if err != nil {
		return nil, err
	}
	cols := make([]string, len(order))
	for i, k := range order {
		cols[i] = k.column
	}
	var rows []map[string]any
	if err := query.Model(reflect.New(t).Interface()).Select(cols).
		Where(pk.DBName+" = ?", key).Limit(2).Find(&rows).Error; err != nil {
		return nil, translateError(err)
	}
	if len(rows) != 1 {
		return nil, modulekit.ErrCursorStale
	}
	values := make([]any, len(order))
	for i, k := range order {
		v := rows[0][k.column]
		if v == nil {
			return nil, nullableError("", k.column)
		}
		if tm, ok := v.(time.Time); ok {
			v = tm.UTC()
		}
		values[i] = v
	}
	return values, nil
}

// keysetPredicate renders "after the anchor" for a mixed-direction order in
// the expanded OR form, identical on both engines:
//
//	a > a0 OR (a = a0 AND (b < b0 OR (b = b0 AND id < id0)))
func keysetPredicate(order []orderKey, anchor []any) (string, []any) {
	var build func(i int) (string, []any)
	build = func(i int) (string, []any) {
		op := ">"
		if order[i].desc {
			op = "<"
		}
		cmp := fmt.Sprintf("%s %s ?", order[i].column, op)
		if i == len(order)-1 {
			return cmp, []any{anchor[i]}
		}
		inner, innerArgs := build(i + 1)
		expr := fmt.Sprintf("(%s OR (%s = ? AND (%s)))", cmp, order[i].column, inner)
		return expr, append([]any{anchor[i], anchor[i]}, innerArgs...)
	}
	expr, args := build(0)
	return "(" + expr + ")", args
}

var (
	timeType    = reflect.TypeOf(time.Time{})
	timePtrType = reflect.TypeOf((*time.Time)(nil))
)

// utcRecord converts every time field of value's records to UTC. SQLite
// stores a time as text with its offset and compares the text, so a sort key
// written with another offset (a daylight saving change) would order wrongly
// (ADR 0011 §5). PostgreSQL connections already encode UTC; converting here
// too keeps both engines alike.
func utcRecord(value any) {
	_ = eachStruct(value, func(rv reflect.Value) error {
		utcStruct(rv)
		return nil
	})
}

func utcStruct(rv reflect.Value) {
	t := rv.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		fv := rv.Field(i)
		switch {
		case f.Type == timeType:
			fv.Set(reflect.ValueOf(fv.Interface().(time.Time).UTC()))
		case f.Type == timePtrType && !fv.IsNil():
			u := fv.Elem().Interface().(time.Time).UTC()
			fv.Set(reflect.ValueOf(&u))
		case f.Anonymous && f.Type.Kind() == reflect.Struct:
			utcStruct(fv)
		}
	}
}

// utcChanges returns changes with every time value in UTC, without modifying
// the caller's map.
func utcChanges(changes map[string]any) map[string]any {
	var out map[string]any
	for k, v := range changes {
		var u any
		switch tv := v.(type) {
		case time.Time:
			u = tv.UTC()
		case *time.Time:
			if tv == nil {
				continue
			}
			c := tv.UTC()
			u = &c
		default:
			continue
		}
		if out == nil {
			out = make(map[string]any, len(changes))
			for k2, v2 := range changes {
				out[k2] = v2
			}
		}
		out[k] = u
	}
	if out == nil {
		return changes
	}
	return out
}
