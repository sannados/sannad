package auth_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/sannados/sannad/internal/platform/auth"
)

// TestConcurrentOwnersCannotRemoveEachOther: two owners revoking each other at
// once must leave one owner. On PostgreSQL this is the row lock in
// lockedOwnerCount; without it both transactions see two owners and both
// commit.
func TestConcurrentOwnersCannotRemoveEachOther(t *testing.T) {
	svc := newTestService(t)
	for round := range 10 {
		tid := fmt.Sprintf("race-%d", round)
		ctx := tenantCtx(tid)
		if err := svc.SeedDefaultRoles(ctx, tid); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"a", "b"} {
			if err := svc.AssignRole(ctx, id, auth.OwnerRole); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, 2)
		for i, target := range []string{"b", "a"} {
			wg.Go(func() {
				<-start
				errs[i] = svc.RevokeRole(ctx, target, auth.OwnerRole)
			})
		}
		close(start)
		wg.Wait()
		remaining := 0
		for _, id := range []string{"a", "b"} {
			roles, _ := svc.ListIdentityRoles(ctx, id)
			for _, r := range roles {
				if r == auth.OwnerRole {
					remaining++
				}
			}
		}
		if remaining == 0 {
			t.Fatalf("round %d: both owners revoked each other (errs %v)", round, errs)
		}
		if remaining == 1 && errs[0] == nil && errs[1] == nil {
			t.Fatalf("round %d: one owner left but both revokes reported success: %v", round, errs)
		}
		if errs[0] != nil && errs[1] != nil && !errors.Is(errs[0], auth.ErrLastOwner) && !errors.Is(errs[1], auth.ErrLastOwner) {
			t.Fatalf("round %d: both revokes failed without ErrLastOwner: %v", round, errs)
		}
	}
}
