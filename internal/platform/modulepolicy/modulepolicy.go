// Package modulepolicy stores per-tenant module policy and answers the kernel's
// dispatch-time questions about it (ADR 0008).
//
// Rows are tenant-scoped through the ordinary isolation callback: Entry and
// Revision implement tenant.TenantAware and are registered as scoped models at
// bootstrap. Nothing here writes a tenant predicate.
package modulepolicy

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/getkayan/kayan/core/tenant"

	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/kernel/policy"
	"github.com/sannados/sannad/pkg/config"
	"github.com/sannados/sannad/pkg/modulekit"
)

// Entry is one explicit policy decision: a module (HookKey empty) or one of an
// enabled module's hook subscriptions.
type Entry struct {
	TenantID  string
	ModuleID  string
	HookKey   string
	Enabled   bool
	UpdatedBy string
	UpdatedAt time.Time
}

func (e *Entry) GetTenantID() string   { return e.TenantID }
func (e *Entry) SetTenantID(id string) { e.TenantID = id }
func (Entry) TableName() string        { return "module_policies" }

// Revision records one committed change. Its primary key (tenant, revision) is
// the concurrency guard: two writers that read the same revision both try to
// insert the next one, and the second fails rather than committing a state it
// never validated against.
type Revision struct {
	TenantID  string
	Revision  int64
	Actor     string
	Summary   string
	CreatedAt time.Time
}

func (r *Revision) GetTenantID() string   { return r.TenantID }
func (r *Revision) SetTenantID(id string) { r.TenantID = id }
func (Revision) TableName() string        { return "module_policy_revisions" }

var (
	// ErrUnknownModule is returned when a change names a module that is not
	// installed in this deployment.
	ErrUnknownModule = errors.New("modulepolicy: module not installed")

	// ErrUnknownSubscription is returned when a change names a hook
	// subscription no installed module holds.
	ErrUnknownSubscription = errors.New("modulepolicy: no such hook subscription")

	// ErrDependency is returned when a change would leave an enabled module
	// consuming a capability from a disabled one. See DependencyError.
	ErrDependency = errors.New("modulepolicy: change breaks a module dependency")

	// ErrConcurrentChange is returned when another writer committed a change
	// to the same tenant's policy first. The caller re-reads and retries.
	ErrConcurrentChange = errors.New("modulepolicy: policy changed concurrently, re-read and retry")

	// ErrNeedsTenant is returned when a policy read or write carries no
	// tenant, or a system context. Policy is per tenant, and a system context
	// would lift isolation from the delete that replaces a tenant's rows.
	ErrNeedsTenant = errors.New("modulepolicy: operation needs a tenant context and must not run under a system context")
)

// Violation is one broken dependency.
type Violation struct {
	Consumer   string `json:"consumer"`
	Capability string `json:"capability"`
	Provider   string `json:"provider"`
}

// DependencyError lists every broken dependency, not only the first, so an
// admin fixes the whole change at once.
type DependencyError struct {
	Violations []Violation
}

func (e *DependencyError) Error() string {
	parts := make([]string, len(e.Violations))
	for i, v := range e.Violations {
		parts[i] = fmt.Sprintf("%s consumes %s from %s", v.Consumer, v.Capability, v.Provider)
	}
	return ErrDependency.Error() + ": " + strings.Join(parts, "; ")
}

func (e *DependencyError) Unwrap() error { return ErrDependency }

// SubscriptionState is one explicit subscription decision.
type SubscriptionState struct {
	Module  string `json:"module"`
	Hook    string `json:"hook"`
	Enabled bool   `json:"enabled"`
}

// State is a tenant's explicit policy. Modules absent from it get the
// deployment's ModulePolicy default.
type State struct {
	Modules       map[string]bool     `json:"modules"`
	Subscriptions []SubscriptionState `json:"subscriptions"`
}

func (s State) clone() State {
	out := State{Modules: make(map[string]bool, len(s.Modules))}
	for k, v := range s.Modules {
		out.Modules[k] = v
	}
	out.Subscriptions = append([]SubscriptionState(nil), s.Subscriptions...)
	return out
}

