package customfields

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/getkayan/kayan/core/tenant"

	"github.com/sannados/sannad/internal/kernel/settingschema"
	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/pkg/modulekit"
)

// Tables is the platform's access to a Storage: kernel module's table:
// paging by primary key and the locked read-modify-write. Implemented by
// *storage.GormStore, including its transactional handles.
type Tables interface {
	ScanExtensions(ctx context.Context, model any, after any, limit int) ([]storage.ExtRow, error)
	RewriteExtensions(ctx context.Context, model any, pks []any,
		fn func(modulekit.Extensions) (modulekit.Extensions, bool, error)) (int, error)
}

// ShapeChecker refuses an Extensible model the adapter cannot handle, and
// records its table so other struct types over it are held to the same rules.
type ShapeChecker interface {
	RegisterExtensibleModel(model any) error
}

// Event is what the auditor receives. It carries definitions, never values;
// a personal field's backfill is recorded as present, not by value.
type Event struct {
	Type       string // customfields.changed, .deleted, .restored, .purged, .backfilled
	TenantID   string
	Actor      string
	Module     string
	EntityType string
	Key        string
	Before     *modulekit.CustomFieldDef
	After      *modulekit.CustomFieldDef
	Backfill   string // "", "present", or the value for a non-personal field
	Rows       int
	Err        error
}

// Auditor records definition changes.
type Auditor func(ctx context.Context, event Event)

// Config wires a Service.
type Config struct {
	Store  modulekit.Store
	Tables Tables
	Shape  ShapeChecker
	Audit  Auditor
	TTL    time.Duration
}

// DefaultTTL bounds cross-process staleness of cached definitions, as for
// settings.
const DefaultTTL = 5 * time.Second

// BatchSize is the rows per transaction for purge and backfill.
const BatchSize = 200

type typeInfo struct {
	module    string
	name      string
	desc      string
	maxFields int
	storage   modulekit.StorageMode
	model     any // nil for Storage: own
	purger    modulekit.CustomFieldPurger
}

type cacheEntry struct {
	defs    defSet
	expires time.Time
}

// Service is the custom fields store.
type Service struct {
	store  modulekit.Store
	tables Tables
	shape  ShapeChecker
	audit  Auditor
	ttl    time.Duration
	now    func() time.Time

	mu      sync.RWMutex
	types   map[string]*typeInfo       // module + "\x00" + type
	byModel map[reflect.Type]*typeInfo // Storage: kernel models
	cache   map[string]cacheEntry      // tenant + "\x00" + module + "\x00" + type
	gen     map[string]uint64
}

// New builds a Service.
func New(cfg Config) *Service {
	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Service{
		store: cfg.Store, tables: cfg.Tables, shape: cfg.Shape, audit: cfg.Audit, ttl: ttl, now: time.Now,
		types: map[string]*typeInfo{}, byModel: map[reflect.Type]*typeInfo{},
		cache: map[string]cacheEntry{}, gen: map[string]uint64{},
	}
}

func typeKey(module, name string) string { return module + "\x00" + name }

var typeNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

var extensibleIface = reflect.TypeOf((*modulekit.Extensible)(nil)).Elem()

