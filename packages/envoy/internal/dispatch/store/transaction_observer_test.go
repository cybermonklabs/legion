package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/dispatch/longtx/longtxtest"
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

// unreadResponse runs one simple-protocol message of two statements on a connection of a watched
// store of the test's own and reads the first one's row alone: the second waits for an advisory
// lock the test holds. Once a read of the observer has found the transaction open, the test lets
// the lock go, which ends the transaction on the server while its answer waits unread. The end
// waits for that read because a read that a loaded runner makes late can otherwise find the
// transaction already gone, and then no read has found it open. With hold set, the test takes the
// observer's one connection before it lets the lock go, and gives it back 5.3 s after the
// transaction's xact_start, so the look due before 5 s comes late. The hold counts from xact_start,
// which the server sets after the traced call began, so the watch's own count from that call's
// start has passed 5 s too when the look answers, however late the call began. The answer is read
// 6.5 s after xact_start. The result is the log's records, with the transaction's xact_start and
// its end on the server, its backend's state_change, which the test reads on a connection of its
// own while the answer waits unread: once the client has it, the connection can run more and move
// state_change. A held run writes its records to the capture file too (transactionWatchCapture).
func unreadResponse(t *testing.T, hold bool) unread {
	t.Helper()
	database := watchedDatabase(t)
	store, log := openWatched(t, database, hold)
	ctx := context.Background()
	holder, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_lock(hashtext('transaction-watch-unread-response'))`); err != nil {
		t.Fatal(err)
	}
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	pid := int32(conn.Conn().PgConn().PID())
	watched, _ := conn.Conn().PgConn().CustomData()[transactionWatchKey].(*watchedConn)
	if watched == nil {
		t.Fatal("the store's connection carries no transaction watch")
	}
	rows, err := conn.Query(ctx, `select repeat('x', 65536); select pg_advisory_xact_lock(hashtext('transaction-watch-unread-response'))`,
		pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("read the first row: %v", rows.Err())
	}
	var result unread
	if err := holder.QueryRow(ctx, `select xact_start from pg_stat_activity where pid = $1`, pid).Scan(&result.xactStart); err != nil {
		t.Fatalf("read the transaction's xact_start: %v", err)
	}
	testwait.Until(t, "a read of the observer that finds the transaction open", func() (string, bool) {
		watched.mu.Lock()
		defer watched.mu.Unlock()
		return fmt.Sprintf("tracked %+v", watched.cand.tracked), watched.cand.tracked.valid
	})
	release := func() {}
	if hold {
		held, err := store.Pool.observer.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release = held.Release
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_unlock(hashtext('transaction-watch-unread-response'))`); err != nil {
		t.Fatal(err)
	}
	result.ended = testwait.Until(t, "the transaction's end on the server, its answer still unread", func() (time.Time, bool) {
		var state string
		var change *time.Time
		if err := holder.QueryRow(ctx, `select coalesce(state, ''), state_change from pg_stat_activity where pid = $1`, pid).Scan(&state, &change); err != nil {
			t.Fatalf("read the backend's state: %v", err)
		}
		if state != "idle" || change == nil {
			return time.Time{}, false
		}
		return *change, true
	})
	if hold {
		testwait.Span(t, time.Until(result.xactStart.Add(5300*time.Millisecond)), "the test keeps the observer's one connection until 5.3 s after the transaction's xact_start, so the look due before 5 s comes late; nothing of the observer shows the hold has lasted it")
		release()
	}
	testwait.Span(t, time.Until(result.xactStart.Add(6500*time.Millisecond)), "the answer is read 6.5 s after the transaction's xact_start, past its end on the server, a moment of the transaction's own time that no state of the run reports")
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	result.lines = readLines(t, log.text.String(), time.Time{}, endOfTime)
	return result
}

// unread is what unreadResponse found: the log's records, and the transaction's xact_start and its
// end, on the database's clock.
type unread struct {
	lines            []longtx.Line
	xactStart, ended time.Time
}

// A response the client leaves unread ends its server transaction unseen, here once the first read,
// at 4.5 s, has found it open. The look due 4.95 s after the candidate opened finds it gone while
// the client's bound on its length is still within 5 s, which proves it short: no record. Where
// that look answered late, the record such a look leaves (longtxtest.LateLookFaults), and never one
// that calls the transaction long.
func TestAnUnreadResponseThatEndsBeforeTheLookBefore5sLogsNothing(t *testing.T) {
	t.Parallel()
	reportFaults(t, longtxtest.LateLookFaults(unreadResponse(t, false).lines))
}

// A look answered past 5 s need not leave the length unresolved: the same backend's state_change,
// read with it idle and no transaction or transaction id, is no earlier than the transaction's
// end. Where the transaction ended on the server within 5 s of its xact_start, this bound is under
// 5 s even while its answer waits unread, and the record names the xact_start and the
// state_change the test read. The record is one the late-look allowance of a transaction that
// ended before 5 s takes. A loaded runner can hold the end past 5 s, and then neither read proved a
// side of 5 s: a correct watch leaves the transaction unresolved, in one record whose bounds
// straddle 5 s. A loaded runner can also make the first read come more than 5 s after the call
// began, and the watch then writes an unseen record of the transaction it found before its end's
// record: a transaction may have run and ended unseen before it (watchedConn.observed). The test
// takes that one record first, and judges the rest.
func TestAnUnreadResponseThatEndsWhileTheObserverIsHeldIsSettledByStateChange(t *testing.T) {
	t.Parallel()
	run := unreadResponse(t, true)
	length := run.ended.Sub(run.xactStart)
	t.Logf("the transaction ended on the server %s after its xact_start", length)
	lines := run.lines
	if len(lines) > 1 && lines[0].Kind == longtx.CoverageLine && lines[0].Reason == longtx.ReasonUnseen && lines[0].Tx == lines[1].Tx {
		lines = lines[1:]
	}
	if length > longtx.After {
		if len(lines) != 1 || !longtxtest.Straddles(lines[0]) {
			t.Fatalf("a transaction that ended on the server %s after its xact_start: want one unresolved record whose bounds straddle 5 s, got %+v", length, lines)
		}
		return
	}
	if len(lines) != 1 || lines[0].Kind != longtx.ShortLine || lines[0].Tx == "" || lines[0].XactStart != stamp(run.xactStart) ||
		lines[0].StateChange != stamp(run.ended) || lines[0].BoundMs < length.Milliseconds() || lines[0].BoundMs > longtx.After.Milliseconds() {
		t.Fatalf("want the unread transaction, which ended on the server %s after its xact_start %s at %s, settled within 5 s by that idle-state bound, got %+v",
			length, stamp(run.xactStart), stamp(run.ended), lines)
	}
	reportFaults(t, longtxtest.LateLookFaults(lines))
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
// With no evidence of a recent start, the old backend counts from its first unsettled read,
// writes one coverage record at the third, and clears on a settled read or the candidate's end.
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
	view := backendView{found: true, backendStart: time.Now().Add(-time.Hour), xactStart: time.Now(), before: "1/1", after: "1/2"}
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
		if line.Kind == longtx.CoveredLine && (line.Incomplete != 1 ||
			!strings.Contains(line.Candidates, "pid=1 backend_start="+stamp(view.backendStart)+" looks=1/1,1/2 earliest_start=")) {
			t.Errorf("unsettled acknowledgement %+v, want the incomplete candidate and both lock looks", line)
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

// The observer never reads a backend through that backend's own connection, so its own read still
// open at the first look is one coverage record and stays counted incomplete over every
// acknowledgement: a later span never passes while that read is unresolved. Once pgx has closed
// the connection, a read on a replacement that finds the same backend still there, or that fails,
// keeps it counted; the read that finds that backend gone ends it, and the next acknowledgement
// counts nothing incomplete. It runs in a bubble whose clock only the test moves.
func TestAnOwnReadStaysIncompleteAcrossAcknowledgementsUntilItEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		text := &logtest.Buffer{}
		watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), time.Second)
		watch.observer.lifecycle(longtx.StartedMessage)
		started := time.Now().Add(-time.Hour)
		conn := &watchedConn{watch: watch, pid: 1, own: true, backendStart: started}
		conn.begin()
		defer finishCandidate(conn)
		synctest.Sleep(firstLook)
		acknowledge := func() { watch.observer.lifecycle(longtx.CoveredMessage) }
		for range 3 {
			acknowledge()
		}
		conn.retire()
		synctest.Wait()
		at := time.Now().Add(100 * time.Millisecond)
		observeAt(conn, goneView(started, at), at, at, nil)
		acknowledge()
		at = at.Add(retryLook)
		observeAt(conn, backendView{}, at, at, errors.New("the replacement connection could not open"))
		acknowledge()
		at = at.Add(retryLook)
		observeAt(conn, backendView{}, at, at, nil)
		acknowledge()
		watch.observer.lifecycle(longtx.StoppedMessage)
		var reasons []string
		var incomplete []int64
		for _, line := range readLines(t, text.String(), time.Time{}, endOfTime) {
			switch line.Kind {
			case longtx.CoverageLine:
				reasons = append(reasons, line.Reason)
			case longtx.CoveredLine, longtx.StoppedLine:
				incomplete = append(incomplete, line.Incomplete)
			}
		}
		if want := []string{longtx.ReasonOwnRead, longtx.ReasonFailed, longtx.ReasonUnresolved}; !slices.Equal(reasons, want) {
			t.Errorf("coverage records %v, want %v: the own read, the replacement's failed read, and the end found past 5 s", reasons, want)
		}
		if want := []int64{1, 1, 1, 1, 1, 0, 0}; !slices.Equal(incomplete, want) {
			t.Errorf("the acknowledgements and the stop record count %v incomplete, want %v", incomplete, want)
		}
		if watch.incomplete.Load() != 0 || watch.unresolved.Load() != 0 {
			t.Errorf("after the end: %d incomplete, %d unresolved, want neither", watch.incomplete.Load(), watch.unresolved.Load())
		}
	})
}

