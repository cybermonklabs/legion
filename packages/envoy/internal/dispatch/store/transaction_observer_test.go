package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// kindsOf is the kind of each of lines, in order.
func kindsOf(lines []longtx.Line) []longtx.Kind {
	kinds := make([]longtx.Kind, len(lines))
	for i, line := range lines {
		kinds[i] = line.Kind
	}
	return kinds
}

// awaitLines waits until log holds want records, read as the reading program reads them, and
// answers them.
func awaitLines(t *testing.T, log *watchedLog, want int) []longtx.Line {
	t.Helper()
	var lines []longtx.Line
	testwait.Until(t, "the transaction log's records", func() (string, bool) {
		lines = readLines(t, log.text.String(), time.Time{}, endOfTime)
		return log.text.String(), len(lines) >= want
	})
	return lines
}

// One simple-protocol message that runs two transactions gives both the message's xact_start, so
// that xact_start is no transaction's identity and bounds the second one's start from below only.
// The two keep the virtual transaction ids they ran under: the first, 5.3 s long, has no record
// that claims it long, since nothing but the shared xact_start says when it began, and its end
// leaves a coverage record that names its id, while the second, open long enough for two reads
// more than 5 s apart to find it, is proven long under its own id.
func TestATransactionWhoseStatementsShareOneMessageLogsEachTransactionApart(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), true)
	epoch := time.Now()
	if _, err := store.Pool.Exec(context.Background(),
		`begin; select pg_sleep(5.3); commit; begin; select pg_sleep(7.5); commit`); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
	var coverage, open, ended []longtx.Line
	for _, line := range lines {
		switch line.Kind {
		case longtx.CoverageLine:
			coverage = append(coverage, line)
		case longtx.OpenLine:
			open = append(open, line)
		case longtx.EndLine:
			ended = append(ended, line)
		}
	}
	if len(coverage) != 1 || coverage[0].Reason != longtx.ReasonUnresolved || coverage[0].Tx == "" {
		t.Fatalf("want one unresolved coverage record naming the first transaction, got %+v", lines)
	}
	if len(open) == 0 || len(ended) != 1 {
		t.Fatalf("want the second transaction's long records and its end, got %+v", lines)
	}
	second := open[0].Tx
	if second == coverage[0].Tx || ended[0].Tx != second || ended[0].End != longtx.Commit || ended[0].Seen != longtx.SeenReady {
		t.Errorf("the two transactions: first %q, second %q, end %+v; want two identities and the second's end by its COMMIT", coverage[0].Tx, second, ended[0])
	}
	for _, line := range open {
		if line.Tx != second || line.AgeMs < 5000 {
			t.Errorf("long record %+v, want the second transaction's, at 5000 ms or past", line)
		}
	}
	if coverage[0].LengthMs <= 5000 || coverage[0].LengthMinMs >= 5000 {
		t.Errorf("the first transaction's bounds %d to %d ms, want them to straddle 5000", coverage[0].LengthMinMs, coverage[0].LengthMs)
	}
	// The second transaction's database age only begins at its first sighting. Its client-clock
	// lower start bound must still include a span just after the first transaction ended.
	from, to := epoch.Add(5350*time.Millisecond), epoch.Add(5450*time.Millisecond)
	verdict, err := longtx.Judge([]longtx.Log{{Source: testSource, Reader: strings.NewReader(log.text.String())}}, from, to, nil)
	if err != nil || verdict.Pass || len(verdict.Transactions) != 1 || verdict.Transactions[0].Tx != second ||
		open[0].EarliestStart.IsZero() || open[0].EarliestStart.After(from) ||
		!ended[0].EarliestStart.Equal(open[0].EarliestStart) ||
		!verdict.Transactions[0].Opened.Equal(open[0].EarliestStart) {
		t.Errorf("second transaction over %s to %s: verdict %+v, %v; open %+v, end %+v",
			from, to, verdict, err, open[0], ended[0])
	}
}

