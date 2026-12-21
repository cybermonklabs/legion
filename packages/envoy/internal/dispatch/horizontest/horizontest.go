// Package horizontest holds a shared wait for work that waits on the event horizon. The tests in
// internal/dispatch/api use it with servers in their own process, and those in cmd/dispatch use
// it with servers they start as separate processes. It is an ordinary package rather than a
// _test.go file because Go cannot share test-only code across packages.
//
// Tests in internal/dispatch/routes instead wait for events_start and the replay with
// testwait.Receive over ReadFirstFrame, and for a persisted horizon with testwait.Until over
// events.Horizon's Safe and Persisted methods. These waits use only the test binary's deadline.
//
// Every event write of Dispatch's database holds the event horizon back until it ends
// (internal/dispatch/events/horizon.go, "Costs"): a test's own fixture, the server's own request
// writes, a migration, an operator's psql session that writes the event log. A transaction in
// another database, or one that writes no event, holds nothing. Work that waits on the horizon -
// the event feed's events_start, which feedEvents writes only once the relay's first cursor has
// awaited it (firstRelayCursor, internal/dispatch/api/event_stream_relay.go), an event the feed
// sends live, a horizon persisted above the log's newest event - is therefore as late as the
// longest such write, which a loaded machine can keep open for seconds. No fixed deadline bounds
// that (docs/testing/a-test-that-waits-for-the-event-feeds-first-frame.md, "A test that waits for the event feed's first frame"): a deadline raised
// to fit the worst run anyone has seen is the same flake on the day a write is held for a minute.
//
// So the wait is the shared one (internal/testwait), with no pace or bound of its own: a hold of
// any length, in any database, the test's own included, only delays it, and only the shared
// give-up before the test binary's deadline ends it. Silence ends nothing either: on a loaded
// machine a correct server can be slower than any bound on silence with nothing holding its
// horizon, so such a bound fails a row for the machine's speed.
//
// When the wait gives up, its last reading is the watch's account of the horizon (Watch.String).
// A wait on a Dispatch process (Wait, NewWatch) counts the stall warnings (events.StallWarning)
// the process logged while the test waited and names the newest (Lines), which names the oldest
// event writer's kind, pid, database and query from the horizon's own diagnosis. A wait on a
// server of the test's own process (WaitInProcess, PollInProcess, AwaitPersisted and
// NewWatchInProcess) reads no warning: such a server's horizon logs to slog.Default, which every
// test of the process shares, and a test that changes the default logger cannot run beside the
// others (docs/testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md).
// A watch with a probe - every in-process one, through the server's own pool - also reads the database's
// oldest event writer itself as it gives up, with the query the diagnosis runs
// (events.StallHolderSQL), or says what that read failed with.
//
// When the holder named is a client of the test's own database, the account says so, naming the
// client and how long its transaction had stood: a Dispatch write transaction left open across the
// horizon's proof is a defect, and a hold there that never ends fails the test at the shared
// give-up with that account. The wait does not end on such a hold before then, because a hold in
// that database can also be any ordinary event write - the test's own fixtures, the server's own
// requests - stretched as long as a loaded machine stretches it, and any age the wait ended at
// would be a bound of its own.
package horizontest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// StallWarning is the stall threshold and the repeat a horizon a wait reads must warn at: its
// stallAfter and its warnEvery (events.Horizon.SetStallWarning, which cmd/dispatch's
// DISPATCH_TEST_HORIZON_STALL_AFTER and DISPATCH_TEST_HORIZON_WARN_EVERY set for a test process,
// through api.Deps' HorizonStallAfter and HorizonWarnEvery). At the production five and thirty
// seconds a hold would go unreported for five seconds and the newest warning could be half a
// minute old; at this one the horizon names its holder within a fraction of a second and again as
// the hold goes on, so the account of a wait that gave up reads the holder as it stands. The test
// servers of api and AwaitPersisted's horizon warn at it too, so a row's output names whoever
// holds the horizon while it waits, though a wait in the test's own process reads no warning.
const StallWarning = 250 * time.Millisecond

