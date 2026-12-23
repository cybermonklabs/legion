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

func InnerConn(tx pgx.Tx) *pgx.Conn { return store.InnerConnForTest(tx) }

func CopyFromText(ctx context.Context, tx pgx.Tx, source io.Reader, sql string) (pgconn.CommandTag, error) {
	return store.CopyFromTextForTest(ctx, tx, source, sql)
}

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

func HiddenObservation(sql string) bool {
	return strings.HasPrefix(sql, txrecord.OracleComment) || strings.HasPrefix(sql, txrecord.CensusComment)
}

type writeOracle struct {
	checked atomic.Int64
	misses  atomic.Int64
	skipped atomic.Int64
}

var xidRecordings atomic.Int32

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
	rows := conn.ExecParams(ctx, oracleSQL, [][]byte{oracleTables}, nil, nil, nil)
	var relations []string
	for rows.NextRow() {
		relations = append(relations, string(rows.Values()[0]))
	}
	if _, err := rows.Close(); err != nil {
		if ctx.Err() != nil || conn.IsClosed() {
			return nil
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
	mu       sync.Mutex
	texts    map[string][]txrecord.Observation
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

func (c *classCensus) failed(statement txrecord.Statement, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures++
	fmt.Fprintf(os.Stderr, "class census: %q: %v\n", statement.SQL, err)
}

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