// A response the client leaves unread ends its server transaction unseen: here at about 4.8 s,
// after the read just before 5 s found it open and before the next found it gone. Its length is
// then known to lie on both sides of 5 s, which is incomplete evidence: a coverage record, never a
// long-transaction record and never silence.
func TestAnUnreadResponseThatEndsUnseenNearTheThresholdIsIncompleteCoverage(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), true)
	ctx := context.Background()
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	rows, err := conn.Query(ctx, `select repeat('x', 65536); select pg_sleep(4.8)`, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("read the first row: %v", rows.Err())
	}
	lines := awaitLines(t, log, 1)
	rows.Close()
	if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonUnresolved {
		t.Fatalf("want one unresolved coverage record, got %+v", lines)
	}
	if line := lines[0]; line.LengthMinMs >= 5000 || line.LengthMs <= 5000 || line.Tx == "" {
		t.Errorf("the record %+v, want bounds that straddle 5000 ms and the transaction's identity", line)
	}
}

// A read of Postgres's view that fails is a coverage record with its error, and the transaction it
// was for, which the client then saw end after 5.3 s, is incomplete too: neither is ever a pass,
// and nothing claims the transaction long without Postgres's view.
func TestAFailedObservationIsACoverageRecordAndNeverAPass(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), true)
	// The observer's pool refuses every read from here on.
	store.Pool.observer.Close()
	if err := beginOnPool(context.Background(), store.Pool, 5300*time.Millisecond, false); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
	if got := kindsOf(lines); len(got) != 2 || got[0] != longtx.CoverageLine || got[1] != longtx.CoverageLine {
		t.Fatalf("want two coverage records, got %+v", lines)
	}
	if lines[0].Reason != longtx.ReasonFailed || lines[0].Error == "" {
		t.Errorf("the first record %+v, want the failed read and its error", lines[0])
	}
	if lines[1].Reason != longtx.ReasonUnresolved || lines[1].LengthMs < 5300 {
		t.Errorf("the second record %+v, want the transaction unresolved, at least 5300 ms at most", lines[1])
	}
}

// One failed read per episode is enough only when every acknowledgement still counts that
// episode. A later export span starts after the failure record and stops before the transaction
// ends: repeated failed reads over at least three acknowledgements must never pass it.
func TestFailedObservationsStayIncompleteAcrossAcknowledgements(t *testing.T) {
	t.Parallel()
	text := &logtest.Buffer{}
	var written io.Writer = text
	if *transactionWatchCapture != "" {
		written = io.MultiWriter(text, capturedWriter{})
	}
	watch := newTransactionWatch(slog.New(slog.NewTextHandler(written, nil)), 200*time.Millisecond)
	store, err := openWith(context.Background(), watchedDatabase(t), nil, watch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Pool.Close)
	store.Pool.observer.Close()
	tx, err := store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var snapshot string
	var failure time.Time
	var covered []longtx.Line
	testwait.Until(t, "three acknowledgements after the observation failed", func() (string, bool) {
		snapshot = text.String()
		failure, covered = time.Time{}, nil
		for _, line := range readLines(t, snapshot, time.Time{}, endOfTime) {
			if line.Kind == longtx.CoverageLine && line.Reason == longtx.ReasonFailed {
				if !failure.IsZero() {
					t.Fatalf("one failure episode wrote more than one record:\n%s", snapshot)
				}
				failure = line.Time
			}
			if line.Kind == longtx.CoveredLine && !failure.IsZero() && line.Time.After(failure) {
				covered = append(covered, line)
			}
		}
		return snapshot, len(covered) >= 3
	})
	for _, line := range covered {
		if line.Incomplete != 1 {
			t.Errorf("acknowledgement %+v, want one incomplete candidate", line)
		}
	}
	from, to := failure.Add(time.Nanosecond), covered[len(covered)-1].Time
	verdict, err := longtx.Judge([]longtx.Log{{Source: testSource, Reader: strings.NewReader(snapshot)}}, from, to, nil)
	if err != nil || verdict.Pass || len(verdict.Coverage) != 0 || len(verdict.Gaps) < 3 {
		t.Fatalf("later failed-observation span: %+v, %v\n%s", verdict, err, snapshot)
	}
	for _, gap := range verdict.Gaps {
		if gap.Reason != longtx.GapIncomplete {
			t.Errorf("gap %+v, want incomplete observation", gap)
		}
	}
}

