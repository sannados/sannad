package storage

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/getkayan/kayan/core/tenant"
	"github.com/sannados/sannad/pkg/modulekit"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// Custom fields on the kernel store (ADR 0010). The adapter is where the
// guarantees live, as tenant isolation lives in the callbacks: a module cannot
// forget to validate, cannot drop hidden values by rewriting an entity it
// loaded, and never reads a deleted field's value unless it asked for an
// export. The definitions themselves are the custom fields service's; the
// adapter asks it through ExtensionPolicy.

// ExtensionPolicy resolves an Extensible model type to the definitions that
// govern it. Implemented by the custom fields service.
type ExtensionPolicy interface {
	// Binding returns the binding for a model struct type, or false when the
	// type is not a registered Extensible model.
	Binding(t reflect.Type) (ExtensionBinding, bool)
}

// ExtensionBinding applies one (module, entity type)'s definitions for the
// tenant in ctx.
type ExtensionBinding interface {
	ValidateCreate(ctx context.Context, next modulekit.Extensions) error
	// Merge validates next as a write replacing stored, and returns next with
	// stored's hidden values kept.
	Merge(ctx context.Context, stored, next modulekit.Extensions) (modulekit.Extensions, error)
	ErasePersonal(ctx context.Context, stored modulekit.Extensions) (modulekit.Extensions, error)
	// Filter removes hidden values, for a read.
	Filter(ctx context.Context, stored modulekit.Extensions) (modulekit.Extensions, error)
	// FieldType returns the type of a live field, or ErrUnknownExtension.
	FieldType(ctx context.Context, key string) (modulekit.SettingType, error)
}

// storeShared is the state every handle derived from one GormStore shares,
// transactional handles included.
type storeShared struct {
	ext     ExtensionPolicy
	schemas sync.Map // reflect.Type -> *extModel or error
	shapes  sync.Map // reflect.Type -> *tableShape or error

	// tables maps an extensible table to its registered model type and
	// shape. Protection is keyed by table, as tenant isolation is: a second
	// struct over the same table must not read hidden values or write the
	// column around validation (ADR 0010 implementation note 10).
	tables sync.Map // table name -> *registeredTable

	// notNull caches, per "table.column", whether the database declares a
	// column NOT NULL (ADR 0011 §5).
	notNull sync.Map

	// afterExtRead, when set, runs between the locked read and the write of
	// an extensions read-modify-write. A test seam that forces the
	// interleaving of the purge and erasure races (ADR 0010 §3).
	afterExtRead func(op string)
}

// SetExtensionPolicy wires the custom fields service. Called by bootstrap
// before any module is registered.
func (s *GormStore) SetExtensionPolicy(p ExtensionPolicy) { s.shared.ext = p }

// SetAfterExtensionsRead installs the read-modify-write test seam. fn
// receives "merge" or "erase", the kind of Update that paused.
func (s *GormStore) SetAfterExtensionsRead(fn func(op string)) { s.shared.afterExtRead = fn }

// extModel is what the adapter needs to know about an Extensible model.
type extModel struct {
	extIndex  []int
	extColumn string
	pkColumn  string
	pkKind    reflect.Kind
	hasTenant bool
}

var extensionsType = reflect.TypeOf(modulekit.Extensions(""))

// RegisterExtensibleModel checks that model is usable as an Extensible model
// on the kernel store (exactly one Extensions field, one primary key column
// besides tenant_id) and records its table, so other struct types over that
// table are held to the same rules. Registration calls it, so a model the
// adapter cannot handle is refused at startup, not at its first write.
func (s *GormStore) RegisterExtensibleModel(model any) error {
	t := structType(model)
	m, err := s.extModelOf(t)
	if err != nil {
		return err
	}
	shape, err := s.shapeOf(t)
	if err != nil {
		return err
	}
	if prev, loaded := s.shared.tables.LoadOrStore(shape.table, &registeredTable{model: t, ext: m}); loaded && prev.(*registeredTable).model != t {
		return fmt.Errorf("%w: table %s is already extensible through %s", modulekit.ErrInvalidExtensible, shape.table, prev.(*registeredTable).model)
	}
	return nil
}

type registeredTable struct {
	model reflect.Type
	ext   *extModel
}

// tableShape is any struct type's table and the field, if any, mapped to a
// given column. Parsed once per type.
type tableShape struct {
	table   string
	columns map[string]*schema.Field // DBName -> field
	schema  *schema.Schema
}

