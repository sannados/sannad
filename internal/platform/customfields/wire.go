package customfields

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sannados/sannad/internal/kernel/policy"
	"github.com/sannados/sannad/internal/kernel/registry"
	"github.com/sannados/sannad/pkg/modulekit"
)

// PlatformRegistry is the registry surface Wire needs.
type PlatformRegistry interface {
	SetCustomFieldsProvider(func(moduleID string) modulekit.CustomFields)
	SetPayloadFilter(registry.PayloadFilter)
	RegisterPlatformCapability(ref modulekit.CapabilityRef, handler modulekit.Handler) error
}

// Wire connects the service to the registry: module handles, the event and
// hook payload filter, and the validator capability for callers without a
// handle (ADR 0010 §9).
func Wire(reg PlatformRegistry, svc *Service) error {
	reg.SetCustomFieldsProvider(svc.Handle)
	reg.SetPayloadFilter(svc)
	return reg.RegisterPlatformCapability(modulekit.CustomFieldsValidator, svc.ValidatorHandler)
}

// ValidatorHandler serves modulekit.CustomFieldsValidator. It answers a
// calling module, in the caller's tenant, with problems by key and rule.
func (s *Service) ValidatorHandler(ctx context.Context, request any) (any, error) {
	if caller := policy.ModuleFrom(ctx); caller == "" || caller == modulekit.PlatformModuleID {
		return nil, fmt.Errorf("%w: the custom fields validator answers only a calling module", modulekit.ErrForbidden)
	}
	var req modulekit.CustomFieldsValidateRequest
	switch r := request.(type) {
	case modulekit.CustomFieldsValidateRequest:
		req = r
	case *modulekit.CustomFieldsValidateRequest:
		req = *r
	case modulekit.RawPayload:
		if err := json.Unmarshal(r, &req); err != nil {
			return nil, fmt.Errorf("%w: %v", modulekit.ErrTypeMismatch, err)
		}
	default:
		return nil, fmt.Errorf("%w: custom fields validator got %T", modulekit.ErrTypeMismatch, request)
	}
	err := s.Handle(req.Module).Validate(ctx, req.EntityType, req.Stored, req.Next)
	var ve *ValueError
	switch {
	case err == nil:
		return modulekit.CustomFieldsValidateResponse{Problems: []string{}}, nil
	case errors.As(err, &ve):
		return modulekit.CustomFieldsValidateResponse{Problems: ve.ProblemList()}, nil
	default:
		return nil, err
	}
}
