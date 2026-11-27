package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/getkayan/kayan/core/audit"
	"github.com/getkayan/kayan/core/rbac"
	"github.com/getkayan/kayan/core/tenant"
	"github.com/sannados/sannad/internal/platform/storage"
	"github.com/sannados/sannad/pkg/modulekit"
	"gorm.io/gorm"
)

// Nothing in this codebase limited what an authenticated caller could do
// inside its own tenant — any account or service account could reach every
// route requireAuth admitted. Kayan v0.3.0's core/rbac supplies hierarchical
// roles, wildcard permissions ("webhooks:*"), and inheritance; this file is
// the storage adapter and the tenant-scoping it needs, the same shape as
// every other Kayan integration in this package.
//
// **Not kayan-gorm's own RBACRepository.** It was inspected before writing
// this and turned out to have a real gap: GetIdentityRoles and GetRole issue
// no tenant_id predicate at all, despite role_definitions being keyed on
// (name, tenant_id) — an assignment or definition from one tenant is visible
// to a query from any other.
//
// **Isolated by the ordinary callback, not by hand.** RoleAssignment and
// RoleDefinition implement tenant.TenantAware and bootstrap registers them as
// scoped models, so every query here is predicated and every insert stamped
// by internal/platform/tenancy, and no method writes a tenant predicate.
//
// They were hand-scoped until 2026-11-26. The reason recorded then was that a
// FirstOrCreate through the callback produced a row with an empty tenant_id.
// Nothing here uses FirstOrCreate any more, and every RBAC path runs with the
// tenant already in context — the request's signed token, or registration's
// tenant.WithTenantID before the first role is assigned — so none of them is
// the accounts-at-login case that justifies an exemption. Unlike accounts and
// service accounts, there is no lookup here that must happen before a tenant
// is known. See the roadmap entry for the negative control.

// RoleAssignment records that identityID holds role within one tenant.
type RoleAssignment struct {
	ID         uint   `gorm:"primaryKey;autoIncrement"`
	TenantID   string `gorm:"column:tenant_id;index"`
	IdentityID string `gorm:"index:idx_role_assignments_identity;not null"`
	Role       string `gorm:"index:idx_role_assignments_identity;not null"`
	CreatedAt  time.Time
}

func (RoleAssignment) TableName() string        { return "role_assignments" }
func (a *RoleAssignment) GetTenantID() string   { return a.TenantID }
func (a *RoleAssignment) SetTenantID(id string) { a.TenantID = id }

// RoleDefinition is one tenant's definition of a role: what it grants, and
// what other roles it inherits from. Definitions are tenant-scoped, not
// platform-global — a tenant may define "billing_admin" however it needs to
// without touching any other tenant's catalog. See SeedDefaultRoles for the
// starter catalog every tenant gets.
type RoleDefinition struct {
	Name        string   `gorm:"primaryKey"`
	TenantID    string   `gorm:"column:tenant_id;primaryKey"`
	Permissions []string `gorm:"type:text;serializer:json"`
	Inherits    []string `gorm:"type:text;serializer:json"`
	Description string
}

func (RoleDefinition) TableName() string        { return "role_definitions" }
func (d *RoleDefinition) GetTenantID() string   { return d.TenantID }
func (d *RoleDefinition) SetTenantID(id string) { d.TenantID = id }

// ScopedModels lists the auth models bootstrap registers as tenant-scoped.
func ScopedModels() []tenant.TenantAware {
	return []tenant.TenantAware{&RoleAssignment{}, &RoleDefinition{}, &RevokedSession{}}
}

// requireTenant refuses RBAC work with no tenant in context. The isolation
// callback would refuse it too; failing here gives the auth-specific error.
func requireTenant(ctx context.Context) error {
	if tenant.IDFromContext(ctx) == "" {
		return ErrNoTenant
	}
	return nil
}

// rbacRepo implements rbac.RBACStorage and rbac.RoleStore. Tenant scoping is
// the isolation callback's; see the comment at the top of this file.
type rbacRepo struct {
	db *gorm.DB
}