// touches returns the key in changes that GORM would write to column, if any.
// Updates(map) accepts a column name or a Go field name (Schema.LookUpField),
// so both are checked, plus a case-insensitive column match.
func (shape *tableShape) touches(changes map[string]any, column string) (string, bool) {
	keys := shape.columnKeys(changes, column)
	if len(keys) == 0 {
		return "", false
	}
	return keys[0], true
}

// columnKeys returns every key in changes that GORM would write to column.
func (shape *tableShape) columnKeys(changes map[string]any, column string) []string {
	var keys []string
	for k := range changes {
		if strings.EqualFold(k, column) {
			keys = append(keys, k)
			continue
		}
		if f := shape.schema.LookUpField(k); f != nil && f.DBName == column {
			keys = append(keys, k)
		}
	}
	return keys
}

// checkOneExtensionsKey refuses an Update with two keys for the extensions
// column: which one GORM writes depends on map order.
func checkOneExtensionsKey(shape *tableShape, changes map[string]any, column string) error {
	if keys := shape.columnKeys(changes, column); len(keys) > 1 {
		return fmt.Errorf("%w: update names column %s more than once (%v)", modulekit.ErrExtensionValue, column, keys)
	}
	return nil
}

func (s *GormStore) shapeOf(t reflect.Type) (*tableShape, error) {
	if cached, ok := s.shared.shapes.Load(t); ok {
		if err, isErr := cached.(error); isErr {
			return nil, err
		}
		return cached.(*tableShape), nil
	}
	sch, err := schema.Parse(reflect.New(t).Interface(), &sync.Map{}, s.db.NamingStrategy)
	if err != nil {
		s.shared.shapes.Store(t, err)
		return nil, err
	}
	shape := &tableShape{table: sch.Table, columns: map[string]*schema.Field{}, schema: sch}
	for _, f := range sch.Fields {
		if f.DBName != "" {
			shape.columns[f.DBName] = f
		}
	}
	s.shared.shapes.Store(t, shape)
	return shape, nil
}

// foreign reports whether t is a struct type other than the registered model
// over a registered extensible table, and that table's registration.
func (s *GormStore) foreign(t reflect.Type) (*registeredTable, *tableShape, bool) {
	if t == nil || t.Kind() != reflect.Struct {
		return nil, nil, false
	}
	empty := true
	s.shared.tables.Range(func(any, any) bool { empty = false; return false })
	if empty {
		return nil, nil, false
	}
	shape, err := s.shapeOf(t)
	if err != nil {
		return nil, nil, false
	}
	reg, ok := s.shared.tables.Load(shape.table)
	if !ok || reg.(*registeredTable).model == t {
		return nil, nil, false
	}
	return reg.(*registeredTable), shape, true
}

func errForeign(t reflect.Type, reg *registeredTable, what string) error {
	return fmt.Errorf("%w: %s through %s; table's custom fields are governed through %s only",
		modulekit.ErrInvalidExtensible, what, t, reg.model)
}

// checkForeignCreate refuses a Create on an extensible table through any
// type but its registered model: the row would skip validation, required
// fields included.
func (s *GormStore) checkForeignCreate(value any) error {
	t := structType(value)
	if reg, _, ok := s.foreign(t); ok {
		return errForeign(t, reg, "create")
	}
	return nil
}

// checkForeignUpdate refuses an Update naming the extensions column of an
// extensible table through any type but its registered model.
func (s *GormStore) checkForeignUpdate(model any, changes map[string]any) error {
	t := structType(model)
	reg, shape, ok := s.foreign(t)
	if !ok {
		return nil
	}
	if k, touches := shape.touches(changes, reg.ext.extColumn); touches {
		return errForeign(t, reg, "update of "+reg.ext.extColumn+" (as "+k+")")
	}
	return nil
}

