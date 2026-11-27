package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"

	"github.com/getkayan/kayan/core/audit"
	"github.com/getkayan/kayan/core/identity"
	"github.com/gofiber/fiber/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/sannados/sannad/internal/kernel/hooks"
	"github.com/sannados/sannad/internal/kernel/registry"
	"github.com/sannados/sannad/internal/platform/modulepolicy"
	"github.com/sannados/sannad/pkg/config"
	"github.com/sannados/sannad/pkg/modulekit"
)

// ErrModulePolicyUndeclared is returned by RegisterModule and Start when the
// application never declared Config.ModulePolicy. There is no default; the
// message names the one line that restores pre-ADR-0008 behaviour.
var ErrModulePolicyUndeclared = errors.New(
	"bootstrap: no module policy declared; add `cfg.ModulePolicy = sannad.ModulePolicyAllEnabled()` " +
		"to keep every installed module enabled for every tenant, or `cfg.ModulePolicy = sannad.ModulePolicyExplicit()` " +
		"to enable modules per tenant (ADR 0008)")

// systemCallsTotal counts capability calls made under a system context, by
// capability, calling module, and whether the audit record was written. Each
// one is a synchronous audit write and a tenant-policy bypass, so its volume
// is what an operator watches before deciding the audit needs batching.
// Labels are bounded: capabilities and module IDs are fixed at registration.
var systemCallsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "sannad_system_calls_total",
	Help: "Capability calls made under a system context, by capability, calling module, and audit result (audited, audit_failed).",
}, []string{"capability", "calling_module", "result"})

func (app *App) requireModulePolicy() error {
	if app.Config.ModulePolicy == "" {
		return ErrModulePolicyUndeclared
	}
	if !app.Config.ModulePolicy.Valid() {
		return fmt.Errorf("%w (got unknown value %q)", ErrModulePolicyUndeclared, app.Config.ModulePolicy)
	}
	return nil
}

// ModulePolicy returns the per-tenant module policy service, for entrypoint
// provisioning code. Every method acts for the tenant in its context.
func (app *App) ModulePolicy() *modulepolicy.Service { return app.modulePolicy }

// policyCatalog adapts the registry to the policy service's view of the
// installed module graph.
type policyCatalog struct{ reg *registry.Registry }

func (c policyCatalog) Modules() []modulekit.Descriptor { return c.reg.Modules() }
func (c policyCatalog) CapabilityOwner(ref modulekit.CapabilityRef) (string, bool) {
	return c.reg.CapabilityOwner(ref)
}
func (c policyCatalog) Subscriptions() []hooks.SubscriptionInfo { return c.reg.Hooks().Subscriptions() }

func newModulePolicy(app *App, cfg config.Config) *modulepolicy.Service {
	svc := modulepolicy.New(app.store, cfg.ModulePolicy, cfg.ModulePolicyTTL, policyCatalog{reg: app.Registry},
		func(ctx context.Context, change modulepolicy.Change) {
			builder := audit.NewEvent("module_policy.changed").
				Tenant(change.TenantID).
				Actor(change.Actor).
				Resource("module_policy", change.TenantID)
			if change.Err != nil {
				builder = builder.Failure().Message(change.Summary + ": refused: " + change.Err.Error())
			} else {
				before, _ := json.Marshal(change.Report.Before)
				after, _ := json.Marshal(change.Report.After)
				builder = builder.Success().Message(change.Summary).
					Change(identity.JSON(before), identity.JSON(after))
			}
			if err := app.Auth.Audit().Log(ctx, builder.Build()); err != nil {
				slog.WarnContext(ctx, "module policy: audit write failed", "tenant", change.TenantID, "err", err)
			}
		})
	app.Registry.SetPolicy(svc, func(ctx context.Context, capability, callingModule string) error {
		actor := callingModule
		if actor == "" {
			actor = "entrypoint"
		}
		event := audit.NewEvent("capability.system_call").
			Actor(actor).
			Resource("capability", capability).
			Message("capability called under system context; tenant module policy not applied").
			Success().
			Build()
		if err := app.Auth.Audit().Log(ctx, event); err != nil {
			// Fail closed: the call is refused by the registry. A policy
			// bypass nobody can review afterwards must not run.
			systemCallsTotal.WithLabelValues(capability, actor, "audit_failed").Inc()
			slog.ErrorContext(ctx, "system call refused: audit write failed", "capability", capability, "module", actor, "err", err)
			return err
		}
		systemCallsTotal.WithLabelValues(capability, actor, "audited").Inc()
		return nil
	})
	return svc
}

func actorOf(ctx *fiber.Ctx) string {
	if caller, ok := modulekit.CallerFrom(ctx.UserContext()); ok {
		return caller.Subject
	}
	return ""
}

func writePolicyError(ctx *fiber.Ctx, err error) error {
	var dep *modulepolicy.DependencyError
	switch {
	case errors.As(err, &dep):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{
			"error": modulepolicy.ErrDependency.Error(), "code": "module_dependency", "violations": dep.Violations})
	case errors.Is(err, modulepolicy.ErrConcurrentChange):
		return ctx.Status(fiber.StatusConflict).JSON(map[string]any{"error": err.Error(), "code": "concurrent_change"})
	case errors.Is(err, modulepolicy.ErrUnknownModule), errors.Is(err, modulepolicy.ErrUnknownSubscription):
		return writeError(ctx, fiber.StatusNotFound, err)
	default:
		return writeError(ctx, fiber.StatusInternalServerError, err)
	}
}

func (app *App) handleDescribeModules(ctx *fiber.Ctx) error {
	view, err := app.modulePolicy.Describe(ctx.UserContext())
	if err != nil {
		return writeError(ctx, fiber.StatusInternalServerError, err)
	}
	return ctx.JSON(view)
}

func (app *App) handleReplaceModulePolicy(ctx *fiber.Ctx) error {
	var desired modulepolicy.State
	if err := json.Unmarshal(ctx.Body(), &desired); err != nil {
		return writeError(ctx, fiber.StatusBadRequest, fmt.Errorf("invalid policy body: %w", err))
	}
	report, err := app.modulePolicy.Replace(ctx.UserContext(), actorOf(ctx), desired)
	if err != nil {
		return writePolicyError(ctx, err)
	}
	return ctx.JSON(report)
}

func (app *App) handleSetModule(enabled bool) fiber.Handler {
	return func(ctx *fiber.Ctx) error {
		report, err := app.modulePolicy.SetModule(ctx.UserContext(), actorOf(ctx), ctx.Params("id"), enabled)
		if err != nil {
			return writePolicyError(ctx, err)
		}
		return ctx.JSON(report)
	}
}

func (app *App) handleSetSubscription(enabled bool) fiber.Handler {
	return func(ctx *fiber.Ctx) error {
		hook, err := url.PathUnescape(ctx.Params("hook"))
		if err != nil {
			return writeError(ctx, fiber.StatusBadRequest, err)
		}
		report, err := app.modulePolicy.SetSubscription(ctx.UserContext(), actorOf(ctx), ctx.Params("id"), hook, enabled)
		if err != nil {
			return writePolicyError(ctx, err)
		}
		return ctx.JSON(report)
	}
}