// Register records a module's extensible types and checks them against its
// models. Called for every module before it is installed.
func (s *Service) Register(desc modulekit.Descriptor, models []any, module any) error {
	if len(desc.Extends) == 0 {
		for _, m := range models {
			if e, ok := m.(modulekit.Extensible); ok {
				return fmt.Errorf("%w: module %s: model %T is Extensible (%q) but the module declares no Extends",
					modulekit.ErrInvalidExtensible, desc.ID, m, e.EntityType())
			}
		}
		return nil
	}
	if desc.Storage != modulekit.StorageKernel && desc.Storage != modulekit.StorageOwn {
		return fmt.Errorf("%w: module %s declares extensible types but has Storage %q; only kernel and own storage have rows",
			modulekit.ErrInvalidExtensible, desc.ID, desc.Storage)
	}
	purger, _ := module.(modulekit.CustomFieldPurger)
	if desc.Storage == modulekit.StorageOwn && purger == nil {
		return fmt.Errorf("%w: module %s has Storage: own and declares extensible types, so it must implement modulekit.CustomFieldPurger",
			modulekit.ErrInvalidExtensible, desc.ID)
	}
	declared := map[string]*typeInfo{}
	for _, t := range desc.Extends {
		if !typeNamePattern.MatchString(t.Name) {
			return fmt.Errorf("%w: module %s: type name %q must be lower snake_case", modulekit.ErrInvalidExtensible, desc.ID, t.Name)
		}
		if declared[t.Name] != nil {
			return fmt.Errorf("%w: module %s declares type %q twice", modulekit.ErrInvalidExtensible, desc.ID, t.Name)
		}
		if t.MaxFields <= 0 {
			return fmt.Errorf("%w: module %s type %q must declare a positive MaxFields", modulekit.ErrInvalidExtensible, desc.ID, t.Name)
		}
		declared[t.Name] = &typeInfo{module: desc.ID, name: t.Name, desc: t.Description, maxFields: t.MaxFields,
			storage: desc.Storage, purger: purger}
	}
	for _, m := range models {
		e, ok := m.(modulekit.Extensible)
		if !ok {
			continue
		}
		info := declared[e.EntityType()]
		if info == nil {
			return fmt.Errorf("%w: module %s: model %T names entity type %q, which the module does not declare in Extends",
				modulekit.ErrInvalidExtensible, desc.ID, m, e.EntityType())
		}
		if desc.Storage != modulekit.StorageKernel {
			continue
		}
		if info.model != nil {
			return fmt.Errorf("%w: module %s: two models name entity type %q", modulekit.ErrInvalidExtensible, desc.ID, e.EntityType())
		}
		if s.shape != nil {
			if err := s.shape.RegisterExtensibleModel(m); err != nil {
				return fmt.Errorf("module %s: %w", desc.ID, err)
			}
		}
		info.model = m
	}
	if desc.Storage == modulekit.StorageKernel {
		for name, info := range declared {
			if info.model == nil {
				return fmt.Errorf("%w: module %s declares entity type %q but no Extensible model in ScopedModels names it",
					modulekit.ErrInvalidExtensible, desc.ID, name)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, info := range declared {
		s.types[typeKey(desc.ID, name)] = info
		if info.model != nil {
			s.byModel[structType(info.model)] = info
		}
	}
	return nil
}

func structType(v any) reflect.Type {
	t := reflect.TypeOf(v)
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice) {
		t = t.Elem()
	}
	return t
}

func (s *Service) typeOf(module, name string) (*typeInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	info := s.types[typeKey(module, name)]
	if info == nil {
		return nil, fmt.Errorf("%w: %s/%s", ErrUnknownType, module, name)
	}
	return info, nil
}

// declares reports whether module declares entity type name.
func (s *Service) declares(module, name string) bool {
	_, err := s.typeOf(module, name)
	return err == nil
}

func requireTenant(ctx context.Context) (string, error) {
	id := tenant.IDFromContext(ctx)
	if id == "" {
		return "", ErrNeedsTenant
	}
	return id, nil
}

// definitions returns the tenant's definitions for (module, type), cached.
func (s *Service) definitions(ctx context.Context, module, name string) (defSet, error) {
	tenantID, err := requireTenant(ctx)
	if err != nil {
		return nil, err
	}
	key := tenantID + "\x00" + typeKey(module, name)
	s.mu.RLock()
	entry, ok := s.cache[key]
	gen := s.gen[key]
	s.mu.RUnlock()
	if ok && s.now().Before(entry.expires) {
		return entry.defs, nil
	}
	// Read through the statement's own handle when the adapter supplies one:
	// same connection, same transaction as the module's write.
	store := s.store
	if st, ok := storage.StoreFrom(ctx); ok {
		store = st
	}
	defs, err := s.load(ctx, store, module, name)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	// A load that raced a local write does not overwrite the invalidation.
	if s.gen[key] == gen {
		s.cache[key] = cacheEntry{defs: defs, expires: s.now().Add(s.ttl)}
	}
	s.mu.Unlock()
	return defs, nil
}

func (s *Service) load(ctx context.Context, store modulekit.Store, module, name string) (defSet, error) {
	var rows []Field
	if err := store.Find(ctx, &rows, modulekit.Where("module_id", module), modulekit.Where("entity_type", name)); err != nil {
		return nil, fmt.Errorf("customfields: read definitions of %s/%s: %w", module, name, err)
	}
	defs := make(defSet, len(rows))
	for _, row := range rows {
		d, err := row.decode()
		if err != nil {
			return nil, err
		}
		defs[d.Key] = d
	}
	return defs, nil
}

func (s *Service) invalidate(tenantID, module, name string) {
	key := tenantID + "\x00" + typeKey(module, name)
	s.mu.Lock()
	delete(s.cache, key)
	s.gen[key]++
	s.mu.Unlock()
}

// --- storage.ExtensionPolicy -------------------------------------------------

type binding struct {
	svc    *Service
	module string
	name   string
}

// Binding implements storage.ExtensionPolicy.
func (s *Service) Binding(t reflect.Type) (storage.ExtensionBinding, bool) {
	s.mu.RLock()
	info := s.byModel[t]
	s.mu.RUnlock()
	if info == nil {
		return nil, false
	}
	return &binding{svc: s, module: info.module, name: info.name}, true
}

func (b *binding) defs(ctx context.Context) (defSet, error) {
	return b.svc.definitions(ctx, b.module, b.name)
}

func (b *binding) ValidateCreate(ctx context.Context, next modulekit.Extensions) error {
	ds, err := b.defs(ctx)
	if err != nil {
		return err
	}
	return ds.validateCreate(next)
}

func (b *binding) Merge(ctx context.Context, stored, next modulekit.Extensions) (modulekit.Extensions, error) {
	ds, err := b.defs(ctx)
	if err != nil {
		return "", err
	}
	return ds.merge(stored, next)
}

func (b *binding) ErasePersonal(ctx context.Context, stored modulekit.Extensions) (modulekit.Extensions, error) {
	ds, err := b.svc.fresh(ctx, b.module, b.name)
	if err != nil {
		return "", err
	}
	return ds.erasePersonal(stored)
}

func (b *binding) Filter(ctx context.Context, stored modulekit.Extensions) (modulekit.Extensions, error) {
	ds, err := b.defs(ctx)
	if err != nil {
		return "", err
	}
	return ds.filter(stored)
}

func (b *binding) FieldType(ctx context.Context, key string) (modulekit.SettingType, error) {
	ds, err := b.defs(ctx)
	if err != nil {
		return "", err
	}
	d, ok := ds.live(key)
	if !ok {
		return "", fmt.Errorf("%w: %q on %s/%s", modulekit.ErrUnknownExtension, key, b.module, b.name)
	}
	return d.Type, nil
}

// --- Module handle -------------------------------------------------------------

// Handle returns the CustomFields handle bound to moduleID.
func (s *Service) Handle(moduleID string) modulekit.CustomFields {
	return &handle{svc: s, module: moduleID}
}

type handle struct {
	svc    *Service
	module string
}

func (h *handle) defs(ctx context.Context, entityType string) (defSet, error) {
	if _, err := h.svc.typeOf(h.module, entityType); err != nil {
		return nil, err
	}
	return h.svc.definitions(ctx, h.module, entityType)
}

func (h *handle) Describe(ctx context.Context, entityType string) ([]modulekit.CustomFieldDef, error) {
	ds, err := h.defs(ctx, entityType)
	if err != nil {
		return nil, err
	}
	return describe(ds), nil
}

func (h *handle) Validate(ctx context.Context, entityType string, stored, next modulekit.Extensions) error {
	ds, err := h.defs(ctx, entityType)
	if err != nil {
		return err
	}
	if stored == "" {
		return ds.validateCreate(next)
	}
	_, err = ds.merge(stored, next)
	return err
}

func (h *handle) Merge(ctx context.Context, entityType string, stored, next modulekit.Extensions) (modulekit.Extensions, error) {
	ds, err := h.defs(ctx, entityType)
	if err != nil {
		return "", err
	}
	return ds.merge(stored, next)
}

func (h *handle) ErasePersonal(ctx context.Context, entityType string, stored modulekit.Extensions) (modulekit.Extensions, error) {
	if _, err := h.svc.typeOf(h.module, entityType); err != nil {
		return "", err
	}
	ds, err := h.svc.fresh(ctx, h.module, entityType)
	if err != nil {
		return "", err
	}
	return ds.erasePersonal(stored)
}

func (h *handle) Filter(ctx context.Context, entityType string, stored modulekit.Extensions) (modulekit.Extensions, error) {
	ds, err := h.defs(ctx, entityType)
	if err != nil {
		return "", err
	}
	return ds.filter(stored)
}

func describe(ds defSet) []modulekit.CustomFieldDef {
	out := make([]modulekit.CustomFieldDef, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.CustomFieldDef)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// --- Definition changes --------------------------------------------------------

// FieldInput is an admin's create or update of one field.
type FieldInput struct {
	Type         modulekit.SettingType        `json:"type"`
	Required     bool                         `json:"required"`
	Constraints  modulekit.SettingConstraints `json:"constraints"`
	Label        modulekit.LocalizedText      `json:"label"`
	Description  modulekit.LocalizedText      `json:"description"`
	PersonalData *bool                        `json:"personal_data"`
	InEvents     *bool                        `json:"in_events"`
	Backfill     json.RawMessage              `json:"backfill,omitempty"`
}

var fieldTypes = map[modulekit.SettingType]bool{
	modulekit.SettingBool: true, modulekit.SettingInt: true, modulekit.SettingDecimal: true,
	modulekit.SettingString: true, modulekit.SettingEnum: true, modulekit.SettingDuration: true,
	modulekit.SettingStringList: true, modulekit.FieldDate: true,
}

func invalidDef(key, format string, args ...any) error {
	return fmt.Errorf("%w: %q: %s", ErrInvalidDefinition, key, fmt.Sprintf(format, args...))
}

func (in FieldInput) check(key string) error {
	if err := settingschema.CheckKey("custom field key", key); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidDefinition, err)
	}
	if !fieldTypes[in.Type] {
		return invalidDef(key, "unknown type %q", in.Type)
	}
	if err := settingschema.ValidateFieldConstraints(modulekit.SettingDef{Key: key, Type: in.Type, Constraints: in.Constraints}); err != nil {
		return invalidDef(key, "%v", err)
	}
	if len(in.Label) == 0 {
		return invalidDef(key, "label needs at least one language")
	}
	for tag, text := range in.Label {
		if tag == "" || text == "" {
			return invalidDef(key, "label entries need a language tag and text")
		}
	}
	for tag := range in.Description {
		if tag == "" {
			return invalidDef(key, "description entries need a language tag")
		}
	}
	if in.PersonalData == nil {
		return invalidDef(key, "personal_data must be declared true or false; it is not defaulted")
	}
	if len(in.Backfill) > 0 {
		if !in.Required {
			return invalidDef(key, "backfill is only for a required field")
		}
		if _, err := settingschema.DecodeField(modulekit.SettingDef{Key: key, Type: in.Type, Constraints: in.Constraints}, in.Backfill); err != nil {
			return invalidDef(key, "backfill does not satisfy the field's type and constraints")
		}
	}
	return nil
}

func encodeJSON(v any) string {
	if v == nil {
		return ""
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

// mutation is one definition change, run inside a revision-guarded
// transaction. It receives the current rows and returns the row to write
// (nil to delete it) and the before and after definitions for the audit.
type mutation func(tx modulekit.Store, cur defSet, row *Field) (write *Field, remove bool, err error)

func (s *Service) mutate(ctx context.Context, actor, module, name, key string, fn mutation) (before, after *def, err error) {
	tenantID, err := requireTenant(ctx)
	if err != nil {
		return nil, nil, err
	}
	err = storage.Retry(ctx, storage.DefaultRetry, func() error {
		before, after = nil, nil
		return s.store.Transact(ctx, func(tx modulekit.Store) error {
			revisions, err := tx.Count(ctx, &Revision{}, modulekit.Where("module_id", module), modulekit.Where("entity_type", name))
			if err != nil {
				return err
			}
			var rows []Field
			if err := tx.Find(ctx, &rows, modulekit.Where("module_id", module), modulekit.Where("entity_type", name)); err != nil {
				return err
			}
			cur := defSet{}
			var existing *Field
			for i := range rows {
				d, err := rows[i].decode()
				if err != nil {
					return err
				}
				cur[d.Key] = d
				if rows[i].FieldKey == key {
					existing = &rows[i]
					before = &d
				}
			}
			write, remove, err := fn(tx, cur, existing)
			if err != nil {
				return err
			}
			if write == nil && !remove {
				return nil // no-op
			}
			conds := []modulekit.Condition{modulekit.Where("module_id", module), modulekit.Where("entity_type", name), modulekit.Where("field_key", key)}
			if existing != nil {
				if err := tx.Delete(ctx, &Field{}, conds...); err != nil {
					return err
				}
			}
			if write != nil {
				write.ModuleID, write.EntityType, write.FieldKey = module, name, key
				write.UpdatedBy, write.UpdatedAt = actor, s.now().UTC()
				if err := tx.Create(ctx, write); err != nil {
					return err
				}
				d, err := write.decode()
				if err != nil {
					return err
				}
				after = &d
			}
			err = tx.Create(ctx, &Revision{ModuleID: module, EntityType: name, Revision: revisions + 1, Actor: actor, CreatedAt: s.now().UTC()})
			if errors.Is(err, modulekit.ErrDuplicate) {
				return ErrConcurrentChange
			}
			return err
		})
	}, nil, ErrConcurrentChange)
	if err == nil {
		s.invalidate(tenantID, module, name)
	}
	return before, after, err
}

func defPtr(d *def) *modulekit.CustomFieldDef {
	if d == nil {
		return nil
	}
	c := d.CustomFieldDef
	return &c
}

func (s *Service) record(ctx context.Context, typ, actor, module, name, key string, before, after *def, rows int, err error) {
	if s.audit == nil {
		return
	}
	tenantID, _ := requireTenant(ctx)
	e := Event{Type: typ, TenantID: tenantID, Actor: actor, Module: module, EntityType: name, Key: key,
		Before: defPtr(before), After: defPtr(after), Rows: rows, Err: err}
	if after != nil && len(after.Backfill) > 0 {
		if after.PersonalData {
			e.Backfill = "present"
		} else {
			e.Backfill = string(after.Backfill)
		}
	}
	s.audit(ctx, e)
}

// PutResult reports a create or update.
type PutResult struct {
	Field      modulekit.CustomFieldDef `json:"field"`
	Created    bool                     `json:"created"`
	Backfilled int                      `json:"backfilled"`
}

// Put creates or updates a field. A required field with a backfill value is
// then written into every existing entity that lacks it.
func (s *Service) Put(ctx context.Context, actor, module, name, key string, in FieldInput) (PutResult, error) {
	info, err := s.typeOf(module, name)
	if err != nil {
		return PutResult{}, err
	}
	if err := in.check(key); err != nil {
		return PutResult{}, err
	}
	if len(in.Backfill) > 0 && info.storage != modulekit.StorageKernel {
		return PutResult{}, invalidDef(key, "backfill is offered only for Storage: kernel modules")
	}
	inEvents := true
	if in.InEvents != nil {
		inEvents = *in.InEvents
	}
	var created bool
	before, after, err := s.mutate(ctx, actor, module, name, key, func(tx modulekit.Store, cur defSet, existing *Field) (*Field, bool, error) {
		if existing != nil {
			old := cur[key]
			switch {
			case old.State != modulekit.FieldLive:
				return nil, false, ErrFieldKeyPending
			case old.Type != in.Type:
				return nil, false, ErrTypeChange
			case old.PersonalData && !*in.PersonalData:
				return nil, false, ErrPersonalDataDowngrade
			}
		} else if len(cur) >= info.maxFields {
			return nil, false, fmt.Errorf("%w (%d, deleted fields not yet purged included)", ErrTooManyFields, info.maxFields)
		}
		created = existing == nil
		return &Field{
			Type: string(in.Type), Required: in.Required, ConstraintsJSON: encodeJSON(in.Constraints),
			LabelJSON: encodeJSON(in.Label), DescriptionJSON: encodeJSON(in.Description),
			PersonalData: *in.PersonalData, InEvents: inEvents, BackfillJSON: string(in.Backfill),
			State: string(modulekit.FieldLive),
		}, false, nil
	})
	s.record(ctx, "customfields.changed", actor, module, name, key, before, after, 0, err)
	if err != nil {
		return PutResult{}, err
	}
	result := PutResult{Field: after.CustomFieldDef, Created: created}
	if len(after.Backfill) > 0 {
		n, err := s.backfill(ctx, info, key, after.Backfill)
		s.record(ctx, "customfields.backfilled", actor, module, name, key, nil, after, n, err)
		result.Backfilled = n
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

func (s *Service) transition(ctx context.Context, typ, actor, module, name, key string,
	next func(state modulekit.FieldState) (modulekit.FieldState, error)) (*def, error) {
	if _, err := s.typeOf(module, name); err != nil {
		return nil, err
	}
	before, after, err := s.mutate(ctx, actor, module, name, key, func(tx modulekit.Store, cur defSet, existing *Field) (*Field, bool, error) {
		if existing == nil {
			return nil, false, fmt.Errorf("%w: %q", ErrUnknownField, key)
		}
		to, err := next(modulekit.FieldState(existing.State))
		if err != nil {
			return nil, false, err
		}
		if string(to) == existing.State {
			return nil, false, nil
		}
		row := *existing
		row.State = string(to)
		return &row, false, nil
	})
	if after != nil || err != nil {
		s.record(ctx, typ, actor, module, name, key, before, after, 0, err)
	}
	if after == nil {
		return before, err
	}
	return after, err
}

// Delete marks a field deleted. Its values stay in the rows, hidden.
func (s *Service) Delete(ctx context.Context, actor, module, name, key string) (modulekit.CustomFieldDef, error) {
	d, err := s.transition(ctx, "customfields.deleted", actor, module, name, key, func(st modulekit.FieldState) (modulekit.FieldState, error) {
		if st == modulekit.FieldLive {
			return modulekit.FieldDeleted, nil
		}
		return st, nil
	})
	if err != nil {
		return modulekit.CustomFieldDef{}, err
	}
	return d.CustomFieldDef, nil
}

// Restore brings a deleted, unpurged field back, values included.
func (s *Service) Restore(ctx context.Context, actor, module, name, key string) (modulekit.CustomFieldDef, error) {
	d, err := s.transition(ctx, "customfields.restored", actor, module, name, key, func(st modulekit.FieldState) (modulekit.FieldState, error) {
		switch st {
		case modulekit.FieldDeleted:
			return modulekit.FieldLive, nil
		case modulekit.FieldPurging:
			return st, fmt.Errorf("%w: a purge has started and values are partly destroyed", ErrInvalidTransition)
		default:
			return st, fmt.Errorf("%w: the field is live", ErrInvalidTransition)
		}
	})
	if err != nil {
		return modulekit.CustomFieldDef{}, err
	}
	return d.CustomFieldDef, nil
}

// PurgeResult reports a purge. Freed is false while the key is quarantined:
// the values are gone, the field stays purging, and a later Purge frees it.
type PurgeResult struct {
	Rows      int        `json:"rows"`
	Freed     bool       `json:"freed"`
	FreeAfter *time.Time `json:"free_after,omitempty"`
}

// quarantine is how long a purged key stays reserved after the field entered
// purging. Another process may hold definitions cached from before the
// delete for up to the TTL, and would accept a write of the key as live;
// twice the TTL also absorbs clock skew between processes. A purge pass after
// the quarantine removes anything written in it.
func (s *Service) quarantine() time.Duration { return 2 * s.ttl }

// Purge destroys a deleted field's values and frees its key. It moves the
// field to purging (from then on it cannot be restored), removes the key from
// every row in batches through the locked read-modify-write, and drops the
// definition in a transaction that first confirms no row still holds the key.
// Interrupted, it resumes when called again: only from purging.
func (s *Service) Purge(ctx context.Context, actor, module, name, key string) (PurgeResult, error) {
	info, err := s.typeOf(module, name)
	if err != nil {
		return PurgeResult{}, err
	}
	if _, err := s.transition(ctx, "customfields.purge_started", actor, module, name, key, func(st modulekit.FieldState) (modulekit.FieldState, error) {
		switch st {
		case modulekit.FieldDeleted, modulekit.FieldPurging:
			return modulekit.FieldPurging, nil
		default:
			return st, fmt.Errorf("%w: delete the field before purging it", ErrInvalidTransition)
		}
	}); err != nil {
		return PurgeResult{}, err
	}
	total, err := s.purgeRows(ctx, info, key)
	result := PurgeResult{Rows: total}
	if err == nil {
		var freeAfter time.Time
		freeAfter, err = s.dropPurged(ctx, info, actor, key)
		if errors.Is(err, errQuarantined) {
			result.FreeAfter, err = &freeAfter, nil
		} else if err == nil {
			result.Freed = true
		}
	}
	s.record(ctx, "customfields.purged", actor, module, name, key, nil, nil, total, err)
	return result, err
}

var errQuarantined = errors.New("customfields: purged key still quarantined")

func (s *Service) purgeRows(ctx context.Context, info *typeInfo, key string) (int, error) {
	if info.storage == modulekit.StorageOwn {
		return 0, info.purger.PurgeCustomField(ctx, info.name, key)
	}
	remove := func(blob modulekit.Extensions) (modulekit.Extensions, bool, error) {
		values, err := blob.Map()
		if err != nil {
			return blob, false, err
		}
		if _, ok := values[key]; !ok {
			return blob, false, nil
		}
		delete(values, key)
		return modulekit.FromMap(values), true, nil
	}
	return s.eachBatch(ctx, s.tables, info, func(batch []storage.ExtRow) (int, error) {
		var pks []any
		for _, row := range batch {
			if holds(row.Blob, key) {
				pks = append(pks, row.PK)
			}
		}
		return s.rewrite(ctx, s.tables, info, pks, remove)
	})
}

func (s *Service) rewrite(ctx context.Context, tables Tables, info *typeInfo, pks []any,
	fn func(modulekit.Extensions) (modulekit.Extensions, bool, error)) (int, error) {
	if len(pks) == 0 {
		return 0, nil
	}
	var n int
	err := storage.Retry(ctx, storage.DefaultRetry, func() error {
		var err error
		n, err = tables.RewriteExtensions(ctx, info.model, pks, fn)
		return err
	}, nil)
	return n, err
}

func holds(blob modulekit.Extensions, key string) bool {
	values, err := blob.Map()
	if err != nil {
		return false
	}
	raw, ok := values[key]
	return ok && string(raw) != "null"
}

// eachBatch pages through a kernel-store module's table by primary key.
func (s *Service) eachBatch(ctx context.Context, tables Tables, info *typeInfo, fn func([]storage.ExtRow) (int, error)) (int, error) {
	var after any
	total := 0
	for {
		batch, err := tables.ScanExtensions(ctx, info.model, after, BatchSize)
		if err != nil {
			return total, err
		}
		if len(batch) == 0 {
			return total, nil
		}
		n, err := fn(batch)
		total += n
		if err != nil {
			return total, err
		}
		after = batch[len(batch)-1].PK
		if len(batch) < BatchSize {
			return total, nil
		}
	}
}

// dropPurged drops the definition, in a transaction that first confirms no
// row still holds the key, and only once the quarantine since the field
// entered purging has passed.
//
// In this process no write path can add the key while the field is purging:
// it is not live, so writes of it are refused, and merges carry forward only
// what a row already holds. Another process, though, may still hold the
// definitions it cached while the field was live, for up to the TTL, and
// accept a write of the key. The quarantine outlasts that cache, so the purge
// pass that precedes the drop removes such a write, and the holder check
// catches one that raced the pass. The residual case is a module transaction
// that wrote the key with stale definitions and is still uncommitted after the
// quarantine (ADR 0010 implementation note 8).
func (s *Service) dropPurged(ctx context.Context, info *typeInfo, actor, key string) (time.Time, error) {
	const passes = 3
	var freeAfter time.Time
	for attempt := 1; ; attempt++ {
		_, _, err := s.mutate(ctx, actor, info.module, info.name, key, func(tx modulekit.Store, cur defSet, existing *Field) (*Field, bool, error) {
			if existing == nil {
				return nil, false, nil // already dropped by a concurrent purge
			}
			if existing.State != string(modulekit.FieldPurging) {
				return nil, false, fmt.Errorf("%w: the field left purging", ErrInvalidTransition)
			}
			freeAfter = existing.UpdatedAt.Add(s.quarantine())
			if s.now().Before(freeAfter) {
				return nil, false, errQuarantined
			}
			if info.storage == modulekit.StorageKernel {
				tables, ok := tx.(Tables)
				if !ok {
					return nil, false, errors.New("customfields: the kernel store cannot scan module tables in a transaction")
				}
				holders, err := s.eachBatch(ctx, tables, info, func(batch []storage.ExtRow) (int, error) {
					n := 0
					for _, row := range batch {
						if holds(row.Blob, key) {
							n++
						}
					}
					return n, nil
				})
				if err != nil {
					return nil, false, err
				}
				if holders > 0 {
					return nil, false, errHoldersRemain
				}
			}
			return nil, true, nil
		})
		if !errors.Is(err, errHoldersRemain) || attempt == passes {
			return freeAfter, err
		}
		if _, err := s.purgeRows(ctx, info, key); err != nil {
			return freeAfter, err
		}
	}
}

var errHoldersRemain = errors.New("customfields: rows still hold the purged key; purge again")

// backfill writes value into every entity that lacks key.
func (s *Service) backfill(ctx context.Context, info *typeInfo, key string, value json.RawMessage) (int, error) {
	add := func(blob modulekit.Extensions) (modulekit.Extensions, bool, error) {
		values, err := blob.Map()
		if err != nil {
			return blob, false, err
		}
		if raw, ok := values[key]; ok && string(raw) != "null" {
			return blob, false, nil
		}
		values[key] = value
		next := modulekit.FromMap(values)
		if len(next) > MaxBlobBytes {
			// Writing it would push the row over the limit and refuse every
			// later module write of it. The entity stays missing and listable.
			return blob, false, nil
		}
		return next, true, nil
	}
	return s.eachBatch(ctx, s.tables, info, func(batch []storage.ExtRow) (int, error) {
		var pks []any
		for _, row := range batch {
			if !holds(row.Blob, key) {
				pks = append(pks, row.PK)
			}
		}
		return s.rewrite(ctx, s.tables, info, pks, add)
	})
}

// --- Admin reads -----------------------------------------------------------------

// TypeView describes one extensible type and the tenant's fields on it.
type TypeView struct {
	Module      string                     `json:"module"`
	EntityType  string                     `json:"entity_type"`
	Description string                     `json:"description"`
	MaxFields   int                        `json:"max_fields"`
	Storage     modulekit.StorageMode      `json:"storage"`
	Fields      []modulekit.CustomFieldDef `json:"fields"`
	Schema      map[string]any             `json:"schema,omitempty"`
}

// Types lists every extensible type of every installed module, with the
// tenant's fields.
func (s *Service) Types(ctx context.Context) ([]TypeView, error) {
	if _, err := requireTenant(ctx); err != nil {
		return nil, err
	}
	s.mu.RLock()
	infos := make([]*typeInfo, 0, len(s.types))
	for _, info := range s.types {
		infos = append(infos, info)
	}
	s.mu.RUnlock()
	sort.Slice(infos, func(i, j int) bool {
		return typeKey(infos[i].module, infos[i].name) < typeKey(infos[j].module, infos[j].name)
	})
	out := make([]TypeView, 0, len(infos))
	for _, info := range infos {
		view, err := s.view(ctx, info, false)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, nil
}

// Type describes one extensible type, with a JSON Schema of its live fields.
func (s *Service) Type(ctx context.Context, module, name string) (TypeView, error) {
	info, err := s.typeOf(module, name)
	if err != nil {
		return TypeView{}, err
	}
	return s.view(ctx, info, true)
}

func (s *Service) view(ctx context.Context, info *typeInfo, withSchema bool) (TypeView, error) {
	ds, err := s.load(ctx, s.store, info.module, info.name)
	if err != nil {
		return TypeView{}, err
	}
	view := TypeView{Module: info.module, EntityType: info.name, Description: info.desc,
		MaxFields: info.maxFields, Storage: info.storage, Fields: describe(ds)}
	if withSchema {
		view.Schema = jsonSchema(ds)
	}
	return view, nil
}

func jsonSchema(ds defSet) map[string]any {
	props := map[string]any{}
	var required []string
	for _, d := range ds {
		if d.State != modulekit.FieldLive {
			continue
		}
		p := map[string]any{"title": map[string]string(d.Label)}
		switch d.Type {
		case modulekit.SettingBool:
			p["type"] = "boolean"
		case modulekit.SettingInt:
			p["type"] = "integer"
		case modulekit.SettingStringList:
			p["type"] = "array"
			p["items"] = map[string]any{"type": "string"}
		case modulekit.SettingEnum:
			p["type"] = "string"
			p["enum"] = d.Constraints.Values
		case modulekit.FieldDate:
			p["type"] = "string"
			p["format"] = "date"
		default:
			p["type"] = "string"
		}
		props[d.Key] = p
		if d.Required {
			required = append(required, d.Key)
		}
	}
	sort.Strings(required)
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// FieldStats counts, for one live field, the entities that lack it (when it
// is required) and those whose stored value violates its definition.
type FieldStats struct {
	Key        string `json:"key"`
	Missing    int    `json:"missing"`
	Violations int    `json:"violations"`
}

// Stats scans the module's table once for the tenant. Requested explicitly:
// it reads every row of the type.
func (s *Service) Stats(ctx context.Context, module, name string) ([]FieldStats, error) {
	info, err := s.typeOf(module, name)
	if err != nil {
		return nil, err
	}
	if info.storage != modulekit.StorageKernel {
		return nil, fmt.Errorf("%w: stats are computed only for Storage: kernel modules", ErrUnknownType)
	}
	ds, err := s.load(ctx, s.store, module, name)
	if err != nil {
		return nil, err
	}
	stats := map[string]*FieldStats{}
	for key, d := range ds {
		if d.State == modulekit.FieldLive {
			stats[key] = &FieldStats{Key: key}
		}
	}
	_, err = s.eachBatch(ctx, s.tables, info, func(batch []storage.ExtRow) (int, error) {
		for _, row := range batch {
			values, err := row.Blob.Map()
			if err != nil {
				continue
			}
			for key, st := range stats {
				raw, ok := values[key]
				d := ds[key]
				if !ok || string(raw) == "null" {
					if d.Required {
						st.Missing++
					}
					continue
				}
				if _, err := settingschema.DecodeField(d.settingDef(), raw); err != nil {
					st.Violations++
				}
			}
		}
		return 0, nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]FieldStats, 0, len(stats))
	for _, st := range stats {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// MissingPage lists entity IDs that lack a required field. Next is the
// cursor for the following page, empty at the end. IDs only, never values.
type MissingPage struct {
	IDs  []string `json:"ids"`
	Next string   `json:"next,omitempty"`
}

// Missing pages through entities lacking key, by primary key.
func (s *Service) Missing(ctx context.Context, module, name, key, after string, limit int) (MissingPage, error) {
	info, err := s.typeOf(module, name)
	if err != nil {
		return MissingPage{}, err
	}
	if info.storage != modulekit.StorageKernel {
		return MissingPage{}, fmt.Errorf("%w: listing is offered only for Storage: kernel modules", ErrUnknownType)
	}
	ds, err := s.load(ctx, s.store, module, name)
	if err != nil {
		return MissingPage{}, err
	}
	if d, ok := ds.live(key); !ok || !d.Required {
		return MissingPage{}, fmt.Errorf("%w: %q is not a live required field", ErrUnknownField, key)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	page := MissingPage{IDs: []string{}}
	var cursor any
	if after != "" {
		cursor = after
	}
	for {
		batch, err := s.tables.ScanExtensions(ctx, info.model, cursor, BatchSize)
		if err != nil {
			return MissingPage{}, err
		}
		for _, row := range batch {
			if holds(row.Blob, key) {
				continue
			}
			page.IDs = append(page.IDs, fmt.Sprint(row.PK))
			if len(page.IDs) == limit {
				page.Next = fmt.Sprint(row.PK)
				return page, nil
			}
		}
		if len(batch) < BatchSize {
			return page, nil
		}
		cursor = batch[len(batch)-1].PK
	}
}

// fresh reads definitions uncached, through the statement's own handle when
// the adapter supplies one. Erasure uses it: a definition made personal in
// another process within the cache TTL must still be erased.
func (s *Service) fresh(ctx context.Context, module, name string) (defSet, error) {
	if _, err := requireTenant(ctx); err != nil {
		return nil, err
	}
	store := s.store
	if st, ok := storage.StoreFrom(ctx); ok {
		store = st
	}
	return s.load(ctx, store, module, name)
}
