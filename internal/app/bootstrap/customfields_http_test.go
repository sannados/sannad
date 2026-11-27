package bootstrap_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/getkayan/kayan/core/tenant"

	"io/fs"

	"github.com/sannados/sannad/internal/app/bootstrap"
	"github.com/sannados/sannad/internal/platform/customfields"
	"github.com/sannados/sannad/internal/testsupport/pgtest"
	"github.com/sannados/sannad/pkg/config"
	"github.com/sannados/sannad/pkg/modulekit"
)

const rosterID = "com.example.roster"

// Student is an Extensible fixture entity on the kernel store.
type Student struct {
	TenantID   string `gorm:"primaryKey"`
	ID         string `gorm:"primaryKey"`
	Name       string
	Extensions modulekit.Extensions
}

func (s *Student) GetTenantID() string   { return s.TenantID }
func (s *Student) SetTenantID(id string) { s.TenantID = id }
func (Student) TableName() string        { return "roster_students" }
func (Student) EntityType() string       { return "student" }

// Stranded carries Extensions without being Extensible: its fields can never
// be resolved.
type Stranded struct {
	Extensions modulekit.Extensions
}

var (
	rosterValidateRef = modulekit.CapabilityRef{Name: "fixture.roster.validate", Version: "v1"}
	rosterObserved    = modulekit.HookRef{Name: "fixture.roster.enrolled", Version: "v1"}
	rosterTransform   = modulekit.HookRef{Name: "fixture.roster.shape", Version: "v1"}
	rosterStranded    = modulekit.HookRef{Name: "fixture.roster.stranded", Version: "v1"}
)

type rosterModule struct {
	caller modulekit.Caller
}

func (m *rosterModule) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{ID: rosterID, Storage: modulekit.StorageKernel,
		Provides: []modulekit.CapabilityRef{rosterValidateRef},
		Extends:  []modulekit.ExtensibleType{{Name: "student", Description: "An enrolled student", MaxFields: 10}},
		Offers: []modulekit.HookPoint{
			{Ref: rosterObserved, Kind: modulekit.KindObserver, Policy: modulekit.FailOpen, Timeout: time.Second},
			{Ref: rosterTransform, Kind: modulekit.KindTransformer, Policy: modulekit.FailClosed, Timeout: time.Second},
			{Ref: rosterStranded, Kind: modulekit.KindObserver, Policy: modulekit.FailOpen, Timeout: time.Second},
		}}
}

func (m *rosterModule) ScopedModels() []modulekit.TenantAware {
	return []modulekit.TenantAware{&Student{}}
}

func (m *rosterModule) Migrations() (fs.FS, error) {
	return fstest.MapFS{"00001_students.sql": {Data: []byte(`-- +goose Up
CREATE TABLE roster_students (
    tenant_id TEXT NOT NULL, id TEXT NOT NULL, name TEXT NOT NULL DEFAULT '',
    extensions TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (tenant_id, id));
-- +goose Down
DROP TABLE roster_students;
`)}}, nil
}

func (m *rosterModule) Install(reg modulekit.Registrar) error {
	return reg.RegisterCapability(rosterValidateRef, func(ctx context.Context, req any) (any, error) {
		return modulekit.CallTyped[modulekit.CustomFieldsValidateRequest, modulekit.CustomFieldsValidateResponse](
			ctx, m.caller, modulekit.CustomFieldsValidator, req.(modulekit.CustomFieldsValidateRequest))
	})
}
func (m *rosterModule) Start(context.Context) error { return nil }
func (m *rosterModule) Stop(context.Context) error  { return nil }

// watcherModule observes the roster's enrolled point.
type watcherModule struct {
	mu   sync.Mutex
	seen modulekit.Extensions
}

func (w *watcherModule) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{ID: "com.example.watcher", Storage: modulekit.StorageNone}
}

func (w *watcherModule) Install(reg modulekit.Registrar) error {
	hr, _ := modulekit.HookRegistrarFrom(reg)
	return hr.Subscribe(modulekit.Subscription{Ref: rosterObserved, Handler: func(_ context.Context, v any) (any, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.seen = v.(Student).Extensions
		return nil, nil
	}})
}
func (w *watcherModule) Start(context.Context) error { return nil }
func (w *watcherModule) Stop(context.Context) error  { return nil }