// The observer's own reads run on its own connection, which names itself, carries the watch like
// every other and the server's statement_timeout, which ends a statement held past it at the
// server. Each own connection reads its backend's start as it connects, and that read opens no
// candidate. A read of the observer's own connection held past 4.5 s is a coverage record of its
// own: the observer never asks to read a backend through that backend's live connection, so no
// read of it is queued and the connection is not retired.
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
	if recorded, actual := recordedStart(state), backendStartOf(t, store, conn.Conn().PgConn().PID()); !recorded.Equal(actual) {
		t.Errorf("the observer's connection recorded its backend's start as %s, Postgres gives %s", recorded, actual)
	}
	fresh, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open an own connection apart from the pool: %v", err)
	}
	defer fresh.Close(ctx)
	freshState, _ := fresh.PgConn().CustomData()[transactionWatchKey].(*watchedConn)
	if freshState == nil || !freshState.own {
		t.Fatalf("a connection of the observer's configuration carries no watch of its own connection: %+v", freshState)
	}
	freshState.mu.Lock()
	candidates := freshState.cand.seq
	freshState.mu.Unlock()
	if actual := backendStartOf(t, store, fresh.PgConn().PID()); candidates != 0 || freshState.active.Load() || freshState.pending.Load() != 0 ||
		!recordedStart(freshState).Equal(actual) {
		t.Errorf("a new own connection: %d candidates, one open %t, %d messages unanswered, backend start %s (Postgres gives %s); want its start read and no candidate",
			candidates, freshState.active.Load(), freshState.pending.Load(), recordedStart(freshState), actual)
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
	state.mu.Lock()
	queued, retired := state.queued, state.retired
	state.mu.Unlock()
	if queued || retired {
		t.Errorf("the observer's live connection held past 4.5 s: a read of it queued %t, retired %t; want neither", queued, retired)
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

// recordedStart is the backend start the watch recorded for conn.
func recordedStart(conn *watchedConn) time.Time {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	return conn.backendStart
}

// backendStartOf is the start Postgres gives the backend of pid, read on the store's shared pool.
func backendStartOf(t *testing.T, store *Store, pid uint32) time.Time {
	t.Helper()
	var started time.Time
	if err := store.Pool.QueryRow(context.Background(), `select backend_start from pg_stat_get_activity($1)`, int32(pid)).Scan(&started); err != nil {
		t.Fatalf("read the start of backend %d: %v", pid, err)
	}
	return started
}

// reportFaults fails t with each of faults, the faults of a check that must pass.
func reportFaults(t *testing.T, faults []string) {
	t.Helper()
	for _, fault := range faults {
		t.Error(fault)
	}
}

// requireFails fails t when faults, those of a check given input a correct observer never writes,
// are none: the negative control what names.
func requireFails(t *testing.T, what string, faults []string) {
	t.Helper()
	if len(faults) == 0 {
		t.Errorf("negative control %s: the check passed, want it to fail", what)
		return
	}
	t.Logf("negative control %s fails as it should: %s", what, faults[0])
}

// finishCandidate closes conn's candidate, as the ReadyForQuery that ends its work would.
func finishCandidate(conn *watchedConn) {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	conn.finish()
}

// observeAt hands conn's candidate a read sent at sent and answered at answered that found view,
// or that failed with readErr, as the observer hands each candidate the read it made for it.
func observeAt(conn *watchedConn, view backendView, sent, answered time.Time, readErr error) {
	conn.mu.Lock()
	conn.queuedFor = conn.cand.seq
	conn.mu.Unlock()
	conn.observed(view, sent, answered, readErr)
}

// dueOf is when the next read of conn's candidate is due.
func dueOf(conn *watchedConn) time.Time {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	return conn.cand.due
}

// openView is a read's view of the backend that started at started holding the transaction vxid,
// open since xact, its snapshot taken at at on the database's clock; goneView is that backend
// with no transaction open.
func openView(started, xact time.Time, vxid string, at time.Time) backendView {
	return backendView{found: true, backendStart: started, xactStart: xact, vxid: vxid, lower: at, upper: at}
}

func goneView(started, at time.Time) backendView {
	return backendView{found: true, backendStart: started, lower: at, upper: at}
}

// lookCandidate opens a candidate on a watched connection of pid 7, for a test inside a synctest
// bubble, and answers it, its watch's log, the moment it opened and its backend's start. Its
// transaction, 3/9, begins as it opens, and the database's clock is the client's.
func lookCandidate() (*watchedConn, *logtest.Buffer, time.Time, time.Time) {
	text := &logtest.Buffer{}
	conn := &watchedConn{watch: newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), 0), pid: 7}
	conn.begin()
	return conn, text, time.Now(), time.Now().Add(-time.Hour)
}

// A candidate is first read 4.5 s after it opens. While its transaction is not proven long, the
// read that finds it makes one more look due 4.95 s after its earliest start, and the look after
// that comes 1 ms past the moment its proven age reaches 5 s; once it is proven long, each later
// mark's read comes 20 ms past that mark, within the confirmed half second. It runs in a bubble
// whose clock only the test moves, each read answered at the moment the test names.
func TestTheObserverLooksBeforeAndAfterTheThreshold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, text, epoch, started := lookCandidate()
		defer finishCandidate(conn)
		at := func(ms int) time.Time { return epoch.Add(time.Duration(ms) * time.Millisecond) }
		if due := dueOf(conn); !due.Equal(at(4500)) {
			t.Errorf("the first read is due %s after the candidate opened, want 4.5 s", due.Sub(epoch))
		}
		for _, step := range []struct {
			name          string
			answered, due int
		}{
			{"the first read finds the transaction 4.5 s old: the look before 5 s", 4500, 4950},
			{"the look before 5 s proves 4.95 s: the read 1 ms past 5 s", 4950, 5001},
			{"the read at 5.001 s proves it long: the confirmed half second", 5001, 5501},
			{"a read at 9.7 s: 20 ms past the 10 s mark", 9700, 10020},
		} {
			observeAt(conn, openView(started, epoch, "3/9", at(step.answered)), at(step.answered), at(step.answered), nil)
			if due := dueOf(conn); !due.Equal(at(step.due)) {
				t.Errorf("%s: the next read is due %s after the candidate opened, want %s", step.name, due.Sub(epoch), at(step.due).Sub(epoch))
			}
		}
		if lines := readLines(t, text.String(), time.Time{}, endOfTime); len(lines) != 1 || lines[0].Kind != longtx.OpenLine || lines[0].AgeMs != 5001 {
			t.Errorf("the records %+v, want the one long-transaction record at 5001 ms", lines)
		}
	})
}

