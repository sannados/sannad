// Package settings stores typed per-tenant module settings and serves them to
// modules through identity-bound handles (ADR 0009).
//
// Value and Revision are tenant-scoped through the ordinary isolation
// callback; nothing here writes a tenant predicate. Schema describes code, not
// tenant data, and is global.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/getkayan/kayan/core/tenant"

	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/kernel/policy"
	"github.com/sannados/sannad/internal/kernel/settingschema"
	"github.com/sannados/sannad/pkg/modulekit"
)

// Value is one stored setting.
type Value struct {
	TenantID      string
	ModuleID      string
	Scope         string
	SettingKey    string
	ValueJSON     string
	SchemaVersion int
	UpdatedBy     string
	UpdatedAt     time.Time
}

func (v *Value) GetTenantID() string   { return v.TenantID }
func (v *Value) SetTenantID(id string) { v.TenantID = id }
func (Value) TableName() string        { return "module_settings" }

// Revision guards concurrent writes to one module's settings in one tenant.
type Revision struct {
	TenantID  string
	ModuleID  string
	Revision  int64
	Actor     string
	CreatedAt time.Time
}

func (r *Revision) GetTenantID() string   { return r.TenantID }
func (r *Revision) SetTenantID(id string) { r.TenantID = id }
func (Revision) TableName() string        { return "module_settings_revisions" }

// Schema is a module's last-registered settings declaration. Global.
type Schema struct {
	ModuleID     string
	Version      int
	Definitions  string
	RegisteredAt time.Time
}

func (Schema) TableName() string { return "module_setting_schemas" }

var (
	// ErrNeedsTenant is returned for a read or write with no tenant, or under
	// a system context, which has no tenant whose value to return.
	ErrNeedsTenant = fmt.Errorf("%w: settings need a tenant and must not be read or written under a system context", modulekit.ErrNoCallContext)

	// ErrUnknownModule is returned for a module that is not installed.
	ErrUnknownModule = errors.New("settings: module not installed")

	// ErrConcurrentChange is returned when another writer committed first.
	ErrConcurrentChange = errors.New("settings: changed concurrently, re-read and retry")
)

// ValueError lists every problem with a write, not only the first.
type ValueError struct {
	Problems map[string]string
}

func (e *ValueError) Error() string {
	keys := make([]string, 0, len(e.Problems))
	for k := range e.Problems {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + ": " + e.Problems[k]
	}
	return modulekit.ErrSettingValue.Error() + ": " + strings.Join(parts, "; ")
}

func (e *ValueError) Unwrap() error { return modulekit.ErrSettingValue }

// Event is what the auditor receives.
type Event struct {
	Type     string // settings.changed, settings.invalidated
	TenantID string
	Actor    string
	Module   string
	Before   map[string]json.RawMessage
	After    map[string]json.RawMessage
	Keys     []string
	Err      error
}

// Auditor records settings events.
type Auditor func(ctx context.Context, event Event)

// Hooks is the dispatch surface the service fires platform points through.
type Hooks interface {
	Validate(ctx context.Context, ref modulekit.HookRef, value any) error
	Notify(ctx context.Context, ref modulekit.HookRef, value any) error
}

// InvalidReporter receives the count of tenants holding an invalid value for
// a module's key after a registration walk (the sannad_settings_invalid gauge).
type InvalidReporter func(moduleID, key string, tenants int)

type module struct {
	version int
	defs    []modulekit.SettingDef
	byKey   map[string]modulekit.SettingDef
}

type cacheEntry struct {
	rows    map[string]Value
	expires time.Time
}

// Service is the settings store.
type Service struct {
	store     modulekit.Store
	hooks     Hooks
	publisher modulekit.EventPublisher
	audit     Auditor
	report    InvalidReporter
	ttl       time.Duration
	now       func() time.Time

	// afterLoad and onRetry are test seams; see modulepolicy for the pattern.
	afterLoad func(actor string)
	onRetry   func(error)

	mu      sync.RWMutex
	modules map[string]*module
	cache   map[string]cacheEntry
	gen     map[string]uint64
}

// Config wires a Service.
type Config struct {
	Store     modulekit.Store
	Hooks     Hooks
	Publisher modulekit.EventPublisher
	Audit     Auditor
	Report    InvalidReporter
	TTL       time.Duration
}