// Feed changing-transaction views directly so this episode does not depend on racing Postgres.
// It counts from the first unsettled read, writes one coverage record at the third, stays counted
// over further acknowledgements, and clears only on a settled read or when the candidate ends.
func TestUnsettledObservationsStayIncompleteUntilSettledOrEnded(t *testing.T) {
	t.Parallel()
	text := &logtest.Buffer{}
	watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), time.Second)
	watch.observer.lifecycle(longtx.StartedMessage)
	conn := &watchedConn{watch: watch, pid: 1}
	conn.begin()
	t.Cleanup(func() {
		conn.mu.Lock()
		defer conn.mu.Unlock()
		conn.finish()
	})
	view := backendView{found: true, backendStart: time.Now(), xactStart: time.Now()}
	observe := func(readErr error) {
		now := time.Now()
		view.lower, view.upper = now, now
		conn.mu.Lock()
		conn.queuedFor = conn.cand.seq
		conn.mu.Unlock()
		conn.observed(view, now, now, readErr)
	}
	for range 5 {
		observe(nil)
		watch.observer.lifecycle(longtx.CoveredMessage)
	}
	lines := readLines(t, text.String(), time.Time{}, endOfTime)
	coverage := 0
	for _, line := range lines {
		if line.Kind == longtx.CoveredLine && line.Incomplete != 1 {
			t.Errorf("unsettled acknowledgement %+v, want one incomplete candidate", line)
		}
		if line.Kind == longtx.CoverageLine {
			coverage++
			if line.Reason != longtx.ReasonUnsettled {
				t.Errorf("coverage %+v, want unsettled", line)
			}
		}
	}
	if coverage != 1 {
		t.Errorf("unsettled episode wrote %d coverage records, want one", coverage)
	}
	view.vxid = "1/1"
	observe(nil)
	if got := watch.incomplete.Load(); got != 0 {
		t.Errorf("settled read leaves %d incomplete candidates, want none", got)
	}
	// A new failed episode gets its own coverage record after the previous one settles.
	observe(errors.New("first failed episode"))
	observe(nil)
	observe(errors.New("second failed episode"))
	if got := watch.incomplete.Load(); got != 1 {
		t.Errorf("failed read leaves %d incomplete candidates, want one", got)
	}
	conn.mu.Lock()
	conn.finish()
	conn.mu.Unlock()
	watch.observer.lifecycle(longtx.StoppedMessage)
	lines = readLines(t, text.String(), time.Time{}, endOfTime)
	failures := 0
	for _, line := range lines {
		if line.Kind == longtx.CoverageLine && line.Reason == longtx.ReasonFailed {
			failures++
		}
	}
	if failures != 2 || lines[len(lines)-1].Incomplete != 0 || watch.incomplete.Load() != 0 {
		t.Errorf("ending an incomplete candidate: %d failed episodes, stop %+v, count %d; want two, zero, zero",
			failures, lines[len(lines)-1], watch.incomplete.Load())
	}
}

// The observer never reads its own backend, so its own read still open at the first look is one
// coverage record and stays counted incomplete over every acknowledgement until it ends: a later
// span never passes while that read is unresolved.
func TestAnOwnReadStaysIncompleteAcrossAcknowledgementsUntilItEnds(t *testing.T) {
	t.Parallel()
	text := &logtest.Buffer{}
	watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), time.Second)
	watch.observer.lifecycle(longtx.StartedMessage)
	conn := &watchedConn{watch: watch, pid: 1, own: true}
	conn.begin()
	t.Cleanup(func() {
		conn.mu.Lock()
		defer conn.mu.Unlock()
		conn.finish()
	})
	for range 3 {
		conn.mu.Lock()
		conn.cand.due = time.Now()
		conn.mu.Unlock()
		conn.fire()
		watch.observer.lifecycle(longtx.CoveredMessage)
	}
	coverage, covered := 0, 0
	for _, line := range readLines(t, text.String(), time.Time{}, endOfTime) {
		switch line.Kind {
		case longtx.CoverageLine:
			coverage++
			if line.Reason != longtx.ReasonOwnRead {
				t.Errorf("coverage %+v, want the observer's own read", line)
			}
		case longtx.CoveredLine:
			covered++
			if line.Incomplete != 1 {
				t.Errorf("acknowledgement %+v while the own read is open, want one incomplete candidate", line)
			}
		}
	}
	if coverage != 1 || covered != 3 {
		t.Errorf("the own read wrote %d coverage records and %d acknowledgements, want one and three", coverage, covered)
	}
	conn.mu.Lock()
	conn.finish()
	conn.mu.Unlock()
	watch.observer.lifecycle(longtx.StoppedMessage)
	lines := readLines(t, text.String(), time.Time{}, endOfTime)
	if last := lines[len(lines)-1]; last.Kind != longtx.StoppedLine || last.Incomplete != 0 || watch.incomplete.Load() != 0 {
		t.Errorf("ending the own read: stop %+v, count %d; want zero, zero", last, watch.incomplete.Load())
	}
}