// A read is judged by its own times, never by when it was due: four candidates, each with its look
// before 5 s due at 4.95 s, get that read answered differently. On time at 4.96 s, finding the
// transaction gone, it proves it short and writes nothing. At 5.2 s, finding it gone, it cannot,
// and writes an unresolved record from 4500 to 5200 ms. At 5.2 s, finding it open with a snapshot
// at 5.2 s, it proves it long. At 5.2 s, finding it open with a snapshot taken at 4.98 s, it proves
// neither, and the next read is due from that evidence, 21 ms after the answer. The short check is
// then held to the late read that found the transaction gone, and the long check to the one whose
// snapshot is short of 5 s: each must fail.
func TestALateLookUsesItsEvidenceTimesNotItsDeadline(t *testing.T) {
	t.Parallel()
	look := func(t *testing.T, answered, snapshot time.Duration, open bool) (lines []longtx.Line, due time.Duration) {
		synctest.Test(t, func(t *testing.T) {
			conn, text, epoch, started := lookCandidate()
			defer finishCandidate(conn)
			first := epoch.Add(firstLook)
			observeAt(conn, openView(started, epoch, "3/9", first), first, first, nil)
			if due := dueOf(conn).Sub(epoch); due != beforeLook {
				t.Fatalf("the look before 5 s is due %s after the candidate opened, want %s", due, beforeLook)
			}
			view := goneView(started, epoch.Add(snapshot))
			if open {
				view = openView(started, epoch, "3/9", epoch.Add(snapshot))
			}
			observeAt(conn, view, epoch.Add(beforeLook), epoch.Add(answered), nil)
			lines, due = readLines(t, text.String(), time.Time{}, endOfTime), dueOf(conn).Sub(epoch)
		})
		return lines, due
	}
	short := func(lines []longtx.Line) []string {
		if len(lines) > 0 {
			return []string{fmt.Sprintf("want no record of a transaction proven short, got %+v", lines)}
		}
		return nil
	}
	long := func(lines []longtx.Line) []string {
		if len(lines) != 1 || lines[0].Kind != longtx.OpenLine || lines[0].AgeMs != 5200 {
			return []string{fmt.Sprintf("want one long-transaction record at 5200 ms, got %+v", lines)}
		}
		return nil
	}
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	onTime, _ := look(t, ms(4960), ms(4955), false)
	lateGone, _ := look(t, ms(5200), ms(5195), false)
	lateLong, _ := look(t, ms(5200), ms(5200), true)
	lateShortOfIt, due := look(t, ms(5200), ms(4980), true)
	reportFaults(t, short(onTime))
	if len(lateGone) != 1 || lateGone[0].Kind != longtx.CoverageLine || lateGone[0].Reason != longtx.ReasonUnresolved ||
		lateGone[0].LengthMinMs != 4500 || lateGone[0].LengthMs != 5200 || lateGone[0].Tx == "" {
		t.Errorf("the late read that found the transaction gone: want one unresolved record of 4500 to 5200 ms naming it, got %+v", lateGone)
	}
	reportFaults(t, long(lateLong))
	reportFaults(t, short(lateShortOfIt))
	if due != ms(5221) {
		t.Errorf("after the late read whose snapshot proves 4.98 s, the next read is due %s after the candidate opened, want 5.221 s", due)
	}
	requireFails(t, "the short check of the late read that found the transaction gone", short(lateGone))
	requireFails(t, "the long check of the late read whose snapshot is short of 5 s", long(lateShortOfIt))
}

// A transaction that ends between the look before 5 s and the look after it stays unresolved
// coverage, never long and never silence: its ReadyForQuery at 5.009 s, or the look after 5 s
// finding it gone at 5.011 s, leaves one record of its identity with bounds from 4950 ms to 5009 or
// 5011 ms. The look after 5 s that still finds it open, its snapshot at 5.002 s, writes its
// long-transaction record and then its end instead, and the unresolved check fails on those.
func TestAnEndBetweenTheThresholdLooksRemainsUnresolved(t *testing.T) {
	t.Parallel()
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	between := func(t *testing.T, after func(conn *watchedConn, epoch, started time.Time)) (lines []longtx.Line, tx string) {
		synctest.Test(t, func(t *testing.T) {
			conn, text, epoch, started := lookCandidate()
			defer finishCandidate(conn)
			for _, at := range []time.Duration{firstLook, beforeLook} {
				observeAt(conn, openView(started, epoch, "3/9", epoch.Add(at)), epoch.Add(at), epoch.Add(at), nil)
			}
			after(conn, epoch, started)
			lines, tx = readLines(t, text.String(), time.Time{}, endOfTime), longtx.TxID(7, started, "3/9")
		})
		return lines, tx
	}
	unresolved := func(lines []longtx.Line, tx string, most int64) []string {
		if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonUnresolved ||
			lines[0].LengthMinMs != 4950 || lines[0].LengthMs != most || lines[0].Tx != tx {
			return []string{fmt.Sprintf("want one unresolved record of %s from 4950 to %d ms, got %+v", tx, most, lines)}
		}
		return nil
	}
	t.Run("its ReadyForQuery at 5.009 s", func(t *testing.T) {
		lines, tx := between(t, func(conn *watchedConn, epoch, _ time.Time) { conn.ready('I', epoch.Add(ms(5009))) })
		reportFaults(t, unresolved(lines, tx, 5009))
	})
	t.Run("the look after 5 s finding it gone at 5.011 s", func(t *testing.T) {
		lines, tx := between(t, func(conn *watchedConn, epoch, started time.Time) {
			observeAt(conn, goneView(started, epoch.Add(ms(5005))), epoch.Add(ms(5001)), epoch.Add(ms(5011)), nil)
		})
		reportFaults(t, unresolved(lines, tx, 5011))
	})
	t.Run("the look after 5 s finding it still open", func(t *testing.T) {
		lines, tx := between(t, func(conn *watchedConn, epoch, started time.Time) {
			observeAt(conn, openView(started, epoch, "3/9", epoch.Add(ms(5002))), epoch.Add(ms(5001)), epoch.Add(ms(5002)), nil)
			conn.ready('I', epoch.Add(ms(5300)))
		})
		if len(lines) != 2 || lines[0].Kind != longtx.OpenLine || lines[0].AgeMs != 5002 || lines[0].Tx != tx ||
			lines[1].Kind != longtx.EndLine || lines[1].Tx != tx || lines[1].LengthMinMs != 5002 || lines[1].LengthMs != 5300 ||
			lines[1].End != longtx.Commit || lines[1].Seen != longtx.SeenReady {
			t.Errorf("want %s's long-transaction record at 5002 ms and its end of 5002 to 5300 ms by its commit, got %+v", tx, lines)
		}
		requireFails(t, "the unresolved check of the transaction the look after 5 s found open", unresolved(lines, tx, 5300))
	})
}

// scriptedBackend is a read of backend 7 elapsed after its candidate opened: the view it answers,
// of the backend that started at started, its transaction 3/9 begun as the candidate opened at
// epoch where it holds one, or the error it fails with.
type scriptedBackend func(elapsed time.Duration, started, epoch time.Time) (backendView, error)

// scriptedResult is what scriptedRun saw: the log's text, the moment of each read after the
// candidate opened, the backend's start, and the watch's counts at the end, of coverage records,
// incomplete candidates and unresolved ones.
type scriptedResult struct {
	text                             string
	reads                            []time.Duration
	started                          time.Time
	failures, incomplete, unresolved int64
}