// DefaultTTL bounds cross-process staleness of a cached setting.
const DefaultTTL = 5 * time.Second

// New builds a Service.
func New(cfg Config) *Service {
	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Service{
		store: cfg.Store, hooks: cfg.Hooks, publisher: cfg.Publisher, audit: cfg.Audit, report: cfg.Report,
		ttl: ttl, now: time.Now,
		modules: make(map[string]*module), cache: make(map[string]cacheEntry), gen: make(map[string]uint64),
	}
}

func requireTenant(ctx context.Context) (string, error) {
	if modulekit.IsSystemContext(ctx) {
		return "", ErrNeedsTenant
	}
	id := tenant.IDFromContext(ctx)
	if id == "" {
		return "", ErrNeedsTenant
	}
	return id, nil
}

// --- Registration and evolution ----------------------------------------------

// Report describes what a registration found in stored values.
type Report struct {
	Migrated int
	Invalid  []InvalidValue
}

// InvalidValue is one stored value that does not satisfy its definition.
type InvalidValue struct {
	TenantID string `json:"-"`
	Key      string `json:"key"`
	Reason   string `json:"reason"`
}

// Register records a module's declaration, refusing an incompatible change to
// the schema last registered for it. When the version rose it migrates stored
// values (if migrator is non-nil), then re-validates every stored value and
// reports the invalid ones. Called for every module, with or without settings.
func (s *Service) Register(ctx context.Context, desc modulekit.Descriptor, migrator modulekit.SettingsMigrator) (Report, error) {
	if err := settingschema.ValidateDeclaration(desc.ID, desc.Settings, desc.SettingsVersion); err != nil {
		return Report{}, err
	}
	m := &module{version: desc.SettingsVersion, defs: desc.Settings, byKey: make(map[string]modulekit.SettingDef)}
	for _, d := range desc.Settings {
		m.byKey[d.Key] = d
	}
	defer func() {
		s.mu.Lock()
		s.modules[desc.ID] = m
		s.mu.Unlock()
	}()
	if len(desc.Settings) == 0 {
		// Removing every setting keeps the stored schema and values: they are
		// orphaned, not deleted, so re-adding the keys restores them.
		return Report{}, nil
	}

	var prior []Schema
	if err := s.store.Find(ctx, &prior, modulekit.Where("module_id", desc.ID)); err != nil {
		return Report{}, fmt.Errorf("settings: read schema of %s: %w", desc.ID, err)
	}
	var prevDefs []modulekit.SettingDef
	prevVersion := 0
	if len(prior) == 1 {
		defs, err := settingschema.UnmarshalDefinitions([]byte(prior[0].Definitions))
		if err != nil {
			return Report{}, fmt.Errorf("settings: decode stored schema of %s: %w", desc.ID, err)
		}
		prevDefs, prevVersion = defs, prior[0].Version
	}
	if err := settingschema.CheckEvolution(desc.ID, prevVersion, prevDefs, desc.SettingsVersion, desc.Settings); err != nil {
		return Report{}, err
	}
	if prevDefs != nil && prevVersion == desc.SettingsVersion {
		return Report{}, nil
	}

	var report Report
	if prevDefs != nil {
		var err error
		if report, err = s.walk(ctx, desc.ID, m, migrator); err != nil {
			return Report{}, err
		}
	}
	encoded, err := settingschema.MarshalDefinitions(desc.Settings)
	if err != nil {
		return Report{}, err
	}
	err = s.store.Transact(ctx, func(tx modulekit.Store) error {
		if len(prior) == 1 {
			if err := tx.Delete(ctx, &Schema{}, modulekit.Where("module_id", desc.ID)); err != nil {
				return err
			}
		}
		return tx.Create(ctx, &Schema{ModuleID: desc.ID, Version: desc.SettingsVersion, Definitions: string(encoded), RegisteredAt: s.now().UTC()})
	})
	if err != nil {
		return Report{}, fmt.Errorf("settings: record schema of %s: %w", desc.ID, err)
	}
	return report, nil
}

