package api

import "context"

// loadMessage reads a message through the queryer it is handed, which the keyed delivery write
// hands the pool, and marks it read there.
func (s *server) loadMessage(ctx context.Context, q queryer, id string) error {
	_ = q.QueryRow(ctx, "select body from messages where id = $1", id) // allowed: a read sent on the pool
	return q.Exec(ctx, "update messages set read_at = now() where id = $1", id)
}
