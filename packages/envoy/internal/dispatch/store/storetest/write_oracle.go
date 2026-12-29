package storetest

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

// writeOracleMark opens the oracle's statement. SentStatements leaves out what it opens, so a test
// that counts what the code sends counts the same under the oracle.
const writeOracleMark = "/* dispatch write oracle */"

var tablesWritten = func() string {
	bookkeeping := sqlclass.BookkeepingTables()
	return writeOracleMark + `
	select c.relname::text from pg_locks l join pg_class c on c.oid = l.relation
	where txid_current_if_assigned() is not null and l.pid = pg_backend_pid() and l.granted
	  and l.locktype = 'relation' and l.mode = 'RowExclusiveLock' and c.relkind in ('r', 'p')
	  and c.relname::text not in ('` + strings.Join(bookkeeping[:], "', '") + `')
	order by c.relname`
}()

// writeOracle holds the record of each transaction that a Pool commits to the locks that Postgres
// gave it. A miss is a commit whose record holds no write and whose transaction wrote a table.
type writeOracle struct {
	out             io.Writer
	mu              sync.Mutex
	checked, misses int
}

var oracle *writeOracle

// UnderWriteOracle runs the tests of a package under the write oracle, unless
// DISPATCH_TEST_WRITE_ORACLE is off, and answers their exit code, or 1 where the oracle found a
// miss. Main and Run do this; a TestMain that calls neither calls it itself.
func UnderWriteOracle(run func() int) int {
	if os.Getenv("DISPATCH_TEST_WRITE_ORACLE") == "off" {
		return run()
	}
	oracle = &writeOracle{out: os.Stderr}
	store.SetWriteOracleForTest(oracle.check)
	return oracle.exitCode(run())
}

// WithoutWriteOracle turns the write oracle off until t ends, for a test that times a commit. The
// process has one oracle, so such a test runs beside no other.
func WithoutWriteOracle(t testing.TB) {
	store.SetWriteOracleForTest(nil)
	if oracle != nil {
		t.Cleanup(func() { store.SetWriteOracleForTest(oracle.check) })
	}
}

func (o *writeOracle) check(ctx context.Context, conn *pgx.Conn, recorded bool, statements []store.RecordedStatement) error {
	pg := conn.PgConn()
	if ctx.Err() != nil || pg.TxStatus() != 'T' {
		return nil
	}
	var tables []string
	if !recorded {
		results, err := pg.Exec(ctx, tablesWritten).ReadAll()
		if ctx.Err() != nil || pg.IsClosed() {
			return nil
		}
		if err != nil {
			return fmt.Errorf("write oracle: %w", err)
		}
		for _, row := range results[0].Rows {
			tables = append(tables, string(row[0]))
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.checked++
	if len(tables) == 0 {
		return nil
	}
	o.misses++
	fmt.Fprintf(o.out, "write oracle: a transaction wrote %q, and its record holds no write. It sent:\n", tables)
	for _, statement := range statements {
		fmt.Fprintf(o.out, "  %v %q\n", statement.Class, statement.SQL)
	}
	return nil
}

func (o *writeOracle) exitCode(tests int) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	fmt.Fprintf(o.out, "write oracle: %d commits checked, %d misses\n", o.checked, o.misses)
	if tests == 0 && o.misses != 0 {
		return 1
	}
	return tests
}