// walk migrates and re-validates every tenant's stored values for a module
// whose SettingsVersion rose. It reads across tenants under a system context —
// deliberate platform work over the kernel's own table — and writes each
// tenant's rows back under that tenant's own context, so stamping and
// isolation stay the callback's. Rows already at the current version are
// skipped, so a walk interrupted by a crash resumes on the next start.
func (s *Service) walk(ctx context.Context, moduleID string, m *module, migrator modulekit.SettingsMigrator) (Report, error) {
	var rows []Value
	if err := s.store.Find(modulekit.WithSystemContext(ctx), &rows, modulekit.Where("module_id", moduleID)); err != nil {
		return Report{}, fmt.Errorf("settings: scan %s: %w", moduleID, err)
	}
	byTenant := make(map[string][]Value)
	for _, row := range rows {
		byTenant[row.TenantID] = append(byTenant[row.TenantID], row)
	}
	tenants := make([]string, 0, len(byTenant))
	for t := range byTenant {
		tenants = append(tenants, t)
	}
	sort.Strings(tenants)

	var report Report
	invalidCount := make(map[string]int)
	for _, tenantID := range tenants {
		tctx := tenant.WithTenantID(ctx, tenantID)
		current := byTenant[tenantID]
		from := m.version
		for _, row := range current {
			if row.SchemaVersion < from {
				from = row.SchemaVersion
			}
		}
		if from < m.version && migrator != nil {
			values := make(map[string]json.RawMessage, len(current))
			for _, row := range current {
				values[row.SettingKey] = json.RawMessage(row.ValueJSON)
			}
			var err error
			for v := from; v < m.version && err == nil; v++ {
				values, err = migrator.MigrateSettings(tctx, v, values)
			}
			if err != nil {
				slog.WarnContext(ctx, "settings: migrator failed; values left at their old version",
					"module", moduleID, "tenant", tenantID, "from", from, "err", err)
			} else {
				if err := s.replaceAll(tctx, moduleID, values, m.version); err != nil {
					return report, err
				}
				report.Migrated++
				current = nil
				for k, raw := range values {
					current = append(current, Value{TenantID: tenantID, ModuleID: moduleID, SettingKey: k, ValueJSON: string(raw)})
				}
			}
		}
		var bad []string
		for _, row := range current {
			def, declared := m.byKey[row.SettingKey]
			if !declared {
				continue // orphaned or a RenamedFrom source; not invalid
			}
			if _, err := settingschema.Decode(def, json.RawMessage(row.ValueJSON)); err != nil {
				report.Invalid = append(report.Invalid, InvalidValue{TenantID: tenantID, Key: row.SettingKey, Reason: err.Error()})
				invalidCount[row.SettingKey]++
				bad = append(bad, row.SettingKey)
			}
		}
		if len(bad) > 0 && s.audit != nil {
			s.audit(tctx, Event{Type: "settings.invalidated", TenantID: tenantID, Actor: modulekit.PlatformModuleID, Module: moduleID, Keys: bad})
		}
	}
	for _, def := range m.defs {
		if s.report != nil {
			s.report(moduleID, def.Key, invalidCount[def.Key])
		}
		if n := invalidCount[def.Key]; n > 0 {
			slog.WarnContext(ctx, "settings: stored values invalid under the current definition",
				"module", moduleID, "key", def.Key, "tenants", n, "on_invalid", def.OnInvalid)
		}
	}
	return report, nil
}

func (s *Service) replaceAll(ctx context.Context, moduleID string, values map[string]json.RawMessage, version int) error {
	tenantID, _ := requireTenant(ctx)
	err := s.store.Transact(ctx, func(tx modulekit.Store) error {
		if err := tx.Delete(ctx, &Value{}, modulekit.Where("module_id", moduleID)); err != nil {
			return err
		}
		now := s.now().UTC()
		for key, raw := range values {
			if err := tx.Create(ctx, &Value{ModuleID: moduleID, SettingKey: key, ValueJSON: string(raw),
				SchemaVersion: version, UpdatedBy: modulekit.PlatformModuleID, UpdatedAt: now}); err != nil {
				return err
			}
		}
		return nil
	})
	s.invalidate(tenantID, moduleID)
	return err
}

// --- Reads --------------------------------------------------------------------

func (s *Service) module(id string) (*module, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.modules[id]
	return m, ok
}

func cacheKey(tenantID, moduleID string) string { return tenantID + "|" + moduleID }

func (s *Service) invalidate(tenantID, moduleID string) {
	s.mu.Lock()
	key := cacheKey(tenantID, moduleID)
	delete(s.cache, key)
	s.gen[key]++
	s.mu.Unlock()
}

