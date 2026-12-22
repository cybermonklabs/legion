package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txsample"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type observedConn struct{ conn *pgx.Conn }

func (c observedConn) Conn() *pgx.Conn { return c.conn }

// censusLog is what a census saw: each statement it observed, in order, each sample that failed,
// and each text the store reported running, or keeping from running, with no observation, with
// the cause it gave.
type censusLog struct {
	mu         sync.Mutex
	records    []censusRecord
	failures   []error
	unobserved map[string]txrecord.Unobserved
}

type censusRecord struct {
	sql         string
	observation *txrecord.Observation
}

func (l *censusLog) census(sample func(context.Context, *pgx.Conn) (bool, []txrecord.Lock, error)) *txrecord.Census {
	return &txrecord.Census{
		Record: func(statement txrecord.Statement, observation *txrecord.Observation) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.records = append(l.records, censusRecord{sql: statement.SQL, observation: observation})
		},
		Sample: sample,
		Failed: func(statement txrecord.Statement, err error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.failures = append(l.failures, fmt.Errorf("%q: %w", statement.SQL, err))
		},
		Unobserved: func(statement txrecord.Statement, cause txrecord.Unobserved) {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.unobserved == nil {
				l.unobserved = make(map[string]txrecord.Unobserved)
			}
			l.unobserved[statement.SQL] = cause
		},
	}
}

// runObserved runs each statement on conn, under census where census is not nil, and answers what
// each answered: its SQLSTATE, the error's text for an error that has none, and "" for none.
func runObserved(ctx context.Context, census *txrecord.Census, conn *pgx.Conn, statements ...string) []string {
	answers := make([]string, len(statements))
	for i, statement := range statements {
		var observation *statementObservation
		if census != nil {
			observation = observeStatement(census, ctx, observedConn{conn}, RanStatement{SQL: statement})
		}
		tag, err := conn.Exec(ctx, statement)
		answers[i] = answerOf(observation.finish(tag, err))
	}
	return answers
}

func answerOf(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &pgErr):
		return pgErr.Code
	default:
		return err.Error()
	}
}

// connectBeside opens a connection of the test's own to database's database, outside its pools.
func connectBeside(t *testing.T, database *Store) *pgx.Conn {
	t.Helper()
	config := database.Pool.Config().ConnConfig
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect beside the store: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func newSampler(t *testing.T) *txsample.Sampler {
	t.Helper()
	sampler := txsample.New()
	t.Cleanup(func() {
		if err := sampler.Close(); err != nil {
			t.Errorf("close the census's own connections: %v", err)
		}
	})
	return sampler
}

// Under census, a transaction that sets its own statement_timeout of 1 ms and then runs a
// statement that outlasts it does what it does with no census: the statement answers the timeout
// (57014), and the transaction's next statement answers that the transaction is aborted (25P02).
// The census reads the backend through a connection of its own (txsample), so none of its
// statements runs under the test's timeout. The control samples on the observed connection itself,
// with a sample longer than the timeout, as a read of pg_locks there was whenever it took longer
// than 1 ms: the timeout ends the sample after the set, which aborts the transaction, and the
// statement then answers 25P02.
func TestACensusOfATransactionThatSetsItsOwnStatementTimeoutChangesNothingInIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	statements := []string{"set local statement_timeout = 1", "select pg_sleep(1)", "select 1"}
	run := func(tb testing.TB, census *txrecord.Census) []string {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			tb.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(context.Background())
		return runObserved(t.Context(), census, InnerConnForTest(tx), statements...)
	}
	want := run(t, nil)
	if !slices.Equal(want, []string{"", "57014", "25P02"}) {
		t.Fatalf("with no census the statements %q answered %q, want the timeout and then the aborted transaction", statements, want)
	}
	check := func(tb testing.TB, sample func(context.Context, *pgx.Conn) (bool, []txrecord.Lock, error)) {
		var log censusLog
		if got := run(tb, log.census(sample)); !slices.Equal(got, want) {
			tb.Errorf("under the census the statements %q answered %q, want %q as with no census", statements, got, want)
		}
		if len(log.failures) != 0 {
			tb.Errorf("the census's samples failed: %v", log.failures)
		}
		if unobserved := (map[string]txrecord.Unobserved{statements[1]: txrecord.UnobservedFailed, statements[2]: txrecord.UnobservedFailed}); !maps.Equal(log.unobserved, unobserved) {
			tb.Errorf("the census was told it observed nothing of %v, want %v: the timeout and the aborted statement each failed", log.unobserved, unobserved)
		}
	}
	check(t, newSampler(t).Sample)
	explaintest.RequireControlFails(t, "a census that samples on the connection it observes", "the control",
		"a census that sends nothing on the observed connection from one whose sample runs under the transaction's statement_timeout", nil,
		func(tb testing.TB) {
			check(tb, func(ctx context.Context, conn *pgx.Conn) (bool, []txrecord.Lock, error) {
				_, err := conn.Exec(ctx, "select pg_sleep(0.01)")
				return false, nil, err
			})
		})
}

