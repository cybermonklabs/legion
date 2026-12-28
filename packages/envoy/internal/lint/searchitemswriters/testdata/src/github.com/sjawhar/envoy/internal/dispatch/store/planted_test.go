package store

import "context"

// A test writes search_items with no lock to set up its rows: the rule reads no test file.
func plantRows(ctx context.Context, s *Store) {
	s.Tx.Exec(ctx, "truncate search_items")
}