func (r *rbacRepo) GetIdentityRoles(ctx context.Context, identityID any) ([]string, error) {
	if err := requireTenant(ctx); err != nil {
		return nil, err
	}
	id := fmt.Sprintf("%v", identityID)
	var assignments []RoleAssignment
	err := r.db.WithContext(ctx).
		Where("identity_id = ?", id).
		Find(&assignments).Error
	if err != nil {
		return nil, fmt.Errorf("auth: get identity roles: %w", err)
	}
	roles := make([]string, len(assignments))
	for i, a := range assignments {
		roles[i] = a.Role
	}
	return roles, nil
}

// SetIdentityRoles replaces every role held by identityID within the tenant
// in ctx. Required to satisfy rbac.RBACStorage; AssignRole/RevokeRole below
// are the finer-grained surface this service actually uses.
func (r *rbacRepo) SetIdentityRoles(ctx context.Context, identityID any, roles []string) error {
	if err := requireTenant(ctx); err != nil {
		return err
	}
	id := fmt.Sprintf("%v", identityID)
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("identity_id = ?", id).
			Delete(&RoleAssignment{}).Error; err != nil {
			return fmt.Errorf("auth: delete old roles: %w", err)
		}
		for _, role := range roles {
			assignment := RoleAssignment{IdentityID: id, Role: role, CreatedAt: time.Now()}
			if err := tx.Create(&assignment).Error; err != nil {
				return fmt.Errorf("auth: assign role %q: %w", role, err)
			}
		}
		return nil
	})
}

func (r *rbacRepo) GetRole(ctx context.Context, name string) (*rbac.Role, error) {
	if err := requireTenant(ctx); err != nil {
		return nil, err
	}
	var model RoleDefinition
	err := r.db.WithContext(ctx).
		Where("name = ?", name).
		First(&model).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("%w: %q", rbac.ErrRoleNotFound, name)
	}
	if err != nil {
		return nil, fmt.Errorf("auth: get role %q: %w", name, err)
	}
	return &rbac.Role{
		Name:        model.Name,
		Permissions: model.Permissions,
		Inherits:    model.Inherits,
		Description: model.Description,
	}, nil
}

// SaveRole replaces the tenant's definition of role.Name. Delete then
// Create, not GORM's Save: Save's update-then-insert fallback is a call shape
// the isolation callback does not need to be trusted with.
func (r *rbacRepo) SaveRole(ctx context.Context, role *rbac.Role) error {
	if err := requireTenant(ctx); err != nil {
		return err
	}
	if role == nil || role.Name == "" {
		return errors.New("auth: role must have a name")
	}
	model := &RoleDefinition{
		Name:        role.Name,
		Permissions: role.Permissions,
		Inherits:    role.Inherits,
		Description: role.Description,
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("name = ?", role.Name).Delete(&RoleDefinition{}).Error; err != nil {
			return fmt.Errorf("auth: save role %q: %w", role.Name, err)
		}
		if err := tx.Create(model).Error; err != nil {
			return fmt.Errorf("auth: save role %q: %w", role.Name, err)
		}
		return nil
	})
}

func (r *rbacRepo) DeleteRole(ctx context.Context, name string) error {
	if err := requireTenant(ctx); err != nil {
		return err
	}
	return r.db.WithContext(ctx).
		Where("name = ?", name).
		Delete(&RoleDefinition{}).Error
}

func (r *rbacRepo) ListRoles(ctx context.Context) ([]*rbac.Role, error) {
	if err := requireTenant(ctx); err != nil {
		return nil, err
	}
	var models []RoleDefinition
	if err := r.db.WithContext(ctx).Find(&models).Error; err != nil {
		return nil, fmt.Errorf("auth: list roles: %w", err)
	}
	roles := make([]*rbac.Role, 0, len(models))
	for _, model := range models {
		roles = append(roles, &rbac.Role{
			Name:        model.Name,
			Permissions: model.Permissions,
			Inherits:    model.Inherits,
			Description: model.Description,
		})
	}
	return roles, nil
}

