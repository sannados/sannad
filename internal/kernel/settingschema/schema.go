// Package settingschema validates settings declarations and values (ADR
// 0009). It is pure: no storage, no tenant. The registry uses it to refuse a
// malformed declaration at registration; the settings service uses it to
// validate writes, re-validate stored values, check schema evolution, and
// project definitions to JSON Schema.
package settingschema

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sannados/sannad/pkg/modulekit"
)

var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

var decimalPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)

// credentialMarkers are key fragments that mark a value as a credential.
// Settings are admin-readable and audited with before/after values, so a
// credential stored in one would be disclosed (ADR 0009 §2). A guard against
// the obvious mistake, not detection.
var credentialMarkers = []string{"password", "passwd", "secret", "api_key", "apikey", "private_key", "credential", "access_token"}

func invalid(moduleID, key, format string, args ...any) error {
	return fmt.Errorf("%w: module %s setting %q: %s", modulekit.ErrInvalidSetting, moduleID, key, fmt.Sprintf(format, args...))
}

// ValidateDeclaration refuses a malformed settings declaration.
func ValidateDeclaration(moduleID string, defs []modulekit.SettingDef, version int) error {
	if len(defs) == 0 {
		if version != 0 {
			return fmt.Errorf("%w: module %s declares SettingsVersion %d but no settings", modulekit.ErrInvalidSetting, moduleID, version)
		}
		return nil
	}
	if version <= 0 {
		return fmt.Errorf("%w: module %s declares settings and must declare a positive SettingsVersion", modulekit.ErrInvalidSetting, moduleID)
	}
	seen := make(map[string]bool, len(defs))
	for _, def := range defs {
		if !keyPattern.MatchString(def.Key) {
			return invalid(moduleID, def.Key, "key must be lower snake_case, 1-64 characters")
		}
		if seen[def.Key] {
			return invalid(moduleID, def.Key, "declared twice")
		}
		seen[def.Key] = true
		for _, marker := range credentialMarkers {
			if strings.Contains(def.Key, marker) {
				return invalid(moduleID, def.Key, "looks like a credential (%q); settings are admin-readable and audited, so secrets are forbidden in them", marker)
			}
		}
		if def.OnInvalid != modulekit.SettingUseDefault && def.OnInvalid != modulekit.SettingFail {
			return invalid(moduleID, def.Key, "must declare OnInvalid as %q or %q", modulekit.SettingUseDefault, modulekit.SettingFail)
		}
		if def.RenamedFrom != "" && (def.RenamedFrom == def.Key || !keyPattern.MatchString(def.RenamedFrom)) {
			return invalid(moduleID, def.Key, "RenamedFrom %q is not a valid previous key", def.RenamedFrom)
		}
		if err := validateConstraints(def); err != nil {
			return invalid(moduleID, def.Key, "%v", err)
		}
		if def.Default == nil {
			return invalid(moduleID, def.Key, "must declare a default")
		}
		raw, err := Encode(def, def.Default)
		if err != nil {
			return invalid(moduleID, def.Key, "default: %v", err)
		}
		if _, err := Decode(def, raw); err != nil {
			return invalid(moduleID, def.Key, "default: %v", err)
		}
	}
	return nil
}

func validateConstraints(def modulekit.SettingDef) error {
	c := def.Constraints
	switch def.Type {
	case modulekit.SettingBool:
	case modulekit.SettingInt:
		for _, b := range []string{c.Min, c.Max} {
			if b != "" {
				if _, err := strconv.ParseInt(b, 10, 64); err != nil {
					return fmt.Errorf("bound %q is not an integer", b)
				}
			}
		}
	case modulekit.SettingDecimal:
		if c.Scale == nil || *c.Scale < 0 || *c.Scale > 18 {
			return fmt.Errorf("decimal must declare a Scale between 0 and 18")
		}
		for _, b := range []string{c.Min, c.Max} {
			if b != "" && !decimalPattern.MatchString(b) {
				return fmt.Errorf("bound %q is not a decimal", b)
			}
		}
	case modulekit.SettingDuration:
		for _, b := range []string{c.Min, c.Max} {
			if b != "" {
				if _, err := time.ParseDuration(b); err != nil {
					return fmt.Errorf("bound %q is not a duration", b)
				}
			}
		}
	case modulekit.SettingString:
		if c.Pattern != "" {
			if _, err := regexp.Compile(c.Pattern); err != nil {
				return fmt.Errorf("pattern: %v", err)
			}
		}
		if c.MinLength < 0 || c.MaxLength < 0 || (c.MaxLength > 0 && c.MinLength > c.MaxLength) {
			return fmt.Errorf("length bounds are inconsistent")
		}
	case modulekit.SettingEnum:
		if len(c.Values) == 0 {
			return fmt.Errorf("enum must declare Values")
		}
		seen := map[string]bool{}
		for _, v := range c.Values {
			if v == "" || seen[v] {
				return fmt.Errorf("enum values must be non-empty and distinct")
			}
			seen[v] = true
		}
	case modulekit.SettingStringList:
		if c.MaxItems < 0 {
			return fmt.Errorf("MaxItems must not be negative")
		}
	default:
		return fmt.Errorf("unknown type %q", def.Type)
	}
	return nil
}

