package settingschema

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sannados/sannad/pkg/modulekit"
)

func ok(def modulekit.SettingDef) modulekit.SettingDef {
	if def.OnInvalid == "" {
		def.OnInvalid = modulekit.SettingUseDefault
	}
	return def
}

func TestValidDeclarationsPass(t *testing.T) {
	defs := []modulekit.SettingDef{
		modulekit.BoolSetting("flag", true, modulekit.OnInvalid(modulekit.SettingFail)).Def(),
		modulekit.IntSetting("limit", 18, modulekit.Min(1), modulekit.Max(40), modulekit.OnInvalid(modulekit.SettingUseDefault)).Def(),
		modulekit.DecimalSetting("rate", "12.50", 2, modulekit.Min("0"), modulekit.Max("100"), modulekit.OnInvalid(modulekit.SettingFail)).Def(),
		modulekit.StringSetting("prefix", "ID-", modulekit.Length(1, 8), modulekit.Pattern(`^[A-Z]+-$`), modulekit.OnInvalid(modulekit.SettingFail)).Def(),
		modulekit.EnumSetting("mode", "a", []string{"a", "b"}, modulekit.OnInvalid(modulekit.SettingUseDefault)).Def(),
		modulekit.DurationSetting("window", 90*time.Minute, modulekit.Max(2*time.Hour), modulekit.OnInvalid(modulekit.SettingUseDefault)).Def(),
		modulekit.StringListSetting("tags", []string{"x"}, modulekit.MaxItems(3), modulekit.OnInvalid(modulekit.SettingUseDefault)).Def(),
	}
	if err := ValidateDeclaration("com.test.m", defs, 1); err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		if err := modulekit.AssertPortable(d); err != nil {
			t.Fatalf("%s not portable: %v", d.Key, err)
		}
	}
}

// TestDeclarationRefusals: every "declared, not defaulted" rule. The
// OnInvalid case is the negative control for that requirement: drop the
// check in ValidateDeclaration and it passes registration.
func TestDeclarationRefusals(t *testing.T) {
	cases := map[string]struct {
		defs    []modulekit.SettingDef
		version int
		want    string
	}{
		"no OnInvalid":           {[]modulekit.SettingDef{modulekit.IntSetting("limit", 1).Def()}, 1, "OnInvalid"},
		"no default":             {[]modulekit.SettingDef{ok(modulekit.SettingDef{Key: "k", Type: modulekit.SettingString})}, 1, "default"},
		"wrong-typed default":    {[]modulekit.SettingDef{ok(modulekit.SettingDef{Key: "k", Type: modulekit.SettingInt, Default: "x"})}, 1, "default"},
		"default violates bound": {[]modulekit.SettingDef{ok(modulekit.IntSetting("k", 50, modulekit.Max(40)).Def())}, 1, "maximum"},
		"duplicate key":          {[]modulekit.SettingDef{ok(modulekit.BoolSetting("k", true).Def()), ok(modulekit.BoolSetting("k", false).Def())}, 1, "twice"},
		"bad key":                {[]modulekit.SettingDef{ok(modulekit.BoolSetting("Bad-Key", true).Def())}, 1, "snake_case"},
		"enum without values":    {[]modulekit.SettingDef{ok(modulekit.SettingDef{Key: "k", Type: modulekit.SettingEnum, Default: "a"})}, 1, "Values"},
		"decimal without scale":  {[]modulekit.SettingDef{ok(modulekit.SettingDef{Key: "k", Type: modulekit.SettingDecimal, Default: "1"})}, 1, "Scale"},
		"unknown type":           {[]modulekit.SettingDef{ok(modulekit.SettingDef{Key: "k", Type: "money", Default: "1"})}, 1, "unknown type"},
		"no version":             {[]modulekit.SettingDef{ok(modulekit.BoolSetting("k", true).Def())}, 0, "SettingsVersion"},
		"version without defs":   {nil, 2, "no settings"},
		"credential key":         {[]modulekit.SettingDef{ok(modulekit.StringSetting("smtp_password", "x").Def())}, 1, "credential"},
		"api key":                {[]modulekit.SettingDef{ok(modulekit.StringSetting("gateway_api_key", "x").Def())}, 1, "credential"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateDeclaration("com.test.m", tc.defs, tc.version)
			if !errors.Is(err, modulekit.ErrInvalidSetting) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want ErrInvalidSetting mentioning %q, got %v", tc.want, err)
			}
		})
	}
}

