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
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txsample"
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

// HiddenObservation reports whether sql is a statement of the write oracle or the class census.
// Those statements are this package's instrumentation, not the code's work, so a tracer that
// records the code's statements leaves them out: the recorders here and xidwindowtest's XidTracer.
func HiddenObservation(sql string) bool {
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

// StartXidRecording counts one XidTracer measurement as recording (xidRecordings) until the
// function it returns runs. xidwindowtest's XidTracer.Measure calls it as its capture starts, and
// the function as the capture ends.
func StartXidRecording() (stop func()) {
	xidRecordings.Add(1)
	return func() { xidRecordings.Add(-1) }
}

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
	var sampler *txsample.Sampler
	if dir != "" {
		capture = &classCensus{texts: make(map[string][]txrecord.Observation), causes: make(map[string]map[txrecord.Unobserved]bool)}
		c := &txrecord.Census{Record: capture.record}
		if os.Getenv("DISPATCH_TEST_CLASSED_OBSERVE") == "1" {
			sampler = txsample.New()
			c.Sample = sampler.Sample
			c.Release = func(config *pgx.ConnConfig) {
				if err := sampler.Release(config); err != nil {
					capture.releaseFailed(config.Database, err)
				}
			}
			c.Failed = capture.failed
			c.Unobserved = capture.unobserved
		}
		store.SetClassCensusForTest(c)
	}
	return func(code int) int {
		if sampler != nil {
			if err := sampler.Close(); err != nil {
				capture.releaseFailed("each database", err)
			}
		}
		if capture != nil {
			if err := capture.write(dir); err != nil {
				fmt.Fprintf(os.Stderr, "class census: %v\n", err)
				if code == 0 {
					code = 1
				}
			}
			if failures := capture.sampleFailures(); failures != 0 {
				fmt.Fprintf(os.Stderr, "class census: %d statements were not observed, or connections of the census's own not closed, because a sample or a close failed (each named above)\n", failures)
				if code == 0 {
					code = 1
				}
			}
		}
		if oracle != nil {
			misses := oracle.misses.Load()
			// Stderr, as storetest's other summaries: a run of the binary with -test.list
			// prints test names alone on stdout, which bazel/go/shard-partition-check.sh reads.
			fmt.Fprintf(os.Stderr, "write oracle: %d commits checked, %d misses, %d left unchecked during xid measurements\n",
				oracle.checked.Load(), misses, oracle.skipped.Load())
			if misses != 0 && code == 0 {
				code = 1
			}
		}
		return code
	}
}

type classCensus struct {
	mu    sync.Mutex
	texts map[string][]txrecord.Observation
	// causes are why the census holds no observation of a text, for each run of it that it
	// observed nothing of; write lists them beside a text no run observed.
	causes   map[string]map[txrecord.Unobserved]bool
	failures int
}

func (c *classCensus) unobserved(statement txrecord.Statement, cause txrecord.Unobserved) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.causes[statement.SQL] == nil {
		c.causes[statement.SQL] = make(map[txrecord.Unobserved]bool)
	}
	c.causes[statement.SQL][cause] = true
}

// failed reports a statement the census could not observe because its lock sample failed, and
// counts it: the run then fails, so its census is never read as complete.
func (c *classCensus) failed(statement txrecord.Statement, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures++
	fmt.Fprintf(os.Stderr, "class census: %q: %v\n", statement.SQL, err)
}

// releaseFailed reports a connection of the census's own that it could not close, or whose
// backend it could not see end, and counts it, as failed counts a sample: that connection can make
// a copy or a drop of its database wait or fail.
func (c *classCensus) releaseFailed(database string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures++
	fmt.Fprintf(os.Stderr, "class census: close its own connection to %s: %v\n", database, err)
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
		// A text no run observed carries a third column, the causes the store reported for it
		// (txrecord.Unobserved), sorted; a capture refuses such a text with none.
		var causes []byte
		if len(c.texts[text]) == 0 && len(c.causes[text]) != 0 {
			if causes, err = json.Marshal(slices.Sorted(maps.Keys(c.causes[text]))); err != nil {
				return err
			}
			causes = append([]byte{'\t'}, causes...)
		}
		if _, err := fmt.Fprintf(w, "%s\t%s%s\n", encoded, obs, causes); err != nil {
			return err
		}
	}
	return w.Flush()
}