// Encode turns a Go value into the stored JSON for def. It accepts the Go
// type the definition reads as, plus the forms a JSON manifest produces
// (float64 for an int, a string for a duration).
func Encode(def modulekit.SettingDef, value any) (json.RawMessage, error) {
	switch def.Type {
	case modulekit.SettingInt:
		switch v := value.(type) {
		case int:
			value = int64(v)
		case int32:
			value = int64(v)
		case float64:
			if v != float64(int64(v)) {
				return nil, fmt.Errorf("%v is not an integer", v)
			}
			value = int64(v)
		}
	case modulekit.SettingDuration:
		if d, ok := value.(time.Duration); ok {
			value = d.String()
		}
	case modulekit.SettingStringList:
		if items, ok := value.([]any); ok {
			out := make([]string, len(items))
			for i, item := range items {
				s, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("list item %d is not a string", i)
				}
				out[i] = s
			}
			value = out
		}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// Decode validates stored or written JSON against def and returns the typed
// Go value a module reads: bool, int64, string, time.Duration, or []string.
func Decode(def modulekit.SettingDef, raw json.RawMessage) (any, error) {
	c := def.Constraints
	switch def.Type {
	case modulekit.SettingBool:
		var v bool
		if err := strictUnmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("want a boolean")
		}
		return v, nil

	case modulekit.SettingInt:
		// encoding/json decodes the string "5" into a json.Number, so a quoted
		// number would otherwise pass as an integer. A setting's type is a
		// contract; the JSON must be a number.
		if trimmed := strings.TrimSpace(string(raw)); strings.HasPrefix(trimmed, `"`) {
			return nil, fmt.Errorf("want an integer, got a string")
		}
		var n json.Number
		if err := strictUnmarshal(raw, &n); err != nil {
			return nil, fmt.Errorf("want an integer")
		}
		v, err := strconv.ParseInt(n.String(), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("want an integer, got %s", n)
		}
		if c.Min != "" {
			if lo, _ := strconv.ParseInt(c.Min, 10, 64); v < lo {
				return nil, fmt.Errorf("%d is below the minimum %d", v, lo)
			}
		}
		if c.Max != "" {
			if hi, _ := strconv.ParseInt(c.Max, 10, 64); v > hi {
				return nil, fmt.Errorf("%d is above the maximum %d", v, hi)
			}
		}
		return v, nil

	case modulekit.SettingDecimal:
		var s string
		if err := strictUnmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("want a decimal string such as \"12.50\"")
		}
		if !decimalPattern.MatchString(s) {
			return nil, fmt.Errorf("%q is not a canonical decimal", s)
		}
		if c.Scale != nil {
			if dot := strings.IndexByte(s, '.'); dot >= 0 && len(s)-dot-1 > *c.Scale {
				return nil, fmt.Errorf("%q has more than %d fractional digits", s, *c.Scale)
			}
		}
		v, _ := new(big.Rat).SetString(s)
		if c.Min != "" {
			if lo, _ := new(big.Rat).SetString(c.Min); v.Cmp(lo) < 0 {
				return nil, fmt.Errorf("%s is below the minimum %s", s, c.Min)
			}
		}
		if c.Max != "" {
			if hi, _ := new(big.Rat).SetString(c.Max); v.Cmp(hi) > 0 {
				return nil, fmt.Errorf("%s is above the maximum %s", s, c.Max)
			}
		}
		return s, nil

	case modulekit.SettingString:
		var s string
		if err := strictUnmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("want a string")
		}
		if n := len([]rune(s)); n < c.MinLength || (c.MaxLength > 0 && n > c.MaxLength) {
			return nil, fmt.Errorf("length %d is outside %d..%d", n, c.MinLength, c.MaxLength)
		}
		if c.Pattern != "" && !regexp.MustCompile(c.Pattern).MatchString(s) {
			return nil, fmt.Errorf("%q does not match %s", s, c.Pattern)
		}
		return s, nil

	case modulekit.SettingEnum:
		var s string
		if err := strictUnmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("want one of %v", c.Values)
		}
		for _, v := range c.Values {
			if v == s {
				return s, nil
			}
		}
		return nil, fmt.Errorf("%q is not one of %v", s, c.Values)

	case modulekit.SettingDuration:
		var s string
		if err := strictUnmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("want a duration string such as \"90m\"")
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not a duration", s)
		}
		if c.Min != "" {
			if lo, _ := time.ParseDuration(c.Min); d < lo {
				return nil, fmt.Errorf("%s is below the minimum %s", d, lo)
			}
		}
		if c.Max != "" {
			if hi, _ := time.ParseDuration(c.Max); d > hi {
				return nil, fmt.Errorf("%s is above the maximum %s", d, hi)
			}
		}
		return d, nil

	case modulekit.SettingStringList:
		var items []string
		if err := strictUnmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("want a list of strings")
		}
		if items == nil {
			items = []string{}
		}
		if c.MaxItems > 0 && len(items) > c.MaxItems {
			return nil, fmt.Errorf("%d items is more than %d", len(items), c.MaxItems)
		}
		return items, nil
	}
	return nil, fmt.Errorf("unknown type %q", def.Type)
}

