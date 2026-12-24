package store

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// spanThreshold is the span threshold of the span records' tests, the one the recipe sets.
const spanThreshold = time.Second

// spanRecords is each span record of text, a test's log, as longtx.Each reads it: the open records
// and the end records, each in the log's order.
func spanRecords(t *testing.T, text string) (opened, ended []longtx.Entry) {
	t.Helper()
	if err := longtx.Each(strings.NewReader(text), testSource, func(entry longtx.Entry) {
		switch entry.Message {
		case longtx.SpanOpenMessage:
			opened = append(opened, entry)
		case longtx.SpanEndMessage:
			ended = append(ended, entry)
		}
	}); err != nil {
		t.Fatalf("read the log: %v", err)
	}
	return opened, ended
}

// spanFaults is how entry, a span record, falls short of one written at threshold: its span the id
// its process and pid make with a number after them, its exempt exempt, its span_start a time in
// UTC to the microsecond, its threshold_ms threshold, and an initiating_path.
func spanFaults(entry longtx.Entry, threshold time.Duration, exempt bool) []string {
	attributes := entry.Attributes
	var faults []string
	prefix := attributes[longtx.ProcessKey] + "/" + attributes[longtx.PIDKey] + "/"
	if _, err := strconv.ParseUint(strings.TrimPrefix(attributes[longtx.SpanKey], prefix), 10, 64); attributes[longtx.ProcessKey] == "" ||
		attributes[longtx.PIDKey] == "" || !strings.HasPrefix(attributes[longtx.SpanKey], prefix) || err != nil {
		faults = append(faults, fmt.Sprintf("span %q is not <process>/<pid>/<seq> of process %q and pid %q",
			attributes[longtx.SpanKey], attributes[longtx.ProcessKey], attributes[longtx.PIDKey]))
	}
	if attributes[longtx.ExemptKey] != strconv.FormatBool(exempt) {
		faults = append(faults, fmt.Sprintf("exempt %q, want %t", attributes[longtx.ExemptKey], exempt))
	}
	faults = append(faults, microsecondFaults(longtx.SpanStartKey, attributes[longtx.SpanStartKey])...)
	if want := strconv.FormatInt(threshold.Milliseconds(), 10); attributes[longtx.ThresholdKey] != want {
		faults = append(faults, fmt.Sprintf("threshold_ms %q, want %s", attributes[longtx.ThresholdKey], want))
	}
	if attributes[longtx.InitiatingPathKey] == "" {
		faults = append(faults, "no initiating_path")
	}
	return faults
}

// microsecondFaults is how value, the attribute key of a span record, falls short of a time in RFC
// 3339 in UTC to the microsecond.
func microsecondFaults(key, value string) []string {
	if _, err := time.Parse(spanLayout, value); err != nil || len(value) != len("2006-01-02T15:04:05.000000Z") || !strings.HasSuffix(value, "Z") {
		return []string{fmt.Sprintf("%s %q is no time in RFC 3339 in UTC to the microsecond", key, value)}
	}
	return nil
}

// spanEndFaults is how ended, the end record of the span whose open record is opened, falls short
// of an end by end at least least after the span's start: every attribute of the open record the
// same, a span_end in UTC to the microsecond no earlier than its span_start, a length_us of at
// least least, and end.
func spanEndFaults(opened, ended longtx.Entry, end string, least time.Duration) []string {
	var faults []string
	for _, key := range []string{longtx.ProcessKey, longtx.ExemptKey, longtx.SpanKey, longtx.PIDKey, longtx.BackendStartKey,
		longtx.ApplicationKey, longtx.SpanStartKey, longtx.ThresholdKey, longtx.InitiatingPathKey} {
		if ended.Attributes[key] != opened.Attributes[key] {
			faults = append(faults, fmt.Sprintf("the end record's %s is %q, the open record's %q", key, ended.Attributes[key], opened.Attributes[key]))
		}
	}
	faults = append(faults, microsecondFaults(longtx.SpanEndKey, ended.Attributes[longtx.SpanEndKey])...)
	started, _ := time.Parse(spanLayout, opened.Attributes[longtx.SpanStartKey])
	if finished, err := time.Parse(spanLayout, ended.Attributes[longtx.SpanEndKey]); err == nil && finished.Before(started) {
		faults = append(faults, fmt.Sprintf("span_end %s is before span_start %s", finished, started))
	}
	if length, err := strconv.ParseInt(ended.Attributes[longtx.LengthUSKey], 10, 64); err != nil || length < least.Microseconds() {
		faults = append(faults, fmt.Sprintf("length_us %q, want at least %d", ended.Attributes[longtx.LengthUSKey], least.Microseconds()))
	}
	if ended.Attributes[longtx.EndKey] != end {
		faults = append(faults, fmt.Sprintf("end %q, want %q", ended.Attributes[longtx.EndKey], end))
	}
	return faults
}

