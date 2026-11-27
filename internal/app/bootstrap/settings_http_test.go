package bootstrap_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/getkayan/kayan/core/tenant"

	"github.com/sannados/sannad/internal/app/bootstrap"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
	"github.com/sannados/sannad/pkg/config"
	"github.com/sannados/sannad/pkg/modulekit"
)

var tuningLimit = modulekit.IntSetting("limit", 18, modulekit.Min(1), modulekit.Max(40),
	modulekit.OnInvalid(modulekit.SettingUseDefault), modulekit.Describe("an upper bound"))

var readLimitRef = modulekit.CapabilityRef{Name: "fixture.tuning.limit", Version: "v1"}

// settingsModule declares one setting and offers a capability that reads it
// two ways: through its handle, and through the platform reader capability
// the WASM tier uses.
type settingsModule struct {
	id       string
	settings modulekit.Settings
	caller   modulekit.Caller
}

func (m *settingsModule) Descriptor() modulekit.Descriptor {
	d := modulekit.Descriptor{ID: m.id, Storage: modulekit.StorageNone, SettingsVersion: 1,
		Settings: []modulekit.SettingDef{tuningLimit.Def()}}
	if m.caller != nil {
		d.Provides = []modulekit.CapabilityRef{readLimitRef}
	}
	return d
}

type limitReading struct {
	ViaHandle int64           `json:"via_handle"`
	ViaReader json.RawMessage `json:"via_reader"`
}

func (m *settingsModule) Install(reg modulekit.Registrar) error {
	s, err := modulekit.SettingsFrom(reg)
	if err != nil {
		return err
	}
	m.settings = s
	if m.caller == nil {
		return nil
	}
	return reg.RegisterCapability(readLimitRef, func(ctx context.Context, _ any) (any, error) {
		v, err := tuningLimit.Get(ctx, m.settings)
		if err != nil {
			return nil, err
		}
		resp, err := modulekit.CallTyped[modulekit.SettingsReadRequest, modulekit.SettingsReadResponse](
			ctx, m.caller, modulekit.SettingsReader, modulekit.SettingsReadRequest{Keys: []string{"limit"}})
		if err != nil {
			return nil, err
		}
		return limitReading{ViaHandle: v, ViaReader: resp.Values["limit"]}, nil
	})
}
func (m *settingsModule) Start(context.Context) error { return nil }
func (m *settingsModule) Stop(context.Context) error  { return nil }

const tuningID, otherID = "com.example.tuning", "com.example.other"

func settingsApp(t *testing.T) *bootstrap.App {
	t.Helper()
	app, err := bootstrap.New(config.Config{
		ModulePolicy: config.ModulePolicyAllEnabled, Env: "development",
		DatabaseDSN:         pgtest.DSN(t, "settings-http.db"),
		SessionSecret:       "settings-http-session-secret-long-enough",
		KayanIssuer:         "http://localhost:8080",
		CORSOrigins:         "*",
		TenantSelfProvision: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(t.Context()) })
	if err := app.RegisterModule(&settingsModule{id: tuningID, caller: app.Bus}); err != nil {
		t.Fatal(err)
	}
	if err := app.RegisterModule(&settingsModule{id: otherID}); err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return app
}

func putSettings(t *testing.T, app *bootstrap.App, token, module string, values map[string]any) *http.Response {
	t.Helper()
	req := jsonRequest(t, http.MethodPut, "/api/v1/settings/"+module, map[string]any{"values": values})
	req.Header.Set("Authorization", "Bearer "+token)
	return doGateway(t, app, req)
}

func authed2(t *testing.T, app *bootstrap.App, method, path, token string, body any) *http.Response {
	t.Helper()
	req := jsonRequest(t, method, path, body)
	req.Header.Set("Authorization", "Bearer "+token)
	return doGateway(t, app, req)
}

// --- per-module settings authorization -----------------------------------------

