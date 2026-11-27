package auth_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/sannados/sannad/internal/platform/auth"
)

// TestConcurrentOwnersCannotRemoveEachOther: two owners revoking each other at
// once must leave one owner, and the loser must get ErrLastOwner. On
// PostgreSQL the guarantee is the row lock in lockedOwnerCount; without it both
// transactions see two owners and both commit. The ErrLastOwner half is
// storage.Retry in RevokeRole: without it the SQLite loser surfaces
// SQLITE_BUSY instead.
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
		if remaining != 1 {
			t.Fatalf("round %d: %d owners left, want 1 (errs %v)", round, remaining, errs)
		}
		// Exactly one revoke wins; the loser is refused as the last owner, not
		// with the lock or busy error of the conflict it lost (that is retried).
		won, refused := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case errors.Is(err, auth.ErrLastOwner):
				refused++
			default:
				t.Fatalf("round %d: losing revoke surfaced %v, want ErrLastOwner", round, err)
			}
		}
		if won != 1 || refused != 1 {
			t.Fatalf("round %d: want one success and one ErrLastOwner, got %v", round, errs)
		}
	}
}