type recordingSink struct {
	mu       sync.Mutex
	payloads []any
}

func (s *recordingSink) Publish(_ context.Context, _ string, payload any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payloads = append(s.payloads, payload)
	return nil
}

var testWatcher *watcherModule

func rosterApp(t *testing.T) (*bootstrap.App, *recordingSink) {
	t.Helper()
	app, err := bootstrap.New(config.Config{
		ModulePolicy: config.ModulePolicyAllEnabled, Env: "development",
		DatabaseDSN:         pgtest.DSN(t, "customfields-http.db"),
		SessionSecret:       "customfields-http-session-secret-long",
		KayanIssuer:         "http://localhost:8080",
		CORSOrigins:         "*",
		TenantSelfProvision: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown(t.Context()) })
	sink := &recordingSink{}
	app.Registry.SetEventSink(sink)
	if err := app.RegisterModule(&rosterModule{caller: app.Bus}); err != nil {
		t.Fatal(err)
	}
	testWatcher = &watcherModule{}
	if err := app.RegisterModule(testWatcher); err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return app, sink
}

func field(typ string, personal bool, extra map[string]any) map[string]any {
	body := map[string]any{"type": typ, "label": map[string]string{"en": "F", "ar": "ح"}, "personal_data": personal}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

func TestCustomFieldsAdminSurfaceAndPermissions(t *testing.T) {
	app, _ := rosterApp(t)
	owner := registerAndLogin(t, app, "acme", "owner@acme.example", "StrongPass1234!")
	member := registerAndLogin(t, app, "acme", "member@acme.example", "StrongPass1234!")
	base := "/api/v1/custom-fields/" + rosterID + "/student"

	if resp := authed2(t, app, http.MethodPut, base+"/fields/national_id", member, field("string", true, nil)); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member defining a field: %d, want 403", resp.StatusCode)
	}
	if resp := authed2(t, app, http.MethodPut, base+"/fields/national_id", owner, field("string", true, map[string]any{"in_events": false})); resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %v", resp.StatusCode, decodeMap(t, resp))
	}
	if resp := authed2(t, app, http.MethodPut, base+"/fields/nickname", owner, map[string]any{"type": "string", "label": map[string]string{"en": "x"}}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("personal_data undeclared: %d, want 400", resp.StatusCode)
	}
	if resp := authed2(t, app, http.MethodPut, base+"/fields/national_id", owner, field("string", false, nil)); resp.StatusCode != http.StatusConflict {
		t.Fatalf("personal downgrade: %d, want 409", resp.StatusCode)
	}
	if resp := authed2(t, app, http.MethodGet, base, member, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member reading definitions: %d, want 403", resp.StatusCode)
	}
	view := decodeMap(t, authed2(t, app, http.MethodGet, base, owner, nil))
	if fields := view["fields"].([]any); len(fields) != 1 || view["schema"] == nil {
		t.Fatalf("type view: %v", view)
	}
	if resp := authed2(t, app, http.MethodDelete, base+"/fields/national_id", owner, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp := authed2(t, app, http.MethodPut, base+"/fields/national_id", owner, field("string", true, nil)); resp.StatusCode != http.StatusConflict {
		t.Fatalf("reuse before purge: %d, want 409", resp.StatusCode)
	} else if body := decodeMap(t, resp); body["code"] != "field_key_pending" {
		t.Fatalf("reuse body: %v", body)
	}
	resp := authed2(t, app, http.MethodPost, base+"/fields/national_id/purge", owner, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("purge: %d", resp.StatusCode)
	}
	if body := decodeMap(t, resp); body["freed"] != false || body["free_after"] == nil {
		t.Fatalf("purge inside the quarantine must not free the key: %v", body)
	}
	if resp := authed2(t, app, http.MethodPost, base+"/fields/national_id/restore", owner, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("restore while purging: %d, want 409", resp.StatusCode)
	}
	if resp := authed2(t, app, http.MethodGet, base+"/stats", owner, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("stats: %d", resp.StatusCode)
	}
}