// scriptedRun watches one candidate of backend 7 with the evidence threshold at evidenceAfter,
// zero for none, in a bubble whose clock only the test moves: its observer runs, each read
// answered by script at once, the database's clock the client's, and the candidate ends with its
// ReadyForQuery ends after it opened. multi marks its message as one of several statements.
func scriptedRun(t *testing.T, evidenceAfter time.Duration, multi bool, ends time.Duration, script scriptedBackend) scriptedResult {
	t.Helper()
	var result scriptedResult
	synctest.Test(t, func(t *testing.T) {
		text := &logtest.Buffer{}
		watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), 0)
		watch.process = "scripted"
		watch.evidenceAfter = evidenceAfter
		started, epoch := time.Now().Add(-time.Hour), time.Now()
		var mu sync.Mutex
		watch.observer.readBackends = func(_ context.Context, pids []int32) (map[uint32]backendView, error) {
			if len(pids) == 0 {
				return nil, nil
			}
			elapsed := time.Since(epoch)
			mu.Lock()
			result.reads = append(result.reads, elapsed)
			mu.Unlock()
			view, err := script(elapsed, started, epoch)
			if err != nil {
				return nil, err
			}
			view.pid = 7
			return map[uint32]backendView{7: view}, nil
		}
		watch.observer.start(nil)
		conn := scriptedCandidate(watch, multi)
		synctest.Sleep(ends)
		conn.ready('I', time.Now())
		watch.observer.stop()
		result.text, result.started = text.String(), started
		result.failures, result.incomplete, result.unresolved = watch.observer.failures.Load(), watch.incomplete.Load(), watch.unresolved.Load()
	})
	return result
}

// scriptedCandidate opens a candidate on a watched connection of pid 7 on watch, its message one
// of several statements where multi is set, as lookCandidate opens one: from a frame of its own, so
// the candidate's path names the frame that called it.
func scriptedCandidate(watch *transactionWatch, multi bool) *watchedConn {
	conn := &watchedConn{watch: watch, pid: 7}
	conn.multi.Store(multi)
	conn.begin()
	return conn
}

// openUntil is a backend whose transaction is open until end and gone after it.
func openUntil(end time.Duration) scriptedBackend {
	return func(elapsed time.Duration, started, epoch time.Time) (backendView, error) {
		if elapsed < end {
			return openView(started, epoch, "3/9", epoch.Add(elapsed)), nil
		}
		return goneView(started, epoch.Add(elapsed)), nil
	}
}

// transactionLogText is text less its evidence records: what the transaction log writes.
func transactionLogText(text string) string {
	lines := strings.SplitAfter(text, "\n")
	return strings.Join(slices.DeleteFunc(lines, func(line string) bool {
		return strings.Contains(line, `msg="`+longtx.EvidenceMessage+`"`)
	}), "")
}

// The evidence threshold changes nothing of the transaction log: each candidate below, watched
// once with no threshold and once with it at 2.5 s, writes the same transaction log, byte for
// byte, and ends with the same counts of coverage records, incomplete candidates and unresolved
// ones, while with the threshold it has one evidence record of 3/9, proven open at least 2.5 s. A
// transaction of 6 s gets its long-transaction record, its end, and its evidence; one of 3 s its
// evidence alone; evidence looks that fail, or that find the backend's transaction changing, from
// 2 s to 3 s write no coverage record and count nothing incomplete, and the look after them
// writes the evidence; and a transaction of a message of several statements, whose start only
// its first read bounds, gets its evidence from the candidate's own read at 4.95 s, and ends
// unresolved either way. Where every read answers, the threshold adds exactly the two evidence
// looks: at 2.45 s, and 1 ms past the moment the age it proved there reaches 2.5 s. It runs in
// bubbles whose clock only the test moves, each read answered by a script.
func TestTheEvidenceThresholdLeavesTheTransactionLogAsItIs(t *testing.T) {
	t.Parallel()
	const threshold = 2500 * time.Millisecond
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	failing := func(elapsed time.Duration, started, epoch time.Time) (backendView, error) {
		if elapsed >= 2*time.Second && elapsed < ms(3100) {
			return backendView{}, errors.New("the scripted read fails")
		}
		return openUntil(6*time.Second)(elapsed, started, epoch)
	}
	changing := func(elapsed time.Duration, started, epoch time.Time) (backendView, error) {
		if elapsed >= 2*time.Second && elapsed < 3*time.Second {
			return unsettledView(started, epoch.Add(elapsed)), nil
		}
		return openUntil(6*time.Second)(elapsed, started, epoch)
	}
	for _, row := range []struct {
		name   string
		multi  bool
		ends   time.Duration
		script scriptedBackend
		// looks is the evidence looks the threshold adds, where every read answers.
		looks []time.Duration
	}{
		{name: "a transaction of 6 s", ends: 6 * time.Second, script: openUntil(6 * time.Second), looks: []time.Duration{ms(2450), ms(2501)}},
		{name: "a transaction of 3 s", ends: 3 * time.Second, script: openUntil(3 * time.Second), looks: []time.Duration{ms(2450), ms(2501)}},
		{name: "evidence looks that fail from 2 s to 3.1 s", ends: 6 * time.Second, script: failing},
		{name: "evidence looks that find the transaction changing from 2 s to 3 s", ends: 6 * time.Second, script: changing},
		{name: "a transaction of a message of several statements", multi: true, ends: 6 * time.Second, script: openUntil(6 * time.Second)},
	} {
		t.Run(row.name, func(t *testing.T) {
			off := scriptedRun(t, 0, row.multi, row.ends, row.script)
			on := scriptedRun(t, threshold, row.multi, row.ends, row.script)
			if got, want := transactionLogText(on.text), off.text; got != want {
				t.Errorf("with the threshold the transaction log reads\n%s\nwant, as without it,\n%s", got, want)
			}
			if on.failures != off.failures || on.incomplete != off.incomplete || on.unresolved != off.unresolved {
				t.Errorf("with the threshold %d coverage records, %d incomplete, %d unresolved; without it %d, %d, %d",
					on.failures, on.incomplete, on.unresolved, off.failures, off.incomplete, off.unresolved)
			}
			if evidence := evidenceEntries(t, off.text); len(evidence) > 0 {
				t.Errorf("with no threshold the evidence records %+v", evidence)
			}
			evidence := evidenceEntries(t, on.text)
			if len(evidence) != 1 || evidence[0].Attributes[longtx.TxKey] != longtx.TxID(7, on.started, "3/9") {
				t.Fatalf("with the threshold the evidence records %+v, want one of %s", evidence, longtx.TxID(7, on.started, "3/9"))
			}
			reportFaults(t, evidenceFaults(evidence[0], threshold))
			if row.looks != nil {
				if want := slices.Sorted(slices.Values(append(slices.Clone(off.reads), row.looks...))); !slices.Equal(on.reads, want) {
					t.Errorf("with the threshold the reads came at %v, want %v: those without it, %v, and the evidence looks %v", on.reads, want, off.reads, row.looks)
				}
			}
		})
	}
}

// A transaction that ends before an evidence look proves it open 2.5 s has no evidence record,
// with the evidence threshold at 2.5 s: one the look at 2.45 s finds 2.45 s old and the look after
// it finds gone at 2.501 s, its candidate open on until 3 s, and one whose ReadyForQuery comes at
// 2.47 s, between the two looks. The control is the transaction the look at 2.501 s still finds
// open: it has its record, and the no-record check fails on it. It runs in bubbles whose clock
// only the test moves, each read answered by a script.
func TestATransactionGoneBetweenTheEvidenceLooksHasNoEvidenceRecord(t *testing.T) {
	t.Parallel()
	const threshold = 2500 * time.Millisecond
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	none := func(result scriptedResult) []string {
		if evidence := evidenceEntries(t, result.text); len(evidence) > 0 || result.text != "" {
			return []string{fmt.Sprintf("want no record of a transaction gone before a look proved it 2.5 s old, got\n%s", result.text)}
		}
		return nil
	}
	gone := scriptedRun(t, threshold, false, 3*time.Second, openUntil(ms(2470)))
	reportFaults(t, none(gone))
	if want := []time.Duration{ms(2450), ms(2501)}; !slices.Equal(gone.reads, want) {
		t.Errorf("the reads came at %v, want the evidence looks %v", gone.reads, want)
	}
	reportFaults(t, none(scriptedRun(t, threshold, false, ms(2470), openUntil(ms(2470)))))
	open := scriptedRun(t, threshold, false, 3*time.Second, openUntil(ms(2520)))
	if evidence := evidenceEntries(t, open.text); len(evidence) != 1 || evidence[0].Attributes[longtx.AgeKey] != "2501" {
		t.Errorf("the transaction the look at 2.501 s found open: evidence records %+v, want one at age_ms 2501", evidence)
	}
	requireFails(t, "the no-record check of the transaction the look at 2.501 s found open", none(open))
}

