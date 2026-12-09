package modulekit_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/sannados/sannad/pkg/modulekit"
)

var typedGet = modulekit.NewCapability[getReq, getResp]("test.get", "v1")

// busCaller dispatches to handlers captured by capturingRegistrar, as the
// kernel bus would.
type busCaller struct{ reg *capturingRegistrar }

func (b busCaller) Call(ctx context.Context, ref modulekit.CapabilityRef, req any) (any, error) {
	h, ok := b.reg.handlers[ref.Key()]
	if !ok {
		return nil, modulekit.ErrNotFound
	}
	return h(ctx, req)
}

// Handle and Call meet in the middle with the contract's types, in process
// and across an encoded transport.
func TestCapabilityHandleAndCall(t *testing.T) {
	reg := &capturingRegistrar{}
	if err := typedGet.Handle(reg, func(_ context.Context, req getReq) (getResp, error) {
		return getResp{Name: "unit-" + req.ID}, nil
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if typedGet.Key() != "test.get@v1" || typedGet.Ref != testRef {
		t.Fatalf("Ref = %+v, Key = %s", typedGet.Ref, typedGet.Key())
	}

	got, err := typedGet.Call(t.Context(), busCaller{reg}, getReq{ID: "7"})
	if err != nil || got.Name != "unit-7" {
		t.Fatalf("in-process Call = %+v, %v", got, err)
	}

	// A transport hands the handler an encoded body and gets one back.
	raw, _ := json.Marshal(getReq{ID: "8"})
	out, err := reg.handlers[typedGet.Key()](t.Context(), modulekit.RawPayload(raw))
	if err != nil || out.(getResp).Name != "unit-8" {
		t.Fatalf("encoded request = %+v, %v", out, err)
	}
}

func TestCapabilityCallPassesRefusals(t *testing.T) {
	reg := &capturingRegistrar{}
	_ = typedGet.Handle(reg, func(context.Context, getReq) (getResp, error) {
		return getResp{}, modulekit.ErrVersionConflict
	})
	if _, err := typedGet.Call(t.Context(), busCaller{reg}, getReq{}); !errors.Is(err, modulekit.ErrVersionConflict) {
		t.Fatalf("err = %v, want ErrVersionConflict", err)
	}
}

func TestEmptyEncodesAsObject(t *testing.T) {
	raw, err := json.Marshal(modulekit.Empty{})
	if err != nil || string(raw) != "{}" {
		t.Fatalf("Empty encodes as %s, %v", raw, err)
	}
	if err := modulekit.AssertPortable(modulekit.Empty{}); err != nil {
		t.Fatalf("Empty is not portable: %v", err)
	}
}
