package customfields

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"

	"github.com/getkayan/kayan/core/tenant"

	"github.com/sannados/sannad/pkg/modulekit"
)

// Event and hook payload filtering (ADR 0010 §5).
//
// An Extensions value is a bare JSON string, so the definitions that govern
// it come from where it sits: the struct directly containing it must
// implement Extensible, and its EntityType must be a type the publishing
// module declares. Resolved, it keeps only live fields with in_events set.
// Unresolved, it is stripped to the empty object. The filter returns a copy
// and never modifies the caller's value: in-process the payload may be the
// module's own entity.
//
// The guarantee covers Extensions-typed values in Go payloads. A WASM guest's
// payload is raw JSON with no types, and passes through unfiltered.

var (
	extensionsType = reflect.TypeOf(modulekit.Extensions(""))
	rawPayloadType = reflect.TypeOf(modulekit.RawPayload(nil))
)

// containsCache records, per type, whether a value of it can hold an
// Extensions value anywhere.
var containsCache sync.Map

func containsExtensions(t reflect.Type) bool {
	if v, ok := containsCache.Load(t); ok {
		return v.(bool)
	}
	result := containsWalk(t, map[reflect.Type]bool{})
	containsCache.Store(t, result)
	return result
}

func containsWalk(t reflect.Type, seen map[reflect.Type]bool) bool {
	if t == extensionsType {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return containsWalk(t.Elem(), seen)
	case reflect.Map:
		return containsWalk(t.Elem(), seen)
	case reflect.Interface:
		return true // the concrete type decides; checked per value
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if f := t.Field(i); f.IsExported() && containsWalk(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

// entityTypeOf returns the entity type of a struct type that implements
// Extensible (by value or pointer receiver).
func entityTypeOf(t reflect.Type) (string, bool) {
	if t.Implements(extensibleIface) {
		return reflect.Zero(t).Interface().(modulekit.Extensible).EntityType(), true
	}
	if reflect.PointerTo(t).Implements(extensibleIface) {
		return reflect.New(t).Interface().(modulekit.Extensible).EntityType(), true
	}
	return "", false
}

// ErrUnfilterableHookValue is returned when a hook value's type could never
// carry its custom fields correctly.
var ErrUnfilterableHookValue = errors.New("customfields: hook value cannot carry custom fields")

// CheckHookValue implements registry.PayloadFilter.
func (s *Service) CheckHookValue(kind modulekit.HookKind, value any) error {
	t := reflect.TypeOf(value)
	if t == nil || !containsExtensions(t) {
		return nil
	}
	if kind == modulekit.KindTransformer && staticExtensions(t) {
		return fmt.Errorf("%w: %s carries custom fields, and a transformer's subscribers would hand back a filtered value the flow then stores; pass the entity's ID instead",
			ErrUnfilterableHookValue, t)
	}
	if bad := strandedExtensions(t, map[reflect.Type]bool{}); bad != "" {
		return fmt.Errorf("%w: %s has an Extensions field in %s, which does not implement Extensible, so its fields would always be stripped",
			ErrUnfilterableHookValue, t, bad)
	}
	return nil
}

// staticExtensions is containsExtensions without counting interfaces.
func staticExtensions(t reflect.Type) bool {
	var walk func(reflect.Type, map[reflect.Type]bool) bool
	walk = func(t reflect.Type, seen map[reflect.Type]bool) bool {
		if t == extensionsType {
			return true
		}
		if seen[t] {
			return false
		}
		seen[t] = true
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			return walk(t.Elem(), seen)
		case reflect.Struct:
			for i := 0; i < t.NumField(); i++ {
				if f := t.Field(i); f.IsExported() && walk(f.Type, seen) {
					return true
				}
			}
		}
		return false
	}
	return walk(t, map[reflect.Type]bool{})
}

// strandedExtensions names a struct type holding an Extensions field without
// implementing Extensible, or "".
func strandedExtensions(t reflect.Type, seen map[reflect.Type]bool) string {
	if seen[t] {
		return ""
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return strandedExtensions(t.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			if f.Type == extensionsType {
				if _, ok := entityTypeOf(t); !ok {
					return t.String()
				}
				continue
			}
			if bad := strandedExtensions(f.Type, seen); bad != "" {
				return bad
			}
		}
	}
	return ""
}

// FilterPayload implements registry.PayloadFilter.
func (s *Service) FilterPayload(ctx context.Context, module string, payload any) (any, error) {
	rv := reflect.ValueOf(payload)
	if !rv.IsValid() || rv.Type() == rawPayloadType || !containsExtensions(rv.Type()) {
		return payload, nil
	}
	f := &payloadFilter{svc: s, ctx: ctx, module: module, defs: map[string]defSet{}}
	out, changed, err := f.value(rv, "")
	if err != nil {
		return nil, err
	}
	if !changed {
		return payload, nil
	}
	return out.Interface(), nil
}

type payloadFilter struct {
	svc    *Service
	ctx    context.Context
	module string
	defs   map[string]defSet
}

// filterExt filters one Extensions value found directly in a struct whose
// entity type is entityType ("" when the struct is not Extensible).
func (f *payloadFilter) filterExt(blob modulekit.Extensions, entityType string) (modulekit.Extensions, error) {
	if entityType == "" || !f.svc.declares(f.module, entityType) || tenant.IDFromContext(f.ctx) == "" {
		return modulekit.NoExtensions, nil
	}
	ds, ok := f.defs[entityType]
	if !ok {
		var err error
		ds, err = f.svc.definitions(f.ctx, f.module, entityType)
		if err != nil {
			return "", fmt.Errorf("customfields: filter event payload: %w", err)
		}
		f.defs[entityType] = ds
	}
	return ds.filterEvent(blob)
}

// value returns a filtered copy of v and whether anything changed. Values
// that cannot hold Extensions are returned as they are, shared.
func (f *payloadFilter) value(v reflect.Value, entityType string) (reflect.Value, bool, error) {
	if !v.IsValid() {
		return v, false, nil
	}
	t := v.Type()
	if t == extensionsType {
		filtered, err := f.filterExt(modulekit.Extensions(v.String()), entityType)
		if err != nil {
			return v, false, err
		}
		if string(filtered) == v.String() {
			return v, false, nil
		}
		return reflect.ValueOf(filtered).Convert(t), true, nil
	}
	if !containsExtensions(t) {
		return v, false, nil
	}
	switch t.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v, false, nil
		}
		inner, changed, err := f.value(v.Elem(), "")
		if err != nil || !changed {
			return v, false, err
		}
		p := reflect.New(t.Elem())
		p.Elem().Set(inner)
		return p, true, nil
	case reflect.Interface:
		if v.IsNil() {
			return v, false, nil
		}
		inner, changed, err := f.value(v.Elem(), "")
		if err != nil || !changed {
			return v, false, err
		}
		out := reflect.New(t).Elem()
		out.Set(inner)
		return out, true, nil
	case reflect.Struct:
		own, _ := entityTypeOf(t)
		var out reflect.Value
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() {
				continue
			}
			et := ""
			if sf.Type == extensionsType {
				et = own
			}
			nv, changed, err := f.value(v.Field(i), et)
			if err != nil {
				return v, false, err
			}
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = reflect.New(t).Elem()
				out.Set(v)
			}
			out.Field(i).Set(nv)
		}
		if !out.IsValid() {
			return v, false, nil
		}
		return out, true, nil
	case reflect.Slice:
		if v.IsNil() {
			return v, false, nil
		}
		var out reflect.Value
		for i := 0; i < v.Len(); i++ {
			nv, changed, err := f.value(v.Index(i), "")
			if err != nil {
				return v, false, err
			}
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = reflect.MakeSlice(t, v.Len(), v.Len())
				reflect.Copy(out, v)
			}
			out.Index(i).Set(nv)
		}
		if !out.IsValid() {
			return v, false, nil
		}
		return out, true, nil
	case reflect.Array:
		var out reflect.Value
		for i := 0; i < v.Len(); i++ {
			nv, changed, err := f.value(v.Index(i), "")
			if err != nil {
				return v, false, err
			}
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = reflect.New(t).Elem()
				out.Set(v)
			}
			out.Index(i).Set(nv)
		}
		if !out.IsValid() {
			return v, false, nil
		}
		return out, true, nil
	case reflect.Map:
		if v.IsNil() {
			return v, false, nil
		}
		var out reflect.Value
		iter := v.MapRange()
		for iter.Next() {
			nv, changed, err := f.value(iter.Value(), "")
			if err != nil {
				return v, false, err
			}
			if !changed {
				continue
			}
			if !out.IsValid() {
				out = reflect.MakeMapWithSize(t, v.Len())
				copyIter := v.MapRange()
				for copyIter.Next() {
					out.SetMapIndex(copyIter.Key(), copyIter.Value())
				}
			}
			out.SetMapIndex(iter.Key(), nv)
		}
		if !out.IsValid() {
			return v, false, nil
		}
		return out, true, nil
	}
	return v, false, nil
}
