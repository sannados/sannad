package modulekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Settings are typed, per-tenant configuration a module declares and a tenant
// sets (ADR 0009). A module declares them in Descriptor.Settings, reads them
// through a handle from SettingsFrom, and never stores them itself.
//
// Settings are not secrets. Values are readable by anyone holding
// settings:read, recorded in full in the audit trail, and projected into UI
// metadata. A key whose name marks it as a credential is refused at
// registration. Keep passwords, API keys, and tokens out of settings.

// SettingType is the closed set of value types a setting may have.
type SettingType string

const (
	SettingBool       SettingType = "bool"        // Go bool
	SettingInt        SettingType = "int"         // Go int64
	SettingDecimal    SettingType = "decimal"     // Go string, canonical decimal; declare Scale
	SettingString     SettingType = "string"      // Go string
	SettingEnum       SettingType = "enum"        // Go string, one of Constraints.Values
	SettingDuration   SettingType = "duration"    // Go time.Duration, stored as "1h30m"
	SettingStringList SettingType = "string_list" // Go []string
)

// InvalidPolicy says what a read does when the stored value no longer
// satisfies the current definition, for instance after a constraint was
// tightened. Required on every definition: whether silently reverting is safe
// depends on the value, and only its author knows.
type InvalidPolicy string

const (
	// SettingUseDefault reads the default. The stored value is kept, flagged
	// for the tenant admin, and audited.
	SettingUseDefault InvalidPolicy = "use_default"

	// SettingFail returns ErrSettingInvalid, for values where reverting is
	// worse than stopping.
	SettingFail InvalidPolicy = "fail"
)

// SettingConstraints bound a setting's values. Bounds are strings so one shape
// serves int ("40"), decimal ("12.50"), and duration ("30m"); the typed
// helpers Min and Max format them.
type SettingConstraints struct {
	Min string
	Max string

	// Scale is the maximum number of fractional digits of a decimal.
	// Required for decimals; nil elsewhere.
	Scale *int

	MinLength int
	MaxLength int
	Pattern   string // RE2, applied to strings

	Values []string // enum, required

	MaxItems int // string_list
}

// SettingDef declares one setting. Plain data, portable across tiers.
type SettingDef struct {
	Key         string
	Type        SettingType
	Default     any
	OnInvalid   InvalidPolicy
	Constraints SettingConstraints
	Description string

	// RenamedFrom names the key this one replaces. While this key has no
	// stored value, a read falls back to the old key's; writing this key
	// removes the old row.
	RenamedFrom string
}

// SettingOption adjusts a definition built by one of the typed constructors.
type SettingOption func(*SettingDef)

// Min sets the lower bound of an int, decimal, or duration setting.
func Min(v any) SettingOption { return func(d *SettingDef) { d.Constraints.Min = formatBound(v) } }

// Max sets the upper bound of an int, decimal, or duration setting.
func Max(v any) SettingOption { return func(d *SettingDef) { d.Constraints.Max = formatBound(v) } }

// Length bounds a string setting's length. max 0 means unbounded.
func Length(min, max int) SettingOption {
	return func(d *SettingDef) { d.Constraints.MinLength, d.Constraints.MaxLength = min, max }
}

// Pattern requires a string setting to match an RE2 expression.
func Pattern(re string) SettingOption { return func(d *SettingDef) { d.Constraints.Pattern = re } }

// MaxItems bounds a string_list setting.
func MaxItems(n int) SettingOption { return func(d *SettingDef) { d.Constraints.MaxItems = n } }

// OnInvalid declares what a read does with a stored value that no longer
// satisfies the definition. Required.
func OnInvalid(p InvalidPolicy) SettingOption { return func(d *SettingDef) { d.OnInvalid = p } }

// Describe sets the description shown to the tenant admin.
func Describe(s string) SettingOption { return func(d *SettingDef) { d.Description = s } }

// RenamedFrom declares the key this setting replaces.
func RenamedFrom(old string) SettingOption { return func(d *SettingDef) { d.RenamedFrom = old } }

func formatBound(v any) string {
	switch b := v.(type) {
	case int:
		return strconv.Itoa(b)
	case int64:
		return strconv.FormatInt(b, 10)
	case time.Duration:
		return b.String()
	case string:
		return b
	default:
		return fmt.Sprint(b)
	}
}

// TypedSetting pins a setting's Go type at the declaration, so a read is
// checked at compile time: MaxCredits.Get(ctx, settings) returns int64.
type TypedSetting[T any] struct{ def SettingDef }

// Def returns the declaration for Descriptor.Settings.
func (s TypedSetting[T]) Def() SettingDef { return s.def }

// Key returns the setting's key.
func (s TypedSetting[T]) Key() string { return s.def.Key }

// Get reads the setting for the tenant in ctx.
func (s TypedSetting[T]) Get(ctx context.Context, settings Settings) (T, error) {
	value, err := settings.Get(ctx, s.def.Key)
	if err != nil {
		var zero T
		return zero, err
	}
	return coerce[T](value)
}

func newSetting[T any](key string, typ SettingType, def T, opts []SettingOption) TypedSetting[T] {
	d := SettingDef{Key: key, Type: typ, Default: def}
	for _, opt := range opts {
		opt(&d)
	}
	return TypedSetting[T]{def: d}
}

