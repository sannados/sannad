package modulekit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Custom fields are tenant-defined values on a module's entities (ADR 0010).
// A module that opts in stores them in one column of its own table, carried on
// its model as an Extensions value, and declares the entity type in
// Descriptor.Extends. Tenants define the fields; the module never names them.
//
// On the kernel store the storage adapter validates every write of an
// Extensible model against the tenant's definitions, keeps the values of
// deleted fields hidden, and removes them from reads. A Storage: own module
// does the same through the CustomFields handle.

// Extensions is a JSON object of custom field values, stored as text in the
// module's own column. It marshals as a JSON object, not as an escaped string,
// so responses and events carry "extensions": {"key": value}.
//
// It is string-backed so that it maps to a TEXT column with no driver
// interface and no struct tag (ADR 0006). The zero value is the empty object.
// Read it with Ext and build it with With and Without; never edit the JSON by
// hand.
type Extensions string

// NoExtensions is the empty object.
const NoExtensions Extensions = "{}"

// NewExtensions builds an Extensions value from a map of Go values.
func NewExtensions(values map[string]any) (Extensions, error) {
	if len(values) == 0 {
		return NoExtensions, nil
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("modulekit: extensions: %w", err)
	}
	return Extensions(raw), nil
}

// Map decodes the object into raw JSON values by key. An empty value decodes
// to an empty map. A malformed value is an error: it was not written through
// this type.
func (e Extensions) Map() (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	s := strings.TrimSpace(string(e))
	if s == "" || s == "null" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("modulekit: extensions are not a JSON object: %w", err)
	}
	if out == nil {
		out = map[string]json.RawMessage{}
	}
	return out, nil
}

