package modulekit

import (
	"fmt"
	"strings"
)

// Capability docs (ADR 0013 §1). Every capability a module exposes outside
// the process declares what it does and whether it is safe to run unasked.
// Agents operating a product read this before acting; it is also what the
// agent tool listing and generated documentation are built from.

// Effect says what calling a capability does to the system.
type Effect string

const (
	// EffectRead changes nothing.
	EffectRead Effect = "read"

	// EffectWrite changes state in a way the product can reverse.
	EffectWrite Effect = "write"

	// EffectDestructive deletes, erases, purges, pays, sends, or otherwise
	// does something the product cannot undo.
	EffectDestructive Effect = "destructive"
)

// Valid reports whether e is one of the declared effects.
func (e Effect) Valid() bool {
	switch e {
	case EffectRead, EffectWrite, EffectDestructive:
		return true
	}
	return false
}

// CapabilityDoc describes one capability the module provides.
type CapabilityDoc struct {
	Ref    CapabilityRef `json:"ref"`
	Effect Effect        `json:"effect"`

	// Summary is one line saying what the capability does.
	Summary string `json:"summary"`

	// Description is optional detail: preconditions, what may refuse it.
	Description string `json:"description,omitempty"`
}

// ValidateDocs checks a descriptor's Docs: every exposed capability has a
// doc with a valid effect and a non-empty summary, every doc names a
// capability the module provides, and none is documented twice. There is no
// default effect: guessing read would let an agent run a destructive call
// unasked, and guessing destructive would make every call need a human.
func ValidateDocs(desc Descriptor) error {
	provides := make(map[string]bool, len(desc.Provides))
	for _, ref := range desc.Provides {
		provides[ref.Key()] = true
	}
	docs := make(map[string]CapabilityDoc, len(desc.Docs))
	for _, doc := range desc.Docs {
		key := doc.Ref.Key()
		if !provides[key] {
			return fmt.Errorf("module %s documents %s, which it does not provide", desc.ID, key)
		}
		if _, dup := docs[key]; dup {
			return fmt.Errorf("module %s documents %s twice", desc.ID, key)
		}
		if !doc.Effect.Valid() {
			return fmt.Errorf("module %s capability %s: effect %q is not one of %q, %q, %q",
				desc.ID, key, doc.Effect, EffectRead, EffectWrite, EffectDestructive)
		}
		if strings.TrimSpace(doc.Summary) == "" {
			return fmt.Errorf("module %s capability %s: summary is empty", desc.ID, key)
		}
		docs[key] = doc
	}
	for _, ref := range desc.Exposed {
		if _, ok := docs[ref.Key()]; !ok {
			return fmt.Errorf("module %s exposes %s but declares no CapabilityDoc for it; add one to Descriptor.Docs with its Effect (read, write or destructive) and a Summary",
				desc.ID, ref.Key())
		}
	}
	return nil
}