// Warning is one stall warning, as a wait on a Dispatch process reads it, or one holder a watch
// read itself (readHolder), which its account names as it would a warning naming that holder.
type Warning struct {
	// PendingFor is the age of the oldest pending observation the warning reports. It is zero
	// when the warning carries none, or none that reads as a duration, and the account then
	// dates no hold by it (heldFor).
	PendingFor time.Duration
	// Database is the database of the holder the warning names, and Named whether it names one
	// at all: warnStall's diagnosis_error arm and its "none open now" arm carry no database, and
	// a warning naming none is not one naming the empty database.
	Database string
	Named    bool
	// Client names the holder by its application_name and pid, for the account of a hold in the
	// test's own database (Watch.String): a transaction there can be anyone's - Dispatch's own,
	// an operator's psql session, another test's fixture - so the account says which.
	Client string
	// At is when the warning was logged and HolderSince the named holder's xact_start, both
	// read off the warning, so their difference is how long that holder had stood when it was
	// named. Either is zero when the warning carries none.
	At, HolderSince time.Time
	// Text is the warning as written, for a failure to print: it names the holder's kind, pid,
	// database and query.
	Text string
}

// heldFor is how long the holder the warning names has held the horizon back, by the warning's
// own account: the age of the oldest pending observation, but no more than the holder's own
// transaction had stood when it was named. pending_for alone is the oldest observation's age,
// which an earlier holder, released since, can have carried far past the age of the transaction
// now named, a young one that arrived after it. A warning that dates neither its holder nor itself
// holds for zero.
func (w Warning) heldFor() time.Duration {
	if w.At.IsZero() || w.HolderSince.IsZero() {
		return 0
	}
	return min(w.PendingFor, w.At.Sub(w.HolderSince))
}

// heldIn reports whether the warning names a holder in database. A warning whose diagnosis failed
// names no database (horizon.go's diagnosis_error arm), and neither does one that found no holder
// ("none open now"), so neither names a hold in any. The warning names only the oldest holder at
// diagnosis time, so a foreign holder can mask one of Dispatch's own.
func (w Warning) heldIn(database string) bool {
	return w.Named && w.Database == database
}

// FromLine reads a warning a Dispatch process wrote, as one line of slog's text handler.
func FromLine(line string) Warning {
	warning := Warning{Text: line}
	if pendingFor, found := Field(line, "pending_for"); found {
		// A pending_for that will not parse leaves this at zero, which dates no hold (heldFor).
		warning.PendingFor, _ = time.ParseDuration(pendingFor)
	}
	// A time that will not parse leaves its field zero, so the warning holds for zero (heldFor).
	if at, found := Field(line, "time"); found {
		warning.At, _ = time.Parse(time.RFC3339Nano, at)
	}
	if since, found := Field(line, "xact_start"); found {
		warning.HolderSince, _ = time.Parse(time.RFC3339Nano, since)
	}
	warning.Database, warning.Named = Field(line, "database")
	application, _ := Field(line, "application_name")
	pid, _ := Field(line, "pid")
	warning.Client = clientOf(application, pid)
	return warning
}

// clientOf names a holder by its application_name and pid. A client that set no application_name,
// which is what Dispatch's own connections look like, is said to have set none rather than printed
// as a blank.
func clientOf(application, pid string) string {
	if application == "" {
		application = "(none set)"
	}
	if pid == "" {
		pid = "(none named)"
	}
	return "application_name " + application + ", pid " + pid
}

// Field returns the value of line's key= field, line being one line of slog's text handler, and
// whether the line carried that field at all. A field the line does not carry and a field carrying
// the empty string are different things to a caller: reading the first as the second would have a
// line with no database= field read as naming the database "".
//
// The read walks the line as the sequence of key=value fields it is, rather than searching it for
// the text "key=", because a field's value is chosen by a client and so can hold that text: a
// client whose application_name is "database=dispatch_test_ab backfill" would have a search read
// that name as the line's database= field, and so have a hold in a foreign database read as one in
// the test's own. The walk compares whole keys too, so a caller asking for "name" is not given
// application_name's value.
//
// A value slog quoted is read whole and unquoted, and the walk resumes past the whole quoted
// literal, so the warning's query= and an application_name the client set with a space in it
// (pgAdmin sets "pgAdmin 4 - <connection>") both read as they were written; an unquoted value is
// the token from the "=" to the next space or the line's end.
//
// The quoted read is keyed on an opening double quote, the one quote slog writes, and not on
// strconv.QuotedPrefix's own scope, "a single-quoted, double-quoted, or backquoted Go string
// literal". A backquote is in slog's safe set, so a value a third party chose - an
// application_name, or the holder's query read out of pg_stat_activity - can open with one and is
// written unquoted; read as the raw string literal it opens, such a value runs across spaces and
// whole fields to the next backquote, which that same query can carry, and the field after it is
// then read out of the query's text: a foreign hold read as the test's own. A value that opens
// with a double quote and parses as no literal falls back to the unquoted read for the same
// reason, so the walk takes exactly what slog writes and no shape more.
func Field(line, key string) (string, bool) {
	for rest := line; rest != ""; {
		name, after, found := strings.Cut(rest, "=")
		if !found {
			return "", false
		}
		// The unquoted read, which is also where a value no quoted read takes whole ends up:
		// the token from the "=" to the next space or the line's end.
		var value string
		value, rest, _ = strings.Cut(after, " ")
		if strings.HasPrefix(after, `"`) {
			if literal, err := strconv.QuotedPrefix(after); err == nil {
				// A literal QuotedPrefix has already parsed cannot fail to unquote, and a
				// value that is no literal keeps the unquoted read above.
				if unquoted, err := strconv.Unquote(literal); err == nil {
					value, rest = unquoted, strings.TrimPrefix(after[len(literal):], " ")
				}
			}
		}
		if name == key {
			return value, true
		}
	}
	return "", false
}

