package bootstrap_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sannados/sannad/internal/testsupport/pgtest"

	"github.com/getkayan/kayan/core/audit"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	kernelV1 "github.com/sannados/sannad/contracts/gen/go/sannad/kernel/v1"
	"github.com/sannados/sannad/examples/contracts/directory"
	"github.com/sannados/sannad/internal/app/bootstrap"
	"github.com/sannados/sannad/pkg/config"
	"github.com/sannados/sannad/pkg/modulekit"
)

const peopleModule = "com.example.people.exposed"

func undeclaredPolicyApp(t *testing.T, policy config.ModulePolicy) *bootstrap.App {
	t.Helper()
	app, err := bootstrap.New(config.Config{
		ModulePolicy:  policy,
		Env:           "development",
		DatabaseDSN:   pgtest.DSN(t, "policy-required.db"),
		SessionSecret: "policy-required-session-secret-long-enough",
		KayanIssuer:   "http://localhost:8080",
		CORSOrigins:   "*",
	})
	if err != nil {
		t.Fatalf("bootstrap.New: %v", err)
	}
	t.Cleanup(func() { _ = app.Shutdown(t.Context()) })
	return app
}

// TestModulePolicyIsRequired is the negative control for decision 1: remove
// requireModulePolicy from RegisterModule or Start and this fails.
func TestModulePolicyIsRequired(t *testing.T) {
	for _, policy := range []config.ModulePolicy{"", "on"} {
		app := undeclaredPolicyApp(t, policy)

		err := app.RegisterModule(hiddenProvider{})
		if !errors.Is(err, bootstrap.ErrModulePolicyUndeclared) {
			t.Fatalf("policy %q: RegisterModule: want ErrModulePolicyUndeclared, got %v", policy, err)
		}
		// The error must name the migration line, so the fix is a copy-paste.
		if !strings.Contains(err.Error(), "cfg.ModulePolicy = sannad.ModulePolicyAllEnabled()") {
			t.Fatalf("error does not name the migration line: %v", err)
		}
		if err := app.Start(t.Context()); !errors.Is(err, bootstrap.ErrModulePolicyUndeclared) {
			t.Fatalf("policy %q: Start: want ErrModulePolicyUndeclared, got %v", policy, err)
		}
	}
}

func setModule(t *testing.T, app *bootstrap.App, token, module, action string) *http.Response {
	t.Helper()
	req := jsonRequest(t, http.MethodPost, "/api/v1/modules/"+module+"/"+action, map[string]any{})
	req.Header.Set("Authorization", "Bearer "+token)
	return doGateway(t, app, req)
}

func decodeMap(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

// TestGateway_DisablingAModuleIsPerTenantAndDistinct walks the whole surface:
// the owner disables a module for its tenant, both bridges refuse with the
// distinct code, another tenant is untouched, the change is audited, and
// re-enabling restores the call.
func TestGateway_DisablingAModuleIsPerTenantAndDistinct(t *testing.T) {
	app := bridgeApp(t)
	owner := registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	other := registerAndLogin(t, app, "globex", "owner@globex.example", "StrongPass1234!")

	if resp := setModule(t, app, owner, peopleModule, "disable"); resp.StatusCode != http.StatusOK {
		t.Fatalf("disable: got %d %v", resp.StatusCode, decodeMap(t, resp))
	}

	resp := bridgeCall(t, app, owner, directory.Reader.Key(), directory.ListRequest{})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("disabled call: got %d, want 403", resp.StatusCode)
	}
	if body := decodeMap(t, resp); body["code"] != "module_disabled" {
		t.Fatalf("disabled call body = %v, want code module_disabled", body)
	}

	payload, _ := json.Marshal(directory.ListRequest{})
	_, err := grpcBridgeClient(t, app).Call(authed(t.Context(), owner), &kernelV1.CallRequest{
		Capability: directory.Reader.Key(), Payload: payload,
	})
	if status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "module_disabled") {
		t.Fatalf("gRPC disabled call: %v", err)
	}

	// Cross-tenant probe: globex never changed anything.
	if resp := bridgeCall(t, app, other, directory.Reader.Key(), directory.ListRequest{}); resp.StatusCode != http.StatusOK {
		t.Fatalf("other tenant: got %d, want 200", resp.StatusCode)
	}

	// GET reflects the tenant's own state only.
	req := jsonRequest(t, http.MethodGet, "/api/v1/modules", nil)
	req.Header.Set("Authorization", "Bearer "+other)
	view := decodeMap(t, doGateway(t, app, req))
	for _, m := range view["modules"].([]any) {
		entry := m.(map[string]any)
		if entry["id"] == peopleModule && entry["enabled"] != true {
			t.Fatalf("globex sees acme's policy: %v", entry)
		}
	}

	// Audited, with the actor and tenant of the change.
	req = jsonRequest(t, http.MethodGet, "/api/v1/audit-events", nil)
	req.Header.Set("Authorization", "Bearer "+owner)
	auditResp := doGateway(t, app, req)
	defer auditResp.Body.Close()
	var events []map[string]any
	if err := json.NewDecoder(auditResp.Body).Decode(&events); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	found := false
	for _, e := range events {
		if e["type"] == "module_policy.changed" && e["status"] == "success" {
			found = true
		}
	}
	if !found {
		t.Fatalf("policy change not in the audit trail: %v", events)
	}

	if resp := setModule(t, app, owner, peopleModule, "enable"); resp.StatusCode != http.StatusOK {
		t.Fatalf("enable: got %d", resp.StatusCode)
	}
	if resp := bridgeCall(t, app, owner, directory.Reader.Key(), directory.ListRequest{}); resp.StatusCode != http.StatusOK {
		t.Fatalf("re-enabled call: got %d, want 200", resp.StatusCode)
	}
}

