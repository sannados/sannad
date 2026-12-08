package sannad_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/getkayan/kayan/core/tenant"
	sannad "github.com/sannados/sannad"
	"github.com/sannados/sannad/pkg/modulekit"
)

var (
	kindsSetting = modulekit.StringListSetting("unit_kinds", nil, modulekit.Describe("Unit kinds."), modulekit.OnInvalid(modulekit.SettingUseDefault))
	kindsRef     = modulekit.CapabilityRef{Name: "provisioning.kinds.read", Version: "v1"}
)

// kindsModule reads its unit_kinds setting through a capability.
type kindsModule struct{ settings modulekit.Settings }

func (m *kindsModule) Descriptor() modulekit.Descriptor {
	return modulekit.Descriptor{
		ID: "com.example.kinds", Kind: "embedded", Storage: modulekit.StorageNone,
		Provides:        []modulekit.CapabilityRef{kindsRef},
		Settings:        []modulekit.SettingDef{kindsSetting.Def()},
		SettingsVersion: 1,
	}
}

func (m *kindsModule) Install(reg modulekit.Registrar) error {
	s, err := modulekit.SettingsFrom(reg)
	if err != nil {
		return err
	}
	m.settings = s
	return modulekit.HandleTyped(reg, kindsRef, func(ctx context.Context, _ struct{}) ([]string, error) {
		return kindsSetting.Get(ctx, m.settings)
	})
}
func (m *kindsModule) Start(context.Context) error { return nil }
func (m *kindsModule) Stop(context.Context) error  { return nil }

// Provisioning code sets a tenant's settings; the module reads them for that
// tenant only, and invalid or undeclared values are refused.
func TestPublicAppSetSettings(t *testing.T) {
	app, err := sannad.New(testConfig(t))
	if err != nil {
		t.Fatalf("sannad.New: %v", err)
	}
	defer func() { _ = app.Shutdown(context.Background()) }()
	if err := app.RegisterModule(&kindsModule{}); err != nil {
		t.Fatalf("RegisterModule: %v", err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	want := []string{"faculty", "department"}
	if err := app.SetSettings(t.Context(), "uni", "com.example.kinds", map[string]any{"unit_kinds": want}); err != nil {
		t.Fatalf("SetSettings: %v", err)
	}
	read := func(tenantID string) []string {
		t.Helper()
		got, err := modulekit.CallTyped[struct{}, []string](tenant.WithTenantID(t.Context(), tenantID), app, kindsRef, struct{}{})
		if err != nil {
			t.Fatalf("read %s: %v", tenantID, err)
		}
		return got
	}
	if got := read("uni"); !slices.Equal(got, want) {
		t.Errorf("uni unit_kinds = %v, want %v", got, want)
	}
	if got := read("shop"); len(got) != 0 {
		t.Errorf("shop unit_kinds = %v, want the default (none): settings leaked across tenants", got)
	}

	err = app.SetSettings(t.Context(), "uni", "com.example.kinds", map[string]any{"unit_kinds": 7})
	if !errors.Is(err, modulekit.ErrSettingValue) {
		t.Errorf("wrong type: err = %v, want ErrSettingValue", err)
	}
	err = app.SetSettings(t.Context(), "uni", "com.example.kinds", map[string]any{"nope": true})
	if !errors.Is(err, modulekit.ErrUnknownSetting) {
		t.Errorf("unknown key: err = %v, want ErrUnknownSetting", err)
	}
}
