package modulekit

import (
	"context"
	"errors"
)

// EventPublisher is the module-facing asynchronous event surface.
// Modules publish events but do not own or close the deployment's broker.
type EventPublisher interface {
	Publish(ctx context.Context, subject string, payload any) error
}

// ModulePublisherSource is implemented by a Registrar that can give the module
// being installed an event publisher bound to its identity.
type ModulePublisherSource interface {
	ModulePublisher() (EventPublisher, error)
}

// PublisherFrom returns an event publisher bound to the module being
// installed. Call it from Install.
//
// Prefer it to a publisher passed into the module's constructor. The kernel
// stamps the module's ID on every event published through it — consumers see
// who published, and a module cannot claim to be another — and refuses a
// publish for a tenant that has the module disabled (ADR 0008). A publisher
// handed in by the entrypoint carries neither guarantee.
func PublisherFrom(reg Registrar) (EventPublisher, error) {
	source, ok := reg.(ModulePublisherSource)
	if !ok {
		return nil, errors.New("modulekit: this registrar cannot provide a module publisher")
	}
	return source.ModulePublisher()
}

// TenantAware is the public structural form of Kayan's tenant.TenantAware.
type TenantAware interface {
	GetTenantID() string
	SetTenantID(string)
}

// ScopedModelProvider declares the tenant-owned models a module ships.
// The host registers them before migrations and installation.
type ScopedModelProvider interface {
	ScopedModels() []TenantAware
}

type systemContextKey struct{}

// WithSystemContext marks deliberate trusted work that may span tenants.
// Never derive this from request input. It disables the storage isolation
// boundary for the returned context and is intended only for migrations,
// platform administration, and explicit cross-tenant background jobs.
func WithSystemContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, systemContextKey{}, true)
}

// IsSystemContext reports whether a trusted caller explicitly enabled
// cross-tenant storage access.
func IsSystemContext(ctx context.Context) bool {
	allowed, _ := ctx.Value(systemContextKey{}).(bool)
	return allowed
}
