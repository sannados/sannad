// Package customfields stores tenant-defined custom field definitions and
// enforces them on module entities (ADR 0010).
//
// The values live in the owning module's row. This package owns only the
// definitions; the kernel store's adapter asks it, through
// storage.ExtensionPolicy, to validate writes, carry hidden values forward,
// and filter reads. Field and Revision are tenant-scoped by the isolation
// callback; nothing here writes a tenant predicate.
package customfields

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sannados/sannad/pkg/modulekit"
)

// Field is one tenant's definition of one custom field.
type Field struct {
	TenantID        string
	ModuleID        string
	EntityType      string
	FieldKey        string
	Type            string
	Required        bool
	ConstraintsJSON string
	LabelJSON       string
	DescriptionJSON string
	PersonalData    bool
	InEvents        bool
	BackfillJSON    string
	State           string
	UpdatedBy       string
	UpdatedAt       time.Time
}

func (f *Field) GetTenantID() string   { return f.TenantID }
func (f *Field) SetTenantID(id string) { f.TenantID = id }
func (Field) TableName() string        { return "custom_fields" }

// Revision guards concurrent definition changes for one (module, entity
// type) in one tenant: each change inserts the next revision, and the primary
// key refuses a second writer that read the same state.
type Revision struct {
	TenantID   string
	ModuleID   string
	EntityType string
	Revision   int64
	Actor      string
	CreatedAt  time.Time
}

func (r *Revision) GetTenantID() string   { return r.TenantID }
func (r *Revision) SetTenantID(id string) { r.TenantID = id }
func (Revision) TableName() string        { return "custom_field_revisions" }

// def is a decoded Field.
type def struct {
	modulekit.CustomFieldDef
	Backfill json.RawMessage
}

func (f Field) decode() (def, error) {
	d := def{CustomFieldDef: modulekit.CustomFieldDef{
		Key: f.FieldKey, Type: modulekit.SettingType(f.Type), Required: f.Required,
		PersonalData: f.PersonalData, InEvents: f.InEvents, State: modulekit.FieldState(f.State),
	}}
	if f.ConstraintsJSON != "" {
		if err := json.Unmarshal([]byte(f.ConstraintsJSON), &d.Constraints); err != nil {
			return d, fmt.Errorf("customfields: decode constraints of %q: %w", f.FieldKey, err)
		}
	}
	if f.LabelJSON != "" {
		if err := json.Unmarshal([]byte(f.LabelJSON), &d.Label); err != nil {
			return d, fmt.Errorf("customfields: decode label of %q: %w", f.FieldKey, err)
		}
	}
	if f.DescriptionJSON != "" {
		if err := json.Unmarshal([]byte(f.DescriptionJSON), &d.Description); err != nil {
			return d, fmt.Errorf("customfields: decode description of %q: %w", f.FieldKey, err)
		}
	}
	if f.BackfillJSON != "" {
		d.Backfill = json.RawMessage(f.BackfillJSON)
	}
	return d, nil
}

func (d def) settingDef() modulekit.SettingDef {
	return modulekit.SettingDef{Key: d.Key, Type: d.Type, Constraints: d.Constraints}
}

var (
	// ErrNeedsTenant is returned for an operation with no tenant in context.
	ErrNeedsTenant = fmt.Errorf("%w: custom fields need a tenant", modulekit.ErrNoCallContext)

	// ErrUnknownType is returned for a module or entity type that is not
	// declared by an installed module.
	ErrUnknownType = errors.New("customfields: no such extensible type")

	// ErrUnknownField is returned for a key with no definition.
	ErrUnknownField = errors.New("customfields: no such field")

	// ErrInvalidDefinition is returned for a malformed definition.
	ErrInvalidDefinition = errors.New("customfields: invalid field definition")

	// ErrFieldKeyPending is returned when a field is created under the key of
	// a deleted field whose values are not yet purged (ADR 0010 §4).
	ErrFieldKeyPending = errors.New("customfields: the key belongs to a deleted field whose values are not purged; restore it, or purge it and then reuse the key")

	// ErrPersonalDataDowngrade is returned when personal_data would change
	// from true to false.
	ErrPersonalDataDowngrade = errors.New("customfields: personal_data cannot change from true to false; delete the field and create a new one")

	// ErrTypeChange is returned when a field's type would change.
	ErrTypeChange = errors.New("customfields: a field's type is permanent; delete it and create a new key")

	// ErrTooManyFields is returned when a type's MaxFields would be exceeded.
	ErrTooManyFields = errors.New("customfields: the entity type has as many fields as it allows")

	// ErrInvalidTransition is returned for a state change the field's current
	// state does not allow (restore while purging, purge while live).
	ErrInvalidTransition = errors.New("customfields: not allowed in the field's current state")

	// ErrConcurrentChange is returned when another writer committed first.
	ErrConcurrentChange = errors.New("customfields: changed concurrently, re-read and retry")
)

// ValueError lists every problem with a write's custom field values, by key
// and rule. It never contains a value.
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
	return modulekit.ErrExtensionValue.Error() + ": " + strings.Join(parts, "; ")
}

func (e *ValueError) Unwrap() error { return modulekit.ErrExtensionValue }

// ProblemList returns the problems in key order, as "key: rule".
func (e *ValueError) ProblemList() []string {
	keys := make([]string, 0, len(e.Problems))
	for k := range e.Problems {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + ": " + e.Problems[k]
	}
	return out
}