func (s *Service) rows(ctx context.Context, tenantID, moduleID string) (map[string]Value, error) {
	key := cacheKey(tenantID, moduleID)
	s.mu.RLock()
	if c, ok := s.cache[key]; ok && s.now().Before(c.expires) {
		s.mu.RUnlock()
		return c.rows, nil
	}
	gen := s.gen[key]
	s.mu.RUnlock()

	var rows []Value
	if err := s.store.Find(ctx, &rows, modulekit.Where("module_id", moduleID)); err != nil {
		return nil, fmt.Errorf("settings: load %s: %w", moduleID, err)
	}
	out := make(map[string]Value, len(rows))
	for _, row := range rows {
		out[row.SettingKey] = row
	}
	s.mu.Lock()
	if s.gen[key] == gen {
		s.cache[key] = cacheEntry{rows: out, expires: s.now().Add(s.ttl)}
	}
	s.mu.Unlock()
	return out, nil
}

// resolved is one key's effective value and where it came from.
type resolved struct {
	value   any
	raw     json.RawMessage
	source  string // default, stored, renamed_from
	stored  json.RawMessage
	invalid string
}

func resolve(def modulekit.SettingDef, rows map[string]Value) resolved {
	defRaw, _ := settingschema.Encode(def, def.Default)
	defVal, _ := settingschema.Decode(def, defRaw)
	row, ok := rows[def.Key]
	source := "stored"
	if !ok && def.RenamedFrom != "" {
		row, ok = rows[def.RenamedFrom]
		source = "renamed_from"
	}
	if !ok {
		return resolved{value: defVal, raw: defRaw, source: "default"}
	}
	raw := json.RawMessage(row.ValueJSON)
	v, err := settingschema.Decode(def, raw)
	if err != nil {
		return resolved{value: defVal, raw: defRaw, source: "default", stored: raw, invalid: err.Error()}
	}
	return resolved{value: v, raw: raw, source: source, stored: raw}
}

// Handle returns the settings handle bound to moduleID.
func (s *Service) Handle(moduleID string) modulekit.Settings {
	return &handle{svc: s, module: moduleID}
}

type handle struct {
	svc    *Service
	module string
}

func (h *handle) Get(ctx context.Context, key string) (any, error) {
	return h.svc.get(ctx, h.module, key)
}

func (s *Service) get(ctx context.Context, moduleID, key string) (any, error) {
	tenantID, err := requireTenant(ctx)
	if err != nil {
		return nil, err
	}
	m, ok := s.module(moduleID)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownModule, moduleID)
	}
	def, ok := m.byKey[key]
	if !ok {
		return nil, fmt.Errorf("%w: module %s has no setting %q", modulekit.ErrUnknownSetting, moduleID, key)
	}
	rows, err := s.rows(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	r := resolve(def, rows)
	if r.invalid != "" && def.OnInvalid == modulekit.SettingFail {
		return nil, fmt.Errorf("%w: module %s setting %q: %s", modulekit.ErrSettingInvalid, moduleID, key, r.invalid)
	}
	return r.value, nil
}

// ReaderHandler is the platform capability modulekit.SettingsReader. It reads
// the settings of the module on the caller's context — the bus leaves the
// caller's identity in place for platform capabilities — and refuses a caller
// with none, such as an external app arriving through the gateway.
func (s *Service) ReaderHandler(ctx context.Context, request any) (any, error) {
	caller := policy.ModuleFrom(ctx)
	if caller == "" || caller == modulekit.PlatformModuleID {
		return nil, fmt.Errorf("%w: the settings reader answers only a calling module", modulekit.ErrForbidden)
	}
	var req modulekit.SettingsReadRequest
	switch r := request.(type) {
	case modulekit.SettingsReadRequest:
		req = r
	case *modulekit.SettingsReadRequest:
		req = *r
	case modulekit.RawPayload:
		if err := json.Unmarshal(r, &req); err != nil {
			return nil, fmt.Errorf("%w: %v", modulekit.ErrTypeMismatch, err)
		}
	case nil:
	default:
		return nil, fmt.Errorf("%w: settings reader got %T", modulekit.ErrTypeMismatch, request)
	}
	m, ok := s.module(caller)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownModule, caller)
	}
	keys := req.Keys
	if len(keys) == 0 {
		for _, d := range m.defs {
			keys = append(keys, d.Key)
		}
	}
	out := modulekit.SettingsReadResponse{Values: make(map[string]json.RawMessage, len(keys))}
	for _, key := range keys {
		v, err := s.get(ctx, caller, key)
		if err != nil {
			return nil, err
		}
		raw, err := settingschema.Encode(m.byKey[key], v)
		if err != nil {
			return nil, err
		}
		out.Values[key] = raw
	}
	return out, nil
}

