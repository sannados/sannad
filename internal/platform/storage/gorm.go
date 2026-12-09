// Package storage implements the modulekit.Store interface over GORM.
//
// This is the one adapter Sannad ships (ADR 0006). It is bootstrap-layer code:
// it names GORM, and nothing above it may. A module holds modulekit.Store and
// cannot discover which engine is underneath.
//
// Tenant isolation is not implemented here. It lives in the callbacks
// registered on the connection by internal/platform/tenancy, so it applies to
// every query this adapter issues without the adapter restating it — and so
// that a second adapter cannot forget it. See ADR 0005.
package storage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/sannados/sannad/pkg/modulekit"
	"gorm.io/gorm"
)

// GormStore adapts a *gorm.DB to modulekit.Store.
type GormStore struct {
	db     *gorm.DB
	shared *storeShared
	// inTx marks a handle inside a transaction: its Transact joins the
	// enclosing one, and only the outermost Transact retries.
	inTx bool
}

// compile-time check that *GormStore satisfies the SDK interface.
var _ modulekit.Store = (*GormStore)(nil)

// NewGormStore returns a Store backed by db.
//
// Call this from bootstrap only. The db passed here must already carry the
// tenant isolation callbacks; a raw connection would produce a Store that
// silently crosses tenants.
func NewGormStore(db *gorm.DB) *GormStore {
	return &GormStore{db: db, shared: &storeShared{}}
}

func (s *GormStore) Find(ctx context.Context, dest any, conditions ...modulekit.Condition) error {
	query, err := s.apply(ctx, structType(dest), conditions)
	if err != nil {
		return err
	}
	if err := translateError(query.Find(dest).Error); err != nil {
		return err
	}
	if err := s.filterRead(ctx, dest); err != nil {
		return err
	}
	return s.filterForeignRead(ctx, dest)
}

func (s *GormStore) First(ctx context.Context, dest any, conditions ...modulekit.Condition) error {
	query, err := s.apply(ctx, structType(dest), conditions)
	if err != nil {
		return err
	}
	if err := translateError(query.First(dest).Error); err != nil {
		return err
	}
	if err := s.filterRead(ctx, dest); err != nil {
		return err
	}
	return s.filterForeignRead(ctx, dest)
}

func (s *GormStore) Count(ctx context.Context, model any, conditions ...modulekit.Condition) (int64, error) {
	query, err := s.apply(ctx, structType(model), conditions)
	if err != nil {
		return 0, err
	}
	var n int64
	if err := query.Model(model).Count(&n).Error; err != nil {
		return 0, translateError(err)
	}
	return n, nil
}

func (s *GormStore) Create(ctx context.Context, value any) error {
	if err := s.checkForeignCreate(value); err != nil {
		return err
	}
	utcRecord(value)
	if err := s.checkCreate(ctx, value); err != nil {
		return err
	}
	return translateError(s.db.WithContext(ctx).Create(value).Error)
}

func (s *GormStore) Update(ctx context.Context, model any, changes map[string]any, conditions ...modulekit.Condition) error {
	if len(conditions) == 0 {
		// Same reasoning as Delete: an unconditional update is far more often a
		// forgotten predicate than an intended whole-table rewrite.
		return fmt.Errorf("%w: update", modulekit.ErrUnconditional)
	}
	if err := s.checkForeignUpdate(model, changes); err != nil {
		return err
	}
	changes = utcChanges(changes)
	b, m, extensible, err := s.bindingFor(structType(model))
	if err != nil {
		return err
	}
	if extensible {
		shape, err := s.shapeOf(structType(model))
		if err != nil {
			return err
		}
		if err := checkOneExtensionsKey(shape, changes, m.extColumn); err != nil {
			return err
		}
		changes = normalizeExtensionsKey(changes, m, shape)
		if _, touches := changes[m.extColumn]; touches {
			return s.updateExtensible(ctx, b, m, model, changes, conditions)
		}
	}
	query, err := s.apply(ctx, structType(model), conditions)
	if err != nil {
		return err
	}
	return translateError(query.Model(model).Updates(changes).Error)
}

func (s *GormStore) Delete(ctx context.Context, model any, conditions ...modulekit.Condition) error {
	if len(conditions) == 0 {
		return fmt.Errorf("%w: delete", modulekit.ErrUnconditional)
	}
	query, err := s.apply(ctx, structType(model), conditions)
	if err != nil {
		return err
	}
	return translateError(query.Delete(model).Error)
}