// filterForeignRead filters hidden values from a read into a struct type other
// than the registered model over an extensible table, when it maps the
// extensions column as Extensions, and refuses one that maps the column as
// anything else.
func (s *GormStore) filterForeignRead(ctx context.Context, dest any) error {
	if modulekit.HiddenFieldsIncluded(ctx) || s.shared.ext == nil {
		return nil
	}
	t := structType(dest)
	reg, shape, ok := s.foreign(t)
	if !ok {
		return nil
	}
	field := shape.columns[reg.ext.extColumn]
	if field == nil {
		return nil // does not read the column
	}
	if field.FieldType != extensionsType {
		return errForeign(t, reg, "read of "+reg.ext.extColumn+" as "+field.FieldType.String())
	}
	b, ok := s.shared.ext.Binding(reg.model)
	if !ok {
		return nil
	}
	return eachStruct(dest, func(rv reflect.Value) error {
		fv := rv.FieldByIndex(field.StructField.Index)
		filtered, err := b.Filter(withStore(recordContext(ctx, rv), s), modulekit.Extensions(fv.String()))
		if err != nil {
			return err
		}
		fv.SetString(string(filtered))
		return nil
	})
}

func (s *GormStore) extModelOf(t reflect.Type) (*extModel, error) {
	if cached, ok := s.shared.schemas.Load(t); ok {
		if err, isErr := cached.(error); isErr {
			return nil, err
		}
		return cached.(*extModel), nil
	}
	m, err := s.parseExtModel(t)
	if err != nil {
		s.shared.schemas.Store(t, err)
		return nil, err
	}
	s.shared.schemas.Store(t, m)
	return m, nil
}

func (s *GormStore) parseExtModel(t reflect.Type) (*extModel, error) {
	if t == nil || t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("%w: extensible model must be a struct", modulekit.ErrInvalidExtensible)
	}
	sch, err := schema.Parse(reflect.New(t).Interface(), &sync.Map{}, s.db.NamingStrategy)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", modulekit.ErrInvalidExtensible, t, err)
	}
	m := &extModel{}
	for _, f := range sch.Fields {
		if f.FieldType == extensionsType {
			if m.extIndex != nil {
				return nil, fmt.Errorf("%w: %s has more than one Extensions field", modulekit.ErrInvalidExtensible, t)
			}
			m.extIndex, m.extColumn = f.StructField.Index, f.DBName
		}
		if f.DBName == "tenant_id" {
			m.hasTenant = true
		}
	}
	if m.extIndex == nil {
		return nil, fmt.Errorf("%w: %s implements Extensible but has no Extensions field", modulekit.ErrInvalidExtensible, t)
	}
	var pks []*schema.Field
	for _, f := range sch.PrimaryFields {
		if f.DBName != "tenant_id" {
			pks = append(pks, f)
		}
	}
	if len(pks) != 1 {
		names := make([]string, len(pks))
		for i, f := range pks {
			names[i] = f.DBName
		}
		return nil, fmt.Errorf("%w: %s needs exactly one primary key column besides tenant_id, has %v",
			modulekit.ErrInvalidExtensible, t, names)
	}
	m.pkColumn, m.pkKind = pks[0].DBName, pks[0].FieldType.Kind()
	return m, nil
}

// cursor converts a page cursor received as text to the primary key's type.
func (m *extModel) cursor(after any) (any, error) {
	s, ok := after.(string)
	if !ok {
		return after, nil
	}
	switch m.pkKind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("storage: page cursor %q is not an integer key", s)
		}
		return n, nil
	}
	return s, nil
}

// recordContext gives a record's own tenant to a context that has none: a
// system-context read or write spans tenants, and each record's custom fields
// are governed by its own tenant's definitions.
func recordContext(ctx context.Context, rv reflect.Value) context.Context {
	if tenant.IDFromContext(ctx) != "" || !rv.CanAddr() {
		return ctx
	}
	if ta, ok := rv.Addr().Interface().(modulekit.TenantAware); ok && ta.GetTenantID() != "" {
		return tenant.WithTenantID(ctx, ta.GetTenantID())
	}
	return ctx
}

// structType unwraps pointers, slices and arrays down to the element type.
func structType(v any) reflect.Type {
	if v == nil {
		return nil
	}
	t := reflect.TypeOf(v)
	for t.Kind() == reflect.Ptr || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	return t
}

func (s *GormStore) bindingFor(t reflect.Type) (ExtensionBinding, *extModel, bool, error) {
	if s.shared.ext == nil || t == nil {
		return nil, nil, false, nil
	}
	b, ok := s.shared.ext.Binding(t)
	if !ok {
		return nil, nil, false, nil
	}
	m, err := s.extModelOf(t)
	if err != nil {
		return nil, nil, false, err
	}
	return b, m, true, nil
}