// oneSpan fails unless log holds one span open record and one end record, which it answers. A
// span's end record is written before the call that ended it returns: at the ReadyForQuery that
// call reads, or at its end where it left its connection closed (lost), so no caller waits for it.
func oneSpan(t *testing.T, log *logtest.Buffer) (opened, ended longtx.Entry) {
	t.Helper()
	open, end := spanRecords(t, log.String())
	if len(open) != 1 || len(end) != 1 {
		t.Fatalf("want one span open record and one end record, got %v and %v", open, end)
	}
	return open[0], end[0]
}

// With the span threshold at 1 s, a transaction held no time writes no span record, and one held
// 1.5 s and committed writes its span's open record and its end record, end=commit, its length at
// least the hold: each names the pid and the backend start pg_stat_activity gives its backend, is
// not exempt, and has the test that opened it first on its initiating_path. The transaction log's
// reader reads no record of either.
func TestASpanPastTheThresholdWritesItsOpenAndEndRecordsAndAShortOneNone(t *testing.T) {
	t.Parallel()
	const hold = 1500 * time.Millisecond
	store, log := openWatched(t, watchedDatabase(t), false, WithTransactionSpansAfter(spanThreshold))
	ctx := context.Background()
	if err := beginOnPool(ctx, store.Pool, 0, false); err != nil {
		t.Fatalf("a transaction held no time: %v", err)
	}
	if opened, ended := spanRecords(t, log.text.String()); len(opened)+len(ended) > 0 {
		t.Fatalf("a transaction held no time wrote the span records %v and %v", opened, ended)
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	var pid int
	var backendStart time.Time
	if err := tx.QueryRow(ctx, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&pid, &backendStart); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("read the transaction's backend: %v", err)
	}
	testwait.Span(t, hold, "the transaction is held open this long, past the span threshold, the stimulus the span records are measured against; nothing of the watch shows the hold has lasted it")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	opened, ended := oneSpan(t, log.text)
	for _, fault := range append(spanFaults(opened, spanThreshold, false), spanEndFaults(opened, ended, longtx.Commit, hold)...) {
		t.Error(fault)
	}
	if attributes := opened.Attributes; attributes[longtx.PIDKey] != strconv.Itoa(pid) || attributes[longtx.BackendStartKey] != spanStamp(backendStart) {
		t.Errorf("the span names pid %s and backend_start %s, want %d and %s", attributes[longtx.PIDKey], attributes[longtx.BackendStartKey], pid, spanStamp(backendStart))
	}
	if path := opened.Attributes[longtx.InitiatingPathKey]; !strings.HasPrefix(path, "dispatch/store."+t.Name()+" < ") {
		t.Errorf("initiating_path %q does not start with the test that opened the transaction", path)
	}
	if lines := readLines(t, log.text.String(), time.Time{}, endOfTime); len(lines) > 0 {
		t.Errorf("the transaction log's reader read %+v from a log that holds span records alone", lines)
	}
}

// A transaction held past the span threshold and rolled back ends its span with end=rollback.
func TestASpanPastTheThresholdThatRollsBackEndsRollback(t *testing.T) {
	t.Parallel()
	const hold = 1200 * time.Millisecond
	store, log := openWatched(t, watchedDatabase(t), false, WithTransactionSpansAfter(spanThreshold))
	if err := beginOnPool(context.Background(), store.Pool, hold, true); err != nil {
		t.Fatalf("hold the transaction and roll it back: %v", err)
	}
	opened, ended := oneSpan(t, log.text)
	for _, fault := range append(spanFaults(opened, spanThreshold, false), spanEndFaults(opened, ended, longtx.Rollback, hold)...) {
		t.Error(fault)
	}
}