// A retired candidate of the observer's own connection ends only once a read on a replacement
// proves its old backend gone: the pid absent, or held by a backend of another start. The same
// backend still there, idle or in a transaction, keeps the candidate open and counted incomplete,
// read again 250 ms later. Its own-read record, written at 4.5 s, stays; ended past 5 s it is
// unresolved coverage too; and another retirement, or a read after the end, changes no count. It
// runs in a bubble whose clock only the test moves.
func TestARetiredOwnReadFinishesOnlyWhenItsBackendIdentityIsGone(t *testing.T) {
	t.Parallel()
	for _, gone := range []struct {
		name string
		view func(started, at time.Time) backendView
	}{
		{"its pid absent", func(time.Time, time.Time) backendView { return backendView{} }},
		{"its pid held by a backend of another start", func(started, at time.Time) backendView { return goneView(started.Add(time.Second), at) }},
	} {
		t.Run(gone.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				text := &logtest.Buffer{}
				watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), 0)
				started := time.Now().Add(-time.Hour)
				conn := &watchedConn{watch: watch, pid: 7, own: true, backendStart: started}
				conn.begin()
				defer finishCandidate(conn)
				epoch := time.Now()
				synctest.Sleep(firstLook)
				conn.retire()
				synctest.Wait()
				watch.observer.mu.Lock()
				queued := slices.Contains(watch.observer.queue, conn)
				watch.observer.mu.Unlock()
				if !queued {
					t.Fatal("the retirement queued no read of the old backend")
				}
				counts := func() (bool, int64, int64) {
					conn.mu.Lock()
					defer conn.mu.Unlock()
					return conn.cand.open, watch.incomplete.Load(), watch.unresolved.Load()
				}
				at := epoch.Add(4600 * time.Millisecond)
				for _, still := range []string{"idle", "in a transaction"} {
					view := goneView(started, at)
					if still == "in a transaction" {
						view = openView(started, epoch, "3/9", at)
					}
					observeAt(conn, view, at, at, nil)
					if open, incomplete, unresolved := counts(); !open || incomplete != 1 || unresolved != 1 || !dueOf(conn).Equal(at.Add(retryLook)) {
						t.Errorf("the old backend still there, %s: open %t, %d incomplete, %d unresolved, next read %s after; want it open, counted, and read again %s after",
							still, open, incomplete, unresolved, dueOf(conn).Sub(at), retryLook)
					}
					at = at.Add(retryLook)
				}
				end := epoch.Add(5200 * time.Millisecond)
				observeAt(conn, gone.view(started, end), end, end, nil)
				conn.retire()
				observeAt(conn, backendView{}, end, end, nil)
				if open, incomplete, unresolved := counts(); open || incomplete != 0 || unresolved != 0 {
					t.Errorf("the old backend gone: open %t, %d incomplete, %d unresolved; want it ended and nothing counted", open, incomplete, unresolved)
				}
				lines := readLines(t, text.String(), time.Time{}, endOfTime)
				if len(lines) != 2 || lines[0].Reason != longtx.ReasonOwnRead || lines[1].Reason != longtx.ReasonUnresolved ||
					lines[1].LengthMinMs != 0 || lines[1].LengthMs != 5200 {
					t.Errorf("the records %+v, want the own read and then an unresolved record of 0 to 5200 ms", lines)
				}
			})
		})
	}
}

// A read that fails proves nothing about a retired own connection's backend: the candidate stays
// open and counted incomplete, with one failed record for the episode, and is read again 250 ms
// later, however many reads fail. A read that then finds the backend gone ends it, and as that
// comes within 5 s of its start it writes nothing more. It runs in a bubble whose clock only the
// test moves.
func TestAnOwnReadErrorDoesNotProveItsBackendEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		text := &logtest.Buffer{}
		watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), 0)
		conn := &watchedConn{watch: watch, pid: 7, own: true, backendStart: time.Now().Add(-time.Hour)}
		conn.begin()
		defer finishCandidate(conn)
		synctest.Sleep(time.Second)
		conn.retire()
		synctest.Wait()
		open := func() bool {
			conn.mu.Lock()
			defer conn.mu.Unlock()
			return conn.cand.open
		}
		at := time.Now()
		for range 3 {
			at = at.Add(retryLook)
			observeAt(conn, backendView{}, at, at, errors.New("the replacement connection could not open"))
			if !open() || watch.incomplete.Load() != 1 || !dueOf(conn).Equal(at.Add(retryLook)) {
				t.Errorf("after a failed read: open %t, %d incomplete, next read %s after; want it open, counted, and read again %s after",
					open(), watch.incomplete.Load(), dueOf(conn).Sub(at), retryLook)
			}
		}
		if lines := readLines(t, text.String(), time.Time{}, endOfTime); len(lines) != 1 || lines[0].Reason != longtx.ReasonFailed || lines[0].Error == "" {
			t.Errorf("the records %+v, want one failed record with its error", lines)
		}
		at = at.Add(retryLook)
		observeAt(conn, backendView{}, at, at, nil)
		if open() || watch.incomplete.Load() != 0 {
			t.Errorf("the read that found the backend gone: open %t, %d incomplete; want it ended and nothing counted", open(), watch.incomplete.Load())
		}
		if lines := readLines(t, text.String(), time.Time{}, endOfTime); len(lines) != 1 {
			t.Errorf("the records %+v, want the failed record alone", lines)
		}
	})
}

