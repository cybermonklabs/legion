package pgconn

import "github.com/jackc/pgx/v5/pgproto3"

type PgConn struct{}

type Batch struct{}

func (*PgConn) ExecPrepared(statement string) {}

func (*PgConn) ExecBatch(batch *Batch) {}

func (*PgConn) Frontend() *pgproto3.Frontend {
	return &pgproto3.Frontend{}
}

func (*Batch) ExecPrepared(statement string) {}