// The sampler reads the observed backend from a connection of its own: a read takes no lock, the
// advisory lock a statement takes is that statement's, and a statement that takes a transaction ID
// leaves the transaction holding one. A table the observed transaction created is in no pg_class
// the sampler's connection reads, so a write into it, even one of no row, holds a RowExclusiveLock
// marked unresolved, which classcorpus labels Write. Release returns once the server has ended the
// sampler's connection, so a copy or a drop of the database that follows finds no session of the
// census's.
func TestTheCensusSamplerReadsTheObservedBackendFromAConnectionOfItsOwn(t *testing.T) {
	t.Parallel()
	// A database of its own, so no other test's sampler opens or closes a census session there
	// between the two counts.
	database := openEmptyTestStore(t)
	ctx := t.Context()
	sampler := newSampler(t)
	var log censusLog
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	conn := InnerConnForTest(tx)
	lock := fmt.Sprintf("select pg_advisory_xact_lock(%d)", rand.Int64())
	statements := []string{"select 1", lock, "select txid_current()", "create table fresh (id integer)", "insert into fresh select 1 where false"}
	if answers := runObserved(ctx, log.census(sampler.Sample), conn, statements...); !slices.Equal(answers, []string{"", "", "", "", ""}) || len(log.failures) != 0 {
		t.Fatalf("the statements answered %q and the samples failed %v, want each to succeed", answers, log.failures)
	}
	if len(log.records) != len(statements) {
		t.Fatalf("the census recorded %d statements, want %d: %v", len(log.records), len(statements), log.records)
	}
	read, locked, assigned := log.records[0].observation, log.records[1].observation, log.records[2].observation
	if read.XID || len(read.Locks) != 0 {
		t.Errorf("select 1 observed %+v, want no transaction ID and no lock", *read)
	}
	if locked.XID || len(locked.Locks) != 1 || locked.Locks[0].Type != "advisory" || locked.Locks[0].Mode != "ExclusiveLock" {
		t.Errorf("%s observed %+v, want its one advisory ExclusiveLock and no transaction ID", lock, *locked)
	}
	if !assigned.XID || len(assigned.Locks) != 0 {
		t.Errorf("select txid_current() observed %+v, want a transaction ID and no new lock", *assigned)
	}
	wrote := log.records[4].observation
	if wrote.Command != "INSERT 0 0" || !slices.ContainsFunc(wrote.Locks, func(lock txrecord.Lock) bool {
		return lock.Type == "relation" && lock.Mode == "RowExclusiveLock" && lock.Unresolved && lock.Relation == "" && lock.Identity != ""
	}) {
		t.Errorf("the insert into the transaction's own table observed %+v, want INSERT 0 0 and an unresolved RowExclusiveLock that keeps its identity", *wrote)
	}

	beside := connectBeside(t, database)
	censusSessions := func() int {
		var sessions int
		if err := beside.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`,
			txsample.ApplicationName).Scan(&sessions); err != nil {
			t.Fatalf("count the census's sessions: %v", err)
		}
		return sessions
	}
	before := censusSessions()
	if err := sampler.Release(conn.Config()); err != nil {
		t.Fatalf("release: %v", err)
	}
	if after := censusSessions(); after != before-1 {
		t.Errorf("the database lists %d sessions of a census as Release returns, want %d: the %d before it less the sampler's", after, before-1, before)
	}
}

// The census dials its own connection to the server itself, not through the observed connection's
// dialer, which a test can wrap to cut the connections it makes (commitfaulttest): once that
// dialer cut every connection it made, Release still ends the census's session as it ends any.
func TestACutOfTheObservedConnectionsDialerLeavesTheCensussConnection(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	config := database.Pool.Config().ConnConfig
	config.Tracer = nil
	var mu sync.Mutex
	var made []net.Conn
	dial := config.DialFunc
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err == nil {
			mu.Lock()
			made = append(made, conn)
			mu.Unlock()
		}
		return conn, err
	}
	observed, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the observed connection: %v", err)
	}
	defer observed.Close(context.Background())
	sampler := newSampler(t)
	if _, _, err := sampler.Sample(ctx, observed); err != nil {
		t.Fatalf("sample: %v", err)
	}
	mu.Lock()
	for _, conn := range made {
		_ = conn.Close()
	}
	cut := len(made)
	mu.Unlock()
	if cut != 1 {
		t.Errorf("the observed connection's dialer made %d connections, want its own one", cut)
	}
	if err := sampler.Release(observed.Config()); err != nil {
		t.Errorf("release after the observed connection's dialer cut its connections: %v", err)
	}
}

// A test can end every other backend of its database (pg_terminate_backend), the census's own
// among them, as the relay tests of the API do: the server answers the census's next sample there
// with FATAL and closes the connection. The sampler then samples again on a new connection, so the
// test's statements stay observed.
func TestTheCensusSamplesAgainOnANewConnectionOnceTheServerEndedItsOwn(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	observed := connectBeside(t, database)
	sampler := newSampler(t)
	if _, _, err := sampler.Sample(ctx, observed); err != nil {
		t.Fatalf("sample: %v", err)
	}
	var ended int
	// The materialized CTE picks the census's backends of this test's own database, never this
	// connection's, before any terminate runs: in one WHERE the planner may call pg_terminate_backend
	// ahead of the other conditions, on every backend. Under a census run the process's census can
	// hold a connection here too, which the same retry reopens.
	if err := observed.QueryRow(ctx, `with census as materialized (
			select pid from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and application_name = $1)
		select count(*) from census where pg_terminate_backend(pid, 10000)`,
		txsample.ApplicationName).Scan(&ended); err != nil || ended < 1 {
		t.Fatalf("end the census's own backend: ended %d (%v), want at least the sampler's", ended, err)
	}
	if _, _, err := sampler.Sample(ctx, observed); err != nil {
		t.Errorf("sample once the server ended the census's connection: %v, want a sample on a new connection", err)
	}
}

// Under census, a batch's items run one at a time in the transaction its pipeline would run them
// in, and the census charges each item the locks that item took: in a pipeline the server can run
// item i+1 while the client reads item i, so a sample from outside it could charge one item's locks
// to another. A bare batch runs in one transaction under census as its pipeline does: an item that
// fails leaves nothing of the items before it, and a client's error (a callback's, or a scan's that
// the callback swallowed) stops the reads and callbacks but not the items, which commit. A
// self-contained batch answers its begin and commit as its pipeline does, through Exec, Query and
// QueryRow alike, and its commit ends the transaction its items ran in.
func TestACensusOfABatchChargesEachItemItsOwnLocksAndKeepsItsTransaction(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, "create table census_batch (id integer primary key)"); err != nil {
		t.Fatalf("create census_batch: %v", err)
	}
	sampler := newSampler(t)
	queue := func(statements ...string) *pgx.Batch {
		var batch pgx.Batch
		for _, statement := range statements {
			batch.Queue(statement)
		}
		return &batch
	}

	t.Run("in a transaction", func(t *testing.T) {
		conn := connectBeside(t, database)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(context.Background())
		var log censusLog
		statements := []string{"select pg_advisory_xact_lock(7304)", "select 1", "insert into census_batch values (1)"}
		results := sampleBatch(ctx, log.census(sampler.Sample), queue(statements...), tx, false, nil)
		for _, statement := range statements {
			if _, err := results.Exec(); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if err := results.Close(); err != nil || len(log.failures) != 0 || len(log.records) != len(statements) {
			t.Fatalf("the batch closed %v with failures %v and records %v, want each item observed", err, log.failures, log.records)
		}
		has := func(observation *txrecord.Observation, kind, relation, mode string) bool {
			return slices.ContainsFunc(observation.Locks, func(lock txrecord.Lock) bool {
				return lock.Type == kind && lock.Relation == relation && lock.Mode == mode
			})
		}
		locked, read, wrote := log.records[0].observation, log.records[1].observation, log.records[2].observation
		if len(locked.Locks) != 1 || !has(locked, "advisory", "", "ExclusiveLock") {
			t.Errorf("the advisory lock observed %+v, want its advisory ExclusiveLock alone", *locked)
		}
		if len(read.Locks) != 0 {
			t.Errorf("select 1 observed %+v, want no lock", *read)
		}
		if !has(wrote, "relation", "census_batch", "RowExclusiveLock") || has(wrote, "advisory", "", "ExclusiveLock") || !wrote.XID {
			t.Errorf("the insert observed %+v, want its RowExclusiveLock on census_batch and a transaction ID, and not the advisory lock", *wrote)
		}
	})

	t.Run("bare", func(t *testing.T) {
		statements := []string{"insert into census_batch values (2)", "insert into census_batch values (2)", "select 2 as kept_from_running"}
		rows := func() int {
			var count int
			if err := database.Pool.pool.QueryRow(ctx, "select count(*) from census_batch where id = 2").Scan(&count); err != nil {
				t.Fatalf("count: %v", err)
			}
			return count
		}
		pipelined := answerOf(database.Pool.pool.SendBatch(ctx, queue(statements...)).Close())
		if pipelined != "23505" || rows() != 0 {
			t.Fatalf("the pipelined batch closed %q leaving %d rows, want the unique violation and none", pipelined, rows())
		}
		var log censusLog
		if got := answerOf(database.Pool.sampleBareBatch(ctx, log.census(sampler.Sample), queue(statements...)).Close()); got != pipelined || rows() != 0 {
			t.Errorf("under census the batch closed %q leaving %d rows, want %q and none, as its pipeline", got, rows(), pipelined)
		}
		if len(log.failures) != 0 || len(log.records) != 1 || !log.records[0].observation.XID ||
			!slices.ContainsFunc(log.records[0].observation.Locks, func(lock txrecord.Lock) bool {
				return lock.Relation == "census_batch" && lock.Mode == "RowExclusiveLock"
			}) {
			t.Errorf("the census recorded %v with failures %v, want the first insert observed in the census's transaction", log.records, log.failures)
		}
		if unobserved := (map[string]txrecord.Unobserved{statements[1]: txrecord.UnobservedFailed, statements[2]: txrecord.UnobservedFailed}); !maps.Equal(log.unobserved, unobserved) {
			t.Errorf("the census was told it observed nothing of %v, want %v: the second insert failed, and its failure kept the select from running", log.unobserved, unobserved)
		}
	})

	t.Run("self-contained", func(t *testing.T) {
		statements := []string{"begin", "set local synchronous_commit = off", "select pg_advisory_xact_lock(7305)", "commit"}
		beside := connectBeside(t, database)
		read := map[string]func(pgx.BatchResults) string{
			"Exec": func(results pgx.BatchResults) string {
				tag, err := results.Exec()
				return tag.String() + " " + answerOf(err)
			},
			"Query": func(results pgx.BatchResults) string {
				rows, err := results.Query()
				if err != nil {
					return "query " + answerOf(err)
				}
				var count int
				for rows.Next() {
					count++
				}
				rows.Close()
				return fmt.Sprintf("%s %d rows %s", rows.CommandTag(), count, answerOf(rows.Err()))
			},
			"QueryRow": func(results pgx.BatchResults) string {
				return answerOf(results.QueryRow().Scan())
			},
		}
		for _, reads := range [][]string{{"Exec", "Exec", "Exec", "Exec"}, {"Query", "Exec", "Query", "QueryRow"}} {
			answers := func(results pgx.BatchResults) []string {
				got := make([]string, len(statements))
				for i := range statements {
					got[i] = reads[i] + ": " + read[reads[i]](results)
				}
				if err := results.Close(); err != nil {
					t.Fatalf("close: %v", err)
				}
				var held int
				if err := beside.QueryRow(ctx, "select count(*) from pg_locks where locktype = 'advisory' and objid = 7305").Scan(&held); err != nil || held != 0 {
					t.Fatalf("%d sessions hold the batch's advisory lock after its commit (%v), want none", held, err)
				}
				return got
			}
			want := answers(database.Pool.pool.SendBatch(ctx, queue(statements...)))
			var log censusLog
			if got := answers(database.Pool.sampleBareBatch(ctx, log.census(sampler.Sample), queue(statements...))); !slices.Equal(got, want) {
				t.Errorf("under census the batch read through %q answered %q, want %q, as its pipeline", reads, got, want)
			}
			if len(log.failures) != 0 || len(log.records) != 2 || log.records[0].sql != statements[1] || log.records[1].sql != statements[2] ||
				len(log.records[1].observation.Locks) != 1 || log.records[1].observation.Locks[0].Type != "advisory" {
				t.Errorf("the census recorded %v with failures %v, want the set and the advisory lock observed, and neither begin nor commit", log.records, log.failures)
			}
			if unobserved := (map[string]txrecord.Unobserved{"begin": txrecord.UnobservedTransactionControl, "commit": txrecord.UnobservedTransactionControl}); !maps.Equal(log.unobserved, unobserved) {
				t.Errorf("the census was told it observed nothing of %v, want %v: the census's transaction stands for the batch's begin and commit", log.unobserved, unobserved)
			}
		}
	})

	// differs runs the batch build makes on the pipeline and under census, each with ids no other
	// run uses, and answers what each closed with and how many of its rows committed.
	runs := 0
	differs := func(t *testing.T, build func(base int) *pgx.Batch) (pipelined, census string) {
		t.Helper()
		outcome := func(results pgx.BatchResults, base int) string {
			answer := answerOf(results.Close())
			var count int
			if err := database.Pool.pool.QueryRow(ctx, "select count(*) from census_batch where id > $1 and id <= $1 + 10", base).Scan(&count); err != nil {
				t.Fatalf("count: %v", err)
			}
			return fmt.Sprintf("closed %q with %d rows committed", answer, count)
		}
		runs++
		pipelined = outcome(database.Pool.pool.SendBatch(ctx, build(1000*runs)), 1000*runs)
		var log censusLog
		census = outcome(database.Pool.sampleBareBatch(ctx, log.census(sampler.Sample), build(1000*runs+500)), 1000*runs+500)
		if len(log.failures) != 0 {
			t.Errorf("the census's samples failed: %v", log.failures)
		}
		return pipelined, census
	}

	t.Run("a callback's error", func(t *testing.T) {
		refused := errors.New("the callback refused its result")
		pipelined, census := differs(t, func(base int) *pgx.Batch {
			var batch pgx.Batch
			batch.Queue("insert into census_batch values ($1)", base+1).Exec(func(pgconn.CommandTag) error { return refused })
			batch.Queue("insert into census_batch values ($1)", base+2)
			return &batch
		})
		if want := fmt.Sprintf("closed %q with 2 rows committed", refused.Error()); pipelined != want || census != pipelined {
			t.Errorf("the pipeline %s and the census %s, want each to have %s", pipelined, census, want)
		}
	})

	t.Run("a scan's error the callback swallowed", func(t *testing.T) {
		pipelined, census := differs(t, func(base int) *pgx.Batch {
			var batch pgx.Batch
			batch.Queue("select 'not a number'").QueryRow(func(row pgx.Row) error {
				var n int
				_ = row.Scan(&n)
				return nil
			})
			batch.Queue("insert into census_batch values ($1)", base+1)
			return &batch
		})
		if !strings.HasSuffix(pipelined, "with 1 rows committed") || pipelined == `closed "" with 1 rows committed` || census != pipelined {
			t.Errorf("the pipeline %s and the census %s, want each to close with the scan's error and its insert committed", pipelined, census)
		}
	})
}

// The census is told why it observed nothing of each statement the pool's own paths record and
// cannot observe. A read sent alone that cannot run in the census's transaction, such as EXPLAIN,
// runs as sent through Query and QueryRow alike: cause bare. So does each item of a bare batch
// holding an item that is neither a read nor runs in a transaction, which goes out as a pipeline.
// A statement whose census transaction cannot begin, a read at a cut that fails, a write at a cut,
// which its bind refuses through QueryRow and Exec alike, a cut batch's failed statement and the
// one after it, which it kept from running, and a store transaction's Query that fails: cause
// failed. A select, which the census's transaction holds, is observed and reported as nothing.
func TestTheCensusIsToldWhyItObservedNothingOfAStatementOfThePool(t *testing.T) {
	// Not parallel: it installs a census of its own as the process's (classCensus), which every
	// pool reads; the package's parallel tests start only after the tests that are not.
	ctx := t.Context()
	database := openTestStore(t)
	var log censusLog
	previous := classCensus
	census := log.census(newSampler(t).Sample)
	if previous != nil {
		// Under a census run, the run's census still records these statements, and samples them
		// when it observes.
		mine := census
		census = &txrecord.Census{
			Record: func(s txrecord.Statement, o *txrecord.Observation) { previous.Record(s, o); mine.Record(s, o) },
			Sample: mine.Sample, Release: previous.Release,
			Failed: func(s txrecord.Statement, err error) {
				if previous.Failed != nil {
					previous.Failed(s, err)
				}
				mine.Failed(s, err)
			},
			Unobserved: func(s txrecord.Statement, cause txrecord.Unobserved) {
				if previous.Unobserved != nil {
					previous.Unobserved(s, cause)
				}
				mine.Unobserved(s, cause)
			},
		}
		if previous.Sample != nil {
			census.Sample = previous.Sample
		}
	}
	classCensus = census
	defer func() { classCensus = previous }()
	var plan string
	if err := database.Pool.QueryRow(ctx, "explain select 1").Scan(&plan); err != nil {
		t.Fatalf("explain through QueryRow: %v", err)
	}
	rows, err := database.Pool.Query(ctx, "explain select 2")
	if err != nil {
		t.Fatalf("explain through Query: %v", err)
	}
	for rows.Next() {
	}
	rows.Close()
	if err := database.Pool.QueryRow(ctx, "select 3").Scan(new(int)); err != nil {
		t.Fatalf("select through QueryRow: %v", err)
	}
	pipelined := fmt.Sprintf("create table census_pipelined_%d (id integer)", rand.Int64N(1<<40))
	var batch pgx.Batch
	batch.Queue(pipelined)
	batch.Queue("select 4 as pipelined")
	if err := database.Pool.SendBatch(ctx, &batch).Close(); err != nil {
		t.Fatalf("the batch sent as a pipeline: %v", err)
	}
	single := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.MaxConns = 1 })
	held, err := single.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("hold the single connection: %v", err)
	}
	waiting, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	if err := single.Pool.QueryRow(waiting, "select 5 as begin_timed_out").Scan(new(int)); err == nil {
		t.Errorf("a select whose pool holds no free connection answered, want its begin's timeout")
	}
	cancel()
	held.Release()
	atCut := asof.WithCut(ctx, asof.CutAt(time.Now()))
	if rows, err := database.Pool.Query(atCut, "select 6 from census_no_such_table"); err == nil {
		rows.Close()
		t.Errorf("a read at a cut of a table that does not exist answered, want its refusal")
	}
	if err := database.Pool.QueryRow(atCut, "update census_no_such_table set id = 10").Scan(); err == nil {
		t.Errorf("a write at a cut answered, want its bind's refusal")
	}
	if _, err := database.Pool.Exec(atCut, "delete from census_no_such_table"); err == nil {
		t.Errorf("a delete at a cut answered, want its bind's refusal")
	}
	var cutBatch pgx.Batch
	cutBatch.Queue("select 7 from census_no_such_table")
	cutBatch.Queue("select 8 as kept_at_cut")
	results := database.Pool.SendBatch(atCut, &cutBatch)
	if rows, err := results.Query(); err == nil {
		rows.Close()
		t.Errorf("a batch at a cut whose first read fails read it with no error")
	}
	if err := results.Close(); err == nil {
		t.Errorf("a batch at a cut whose first read fails closed with no error")
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if rows, err := tx.Query(ctx, "select 9 from census_no_such_table"); err == nil {
		rows.Close()
		t.Errorf("a read in a transaction of a table that does not exist answered, want its refusal")
	}
	_ = tx.Rollback(ctx)
	if want := (map[string]txrecord.Unobserved{
		"explain select 1": txrecord.UnobservedBare, "explain select 2": txrecord.UnobservedBare,
		pipelined: txrecord.UnobservedBare, "select 4 as pipelined": txrecord.UnobservedBare,
		"select 5 as begin_timed_out":             txrecord.UnobservedFailed,
		"select 6 from census_no_such_table":      txrecord.UnobservedFailed,
		"update census_no_such_table set id = 10": txrecord.UnobservedFailed,
		"delete from census_no_such_table":        txrecord.UnobservedFailed,
		"select 7 from census_no_such_table":      txrecord.UnobservedFailed, "select 8 as kept_at_cut": txrecord.UnobservedFailed,
		"select 9 from census_no_such_table": txrecord.UnobservedFailed,
	}); !maps.Equal(log.unobserved, want) {
		t.Errorf("the census was told it observed nothing of %v, want %v", log.unobserved, want)
	}
	if !slices.ContainsFunc(log.records, func(record censusRecord) bool { return record.sql == "select 3" && record.observation != nil }) {
		t.Errorf("the census recorded %v, want select 3 observed in its transaction", log.records)
	}
}

// Each of a statement's two samples runs without the statement's cancellation: they are no part of
// the statement, and a deadline or a cancel that ends the statement would otherwise end a sample and
// fail the census run. Here each sample takes longer than the statement's context lasts, on a
// connection of its own as the census's samples run: the sample succeeds, and the statement
// answers its own result (its own deadline, for the sample before it). A sample that fails is
// reported to the census naming its statement, and the statement is left unobserved.
func TestACensusSampleOutlastsTheStatementsContext(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const statement = "select 1"
	observe := func(t *testing.T, statementCtx context.Context, sample func(context.Context, int) error) (string, *censusLog) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { tx.Rollback(context.Background()) })
		samples := 0
		log := new(censusLog)
		census := log.census(func(ctx context.Context, _ *pgx.Conn) (bool, []txrecord.Lock, error) {
			samples++
			return false, nil, sample(ctx, samples)
		})
		conn := InnerConnForTest(tx)
		answer := runObserved(statementCtx, census, conn, statement)[0]
		var two int
		if err := tx.QueryRow(t.Context(), "select 2").Scan(&two); err != nil || two != 2 {
			t.Fatalf("the transaction's next statement = %d, %v; want 2", two, err)
		}
		return answer, log
	}
	outlast := func(t *testing.T) func(context.Context) error {
		beside := connectBeside(t, database)
		return func(ctx context.Context) error {
			_, err := beside.Exec(ctx, "select pg_sleep(0.5)")
			return err
		}
	}

	t.Run("a deadline inside the sample before the statement", func(t *testing.T) {
		t.Parallel()
		statementCtx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		slow := outlast(t)
		answer, log := observe(t, statementCtx, func(ctx context.Context, sample int) error {
			if sample == 1 {
				return slow(ctx)
			}
			return nil
		})
		if answer != context.DeadlineExceeded.Error() && !strings.Contains(answer, context.DeadlineExceeded.Error()) {
			t.Errorf("the statement answered %q, want its own deadline", answer)
		}
		if len(log.failures) != 0 {
			t.Errorf("the samples failed: %v", log.failures)
		}
	})

	t.Run("a cancel inside the sample after the statement", func(t *testing.T) {
		t.Parallel()
		statementCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		slow := outlast(t)
		answer, log := observe(t, statementCtx, func(ctx context.Context, sample int) error {
			if sample == 2 {
				stop := time.AfterFunc(20*time.Millisecond, cancel)
				defer stop.Stop()
				return slow(ctx)
			}
			return nil
		})
		if answer != "" {
			t.Errorf("the statement answered %q, want its own success", answer)
		}
		if len(log.failures) != 0 || len(log.records) != 1 || log.records[0].observation == nil || log.records[0].observation.Command != "SELECT 1" {
			t.Errorf("the census recorded %v and failures %v, want the statement's one observation", log.records, log.failures)
		}
	})

	t.Run("a sample that fails", func(t *testing.T) {
		t.Parallel()
		refused := errors.New("the sample was refused")
		answer, log := observe(t, t.Context(), func(context.Context, int) error { return refused })
		if answer != "" {
			t.Errorf("the statement answered %q, want its own success", answer)
		}
		if len(log.failures) != 1 || !errors.Is(log.failures[0], refused) || !strings.Contains(log.failures[0].Error(), fmt.Sprintf("%q", statement)) || len(log.records) != 0 {
			t.Errorf("the census got failures %v and observations %v, want the one failure naming %q and no observation", log.failures, log.records, statement)
		}
	})
}