// The observer starts a read no sooner than 10 ms after the one before it started, and puts every
// request made meanwhile in it. Forty requests 3 ms apart make reads at least 10 ms apart, each
// backend in one of them, and no read of nothing but the one that warms the connection. A read
// that takes 35 ms lets the next start as it ends, holding the requests made during it, and the one
// after that waits its 10 ms again: no missed interval is made up. With no request, no read starts.
// While requests come each millisecond, the lifecycle records keep their interval, and a stop waits
// for the read in progress alone. A test reader stands in for the pool, in a bubble whose clock only
// the test moves.
func TestTheObserverBatchesDueCandidatesWithinItsReadRate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		text := &logtest.Buffer{}
		watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), 100*time.Millisecond)
		observer := watch.observer
		type read struct {
			at   time.Time
			pids []int32
			took time.Duration
		}
		var mu sync.Mutex
		var reads []read
		took := func(n int) time.Duration {
			if n == 3 {
				return 35 * time.Millisecond
			}
			return 2 * time.Millisecond
		}
		observer.readBackends = func(ctx context.Context, pids []int32) (map[uint32]backendView, error) {
			mu.Lock()
			r := read{at: time.Now(), pids: slices.Clone(pids), took: took(len(reads))}
			reads = append(reads, r)
			mu.Unlock()
			select {
			case <-time.After(r.took):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return nil, nil
		}
		readsSoFar := func() []read {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(reads)
		}
		begun := time.Now()
		observer.start(nil)
		for i := range 40 {
			synctest.Sleep(3 * time.Millisecond)
			observer.request(&watchedConn{watch: watch, pid: uint32(i + 1)})
		}
		lastRequest := time.Now()
		synctest.Sleep(time.Second)
		staggered := readsSoFar()
		if len(staggered) < 6 || !staggered[0].at.Equal(begun) || len(staggered[0].pids) != 0 {
			t.Fatalf("the reads %+v, want the warm read of no backend at the start, then reads of the requests", staggered)
		}
		seen := map[int32]int{}
		for i, r := range staggered[1:] {
			if len(r.pids) == 0 {
				t.Errorf("read %d, at %s, asked about no backend", i+1, r.at.Sub(begun))
			}
			if gap := r.at.Sub(staggered[i].at); gap < observerBatchInterval {
				t.Errorf("read %d started %s after the one before it, under %s", i+1, gap, observerBatchInterval)
			}
			if r.at.After(lastRequest.Add(observerBatchInterval)) {
				t.Errorf("read %d started %s after the last request", i+1, r.at.Sub(lastRequest))
			}
			for _, pid := range r.pids {
				seen[pid]++
			}
		}
		for pid := int32(1); pid <= 40; pid++ {
			if seen[pid] != 1 {
				t.Errorf("backend %d was in %d reads, want one", pid, seen[pid])
			}
		}
		if slow, next := staggered[3], staggered[4]; !next.at.Equal(slow.at.Add(slow.took)) || len(next.pids) < 10 {
			t.Errorf("after a read of %s from %s, the next started at %s holding %d backends; want it at once, holding every request made meanwhile",
				slow.took, slow.at.Sub(begun), next.at.Sub(begun), len(next.pids))
		}

		mu.Lock()
		took = func(int) time.Duration { return 4 * time.Millisecond }
		reads = nil
		mu.Unlock()
		steady := time.Now()
		requesting := make(chan struct{})
		go func() {
			defer close(requesting)
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for i := range 1000 {
				<-tick.C
				observer.request(&watchedConn{watch: watch, pid: uint32(1000 + i)})
			}
		}()
		synctest.Sleep(500 * time.Millisecond)
		stopping := time.Now()
		observer.stop()
		if waited := time.Since(stopping); waited > 4*time.Millisecond {
			t.Errorf("the stop waited %s while requests kept coming, want at most the 4 ms read in progress", waited)
		}
		<-requesting
		steadyReads := readsSoFar()
		for i := 1; i < len(steadyReads); i++ {
			if gap := steadyReads[i].at.Sub(steadyReads[i-1].at); gap < observerBatchInterval {
				t.Errorf("under steady requests, read %d started %s after the one before it, under %s", i, gap, observerBatchInterval)
			}
		}
		covered := 0
		for _, line := range readLines(t, text.String(), steady, stopping) {
			if line.Kind == longtx.CoveredLine {
				covered++
			}
		}
		if covered < 4 {
			t.Errorf("%d lifecycle records in the 500 ms of steady requests, want at least 4 at their 100 ms interval", covered)
		}
	})
}

// The observer's own connection, whose backend the server ends (pg_terminate_backend) while its
// own transaction is open, fails its next statement and closes. Its candidate is retired: while
// no replacement connection can open, the database refusing connections, every read fails, with
// one failed record for the episode, and every acknowledgement counts the candidate incomplete, so
// the reading program does not pass their span. Once a replacement opens and reads the old backend
// gone, the candidate ends, and every later acknowledgement counts nothing incomplete, so their
// span passes. The replacement is another backend, whose start the watch read as it connected.
func TestAFatalObserverConnectionRecoversWithoutPoisoningLaterCoverage(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	parsed, err := url.Parse(database)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatal("the test database URL does not parse")
	}
	name := pgx.Identifier{strings.TrimPrefix(parsed.Path, "/")}.Sanitize()
	text := &logtest.Buffer{}
	watch := newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), 200*time.Millisecond)
	store, err := openWith(context.Background(), database, nil, watch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the store's pools to come back, so they close", store.Pool.Close)
	})
	ctx := context.Background()
	admin := adminDatabaseURL(t)
	adminConn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatalf("connect to the server's administrative database: %v", err)
	}
	defer adminConn.Close(ctx)
	// allow takes a connection of its own, so the cleanup that allows connections again still has
	// one after the test's administrative connection has closed.
	allow := func(allowed bool) error {
		conn, err := pgx.Connect(ctx, admin.String())
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		_, err = conn.Exec(ctx, "alter database "+name+" allow_connections "+strconv.FormatBool(allowed))
		return err
	}
	held, err := store.Pool.observer.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := held.Conn().PgConn().CustomData()[transactionWatchKey].(*watchedConn)
	old, oldStart := held.Conn().PgConn().PID(), time.Time{}
	if state != nil {
		oldStart = recordedStart(state)
	}
	tx, err := held.Begin(ctx)
	if err != nil || state == nil || !state.own || oldStart.IsZero() {
		held.Release()
		t.Fatalf("open a transaction on the observer's connection: %v; watch %+v", err, state)
	}
	if err := allow(false); err != nil {
		held.Release()
		t.Fatalf("refuse connections to the test's database: %v", err)
	}
	t.Cleanup(func() {
		if err := allow(true); err != nil {
			t.Errorf("allow connections to the test's database again: %v", err)
		}
	})
	var signalled bool
	if err := adminConn.QueryRow(ctx, `select pg_terminate_backend($1)`, int32(old)).Scan(&signalled); err != nil || !signalled {
		held.Release()
		t.Fatalf("end the observer's backend %d: %t, %v", old, signalled, err)
	}
	testwait.Until(t, "the ended backend to leave", func() (string, bool) {
		var left bool
		if err := adminConn.QueryRow(ctx, `select not exists (select from pg_stat_activity where pid = $1)`, int32(old)).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("backend %d still listed", old), left
	})
	commitErr := tx.Commit(ctx)
	closed := held.Conn().IsClosed()
	held.Release()
	failedFrom := time.Now()
	if commitErr == nil || !closed {
		t.Fatalf("the commit on the ended backend: %v, the connection closed %t; want an error and the connection closed", commitErr, closed)
	}
	t.Logf("the commit on the ended backend: %v", commitErr)
	outage := testwait.Until(t, "three acknowledgements while no replacement connection can open", func() ([]longtx.Line, bool) {
		covered := coveredAfter(t, text.String(), failedFrom)
		return covered, len(covered) >= 3
	})[:3]
	for _, line := range outage {
		if line.Incomplete != 1 {
			t.Errorf("acknowledgement %+v while no replacement can open, want one incomplete candidate", line)
		}
	}
	state.mu.Lock()
	open, retired := state.cand.open, state.retired
	state.mu.Unlock()
	if !open || !retired {
		t.Errorf("while no replacement can open, the candidate is open %t and retired %t, want both", open, retired)
	}
	var failed []longtx.Line
	for _, line := range readLines(t, text.String(), time.Time{}, endOfTime) {
		if line.Kind == longtx.CoverageLine {
			failed = append(failed, line)
		}
	}
	if len(failed) != 1 || failed[0].Reason != longtx.ReasonFailed || failed[0].Error == "" {
		t.Errorf("coverage records %+v while no replacement can open, want one failed record with its error", failed)
	}
	if err := allow(true); err != nil {
		t.Fatalf("allow connections to the test's database again: %v", err)
	}
	testwait.Until(t, "a replacement connection to read the old backend gone", func() (string, bool) {
		incomplete := watch.incomplete.Load()
		return fmt.Sprintf("%d incomplete", incomplete), incomplete == 0
	})
	settled := time.Now()
	later := testwait.Until(t, "three acknowledgements after the old backend was read gone", func() ([]longtx.Line, bool) {
		covered := coveredAfter(t, text.String(), settled)
		return covered, len(covered) >= 3
	})[:3]
	for _, line := range later {
		if line.Incomplete != 0 {
			t.Errorf("acknowledgement %+v after the old backend was read gone, want nothing incomplete", line)
		}
	}
	replacement, err := store.Pool.observer.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	replacementState, _ := replacement.Conn().PgConn().CustomData()[transactionWatchKey].(*watchedConn)
	pid := replacement.Conn().PgConn().PID()
	replacement.Release()
	if replacementState == nil {
		t.Fatal("the replacement connection carries no watch")
	}
	var actual time.Time
	if err := adminConn.QueryRow(ctx, `select backend_start from pg_stat_get_activity($1)`, int32(pid)).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	if recorded := recordedStart(replacementState); (pid == old && recorded.Equal(oldStart)) || !recorded.Equal(actual) {
		t.Errorf("the replacement is backend %d started %s (Postgres gives %s), the old one %d started %s; want another backend, its start recorded",
			pid, recorded, actual, old, oldStart)
	}
	snapshot := text.String()
	if verdict, err := longtx.Judge([]longtx.Log{{Source: testSource, Reader: strings.NewReader(snapshot)}}, failedFrom, outage[2].Time, nil); err != nil || verdict.Pass {
		t.Errorf("the span of the outage's acknowledgements: %+v, %v; want no pass", verdict, err)
	}
	if verdict, err := longtx.Judge([]longtx.Log{{Source: testSource, Reader: strings.NewReader(snapshot)}}, later[0].Time, later[2].Time, nil); err != nil || !verdict.Pass {
		t.Errorf("the span of the acknowledgements after the old backend was read gone: pass %t, gaps %+v, coverage %+v, %v; want a pass\n%s",
			verdict.Pass, verdict.Gaps, verdict.Coverage, err, snapshot)
	}
}