// --- Writes -------------------------------------------------------------------

// Change describes a committed write.
type Change struct {
	Revision int64                      `json:"revision"`
	Keys     []string                   `json:"keys"`
	Before   map[string]json.RawMessage `json:"before"`
	After    map[string]json.RawMessage `json:"after"`
}

const maxAttempts = 10

// Write sets values for moduleID in the tenant in ctx, validated as a whole.
func (s *Service) Write(ctx context.Context, actor, moduleID string, values map[string]json.RawMessage) (Change, error) {
	return s.change(ctx, actor, moduleID, values, nil)
}

// Reset returns key to its default by deleting its stored row.
func (s *Service) Reset(ctx context.Context, actor, moduleID, key string) (Change, error) {
	return s.change(ctx, actor, moduleID, nil, []string{key})
}

func (s *Service) change(ctx context.Context, actor, moduleID string, values map[string]json.RawMessage, resets []string) (Change, error) {
	tenantID, err := requireTenant(ctx)
	if err != nil {
		return Change{}, err
	}
	m, ok := s.module(moduleID)
	if !ok {
		return Change{}, fmt.Errorf("%w: %s", ErrUnknownModule, moduleID)
	}
	keys, err := s.validate(m, moduleID, values, resets)
	if err == nil && len(values) > 0 && s.hooks != nil {
		err = s.hooks.Validate(ctx, modulekit.SettingsBeforeChangeHook,
			modulekit.SettingsChange{Module: moduleID, Keys: keys, Proposed: values})
	}
	var change Change
	if err == nil {
		for attempt := 0; attempt < maxAttempts; attempt++ {
			change, err = s.attempt(ctx, actor, moduleID, m, keys, values, resets)
			if err == nil || isFinal(err) || attempt+1 == maxAttempts {
				break
			}
			if s.onRetry != nil {
				s.onRetry(err)
			}
			// Capped exponential backoff with jitter proportional to it, so
			// many writers that collided spread out instead of colliding
			// again in lockstep. Found by 20 concurrent SQLite writers
			// exhausting six fixed-jitter retries under a loaded test run.
			step := min(time.Duration(5<<attempt)*time.Millisecond, 200*time.Millisecond)
			backoff := step/2 + time.Duration(rand.Int64N(int64(step)))
			select {
			case <-ctx.Done():
				return Change{}, ctx.Err()
			case <-time.After(backoff):
			}
		}
	}
	if s.audit != nil {
		s.audit(ctx, Event{Type: "settings.changed", TenantID: tenantID, Actor: actor, Module: moduleID,
			Keys: keys, Before: change.Before, After: change.After, Err: err})
	}
	if err != nil {
		return Change{}, err
	}
	s.invalidate(tenantID, moduleID)

	notice := modulekit.SettingsChanged{Module: moduleID, Keys: keys, Revision: change.Revision}
	if s.hooks != nil {
		// fail_open: a broken observer is logged by the dispatcher and the
		// committed write stands.
		if err := s.hooks.Notify(ctx, modulekit.SettingsChangedHook, notice); err != nil {
			slog.WarnContext(ctx, "settings: changed notification failed", "module", moduleID, "err", err)
		}
	}
	if s.publisher != nil {
		if subject, err := eventSubject(ctx); err == nil {
			if err := s.publisher.Publish(ctx, subject, notice); err != nil {
				slog.WarnContext(ctx, "settings: changed event not published", "module", moduleID, "err", err)
			}
		}
	}
	return change, nil
}

// eventSubject is replaced by bootstrap with events.Subject; kept as a
// variable so this package does not import the broker layer.
var eventSubject = func(ctx context.Context) (string, error) {
	return "", errors.New("settings: no event subject builder")
}