func (s State) snapshot(defaultEnabled bool) policy.Snapshot {
	snap := policy.Snapshot{
		Default:       defaultEnabled,
		Modules:       make(map[string]bool, len(s.Modules)),
		Subscriptions: make(map[string]bool, len(s.Subscriptions)),
	}
	for k, v := range s.Modules {
		snap.Modules[k] = v
	}
	for _, sub := range s.Subscriptions {
		snap.Subscriptions[policy.SubscriptionKey(sub.Module, sub.Hook)] = sub.Enabled
	}
	return snap
}

func (s *State) setSubscription(module, hook string, enabled bool) {
	for i := range s.Subscriptions {
		if s.Subscriptions[i].Module == module && s.Subscriptions[i].Hook == hook {
			s.Subscriptions[i].Enabled = enabled
			return
		}
	}
	s.Subscriptions = append(s.Subscriptions, SubscriptionState{Module: module, Hook: hook, Enabled: enabled})
}

// LostSubscriber is a hook point that keeps running but loses a participant.
// Reported, not refused: hooks are optional participation (ADR 0003).
type LostSubscriber struct {
	Hook       string                  `json:"hook"`
	Owner      string                  `json:"owner"`
	Subscriber string                  `json:"subscriber"`
	Kind       modulekit.HookKind      `json:"kind"`
	Policy     modulekit.FailurePolicy `json:"policy"`
}

// Report describes a committed change.
type Report struct {
	Revision        int64            `json:"revision"`
	Before          State            `json:"before"`
	After           State            `json:"after"`
	LostSubscribers []LostSubscriber `json:"lost_subscribers"`
}

// Change is what the auditor receives for every attempted write, committed or
// refused.
type Change struct {
	TenantID string
	Actor    string
	Summary  string
	Report   Report
	Err      error
}

// Auditor records policy changes.
type Auditor func(ctx context.Context, change Change)

// Catalog is the installed module graph, as the registry sees it now.
type Catalog interface {
	Modules() []modulekit.Descriptor
	CapabilityOwner(ref modulekit.CapabilityRef) (string, bool)
	Subscriptions() []hooks.SubscriptionInfo
}

type cached struct {
	snap    policy.Snapshot
	expires time.Time
}

// Service is the policy store and the kernel's policy.Source.
type Service struct {
	store   modulekit.Store
	mode    config.ModulePolicy
	ttl     time.Duration
	catalog Catalog
	audit   Auditor
	now     func() time.Time
	// onRetry, when set, sees the error that caused each retried write. Tests
	// use it to confirm which engine errors the retry actually absorbs.
	onRetry func(error)
	// afterLoad, when set, runs inside a write's transaction after it has
	// read the current state and before it writes. Tests use it to force the
	// stale-writer interleaving deterministically.
	afterLoad func(actor string)

	mu    sync.Mutex
	cache map[string]cached
	// gen is bumped on every invalidation, so a load that started before a
	// write cannot repopulate the cache with what it read before the write.
	gen map[string]uint64
}

// New builds a Service. mode must be valid; ttl zero means the default.
func New(store modulekit.Store, mode config.ModulePolicy, ttl time.Duration, catalog Catalog, audit Auditor) *Service {
	if ttl <= 0 {
		ttl = config.DefaultModulePolicyTTL
	}
	return &Service{
		store: store, mode: mode, ttl: ttl, catalog: catalog, audit: audit,
		now:   time.Now,
		cache: make(map[string]cached),
		gen:   make(map[string]uint64),
	}
}

func (s *Service) defaultEnabled() bool { return s.mode == config.ModulePolicyAllEnabled }

// Mode returns the deployment's declared policy.
func (s *Service) Mode() config.ModulePolicy { return s.mode }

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

// Snapshot implements policy.Source.
func (s *Service) Snapshot(ctx context.Context, tenantID string) (policy.Snapshot, error) {
	ctxTenant, err := requireTenant(ctx)
	if err != nil {
		return policy.Snapshot{}, err
	}
	if ctxTenant != tenantID {
		return policy.Snapshot{}, fmt.Errorf("%w: asked for %q under tenant %q", ErrNeedsTenant, tenantID, ctxTenant)
	}

	s.mu.Lock()
	if c, ok := s.cache[tenantID]; ok && s.now().Before(c.expires) {
		s.mu.Unlock()
		return c.snap, nil
	}
	gen := s.gen[tenantID]
	s.mu.Unlock()

	state, err := s.load(ctx, s.store)
	if err != nil {
		return policy.Snapshot{}, err
	}
	snap := state.snapshot(s.defaultEnabled())

	s.mu.Lock()
	if s.gen[tenantID] == gen {
		s.cache[tenantID] = cached{snap: snap, expires: s.now().Add(s.ttl)}
	}
	s.mu.Unlock()
	return snap, nil
}

