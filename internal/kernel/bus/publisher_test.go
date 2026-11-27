package bus_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/sannados/sannad/internal/kernel/events"
	"github.com/sannados/sannad/internal/kernel/registry"
	"github.com/sannados/sannad/pkg/modulekit"
	"github.com/sannados/sannad/pkg/modulekit/modulekittest"
)

type published struct{ publisher, subject string }

type recordingSink struct {
	mu   sync.Mutex
	seen []published
}

func (s *recordingSink) Publish(ctx context.Context, subject string, _ any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, published{events.PublisherFrom(ctx), subject})
	return nil
}

// publishingModule takes its publisher from the registrar, as a module should.
type publishingModule struct {
	id        string
	publisher modulekit.EventPublisher
}

func (m *publishingModule) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{ID: m.id, Storage: modulekit.StorageNone}
}
func (m *publishingModule) Install(reg modulekit.Registrar) error {
	p, err := modulekit.PublisherFrom(reg)
	m.publisher = p
	return err
}
func (m *publishingModule) Start(context.Context) error { return nil }
func (m *publishingModule) Stop(context.Context) error  { return nil }

func newPublishing(t *testing.T) (*publishingModule, *recordingSink, *fakeSource) {
	t.Helper()
	src := &fakeSource{}
	sink := &recordingSink{}
	reg := registry.New()
	reg.SetPolicy(src, nil)
	reg.SetEventSink(sink)
	m := &publishingModule{id: "com.test.publisher"}
	if err := reg.RegisterModule(m); err != nil {
		t.Fatal(err)
	}
	return m, sink, src
}

func TestPublisher_StampsTheModuleIdentity(t *testing.T) {
	m, sink, _ := newPublishing(t)
	if err := m.publisher.Publish(modulekittest.TenantContext(t, "tenant-a"), "sannad.evt.tenant-a.created", nil); err != nil {
		t.Fatal(err)
	}
	if len(sink.seen) != 1 || sink.seen[0].publisher != "com.test.publisher" {
		t.Fatalf("sink saw %+v", sink.seen)
	}
}

// TestPublisher_DisabledModuleCannotPublish: the background-goroutine path the
// dispatch checks alone left open. Remove the policy check in modulePublisher
// and the event reaches the sink.
func TestPublisher_DisabledModuleCannotPublish(t *testing.T) {
	m, sink, src := newPublishing(t)
	src.disable("tenant-a", "com.test.publisher")

	err := m.publisher.Publish(modulekittest.TenantContext(t, "tenant-a"), "sannad.evt.tenant-a.created", nil)
	if !errors.Is(err, modulekit.ErrModuleDisabled) {
		t.Fatalf("want ErrModuleDisabled, got %v", err)
	}
	if err := m.publisher.Publish(modulekittest.TenantContext(t, "tenant-b"), "sannad.evt.tenant-b.created", nil); err != nil {
		t.Fatalf("tenant-b publish: %v", err)
	}
	if len(sink.seen) != 1 || sink.seen[0].subject != "sannad.evt.tenant-b.created" {
		t.Fatalf("sink saw %+v, want only tenant-b's event", sink.seen)
	}
}

func TestPublisher_BareContextIsRefused(t *testing.T) {
	m, sink, _ := newPublishing(t)
	if err := m.publisher.Publish(context.Background(), "x", nil); !errors.Is(err, modulekit.ErrNoCallContext) {
		t.Fatalf("want ErrNoCallContext, got %v", err)
	}
	if len(sink.seen) != 0 {
		t.Fatal("bare-context publish reached the sink")
	}
}

func TestPublisher_OnlyAvailableDuringInstall(t *testing.T) {
	reg := registry.New()
	if _, err := modulekit.PublisherFrom(reg); err == nil {
		t.Fatal("PublisherFrom outside Install returned a publisher with no owner")
	}
}