// SetEventSubject installs the subject builder for settings.changed events.
func SetEventSubject(build func(ctx context.Context) (string, error)) { eventSubject = build }

func isFinal(err error) bool {
	var ve *ValueError
	var rejected *hooks.RejectedError
	return errors.As(err, &ve) || errors.As(err, &rejected) || errors.Is(err, modulekit.ErrUnknownSetting) ||
		errors.Is(err, ErrNeedsTenant) || errors.Is(err, ErrUnknownModule)
}

func (s *Service) validate(m *module, moduleID string, values map[string]json.RawMessage, resets []string) ([]string, error) {
	problems := map[string]string{}
	keys := make([]string, 0, len(values)+len(resets))
	for key, raw := range values {
		def, ok := m.byKey[key]
		if !ok {
			return nil, fmt.Errorf("%w: module %s has no setting %q", modulekit.ErrUnknownSetting, moduleID, key)
		}
		if _, err := settingschema.Decode(def, raw); err != nil {
			problems[key] = err.Error()
		}
		keys = append(keys, key)
	}
	for _, key := range resets {
		if _, ok := m.byKey[key]; !ok {
			return nil, fmt.Errorf("%w: module %s has no setting %q", modulekit.ErrUnknownSetting, moduleID, key)
		}
		keys = append(keys, key)
	}
	if len(problems) > 0 {
		return nil, &ValueError{Problems: problems}
	}
	sort.Strings(keys)
	return keys, nil
}

func (s *Service) attempt(ctx context.Context, actor, moduleID string, m *module, keys []string,
	values map[string]json.RawMessage, resets []string) (Change, error) {
	var change Change
	err := s.store.Transact(ctx, func(tx modulekit.Store) error {
		revisions, err := tx.Count(ctx, &Revision{}, modulekit.Where("module_id", moduleID))
		if err != nil {
			return err
		}
		var rows []Value
		if err := tx.Find(ctx, &rows, modulekit.Where("module_id", moduleID)); err != nil {
			return err
		}
		if s.afterLoad != nil {
			s.afterLoad(actor)
		}
		existing := make(map[string]Value, len(rows))
		for _, r := range rows {
			existing[r.SettingKey] = r
		}
		change = Change{Revision: revisions + 1, Keys: keys,
			Before: map[string]json.RawMessage{}, After: map[string]json.RawMessage{}}
		for _, key := range keys {
			change.Before[key] = resolve(m.byKey[key], existing).raw
		}

		// Remove the rows being replaced, and the RenamedFrom row of each:
		// writing the new key retires the old one (ADR 0009 §5).
		var drop []string
		for _, key := range keys {
			drop = append(drop, key)
			if old := m.byKey[key].RenamedFrom; old != "" {
				if _, ok := existing[old]; ok {
					drop = append(drop, old)
				}
			}
		}
		if err := tx.Delete(ctx, &Value{}, modulekit.Where("module_id", moduleID), modulekit.In("setting_key", drop)); err != nil {
			return err
		}
		now := s.now().UTC()
		after := make(map[string]Value, len(existing))
		for k, v := range existing {
			after[k] = v
		}
		for _, k := range drop {
			delete(after, k)
		}
		for key, raw := range values {
			row := Value{ModuleID: moduleID, SettingKey: key, ValueJSON: string(raw), SchemaVersion: m.version, UpdatedBy: actor, UpdatedAt: now}
			if err := tx.Create(ctx, &row); err != nil {
				if errors.Is(err, modulekit.ErrDuplicate) {
					return ErrConcurrentChange
				}
				return err
			}
			after[key] = row
		}
		for _, key := range keys {
			change.After[key] = resolve(m.byKey[key], after).raw
		}
		rev := Revision{ModuleID: moduleID, Revision: revisions + 1, Actor: actor, CreatedAt: now}
		if err := tx.Create(ctx, &rev); err != nil {
			if errors.Is(err, modulekit.ErrDuplicate) {
				return ErrConcurrentChange
			}
			return err
		}
		return nil
	})
	return change, err
}

// --- Admin view ---------------------------------------------------------------

// EntryView is one setting's effective state for the admin API.
type EntryView struct {
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	Default   json.RawMessage `json:"default"`
	IsDefault bool            `json:"is_default"`
	Source    string          `json:"source"`
	Stored    json.RawMessage `json:"stored,omitempty"`
	Invalid   string          `json:"invalid,omitempty"`
	OnInvalid string          `json:"on_invalid"`
}