var (
	_ rbac.RBACStorage = (*rbacRepo)(nil)
	_ rbac.RoleStore   = (*rbacRepo)(nil)
)

// DefaultRoleCatalog is what SeedDefaultRoles installs for a new tenant. It
// is deliberately small and kernel-scoped: modules that need their own
// permissions declare and check their own, using the same rbac.Manager this
// package exposes — this catalog only covers the resources the kernel itself
// owns (webhooks, service accounts, role management) so a tenant is
// immediately usable without an operator hand-authoring roles first.
var DefaultRoleCatalog = []rbac.Role{
	{
		Name: "owner",
		// "**" (WildcardSuffix), not "*": a bare "*" (WildcardSegment) matches
		// exactly one segment, so it would grant "webhooks" but not
		// "webhooks:write" — found the hard way, chasing a permission check
		// that resolved the role, found the assignment, and still denied.
		// "**" matches one or more remaining segments, which is the "every
		// kernel-managed resource" this role is meant to grant.
		Permissions: []string{"**"},
		Description: "Full access to every kernel-managed resource in this tenant.",
	},
	{
		Name: "admin",
		// modules:read but not modules:write: an admin sees which modules are
		// enabled; switching one off can remove a validator another module's
		// flow relies on, which is an owner decision (ADR 0008).
		// settings:write:* lets an admin write every module's settings; a
		// tenant narrows it by replacing the grant with settings:write:<module
		// ID> entries (ADR 0009 §5). customfields:write:* likewise for custom
		// field definitions (ADR 0010 §8). Keep in step with migration 00021.
		Permissions: []string{"webhooks:*", "service_accounts:*", "roles:*", "modules:read", "settings:read", "settings:write:*", "customfields:read", "customfields:write:*"},
		Description: "Manages webhooks, service accounts, role assignments, module settings, and custom fields; reads module policy.",
	},
	{
		Name:        "member",
		Permissions: []string{"webhooks:read", "service_accounts:read"},
		Description: "Ordinary authenticated member: read access to kernel-managed resources.",
	},
	{
		Name:        "viewer",
		Permissions: []string{},
		Description: "Authenticated, no kernel-management permissions.",
	},
}

// SeedDefaultRoles installs DefaultRoleCatalog for tenantID, skipping any
// role name that already has a definition — a tenant that customised
// "admin" must not have that customisation overwritten by a later call.
//
// tenantID must match the tenant already in ctx when ctx carries one: a seed
// for one tenant must not be issuable from inside another's request.
func (service *Service) SeedDefaultRoles(ctx context.Context, tenantID string) error {
	if tenantID == "" {
		return ErrNoTenant
	}
	if current := tenant.IDFromContext(ctx); current != "" && current != tenantID {
		return fmt.Errorf("auth: seed roles for %q under tenant %q: %w", tenantID, current, ErrNoTenant)
	}
	ctx = tenant.WithTenantID(ctx, tenantID)
	for i := range DefaultRoleCatalog {
		role := DefaultRoleCatalog[i]
		var existing RoleDefinition
		err := service.db.WithContext(ctx).
			Where("name = ?", role.Name).
			First(&existing).Error
		if err == nil {
			continue // already defined; a customisation is not overwritten.
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("auth: seed default roles: %w", err)
		}
		model := &RoleDefinition{
			Name:        role.Name,
			Permissions: role.Permissions,
			Inherits:    role.Inherits,
			Description: role.Description,
		}
		if err := service.db.WithContext(ctx).Create(model).Error; err != nil {
			return fmt.Errorf("auth: seed role %q: %w", role.Name, err)
		}
	}
	return nil
}