// BoolSetting declares a boolean setting.
func BoolSetting(key string, def bool, opts ...SettingOption) TypedSetting[bool] {
	return newSetting(key, SettingBool, def, opts)
}

// IntSetting declares an integer setting.
func IntSetting(key string, def int64, opts ...SettingOption) TypedSetting[int64] {
	return newSetting(key, SettingInt, def, opts)
}

// DecimalSetting declares a decimal setting with at most scale fractional
// digits. The value is a canonical decimal string; parse it with the decimal
// type your module already uses, never float64.
func DecimalSetting(key, def string, scale int, opts ...SettingOption) TypedSetting[string] {
	s := newSetting(key, SettingDecimal, def, opts)
	s.def.Constraints.Scale = &scale
	return s
}

// StringSetting declares a string setting.
func StringSetting(key, def string, opts ...SettingOption) TypedSetting[string] {
	return newSetting(key, SettingString, def, opts)
}

// EnumSetting declares a setting restricted to values.
func EnumSetting(key, def string, values []string, opts ...SettingOption) TypedSetting[string] {
	s := newSetting(key, SettingEnum, def, opts)
	s.def.Constraints.Values = append([]string(nil), values...)
	return s
}

// DurationSetting declares a duration setting.
func DurationSetting(key string, def time.Duration, opts ...SettingOption) TypedSetting[time.Duration] {
	return newSetting(key, SettingDuration, def, opts)
}

// StringListSetting declares a list-of-strings setting.
func StringListSetting(key string, def []string, opts ...SettingOption) TypedSetting[[]string] {
	// Never nil: a nil slice encodes as JSON null, which the schema refuses, so
	// a nil or empty default would make the declaration invalid. Both mean "no
	// items".
	list := make([]string, len(def))
	copy(list, def)
	return newSetting(key, SettingStringList, list, opts)
}

// Settings reads the settings of the module it was issued to, for the tenant
// in ctx. Get returns the value typed per the definition: bool, int64,
// string, time.Duration, or []string.
type Settings interface {
	Get(ctx context.Context, key string) (any, error)
}

// SettingsSource is implemented by a Registrar that can give the module being
// installed a settings handle bound to its identity.
type SettingsSource interface {
	ModuleSettings() (Settings, error)
}

// SettingsFrom returns the settings handle of the module being installed.
// Call it from Install. The handle reads only this module's settings; there is
// no API that takes another module's ID.
func SettingsFrom(reg Registrar) (Settings, error) {
	source, ok := reg.(SettingsSource)
	if !ok {
		return nil, errors.New("modulekit: this registrar cannot provide module settings")
	}
	return source.ModuleSettings()
}

// SettingsMigrator is implemented by a module that maps stored values when it
// registers a higher SettingsVersion. The kernel calls it once per tenant per
// version step, fromVersion → fromVersion+1, with that tenant's stored values
// at fromVersion; it returns the values for the next version. Values it omits
// are deleted. Go only: a WASM module's values are re-validated, not mapped.
type SettingsMigrator interface {
	MigrateSettings(ctx context.Context, fromVersion int, values map[string]json.RawMessage) (map[string]json.RawMessage, error)
}

// PlatformModuleID is the reserved owner of platform hook points and platform
// capabilities (ADR 0003 amendment). No module may use it or any ID, hook
// point, or capability under it, and module policy cannot disable it.
const PlatformModuleID = "sannad.platform"

// IsPlatformName reports whether name is the platform's ID or under it.
func IsPlatformName(name string) bool {
	return name == PlatformModuleID || strings.HasPrefix(name, PlatformModuleID+".")
}

var (
	// SettingsChangedHook is the observer point fired after a settings write
	// commits. Its payload names the keys that changed, never their values.
	SettingsChangedHook = HookRef{Name: "sannad.platform.settings.changed", Version: "v1"}

	// SettingsBeforeChangeHook is the validator point fired before a settings
	// write commits. It carries proposed values, so only the platform may
	// subscribe.
	SettingsBeforeChangeHook = HookRef{Name: "sannad.platform.settings.before_change", Version: "v1"}

	// SettingsReader is the platform capability a module that cannot hold a
	// handle — a WASM guest — reads its own settings through. It returns the
	// settings of the calling module and refuses a caller with none.
	SettingsReader = CapabilityRef{Name: "sannad.platform.settings.reader", Version: "v1"}
)

// SettingsChanged is the payload of SettingsChangedHook and of the
// platform.settings.changed event.
type SettingsChanged struct {
	Module   string   `json:"module"`
	Keys     []string `json:"keys"`
	Revision int64    `json:"revision"`
}

// SettingsChange is the payload of SettingsBeforeChangeHook.
type SettingsChange struct {
	Module   string                     `json:"module"`
	Keys     []string                   `json:"keys"`
	Proposed map[string]json.RawMessage `json:"proposed"`
}

// SettingsReadRequest asks SettingsReader for some or, when Keys is empty,
// all of the caller's settings.
type SettingsReadRequest struct {
	Keys []string `json:"keys"`
}

// SettingsReadResponse carries the caller's settings as JSON values.
type SettingsReadResponse struct {
	Values map[string]json.RawMessage `json:"values"`
}
