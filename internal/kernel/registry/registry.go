package registry

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/sannados/sannad/internal/kernel/events"
	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/kernel/policy"
	"github.com/sannados/sannad/internal/kernel/settingschema"
	"github.com/sannados/sannad/pkg/modulekit"
)

var ErrDuplicateModule = errors.New("registry: module already registered")
var ErrDuplicateCapability = errors.New("registry: capability already registered")

// ErrInvalidDescriptor is returned when a module's descriptor contradicts
// itself — exposing a capability it does not provide, for instance. Refused at
// registration, where the author is looking, rather than surfacing as a
// confusing 404 at the bridge.
var ErrInvalidDescriptor = errors.New("registry: invalid module descriptor")

// ErrOwnerlessCapability is returned when a capability is registered outside a
// module's Install on a registry with module policy wired. Policy is evaluated
// per owning module, so a handler with no owner could never be switched off.
var ErrOwnerlessCapability = errors.New("registry: capability registered outside module installation")

type Registry struct {
	mu                sync.RWMutex
	modules           map[string]modulekit.Module
	handlers          map[string]modulekit.Handler
	registrationOrder []string
	hooks             *hooks.Registry
	// installing is the module currently inside Install. Subscribe needs the
	// subscriber's identity, and taking it from the module being installed is
	// what stops a module from subscribing under another module's name.
	installing string

	// exposed is the set of capabilities published outside the process, keyed by
	// ref. Kept separate from handlers because being callable and being public
	// are different questions with different answers.
	exposed map[string]modulekit.CapabilityRef

	// owners maps a capability key to the module that registered it. Policy is
	// evaluated against the owner, and dependency checks follow whichever
	// module provides a capability now, so replacement needs no configuration.
	owners map[string]string

	// policy and auditSystem are nil on a registry with no policy wired (unit
	// tests, the deprecated pkg/kernel façade). Set once, before Start.
	policy      policy.Source
	auditSystem policy.SystemCallAuditor

	// settings builds a module's settings handle (ADR 0009). Set by bootstrap.
	settings func(moduleID string) modulekit.Settings

	// customFields builds a module's custom fields handle (ADR 0010).
	customFields func(moduleID string) modulekit.CustomFields

	// payloads filters custom field values out of event and hook payloads
	// (ADR 0010 §5). nil when custom fields are not wired.
	payloads PayloadFilter

	// eventSink is the deployment's broker publisher. Modules never hold it;
	// they hold a modulePublisher bound to their ID that forwards to it.
	eventSink modulekit.EventPublisher
}

// SetSettingsProvider wires the settings service. Called by bootstrap.
func (r *Registry) SetSettingsProvider(provider func(moduleID string) modulekit.Settings) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settings = provider
}

// ModuleSettings implements modulekit.SettingsSource: a settings handle bound
// to the module being installed. The identity comes from the registry, so a
// module can read only its own settings.
func (r *Registry) ModuleSettings() (modulekit.Settings, error) {
	r.mu.RLock()
	installing, provider := r.installing, r.settings
	r.mu.RUnlock()
	if installing == "" {
		return nil, fmt.Errorf("%w: ModuleSettings called outside module installation", ErrInvalidDescriptor)
	}
	if provider == nil {
		return nil, errors.New("registry: no settings service configured")
	}
	return provider(installing), nil
}

// SetCustomFieldsProvider wires the custom fields service. Called by bootstrap.
func (r *Registry) SetCustomFieldsProvider(provider func(moduleID string) modulekit.CustomFields) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.customFields = provider
}

// ModuleCustomFields implements modulekit.CustomFieldsSource: a handle bound
// to the module being installed, which reads only its own definitions.
func (r *Registry) ModuleCustomFields() (modulekit.CustomFields, error) {
	r.mu.RLock()
	installing, provider := r.installing, r.customFields
	r.mu.RUnlock()
	if installing == "" {
		return nil, fmt.Errorf("%w: ModuleCustomFields called outside module installation", ErrInvalidDescriptor)
	}
	if provider == nil {
		return nil, errors.New("registry: no custom fields service configured")
	}
	return provider(installing), nil
}

var _ modulekit.CustomFieldsSource = (*Registry)(nil)

