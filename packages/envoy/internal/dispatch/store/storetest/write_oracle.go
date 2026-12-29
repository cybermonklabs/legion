package storetest

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

const unrecordedWrites = `
	select c.relname::text from pg_locks l join pg_class c on c.oid = l.relation
	where txid_current_if_assigned() is not null and l.pid = pg_backend_pid() and l.granted
	  and l.locktype = 'relation' and l.mode = 'RowExclusiveLock' and c.relkind in ('r', 'p')
	  and c.relname::text <> all ($1::text[])
	order by c.relname`

func init() {
	if os.Getenv("DISPATCH_TEST_WRITE_ORACLE") == "on" {
		store.SetWriteOracleForTest(refuseUnrecordedWrite)
	}
}

func refuseUnrecordedWrite(ctx context.Context, conn *pgx.Conn, recorded bool) error {
	pg := conn.PgConn()
	if recorded || ctx.Err() != nil || pg.TxStatus() != 'T' {
		return nil
	}
	bookkeeping := sqlclass.BookkeepingTables()
	rows := pg.ExecParams(ctx, unrecordedWrites, [][]byte{[]byte("{" + strings.Join(bookkeeping[:], ",") + "}")}, nil, nil, nil)
	var wrote []string
	for rows.NextRow() {
		wrote = append(wrote, string(rows.Values()[0]))
	}
	if _, err := rows.Close(); err != nil {
		return fmt.Errorf("write oracle: %w", err)
	}
	if len(wrote) == 0 {
		return nil
	}
	err := fmt.Errorf("write oracle: a transaction wrote %v, and its record holds no write", wrote)
	fmt.Fprintln(os.Stderr, err)
	return err
}
