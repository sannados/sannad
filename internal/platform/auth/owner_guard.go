package auth

import (
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// OwnerRole is the role whose holders own a tenant. A tenant must always have
// at least one: every owner-only permission (modules:write, identities:write,
// audit:read, and the ability to grant them) is unreachable without one, and
// nothing in the platform can mint a new owner for a tenant that lost its last.
const OwnerRole = "owner"

// ErrLastOwner is returned when a change would leave the tenant with no owner:
// revoking the owner role from its last holder, deleting the last owner's
// account, or redefining the owner role so it no longer grants everything.
// Transfer ownership first by assigning the owner role to someone else.
var ErrLastOwner = errors.New("auth: refused: the tenant would be left without an owner; assign the owner role to another account first")

// lockedOwnerCount counts the tenant's owner assignments inside tx. On
// PostgreSQL it takes row locks, so two owners revoking each other at the same
// time serialise: the second re-reads after the first commits and sees itself
// as the last owner. SQLite serialises writers itself and has no FOR UPDATE.
// Tenant scoping is the isolation callback's; tx must carry the tenant.
func lockedOwnerCount(tx *gorm.DB) (int64, error) {
	if tx.Dialector.Name() == "postgres" {
		var rows []RoleAssignment
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("role = ?", OwnerRole).Find(&rows).Error
		return int64(len(rows)), err
	}
	var n int64
	err := tx.Model(&RoleAssignment{}).Where("role = ?", OwnerRole).Count(&n).Error
	return n, err
}

// requireOwnerRemains runs inside a transaction after a change that may have
// removed an owner, and refuses (rolling the change back) if none is left.
func requireOwnerRemains(tx *gorm.DB) error {
	n, err := lockedOwnerCount(tx)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLastOwner
	}
	return nil
}

// ownerRoleStillOwns reports whether a definition of the owner role still
// grants every permission. Redefining it to grant less would leave every
// owner without the powers ownership means, which is the last-owner failure by
// another route.
func ownerRoleStillOwns(effective []string) bool {
	for _, p := range effective {
		if covers(p, "**") {
			return true
		}
	}
	return false
}