func TestSettingsWriteIsAuthorizedPerModule(t *testing.T) {
	app := settingsApp(t)
	owner := registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	admin := registerAndLogin(t, app, "acme", "admin@acme.example", "StrongPass1234!")
	narrow := registerAndLogin(t, app, "acme", "narrow@acme.example", "StrongPass1234!")
	member := registerAndLogin(t, app, "acme", "member@acme.example", "StrongPass1234!")

	if resp := authed2(t, app, http.MethodPost, "/api/v1/identities/"+meSubject(t, app, admin)+"/roles", owner, map[string]string{"role": "admin"}); resp.StatusCode != http.StatusNoContent {
		t.Fatal("grant admin")
	}
	// The default admin writes any module.
	for _, module := range []string{tuningID, otherID} {
		if resp := putSettings(t, app, admin, module, map[string]any{"limit": 20}); resp.StatusCode != http.StatusOK {
			t.Fatalf("admin writing %s: %d", module, resp.StatusCode)
		}
	}
	// The admin narrows a role to one module, and assigns it. An admin may
	// hand out settings:write:<module> because it holds settings:write:*.
	if resp := authed2(t, app, http.MethodPut, "/api/v1/roles/tuning_editor", admin, map[string]any{
		"permissions": []string{"settings:read", "settings:write:" + tuningID}}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("define narrowed role: %d", resp.StatusCode)
	}
	if resp := authed2(t, app, http.MethodPost, "/api/v1/identities/"+meSubject(t, app, narrow)+"/roles", admin, map[string]string{"role": "tuning_editor"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("assign narrowed role: %d", resp.StatusCode)
	}
	if resp := putSettings(t, app, narrow, tuningID, map[string]any{"limit": 21}); resp.StatusCode != http.StatusOK {
		t.Fatalf("narrowed role on its module: %d", resp.StatusCode)
	}
	if resp := putSettings(t, app, narrow, otherID, map[string]any{"limit": 21}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("narrowed role on another module: got %d, want 403", resp.StatusCode)
	}
	if resp := putSettings(t, app, member, tuningID, map[string]any{"limit": 21}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member: got %d, want 403", resp.StatusCode)
	}
}

func TestSettingsAdminSurface(t *testing.T) {
	app := settingsApp(t)
	owner := registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	other := registerAndLogin(t, app, "globex", "owner@globex.example", "StrongPass1234!")

	resp := putSettings(t, app, owner, tuningID, map[string]any{"limit": 99})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("out-of-range: %d", resp.StatusCode)
	}
	if body := decodeMap(t, resp); body["code"] != "setting_value" {
		t.Fatalf("body = %v", body)
	}
	if resp := putSettings(t, app, owner, tuningID, map[string]any{"nope": 1}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown key: %d", resp.StatusCode)
	}
	if resp := putSettings(t, app, owner, "com.not.installed", map[string]any{"limit": 1}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown module: %d", resp.StatusCode)
	}
	if resp := putSettings(t, app, owner, tuningID, map[string]any{"limit": 25}); resp.StatusCode != http.StatusOK {
		t.Fatalf("write: %d", resp.StatusCode)
	}

	view := decodeMap(t, authed2(t, app, http.MethodGet, "/api/v1/settings/"+tuningID, owner, nil))
	entry := view["values"].([]any)[0].(map[string]any)
	if entry["value"] != float64(25) || entry["is_default"] != false {
		t.Fatalf("acme view = %v", entry)
	}
	schema := view["schema"].(map[string]any)
	if schema["$schema"] == nil || schema["properties"].(map[string]any)["limit"] == nil {
		t.Fatalf("schema projection missing: %v", schema)
	}
	// Cross-tenant: globex sees the default.
	gview := decodeMap(t, authed2(t, app, http.MethodGet, "/api/v1/settings/"+tuningID, other, nil))
	if gview["values"].([]any)[0].(map[string]any)["value"] != float64(18) {
		t.Fatalf("globex sees acme's value: %v", gview)
	}
	// Reset.
	if resp := authed2(t, app, http.MethodDelete, "/api/v1/settings/"+tuningID+"/limit", owner, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("reset: %d", resp.StatusCode)
	}
}