// PayloadFilter removes custom field values a payload must not carry: hidden
// values, fields opted out of events, and values whose definitions cannot be
// resolved (ADR 0010 §5). It returns a filtered copy and never modifies the
// value it is given.
type PayloadFilter interface {
	// FilterPayload filters payload as published by module.
	FilterPayload(ctx context.Context, module string, payload any) (any, error)
	// CheckHookValue refuses a hook value whose type could never carry its
	// custom fields: an Extensions field in a struct that is not Extensible,
	// or any custom fields on a transformer point, whose subscribers would
	// hand back a filtered value.
	CheckHookValue(kind modulekit.HookKind, value any) error
}

// SetPayloadFilter wires the custom fields payload filter. Called by
// bootstrap.
func (r *Registry) SetPayloadFilter(f PayloadFilter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.payloads = f
}

func (r *Registry) payloadFilter() PayloadFilter {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.payloads
}

// RegisterPlatformCapability registers a capability owned by the platform.
// For bootstrap only. A platform capability is never policy-gated, and the bus
// does not restamp the caller's module onto its handler's context, so the
// handler can tell which module called it.
func (r *Registry) RegisterPlatformCapability(ref modulekit.CapabilityRef, handler modulekit.Handler) error {
	if !modulekit.IsPlatformName(ref.Name) {
		return fmt.Errorf("%w: platform capability %s must be named sannad.platform.*", ErrInvalidDescriptor, ref.Key())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.handlers[ref.Key()]; exists {
		return ErrDuplicateCapability
	}
	r.handlers[ref.Key()] = handler
	r.owners[ref.Key()] = modulekit.PlatformModuleID
	return nil
}

// OfferPlatformHook offers a hook point owned by the platform. With
// platformOnly, modules may not subscribe: for points whose payload would
// disclose one module's data to others (ADR 0003 amendment, rule 4).
func (r *Registry) OfferPlatformHook(point modulekit.HookPoint, platformOnly bool) error {
	if !modulekit.IsPlatformName(point.Ref.Name) {
		return fmt.Errorf("%w: platform hook point %s must be named sannad.platform.*", modulekit.ErrInvalidHookPoint, point.Ref.Key())
	}
	return r.hooks.OfferRestricted(modulekit.PlatformModuleID, point, platformOnly)
}

// ErrNoEventSink is returned by a module publisher when the deployment wired
// no event publisher into the registry.
var ErrNoEventSink = errors.New("registry: no event publisher configured")

// SetEventSink wires the deployment's event publisher. Called by bootstrap.
func (r *Registry) SetEventSink(sink modulekit.EventPublisher) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.eventSink = sink
}

// ModulePublisher implements modulekit.ModulePublisherSource: it returns a
// publisher bound to the module currently inside Install. The identity comes
// from the registry, never from the module, so a module cannot publish under
// another module's name — the same rule Subscribe follows.
func (r *Registry) ModulePublisher() (modulekit.EventPublisher, error) {
	r.mu.RLock()
	installing := r.installing
	r.mu.RUnlock()
	if installing == "" {
		return nil, fmt.Errorf("%w: ModulePublisher called outside module installation", ErrInvalidDescriptor)
	}
	return r.PublisherFor(installing), nil
}

// PublisherFor returns a publisher bound to moduleID. For bootstrap only —
// the WASM tier binds a guest's publisher to its approved manifest ID.
func (r *Registry) PublisherFor(moduleID string) modulekit.EventPublisher {
	return &modulePublisher{reg: r, module: moduleID}
}

// modulePublisher stamps its module's identity on every event and applies
// module policy at publish: a module disabled for a tenant cannot publish
// into that tenant's stream, which closes the background-goroutine path the
// dispatch checks alone left open (ADR 0008).
type modulePublisher struct {
	reg    *Registry
	module string
}