func strictUnmarshal(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return fmt.Errorf("null")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	return dec.Decode(v)
}

// CheckEvolution compares newly declared definitions against those last
// registered for the module. prev is nil for a first registration.
func CheckEvolution(moduleID string, prevVersion int, prev []modulekit.SettingDef, version int, defs []modulekit.SettingDef) error {
	if prev == nil {
		return nil
	}
	if version < prevVersion {
		return fmt.Errorf("%w: module %s SettingsVersion %d is lower than the registered %d", modulekit.ErrInvalidSetting, moduleID, version, prevVersion)
	}
	if version == prevVersion {
		if !sameDefinitions(prev, defs) {
			return fmt.Errorf("%w: module %s changed its settings without raising SettingsVersion from %d", modulekit.ErrInvalidSetting, moduleID, version)
		}
		return nil
	}
	old := make(map[string]modulekit.SettingType, len(prev))
	for _, d := range prev {
		old[d.Key] = d.Type
	}
	for _, d := range defs {
		if t, ok := old[d.Key]; ok && t != d.Type {
			return fmt.Errorf("%w: module %s setting %q changed type from %s to %s; a key's type is permanent, declare a new key with RenamedFrom",
				modulekit.ErrInvalidSetting, moduleID, d.Key, t, d.Type)
		}
		if d.RenamedFrom != "" {
			if t, ok := old[d.RenamedFrom]; ok && t != d.Type {
				return fmt.Errorf("%w: module %s setting %q is RenamedFrom %q of a different type", modulekit.ErrInvalidSetting, moduleID, d.Key, d.RenamedFrom)
			}
		}
	}
	return nil
}

func sameDefinitions(a, b []modulekit.SettingDef) bool {
	ja, err1 := MarshalDefinitions(a)
	jb, err2 := MarshalDefinitions(b)
	return err1 == nil && err2 == nil && string(ja) == string(jb)
}

// storedDef is the persisted form of a definition, with the default already
// encoded so a comparison is not sensitive to Go numeric types.
type storedDef struct {
	Key         string                       `json:"key"`
	Type        modulekit.SettingType        `json:"type"`
	Default     json.RawMessage              `json:"default"`
	OnInvalid   modulekit.InvalidPolicy      `json:"on_invalid"`
	Constraints modulekit.SettingConstraints `json:"constraints"`
	Description string                       `json:"description"`
	RenamedFrom string                       `json:"renamed_from,omitempty"`
}

// MarshalDefinitions encodes definitions for module_setting_schemas.
func MarshalDefinitions(defs []modulekit.SettingDef) ([]byte, error) {
	out := make([]storedDef, len(defs))
	for i, d := range defs {
		raw, err := Encode(d, d.Default)
		if err != nil {
			return nil, err
		}
		out[i] = storedDef{d.Key, d.Type, raw, d.OnInvalid, d.Constraints, d.Description, d.RenamedFrom}
	}
	return json.Marshal(out)
}

// UnmarshalDefinitions decodes what MarshalDefinitions stored.
func UnmarshalDefinitions(data []byte) ([]modulekit.SettingDef, error) {
	var stored []storedDef
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, err
	}
	out := make([]modulekit.SettingDef, len(stored))
	for i, s := range stored {
		var def any
		_ = json.Unmarshal(s.Default, &def)
		out[i] = modulekit.SettingDef{Key: s.Key, Type: s.Type, Default: def, OnInvalid: s.OnInvalid,
			Constraints: s.Constraints, Description: s.Description, RenamedFrom: s.RenamedFrom}
	}
	return out, nil
}

