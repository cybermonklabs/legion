package api

import "context"

// writeNearCopyCheck writes a check through the queryer it is handed, which every keyed path
// hands a transaction.
func (s *server) writeNearCopyCheck(ctx context.Context, q queryer, id string) error {
	return q.Exec(ctx, "insert into near_copy_checks (id) values ($1)", id) // allowed: every keyed path hands it a transaction
}

// writeNearCopyCheckApart writes the check in a transaction of its own.
func (s *server) writeNearCopyCheckApart(ctx context.Context, id string) error {
	tx, _ := s.pool.Begin(ctx)
	return s.writeNearCopyCheck(ctx, tx, id)
}