func (p *modulePublisher) Publish(ctx context.Context, subject string, payload any) error {
	p.reg.mu.RLock()
	sink, src := p.reg.eventSink, p.reg.policy
	p.reg.mu.RUnlock()
	if sink == nil {
		return ErrNoEventSink
	}
	if src != nil {
		target := "event " + subject
		decision, err := policy.Evaluate(ctx, src, target)
		if err != nil {
			return err
		}
		if !decision.System && !decision.Snapshot.ModuleEnabled(p.module) {
			return policy.Disabled(p.module, target)
		}
	}
	if f := p.reg.payloadFilter(); f != nil && payload != nil {
		// Never sent unfiltered: a filter failure refuses the publish.
		filtered, err := f.FilterPayload(ctx, p.module, payload)
		if err != nil {
			return fmt.Errorf("event %s: %w", subject, err)
		}
		payload = filtered
	}
	return sink.Publish(events.WithPublisher(ctx, p.module), subject, payload)
}

var _ modulekit.ModulePublisherSource = (*Registry)(nil)

func New() *Registry {
	return &Registry{
		modules:           make(map[string]modulekit.Module),
		handlers:          make(map[string]modulekit.Handler),
		registrationOrder: make([]string, 0),
		hooks:             hooks.New(),
		exposed:           make(map[string]modulekit.CapabilityRef),
		owners:            make(map[string]string),
	}
}

// SetPolicy wires per-tenant module policy into capability and hook dispatch.
// Called by bootstrap before any module registers. audit receives every
// capability call made under a system context.
func (r *Registry) SetPolicy(src policy.Source, audit policy.SystemCallAuditor) {
	r.mu.Lock()
	r.policy = src
	r.auditSystem = audit
	r.mu.Unlock()
	r.hooks.SetPolicy(src)
}

// CapabilityOwner returns the module that registered ref.
func (r *Registry) CapabilityOwner(ref modulekit.CapabilityRef) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	owner, ok := r.owners[ref.Key()]
	return owner, ok && owner != ""
}