// eachStruct calls fn with every addressable struct element of v, which is a
// pointer to a struct, or a pointer to a slice of structs or struct pointers.
func eachStruct(v any, fn func(reflect.Value) error) error {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Struct:
		return fn(rv)
	case reflect.Slice, reflect.Array:
		for i := 0; i < rv.Len(); i++ {
			el := rv.Index(i)
			for el.Kind() == reflect.Ptr {
				if el.IsNil() {
					break
				}
				el = el.Elem()
			}
			if el.Kind() == reflect.Struct {
				if err := fn(el); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// checkCreate validates the extensions of every Extensible record in value.
func (s *GormStore) checkCreate(ctx context.Context, value any) error {
	b, m, ok, err := s.bindingFor(structType(value))
	if err != nil || !ok {
		return err
	}
	return eachStruct(value, func(rv reflect.Value) error {
		field := rv.FieldByIndex(m.extIndex)
		blob := modulekit.Extensions(field.String())
		if err := b.ValidateCreate(withStore(recordContext(ctx, rv), s), blob); err != nil {
			return err
		}
		values, err := blob.Map()
		if err != nil {
			return err
		}
		field.SetString(string(modulekit.FromMap(values)))
		return nil
	})
}

// filterRead removes hidden values from every Extensible record loaded into
// dest, unless the read asked for them (an export).
func (s *GormStore) filterRead(ctx context.Context, dest any) error {
	if modulekit.HiddenFieldsIncluded(ctx) {
		return nil
	}
	b, m, ok, err := s.bindingFor(structType(dest))
	if err != nil || !ok {
		return err
	}
	return eachStruct(dest, func(rv reflect.Value) error {
		field := rv.FieldByIndex(m.extIndex)
		filtered, err := b.Filter(withStore(recordContext(ctx, rv), s), modulekit.Extensions(field.String()))
		if err != nil {
			return err
		}
		field.SetString(string(filtered))
		return nil
	})
}

// ExtRow is one row's primary key and stored extensions.
type ExtRow struct {
	PK     any
	Tenant string
	Blob   modulekit.Extensions
}

// context returns ctx carrying the row's tenant when ctx has none (a
// system-context write spans tenants; each row's definitions are its own
// tenant's).
func (r ExtRow) context(ctx context.Context) context.Context {
	if r.Tenant != "" && tenant.IDFromContext(ctx) == "" {
		return tenant.WithTenantID(ctx, r.Tenant)
	}
	return ctx
}

func (m *extModel) columns() []string {
	cols := []string{m.pkColumn, m.extColumn}
	if m.hasTenant {
		cols = append(cols, "tenant_id")
	}
	return cols
}

func (m *extModel) rows(raw []map[string]any) []ExtRow {
	rows := make([]ExtRow, len(raw))
	for i, r := range raw {
		rows[i] = ExtRow{PK: r[m.pkColumn], Tenant: asText(r["tenant_id"]), Blob: modulekit.Extensions(asText(r[m.extColumn]))}
	}
	return rows
}

// lockedRows reads the primary key and extensions of every row matching
// conditions, locking them on PostgreSQL. On SQLite the transaction is
// serializable in every journal mode: a merge whose read went stale fails
// with SQLITE_BUSY or SQLITE_BUSY_SNAPSHOT rather than overwriting.
func lockedRows(query *gorm.DB, model any, m *extModel) ([]ExtRow, error) {
	if query.Dialector.Name() == "postgres" {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var raw []map[string]any
	if err := query.Model(model).Select(m.columns()).Find(&raw).Error; err != nil {
		return nil, err
	}
	return m.rows(raw), nil
}

func asText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	default:
		return fmt.Sprint(t)
	}
}

// updateExtensible is Update for a change that includes the extensions
// column: a per-row, locked read-modify-write, so the required rule is checked
// against each row's stored value and hidden values are carried forward.
func (s *GormStore) updateExtensible(ctx context.Context, b ExtensionBinding, m *extModel, model any,
	changes map[string]any, conditions []modulekit.Condition) error {
	next := changes[m.extColumn]
	return translateError(s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inner := &GormStore{db: tx, shared: s.shared, inTx: true}
		query, err := inner.apply(ctx, structType(model), conditions)
		if err != nil {
			return err
		}
		rows, err := lockedRows(query, model, m)
		if err != nil {
			return err
		}
		if s.shared.afterExtRead != nil {
			op := "merge"
			if _, erase := next.(modulekit.ExtensionsErasure); erase {
				op = "erase"
			}
			s.shared.afterExtRead(op)
		}
		for _, row := range rows {
			rctx := withStore(row.context(ctx), inner)
			var merged modulekit.Extensions
			switch v := next.(type) {
			case modulekit.ExtensionsErasure:
				merged, err = b.ErasePersonal(rctx, row.Blob)
			case modulekit.Extensions:
				merged, err = b.Merge(rctx, row.Blob, v)
			case *modulekit.Extensions:
				merged, err = b.Merge(rctx, row.Blob, *v)
			case string:
				merged, err = b.Merge(rctx, row.Blob, modulekit.Extensions(v))
			default:
				return fmt.Errorf("%w: column %s must be set to modulekit.Extensions or ErasePersonalFields, got %T",
					modulekit.ErrExtensionValue, m.extColumn, next)
			}
			if err != nil {
				return err
			}
			per := make(map[string]any, len(changes))
			for k, v := range changes {
				per[k] = v
			}
			per[m.extColumn] = string(merged)
			if err := tx.WithContext(ctx).Model(model).Where(m.pkColumn+" = ?", row.PK).Updates(per).Error; err != nil {
				return err
			}
		}
		return nil
	}))
}

