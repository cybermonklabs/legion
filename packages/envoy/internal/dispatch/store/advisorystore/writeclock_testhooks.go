//go:build testhooks

package advisorystore

import "github.com/jackc/pgx/v5"

// HasWriteClockForTest reports whether conn's transport carries the registry's write clock, which
// times each batched take (TraceConn), for a test of the wrappers a pool composes around it.
func HasWriteClockForTest(conn *pgx.Conn) bool {
	return writeClockOf(conn.PgConn().Conn()) != nil
}