// Lines reads each line lines returns, oldest first, as a warning (FromLine): a Dispatch process's
// output lines that carry events.StallWarning, which the caller selects.
func Lines(lines func() []string) func() []Warning {
	return func() []Warning {
		var warnings []Warning
		for _, line := range lines() {
			warnings = append(warnings, FromLine(line))
		}
		return warnings
	}
}

// Wait returns the one result arrived delivers: the outcome of work that waits on the event
// horizon of a Dispatch process, which what names in a failure. warnings answers every stall
// warning the horizon has logged so far, oldest first; ownDatabase is the database the horizon's
// pool reads; probe, when not nil, is what the account of a wait that gave up reads the
// database's oldest event writer through (NewWatch); and detail, when not nil, is printed after a
// failure, as a test that started Dispatch as a process prints that process's output. It waits as
// Watch.Poll does. A wait on a server of the test's own process is WaitInProcess.
//
// A gorilla connection is unusable after a read timeout - "After a read has timed out, the
// websocket connection state is corrupt" - so a reader the caller hands in sets no read deadline
// and reads on a goroutine of its own (ReadFirstFrame), and the caller reads the connection again
// only once this has returned.
func Wait[T any](t *testing.T, what string, arrived <-chan T, warnings func() []Warning, ownDatabase string, probe Querier, detail func() string) T {
	t.Helper()
	return wait(t, what, arrived, NewWatch(t, warnings, ownDatabase, probe), detail)
}

// wait returns the one result arrived delivers, waiting through watch (Watch.Poll).
func wait[T any](t *testing.T, what string, arrived <-chan T, watch *Watch, detail func() string) T {
	t.Helper()
	var result T
	watch.Poll(t, what, detail, func() bool {
		select {
		case result = <-arrived:
			return true
		default:
			return false
		}
	})
	return result
}

// Watch is what a wait on the horizon reads of it: the account a wait that gave up prints as its
// last reading (String). Poll is the wait; a test that reads again until an answer the horizon
// held back is whole polls through it with its read as the condition. NewWatch starts one on a
// Dispatch process, and NewWatchInProcess one on a server of the test's own process.
type Watch struct {
	// warnings answers the stall warnings the horizon has logged so far, oldest first, and is nil
	// for a watch that reads none (NewWatchInProcess).
	warnings    func() []Warning
	ownDatabase string
	// probe, when not nil, is what the account reads the database's oldest event writer through,
	// under reading, the context of the wait's readings, which still runs at the give-up.
	probe   Querier
	reading context.Context
	// before is how many warnings were logged before the watch began: they belong to a hold
	// before it, perhaps one long over, so the account counts only what the horizon says from then.
	before int
}

// Querier is what a watch reads the holder through: the pool of the test's own server, or a
// connection to the database a Dispatch process reads (Dialed).
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// NewWatch starts a watch on a Dispatch process now. warnings answers every stall warning the
// horizon has logged so far, oldest first, ownDatabase is the database the horizon's pool reads,
// and probe, when not nil, is what the account reads the database's oldest event writer through.
func NewWatch(t *testing.T, warnings func() []Warning, ownDatabase string, probe Querier) *Watch {
	t.Helper()
	return &Watch{warnings: warnings, ownDatabase: ownDatabase, probe: probe, reading: testwait.ReadingContext(t), before: len(warnings())}
}