// Modules returns every installed module's descriptor, sorted by ID.
func (r *Registry) Modules() []modulekit.Descriptor {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]modulekit.Descriptor, 0, len(r.registrationOrder))
	for _, id := range r.registrationOrder {
		out = append(out, r.modules[id].Descriptor())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Authorize applies module policy to a call of ref. It returns the owning
// module so the caller can stamp it on the handler's context.
//
// With no policy wired it allows everything, which is the pre-ADR-0008
// behaviour kept for bare registries.
func (r *Registry) Authorize(ctx context.Context, ref modulekit.CapabilityRef) (string, error) {
	r.mu.RLock()
	src, audit, owner := r.policy, r.auditSystem, r.owners[ref.Key()]
	r.mu.RUnlock()
	if src == nil || owner == modulekit.PlatformModuleID {
		// The platform cannot be disabled (ADR 0003 amendment, rule 3).
		return owner, nil
	}
	target := "capability " + ref.Key()
	decision, err := policy.Evaluate(ctx, src, target)
	if err != nil {
		return owner, err
	}
	if decision.System {
		if audit != nil {
			if err := audit(ctx, ref.Key(), policy.ModuleFrom(ctx)); err != nil {
				return owner, fmt.Errorf("%w: %s: %w", policy.ErrSystemCallNotAudited, target, err)
			}
		}
		return owner, nil
	}
	if owner != "" && !decision.Snapshot.ModuleEnabled(owner) {
		return owner, policy.Disabled(owner, target)
	}
	return owner, nil
}

func (r *Registry) RegisterModule(item modulekit.Module) error {
	descriptor := item.Descriptor()

	// Refused here rather than defaulted. A module that never declared where it
	// keeps its data is exactly the one whose author did not consider tenant
	// isolation, and silently assuming the safe answer would hide it.
	if !descriptor.Storage.Valid() {
		return fmt.Errorf("%w: module %s must declare Storage as %q, %q, or %q",
			ErrInvalidDescriptor, descriptor.ID,
			modulekit.StorageKernel, modulekit.StorageOwn, modulekit.StorageNone)
	}

	// The platform's name is reserved (ADR 0003 amendment): a module using it
	// could make a rejection or a failure log look like the platform's, and a
	// module offering a sannad.platform.* point could forge a platform flow.
	if modulekit.IsPlatformName(descriptor.ID) {
		return fmt.Errorf("%w: module ID %q is reserved for the platform", ErrInvalidDescriptor, descriptor.ID)
	}
	for _, ref := range descriptor.Provides {
		if modulekit.IsPlatformName(ref.Name) {
			return fmt.Errorf("%w: module %s provides %s; sannad.platform.* is reserved", ErrInvalidDescriptor, descriptor.ID, ref.Key())
		}
	}
	for _, point := range descriptor.Offers {
		if modulekit.IsPlatformName(point.Ref.Name) {
			return fmt.Errorf("%w: module %s offers %s; sannad.platform.* is reserved", ErrInvalidDescriptor, descriptor.ID, point.Ref.Key())
		}
	}
	if err := settingschema.ValidateDeclaration(descriptor.ID, descriptor.Settings, descriptor.SettingsVersion); err != nil {
		return err
	}

	// Refused at registration rather than discovered when a caller reaches the
	// bridge and gets a confusing 404. A module exposing something it does not
	// serve is a descriptor mistake, and the cheapest place to say so is here.
	provides := make(map[string]struct{}, len(descriptor.Provides))
	for _, ref := range descriptor.Provides {
		provides[ref.Key()] = struct{}{}
	}
	for _, ref := range descriptor.Exposed {
		if _, ok := provides[ref.Key()]; !ok {
			return fmt.Errorf("%w: module %s exposes %s but does not provide it",
				ErrInvalidDescriptor, descriptor.ID, ref.Key())
		}
	}
	// ADR 0013 §1: an exposed capability says what it does and whether it is
	// safe to run unasked. Declared, not defaulted.
	if err := modulekit.ValidateDocs(descriptor); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidDescriptor, err)
	}

	r.mu.Lock()
	if _, exists := r.modules[descriptor.ID]; exists {
		r.mu.Unlock()
		return ErrDuplicateModule
	}

	r.modules[descriptor.ID] = item
	r.installing = descriptor.ID
	for _, ref := range descriptor.Exposed {
		r.exposed[ref.Key()] = ref
	}
	r.mu.Unlock()

	// Hook points are offered before Install so a module can subscribe to its
	// own points, and so a later module's subscription finds them already
	// declared.
	installErr := func() error {
		for _, point := range descriptor.Offers {
			if err := r.hooks.Offer(descriptor.ID, point); err != nil {
				return err
			}
		}
		return item.Install(r)
	}()

	r.mu.Lock()
	r.installing = ""
	r.mu.Unlock()

	if installErr != nil {
		r.mu.Lock()
		delete(r.modules, descriptor.ID)
		for key, owner := range r.owners {
			if owner == descriptor.ID {
				delete(r.handlers, key)
				delete(r.owners, key)
			}
		}
		for _, capability := range descriptor.Provides {
			if _, owned := r.owners[capability.Key()]; !owned {
				delete(r.handlers, capability.Key())
			}
		}
		for _, capability := range descriptor.Exposed {
			delete(r.exposed, capability.Key())
		}
		r.mu.Unlock()
		return installErr
	}

	r.mu.Lock()
	r.registrationOrder = append(r.registrationOrder, descriptor.ID)
	r.mu.Unlock()

	return nil
}

func (r *Registry) RegisterCapability(ref modulekit.CapabilityRef, handler modulekit.Handler) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := ref.Key()
	if _, exists := r.handlers[key]; exists {
		return ErrDuplicateCapability
	}
	if r.installing == "" && r.policy != nil {
		return fmt.Errorf("%w: %s", ErrOwnerlessCapability, key)
	}

	r.handlers[key] = handler
	r.owners[key] = r.installing
	return nil
}

func (r *Registry) ResolveCapability(ref modulekit.CapabilityRef) (modulekit.Handler, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	handler, exists := r.handlers[ref.Key()]
	return handler, exists
}

// validateConsumes checks that every capability declared in a module's
// Consumes list is registered before StartAll proceeds. This catches
// wiring errors at boot rather than at runtime.
func (r *Registry) validateConsumes() error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var errs []error
	for _, id := range r.registrationOrder {
		m := r.modules[id]
		for _, ref := range m.Descriptor().Consumes {
			if _, ok := r.handlers[ref.Key()]; !ok {
				errs = append(errs, fmt.Errorf("registry: module %s consumes %s which is not registered", id, ref.Key()))
			}
		}
	}
	return errors.Join(errs...)
}

