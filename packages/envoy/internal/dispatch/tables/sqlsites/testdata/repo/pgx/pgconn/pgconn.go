package pgconn

import "context"

type MultiResultReader struct{}
type ResultReader struct{}

type PgConn struct{}

func (*PgConn) Exec(ctx context.Context, sql string) *MultiResultReader { return nil }

func (*PgConn) ExecParams(ctx context.Context, sql string, paramValues [][]byte, paramOIDs []uint32, paramFormats, resultFormats []int16) *ResultReader {
	return nil
}
