package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/getkayan/kayan/core/audit"
	"github.com/getkayan/kayan/core/identity"
	"github.com/gofiber/fiber/v2"

	"github.com/sannados/sannad/internal/platform/customfields"
	"github.com/sannados/sannad/pkg/modulekit"
)

// CustomFields returns the custom fields service.
func (app *App) CustomFields() *customfields.Service { return app.customFields }

func newCustomFields(app *App) (*customfields.Service, error) {
	svc := customfields.New(customfields.Config{
		Store:  app.store,
		Tables: app.gormStore,
		Shape:  app.gormStore,
		TTL:    app.Config.SettingsTTL,
		Audit: func(ctx context.Context, e customfields.Event) {
			builder := audit.NewEvent(e.Type).Tenant(e.TenantID).Actor(e.Actor).
				Resource("custom_fields", e.Module+"/"+e.EntityType+"/"+e.Key)
			if e.Err != nil {
				builder = builder.Failure().Message(fmt.Sprintf("refused: %v", e.Err))
			} else {
				// Definitions only, never values. A personal field's backfill
				// is recorded as present (ADR 0010 §5).
				before, _ := json.Marshal(e.Before)
				after, _ := json.Marshal(e.After)
				msg := fmt.Sprintf("rows %d", e.Rows)
				if e.Backfill != "" {
					msg += ", backfill " + e.Backfill
				}
				builder = builder.Success().Message(msg).Change(identity.JSON(before), identity.JSON(after))
			}
			if err := app.Auth.Audit().Log(ctx, builder.Build()); err != nil {
				slog.WarnContext(ctx, "custom fields: audit write failed", "module", e.Module, "err", err)
			}
		},
	})
	app.gormStore.SetExtensionPolicy(svc)
	if err := customfields.Wire(app.Registry, svc); err != nil {
		return nil, err
	}
	return svc, nil
}

func writeCustomFieldsError(ctx *fiber.Ctx, err error) error {
	var ve *customfields.ValueError
	switch {
	case errors.As(err, &ve):
		return ctx.Status(fiber.StatusBadRequest).JSON(map[string]any{
			"error": modulekit.ErrExtensionValue.Error(), "code": "custom_field_value", "problems": ve.ProblemList()})
	case errors.Is(err, customfields.ErrInvalidDefinition):
		return ctx.Status(fiber.StatusBadRequest).JSON(map[string]any{"error": err.Error(), "code": "invalid_definition"})
	case errors.Is(err, customfields.ErrUnknownType), errors.Is(err, customfields.ErrUnknownField):
		return writeError(ctx, fiber.StatusNotFound, err)
	case errors.Is(err, customfields.ErrFieldKeyPending):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{"error": err.Error(), "code": "field_key_pending"})
	case errors.Is(err, customfields.ErrPersonalDataDowngrade):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{"error": err.Error(), "code": "personal_data_downgrade"})
	case errors.Is(err, customfields.ErrTypeChange):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{"error": err.Error(), "code": "type_change"})
	case errors.Is(err, customfields.ErrTooManyFields):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{"error": err.Error(), "code": "too_many_fields"})
	case errors.Is(err, customfields.ErrInvalidTransition):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{"error": err.Error(), "code": "invalid_transition"})
	case errors.Is(err, customfields.ErrConcurrentChange):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{"error": err.Error(), "code": "concurrent_change"})
	default:
		return writeError(ctx, fiber.StatusInternalServerError, err)
	}
}

// requireCustomFieldsWrite checks customfields:write:<module ID> for the
// module in the path.
func (app *App) requireCustomFieldsWrite(ctx *fiber.Ctx) error {
	caller, ok := modulekit.CallerFrom(ctx.UserContext())
	if !ok {
		return writeError(ctx, fiber.StatusUnauthorized, errors.New("missing bearer token"))
	}
	if err := app.Auth.RequirePermission(ctx.UserContext(), caller.Subject, "customfields:write:"+ctx.Params("module")); err != nil {
		return writeError(ctx, fiber.StatusForbidden, err)
	}
	return ctx.Next()
}

func (app *App) handleListCustomFieldTypes(ctx *fiber.Ctx) error {
	views, err := app.customFields.Types(ctx.UserContext())
	if err != nil {
		return writeCustomFieldsError(ctx, err)
	}
	return ctx.JSON(map[string]any{"types": views})
}

func (app *App) handleDescribeCustomFieldType(ctx *fiber.Ctx) error {
	view, err := app.customFields.Type(ctx.UserContext(), ctx.Params("module"), ctx.Params("type"))
	if err != nil {
		return writeCustomFieldsError(ctx, err)
	}
	return ctx.JSON(view)
}

func (app *App) handleCustomFieldStats(ctx *fiber.Ctx) error {
	stats, err := app.customFields.Stats(ctx.UserContext(), ctx.Params("module"), ctx.Params("type"))
	if err != nil {
		return writeCustomFieldsError(ctx, err)
	}
	return ctx.JSON(map[string]any{"fields": stats})
}

func (app *App) handleCustomFieldMissing(ctx *fiber.Ctx) error {
	limit, _ := strconv.Atoi(ctx.Query("limit"))
	page, err := app.customFields.Missing(ctx.UserContext(), ctx.Params("module"), ctx.Params("type"),
		ctx.Params("key"), ctx.Query("after"), limit)
	if err != nil {
		return writeCustomFieldsError(ctx, err)
	}
	return ctx.JSON(page)
}

func (app *App) handlePutCustomField(ctx *fiber.Ctx) error {
	var in customfields.FieldInput
	if err := json.Unmarshal(ctx.Body(), &in); err != nil {
		return writeError(ctx, fiber.StatusBadRequest, errors.New("body must be a field definition object"))
	}
	result, err := app.customFields.Put(ctx.UserContext(), actorOf(ctx), ctx.Params("module"), ctx.Params("type"), ctx.Params("key"), in)
	if err != nil {
		return writeCustomFieldsError(ctx, err)
	}
	status := fiber.StatusOK
	if result.Created {
		status = fiber.StatusCreated
	}
	return ctx.Status(status).JSON(result)
}

func (app *App) handleDeleteCustomField(ctx *fiber.Ctx) error {
	field, err := app.customFields.Delete(ctx.UserContext(), actorOf(ctx), ctx.Params("module"), ctx.Params("type"), ctx.Params("key"))
	if err != nil {
		return writeCustomFieldsError(ctx, err)
	}
	return ctx.JSON(field)
}

func (app *App) handleRestoreCustomField(ctx *fiber.Ctx) error {
	field, err := app.customFields.Restore(ctx.UserContext(), actorOf(ctx), ctx.Params("module"), ctx.Params("type"), ctx.Params("key"))
	if err != nil {
		return writeCustomFieldsError(ctx, err)
	}
	return ctx.JSON(field)
}

func (app *App) handlePurgeCustomField(ctx *fiber.Ctx) error {
	result, err := app.customFields.Purge(ctx.UserContext(), actorOf(ctx), ctx.Params("module"), ctx.Params("type"), ctx.Params("key"))
	if err != nil {
		return writeCustomFieldsError(ctx, err)
	}
	return ctx.JSON(result)
}
