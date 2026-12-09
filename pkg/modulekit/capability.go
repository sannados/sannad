package modulekit

import "context"

// Capability is a capability reference that carries its request and response
// types, so a contract states what a call takes and what it returns, and the
// compiler holds both sides to it.
//
// A bare CapabilityRef names a call but not its shape: a caller of
// CallTyped picks the response type itself, and nothing stops it picking the
// wrong one until a runtime ErrTypeMismatch. A contract package declares its
// calls as Capability values instead:
//
//	var UnitGet = modulekit.NewCapability[GetUnitRequest, Unit]("commons.org.unit.get", "v1")
//
//	unit, err := org.UnitGet.Call(ctx, caller, org.GetUnitRequest{ID: id})  // caller
//	err = org.UnitGet.Handle(reg, m.getUnit)                               // provider
//
// It is the capability counterpart of TypedSetting. The wire is unchanged:
// Ref is an ordinary CapabilityRef, and Call and Handle are CallTyped and
// HandleTyped. A call with nothing to return uses Empty as Resp.
type Capability[Req, Resp any] struct {
	Ref CapabilityRef
}

// NewCapability declares a typed capability reference.
func NewCapability[Req, Resp any](name, version string) Capability[Req, Resp] {
	return Capability[Req, Resp]{Ref: CapabilityRef{Name: name, Version: version}}
}

// Key returns the reference as name@version.
func (c Capability[Req, Resp]) Key() string { return c.Ref.Key() }

// Call invokes the capability through caller with the contract's types.
func (c Capability[Req, Resp]) Call(ctx context.Context, caller Caller, req Req) (Resp, error) {
	return CallTyped[Req, Resp](ctx, caller, c.Ref, req)
}

// Handle registers fn as the provider of the capability.
func (c Capability[Req, Resp]) Handle(reg Registrar, fn func(context.Context, Req) (Resp, error)) error {
	return HandleTyped(reg, c.Ref, fn)
}

// Empty is the response of a capability with nothing to return (a remove),
// and the request of one that takes nothing. It encodes as {}.
type Empty struct{}
