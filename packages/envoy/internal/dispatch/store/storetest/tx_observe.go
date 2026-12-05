package storetest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

// InnerConn returns the connection hidden by a store transaction for use by a fixture.
func InnerConn(tx pgx.Tx) *pgx.Conn { return store.InnerConnForTest(tx) }

// CopyFromText copies a fixture in PostgreSQL's text format and records the COPY.
func CopyFromText(ctx context.Context, tx pgx.Tx, source io.Reader, sql string) (pgconn.CommandTag, error) {
	return store.CopyFromTextForTest(ctx, tx, source, sql)
}

// SerializationFailure makes a read in the current attempt return SQLSTATE 40001.
// It uses the conflict hook so the store records the refusal without recording fixture SQL.
func SerializationFailure(ctx context.Context, db interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}) error {
	attempt := store.AttemptFrom(ctx)
	if attempt == nil {
		return errors.New("no write attempt for the failure")
	}
	const statement = "select 21"
	fault := store.ConflictFault{
		SQLState: "40001", Place: store.BeforeStatement,
		Transaction: attempt.WritingTransactions() + 1, Statement: statement,
	}
	if err := attempt.SetConflictFault(fault); err != nil {
		return err
	}
	tx, err := store.SnapshotOn(ctx, db)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, statement)
	return err
}

func hiddenObservation(sql string) bool {
	return strings.HasPrefix(sql, txrecord.OracleComment) || strings.HasPrefix(sql, txrecord.CensusComment)
}

type writeOracle struct {
	checked atomic.Int64
	misses  atomic.Int64
	skipped atomic.Int64
}

// xidRecordings counts the XidTracer measurements recording now (XidTracer.Measure). The oracle's
// statement is a round trip between a transaction's last statement and its COMMIT that no pgx
// tracer sees, so inside a measured xid window it would read as a gap the code made, which the
// rig judges a violation. The oracle checks no commit while one records, and counts
// what it left unchecked.
var xidRecordings atomic.Int32

const oracleSQL = txrecord.OracleComment + `
	select c.relname::text
	from pg_locks l join pg_class c on c.oid = l.relation
	where txid_current_if_assigned() is not null and l.pid = pg_backend_pid()
	  and l.granted and l.locktype = 'relation' and l.mode = 'RowExclusiveLock'
	  and c.relkind in ('r', 'p') and c.relname::text <> all ($1::text[])
	order by c.relname`

var oracleTables = func() []byte {
	bookkeeping := sqlclass.BookkeepingTables()
	return []byte("{" + strings.Join(bookkeeping[:], ",") + "}")
}()

func (o *writeOracle) check(ctx context.Context, tx pgx.Tx, recorded bool, statements []txrecord.Statement) error {
	// An aborted transaction cannot commit. Do not replace its refusal with the oracle's.
	conn := InnerConn(tx).PgConn()
	if ctx.Err() != nil || conn.TxStatus() != 'T' || conn.IsBusy() {
		return nil
	}
	if xidRecordings.Load() > 0 {
		o.skipped.Add(1)
		return nil
	}
	if recorded {
		o.checked.Add(1)
		return nil
	}
	// Read through pgconn so an application tracer does not count the oracle as its work.
	rows := conn.ExecParams(ctx, oracleSQL, [][]byte{oracleTables}, nil, nil, nil)
	var relations []string
	for rows.NextRow() {
		relations = append(relations, string(rows.Values()[0]))
	}
	if _, err := rows.Close(); err != nil {
		if ctx.Err() != nil || conn.IsClosed() {
			return nil // Let COMMIT report the connection's own error.
		}
		return fmt.Errorf("write oracle: %w", err)
	}
	o.checked.Add(1)
	if len(relations) != 0 {
		o.misses.Add(1)
		var msg strings.Builder
		fmt.Fprintf(&msg, "write oracle: transaction did not record a write; RowExclusiveLock on %v\n", relations)
		for _, statement := range statements {
			fmt.Fprintf(&msg, "  %s %q\n", statement.Class, statement.SQL)
		}
		fmt.Fprint(os.Stderr, msg.String())
	}
	return nil
}

