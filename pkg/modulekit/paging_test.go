package modulekit_test

import (
	"encoding/json"
	"testing"

	"github.com/sannados/sannad/pkg/modulekit"
)

type pagedStudent struct {
	ID         string               `json:"id"`
	Extensions modulekit.Extensions `json:"extensions"`
}

// studentsPage is the capability response shape ADR 0011 §8 prescribes.
type studentsPage struct {
	Students []pagedStudent     `json:"students"`
	Page     modulekit.PageInfo `json:"page"`
}

func TestPagingContractsArePortable(t *testing.T) {
	for _, v := range []any{modulekit.PageRequest{}, modulekit.PageInfo{}, studentsPage{}} {
		if err := modulekit.AssertPortable(v); err != nil {
			t.Fatalf("%T: %v", v, err)
		}
	}
	raw, err := json.Marshal(modulekit.PageRequest{OrderBy: []modulekit.Sort{{Field: "created_at", Desc: true}}, Limit: 50, After: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"order_by":[{"field":"created_at","desc":true}],"limit":50,"after":"abc"}` {
		t.Fatalf("wire shape = %s", raw)
	}
}

func TestCapabilityDocsArePortable(t *testing.T) {
	doc := modulekit.CapabilityDoc{Ref: modulekit.CapabilityRef{Name: "a.b", Version: "v1"}, Effect: modulekit.EffectWrite, Summary: "s"}
	for _, v := range []any{doc, modulekit.EffectRead, modulekit.Descriptor{}.Docs} {
		if err := modulekit.AssertPortable(v); err != nil {
			t.Fatalf("%T: %v", v, err)
		}
	}
}