// ModuleView is one module's settings for the admin API.
type ModuleView struct {
	Module   string         `json:"module"`
	Version  int            `json:"version"`
	Schema   map[string]any `json:"schema"`
	Values   []EntryView    `json:"values"`
	Orphaned []string       `json:"orphaned"`
}

// Describe returns every module that declares settings, sorted.
func (s *Service) Describe(ctx context.Context) ([]ModuleView, error) {
	s.mu.RLock()
	ids := make([]string, 0, len(s.modules))
	for id, m := range s.modules {
		if len(m.defs) > 0 {
			ids = append(ids, id)
		}
	}
	s.mu.RUnlock()
	sort.Strings(ids)
	out := make([]ModuleView, 0, len(ids))
	for _, id := range ids {
		view, err := s.DescribeModule(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, nil
}

// DescribeModule returns one module's settings, read fresh (not cached).
func (s *Service) DescribeModule(ctx context.Context, moduleID string) (ModuleView, error) {
	if _, err := requireTenant(ctx); err != nil {
		return ModuleView{}, err
	}
	m, ok := s.module(moduleID)
	if !ok {
		return ModuleView{}, fmt.Errorf("%w: %s", ErrUnknownModule, moduleID)
	}
	var rows []Value
	if err := s.store.Find(ctx, &rows, modulekit.Where("module_id", moduleID)); err != nil {
		return ModuleView{}, err
	}
	byKey := make(map[string]Value, len(rows))
	for _, r := range rows {
		byKey[r.SettingKey] = r
	}
	view := ModuleView{Module: moduleID, Version: m.version,
		Schema: settingschema.JSONSchema(moduleID, m.version, m.defs), Values: []EntryView{}, Orphaned: []string{}}
	claimed := map[string]bool{}
	for _, def := range m.defs {
		r := resolve(def, byKey)
		defRaw, _ := settingschema.Encode(def, def.Default)
		view.Values = append(view.Values, EntryView{Key: def.Key, Value: r.raw, Default: defRaw,
			IsDefault: r.source == "default", Source: r.source, Stored: r.stored, Invalid: r.invalid,
			OnInvalid: string(def.OnInvalid)})
		claimed[def.Key] = true
		if def.RenamedFrom != "" {
			claimed[def.RenamedFrom] = true
		}
	}
	for key := range byKey {
		if !claimed[key] {
			view.Orphaned = append(view.Orphaned, key)
		}
	}
	sort.Strings(view.Orphaned)
	return view, nil
}

// Declared reports whether moduleID is registered with the service.
func (s *Service) Declared(moduleID string) bool {
	_, ok := s.module(moduleID)
	return ok
}

// PlatformRegistry is the registry surface Wire needs.
type PlatformRegistry interface {
	SetSettingsProvider(func(moduleID string) modulekit.Settings)
	RegisterPlatformCapability(ref modulekit.CapabilityRef, handler modulekit.Handler) error
	OfferPlatformHook(point modulekit.HookPoint, platformOnly bool) error
}

// Wire installs the settings service into a registry: module handles, the
// platform reader capability, and the two platform hook points. One function
// so bootstrap and every fixture wire the same thing — a second wiring site
// is how one of them ends up without a hook point the service fires.
func Wire(reg PlatformRegistry, svc *Service) error {
	reg.SetSettingsProvider(svc.Handle)
	if err := reg.RegisterPlatformCapability(modulekit.SettingsReader, svc.ReaderHandler); err != nil {
		return err
	}
	if err := reg.OfferPlatformHook(modulekit.HookPoint{
		Ref: modulekit.SettingsChangedHook, Kind: modulekit.KindObserver, Policy: modulekit.FailOpen,
		Timeout: 2 * time.Second, Description: "A tenant's settings for a module changed. Carries keys, never values.",
	}, false); err != nil {
		return err
	}
	return reg.OfferPlatformHook(modulekit.HookPoint{
		Ref: modulekit.SettingsBeforeChangeHook, Kind: modulekit.KindValidator, Policy: modulekit.FailClosed,
		Timeout: 2 * time.Second, Description: "Veto a settings write before it commits. Platform subscribers only.",
	}, true)
}