// IsExposed reports whether a capability was published for callers outside the
// process.
//
// The bridge asks this before dispatching. Resolving a capability is not enough:
// registration means other modules may call it, and publication is a separate,
// deliberate decision by the module's author.
func (r *Registry) IsExposed(ref modulekit.CapabilityRef) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.exposed[ref.Key()]
	return ok
}

// ListExposed returns the capabilities callable from outside the process,
// sorted. This is what an external integrator may discover; ListCapabilities
// includes internal ones and is not safe to publish.
func (r *Registry) ListExposed() []modulekit.CapabilityRef {
	r.mu.RLock()
	defer r.mu.RUnlock()

	refs := make([]modulekit.CapabilityRef, 0, len(r.exposed))
	for _, ref := range r.exposed {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Key() < refs[j].Key() })
	return refs
}

// SelfManagedStorage lists the modules that keep their own data.
//
// The startup report reads this. These modules are the isolation surface an
// operator is trusting rather than one the kernel enforces, and the audit that
// inspects database tables cannot see them at all.
func (r *Registry) SelfManagedStorage() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var ids []string
	for id, item := range r.modules {
		if item.Descriptor().Storage == modulekit.StorageOwn {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// ListExposedFor returns the exposed capabilities the tenant in ctx may call:
// ListExposed minus those whose owning module is disabled for it (ADR 0008).
// A listing that offered a capability every call to which is refused would
// send an integrator debugging a 403 the listing itself promised away.
//
// With no policy wired, or under a system context, it equals ListExposed. A
// context with no tenant is refused like a call, and a policy read failure is
// returned rather than answered with the unfiltered list.
func (r *Registry) ListExposedFor(ctx context.Context) ([]modulekit.CapabilityRef, error) {
	refs := r.ListExposed()
	r.mu.RLock()
	src := r.policy
	r.mu.RUnlock()
	if src == nil {
		return refs, nil
	}
	decision, err := policy.Evaluate(ctx, src, "capability listing")
	if err != nil {
		return nil, err
	}
	if decision.System {
		return refs, nil
	}
	out := refs[:0:0]
	for _, ref := range refs {
		owner, _ := r.CapabilityOwner(ref)
		if owner == "" || decision.Snapshot.ModuleEnabled(owner) {
			out = append(out, ref)
		}
	}
	return out, nil
}

func (r *Registry) ListCapabilities() []modulekit.CapabilityRef {
	r.mu.RLock()
	defer r.mu.RUnlock()

	capabilities := make([]modulekit.CapabilityRef, 0)
	for _, item := range r.modules {
		capabilities = append(capabilities, item.Descriptor().Provides...)
	}

	sort.Slice(capabilities, func(i, j int) bool {
		return capabilities[i].Key() < capabilities[j].Key()
	})

	return capabilities
}

// StartAll calls Start on every registered module in registration order.
// If any module fails to start, already-started modules are stopped in
// reverse order before the error is returned.
func (r *Registry) StartAll(ctx context.Context) error {
	if err := r.validateConsumes(); err != nil {
		return err
	}

	r.mu.RLock()
	order := make([]string, len(r.registrationOrder))
	copy(order, r.registrationOrder)
	r.mu.RUnlock()

	started := make([]string, 0, len(order))
	for _, id := range order {
		r.mu.RLock()
		m := r.modules[id]
		r.mu.RUnlock()

		// Stamped so a capability call made from Start, or from a goroutine
		// Start launches, is attributable to this module.
		if err := m.Start(policy.WithModule(ctx, id)); err != nil {
			_ = r.stopModules(ctx, started)
			return fmt.Errorf("registry: module %s failed to start: %w", id, err)
		}
		started = append(started, id)
	}
	return nil
}

// StopAll calls Stop on every registered module in reverse registration order.
// All modules are stopped even if some return errors; errors are joined.
func (r *Registry) StopAll(ctx context.Context) error {
	r.mu.RLock()
	order := make([]string, len(r.registrationOrder))
	copy(order, r.registrationOrder)
	r.mu.RUnlock()

	return r.stopModules(ctx, order)
}

func (r *Registry) stopModules(ctx context.Context, ids []string) error {
	var errs []error
	for i := len(ids) - 1; i >= 0; i-- {
		r.mu.RLock()
		m := r.modules[ids[i]]
		r.mu.RUnlock()

		if err := m.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("registry: module %s failed to stop: %w", ids[i], err))
		}
	}
	return errors.Join(errs...)
}