// JSONSchema projects definitions to a JSON Schema (draft 2020-12) object
// schema, the published form gap 7's UI contract and generators consume.
func JSONSchema(moduleID string, version int, defs []modulekit.SettingDef) map[string]any {
	props := make(map[string]any, len(defs))
	for _, d := range defs {
		c := d.Constraints
		p := map[string]any{"description": d.Description, "x-sannad-type": string(d.Type), "x-sannad-on-invalid": string(d.OnInvalid)}
		if raw, err := Encode(d, d.Default); err == nil {
			p["default"] = json.RawMessage(raw)
		}
		switch d.Type {
		case modulekit.SettingBool:
			p["type"] = "boolean"
		case modulekit.SettingInt:
			p["type"] = "integer"
			if c.Min != "" {
				p["minimum"], _ = strconv.ParseInt(c.Min, 10, 64)
			}
			if c.Max != "" {
				p["maximum"], _ = strconv.ParseInt(c.Max, 10, 64)
			}
		case modulekit.SettingDecimal:
			p["type"] = "string"
			p["pattern"] = fmt.Sprintf(`^-?(0|[1-9][0-9]*)(\.[0-9]{1,%d})?$`, *c.Scale)
			if c.Min != "" {
				p["x-sannad-minimum"] = c.Min
			}
			if c.Max != "" {
				p["x-sannad-maximum"] = c.Max
			}
		case modulekit.SettingString:
			p["type"] = "string"
			if c.MinLength > 0 {
				p["minLength"] = c.MinLength
			}
			if c.MaxLength > 0 {
				p["maxLength"] = c.MaxLength
			}
			if c.Pattern != "" {
				p["pattern"] = c.Pattern
			}
		case modulekit.SettingEnum:
			p["type"] = "string"
			p["enum"] = c.Values
		case modulekit.SettingDuration:
			p["type"] = "string"
			if c.Min != "" {
				p["x-sannad-minimum"] = c.Min
			}
			if c.Max != "" {
				p["x-sannad-maximum"] = c.Max
			}
		case modulekit.SettingStringList:
			p["type"] = "array"
			p["items"] = map[string]any{"type": "string"}
			if c.MaxItems > 0 {
				p["maxItems"] = c.MaxItems
			}
		}
		props[d.Key] = p
	}
	return map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"title":                moduleID,
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
		"x-sannad-version":     version,
	}
}

// Custom fields (ADR 0010) reuse the setting types and constraints, plus
// modulekit.FieldDate.

// CheckKey refuses a key that is not lower snake_case of 1-64 characters, or
// that looks like a credential. what names the kind of key in the message.
func CheckKey(what, key string) error {
	if !keyPattern.MatchString(key) {
		return fmt.Errorf("%s %q must be lower snake_case, 1-64 characters", what, key)
	}
	for _, marker := range credentialMarkers {
		if strings.Contains(key, marker) {
			return fmt.Errorf("%s %q looks like a credential (%q); secrets are forbidden in it", what, key, marker)
		}
	}
	return nil
}

// ValidateFieldConstraints checks a custom field's type and constraints.
func ValidateFieldConstraints(def modulekit.SettingDef) error {
	if def.Type == modulekit.FieldDate {
		c := def.Constraints
		for _, b := range []string{c.Min, c.Max} {
			if b != "" {
				if _, err := time.Parse(time.DateOnly, b); err != nil {
					return fmt.Errorf("bound %q is not a date (YYYY-MM-DD)", b)
				}
			}
		}
		return nil
	}
	return validateConstraints(def)
}

// DecodeField validates a custom field value. It is Decode plus FieldDate,
// which reads as its canonical "YYYY-MM-DD" string.
func DecodeField(def modulekit.SettingDef, raw json.RawMessage) (any, error) {
	if def.Type != modulekit.FieldDate {
		return Decode(def, raw)
	}
	var s string
	if err := strictUnmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("want a date string such as \"2026-01-31\"")
	}
	d, err := time.Parse(time.DateOnly, s)
	if err != nil || d.Format(time.DateOnly) != s {
		return nil, fmt.Errorf("not a date (YYYY-MM-DD)")
	}
	c := def.Constraints
	if c.Min != "" && s < c.Min {
		return nil, fmt.Errorf("before the minimum %s", c.Min)
	}
	if c.Max != "" && s > c.Max {
		return nil, fmt.Errorf("after the maximum %s", c.Max)
	}
	return s, nil
}