// NewWatchInProcess starts a watch now on a server of the test's own process, on own's store: it
// reads no warning, and its account reads the database's oldest event writer through own's pool.
func NewWatchInProcess(t *testing.T, own *store.Store) *Watch {
	t.Helper()
	return &Watch{ownDatabase: own.Pool.Config().ConnConfig.Database, probe: own.Pool, reading: testwait.ReadingContext(t)}
}

// String is the watch's account of the horizon, which a wait that gave up prints as its last
// reading. A watch that reads warnings says how many stall warnings the horizon has logged since
// the watch began, none included, and names the newest, which names the holder from the horizon's
// own diagnosis. A watch with a probe then reads the database's oldest event writer itself, as
// the hold stands at the give-up, or says what that read failed with. A holder in the test's own
// database is named as one, with its client and how long its transaction had stood.
func (w *Watch) String() string {
	var account []string
	if w.warnings != nil {
		account = append(account, w.warned())
	}
	if w.probe != nil {
		account = append(account, w.holder())
	}
	return strings.Join(account, "; ")
}

// warned is the account of the stall warnings the horizon has logged since the watch began.
func (w *Watch) warned() string {
	since := w.warnings()[w.before:]
	account := fmt.Sprintf("the event horizon logged %d stall warnings while the test waited", len(since))
	if len(since) == 0 {
		return account
	}
	newest := since[len(since)-1]
	if newest.heldIn(w.ownDatabase) {
		account += fmt.Sprintf("; the newest names a client of the test's own database %s (%s) whose transaction had held it back for %v",
			w.ownDatabase, newest.Client, newest.heldFor())
	}
	return account + "; the newest: " + newest.Text
}

// holder is the account of the database's oldest event writer, read through the probe now.
func (w *Watch) holder() string {
	held, found, err := readHolder(w.reading, w.probe)
	switch {
	case err != nil:
		return fmt.Sprintf("reading the database's oldest event writer failed: %v", err)
	case !found:
		return "no event write of the database is open now"
	case held.heldIn(w.ownDatabase):
		return fmt.Sprintf("the database's oldest event writer is a client of the test's own database %s (%s) whose transaction had stood for %v: %s",
			w.ownDatabase, held.Client, held.heldFor().Round(time.Millisecond), held.Text)
	}
	return "the database's oldest event writer is " + held.Text
}

// Poll asks condition until it holds, through the shared wait (testwait.Until), with no pace or
// bound of its own: a hold of any length, in any database, the test's own included, only delays
// it, and silence ends nothing. A hold that never ends fails the test at the shared give-up, whose
// last reading is the watch's account of the horizon (String), which names the holder; on that
// failure, and on one the condition makes itself, detail is printed after it when not nil. A
// condition on work that waits on the horizon, such as a reader's cursor reaching an event, has no
// result to send on a channel.
func (w *Watch) Poll(t *testing.T, what string, detail func() string, condition func() bool) {
	t.Helper()
	returned := false
	// A failure ends the test goroutine (runtime.Goexit) inside the wait, which runs this before
	// it ends.
	defer func() {
		if !returned && detail != nil {
			t.Log(detail())
		}
	}()
	testwait.Until(t, what, func() (*Watch, bool) { return w, condition() })
	returned = true
}

// readHolder reads the database's oldest event writer through db under ctx, with the query the
// horizon's diagnosis runs, as a warning: dated by the database's own clock, so its holder's age
// is read on one clock, and holding for that age (pending_for).
func readHolder(ctx context.Context, db Querier) (Warning, bool, error) {
	var kind, state, application, database, query string
	var pid int32
	var started *time.Time
	var at time.Time
	err := db.QueryRow(ctx, `select kind, pid, started, state, application_name, database, query, clock_timestamp() from (`+
		events.StallHolderSQL+`) holder`).Scan(&kind, &pid, &started, &state, &application, &database, &query, &at)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Warning{}, false, nil
	case err != nil:
		return Warning{}, false, err
	}
	held := Warning{At: at, Database: database, Named: true, Client: clientOf(application, strconv.Itoa(int(pid)))}
	if started != nil {
		held.HolderSince = *started
		held.PendingFor = at.Sub(*started)
	}
	held.Text = fmt.Sprintf("holder=%s pid=%d xact_start=%v state=%s application_name=%q database=%s query=%q",
		kind, pid, held.HolderSince, state, application, database, query)
	return held, true, nil
}