// ScanExtensions returns up to limit rows of model's table in the tenant in
// ctx, ordered by primary key, starting after the key after (nil for the
// first page). Platform-internal: purge, backfill, stats and the
// missing-entity listing page through a module's table with it. It reads
// stored blobs unfiltered.
func (s *GormStore) ScanExtensions(ctx context.Context, model any, after any, limit int) ([]ExtRow, error) {
	m, err := s.extModelOf(structType(model))
	if err != nil {
		return nil, err
	}
	query := s.db.WithContext(ctx).Model(model).Select(m.columns()).
		Order(clause.OrderByColumn{Column: clause.Column{Name: m.pkColumn}}).Limit(limit)
	if after != nil {
		cursor, err := m.cursor(after)
		if err != nil {
			return nil, err
		}
		query = query.Where(m.pkColumn+" > ?", cursor)
	}
	var raw []map[string]any
	if err := query.Find(&raw).Error; err != nil {
		return nil, translateError(err)
	}
	return m.rows(raw), nil
}

// RewriteExtensions applies fn to the stored extensions of the rows with the
// given primary keys, in one transaction, through the same locked
// read-modify-write as a module's Update. fn returns the new blob and whether
// it changed. It returns how many rows changed.
func (s *GormStore) RewriteExtensions(ctx context.Context, model any, pks []any,
	fn func(modulekit.Extensions) (modulekit.Extensions, bool, error)) (int, error) {
	m, err := s.extModelOf(structType(model))
	if err != nil {
		return 0, err
	}
	if len(pks) == 0 {
		return 0, nil
	}
	changed := 0
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rows, err := lockedRows(tx.WithContext(ctx).Where(m.pkColumn+" IN ?", pks), model, m)
		if err != nil {
			return err
		}
		for _, row := range rows {
			next, did, err := fn(row.Blob)
			if err != nil {
				return err
			}
			if !did {
				continue
			}
			if err := tx.WithContext(ctx).Model(model).Where(m.pkColumn+" = ?", row.PK).
				Update(m.extColumn, string(next)).Error; err != nil {
				return err
			}
			changed++
		}
		return nil
	})
	return changed, translateError(err)
}