// OfferHook implements modulekit.HookRegistrar. A module normally declares its
// hook points in its Descriptor; this exists for points computed at install
// time.
func (r *Registry) OfferHook(point modulekit.HookPoint) error {
	r.mu.RLock()
	owner := r.installing
	r.mu.RUnlock()
	if owner == "" {
		return fmt.Errorf("%w: OfferHook called outside module installation", modulekit.ErrInvalidHookPoint)
	}
	if modulekit.IsPlatformName(point.Ref.Name) {
		return fmt.Errorf("%w: module %s offers %s; sannad.platform.* is reserved", modulekit.ErrInvalidHookPoint, owner, point.Ref.Key())
	}
	return r.hooks.Offer(owner, point)
}

// Subscribe implements modulekit.HookRegistrar.
//
// The subscriber's module ID is taken from the module being installed, not from
// the Subscription. A module cannot subscribe under another module's name, so
// the attribution in a rejection or a failure log is trustworthy.
func (r *Registry) Subscribe(sub modulekit.Subscription) error {
	r.mu.RLock()
	subscriber := r.installing
	r.mu.RUnlock()
	if subscriber == "" {
		return fmt.Errorf("%w: Subscribe called outside module installation", modulekit.ErrInvalidHookPoint)
	}
	sub.ModuleID = subscriber
	return r.hooks.Subscribe(sub)
}

// Hooks returns the hook registry for dispatch.
func (r *Registry) Hooks() *hooks.Registry { return r.hooks }

// Notify, Validate, and Transform forward to the hook registry so a module can
// fire the hook points it owns through the Registrar it already holds.
//
// Without these a module could declare a hook point and never dispatch it,
// because dispatch lives in an internal package a community module may not
// import. The offer would compile, subscribers would attach, and the hook would
// simply never fire — the failure being silence rather than an error.
func (r *Registry) Notify(ctx context.Context, ref modulekit.HookRef, value any) error {
	value, err := r.filterHookValue(ctx, ref, value)
	if err != nil {
		return err
	}
	return r.hooks.Notify(ctx, ref, value)
}

func (r *Registry) Validate(ctx context.Context, ref modulekit.HookRef, value any) error {
	value, err := r.filterHookValue(ctx, ref, value)
	if err != nil {
		return err
	}
	return r.hooks.Validate(ctx, ref, value)
}

func (r *Registry) Transform(ctx context.Context, ref modulekit.HookRef, value any) (any, error) {
	value, err := r.filterHookValue(ctx, ref, value)
	if err != nil {
		return nil, err
	}
	return r.hooks.Transform(ctx, ref, value)
}

// filterHookValue applies the custom fields payload filter to a hook value
// before any subscriber sees it, resolving definitions against the point's
// owner: the module whose flow the value belongs to (ADR 0010 §5).
func (r *Registry) filterHookValue(ctx context.Context, ref modulekit.HookRef, value any) (any, error) {
	f := r.payloadFilter()
	if f == nil || value == nil {
		return value, nil
	}
	owner, point, ok := r.hooks.Owner(ref)
	if !ok {
		return value, nil // the dispatcher reports the missing point
	}
	if err := f.CheckHookValue(point.Kind, value); err != nil {
		return nil, fmt.Errorf("hook %s: %w", ref.Key(), err)
	}
	return f.FilterPayload(ctx, owner, value)
}

// OfferedPoints forwards to the hook registry so a module installing itself
// can check the kind of a point it wants to subscribe to before asking to
// subscribe, and report a clear mismatch rather than a runtime dispatch
// surprise. Used by the WASM tier, whose manifest states an expected kind
// separately from the subscription itself.
func (r *Registry) OfferedPoints() []modulekit.HookPoint {
	return r.hooks.OfferedPoints()
}

// Asserted so a module can rely on HookDispatcherFrom succeeding.
var _ modulekit.HookDispatcher = (*Registry)(nil)