// A span's end record counts the round trips its connection made on the wire while the span was
// open, and none outside it. On one connection, at a threshold of a nanosecond, which every span
// reaches, a statement before the transactions and one after them each write round_trips=1, and
// each transaction between them, its BEGIN and its COMMIT 1 each, writes:
//   - 9 for a query cold on the connection, 2: pgx prepares it, then runs it, its rows read in many
//     reads that count once; the same query again, 1, its statement prepared; an exec cold on the
//     connection, 2, its prepare and its run; and a savepoint and its release, 1 each;
//   - 4 for a batch of two statements cold on the connection, 2: their prepares in one round trip,
//     then the batch in one;
//   - 4 or 5 for a copy, 2 or 3: the describe of its columns, then its start and its rows. pgx sends
//     the rows without waiting for the server's answer to the start, so that answer counts as a
//     round trip of its own only where pgx reads it before it sends the rows.
//
// Controls: the count of each traced call as one round trip, and a count of every read.
func TestASpanEndRecordCountsTheRoundTripsOfItsTransactionAlone(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), false, WithTransactionSpansAfter(time.Nanosecond))
	ctx := context.Background()
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("a statement before the transactions: %v", err)
	}
	for _, work := range []func(pgx.Tx) error{
		func(tx pgx.Tx) error {
			// Two hundred rows of a kilobyte each take many reads of the connection.
			for range 2 {
				rows, err := tx.Query(ctx, `select n, repeat('x', 1000) from generate_series(1, $1) n`, 200)
				if err != nil {
					return err
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `insert into transaction_watch_copy (n) values ($1)`, 1); err != nil {
				return err
			}
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			return savepoint.Commit(ctx)
		},
		func(tx pgx.Tx) error {
			batch := &pgx.Batch{}
			batch.Queue(`select $1::int`, 1)
			batch.Queue(`select $1::int + 1`, 1)
			return tx.SendBatch(ctx, batch).Close()
		},
		func(tx pgx.Tx) error {
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"transaction_watch_copy"}, []string{"n"}, pgx.CopyFromRows([][]any{{2}, {3}}))
			return err
		},
	} {
		if err := pgx.BeginFunc(ctx, conn, work); err != nil {
			t.Fatalf("a transaction: %v", err)
		}
	}
	if _, err := conn.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("a statement after the transactions: %v", err)
	}
	pid := strconv.FormatUint(uint64(conn.Conn().PgConn().PID()), 10)
	_, ended := spanRecords(t, log.text.String())
	var trips []string
	for _, entry := range ended {
		if entry.Attributes[longtx.PIDKey] == pid && strings.HasPrefix(entry.Attributes[longtx.InitiatingPathKey], "dispatch/store."+t.Name()+" < ") {
			trips = append(trips, entry.Attributes[longtx.RoundTripsKey])
		}
	}
	if len(trips) != 5 || !slices.Equal(trips[:3], []string{"1", "9", "4"}) || (trips[3] != "4" && trips[3] != "5") || trips[4] != "1" {
		t.Errorf("the spans of the statement before the transactions, the three transactions and the statement after them wrote round_trips %q, want 1, 9, 4, 4 or 5, and 1", trips)
	}
}

