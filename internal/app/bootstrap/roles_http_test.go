package bootstrap_test

import (
	"net/http"
	"testing"

	"github.com/sannados/sannad/internal/app/bootstrap"
)

func authedReq(t *testing.T, app *bootstrap.App, method, path, token string, body any) *http.Response {
	t.Helper()
	req := jsonRequest(t, method, path, body)
	req.Header.Set("Authorization", "Bearer "+token)
	return doGateway(t, app, req)
}

// TestAdminCannotGrantItselfOwner: before the guard, roles:write let an admin
// assign itself owner (HTTP 204), which defeated every owner-only permission.
// Remove requireHolds from AssignRoleAs and this fails.
func TestAdminCannotGrantItselfOwner(t *testing.T) {
	app := gatewayApp(t)
	owner := registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	admin := registerAndLogin(t, app, "acme", "admin@acme.example", "StrongPass1234!")
	adminID := meSubject(t, app, admin)
	if resp := authedReq(t, app, http.MethodPost, "/api/v1/identities/"+adminID+"/roles", owner, map[string]string{"role": "admin"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("owner grants admin: %d", resp.StatusCode)
	}
	if resp := authedReq(t, app, http.MethodPost, "/api/v1/identities/"+adminID+"/roles", admin, map[string]string{"role": "owner"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin granting itself owner: got %d, want 403", resp.StatusCode)
	}
	ownerID := meSubject(t, app, owner)
	if resp := authedReq(t, app, http.MethodDelete, "/api/v1/identities/"+ownerID+"/roles/owner", admin, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin revoking owner from the owner: got %d, want 403", resp.StatusCode)
	}
	// Defining a role is guarded the same way: no widening own role, no
	// emptying the owner role.
	if resp := authedReq(t, app, http.MethodPut, "/api/v1/roles/admin", admin, map[string]any{"permissions": []string{"**"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin widening admin: got %d, want 403", resp.StatusCode)
	}
	if resp := authedReq(t, app, http.MethodPut, "/api/v1/roles/owner", admin, map[string]any{"permissions": []string{}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin emptying owner: got %d, want 403", resp.StatusCode)
	}
	if resp := authedReq(t, app, http.MethodPut, "/api/v1/roles/sneaky", admin, map[string]any{"inherits": []string{"owner"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin defining a role inheriting owner: got %d, want 403", resp.StatusCode)
	}
}

// TestTheLastOwnerCannotBeRemoved: revoking the owner role from its last
// holder, redefining the owner role to grant less than everything, and
// deleting the last owner's account while another account remains are all
// refused with 409. With a second owner, the same revocation succeeds. A sole
// account deleting itself is allowed (TestGateway_ExportAndDeleteMe): nobody
// is left ownerless, and refusing would block that person's erasure.
func TestTheLastOwnerCannotBeRemoved(t *testing.T) {
	app := gatewayApp(t)
	owner := registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	ownerID := meSubject(t, app, owner)

	if resp := authedReq(t, app, http.MethodDelete, "/api/v1/identities/"+ownerID+"/roles/owner", owner, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("revoking the last owner: got %d, want 409", resp.StatusCode)
	}
	for _, perms := range [][]string{{}, {"webhooks:*", "modules:write"}} {
		if resp := authedReq(t, app, http.MethodPut, "/api/v1/roles/owner", owner, map[string]any{"permissions": perms}); resp.StatusCode != http.StatusConflict {
			t.Fatalf("redefining owner as %v: got %d, want 409", perms, resp.StatusCode)
		}
	}
	second := registerAndLogin(t, app, "acme", "second@acme.example", "StrongPass1234!")
	// With another account in the tenant, the last owner deleting itself
	// would leave that account ownerless.
	if resp := authedReq(t, app, http.MethodDelete, "/api/v1/me", owner, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("last owner deleting itself: got %d, want 409", resp.StatusCode)
	}

	secondID := meSubject(t, app, second)
	if resp := authedReq(t, app, http.MethodPost, "/api/v1/identities/"+secondID+"/roles", owner, map[string]string{"role": "owner"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("grant second owner: %d", resp.StatusCode)
	}
	if resp := authedReq(t, app, http.MethodDelete, "/api/v1/identities/"+ownerID+"/roles/owner", second, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoking one of two owners: got %d, want 204", resp.StatusCode)
	}
	if resp := authedReq(t, app, http.MethodDelete, "/api/v1/identities/"+secondID+"/roles/owner", second, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("revoking the new last owner: got %d, want 409", resp.StatusCode)
	}
}