// buildExtCondition renders a Condition on a custom field (modulekit.ExtField)
// for the engine in use. The key is checked against the tenant's live fields
// first, so it is a validated identifier before it reaches SQL, and a filter
// on a deleted field's hidden values is refused rather than answered.
func (s *GormStore) buildExtCondition(ctx context.Context, t reflect.Type, key string, cond modulekit.Condition) (string, []any, error) {
	b, m, ok, err := s.bindingFor(t)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", nil, fmt.Errorf("%w: %q: %s carries no custom fields", modulekit.ErrUnknownExtension, key, t)
	}
	typ, err := b.FieldType(withStore(ctx, s), key)
	if err != nil {
		return "", nil, err
	}
	switch cond.Op {
	case modulekit.OpEqual, modulekit.OpNotEqual, modulekit.OpIn:
		switch typ {
		case modulekit.SettingDuration, modulekit.SettingStringList:
			return "", nil, fmt.Errorf("%w: custom field %q of type %s cannot be filtered", modulekit.ErrUnsupportedOperator, key, typ)
		}
	case modulekit.OpGreaterThan, modulekit.OpGreaterEqual, modulekit.OpLessThan, modulekit.OpLessEqual:
		if typ != modulekit.SettingInt && typ != modulekit.FieldDate {
			return "", nil, fmt.Errorf("%w: ordered comparison on custom field %q of type %s; only int and date support it (use a scaled int for decimals)",
				modulekit.ErrUnsupportedOperator, key, typ)
		}
	default:
		return "", nil, fmt.Errorf("%w: %q on custom field %q", modulekit.ErrUnsupportedOperator, cond.Op, key)
	}

	postgres := s.db.Dialector.Name() == "postgres"
	var expr string
	if postgres {
		expr = fmt.Sprintf("(%s::jsonb ->> '%s')", m.extColumn, key)
		if typ == modulekit.SettingInt {
			// Guarded: PostgreSQL does not promise to apply the tenant
			// predicate before this expression, and another tenant may hold a
			// non-number under the same key. An unguarded cast would fail the
			// whole query for this tenant.
			expr = fmt.Sprintf("(CASE WHEN jsonb_typeof(%s::jsonb -> '%s') = 'number' THEN %s::numeric END)",
				m.extColumn, key, expr)
		}
	} else {
		expr = fmt.Sprintf("json_extract(%s, '$.%s')", m.extColumn, key)
	}
	convert := func(v any) (any, error) { return extParam(typ, postgres, v) }
	if cond.Op == modulekit.OpIn {
		rv := reflect.ValueOf(cond.Value)
		if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
			return "", nil, fmt.Errorf("%w: IN needs a slice", modulekit.ErrUnsupportedOperator)
		}
		params := make([]any, rv.Len())
		for i := range params {
			p, err := convert(rv.Index(i).Interface())
			if err != nil {
				return "", nil, err
			}
			params[i] = p
		}
		return expr + " IN ?", []any{params}, nil
	}
	p, err := convert(cond.Value)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("%s %s ?", expr, cond.Op), []any{p}, nil
}

// extParam converts a filter value to what the engine's JSON accessor
// compares against: PostgreSQL's ->> yields text (bigint after the cast);
// SQLite's json_extract yields an integer for numbers and 1/0 for booleans.
func extParam(typ modulekit.SettingType, postgres bool, v any) (any, error) {
	bad := func() error {
		return fmt.Errorf("%w: filter value of type %T for a custom field of type %s", modulekit.ErrUnsupportedOperator, v, typ)
	}
	switch typ {
	case modulekit.SettingBool:
		b, ok := v.(bool)
		if !ok {
			return nil, bad()
		}
		if postgres {
			if b {
				return "true", nil
			}
			return "false", nil
		}
		if b {
			return 1, nil
		}
		return 0, nil
	case modulekit.SettingInt:
		switch n := v.(type) {
		case int:
			return int64(n), nil
		case int32:
			return int64(n), nil
		case int64:
			return n, nil
		}
		return nil, bad()
	default:
		s, ok := v.(string)
		if !ok {
			return nil, bad()
		}
		return s, nil
	}
}

// normalizeExtensionsKey returns changes with the extensions column under its
// column name, whether the caller wrote "extensions" or "Extensions". The
// caller's map is not modified.
func normalizeExtensionsKey(changes map[string]any, m *extModel, shape *tableShape) map[string]any {
	k, touches := shape.touches(changes, m.extColumn)
	if !touches || k == m.extColumn {
		return changes
	}
	out := make(map[string]any, len(changes))
	for k2, v2 := range changes {
		out[k2] = v2
	}
	delete(out, k)
	out[m.extColumn] = changes[k]
	return out
}

type storeKey struct{}

// withStore records the handle a binding call is made through, so the
// definitions it needs are read on the same connection and in the same
// transaction as the module's own statement. Reading them on another pooled
// connection would wait on the module's own transaction under SQLite's
// database lock.
func withStore(ctx context.Context, s *GormStore) context.Context {
	return context.WithValue(ctx, storeKey{}, s)
}

// StoreFrom returns the handle a binding call was made through, if any.
func StoreFrom(ctx context.Context) (modulekit.Store, bool) {
	s, ok := ctx.Value(storeKey{}).(*GormStore)
	return s, ok
}
