package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/getkayan/kayan/core/audit"
	"github.com/getkayan/kayan/core/identity"
	"github.com/getkayan/kayan/core/rbac"
	"github.com/getkayan/kayan/core/tenant"
	"github.com/sannados/sannad/pkg/modulekit"
)

// ErrEscalation is returned when a caller tries to assign, revoke, or define
// a role granting a permission the caller does not hold.
//
// Before this check, roles:write let any holder assign any role, so an
// "admin" could assign itself "owner" and gain everything ADR 0008 and 0009
// reserve to owners, modules:write included. The rule now: you may only hand
// out, take away, or define what you yourself hold.
var ErrEscalation = errors.New("auth: role grants a permission the caller does not hold")

// effectivePermissions resolves a role's permissions including inherited
// roles, guarding against inheritance cycles.
func (service *Service) effectivePermissions(ctx context.Context, role string) ([]string, error) {
	repo := &rbacRepo{db: service.db}
	seen := map[string]bool{}
	var perms []string
	var walk func(name string) error
	walk = func(name string) error {
		if seen[name] {
			return nil
		}
		seen[name] = true
		def, err := repo.GetRole(ctx, name)
		if err != nil {
			return err
		}
		perms = append(perms, def.Permissions...)
		for _, parent := range def.Inherits {
			if err := walk(parent); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(role); err != nil {
		return nil, err
	}
	return perms, nil
}

// requireHolds refuses unless callerID holds every permission in perms.
// A wildcard grant is checked literally against the caller's grants, so an
// admin holding settings:write:* may hand out settings:write:* and any single
// settings:write:<module>, but not modules:write or **.
//
// Not HasPermission: Kayan matches a grant against a concrete permission, and
// never treats "**" as granting a requested pattern such as "webhooks:*" —
// so an owner would fail to hold the admin role's own grants. Holding is a
// pattern comparison: some grant of the caller's must cover the permission.
func (service *Service) requireHolds(ctx context.Context, callerID string, perms []string) error {
	grants, err := service.rbac.GetPermissions(ctx, callerID)
	if err != nil {
		return err
	}
	var missing []string
	for _, p := range perms {
		held := false
		for _, g := range grants {
			if covers(g, p) {
				held = true
				break
			}
		}
		if !held {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("%w: %v", ErrEscalation, missing)
	}
	return nil
}

// covers reports whether grant subsumes perm, both read as Kayan patterns:
// "**" covers every remaining segment (and is covered only by "**"), "*"
// covers exactly one segment, literal or "*", anything else must be equal.
func covers(grant, perm string) bool {
	gs, ps := strings.Split(grant, ":"), strings.Split(perm, ":")
	for i, g := range gs {
		if g == "**" {
			return i < len(ps) || len(ps) == 0
		}
		if i >= len(ps) || ps[i] == "**" {
			return false
		}
		if g != "*" && g != ps[i] {
			return false
		}
	}
	return len(gs) == len(ps)
}

// AssignRoleAs assigns role to identityID on behalf of callerID, refusing
// a role that grants anything the caller does not hold.
func (service *Service) AssignRoleAs(ctx context.Context, callerID, identityID, role string) error {
	perms, err := service.effectivePermissions(ctx, role)
	if err != nil {
		return err
	}
	if err := service.requireHolds(ctx, callerID, perms); err != nil {
		service.logAudit(ctx, audit.EventRoleAssigned, tenantOf(ctx), callerID, identityID, false,
			fmt.Sprintf("assigning role %q refused: %v", role, err))
		return err
	}
	return service.AssignRole(ctx, identityID, role)
}

// RevokeRoleAs revokes role from identityID on behalf of callerID. Taking a
// role away needs the same standing as handing it out, or an admin could
// strip the owner role from every owner.
func (service *Service) RevokeRoleAs(ctx context.Context, callerID, identityID, role string) error {
	perms, err := service.effectivePermissions(ctx, role)
	if err != nil && !errors.Is(err, rbac.ErrRoleNotFound) {
		return err
	}
	if err := service.requireHolds(ctx, callerID, perms); err != nil {
		return err
	}
	return service.RevokeRole(ctx, identityID, role)
}

// DefineRole creates or replaces a role definition in the tenant in ctx on
// behalf of callerID. The caller must hold every permission the new
// definition grants, including through Inherits, and, when replacing an
// existing role, every permission it grants today: otherwise a caller could
// widen a role it holds, or empty one it does not, such as "owner".
func (service *Service) DefineRole(ctx context.Context, callerID string, role rbac.Role) error {
	if err := requireTenant(ctx); err != nil {
		return err
	}
	if role.Name == "" {
		return errors.New("auth: role must have a name")
	}
	repo := &rbacRepo{db: service.db}
	var before []string
	if current, err := service.effectivePermissions(ctx, role.Name); err == nil {
		before = current
	} else if !errors.Is(err, rbac.ErrRoleNotFound) {
		return err
	}
	after := append([]string(nil), role.Permissions...)
	for _, parent := range role.Inherits {
		if parent == role.Name {
			return errors.New("auth: a role cannot inherit itself")
		}
		inherited, err := service.effectivePermissions(ctx, parent)
		if err != nil {
			return err
		}
		after = append(after, inherited...)
	}
	if err := service.requireHolds(ctx, callerID, append(before, after...)); err != nil {
		service.logAudit(ctx, "role.defined", tenantOf(ctx), callerID, role.Name, false, err.Error())
		return err
	}
	if role.Name == OwnerRole && !ownerRoleStillOwns(after) {
		service.logAudit(ctx, "role.defined", tenantOf(ctx), callerID, role.Name, false, ErrLastOwner.Error())
		return ErrLastOwner
	}
	if err := repo.SaveRole(ctx, &role); err != nil {
		return err
	}
	oldJSON, _ := json.Marshal(before)
	newJSON, _ := json.Marshal(role)
	event := audit.NewEvent("role.defined").Tenant(tenantOf(ctx)).Actor(callerID).Subject(role.Name).
		Resource("role", role.Name).Change(identity.JSON(oldJSON), identity.JSON(newJSON)).Success().Build()
	_ = service.audit.Log(ctx, event)
	return nil
}

// ListRoles returns the tenant's role definitions.
func (service *Service) ListRoles(ctx context.Context) ([]*rbac.Role, error) {
	return (&rbacRepo{db: service.db}).ListRoles(ctx)
}

func tenantOf(ctx context.Context) string {
	caller, _ := modulekit.CallerFrom(ctx)
	if caller.TenantID != "" {
		return caller.TenantID
	}
	return tenantFromCtx(ctx)
}

func tenantFromCtx(ctx context.Context) string { return tenant.IDFromContext(ctx) }