func (s *Service) invalidate(tenantID string) {
	s.mu.Lock()
	delete(s.cache, tenantID)
	s.gen[tenantID]++
	s.mu.Unlock()
}

func (s *Service) load(ctx context.Context, store modulekit.Store) (State, error) {
	var rows []Entry
	if err := store.Find(ctx, &rows); err != nil {
		return State{}, fmt.Errorf("modulepolicy: load: %w", err)
	}
	return stateFrom(rows), nil
}

func stateFrom(rows []Entry) State {
	state := State{Modules: make(map[string]bool)}
	for _, row := range rows {
		if row.HookKey == "" {
			state.Modules[row.ModuleID] = row.Enabled
		} else {
			state.Subscriptions = append(state.Subscriptions,
				SubscriptionState{Module: row.ModuleID, Hook: row.HookKey, Enabled: row.Enabled})
		}
	}
	sort.Slice(state.Subscriptions, func(i, j int) bool {
		a, b := state.Subscriptions[i], state.Subscriptions[j]
		if a.Hook != b.Hook {
			return a.Hook < b.Hook
		}
		return a.Module < b.Module
	})
	return state
}

// Current returns the tenant's explicit policy.
func (s *Service) Current(ctx context.Context) (State, error) {
	if _, err := requireTenant(ctx); err != nil {
		return State{}, err
	}
	return s.load(ctx, s.store)
}

// Replace sets the tenant's explicit policy to desired, validated as a whole.
func (s *Service) Replace(ctx context.Context, actor string, desired State) (Report, error) {
	return s.apply(ctx, actor, "replace policy", func(State) State { return desired.clone() })
}

// SetModule enables or disables one module.
func (s *Service) SetModule(ctx context.Context, actor, moduleID string, enabled bool) (Report, error) {
	summary := fmt.Sprintf("set module %s enabled=%t", moduleID, enabled)
	return s.apply(ctx, actor, summary, func(st State) State {
		st.Modules[moduleID] = enabled
		return st
	})
}

// SetSubscription enables or disables one module's subscription to one hook.
func (s *Service) SetSubscription(ctx context.Context, actor, moduleID, hookKey string, enabled bool) (Report, error) {
	summary := fmt.Sprintf("set subscription %s on %s enabled=%t", moduleID, hookKey, enabled)
	return s.apply(ctx, actor, summary, func(st State) State {
		st.setSubscription(moduleID, hookKey, enabled)
		return st
	})
}

func (s *Service) apply(ctx context.Context, actor, summary string, mutate func(State) State) (Report, error) {
	tenantID, err := requireTenant(ctx)
	if err != nil {
		return Report{}, err
	}
	var report Report
	// A write rewrites the tenant's whole state from what it read, so retrying
	// is safe. The retry exists for the writer that lost a race: re-run, it
	// reads the winner's commit and is validated against it, so the loser gets
	// a dependency refusal instead of an engine lock error. Domain refusals
	// are final and never retried.
	for attempt := 0; attempt < maxAttempts; attempt++ {
		report = Report{}
		err = s.attempt(ctx, actor, summary, mutate, &report)
		if err == nil || isFinal(err) {
			break
		}
		if attempt+1 == maxAttempts {
			break
		}
		if s.onRetry != nil {
			s.onRetry(err)
		}
		// Back off with jitter. Two writers that collided and retry at once
		// collide again: SQLite reports a lock-upgrade deadlock immediately,
		// without waiting out its busy timeout, so immediate retries can all
		// lose. Found by the concurrent-write test exhausting four attempts.
		backoff := time.Duration(5<<attempt)*time.Millisecond + time.Duration(rand.Int64N(int64(5*time.Millisecond)))
		select {
		case <-ctx.Done():
			err = ctx.Err()
			attempt = maxAttempts
		case <-time.After(backoff):
		}
	}
	if err == nil {
		s.invalidate(tenantID)
	}
	if s.audit != nil {
		s.audit(ctx, Change{TenantID: tenantID, Actor: actor, Summary: summary, Report: report, Err: err})
	}
	if err != nil {
		return Report{}, err
	}
	return report, nil
}

// maxAttempts bounds retries of a write that failed for a non-domain reason.
const maxAttempts = 6

