// Package texttrees stands in for the display trees' table, whose StoreModeTrees
// keyedwrite.Allowed names.
package texttrees

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Table is the display trees' table.
type Table struct{ Pool *store.Pool }

// StoreModeTrees stores the reading of a text, keyed by the text itself.
func (t Table) StoreModeTrees(ctx context.Context) {
	_ = t.Pool.Exec(ctx, "insert into text_trees (sum) values ($1) on conflict do nothing") // allowed: keyedwrite.Allowed names Table.StoreModeTrees
}
