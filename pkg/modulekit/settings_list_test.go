package modulekit_test

import (
	"encoding/json"
	"testing"

	"github.com/sannados/sannad/pkg/modulekit"
)

// A nil or empty list default encodes as [], never null: the settings schema
// refuses null, so a nil default would make a valid-looking declaration fail
// at registration.
func TestStringListDefaultIsNeverNull(t *testing.T) {
	for name, def := range map[string][]string{"nil": nil, "empty": {}} {
		raw, err := json.Marshal(modulekit.StringListSetting("kinds", def).Def().Default)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != "[]" {
			t.Errorf("%s default encodes as %s, want []", name, raw)
		}
	}
}

// The default is a copy: changing the caller's slice later does not change it.
func TestStringListDefaultIsCopied(t *testing.T) {
	def := []string{"a"}
	s := modulekit.StringListSetting("kinds", def)
	def[0] = "b"
	if got := s.Def().Default.([]string)[0]; got != "a" {
		t.Errorf("default = %q, want a", got)
	}
}