func isFinal(err error) bool {
	var dep *DependencyError
	return errors.As(err, &dep) || errors.Is(err, ErrUnknownModule) ||
		errors.Is(err, ErrUnknownSubscription) || errors.Is(err, ErrNeedsTenant)
}

func (s *Service) attempt(ctx context.Context, actor, summary string, mutate func(State) State, out *Report) error {
	return s.store.Transact(ctx, func(tx modulekit.Store) error {
		revisions, err := tx.Count(ctx, &Revision{})
		if err != nil {
			return fmt.Errorf("modulepolicy: read revision: %w", err)
		}
		var rows []Entry
		if err := tx.Find(ctx, &rows); err != nil {
			return fmt.Errorf("modulepolicy: load: %w", err)
		}
		before := stateFrom(rows)
		if s.afterLoad != nil {
			s.afterLoad(actor)
		}
		after := mutate(before.clone())
		if after.Modules == nil {
			after.Modules = make(map[string]bool)
		}
		if err := s.validate(before, after); err != nil {
			return err
		}
		report := Report{Revision: revisions + 1, Before: before, After: after,
			LostSubscribers: s.lostSubscribers(before, after)}

		if len(rows) > 0 {
			ids := make([]string, 0, len(rows))
			seen := make(map[string]bool)
			for _, row := range rows {
				if !seen[row.ModuleID] {
					seen[row.ModuleID] = true
					ids = append(ids, row.ModuleID)
				}
			}
			if err := tx.Delete(ctx, &Entry{}, modulekit.In("module_id", ids)); err != nil {
				return fmt.Errorf("modulepolicy: clear: %w", err)
			}
		}
		now := s.now().UTC()
		var next []Entry
		for id, enabled := range after.Modules {
			next = append(next, Entry{ModuleID: id, Enabled: enabled, UpdatedBy: actor, UpdatedAt: now})
		}
		for _, sub := range after.Subscriptions {
			next = append(next, Entry{ModuleID: sub.Module, HookKey: sub.Hook, Enabled: sub.Enabled, UpdatedBy: actor, UpdatedAt: now})
		}
		if len(next) > 0 {
			if err := tx.Create(ctx, &next); err != nil {
				if errors.Is(err, modulekit.ErrDuplicate) {
					return ErrConcurrentChange
				}
				return fmt.Errorf("modulepolicy: write: %w", err)
			}
		}
		rev := Revision{Revision: revisions + 1, Actor: actor, Summary: summary, CreatedAt: now}
		if err := tx.Create(ctx, &rev); err != nil {
			if errors.Is(err, modulekit.ErrDuplicate) {
				return ErrConcurrentChange
			}
			return fmt.Errorf("modulepolicy: record revision: %w", err)
		}
		*out = report
		return nil
	})
}

// validate refuses unknown targets and broken dependencies. Entries already
// stored for a module that is no longer installed are carried, not refused,
// so an uninstalled module does not freeze every later change.
func (s *Service) validate(before, after State) error {
	installed := make(map[string]modulekit.Descriptor)
	for _, d := range s.catalog.Modules() {
		installed[d.ID] = d
	}
	for id := range after.Modules {
		if _, ok := installed[id]; ok {
			continue
		}
		if _, existed := before.Modules[id]; existed {
			continue
		}
		return fmt.Errorf("%w: %s", ErrUnknownModule, id)
	}

	subs := make(map[string]bool)
	for _, info := range s.catalog.Subscriptions() {
		subs[policy.SubscriptionKey(info.ModuleID, info.Hook.Key())] = true
	}
	existed := make(map[string]bool)
	for _, sub := range before.Subscriptions {
		existed[policy.SubscriptionKey(sub.Module, sub.Hook)] = true
	}
	for _, sub := range after.Subscriptions {
		key := policy.SubscriptionKey(sub.Module, sub.Hook)
		if !subs[key] && !existed[key] {
			return fmt.Errorf("%w: %s on %s", ErrUnknownSubscription, sub.Module, sub.Hook)
		}
	}

	snap := after.snapshot(s.defaultEnabled())
	var violations []Violation
	for _, d := range s.catalog.Modules() {
		if !snap.ModuleEnabled(d.ID) {
			continue
		}
		for _, ref := range d.Consumes {
			owner, ok := s.catalog.CapabilityOwner(ref)
			if !ok || owner == d.ID || snap.ModuleEnabled(owner) {
				continue
			}
			violations = append(violations, Violation{Consumer: d.ID, Capability: ref.Key(), Provider: owner})
		}
	}
	if len(violations) > 0 {
		return &DependencyError{Violations: violations}
	}
	return nil
}