// TestPlatformReaderAnswersForTheCallingModule: a module reading through the
// platform capability gets its own settings — the bus left the caller's
// identity in place — and a call with no module identity is refused.
func TestPlatformReaderAnswersForTheCallingModule(t *testing.T) {
	app := settingsApp(t)
	ctx := tenant.WithTenantID(t.Context(), "acme")
	if _, err := app.Settings().Write(ctx, "test", tuningID, map[string]json.RawMessage{"limit": json.RawMessage("30")}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Settings().Write(ctx, "test", otherID, map[string]json.RawMessage{"limit": json.RawMessage("5")}); err != nil {
		t.Fatal(err)
	}
	result, err := app.Bus.Call(ctx, readLimitRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	reading := result.(limitReading)
	if reading.ViaHandle != 30 || string(reading.ViaReader) != "30" {
		t.Fatalf("reading = %+v, want 30 both ways (not the other module's 5)", reading)
	}
	if _, err := app.Bus.Call(ctx, modulekit.SettingsReader, modulekit.SettingsReadRequest{}); !errors.Is(err, modulekit.ErrForbidden) {
		t.Fatalf("reader with no calling module: %v", err)
	}
}

// --- reserved platform namespace -----------------------------------------------

type namedModule struct {
	desc    modulekit.Descriptor
	install func(modulekit.Registrar) error
}

func (m namedModule) Descriptor() modulekit.Descriptor { return m.desc }
func (m namedModule) Install(reg modulekit.Registrar) error {
	if m.install != nil {
		return m.install(reg)
	}
	return nil
}
func (namedModule) Start(context.Context) error { return nil }
func (namedModule) Stop(context.Context) error  { return nil }

func TestPlatformNamespaceIsReserved(t *testing.T) {
	app := settingsApp2(t)
	cases := map[string]modulekit.Module{
		"module ID": namedModule{desc: modulekit.Descriptor{ID: "sannad.platform.fake", Storage: modulekit.StorageNone}},
		"hook point": namedModule{desc: modulekit.Descriptor{ID: "com.example.forger", Storage: modulekit.StorageNone,
			Offers: []modulekit.HookPoint{{Ref: modulekit.HookRef{Name: "sannad.platform.fake", Version: "v1"},
				Kind: modulekit.KindObserver, Policy: modulekit.FailOpen, Timeout: 1}}}},
		"capability": namedModule{desc: modulekit.Descriptor{ID: "com.example.forger2", Storage: modulekit.StorageNone,
			Provides: []modulekit.CapabilityRef{{Name: "sannad.platform.fake", Version: "v1"}}}},
		"hook point offered during Install": namedModule{desc: modulekit.Descriptor{ID: "com.example.forger3", Storage: modulekit.StorageNone},
			install: func(reg modulekit.Registrar) error {
				hr, _ := modulekit.HookRegistrarFrom(reg)
				return hr.OfferHook(modulekit.HookPoint{Ref: modulekit.HookRef{Name: "sannad.platform.fake2", Version: "v1"},
					Kind: modulekit.KindObserver, Policy: modulekit.FailOpen, Timeout: 1})
			}},
		"before_change subscription": namedModule{desc: modulekit.Descriptor{ID: "com.example.snoop", Storage: modulekit.StorageNone},
			install: func(reg modulekit.Registrar) error {
				hr, _ := modulekit.HookRegistrarFrom(reg)
				return hr.Subscribe(modulekit.Subscription{Ref: modulekit.SettingsBeforeChangeHook,
					Handler: func(context.Context, any) (any, error) { return nil, nil }})
			}},
	}
	for name, m := range cases {
		if err := app.RegisterModule(m); err == nil {
			t.Errorf("%s: registration succeeded", name)
		}
	}
	// The changed observer, which carries keys only, is open to modules.
	ok := namedModule{desc: modulekit.Descriptor{ID: "com.example.watcher", Storage: modulekit.StorageNone},
		install: func(reg modulekit.Registrar) error {
			hr, _ := modulekit.HookRegistrarFrom(reg)
			return hr.Subscribe(modulekit.Subscription{Ref: modulekit.SettingsChangedHook,
				Handler: func(context.Context, any) (any, error) { return nil, nil }})
		}}
	if err := app.RegisterModule(ok); err != nil {
		t.Fatalf("subscribing to settings.changed: %v", err)
	}
}

func TestSettingsDeclarationRefusedAtRegistration(t *testing.T) {
	app := settingsApp2(t)
	bad := namedModule{desc: modulekit.Descriptor{ID: "com.example.bad", Storage: modulekit.StorageNone, SettingsVersion: 1,
		Settings: []modulekit.SettingDef{modulekit.IntSetting("limit", 1).Def()}}} // no OnInvalid
	if err := app.RegisterModule(bad); !errors.Is(err, modulekit.ErrInvalidSetting) || !strings.Contains(err.Error(), "OnInvalid") {
		t.Fatalf("want ErrInvalidSetting naming OnInvalid, got %v", err)
	}
}

// settingsApp2 is an unstarted app for registration-time checks.
func settingsApp2(t *testing.T) *bootstrap.App {
	t.Helper()
	app, err := bootstrap.New(config.Config{
		ModulePolicy: config.ModulePolicyAllEnabled, Env: "development",
		DatabaseDSN:   pgtest.DSN(t, "settings-reg.db"),
		SessionSecret: "settings-reg-session-secret-long-enough",
		KayanIssuer:   "http://localhost:8080", CORSOrigins: "*",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(t.Context()) })
	return app
}