// Transact runs fn inside a transaction over this module's data.
//
// The outermost Transact retries the whole of fn, with backoff, when the
// engine reports transient contention (SQLite busy, a PostgreSQL deadlock or
// serialization failure): fn re-reads what it checks, so a retry is a fresh
// attempt. When contention outlasts the retries, the error wraps
// modulekit.ErrBusy.
//
// GORM joins an existing transaction when Transaction is called on a handle
// that is already transactional, so a nested Transact does not open a second
// one and the outer rollback still covers everything.
func (s *GormStore) Transact(ctx context.Context, fn func(tx modulekit.Store) error) error {
	run := func() error {
		return s.db.WithContext(ctx).Transaction(func(txDB *gorm.DB) error {
			return fn(&GormStore{db: txDB, shared: s.shared, inTx: true})
		})
	}
	if s.inTx {
		return translateError(run())
	}
	err := Retry(ctx, DefaultRetry, run, nil)
	if IsConflict(err) {
		// Contention outlasted the retries. Say so with a sentinel callers
		// act on (retry shortly), not as an internal error.
		return fmt.Errorf("%w: %w", modulekit.ErrBusy, translateError(err))
	}
	return translateError(err)
}

// apply builds a query with the conditions attached. The tenant predicate is
// not added here — the isolation callbacks add it to every statement.
//
// model is the struct type queried, which is how a custom field condition
// (modulekit.ExtField) finds the definitions it is checked against.
func (s *GormStore) apply(ctx context.Context, model reflect.Type, conditions []modulekit.Condition) (*gorm.DB, error) {
	query := s.db.WithContext(ctx)
	for _, condition := range conditions {
		var (
			expr string
			args []any
			err  error
		)
		// Times compare in UTC, as they are written (ADR 0011 §5).
		switch v := condition.Value.(type) {
		case time.Time:
			condition.Value = v.UTC()
		case *time.Time:
			if v != nil {
				condition.Value = v.UTC()
			}
		case []time.Time:
			utc := make([]time.Time, len(v))
			for i, tv := range v {
				utc[i] = tv.UTC()
			}
			condition.Value = utc
		}
		if key, ok := modulekit.ExtFieldKey(condition.Field); ok {
			expr, args, err = s.buildExtCondition(ctx, model, key, condition)
		} else {
			expr, args, err = buildCondition(condition)
		}
		if err != nil {
			return nil, err
		}
		query = query.Where(expr, args...)
	}
	return query, nil
}

// buildCondition renders one Condition as a parameterised fragment.
//
// The column name is interpolated because it is not a bindable parameter, so it
// is validated first: field names come from module code rather than request
// input, but an unvalidated identifier reaching SQL is not a property worth
// relying on module authors to preserve.
func buildCondition(condition modulekit.Condition) (string, []any, error) {
	if err := validateFieldName(condition.Field); err != nil {
		return "", nil, err
	}

	switch condition.Op {
	case modulekit.OpEqual, modulekit.OpNotEqual,
		modulekit.OpGreaterThan, modulekit.OpGreaterEqual,
		modulekit.OpLessThan, modulekit.OpLessEqual,
		modulekit.OpLike:
		return fmt.Sprintf("%s %s ?", condition.Field, condition.Op), []any{condition.Value}, nil
	case modulekit.OpIn:
		return fmt.Sprintf("%s IN ?", condition.Field), []any{condition.Value}, nil
	default:
		return "", nil, fmt.Errorf("%w: %q", modulekit.ErrUnsupportedOperator, condition.Op)
	}
}

// validateFieldName accepts only bare column identifiers: letters, digits, and
// underscores, not starting with a digit. Anything else — a dotted name, a
// function call, an expression — is refused, since the interface deliberately
// does not offer raw SQL.
func validateFieldName(field string) error {
	if field == "" {
		return fmt.Errorf("%w: empty field name", modulekit.ErrUnsupportedOperator)
	}
	for i, r := range field {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if isLetter || r == '_' || (isDigit && i > 0) {
			continue
		}
		return fmt.Errorf("%w: invalid field name %q", modulekit.ErrUnsupportedOperator, field)
	}
	return nil
}

// GormConfig returns the GORM configuration this adapter requires.
//
// TranslateError is not optional: without it a constraint violation arrives as
// the driver's raw message and translateError cannot recognise it, so
// modulekit.Idempotent would treat a duplicate delivery as an unknown failure
// and retry forever. Opening a connection this adapter will wrap means using
// this config.
//
// NowFunc is UTC for the same reason the adapter converts written times
// (ADR 0011 §5): GORM fills CreatedAt and UpdatedAt itself, after the
// adapter's conversion, and its default is local time. On SQLite a local
// offset stored as text orders wrongly across a daylight saving change, and
// created_at is the key paged lists are told to sort by.
func GormConfig() *gorm.Config {
	return &gorm.Config{TranslateError: true, NowFunc: func() time.Time { return time.Now().UTC() }}
}

// translateError maps engine errors onto the SDK's sentinels, so that module
// code tests conditions without importing GORM.
func translateError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return modulekit.ErrNotFound
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		// Recognising this depends on gorm.Config.TranslateError being set when
		// the connection is opened; without it the driver's raw message arrives
		// instead and nothing here matches. TestDuplicateKeyIsTranslated fails
		// if that config is ever dropped.
		return fmt.Errorf("%w: %v", modulekit.ErrDuplicate, err)
	}
	return err
}