func TestGateway_ModulePolicyWritesNeedModulesWrite(t *testing.T) {
	app := bridgeApp(t)
	_ = registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	member := registerAndLogin(t, app, "acme", "member@acme.example", "StrongPass1234!")

	if resp := setModule(t, app, member, peopleModule, "disable"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member disable: got %d, want 403", resp.StatusCode)
	}
	req := jsonRequest(t, http.MethodGet, "/api/v1/modules", nil)
	req.Header.Set("Authorization", "Bearer "+member)
	if resp := doGateway(t, app, req); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member read: got %d, want 403", resp.StatusCode)
	}
}

func TestGateway_UnknownModuleIsNotFound(t *testing.T) {
	app := bridgeApp(t)
	owner := registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	if resp := setModule(t, app, owner, "com.not.installed", "disable"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown module: got %d, want 404", resp.StatusCode)
	}
}

func listedRefs(t *testing.T, app *bootstrap.App, token string) map[string]bool {
	t.Helper()
	req := jsonRequest(t, http.MethodGet, "/api/v1/capabilities", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp := doGateway(t, app, req)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list: got %d", resp.StatusCode)
	}
	var refs []struct{ Name, Version string }
	if err := json.NewDecoder(resp.Body).Decode(&refs); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, r := range refs {
		out[r.Name+"@"+r.Version] = true
	}
	return out
}

// TestGateway_CapabilityListingFollowsModulePolicy: both bridges stop listing a
// capability once its module is disabled for the caller's tenant, and only for
// that tenant.
func TestGateway_CapabilityListingFollowsModulePolicy(t *testing.T) {
	app := bridgeApp(t)
	owner := registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	other := registerAndLogin(t, app, "globex", "owner@globex.example", "StrongPass1234!")
	if !listedRefs(t, app, owner)[directory.Reader.Key()] {
		t.Fatal("precondition: capability not listed")
	}
	if resp := setModule(t, app, owner, peopleModule, "disable"); resp.StatusCode != http.StatusOK {
		t.Fatalf("disable: %d", resp.StatusCode)
	}
	if listedRefs(t, app, owner)[directory.Reader.Key()] {
		t.Fatal("HTTP listing still offers a disabled module's capability")
	}
	if !listedRefs(t, app, other)[directory.Reader.Key()] {
		t.Fatal("another tenant's listing lost the capability")
	}
	list, err := grpcBridgeClient(t, app).List(authed(t.Context(), owner), &kernelV1.ListRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range list.GetCapabilities() {
		if ref.GetName()+"@"+ref.GetVersion() == directory.Reader.Key() {
			t.Fatal("gRPC listing still offers a disabled module's capability")
		}
	}
}

func systemCallCount(t *testing.T, capability, result string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "sannad_system_calls_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, l := range metric.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["capability"] == capability && labels["result"] == result && labels["calling_module"] == "entrypoint" {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// TestSystemCallIsAuditedAndCounted: a capability call under a system context
// runs, leaves a capability.system_call audit row, and increments the metric.
func TestSystemCallIsAuditedAndCounted(t *testing.T) {
	app := bridgeApp(t)
	before := systemCallCount(t, directory.Reader.Key(), "audited")

	ctx := modulekit.WithSystemContext(t.Context())
	if _, err := app.Bus.Call(ctx, directory.Reader, directory.ListRequest{}); err != nil {
		t.Fatalf("system call: %v", err)
	}
	if got := systemCallCount(t, directory.Reader.Key(), "audited"); got != before+1 {
		t.Fatalf("metric = %v, want %v", got, before+1)
	}
	events, err := app.Auth.QueryAuditEvents(ctx, audit.Filter{Types: []string{"capability.system_call"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].ResourceID != directory.Reader.Key() || events[0].ActorID != "entrypoint" {
		t.Fatalf("audit rows = %+v", events)
	}
}