// FromMap encodes raw values by key, with keys in sorted order so equal maps
// encode identically. Null values are dropped: a field set to null is absent.
func FromMap(values map[string]json.RawMessage) Extensions {
	keys := make([]string, 0, len(values))
	for k, v := range values {
		if len(v) == 0 || string(bytes.TrimSpace(v)) == "null" {
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return NoExtensions
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(k)
		b.Write(name)
		b.WriteByte(':')
		var compact bytes.Buffer
		if err := json.Compact(&compact, values[k]); err != nil {
			b.Write(values[k])
		} else {
			b.Write(compact.Bytes())
		}
	}
	b.WriteByte('}')
	return Extensions(b.String())
}

// Keys returns the keys present, sorted.
func (e Extensions) Keys() []string {
	m, err := e.Map()
	if err != nil {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// With returns a copy with key set to value. A nil value removes the key.
func (e Extensions) With(key string, value any) (Extensions, error) {
	m, err := e.Map()
	if err != nil {
		return "", err
	}
	if value == nil {
		delete(m, key)
		return FromMap(m), nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("modulekit: extensions: %s: %w", key, err)
	}
	m[key] = raw
	return FromMap(m), nil
}

// Without returns a copy with keys removed.
func (e Extensions) Without(keys ...string) Extensions {
	m, err := e.Map()
	if err != nil {
		return e
	}
	for _, k := range keys {
		delete(m, k)
	}
	return FromMap(m)
}

// Ext reads key as T. ok is false when the key is absent.
func Ext[T any](e Extensions, key string) (value T, ok bool, err error) {
	m, err := e.Map()
	if err != nil {
		return value, false, err
	}
	raw, present := m[key]
	if !present {
		return value, false, nil
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return value, true, fmt.Errorf("%w: extension %q: %v", ErrTypeMismatch, key, err)
	}
	return value, true, nil
}

// MarshalJSON emits the stored object as JSON, not as a quoted string.
func (e Extensions) MarshalJSON() ([]byte, error) {
	m, err := e.Map()
	if err != nil {
		return nil, err
	}
	return []byte(FromMap(m)), nil
}

// UnmarshalJSON accepts a JSON object or null.
func (e *Extensions) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("modulekit: extensions must be a JSON object: %w", err)
	}
	*e = FromMap(m)
	return nil
}

// Extensible is implemented by a model that carries custom fields. The model
// has exactly one field of type Extensions, and EntityType names a type the
// module declares in Descriptor.Extends.
type Extensible interface {
	EntityType() string
}

// ExtensibleType declares an entity type tenants may add fields to.
// Declaring one is a public commitment: removing it is a breaking change.
type ExtensibleType struct {
	Name        string
	Description string

	// MaxFields bounds how many fields a tenant may define on the type,
	// counting deleted fields whose values are not yet purged. Required.
	MaxFields int
}

// FieldDate is the custom-field type for an ISO 8601 calendar date,
// "YYYY-MM-DD". The other field types are the setting types.
const FieldDate SettingType = "date"

// FieldState is a custom field definition's lifecycle state (ADR 0010 §4).
type FieldState string

const (
	FieldLive    FieldState = "live"
	FieldDeleted FieldState = "deleted"
	FieldPurging FieldState = "purging"
)

// LocalizedText maps a BCP 47 language tag to text, e.g.
// {"ar": "الرقم القومي", "en": "National ID"}. Choosing a language is the
// presentation layer's concern.
type LocalizedText map[string]string

// CustomFieldDef is a tenant's definition of one custom field.
type CustomFieldDef struct {
	Key          string             `json:"key"`
	Type         SettingType        `json:"type"`
	Required     bool               `json:"required"`
	Constraints  SettingConstraints `json:"constraints"`
	Label        LocalizedText      `json:"label"`
	Description  LocalizedText      `json:"description,omitempty"`
	PersonalData bool               `json:"personal_data"`
	InEvents     bool               `json:"in_events"`
	State        FieldState         `json:"state"`
}

// extFieldPrefix marks a Condition field as a custom field rather than a
// column. It cannot collide with a column name: columns are bare identifiers.
const extFieldPrefix = "$ext."

// ExtField names a custom field in a Condition:
//
//	store.Find(ctx, &rows, modulekit.Where(modulekit.ExtField("national_id"), "2900…"))
//
// Supported on the kernel store for Extensible models. Equality, inequality
// and IN for scalar types; ordered comparisons for int and date only.
func ExtField(key string) string { return extFieldPrefix + key }

// ExtFieldKey reports whether field was built by ExtField, and its key.
func ExtFieldKey(field string) (string, bool) {
	return strings.CutPrefix(field, extFieldPrefix)
}

// ExtensionsErasure is the type of ErasePersonalFields.
type ExtensionsErasure struct{}

// ErasePersonalFields, as the value of a model's extensions column in an
// Update, removes every personal-data field, live and hidden, from the matched
// rows. It is how a module that anonymizes an entity clears its custom fields
// in its own erasure transaction (ADR 0010 §5).
var ErasePersonalFields = ExtensionsErasure{}

type hiddenFieldsKey struct{}

// IncludeHiddenFields makes kernel-store reads return the values of deleted
// fields too. For data export only: the export must contain everything the
// tenant holds about a person. It affects only the module's own rows in its
// own tenant.
func IncludeHiddenFields(ctx context.Context) context.Context {
	return context.WithValue(ctx, hiddenFieldsKey{}, true)
}

// HiddenFieldsIncluded reports whether ctx came from IncludeHiddenFields.
func HiddenFieldsIncluded(ctx context.Context) bool {
	v, _ := ctx.Value(hiddenFieldsKey{}).(bool)
	return v
}

// CustomFields is a module's handle on its own custom field definitions,
// bound to the module's identity. Storage: kernel modules rarely need it: the
// adapter validates, merges and filters on its own. A Storage: own module
// calls Validate and Merge before writing and Filter after reading.
type CustomFields interface {
	// Describe returns the tenant's definitions for entityType, every state.
	Describe(ctx context.Context, entityType string) ([]CustomFieldDef, error)
	// Validate checks next as a write replacing stored ("" on create).
	Validate(ctx context.Context, entityType string, stored, next Extensions) error
	// Merge validates next and returns it with stored's hidden values kept.
	Merge(ctx context.Context, entityType string, stored, next Extensions) (Extensions, error)
	// ErasePersonal returns stored without its personal-data fields.
	ErasePersonal(ctx context.Context, entityType string, stored Extensions) (Extensions, error)
	// Filter returns stored without hidden values, for a read.
	Filter(ctx context.Context, entityType string, stored Extensions) (Extensions, error)
}

// CustomFieldsSource is implemented by a Registrar that can give the module
// being installed its custom fields handle.
type CustomFieldsSource interface {
	ModuleCustomFields() (CustomFields, error)
}

// CustomFieldsFrom returns the custom fields handle of the module being
// installed. Call it from Install.
func CustomFieldsFrom(reg Registrar) (CustomFields, error) {
	source, ok := reg.(CustomFieldsSource)
	if !ok {
		return nil, errors.New("modulekit: this registrar cannot provide custom fields")
	}
	return source.ModuleCustomFields()
}

// CustomFieldPurger is required of a Storage: own module that declares an
// extensible type. The platform cannot purge rows it does not store, so it
// asks the module to remove key from every entity of entityType in the tenant
// in ctx, and frees the key only when this returns nil. It must be idempotent.
type CustomFieldPurger interface {
	PurgeCustomField(ctx context.Context, entityType, key string) error
}

var (
	// CustomFieldsValidator is the platform capability that validates custom
	// field values for a module's entity type, for a caller that holds no
	// handle (a WASM guest relaying writes through capabilities).
	CustomFieldsValidator = CapabilityRef{Name: "sannad.platform.customfields.validator", Version: "v1"}
)

// CustomFieldsValidateRequest asks CustomFieldsValidator whether Next is a
// valid write of Module's EntityType replacing Stored (empty on create).
type CustomFieldsValidateRequest struct {
	Module     string     `json:"module"`
	EntityType string     `json:"entity_type"`
	Stored     Extensions `json:"stored"`
	Next       Extensions `json:"next"`
}

// CustomFieldsValidateResponse lists every problem; empty means valid.
// Problems name keys and rules, never values.
type CustomFieldsValidateResponse struct {
	Problems []string `json:"problems"`
}

// ErrExtensionValue is returned when a write's custom field values do not
// satisfy the tenant's definitions. The message lists every problem by key
// and rule, never by value.
var ErrExtensionValue = errors.New("modulekit: custom field values do not satisfy their definitions")

// ErrUnknownExtension is returned for a filter on a key that is not a live
// field of the tenant.
var ErrUnknownExtension = errors.New("modulekit: unknown custom field")

// ErrInvalidExtensible is returned at registration for a malformed Extends
// declaration or an Extensible model that does not match one.
var ErrInvalidExtensible = errors.New("modulekit: invalid extensible type declaration")
