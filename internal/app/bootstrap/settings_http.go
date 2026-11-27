package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/getkayan/kayan/core/audit"
	"github.com/getkayan/kayan/core/identity"
	"github.com/gofiber/fiber/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/sannados/sannad/internal/kernel/events"
	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/platform/settings"
	"github.com/sannados/sannad/pkg/modulekit"
)

// settingsInvalid is the number of tenants whose stored value for a module's
// key no longer satisfies the current definition, as of the last
// registration walk (ADR 0009 §5).
var settingsInvalid = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "sannad_settings_invalid",
	Help: "Tenants holding a stored setting value that is invalid under the module's current definition.",
}, []string{"module", "key"})

// Settings returns the settings service.
func (app *App) Settings() *settings.Service { return app.settings }

func newSettings(app *App) (*settings.Service, error) {
	settings.SetEventSubject(func(ctx context.Context) (string, error) {
		return events.Subject(ctx, "platform.settings.changed")
	})
	svc := settings.New(settings.Config{
		Store:     app.store,
		Hooks:     app.Registry,
		Publisher: app.Registry.PublisherFor(modulekit.PlatformModuleID),
		TTL:       app.Config.SettingsTTL,
		Report: func(moduleID, key string, tenants int) {
			settingsInvalid.WithLabelValues(moduleID, key).Set(float64(tenants))
		},
		Audit: func(ctx context.Context, e settings.Event) {
			builder := audit.NewEvent(e.Type).Tenant(e.TenantID).Actor(e.Actor).Resource("module_settings", e.Module)
			switch {
			case e.Err != nil:
				builder = builder.Failure().Message(fmt.Sprintf("%v refused: %v", e.Keys, e.Err))
			case e.Type == "settings.invalidated":
				builder = builder.Success().Message(fmt.Sprintf("stored values invalid under the current definition: %v", e.Keys))
			default:
				before, _ := json.Marshal(e.Before)
				after, _ := json.Marshal(e.After)
				builder = builder.Success().Message(fmt.Sprintf("%v", e.Keys)).Change(identity.JSON(before), identity.JSON(after))
			}
			if err := app.Auth.Audit().Log(ctx, builder.Build()); err != nil {
				slog.WarnContext(ctx, "settings: audit write failed", "module", e.Module, "err", err)
			}
		},
	})
	if err := settings.Wire(app.Registry, svc); err != nil {
		return nil, err
	}
	return svc, nil
}

func writeSettingsError(ctx *fiber.Ctx, err error) error {
	var ve *settings.ValueError
	var rejected *hooks.RejectedError
	switch {
	case errors.As(err, &ve):
		return ctx.Status(fiber.StatusBadRequest).JSON(map[string]any{
			"error": modulekit.ErrSettingValue.Error(), "code": "setting_value", "problems": ve.Problems})
	case errors.As(err, &rejected):
		return ctx.Status(fiber.StatusUnprocessableEntity).JSON(map[string]any{
			"error": err.Error(), "code": "setting_rejected", "rejections": rejected.Rejections})
	case errors.Is(err, modulekit.ErrUnknownSetting), errors.Is(err, settings.ErrUnknownModule):
		return writeError(ctx, fiber.StatusNotFound, err)
	case errors.Is(err, settings.ErrConcurrentChange):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{"error": err.Error(), "code": "concurrent_change"})
	default:
		return writeError(ctx, fiber.StatusInternalServerError, err)
	}
}

// requireSettingsWrite checks settings:write:<module ID> for the module in the
// path. Not requirePermission: the permission depends on the request.
func (app *App) requireSettingsWrite(ctx *fiber.Ctx) error {
	caller, ok := modulekit.CallerFrom(ctx.UserContext())
	if !ok {
		return writeError(ctx, fiber.StatusUnauthorized, errors.New("missing bearer token"))
	}
	if err := app.Auth.RequirePermission(ctx.UserContext(), caller.Subject, "settings:write:"+ctx.Params("module")); err != nil {
		return writeError(ctx, fiber.StatusForbidden, err)
	}
	return ctx.Next()
}

func (app *App) handleDescribeSettings(ctx *fiber.Ctx) error {
	views, err := app.settings.Describe(ctx.UserContext())
	if err != nil {
		return writeSettingsError(ctx, err)
	}
	return ctx.JSON(map[string]any{"modules": views})
}

func (app *App) handleDescribeModuleSettings(ctx *fiber.Ctx) error {
	view, err := app.settings.DescribeModule(ctx.UserContext(), ctx.Params("module"))
	if err != nil {
		return writeSettingsError(ctx, err)
	}
	return ctx.JSON(view)
}

type settingsWritePayload struct {
	Values map[string]json.RawMessage `json:"values"`
}

func (app *App) handleWriteSettings(ctx *fiber.Ctx) error {
	var body settingsWritePayload
	if err := json.Unmarshal(ctx.Body(), &body); err != nil || len(body.Values) == 0 {
		return writeError(ctx, fiber.StatusBadRequest, errors.New(`body must be {"values": {"key": value, ...}} with at least one key`))
	}
	change, err := app.settings.Write(ctx.UserContext(), actorOf(ctx), ctx.Params("module"), body.Values)
	if err != nil {
		return writeSettingsError(ctx, err)
	}
	return ctx.JSON(change)
}

func (app *App) handleResetSetting(ctx *fiber.Ctx) error {
	change, err := app.settings.Reset(ctx.UserContext(), actorOf(ctx), ctx.Params("module"), ctx.Params("key"))
	if err != nil {
		return writeSettingsError(ctx, err)
	}
	return ctx.JSON(change)
}
