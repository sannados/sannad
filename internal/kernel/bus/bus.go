package bus

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/sannados/sannad/internal/kernel/policy"
	"github.com/sannados/sannad/internal/kernel/registry"
	"github.com/sannados/sannad/pkg/modulekit"
)

type Bus struct {
	registry *registry.Registry
}

func New(reg *registry.Registry) *Bus {
	return &Bus{registry: reg}
}

func (b *Bus) Call(ctx context.Context, ref modulekit.CapabilityRef, request any) (any, error) {
	tracer := otel.Tracer("sannad.kernel.bus")
	ctx, span := tracer.Start(ctx, "bus.Call/"+ref.Key())
	defer span.End()
	span.SetAttributes(
		attribute.String("capability.name", ref.Name),
		attribute.String("capability.version", ref.Version),
	)

	handler, ok := b.registry.ResolveCapability(ref)
	if !ok {
		err := fmt.Errorf("bus: capability %s not registered", ref.Key())
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	// Policy after resolution, so an unknown capability still reports as
	// unknown. Every transport — HTTP and gRPC bridges, in-process CallTyped,
	// WASM host calls — ends here, which is why policy lives here and not in
	// modules (ADR 0008).
	owner, err := b.registry.Authorize(ctx, ref)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	if owner != "" {
		span.SetAttributes(attribute.String("capability.module", owner))
		// A platform capability answers for its caller (the settings reader
		// returns the calling module's settings), so the caller's identity is
		// left on the context rather than replaced by the platform's.
		if owner != modulekit.PlatformModuleID {
			ctx = policy.WithModule(ctx, owner)
		}
	}

	result, err := handler(ctx, request)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return result, err
}