// A transaction well under the span threshold writes its end record alone once its round trips
// reach the span round-trip threshold. At a span threshold of 1 s and a round-trip threshold of 70,
// the most longtx.SpanRoundTripsCeiling allows, a transaction of 71 round trips (its BEGIN, 69
// statements and its COMMIT) writes one end record and no open record, with round_trips=71, its
// length under the threshold and its opener first on its initiating_path; one of 69 writes nothing.
//
// Control: endSpan writing nothing for a span under the threshold, whatever its round trips.
func TestAShortTransactionOfManyRoundTripsWritesItsEndRecordAlone(t *testing.T) {
	t.Parallel()
	if ceiling := longtx.SpanRoundTripsCeiling(spanThreshold); ceiling != 70 {
		t.Fatalf("the round-trip ceiling at a span threshold of %v is %d, want 70", spanThreshold, ceiling)
	}
	store, log := openWatched(t, watchedDatabase(t), false, WithTransactionSpansAfter(spanThreshold), WithTransactionSpansRoundTripsAfter(70))
	ctx := context.Background()
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	for _, statements := range []int{69, 67} {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		for range statements {
			if _, err := tx.Exec(ctx, `select 1`); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("a statement of the transaction: %v", err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	opened, ended := spanRecords(t, log.text.String())
	var mine []longtx.Entry
	for _, entry := range append(opened, ended...) {
		if strings.HasPrefix(entry.Attributes[longtx.InitiatingPathKey], "dispatch/store."+t.Name()+" < ") {
			mine = append(mine, entry)
		}
	}
	if len(mine) != 1 || mine[0].Message != longtx.SpanEndMessage {
		t.Fatalf("the transactions of 71 and 69 round trips wrote the span records %v, want one end record", mine)
	}
	attributes := mine[0].Attributes
	if attributes[longtx.RoundTripsKey] != "71" || attributes[longtx.EndKey] != longtx.Commit {
		t.Errorf("the end record names round_trips %q and end %q, want 71 and commit", attributes[longtx.RoundTripsKey], attributes[longtx.EndKey])
	}
	if length, err := strconv.ParseInt(attributes[longtx.LengthUSKey], 10, 64); err != nil || length >= spanThreshold.Microseconds() {
		t.Errorf("the end record names length_us %q, want under the threshold's %d", attributes[longtx.LengthUSKey], spanThreshold.Microseconds())
	}
}

// A span past the threshold whose backend pg_terminate_backend ends while the span's statement
// runs ends with end=transport_error and the error the server's FATAL answer gave the call: the
// server ended the session under the client, and pgx closed the connection.
func TestASpanWhoseBackendIsTerminatedEndsInATransportError(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	store, log := openWatched(t, database, false, WithTransactionSpansAfter(spanThreshold))
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the transaction's backend: %v", err)
	}
	held := make(chan error, 1)
	go func() {
		_, err := tx.Exec(ctx, `select pg_sleep(30)`)
		held <- err
	}()
	logtest.AwaitLogged(t, log.text, "the span's open record", longtx.SpanOpenMessage)
	admin, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer admin.Close(ctx)
	var terminated bool
	if err := admin.QueryRow(ctx, `select pg_terminate_backend($1)`, pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate backend %d: %t, %v", pid, terminated, err)
	}
	if err := testwait.Receive(t, "the terminated statement to answer", held); err == nil {
		t.Fatal("the statement of a terminated backend answered no error")
	}
	opened, ended := oneSpan(t, log.text)
	for _, fault := range append(spanFaults(opened, spanThreshold, false), spanEndFaults(opened, ended, longtx.SpanTransportError, spanThreshold)...) {
		t.Error(fault)
	}
	if failure := ended.Attributes[longtx.ErrorKey]; !strings.Contains(failure, "57P01") {
		t.Errorf("the end record's error is %q, want the server's FATAL answer, SQLSTATE 57P01", failure)
	}
}

// A context that ends while a span's statement runs past the threshold has pgx close the
// connection for its caller: the span ends with end=closed and no error.
func TestASpanWhoseContextEndsDuringItsStatementEndsClosed(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), false, WithTransactionSpansAfter(spanThreshold))
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if _, err := store.Pool.Exec(ctx, `select pg_sleep(30)`); err == nil {
		t.Fatal("a statement of 30 s answered within its context of 1.5 s")
	}
	opened, ended := oneSpan(t, log.text)
	for _, fault := range append(spanFaults(opened, spanThreshold, false), spanEndFaults(opened, ended, longtx.SpanClosed, spanThreshold)...) {
		t.Error(fault)
	}
	if failure, named := ended.Attributes[longtx.ErrorKey]; named {
		t.Errorf("the end record of a span its client closed names the error %q", failure)
	}
}