func TestDecodeEnforcesConstraints(t *testing.T) {
	rate := ok(modulekit.DecimalSetting("rate", "1.00", 2, modulekit.Min("0"), modulekit.Max("10.5")).Def())
	for raw, valid := range map[string]bool{`"10.50"`: true, `"10.51"`: false, `"1.234"`: false, `"-0.01"`: false, `1.5`: false, `"01.5"`: false} {
		_, err := Decode(rate, json.RawMessage(raw))
		if (err == nil) != valid {
			t.Errorf("decimal %s: valid=%v err=%v", raw, valid, err)
		}
	}
	limit := ok(modulekit.IntSetting("limit", 5, modulekit.Min(1), modulekit.Max(9)).Def())
	for raw, valid := range map[string]bool{`9`: true, `10`: false, `0`: false, `1.5`: false, `"5"`: false, `null`: false} {
		_, err := Decode(limit, json.RawMessage(raw))
		if (err == nil) != valid {
			t.Errorf("int %s: valid=%v err=%v", raw, valid, err)
		}
	}
	window := ok(modulekit.DurationSetting("window", time.Minute, modulekit.Max(time.Hour)).Def())
	if v, err := Decode(window, json.RawMessage(`"45m"`)); err != nil || v.(time.Duration) != 45*time.Minute {
		t.Errorf("duration: %v %v", v, err)
	}
	if _, err := Decode(window, json.RawMessage(`"2h"`)); err == nil {
		t.Error("duration above max accepted")
	}
}

func TestEvolutionRules(t *testing.T) {
	v1 := []modulekit.SettingDef{ok(modulekit.IntSetting("limit", 5).Def()), ok(modulekit.EnumSetting("mode", "a", []string{"a", "b"}).Def())}
	changed := []modulekit.SettingDef{ok(modulekit.IntSetting("limit", 6).Def()), v1[1]}
	retyped := []modulekit.SettingDef{ok(modulekit.StringSetting("limit", "5").Def()), v1[1]}

	if err := CheckEvolution("m", 1, v1, 1, v1); err != nil {
		t.Fatalf("unchanged: %v", err)
	}
	if err := CheckEvolution("m", 1, v1, 1, changed); !errors.Is(err, modulekit.ErrInvalidSetting) {
		t.Fatalf("changed without version bump: %v", err)
	}
	if err := CheckEvolution("m", 1, v1, 2, changed); err != nil {
		t.Fatalf("changed with version bump: %v", err)
	}
	if err := CheckEvolution("m", 2, v1, 1, v1); !errors.Is(err, modulekit.ErrInvalidSetting) {
		t.Fatalf("version decreased: %v", err)
	}
	if err := CheckEvolution("m", 1, v1, 2, retyped); !errors.Is(err, modulekit.ErrInvalidSetting) || !strings.Contains(err.Error(), "permanent") {
		t.Fatalf("type change: %v", err)
	}
	// Round-trips through the stored form compare equal: JSON-decoded
	// defaults (float64) must not look like a change.
	stored, _ := MarshalDefinitions(v1)
	back, err := UnmarshalDefinitions(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckEvolution("m", 1, back, 1, v1); err != nil {
		t.Fatalf("stored round-trip reads as a change: %v", err)
	}
}

func TestJSONSchemaProjection(t *testing.T) {
	defs := []modulekit.SettingDef{ok(modulekit.IntSetting("limit", 5, modulekit.Min(1)).Def()),
		ok(modulekit.EnumSetting("mode", "a", []string{"a", "b"}).Def())}
	schema := JSONSchema("com.test.m", 3, defs)
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"$schema":"https://json-schema.org/draft/2020-12/schema"`, `"type":"integer"`, `"minimum":1`, `"enum":["a","b"]`, `"default":5`, `"x-sannad-version":3`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("schema missing %s: %s", want, raw)
		}
	}
}