func TestEventsAndHooksAreFilteredAndUnfilterableHooksRefused(t *testing.T) {
	app, sink := rosterApp(t)
	ctx := tenant.WithTenantID(t.Context(), "acme")
	cf := app.CustomFields()

	put := func(key string, personal, inEvents bool) {
		t.Helper()
		if _, err := cf.Put(ctx, "test", rosterID, "student", key, customfields.FieldInput{Type: modulekit.SettingString,
			Label: modulekit.LocalizedText{"en": key}, PersonalData: &personal, InEvents: &inEvents}); err != nil {
			t.Fatal(err)
		}
	}
	put("national_id", true, false)
	put("cohort", false, true)
	student := Student{ID: "s1", Name: "Amal", Extensions: modulekit.FromMap(nil)}
	student.Extensions, _ = modulekit.NewExtensions(map[string]any{"national_id": "29001011234567", "cohort": "2026"})
	if err := app.Store().Create(ctx, &student); err != nil {
		t.Fatal(err)
	}
	original := student.Extensions

	if err := app.Registry.PublisherFor(rosterID).Publish(ctx, "roster.enrolled", &student); err != nil {
		t.Fatal(err)
	}
	got := sink.payloads[len(sink.payloads)-1].(*Student)
	if _, ok, _ := modulekit.Ext[string](got.Extensions, "national_id"); ok {
		t.Fatalf("in_events:false field reached the event: %s", got.Extensions)
	}
	if v, _, _ := modulekit.Ext[string](got.Extensions, "cohort"); v != "2026" {
		t.Fatalf("event lost a field it may carry: %s", got.Extensions)
	}
	if student.Extensions != original {
		t.Fatal("the filter modified the publisher's own value")
	}
	// Relayed by a module that does not declare the type: stripped.
	if err := app.Registry.PublisherFor("com.example.relay").Publish(ctx, "relay", student); err != nil {
		t.Fatal(err)
	}
	if relayed := sink.payloads[len(sink.payloads)-1].(Student); relayed.Extensions != modulekit.NoExtensions {
		t.Fatalf("a relayed entity kept its custom fields: %s", relayed.Extensions)
	}

	if err := app.Registry.Notify(ctx, rosterObserved, student); err != nil {
		t.Fatal(err)
	}
	testWatcher.mu.Lock()
	seen := testWatcher.seen
	testWatcher.mu.Unlock()
	if _, ok, _ := modulekit.Ext[string](seen, "national_id"); ok || seen == "" {
		t.Fatalf("observer saw %q", seen)
	}
	if _, err := app.Registry.Transform(ctx, rosterTransform, student); !errors.Is(err, customfields.ErrUnfilterableHookValue) {
		t.Fatalf("transformer carrying custom fields: want refusal, got %v", err)
	}
	if err := app.Registry.Notify(ctx, rosterStranded, Stranded{Extensions: student.Extensions}); !errors.Is(err, customfields.ErrUnfilterableHookValue) {
		t.Fatalf("stranded Extensions: want refusal, got %v", err)
	}
}

func TestValidatorCapabilityAnswersWithoutValues(t *testing.T) {
	app, _ := rosterApp(t)
	ctx := tenant.WithTenantID(t.Context(), "acme")
	personal := false
	if _, err := app.CustomFields().Put(ctx, "test", rosterID, "student", "credits", customfields.FieldInput{Type: modulekit.SettingInt,
		Label: modulekit.LocalizedText{"en": "c"}, PersonalData: &personal, Constraints: modulekit.SettingConstraints{Max: "40"}}); err != nil {
		t.Fatal(err)
	}
	next, _ := modulekit.NewExtensions(map[string]any{"credits": 977})
	out, err := app.Bus.Call(ctx, rosterValidateRef, modulekit.CustomFieldsValidateRequest{Module: rosterID, EntityType: "student", Next: next})
	if err != nil {
		t.Fatal(err)
	}
	resp := out.(modulekit.CustomFieldsValidateResponse)
	if len(resp.Problems) != 1 || containsAny(resp.Problems[0], "977") {
		t.Fatalf("problems = %v", resp.Problems)
	}
}

func containsAny(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