// The stop record names each span that wrote its open record and no end record: a transaction a
// connection of Dedicated holds open past the threshold while the store closes, which waits for no
// such connection, is the one span its stop record counts and names, by the id the open record
// gave it, and the transaction log's reader still reads that stop record.
func TestTheStopRecordNamesASpanStillOpen(t *testing.T) {
	t.Parallel()
	text := &logtest.Buffer{}
	ctx := context.Background()
	store, err := openWith(ctx, watchedDatabase(t), []OpenOption{WithTransactionSpansAfter(spanThreshold)},
		newTransactionWatch(slog.New(slog.NewTextHandler(text, nil)), time.Hour))
	if err != nil {
		t.Fatalf("open a watched store: %v", err)
	}
	t.Cleanup(store.Pool.Close)
	conn, err := store.Pool.Dedicated(ctx, dedicatedApplicationName)
	if err != nil {
		t.Fatalf("take a connection of Dedicated: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Begin(ctx); err != nil {
		t.Fatalf("begin: %v", err)
	}
	logtest.AwaitLogged(t, text, "the span's open record", longtx.SpanOpenMessage)
	testwait.Returns(t, "the watched store's pools to close", store.Pool.Close)
	opened, _ := spanRecords(t, text.String())
	if len(opened) != 1 {
		t.Fatalf("want one span open record before the stop, got %v", opened)
	}
	var stopped []map[string]string
	if err := longtx.Each(strings.NewReader(text.String()), testSource, func(entry longtx.Entry) {
		if entry.Message == longtx.StoppedMessage {
			stopped = append(stopped, entry.Attributes)
		}
	}); err != nil {
		t.Fatalf("read the log: %v", err)
	}
	if len(stopped) != 1 || stopped[0][longtx.OpenSpansKey] != "1" || stopped[0][longtx.OpenSpanIDsKey] != opened[0].Attributes[longtx.SpanKey] {
		t.Fatalf("the stop records are %v, want one naming open_spans=1 and open_span_ids=%s", stopped, opened[0].Attributes[longtx.SpanKey])
	}
	lines := readLines(t, text.String(), time.Time{}, endOfTime)
	if len(lines) == 0 || lines[len(lines)-1].Kind != longtx.StoppedLine {
		t.Errorf("the transaction log's reader reads %+v, want the stop record last", lines)
	}
}

// An exempt call held past the span threshold, a transaction the migration runner opens
// (withoutTransactionWatch), writes its span's open record and its end record, each with
// exempt=true, its opener first on its initiating_path, and nothing the transaction log reads.
func TestAnExemptSpanPastTheThresholdWritesItsRecordsMarkedExempt(t *testing.T) {
	t.Parallel()
	const hold = 1200 * time.Millisecond
	store, log := openWatched(t, watchedDatabase(t), false, WithTransactionSpansAfter(spanThreshold))
	if err := beginUnderTheMigrationRunner(context.Background(), store.Pool, hold, false); err != nil {
		t.Fatalf("hold a transaction under the migration runner's mark: %v", err)
	}
	opened, ended := oneSpan(t, log.text)
	for _, fault := range append(spanFaults(opened, spanThreshold, true), spanEndFaults(opened, ended, longtx.Commit, hold)...) {
		t.Error(fault)
	}
	if path := opened.Attributes[longtx.InitiatingPathKey]; !strings.HasPrefix(path, "dispatch/store.beginOnPool < dispatch/store.beginUnderTheMigrationRunner < ") {
		t.Errorf("initiating_path %q does not start with the migration runner's way", path)
	}
	if lines := readLines(t, log.text.String(), time.Time{}, endOfTime); len(lines) > 0 {
		t.Errorf("the transaction log's reader read %+v from an exempt span", lines)
	}
}

// While the span threshold is set, the backend-start read a connection makes as it connects is a
// candidate as any statement is. At a threshold of a nanosecond, which every span reaches, the read
// on a connection of the shared pool and the read on the transaction observer's own connection each
// write their span's open and end records, end=commit and not exempt, with identify first on their
// initiating_path, the observer's under its application name. The read's own records name no
// backend start, which the read is still reading; a later span on the same connection names the
// one pg_stat_activity gives.
func TestTheBackendStartReadAtConnectIsASpanOfItsOwn(t *testing.T) {
	t.Parallel()
	store, log := openWatched(t, watchedDatabase(t), false, WithTransactionSpansAfter(time.Nanosecond))
	ctx := context.Background()
	var pid int
	var backendStart time.Time
	if err := store.Pool.QueryRow(ctx, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&pid, &backendStart); err != nil {
		t.Fatalf("read the shared pool's backend: %v", err)
	}
	observed, err := store.Pool.observer.Acquire(ctx)
	if err != nil {
		t.Fatalf("connect the transaction observer: %v", err)
	}
	observerPID := observed.Conn().PgConn().PID()
	observed.Release()
	identify := strings.TrimPrefix(runtime.FuncForPC(reflect.ValueOf((*watchedConn).identify).Pointer()).Name(), modulePrefix)
	// Each read's records are written before its connection is handed out, so before QueryRow and
	// Acquire returned.
	opened, ended := spanRecords(t, log.text.String())
	type connectRead struct{ opened, ended []longtx.Entry }
	reads := map[string]connectRead{}
	for _, entry := range opened {
		if strings.HasPrefix(entry.Attributes[longtx.InitiatingPathKey], identify+" < ") {
			read := reads[entry.Attributes[longtx.PIDKey]]
			read.opened = append(read.opened, entry)
			reads[entry.Attributes[longtx.PIDKey]] = read
		}
	}
	for _, entry := range ended {
		if strings.HasPrefix(entry.Attributes[longtx.InitiatingPathKey], identify+" < ") {
			read := reads[entry.Attributes[longtx.PIDKey]]
			read.ended = append(read.ended, entry)
			reads[entry.Attributes[longtx.PIDKey]] = read
		}
	}
	for name, connection := range map[string]string{"the shared pool's": strconv.Itoa(pid), "the observer's own": strconv.FormatUint(uint64(observerPID), 10)} {
		read := reads[connection]
		if len(read.opened) != 1 || len(read.ended) != 1 {
			t.Errorf("%s connection's backend-start read wrote %v and %v, want one span open record and one end record", name, read.opened, read.ended)
			continue
		}
		for _, fault := range append(spanFaults(read.opened[0], 0, false), spanEndFaults(read.opened[0], read.ended[0], longtx.Commit, 0)...) {
			t.Errorf("%s connection's backend-start read: %s", name, fault)
		}
		if named := read.opened[0].Attributes[longtx.BackendStartKey]; named != "" {
			t.Errorf("%s connection's backend-start read names backend_start %q while it reads it", name, named)
		}
	}
	if application := reads[strconv.FormatUint(uint64(observerPID), 10)].opened; len(application) == 1 && application[0].Attributes[longtx.ApplicationKey] != observerApplicationName {
		t.Errorf("the observer's backend-start read names application %q, want %q", application[0].Attributes[longtx.ApplicationKey], observerApplicationName)
	}
	later := 0
	for _, entry := range ended {
		if entry.Attributes[longtx.PIDKey] == strconv.Itoa(pid) && !strings.HasPrefix(entry.Attributes[longtx.InitiatingPathKey], identify+" < ") {
			later++
			if named := entry.Attributes[longtx.BackendStartKey]; named != spanStamp(backendStart) {
				t.Errorf("a later span of backend %d names backend_start %q, want %s", pid, named, spanStamp(backendStart))
			}
		}
	}
	if later == 0 {
		t.Errorf("backend %d wrote no span record after its backend-start read", pid)
	}
}

// A transaction the server's transaction_timeout cuts is inside a span from before its first
// message to the cut: under a login's default of 1.5 s, a transaction whose statement sleeps 3 s
// ends in the server's FATAL 25P04, and its span starts no later than the xact_start
// pg_stat_activity gives it, ends with end=transport_error and that answer as error, and lasts at
// least the 1.5 s.
func TestASpanCoversATransactionTheTransactionTimeoutCuts(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer admin.Close(ctx)
	var name string
	if err := admin.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := admin.Exec(ctx, `alter role current_user in database `+pgx.Identifier{name}.Sanitize()+` set transaction_timeout = '1500ms'`); err != nil {
		t.Fatalf("set the login's default transaction_timeout on the test's database: %v", err)
	}
	store, log := openWatched(t, database, false, WithTransactionSpansAfter(spanThreshold))
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	var xactStart time.Time
	if err := tx.QueryRow(ctx, `select pid, xact_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&pid, &xactStart); err != nil {
		t.Fatalf("read the transaction's backend: %v", err)
	}
	if _, err := tx.Exec(ctx, `select pg_sleep(3)`); err == nil || !strings.Contains(err.Error(), "25P04") {
		t.Fatalf("a statement of 3 s under a transaction_timeout of 1.5 s answered %v, want SQLSTATE 25P04", err)
	}
	opened, ended := oneSpan(t, log.text)
	for _, fault := range append(spanFaults(opened, spanThreshold, false), spanEndFaults(opened, ended, longtx.SpanTransportError, 1500*time.Millisecond)...) {
		t.Error(fault)
	}
	if started, err := time.Parse(spanLayout, opened.Attributes[longtx.SpanStartKey]); err != nil || started.After(xactStart) {
		t.Errorf("span_start %s is after the transaction's xact_start %s", opened.Attributes[longtx.SpanStartKey], spanStamp(xactStart))
	}
	if attributes := ended.Attributes; attributes[longtx.PIDKey] != strconv.Itoa(pid) || !strings.Contains(attributes[longtx.ErrorKey], "25P04") {
		t.Errorf("the end record names pid %s and error %q, want %d and the server's 25P04", attributes[longtx.PIDKey], attributes[longtx.ErrorKey], pid)
	}
}

// A connection whose backend ended while it sat idle in the pool, as every backend does at a
// server's stop, is pinged by pgxpool, from a goroutine of its own, when the pool next hands it out
// past a second idle (its default ShouldPing). The ping is the span's first message, and the
// server's FATAL answer, after which pgx closes the connection, ends the span as it is read, with
// end=transport_error and that answer as error, rather than a read of the observer finding the
// backend gone seconds later; and the span names pgxpool's ping as its initiating_path. At a
// threshold of a nanosecond every span writes its records.
func TestASpanThePoolsPingOfAnEndedBackendOpensEndsAtItsAnswer(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	store, log := openWatched(t, database, false, WithTransactionSpansAfter(time.Nanosecond))
	ctx := context.Background()
	idle, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	pid := idle.Conn().PgConn().PID()
	idle.Release()
	admin, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer admin.Close(ctx)
	var terminated bool
	if err := admin.QueryRow(ctx, `select pg_terminate_backend($1, 5000)`, pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate backend %d: %t, %v", pid, terminated, err)
	}
	testwait.Span(t, 1100*time.Millisecond, "pgxpool pings a connection only once it has been idle past a second")
	if _, err := store.Pool.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("a statement after the pool's ping of the ended backend: %v", err)
	}
	_, ended := spanRecords(t, log.text.String())
	var failed []longtx.Entry
	for _, entry := range ended {
		if entry.Attributes[longtx.PIDKey] == strconv.FormatUint(uint64(pid), 10) && entry.Attributes[longtx.EndKey] == longtx.SpanTransportError {
			failed = append(failed, entry)
		}
	}
	if len(failed) != 1 {
		t.Fatalf("backend %d, ended before the pool's ping, wrote the transport_error end records %v, want one written at the ping's answer", pid, failed)
	}
	attributes := failed[0].Attributes
	if failure := attributes[longtx.ErrorKey]; failure == spanBackendGone || !strings.Contains(failure, "57P01") {
		t.Errorf("the ping's span ended with the error %q, want the server's FATAL answer, SQLSTATE 57P01", failure)
	}
	if length, err := strconv.ParseInt(attributes[longtx.LengthUSKey], 10, 64); err != nil || length >= time.Second.Microseconds() {
		t.Errorf("the ping's span lasted length_us %q, want under a second: its end is the answer to its first message", attributes[longtx.LengthUSKey])
	}
	if path := attributes[longtx.InitiatingPathKey]; !strings.Contains(path, "pgxpool.(*Pool).Acquire") {
		t.Errorf("the ping's span names initiating_path %q, want pgxpool's ping in Acquire", path)
	}
}

// While the span threshold is set, a connection other than the observer's own whose backend-start
// read runs past observerReadTimeout still connects and serves: the watch sends a cancel request
// for the read, which then ends in the server's answer, and no span record of that connection names
// a backend_start. The test's database resolves pg_backend_pid through a schema of the test's ahead
// of pg_catalog, whose pg_backend_pid holds that read 20 s, on every connection but the observer's,
// once a row in held_read.hold says so after the store opens; Dedicated then connects anew.
func TestABackendStartReadPastItsBoundLeavesItsConnectionServing(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, `create schema held_read;
create table held_read.hold ();
create function held_read.pg_backend_pid() returns integer language plpgsql as $$
begin
	if pg_catalog.current_query() = '`+observerIdentity+`'
	   and pg_catalog.current_setting('application_name') <> '`+observerApplicationName+`'
	   and exists (select from held_read.hold) then
		perform pg_catalog.pg_sleep(20);
	end if;
	return pg_catalog.pg_backend_pid();
end $$`); err != nil {
		t.Fatalf("make the function that holds the backend-start read: %v", err)
	}
	var name string
	if err := admin.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := admin.Exec(ctx, `alter database `+pgx.Identifier{name}.Sanitize()+` set search_path = held_read, pg_catalog, "$user", public`); err != nil {
		t.Fatalf("put held_read ahead of pg_catalog on the test's database: %v", err)
	}
	store, log := openWatched(t, database, false, WithTransactionSpansAfter(spanThreshold))
	if _, err := admin.Exec(ctx, `insert into held_read.hold default values`); err != nil {
		t.Fatalf("hold the backend-start reads: %v", err)
	}
	conn, err := store.Pool.Dedicated(ctx, dedicatedApplicationName)
	if err != nil {
		t.Fatalf("take a connection of Dedicated whose backend-start read is held past its bound: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	pid := strconv.FormatUint(uint64(conn.PgConn().PID()), 10)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec(ctx, `select pg_catalog.pg_sleep(1.2)`); err != nil {
		t.Fatalf("hold the transaction: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	identify := strings.TrimPrefix(runtime.FuncForPC(reflect.ValueOf((*watchedConn).identify).Pointer()).Name(), modulePrefix)
	opened, ended := spanRecords(t, log.text.String())
	for _, entry := range append(opened, ended...) {
		if named := entry.Attributes[longtx.BackendStartKey]; entry.Attributes[longtx.PIDKey] == pid && named != "" {
			t.Errorf("%s of backend %s names backend_start %q, want none: its backend-start read was cancelled", entry.Message, pid, named)
		}
	}
	var read, later []longtx.Entry
	for _, entry := range ended {
		switch {
		case entry.Attributes[longtx.PIDKey] != pid:
		case strings.HasPrefix(entry.Attributes[longtx.InitiatingPathKey], identify+" < "):
			read = append(read, entry)
		default:
			later = append(later, entry)
		}
	}
	if len(read) != 1 {
		t.Fatalf("backend %s's backend-start read wrote the end records %v, want one", pid, read)
	}
	if end := read[0].Attributes[longtx.EndKey]; end != longtx.Rollback {
		t.Errorf("the backend-start read's span ended %q, want rollback, at the server's answer to the cancel request", end)
	}
	if length, err := strconv.ParseInt(read[0].Attributes[longtx.LengthUSKey], 10, 64); err != nil || length >= (10*time.Second).Microseconds() {
		t.Errorf("the backend-start read's span lasted length_us %q, want under 10 s: the cancel request ends it 2 s into its 20 s hold", read[0].Attributes[longtx.LengthUSKey])
	}
	if len(later) != 1 || later[0].Attributes[longtx.EndKey] != longtx.Commit {
		t.Errorf("backend %s wrote the end records %v after its backend-start read, want the committed transaction's", pid, later)
	}
}
