package store

import (
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
)

// noticeRoutes holds a handler for each connection whose borrower reads its notices
// (routeNotices), keyed by the connection. Every connection a PoolConfig pool opens sends its
// notices to routeNotice, which hands each one to its connection's handler and drops the rest, as
// pgx drops a notice when no OnNotice is set. The connections of a pool share one configuration,
// so a borrower that reads a connection's notices registers that connection here rather than dial
// one of its own, which ConnectionsPerProcess would not count: CleanMeaningVectorPartition reads
// VACUUM (VERBOSE)'s report this way on a connection of the shared pool.
var noticeRoutes sync.Map

// routeNotice is the OnNotice of every connection PoolConfig configures.
func routeNotice(conn *pgconn.PgConn, notice *pgconn.Notice) {
	if handle, ok := noticeRoutes.Load(conn); ok {
		handle.(func(*pgconn.Notice))(notice)
	}
}

// routeNotices sends conn's notices to handle until stop is called.
func routeNotices(conn *pgconn.PgConn, handle func(*pgconn.Notice)) (stop func()) {
	noticeRoutes.Store(conn, handle)
	return func() { noticeRoutes.Delete(conn) }
}
