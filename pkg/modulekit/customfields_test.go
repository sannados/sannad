package modulekit_test

import (
	"encoding/json"
	"testing"

	"github.com/sannados/sannad/pkg/modulekit"
)

type extEntity struct {
	ID         string               `json:"id"`
	Extensions modulekit.Extensions `json:"extensions"`
}

func TestExtensionsMarshalAsAnObject(t *testing.T) {
	e, err := modulekit.NewExtensions(map[string]any{"b": 2, "a": "x"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(extEntity{ID: "1", Extensions: e})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"id":"1","extensions":{"a":"x","b":2}}` {
		t.Fatalf("marshal = %s", raw)
	}
	var back extEntity
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Extensions != e {
		t.Fatalf("round trip = %q, want %q", back.Extensions, e)
	}
	zero, _ := json.Marshal(extEntity{})
	if string(zero) != `{"id":"","extensions":{}}` {
		t.Fatalf("zero value = %s", zero)
	}
	if err := json.Unmarshal([]byte(`{"extensions":"a string"}`), &back); err == nil {
		t.Fatal("a non-object must not unmarshal")
	}
}

func TestExtensionsAccessors(t *testing.T) {
	e, _ := modulekit.NewExtensions(map[string]any{"n": 3})
	e, err := e.With("s", "v")
	if err != nil {
		t.Fatal(err)
	}
	if n, ok, err := modulekit.Ext[int64](e, "n"); !ok || err != nil || n != 3 {
		t.Fatalf("Ext n = %v %v %v", n, ok, err)
	}
	if _, ok, _ := modulekit.Ext[string](e, "missing"); ok {
		t.Fatal("absent key reported present")
	}
	if _, _, err := modulekit.Ext[int64](e, "s"); err == nil {
		t.Fatal("wrong type must be an error")
	}
	if got := e.Without("n").Keys(); len(got) != 1 || got[0] != "s" {
		t.Fatalf("Without = %v", got)
	}
	cleared, _ := e.With("s", nil)
	if got := cleared.Keys(); len(got) != 1 || got[0] != "n" {
		t.Fatalf("With nil = %v", got)
	}
}

func TestExtensionsArePortable(t *testing.T) {
	if err := modulekit.AssertPortable(extEntity{}); err != nil {
		t.Fatal(err)
	}
	if err := modulekit.AssertPortable(modulekit.CustomFieldsValidateRequest{}); err != nil {
		t.Fatal(err)
	}
	if key, ok := modulekit.ExtFieldKey(modulekit.ExtField("national_id")); !ok || key != "national_id" {
		t.Fatalf("ExtFieldKey = %q %v", key, ok)
	}
	if _, ok := modulekit.ExtFieldKey("national_id"); ok {
		t.Fatal("a column name is not a custom field")
	}
}
