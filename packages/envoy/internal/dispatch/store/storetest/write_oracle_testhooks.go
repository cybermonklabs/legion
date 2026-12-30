//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

var tablesWritten = func() string {
	bookkeeping := sqlclass.BookkeepingTables()
	return writeOracleMark + `
	select c.relname::text from pg_locks l join pg_class c on c.oid = l.relation
	where txid_current_if_assigned() is not null and l.pid = pg_backend_pid() and l.granted
	  and l.locktype = 'relation' and l.mode = 'RowExclusiveLock' and c.relkind in ('r', 'p')
	  and c.relname::text not in ('` + strings.Join(bookkeeping[:], "', '") + `')
	order by c.relname`
}()

// queueTablesLock takes the lock of a write before the store of embeddings knows which of its rows are
// free. Where other transactions hold the owner of each, that transaction writes nothing and commits.
const queueTablesLock = `lock table embeddings, embedding_queue in row exclusive mode`

var queueLockedTables = []string{"embeddings", "embedding_queue"}

// besideQueueTablesLock is every other text of that transaction where it writes nothing. None writes a
// table, so a transaction of these alone holds the lock and no write. The first is the begin's.
var besideQueueTablesLock = []string{
	"",
	`select holder = $2 and expires_at > clock_timestamp() from duty_holds where name = $1`,
	store.SaveStatementTimeout,
	store.LiftDefaultStatementTimeout,
	store.RestoreStatementTimeout,
	`lock table issues, artifacts, artifact_versions in access share mode`,
	`select locked_key from public.owner_lock('try'::pg_catalog.text, $1::pg_catalog.int4, $2::pg_catalog.text[], 0::pg_catalog.float8, 0::pg_catalog.float8) as owner_lock`,
	"select marking and activated_at is not null\n\t\tfrom search_upkeep_state where id for share",
	`select holder = $2 and expires_at > clock_timestamp() from duty_holds where name = $1 for share`,
}

func onlyLockedQueueTables(tables []string, statements []store.RecordedStatement) bool {
	locked := false
	for _, statement := range statements {
		if statement.SQL == queueTablesLock {
			locked = true
		} else if !slices.Contains(besideQueueTablesLock, statement.SQL) {
			return false
		}
	}
	return locked && !slices.ContainsFunc(tables, func(table string) bool {
		return !slices.Contains(queueLockedTables, table)
	})
}

type writeOracle struct {
	out             io.Writer
	mu              sync.Mutex
	checked, misses int
}

// UnderWriteOracle runs the tests of a package under the write oracle, unless
// DISPATCH_TEST_WRITE_ORACLE is off, and answers their exit code, or 1 where the oracle found a
// miss. Main and Run do this; a TestMain that calls neither calls it itself. A build without
// testhooks has no oracle.
func UnderWriteOracle(run func() int) int {
	if os.Getenv("DISPATCH_TEST_WRITE_ORACLE") == "off" {
		return run()
	}
	oracle := &writeOracle{out: os.Stderr}
	store.SetWriteOracleForTest(oracle.check)
	return oracle.exitCode(run())
}

// WithoutWriteOracle turns the write oracle off until t ends, for a test that times a commit. The
// process has one oracle, so such a test runs beside no other.
func WithoutWriteOracle(t testing.TB) { t.Cleanup(store.SetWriteOracleForTest(nil)) }

func (o *writeOracle) check(ctx context.Context, conn *pgx.Conn, recorded bool, statements []store.RecordedStatement) error {
	pg := conn.PgConn()
	if ctx.Err() != nil || pg.TxStatus() != 'T' {
		return nil
	}
	var tables []string
	if !recorded {
		results, err := pg.Exec(ctx, tablesWritten).ReadAll()
		if pg.IsClosed() {
			return err
		}
		if ctx.Err() != nil {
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
	if len(tables) == 0 || onlyLockedQueueTables(tables, statements) {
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
