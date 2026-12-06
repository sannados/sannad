package registry_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sannados/sannad/internal/kernel/registry"
	"github.com/sannados/sannad/pkg/modulekit"
)

var (
	docsRef   = modulekit.CapabilityRef{Name: "fixture.docs.reader", Version: "v1"}
	docsOther = modulekit.CapabilityRef{Name: "fixture.docs.other", Version: "v1"}
)

// TestExposedCapabilitiesMustBeDocumented (ADR 0013 §1): an exposed
// capability declares its effect and a summary, or registration refuses the
// module. Negative control: remove the ValidateDocs call in RegisterModule and
// every refusal case below registers.
func TestExposedCapabilitiesMustBeDocumented(t *testing.T) {
	base := func(docs ...modulekit.CapabilityDoc) modulekit.Descriptor {
		return modulekit.Descriptor{ID: "com.example.docs", Storage: modulekit.StorageNone,
			Provides: []modulekit.CapabilityRef{docsRef}, Exposed: []modulekit.CapabilityRef{docsRef}, Docs: docs}
	}
	refused := map[string]struct {
		desc modulekit.Descriptor
		want string
	}{
		"no doc":         {base(), "declares no CapabilityDoc"},
		"no effect":      {base(modulekit.CapabilityDoc{Ref: docsRef, Summary: "x"}), "effect"},
		"unknown effect": {base(modulekit.CapabilityDoc{Ref: docsRef, Effect: "maybe", Summary: "x"}), "effect"},
		"empty summary":  {base(modulekit.CapabilityDoc{Ref: docsRef, Effect: modulekit.EffectRead, Summary: "  "}), "summary"},
		"doc not provided": {base(modulekit.CapabilityDoc{Ref: docsRef, Effect: modulekit.EffectRead, Summary: "x"},
			modulekit.CapabilityDoc{Ref: docsOther, Effect: modulekit.EffectRead, Summary: "x"}), "does not provide"},
		"documented twice": {base(modulekit.CapabilityDoc{Ref: docsRef, Effect: modulekit.EffectRead, Summary: "x"},
			modulekit.CapabilityDoc{Ref: docsRef, Effect: modulekit.EffectWrite, Summary: "y"}), "twice"},
	}
	for name, c := range refused {
		err := registry.New().RegisterModule(&fakeModule{desc: c.desc})
		if !errors.Is(err, registry.ErrInvalidDescriptor) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want ErrInvalidDescriptor mentioning %q, got %v", name, c.want, err)
		}
	}
	ok := base(modulekit.CapabilityDoc{Ref: docsRef, Effect: modulekit.EffectDestructive, Summary: "Erase a record"})
	if err := registry.New().RegisterModule(&fakeModule{desc: ok}); err != nil {
		t.Fatalf("documented exposure refused: %v", err)
	}
	// An unexposed capability needs no doc.
	hidden := modulekit.Descriptor{ID: "com.example.hidden", Storage: modulekit.StorageNone,
		Provides: []modulekit.CapabilityRef{docsRef}}
	if err := registry.New().RegisterModule(&fakeModule{desc: hidden}); err != nil {
		t.Fatalf("unexposed capability without docs refused: %v", err)
	}
}