// coveredAfter is each acknowledgement of text written after after.
func coveredAfter(t *testing.T, text string, after time.Time) []longtx.Line {
	t.Helper()
	var covered []longtx.Line
	for _, line := range readLines(t, text, time.Time{}, endOfTime) {
		if line.Kind == longtx.CoveredLine && line.Time.After(after) {
			covered = append(covered, line)
		}
	}
	return covered
}

// The observer reads its own login's backends with no grant beyond the login: a role that is no
// superuser and no member of pg_read_all_stats has its transaction held past 5 s
// (pastThresholdHold) proven long.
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
	if err := beginOnPool(context.Background(), store.Pool, pastThresholdHold, false); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
	if got := kindsOf(lines); len(got) != 2 || got[0] != longtx.OpenLine || got[1] != longtx.EndLine {
		t.Fatalf("role %s's transaction of %s: want its long record and its end, got %+v", role, pastThresholdHold, lines)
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
// and no coverage record, and passes it; with no evidence threshold set, the log holds no evidence
// record either. A connection held open with a transaction past the pool's close leaves the stop
// record counting it, which the reading program does not pass.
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
	testwait.Until(t, "two coverage records of the store's lifecycle", func() (int, bool) {
		covered := 0
		for _, line := range readLines(t, text.String(), time.Time{}, endOfTime) {
			if line.Kind == longtx.CoveredLine {
				covered++
			}
		}
		return covered, covered >= 2
	})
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
	if evidence := evidenceEntries(t, text.String()); len(evidence) > 0 {
		t.Errorf("with no evidence threshold set, the store logged the evidence records %+v", evidence)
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
// follows it and it opens no observer, given the evidence threshold or not.
func TestOpenFollowsNoTransactionAndOpensNoObserver(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	for _, opts := range [][]OpenOption{nil, {WithTransactionEvidenceAfter(2500 * time.Millisecond)}} {
		opened, err := Open(context.Background(), database, opts...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(opened.Pool.Close)
		if opened.Pool.watch != nil || opened.Pool.observer != nil || holdsWatch(opened.Pool.Config().ConnConfig.Tracer) {
			t.Errorf("Open's store with %d options: watch %v, observer pool %v, tracer watched %t; want none", len(opts), opened.Pool.watch, opened.Pool.observer, holdsWatch(opened.Pool.Config().ConnConfig.Tracer))
		}
	}
}

// captureBackend reads one backend of a connection of the test's own, apart from store's pools,
// through store's observer, as the observer reads every backend: once while the connection holds a
// transaction, and once after it committed and, where after is not empty, ran after too, so that
// the backend went idle that much later. Each answers as Postgres's view had it.
func captureBackend(t *testing.T, store *Store, database, after string) (open, idle backendView) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	pid := conn.PgConn().PID()
	read := func() backendView {
		views, err := store.Pool.watch.observer.read(ctx, []int32{int32(pid)})
		if err != nil {
			t.Fatalf("read backend %d: %v", pid, err)
		}
		return views[pid]
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	open = read()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if after != "" {
		if _, err := conn.Exec(ctx, after); err != nil {
			t.Fatal(err)
		}
	}
	idle = read()
	if !open.found || open.vxid == "" || open.xactStart.IsZero() || !idle.found || !idle.xactStart.IsZero() ||
		idle.idleSince.IsZero() || !idle.backendStart.Equal(open.backendStart) || idle.pid != pid {
		t.Fatalf("backend %d: read in its transaction %+v, read idle %+v; want it open, then the same backend idle", pid, open, idle)
	}
	return open, idle
}

// boundRecords is what a candidate of pid 7 writes, inside a synctest bubble, when its first read,
// 4.5 s after it opened, finds open, the transaction it tracks, and its next, answered 5.3 s after
// it opened, finds later: by the client's clock the transaction's length lies on both sides of
// 5 s.
func boundRecords(t *testing.T, open, later backendView) []longtx.Line {
	t.Helper()
	var lines []longtx.Line
	synctest.Test(t, func(t *testing.T) {
		conn, text, epoch, _ := lookCandidate()
		defer finishCandidate(conn)
		first, late := epoch.Add(firstLook), epoch.Add(5300*time.Millisecond)
		observeAt(conn, open, first, first, nil)
		observeAt(conn, later, late, late, nil)
		lines = readLines(t, text.String(), time.Time{}, endOfTime)
	})
	return lines
}

// within is whether bound, in whole milliseconds, is length rounded up.
func within(bound int64, length time.Duration) bool {
	return time.Duration(bound)*time.Millisecond >= length && time.Duration(bound-1)*time.Millisecond < length
}

// A captured backend found idle, with no transaction and no transaction id, changed state no
// earlier than the end of the transaction a read found it hold, so its state_change less that
// transaction's xact_start bounds the transaction's length. A bound within 5 s settles a straddle:
// one short record naming the state_change, the xact_start and the bound, and no coverage record.
func TestAnIdleBackendsStateChangeSettlesAStraddleShort(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	store, _ := openWatched(t, database, false)
	open, idle := captureBackend(t, store, database, "")
	lines := boundRecords(t, open, idle)
	if len(lines) != 1 || lines[0].Kind != longtx.ShortLine || lines[0].Tx != longtx.TxID(7, open.backendStart, open.vxid) ||
		lines[0].StateChange != stamp(idle.idleSince) || lines[0].XactStart != stamp(open.xactStart) ||
		!within(lines[0].BoundMs, idle.idleSince.Sub(open.xactStart)) || lines[0].BoundMs > 5000 {
		t.Fatalf("backend idle since %s after a transaction from %s: want one short record of %s naming both and their bound, got %+v",
			idle.idleSince, open.xactStart, longtx.TxID(7, open.backendStart, open.vxid), lines)
	}
}

// The same backend, idle only after a statement more than 5 s past its transaction's start: the
// bound is above 5 s, which says nothing of which side of 5 s the transaction ended on. It stays an
// unresolved coverage record, never a long transaction, naming the bound that did not settle it.
func TestAnIdleBackendsStateChangePast5sLeavesTheStraddleUnresolved(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	store, _ := openWatched(t, database, false)
	open, idle := captureBackend(t, store, database, "select pg_sleep(5.1)")
	lines := boundRecords(t, open, idle)
	if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonUnresolved ||
		lines[0].LengthMinMs >= 5000 || lines[0].LengthMs <= 5000 || lines[0].StateChange != stamp(idle.idleSince) ||
		lines[0].XactStart != stamp(open.xactStart) || !within(lines[0].BoundMs, idle.idleSince.Sub(open.xactStart)) ||
		lines[0].BoundMs <= 5000 {
		t.Fatalf("backend idle since %s, more than 5 s after a transaction from %s: want one unresolved record naming both and their bound, got %+v",
			idle.idleSince, open.xactStart, lines)
	}
}

// An idle backend of another start, which a read of the tracked backend's pid finds once that
// backend is gone, bounds nothing of the tracked transaction, though its state_change would: the
// straddle stays unresolved and names no state_change. The tracked backend's own idle read, with a
// later state_change than the other's, settles the same straddle short.
func TestAnotherBackendsStateChangeDoesNotSettleAStraddle(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	store, _ := openWatched(t, database, false)
	open, own := captureBackend(t, store, database, "")
	_, other := captureBackend(t, store, database, "")
	if lines := boundRecords(t, open, own); len(lines) != 1 || lines[0].Kind != longtx.ShortLine {
		t.Fatalf("the transaction's own backend idle: want its short record, got %+v", lines)
	}
	lines := boundRecords(t, open, other)
	if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonUnresolved ||
		lines[0].StateChange != "" || lines[0].BoundMs != 0 {
		t.Fatalf("a backend of another start found idle: want one unresolved record naming no state_change, got %+v", lines)
	}
}

// unsettledView is a read of the backend started at started that found its transaction changing:
// the first look at its lock found 3/9 and the second 3/10, the snapshot taken at at on the
// database's clock, or, with at zero, with no time a look could read.
func unsettledView(started, at time.Time) backendView {
	return backendView{found: true, pid: 7, backendStart: started, xactStart: started.Add(time.Minute),
		before: "3/9", after: "3/10", lower: at, upper: at}
}

// An unsettled read hides nothing where no transaction the backend can hold at the read began
// 5 s or more before it. Only looks at the backend bound that: here the read before it, which
// found 3/9 open since the candidate opened, on the database's clock. A read under 5 s past that
// start is not incomplete; one 5 s or more past it is; one whose snapshot time no look could read
// gives no bound and is; and a candidate unsettled across 5 s is incomplete from the first read
// at or past it. Each runs in a bubble whose clock only the test moves.
func TestAnUnsettledReadIsIncompleteOnlyWhereItsBackendMayHoldA5sTransaction(t *testing.T) {
	t.Parallel()
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	for _, row := range []struct {
		name       string
		reads      []time.Duration
		unbounded  bool
		incomplete []int64
	}{
		{"a young candidate", []time.Duration{ms(4900)}, false, []int64{0}},
		{"a bound 5 s before the read", []time.Duration{ms(5000)}, false, []int64{1}},
		{"no readable bound", []time.Duration{ms(4900)}, true, []int64{1}},
		{"crossing 5 s while unsettled", []time.Duration{ms(4900), ms(4950), ms(5000), ms(5050)}, false, []int64{0, 0, 1, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				conn, _, epoch, started := lookCandidate()
				defer finishCandidate(conn)
				first := epoch.Add(firstLook)
				observeAt(conn, openView(started, epoch, "3/9", first), first, first, nil)
				for i, after := range row.reads {
					at := epoch.Add(after)
					view := unsettledView(started, at)
					if row.unbounded {
						view.lower, view.upper = time.Time{}, time.Time{}
					}
					observeAt(conn, view, at, at, nil)
					if got := conn.watch.incomplete.Load(); got != row.incomplete[i] {
						t.Errorf("an unsettled read %s after the transaction began: %d incomplete, want %d", after, got, row.incomplete[i])
					}
				}
			})
		})
	}
}

// protocolCandidate is a connection of pid 7, its backend started an hour ago and identified, whose
// protocol the watch follows whole through a writer and a reader of the test's own, for a test
// inside a synctest bubble: write is the client sending message, and answer the server's
// ReadyForQuery of status.
func protocolCandidate(t *testing.T) (conn *watchedConn, write func(pgproto3.FrontendMessage), answer func(byte)) {
	conn = &watchedConn{watch: newTransactionWatch(slog.New(slog.DiscardHandler), 0), pid: 7, whole: true,
		backendStart: time.Now().Add(-time.Hour)}
	conn.connected.Store(true)
	writer := &protocolWriter{Writer: io.Discard, conn: conn}
	reader := &protocolReader{conn: conn}
	write = func(message pgproto3.FrontendMessage) {
		encoded, err := message.Encode(nil)
		if err == nil {
			_, err = writer.Write(encoded)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	answer = func(status byte) {
		encoded, err := (&pgproto3.ReadyForQuery{TxStatus: status}).Encode(nil)
		if err != nil {
			t.Fatal(err)
		}
		reader.scan(encoded)
	}
	return conn, write, answer
}

// readUnsettledAt hands conn's candidate an unsettled read of its backend answered now whose
// snapshot no look could time, so that only the client's sends can bound it, and answers how many
// candidates are incomplete after it.
func readUnsettledAt(conn *watchedConn) int64 {
	conn.mu.Lock()
	view := unsettledView(conn.backendStart, time.Time{})
	conn.mu.Unlock()
	at := time.Now()
	observeAt(conn, view, at, at, nil)
	return conn.watch.incomplete.Load()
}

// A BEGIN pipelined behind a query, sent before the query's ReadyForQuery 'I' came, starts its
// transaction no earlier than its own send, which bounds it: the first message the 'I' does not
// answer, not the first sent after the 'I' came. Measured to each read's answer, the read 4.9 s
// after the BEGIN's send is not incomplete, and the one 5 s after is, where the 'I”s arrival would
// still be 4.5 s back.
func TestAPipelinedBeginGetsNoLaterBoundThanItsOwnSend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, write, answer := protocolCandidate(t)
		defer finishCandidate(conn)
		write(&pgproto3.Query{String: "select 1"})
		synctest.Sleep(time.Second)
		write(&pgproto3.Query{String: "begin"})
		sent := time.Now()
		synctest.Sleep(500 * time.Millisecond)
		answer('I')
		answer('T')
		synctest.Sleep(time.Until(sent.Add(4900 * time.Millisecond)))
		if got := readUnsettledAt(conn); got != 0 {
			t.Errorf("4.9 s after the BEGIN's send: %d incomplete, want none", got)
		}
		synctest.Sleep(time.Until(sent.Add(5 * time.Second)))
		if got := readUnsettledAt(conn); got != 1 {
			t.Errorf("5 s after the BEGIN's send, 4.5 s after the 'I' came: %d incomplete, want one", got)
		}
	})
}

