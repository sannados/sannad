package modulekit

import (
	"context"
	"errors"
	"fmt"
)

// Ordered, keyset-paged reads (ADR 0011).
//
// Find stays unordered and unbounded. A list a person pages through uses
// FindPage, which pages by a total order (the requested sort fields plus the
// primary key) and hands back an opaque cursor for the next page.
//
// Paged lists should sort by keys that do not change after insert: a cursor
// names the last row by primary key, and the next page continues from that
// row's current position. Sort columns must be NOT NULL, and a fast page needs
// an index on (tenant_id, sort fields..., primary key) in the module's own
// migration.

// MaxPageSize bounds PageRequest.Limit.
const MaxPageSize = 500

// PageRequest asks for one page. OrderBy empty means primary key ascending.
// Limit is required: a page size is the caller's decision.
type PageRequest struct {
	OrderBy []Sort `json:"order_by"`
	Limit   int    `json:"limit"`
	After   Cursor `json:"after"`
}

// Sort orders by one column of the model.
type Sort struct {
	Field string `json:"field"`
	Desc  bool   `json:"desc"`
}

// PageInfo describes the page returned. Next is empty after the last page.
type PageInfo struct {
	Next Cursor `json:"next"`
}

// Cursor is an opaque position: it names the last row of a page by primary
// key and the table and order it was issued for. It carries no row values.
type Cursor string

// Pager is implemented by a Store that supports ordered, paged reads.
type Pager interface {
	FindPage(ctx context.Context, dest any, page PageRequest, conditions ...Condition) (PageInfo, error)
}

// FindPage loads one page of the records matching conditions into dest, a
// pointer to a slice of the model type. It returns ErrPagingUnsupported when
// store does not implement Pager; it never falls back to an unbounded Find.
func FindPage(ctx context.Context, store Store, dest any, page PageRequest, conditions ...Condition) (PageInfo, error) {
	pager, ok := store.(Pager)
	if !ok {
		return PageInfo{}, fmt.Errorf("%w: %T", ErrPagingUnsupported, store)
	}
	return pager.FindPage(ctx, dest, page, conditions...)
}

var (
	// ErrPagingUnsupported is returned by FindPage for a store without paging,
	// or a model it cannot page (a primary key that is not one column besides
	// tenant_id, or one that includes tenant_id under a system context).
	ErrPagingUnsupported = errors.New("modulekit: paging is not supported here")

	// ErrInvalidPage is returned for a malformed PageRequest: a limit outside
	// 1..MaxPageSize, a duplicate sort field, or the primary key not last.
	ErrInvalidPage = errors.New("modulekit: invalid page request")

	// ErrInvalidCursor is returned for a cursor that is malformed, of an
	// unknown version, or issued for another table or order.
	ErrInvalidCursor = errors.New("modulekit: invalid cursor")

	// ErrCursorStale is returned when a cursor's row cannot be resolved: it
	// was deleted, is outside the page's conditions, or is not visible in this
	// tenant. The cases are deliberately alike. Restart from the first page.
	ErrCursorStale = errors.New("modulekit: cursor no longer resolves; restart from the first page")

	// ErrNullSortKey is returned when a sort column is nullable in the
	// database. Keyset pages silently drop NULL rows, so they are refused.
	ErrNullSortKey = errors.New("modulekit: sort column may be NULL")
)