func (s *Service) lostSubscribers(before, after State) []LostSubscriber {
	b, a := before.snapshot(s.defaultEnabled()), after.snapshot(s.defaultEnabled())
	var lost []LostSubscriber
	for _, info := range s.catalog.Subscriptions() {
		key := info.Hook.Key()
		if b.SubscriptionEnabled(info.ModuleID, key) && !a.SubscriptionEnabled(info.ModuleID, key) && a.ModuleEnabled(info.Owner) {
			lost = append(lost, LostSubscriber{Hook: key, Owner: info.Owner, Subscriber: info.ModuleID, Kind: info.Kind, Policy: info.Policy})
		}
	}
	return lost
}

// DependencyView is one Consumes edge.
type DependencyView struct {
	Capability string `json:"capability"`
	Provider   string `json:"provider"`
}

// SubscriptionView is one subscription's effective state.
type SubscriptionView struct {
	Hook    string                  `json:"hook"`
	Owner   string                  `json:"owner"`
	Kind    modulekit.HookKind      `json:"kind"`
	Policy  modulekit.FailurePolicy `json:"policy"`
	Enabled bool                    `json:"enabled"`
}

// ModuleView is one installed module's effective state for the tenant.
type ModuleView struct {
	ID            string             `json:"id"`
	Enabled       bool               `json:"enabled"`
	Explicit      bool               `json:"explicit"`
	Consumes      []DependencyView   `json:"consumes"`
	Subscriptions []SubscriptionView `json:"subscriptions"`
}

// View is what GET /api/v1/modules returns.
type View struct {
	Mode     config.ModulePolicy `json:"mode"`
	Revision int64               `json:"revision"`
	Modules  []ModuleView        `json:"modules"`
	// Orphaned lists stored entries for modules no longer installed. They are
	// ignored by dispatch and kept so reinstalling restores the decision.
	Orphaned []string `json:"orphaned"`
}

// Describe returns the tenant's effective policy over the installed modules.
// Read fresh, not from the dispatch cache, so an admin sees what is stored.
func (s *Service) Describe(ctx context.Context) (View, error) {
	if _, err := requireTenant(ctx); err != nil {
		return View{}, err
	}
	state, err := s.load(ctx, s.store)
	if err != nil {
		return View{}, err
	}
	revisions, err := s.store.Count(ctx, &Revision{})
	if err != nil {
		return View{}, fmt.Errorf("modulepolicy: read revision: %w", err)
	}
	snap := state.snapshot(s.defaultEnabled())
	view := View{Mode: s.mode, Revision: revisions, Modules: []ModuleView{}, Orphaned: []string{}}

	subsByModule := make(map[string][]SubscriptionView)
	for _, info := range s.catalog.Subscriptions() {
		subsByModule[info.ModuleID] = append(subsByModule[info.ModuleID], SubscriptionView{
			Hook: info.Hook.Key(), Owner: info.Owner, Kind: info.Kind, Policy: info.Policy,
			Enabled: snap.SubscriptionEnabled(info.ModuleID, info.Hook.Key()),
		})
	}
	installed := make(map[string]bool)
	for _, d := range s.catalog.Modules() {
		installed[d.ID] = true
		_, explicit := state.Modules[d.ID]
		mv := ModuleView{ID: d.ID, Enabled: snap.ModuleEnabled(d.ID), Explicit: explicit,
			Consumes: []DependencyView{}, Subscriptions: subsByModule[d.ID]}
		if mv.Subscriptions == nil {
			mv.Subscriptions = []SubscriptionView{}
		}
		for _, ref := range d.Consumes {
			owner, _ := s.catalog.CapabilityOwner(ref)
			mv.Consumes = append(mv.Consumes, DependencyView{Capability: ref.Key(), Provider: owner})
		}
		view.Modules = append(view.Modules, mv)
	}
	for id := range state.Modules {
		if !installed[id] {
			view.Orphaned = append(view.Orphaned, id)
		}
	}
	sort.Strings(view.Orphaned)
	return view, nil
}

var _ policy.Source = (*Service)(nil)