// observeTransactions installs the optional test instrumentation before the first pool opens.
// It returns a finisher that reports misses and writes the census after test cleanup.
func observeTransactions() func(int) int {
	var oracle *writeOracle
	if os.Getenv("DISPATCH_TEST_WRITE_ORACLE") != "off" {
		oracle = new(writeOracle)
		store.SetWriteOracleForTest(oracle.check)
	}
	dir := os.Getenv("DISPATCH_TEST_CLASSED_TEXTS")
	var capture *classCensus
	if dir != "" {
		capture = &classCensus{texts: make(map[string][]txrecord.Observation)}
		c := &txrecord.Census{Record: capture.record}
		if os.Getenv("DISPATCH_TEST_CLASSED_OBSERVE") == "1" {
			c.Sample = sampleLocks
			c.SampleSQL = sampleSQL
			c.Failed = capture.failed
		}
		store.SetClassCensusForTest(c)
	}
	return func(code int) int {
		if capture != nil {
			if err := capture.write(dir); err != nil {
				fmt.Fprintf(os.Stderr, "class census: %v\n", err)
				if code == 0 {
					code = 1
				}
			}
			if failures := capture.sampleFailures(); failures != 0 {
				fmt.Fprintf(os.Stderr, "class census: %d statements were not observed because their lock sample failed (each named above)\n", failures)
				if code == 0 {
					code = 1
				}
			}
		}
		if oracle != nil {
			misses := oracle.misses.Load()
			fmt.Printf("write oracle: %d commits checked, %d misses, %d left unchecked during xid measurements\n",
				oracle.checked.Load(), misses, oracle.skipped.Load())
			if misses != 0 && code == 0 {
				code = 1
			}
		}
		return code
	}
}

type classCensus struct {
	mu       sync.Mutex
	texts    map[string][]txrecord.Observation
	failures int
}

// failed reports a statement the census could not observe because its lock sample failed, and
// counts it: the run then fails, so its census is never read as complete.
func (c *classCensus) failed(statement txrecord.Statement, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures++
	fmt.Fprintf(os.Stderr, "class census: %q: %v\n", statement.SQL, err)
}

func (c *classCensus) sampleFailures() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failures
}

func (c *classCensus) record(statement txrecord.Statement, obs *txrecord.Observation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	observations, found := c.texts[statement.SQL]
	if !found {
		c.texts[statement.SQL] = nil
	}
	if obs == nil {
		return
	}
	for _, other := range observations {
		if other.Command == obs.Command && other.Rows == obs.Rows && other.XID == obs.XID && slices.Equal(other.Locks, obs.Locks) {
			return
		}
	}
	c.texts[statement.SQL] = append(observations, *obs)
}

func (c *classCensus) write(dir string) (err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// go test runs a package's test binary in the package's own directory, so its base names the
	// package; the binary's own path is not read, since a test binary that names itself is read by
	// the ci-filters check as one that starts itself (.github/scripts/testcontainers_links.py).
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	pkg := filepath.Base(cwd)
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.txt", pkg, os.Getpid()))
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	w := bufio.NewWriter(out)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, text := range slices.Sorted(maps.Keys(c.texts)) {
		encoded, err := json.Marshal(text)
		if err != nil {
			return err
		}
		obs, err := json.Marshal(c.texts[text])
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\n", encoded, obs); err != nil {
			return err
		}
	}
	return w.Flush()
}

const sampleSQL = txrecord.CensusComment + `
	select txid_current_if_assigned() is not null, coalesce(l.locktype, ''), coalesce(l.mode, ''),
	       coalesce(c.relname::text, ''), coalesce(c.relkind::text, ''),
	       concat_ws('/', l.database, l.relation, l.page, l.tuple, l.classid, l.objid, l.objsubid)
	from (select 1) as present
	left join pg_locks l on l.pid = pg_backend_pid() and l.granted and l.locktype in ('relation', 'tuple', 'advisory')
	left join pg_class c on c.oid = l.relation
	order by 2, 3, 4, 5, 6`

func sampleLocks(ctx context.Context, conn *pgx.Conn) (bool, []txrecord.Lock, error) {
	results, err := conn.PgConn().Exec(ctx, sampleSQL).ReadAll()
	if err != nil {
		return false, nil, err
	}
	var xid bool
	var locks []txrecord.Lock
	for _, fields := range results[0].Rows {
		xid = string(fields[0]) == "t"
		if len(fields[1]) != 0 {
			locks = append(locks, txrecord.Lock{
				Type: string(fields[1]), Mode: string(fields[2]), Relation: string(fields[3]),
				RelKind: string(fields[4]), Identity: string(fields[5]),
			})
		}
	}
	return xid, locks, nil
}
