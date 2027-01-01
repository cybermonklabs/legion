package store

import "github.com/jackc/pgx/v5/pgconn"

const indexBuildErrorObserver = "dispatch/index-build-error"

func observeIndexBuildErrors(config *pgconn.Config) {
	next := config.OnPgError
	config.OnPgError = func(conn *pgconn.PgConn, failure *pgconn.PgError) bool {
		if observe, ok := conn.CustomData()[indexBuildErrorObserver].(func(error)); ok {
			observe(failure)
		}
		return next == nil || next(conn, failure)
	}
}
