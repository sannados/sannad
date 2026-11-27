package hooks_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/kernel/policy"
	"github.com/sannados/sannad/pkg/modulekit"
	"github.com/sannados/sannad/pkg/modulekit/modulekittest"
)

type staticSource map[string]policy.Snapshot

func (s staticSource) Snapshot(_ context.Context, tenantID string) (policy.Snapshot, error) {
	if snap, ok := s[tenantID]; ok {
		return snap, nil
	}
	return policy.Snapshot{Default: true}, nil
}

var gatedRef = modulekit.HookRef{Name: "test.before_post", Version: "v1"}

// gatedValidators offers a fail_closed validator point owned by "owner" with
// two vetoing subscribers, "veto-a" and "veto-b".
func gatedValidators(t *testing.T, src policy.Source) *hooks.Registry {
	t.Helper()
	r := hooks.New()
	r.SetPolicy(src)
	if err := r.Offer("owner", modulekit.HookPoint{Ref: gatedRef, Kind: modulekit.KindValidator,
		Policy: modulekit.FailClosed, Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"veto-a", "veto-b"} {
		reason := "no from " + id
		if err := r.Subscribe(modulekit.Subscription{Ref: gatedRef, ModuleID: id,
			Handler: func(context.Context, any) (any, error) { return modulekit.Rejection{Reason: reason}, nil }}); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func rejectedBy(t *testing.T, err error) []string {
	t.Helper()
	rejections, ok := hooks.RejectionsFrom(err)
	if !ok {
		if err != nil {
			t.Fatalf("unexpected non-rejection error: %v", err)
		}
		return nil
	}
	ids := make([]string, len(rejections))
	for i, r := range rejections {
		ids[i] = r.ModuleID
	}
	return ids
}

// A disabled fail_closed validator is skipped, not failed (ADR 0008 §5).
func TestPolicy_DisabledFailClosedValidatorIsSkipped(t *testing.T) {
	r := gatedValidators(t, staticSource{
		"tenant-a": {Default: true, Modules: map[string]bool{"veto-a": false}},
	})

	got := rejectedBy(t, r.Validate(modulekittest.TenantContext(t, "tenant-a"), gatedRef, "v"))
	if strings.Join(got, ",") != "veto-b" {
		t.Fatalf("tenant-a rejections = %v, want only veto-b", got)
	}
	got = rejectedBy(t, r.Validate(modulekittest.TenantContext(t, "tenant-b"), gatedRef, "v"))
	if strings.Join(got, ",") != "veto-a,veto-b" {
		t.Fatalf("tenant-b rejections = %v, want both", got)
	}
}

func TestPolicy_SingleSubscriptionCanBeDisabled(t *testing.T) {
	r := gatedValidators(t, staticSource{
		"tenant-a": {Default: true, Subscriptions: map[string]bool{
			policy.SubscriptionKey("veto-b", gatedRef.Key()): false,
		}},
	})
	got := rejectedBy(t, r.Validate(modulekittest.TenantContext(t, "tenant-a"), gatedRef, "v"))
	if strings.Join(got, ",") != "veto-a" {
		t.Fatalf("rejections = %v, want only veto-a", got)
	}
}

// A hook point whose owner is disabled cannot be fired for that tenant, so a
// disabled module's background goroutine cannot drive its flows.
func TestPolicy_HookOfDisabledOwnerIsRefused(t *testing.T) {
	r := gatedValidators(t, staticSource{
		"tenant-a": {Default: true, Modules: map[string]bool{"owner": false}},
	})
	err := r.Validate(modulekittest.TenantContext(t, "tenant-a"), gatedRef, "v")
	if !errors.Is(err, modulekit.ErrModuleDisabled) {
		t.Fatalf("want ErrModuleDisabled, got %v", err)
	}
}

func TestPolicy_HookDispatchWithBareContextIsRefused(t *testing.T) {
	r := gatedValidators(t, staticSource{})
	err := r.Validate(context.Background(), gatedRef, "v")
	if !errors.Is(err, modulekit.ErrNoCallContext) || !strings.Contains(err.Error(), gatedRef.Key()) {
		t.Fatalf("want ErrNoCallContext naming the hook, got %v", err)
	}
}

func TestPolicy_SubscriberSeesItsOwnModuleInContext(t *testing.T) {
	r := hooks.New()
	ref := modulekit.HookRef{Name: "test.observe", Version: "v1"}
	if err := r.Offer("owner", modulekit.HookPoint{Ref: ref, Kind: modulekit.KindObserver,
		Policy: modulekit.FailOpen, Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	var seen string
	if err := r.Subscribe(modulekit.Subscription{Ref: ref, ModuleID: "watcher",
		Handler: func(ctx context.Context, _ any) (any, error) { seen = policy.ModuleFrom(ctx); return nil, nil }}); err != nil {
		t.Fatal(err)
	}
	if err := r.Notify(context.Background(), ref, "v"); err != nil {
		t.Fatal(err)
	}
	if seen != "watcher" {
		t.Fatalf("subscriber saw module %q", seen)
	}
}