// Dialed is a Querier that opens a connection of its own to databaseURL for each read and closes
// it once the row is read: for a test whose Dispatch runs as a process, which holds no pool the
// watch could read through, and whose connections the process may need. Each connection carries
// the session settings of every Dispatch connection (store.ConnConfig).
func Dialed(databaseURL string) Querier { return dialed(databaseURL) }

type dialed string

func (d dialed) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	config, err := store.ConnConfig(string(d))
	if err != nil {
		return failedRow{err}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return failedRow{err}
	}
	return closingRow{conn: conn, row: conn.QueryRow(ctx, sql, args...)}
}

// failedRow is a row whose read fails with the connection's error.
type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

// closingRow closes its connection once it has been read.
type closingRow struct {
	conn *pgx.Conn
	row  pgx.Row
}

func (r closingRow) Scan(dest ...any) error {
	defer r.conn.Close(context.Background())
	return r.row.Scan(dest...)
}

// WaitInProcess returns the one result arrived delivers: the outcome of work that waits on the
// event horizon of a server of the test's own process, on own's store, which what names in a
// failure. It waits as Watch.Poll does, on a watch that reads no warning and reads the holder
// through own's pool (NewWatchInProcess).
func WaitInProcess[T any](t *testing.T, what string, arrived <-chan T, own *store.Store) T {
	t.Helper()
	return wait(t, what, arrived, NewWatchInProcess(t, own), nil)
}

// FirstFrame is the one result ReadFirstFrame sends: the first frame but a heartbeat, with the
// type and sub it names, or the read that failed.
type FirstFrame struct {
	Data []byte
	Type string
	Sub  string
	Err  error
}

// ReadFirstFrame reads conn on a goroutine of its own until its first frame but a heartbeat, and
// sends exactly one result. It sets no read deadline, because a gorilla connection whose read has
// timed out is corrupt and the caller reads this one afterwards. The channel is buffered, so the
// goroutine leaves even when the test has failed and nobody receives - the test's cleanup closes
// conn, which ends the read - and it touches conn no more once it has sent.
func ReadFirstFrame(conn *gws.Conn) <-chan FirstFrame {
	read := make(chan FirstFrame, 1)
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				read <- FirstFrame{Err: err}
				return
			}
			var frame struct{ Type, Sub string }
			if err := json.Unmarshal(data, &frame); err != nil || frame.Type != "heartbeat" {
				read <- FirstFrame{Data: data, Type: frame.Type, Sub: frame.Sub}
				return
			}
		}
	}()
	return read
}

// AwaitPersisted proves horizon's H as often as it can until the H some process persisted reaches
// newest, waiting as WaitInProcess does, and fails t when a proof fails or the shared wait gives
// up. own is the store whose database horizon's pool reads. The horizon is set to warn at
// StallWarning, as the test servers' horizons do, so the run's output names whoever holds it
// while the wait stands.
func AwaitPersisted(t *testing.T, horizon *events.Horizon, newest int64, own *store.Store) {
	t.Helper()
	horizon.SetStallWarning(StallWarning, StallWarning)
	if err := WaitInProcess(t, fmt.Sprintf("a persisted horizon of %d", newest), persistedThrough(t.Context(), horizon, newest), own); err != nil {
		t.Fatal(err)
	}
}

// persistedThrough proves horizon's H on a goroutine of its own, as often as it can, until the H
// some process persisted reaches newest, and then sends nil, or sends the error that stopped it. It
// stops when ctx ends, which t.Context does as the test ends, failed or not.
func persistedThrough(ctx context.Context, horizon *events.Horizon, newest int64) <-chan error {
	done := make(chan error, 1)
	go func() {
		for {
			if _, err := horizon.Safe(ctx); err != nil {
				done <- fmt.Errorf("observe the horizon: %w", err)
				return
			}
			persisted, err := horizon.Persisted(ctx)
			if err != nil {
				done <- fmt.Errorf("read the persisted horizon: %w", err)
				return
			}
			if persisted >= newest {
				done <- nil
				return
			}
			select {
			case <-ctx.Done():
				done <- ctx.Err()
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return done
}

// PollInProcess asks condition until it holds, as Watch.Poll does, on a server of the test's own
// process, on own's store (NewWatchInProcess).
func PollInProcess(t *testing.T, what string, own *store.Store, condition func() bool) {
	t.Helper()
	NewWatchInProcess(t, own).Poll(t, what, nil, condition)
}