// AssignRole grants role to identityID within the tenant in ctx. A duplicate
// assignment is not an error: granting a role someone already holds is a
// no-op, not a conflict a caller needs to handle specially.
func (service *Service) AssignRole(ctx context.Context, identityID, role string) error {
	tenantID := tenant.IDFromContext(ctx)
	if tenantID == "" {
		return ErrNoTenant
	}
	var existing RoleAssignment
	err := service.db.WithContext(ctx).
		Where("identity_id = ? AND role = ?", identityID, role).
		First(&existing).Error
	if err == nil {
		return nil // already held.
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("auth: assign role %q to %s: %w", role, identityID, err)
	}
	assignment := &RoleAssignment{IdentityID: identityID, Role: role, CreatedAt: time.Now()}
	if err := service.db.WithContext(ctx).Create(assignment).Error; err != nil {
		return fmt.Errorf("auth: assign role %q to %s: %w", role, identityID, err)
	}
	caller, _ := modulekit.CallerFrom(ctx)
	service.logAudit(ctx, audit.EventRoleAssigned, tenantID, caller.Subject, identityID, true,
		fmt.Sprintf("role %q assigned", role))
	return nil
}

// RevokeRole removes role from identityID within the tenant in ctx.
//
// The transaction runs under storage.Retry. Two owners revoking each other at
// once conflict on the owner rows (a lock wait on PostgreSQL, SQLITE_BUSY on
// SQLite); the loser's whole transaction is retried, re-reads the owner count,
// and is refused with ErrLastOwner rather than surfacing the lock error.
func (service *Service) RevokeRole(ctx context.Context, identityID, role string) error {
	tenantID := tenant.IDFromContext(ctx)
	if tenantID == "" {
		return ErrNoTenant
	}
	err := storage.Retry(ctx, storage.DefaultRetry, func() error {
		return service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// Lock the owner rows first, then delete, then require one left:
			// the lock is what stops two owners revoking each other
			// concurrently.
			if role == OwnerRole {
				if _, err := lockedOwnerCount(tx); err != nil {
					return err
				}
			}
			if err := tx.Where("identity_id = ? AND role = ?", identityID, role).Delete(&RoleAssignment{}).Error; err != nil {
				return err
			}
			if role == OwnerRole {
				return requireOwnerRemains(tx)
			}
			return nil
		})
	}, nil)
	if errors.Is(err, ErrLastOwner) {
		return err
	}
	if err != nil {
		return fmt.Errorf("auth: revoke role %q from %s: %w", role, identityID, err)
	}
	caller, _ := modulekit.CallerFrom(ctx)
	service.logAudit(ctx, audit.EventRoleRevoked, tenantID, caller.Subject, identityID, true,
		fmt.Sprintf("role %q revoked", role))
	return nil
}

// ListIdentityRoles returns the roles identityID holds within the tenant in
// ctx.
func (service *Service) ListIdentityRoles(ctx context.Context, identityID string) ([]string, error) {
	if err := requireTenant(ctx); err != nil {
		return nil, err
	}
	var assignments []RoleAssignment
	err := service.db.WithContext(ctx).
		Where("identity_id = ?", identityID).
		Find(&assignments).Error
	if err != nil {
		return nil, fmt.Errorf("auth: list roles for %s: %w", identityID, err)
	}
	roles := make([]string, len(assignments))
	for i, a := range assignments {
		roles[i] = a.Role
	}
	return roles, nil
}

// HasPermission reports whether identityID holds permission within the
// tenant in ctx, resolving role inheritance and wildcards.
func (service *Service) HasPermission(ctx context.Context, identityID, permission string) (bool, error) {
	return service.rbac.AuthorizePermission(ctx, identityID, permission)
}

// ErrPermissionDenied is returned by RequirePermission when the check
// resolves to false rather than erroring — the caller is known and simply
// lacks the permission, as opposed to a broken role definition.
var ErrPermissionDenied = errors.New("auth: permission denied")

// RequirePermission is HasPermission with an error contract a caller can
// return directly from a request handler.
func (service *Service) RequirePermission(ctx context.Context, identityID, permission string) error {
	ok, err := service.HasPermission(ctx, identityID, permission)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s needs %q", ErrPermissionDenied, identityID, permission)
	}
	return nil
}
