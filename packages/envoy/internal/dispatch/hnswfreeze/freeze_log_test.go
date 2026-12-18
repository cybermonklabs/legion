package hnswfreeze

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// freezeLogHold is how long each held statement of TestTheLogLeavesOutTheFreezesVacuumAlone stays
// open: past longtx.After by a second, so the observer proves each one open past it before it ends.
const freezeLogHold = longtx.After + time.Second

// The transaction log leaves out the pass's VACUUM and nothing else. The pass runs on a store whose
// transaction watch writes every record, its span records at a microsecond, so every statement's
// span writes its records. Another session holds the pass's heap in SHARE UPDATE EXCLUSIVE past 5 s,
// so its VACUUM is open that long. Beside it, on connections opened as the pass opens its own (a
// copy of the store's configuration, named at startup), a statement held past 5 s on a connection
// named as the freeze's, and the freeze's statement held past 5 s on a connection named otherwise,
// are each logged; the pass's VACUUM writes no record of the log, and the pass's backend has spans
// that are not exempt, its other statements'.
func TestTheLogLeavesOutTheFreezesVacuumAlone(t *testing.T) {
	// Not parallel: the store's transaction watch writes its records to slog's default logger, which it swaps for the run.
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table freeze_watched (embedding vector(3)) with (autovacuum_enabled=false)`,
		`insert into freeze_watched values ('[1,0,0]')`,
		`create index on freeze_watched using hnsw (embedding vector_cosine_ops)`,
		// No HNSW index, so the pass never vacuums it.
		`create table freeze_named_otherwise (n int) with (autovacuum_enabled=false)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var records logtest.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&records, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	watched, err := store.OpenServer(ctx, db.Pool.Config().ConnString(), store.WithTransactionSpansAfter(time.Microsecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watched.Pool.Close)

	var holders []pgx.Tx
	for _, table := range []string{"freeze_watched", "freeze_named_otherwise"} {
		holder, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := holder.Exec(ctx, `lock table `+table+` in share update exclusive mode`); err != nil {
			t.Fatal(err)
		}
		holders = append(holders, holder)
	}

	var output logtest.Buffer
	w := Worker{Pool: watched.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	passed := make(chan struct{})
	go func() { w.Pass(ctx); close(passed) }()
	passPID := testwait.Until(t, "the pass's VACUUM queued on freeze_watched", func() (uint32, bool) {
		var pid uint32
		err := db.Pool.QueryRow(ctx, `select coalesce(max(a.pid), 0) from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.application_name = $1
			and l.relation = 'freeze_watched'::regclass and not l.granted`, ApplicationName).Scan(&pid)
		if err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	queued := time.Now()

	connect := func(name string) *pgx.Conn {
		config := watched.Pool.Config().ConnConfig
		config.RuntimeParams["application_name"] = name
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		return conn
	}
	named, other := connect(ApplicationName), connect("dispatch-test-not-the-freeze")
	sleptPID, otherPID := named.PgConn().PID(), other.PgConn().PID()
	slept, vacuumed := make(chan error, 1), make(chan error, 1)
	go func() {
		// No argument, as the pass sends its VACUUM: one simple-protocol statement, whose candidate
		// takes the call's exemption. A call with arguments prepares its statement on its first run,
		// and the watch clears the call's exemption at the ReadyForQuery that ends that prepare's
		// candidate (watchedConn.finish), so the statement itself would run watched whatever the rule.
		_, err := named.Exec(ctx, "select pg_sleep("+strconv.FormatFloat(freezeLogHold.Seconds(), 'f', -1, 64)+")")
		slept <- err
	}()
	go func() {
		_, err := other.Exec(ctx, store.HNSWFreezeVacuum+pgx.Identifier{"public", "freeze_named_otherwise"}.Sanitize())
		vacuumed <- err
	}()
	select {
	case <-time.After(time.Until(queued.Add(freezeLogHold))):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, holder := range holders {
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := testwait.Receive(t, "the statement held on a connection named as the freeze's", slept); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the freeze's statement held on a connection named otherwise", vacuumed); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the pass", passed)
	if !strings.Contains(output.String(), `table=public.freeze_watched age_before=`) || strings.Contains(output.String(), "outcome=error") {
		t.Fatalf("the pass did not freeze freeze_watched cleanly:\n%s", output.String())
	}

	// Each record is written as its transaction's end is read, before its statement returns.
	lines := logLines(t, records.String())
	for pid, what := range map[uint32]string{
		sleptPID: "a statement open past 5 s on a connection named " + ApplicationName,
		otherPID: "the freeze's statement open past 5 s on a connection named otherwise",
	} {
		if !logged(lines, pid, longtx.OpenLine) || !logged(lines, pid, longtx.EndLine) {
			t.Fatalf("%s has no open and end record: the log left it out:\n%s", what, records.String())
		}
	}
	for _, line := range lines {
		if uint32(line.PID) == passPID {
			t.Fatalf("the pass's VACUUM, open past 5 s, has a %s record:\n%s", line.Kind, records.String())
		}
	}
	exempt, watchedSpans := passSpans(t, records.String(), passPID)
	if exempt < longtx.After || watchedSpans < 4 {
		t.Fatalf("the pass's backend %d has its longest exempt span %s and %d spans not exempt; want its VACUUM's past %s and its other statements watched:\n%s",
			passPID, exempt, watchedSpans, longtx.After, records.String())
	}
}

// logLines is every record of the transaction log in text, as longtx.Read reads it.
func logLines(t *testing.T, text string) []longtx.Line {
	t.Helper()
	lines, err := longtx.Read(strings.NewReader(text), "test", time.Time{}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("read the transaction log: %v", err)
	}
	return lines
}

// logged is whether lines hold a record of kind for the backend pid.
func logged(lines []longtx.Line, pid uint32, kind longtx.Kind) bool {
	for _, line := range lines {
		if line.Kind == kind && uint32(line.PID) == pid {
			return true
		}
	}
	return false
}

// passSpans reads the span end records of the backend pid in text: the longest span the log left out
// (exempt) and how many spans it watched.
func passSpans(t *testing.T, text string, pid uint32) (time.Duration, int) {
	t.Helper()
	var longest time.Duration
	watched := 0
	err := longtx.Each(strings.NewReader(text), "test", func(entry longtx.Entry) {
		if entry.Message != longtx.SpanEndMessage || entry.Attributes[longtx.PIDKey] != strconv.FormatUint(uint64(pid), 10) {
			return
		}
		if entry.Attributes[longtx.ExemptKey] != "true" {
			watched++
			return
		}
		us, err := strconv.ParseInt(entry.Attributes[longtx.LengthUSKey], 10, 64)
		if err != nil {
			t.Fatalf("a span end record's %s: %v", longtx.LengthUSKey, err)
		}
		longest = max(longest, time.Duration(us)*time.Microsecond)
	})
	if err != nil {
		t.Fatalf("read the span records: %v", err)
	}
	return longest, watched
}