// A connection whose ReadyForQuery 'I' the watch has not seen gives no bound from the client's
// sends, however recent its only message.
func TestAConnectionWithNoObservedIdleAnswerGetsNoClientBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, write, _ := protocolCandidate(t)
		defer finishCandidate(conn)
		write(&pgproto3.Query{String: "begin"})
		synctest.Sleep(time.Second)
		if got := readUnsettledAt(conn); got != 1 {
			t.Errorf("1 s after the only message, with no 'I' seen: %d incomplete, want one", got)
		}
	})
}

// The client's sends bound only the backend the watch identified for the connection: the pid of
// its BackendKeyData, with the start the watch held for it before the read. A read of another pid,
// or of a backend whose start the watch learns only from that read, gets no bound from them, where
// the matched backend's read 1 s after the BEGIN's send is not incomplete.
func TestAMismatchedBackendGetsNoClientBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		pid        uint32
		identified bool
		incomplete int64
	}{
		{"the matched backend", 7, true, 0},
		{"another pid", 8, true, 1},
		{"a start not held before the read", 7, false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				conn, write, answer := protocolCandidate(t)
				defer finishCandidate(conn)
				write(&pgproto3.Query{String: "select 1"})
				answer('I')
				write(&pgproto3.Query{String: "begin"})
				answer('T')
				synctest.Sleep(time.Second)
				view := unsettledView(conn.backendStart, time.Time{})
				view.pid = row.pid
				if !row.identified {
					conn.mu.Lock()
					conn.backendStart = time.Time{}
					conn.mu.Unlock()
				}
				at := time.Now()
				observeAt(conn, view, at, at, nil)
				if got := conn.watch.incomplete.Load(); got != row.incomplete {
					t.Errorf("%d incomplete, want %d", got, row.incomplete)
				}
			})
		})
	}
}
