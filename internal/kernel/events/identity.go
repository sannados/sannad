package events

import "context"

// PublisherHeader is the message header carrying the publishing module's ID.
//
// Written by the kernel from context, never by a module: a module publishes
// through a publisher the registry bound to its ID (ADR 0008), and the only
// way to put a value under publisherKey is this internal package. A consumer
// reading Delivery.Publisher therefore learns who published, not who claimed
// to. Absent means the entrypoint published directly.
const PublisherHeader = "Sannad-Publisher"

type publisherKey struct{}

// WithPublisher records the module publishing under ctx.
func WithPublisher(ctx context.Context, moduleID string) context.Context {
	return context.WithValue(ctx, publisherKey{}, moduleID)
}

// PublisherFrom returns the module publishing under ctx, or "".
func PublisherFrom(ctx context.Context) string {
	id, _ := ctx.Value(publisherKey{}).(string)
	return id
}