// The observer's own reads run on its own connection, which names itself, carries the watch like
// every other and the server's statement_timeout, which ends a statement held past it at the
// server. A read of the observer's own connection held past 4.5 s is a coverage record of its
// own: the observer never asks itself to read its own backend, so no read of it is queued.
func TestTheObserversOwnReadsAreBoundedTracedAndNeverObserveThemselves(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), false)
	ctx := context.Background()
	config := store.Pool.observer.Config()
	if config.MaxConns != observerPoolSize || config.ConnConfig.RuntimeParams["application_name"] != observerApplicationName ||
		config.ConnConfig.RuntimeParams["statement_timeout"] != "1000" || !holdsWatch(config.ConnConfig.Tracer) {
		t.Fatalf("the observer's pool: %d connections, settings %v, watched %t", config.MaxConns, config.ConnConfig.RuntimeParams, holdsWatch(config.ConnConfig.Tracer))
	}
	conn, err := store.Pool.observer.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	state, _ := conn.Conn().PgConn().CustomData()[transactionWatchKey].(*watchedConn)
	if state == nil || !state.own {
		t.Fatalf("the observer's connection carries no watch of its own connection: %+v", state)
	}
	var pgErr *pgconn.PgError
	if _, err := conn.Exec(ctx, `select pg_sleep(1.5)`); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("a statement of 1.5 s on the observer's connection: %v, want the server's statement timeout (57014)", err)
	}
	if _, err := conn.Exec(ctx, `select set_config('statement_timeout', '0', false)`); err != nil {
		t.Fatal(err)
	}
	reads := store.Pool.watch.observer.observations.Load()
	if _, err := conn.Exec(ctx, `select pg_sleep(4.8)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `select set_config('statement_timeout', $1, false)`, observerTimeout); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
	if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonOwnRead {
		t.Errorf("an observer read held 4.8 s: want one own-read coverage record, got %+v", lines)
	}
	if got := store.Pool.watch.observer.observations.Load(); got != reads {
		t.Errorf("the observer made %d reads while its own connection was held, want none", got-reads)
	}
}

// The observer reads its own login's backends with no grant beyond the login: a role that is no
// superuser and no member of pg_read_all_stats has its 5.2 s transaction proven long.
func TestTheObserverReadsItsOwnLoginsBackendsWithoutAStatisticsGrant(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	role, roleURL := plainRole(t, database)
	store, log := openWatched(t, roleURL, false)
	var superuser, stats bool
	if err := store.Pool.QueryRow(context.Background(),
		`select rolsuper, pg_has_role(current_user, 'pg_read_all_stats', 'member') from pg_roles where rolname = current_user`).Scan(&superuser, &stats); err != nil {
		t.Fatal(err)
	}
	if superuser || stats {
		t.Fatalf("role %s: superuser %t, pg_read_all_stats %t, want neither", role, superuser, stats)
	}
	if err := beginOnPool(context.Background(), store.Pool, 5200*time.Millisecond, false); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
	if got := kindsOf(lines); len(got) != 2 || got[0] != longtx.OpenLine || got[1] != longtx.EndLine {
		t.Fatalf("role %s's 5.2 s transaction: want its long record and its end, got %+v", role, lines)
	}
}

// plainRole is a login of the test's own on database, no superuser and in no role, dropped when
// the test ends, and the URL that logs in as it.
func plainRole(t *testing.T, database string) (string, string) {
	t.Helper()
	ctx := context.Background()
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	role := "observer_login_" + hex.EncodeToString(suffix[:])
	password := hex.EncodeToString(suffix[:]) + "-pw"
	admin, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, `create role `+role+` login password '`+password+`'`); err != nil {
		t.Fatalf("create role %s: %v", role, err)
	}
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), database)
		if err != nil {
			t.Errorf("drop role %s: %v", role, err)
			return
		}
		defer conn.Close(context.Background())
		if _, err := conn.Exec(context.Background(), `drop role `+role); err != nil {
			t.Errorf("drop role %s: %v", role, err)
		}
	})
	login, err := url.Parse(database)
	if err != nil || (login.Scheme != "postgres" && login.Scheme != "postgresql") {
		t.Fatalf("the test database is no postgres URL (%v)", err)
	}
	login.User = url.UserPassword(role, password)
	return role, login.String()
}

// A serving process's store writes its lifecycle records: one when its observer starts, one each
// interval, each naming the moment of the one before it, and one when it stops. With only short
// transactions run, the reading program finds the whole time covered, no record of a transaction
// and no coverage record, and passes it. A connection held open with a transaction past the pool's
// close leaves the stop record counting it, which the reading program does not pass.
func TestTheServerStoreWritesItsLifecycleAndShortWorkPasses(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	text := &logtest.Buffer{}
	var written io.Writer = text
	if *transactionWatchCapture != "" {
		written = io.MultiWriter(text, capturedWriter{})
	}
	logger := slog.New(slog.NewTextHandler(written, nil))
	opened, err := openWith(context.Background(), database, nil, newTransactionWatch(logger, 200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	// The test closes the store itself to read its stop record; this closes it where a step fails
	// first, and does nothing after that close.
	t.Cleanup(opened.Pool.Close)
	ctx := context.Background()
	for range 5 {
		for _, way := range transactionWays {
			if err := way.open(ctx, opened.Pool, 50*time.Millisecond, false); err != nil {
				t.Fatalf("%s: %v", way.name, err)
			}
		}
	}
	time.Sleep(500 * time.Millisecond)
	testwait.Returns(t, "the store's pools to close", opened.Pool.Close)
	lines := readLines(t, text.String(), time.Time{}, endOfTime)
	if lines[0].Kind != longtx.StartedLine || lines[len(lines)-1].Kind != longtx.StoppedLine || lines[len(lines)-1].Unresolved != 0 {
		t.Fatalf("the lifecycle: first %+v, last %+v, want the start first and a stop with nothing unresolved last", lines[0], lines[len(lines)-1])
	}
	// Judge exactly the lifecycle interval, using the timestamps the text log preserves.
	started, stopped := lines[0].Time, lines[len(lines)-1].Time
	verdict, err := longtx.Judge([]longtx.Log{{Source: testSource, Reader: strings.NewReader(text.String())}}, started, stopped, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !verdict.Pass || verdict.Acknowledgements < 2 {
		t.Fatalf("short work with full coverage: pass %t, %d acknowledgements, gaps %+v, coverage %+v, transactions %+v\n%s",
			verdict.Pass, verdict.Acknowledgements, verdict.Gaps, verdict.Coverage, verdict.Transactions, text.String())
	}
	for i := 1; i < len(lines); i++ {
		if !lines[i].From.Equal(lines[i-1].Time) {
			t.Errorf("record %d covers from %s, want the time of the record before it, %s", i, lines[i].From, lines[i-1].Time)
		}
	}

	held, err := openWith(context.Background(), database, nil, newTransactionWatch(logger, 200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(held.Pool.Close)
	conn, err := held.Pool.Dedicated(ctx, dedicatedApplicationName)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	// The log stamps each record to the millisecond (slog's text handler), and the held store's
	// stop record can come within the millisecond of this moment, so the window starts at the
	// millisecond's start: a later start would leave the stop record before it.
	from := time.Now().Truncate(time.Millisecond)
	testwait.Returns(t, "the held store's pools to close", held.Pool.Close)
	verdict, err = longtx.Judge([]longtx.Log{{Source: testSource, Reader: strings.NewReader(text.String())}}, from, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Pass || len(verdict.Gaps) == 0 || verdict.Gaps[0].Reason != longtx.GapUnresolved {
		t.Errorf("a stop with a transaction still open: pass %t, gaps %+v, want a stopped-unresolved gap", verdict.Pass, verdict.Gaps)
	}
}

// Open is the store of the seed and of the operator commands that write nothing: no watch
// follows it and it opens no observer.
func TestOpenFollowsNoTransactionAndOpensNoObserver(t *testing.T) {
	t.Parallel()
	opened, err := Open(context.Background(), watchedDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Pool.Close)
	if opened.Pool.watch != nil || opened.Pool.observer != nil || holdsWatch(opened.Pool.Config().ConnConfig.Tracer) {
		t.Errorf("Open's store: watch %v, observer pool %v, tracer watched %t; want none", opened.Pool.watch, opened.Pool.observer, holdsWatch(opened.Pool.Config().ConnConfig.Tracer))
	}
}
