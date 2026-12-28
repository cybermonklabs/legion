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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	StallWarning = 250 * time.Millisecond
	Base         = 3 * time.Second
	Extension    = 3 * time.Second
	Poll         = 250 * time.Millisecond
	Drain        = 30 * time.Second
	OwnHoldBound = 5 * time.Second
)

type Warning struct {
	PendingFor      time.Duration
	Database        string
	Named           bool
	Client          string
	At, HolderSince time.Time
	Text            string
}

func (w Warning) heldFor() time.Duration {
	if w.At.IsZero() || w.HolderSince.IsZero() {
		return 0
	}
	return min(w.PendingFor, w.At.Sub(w.HolderSince))
}

func (w Warning) ownHold(ownDatabase string) bool {
	return w.heldFor() >= OwnHoldBound && w.Named && w.Database == ownDatabase
}

func FromLine(line string) Warning {
	warning := Warning{Text: line}
	if pendingFor, found := Field(line, "pending_for"); found {
		warning.PendingFor, _ = time.ParseDuration(pendingFor)
	}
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

func clientOf(application, pid string) string {
	if application == "" {
		application = "(none set)"
	}
	if pid == "" {
		pid = "(none named)"
	}
	return "application_name " + application + ", pid " + pid
}

func Field(line, key string) (string, bool) {
	for rest := line; rest != ""; {
		name, after, found := strings.Cut(rest, "=")
		if !found {
			return "", false
		}
		var value string
		value, rest, _ = strings.Cut(after, " ")
		if strings.HasPrefix(after, `"`) {
			if literal, err := strconv.QuotedPrefix(after); err == nil {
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

func Lines(lines func() []string) func() []Warning {
	return func() []Warning {
		var warnings []Warning
		for _, line := range lines() {
			warnings = append(warnings, FromLine(line))
		}
		return warnings
	}
}

func Wait[T any](t *testing.T, what string, arrived <-chan T, warnings func() []Warning, ownDatabase string, probe Querier, detail func() string) T {
	t.Helper()
	return wait(t, what, arrived, NewWatch(t, warnings, ownDatabase, probe), detail)
}

type judge interface {
	Failure(what string) string
}

func wait[T any](t *testing.T, what string, arrived <-chan T, watch judge, detail func() string) T {
	t.Helper()
	ticker := time.NewTicker(Poll)
	defer ticker.Stop()
	for {
		select {
		case result := <-arrived:
			return result
		case <-ticker.C:
			failure := watch.Failure(what)
			if failure == "" {
				continue
			}
			select {
			case result := <-arrived:
				return result
			default:
			}
			if detail != nil {
				failure += "\n" + detail()
			}
			t.Fatal(failure)
			var none T
			return none
		}
	}
}

func poll(t *testing.T, watch judge, what string, every time.Duration, detail func() string, condition func() bool) {
	t.Helper()
	for !condition() {
		if failure := watch.Failure(what); failure != "" {
			if condition() {
				return
			}
			if detail != nil {
				failure += "\n" + detail()
			}
			t.Fatal(failure)
		}
		time.Sleep(every)
	}
}

func drainOf(t *testing.T) time.Time {
	if deadline, ok := t.Deadline(); ok {
		return deadline.Add(-Drain)
	}
	return time.Time{}
}

type Watch struct {
	warnings func() []Warning
	probe    Querier
	began    time.Time
	before   int
	seen     int
	rose     time.Time
	drain    time.Time
	current  state
}

type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func NewWatch(t *testing.T, warnings func() []Warning, ownDatabase string, probe Querier) *Watch {
	t.Helper()
	now := time.Now()
	return &Watch{warnings: warnings, probe: probe, began: now, before: len(warnings()), rose: now, drain: drainOf(t),
		current: state{ownDatabase: ownDatabase}}
}

func (w *Watch) Failure(what string) string {
	now := time.Now()
	if since := w.warnings()[w.before:]; len(since) > w.seen {
		w.current.warnings += len(since) - w.seen
		w.seen = len(since)
		w.current.last = since[len(since)-1]
		w.rose = now
	}
	w.observe(now)
	elapsed := w.current.elapsed.Round(time.Millisecond)
	if !w.drain.IsZero() && !now.Before(w.drain) {
		return fmt.Sprintf("%s did not arrive in the %v the run had left; the event horizon's newest stall warning was %s",
			what, elapsed, w.current.lastText())
	}
	verdict := verdictOf(w.current)
	var probed string
	if (verdict == noSignal || verdict == signalStopped) && w.probe != nil {
		switch held, found, err := readHolder(w.probe); {
		case err != nil:
			probed = fmt.Sprintf("; reading the database's oldest event writer failed too: %v", err)
		case !found:
			probed = "; and no event write of the database is open now"
		default:
			held.Text = "(read by the wait itself, the horizon's warning not yet logged) " + held.Text
			w.current.warnings++
			w.current.last = held
			w.rose = now
			w.observe(now)
			verdict = verdictOf(w.current)
		}
	}
	switch verdict {
	case noSignal:
		return fmt.Sprintf("%s did not arrive in %v, and the event horizon never said it was held back by an open transaction%s",
			what, elapsed, probed)
	case signalStopped:
		return fmt.Sprintf("%s did not arrive in %v, and the event horizon stopped saying it was held back %v ago%s; its newest stall warning was %s",
			what, elapsed, w.current.sinceNewWarning.Round(time.Millisecond), probed, w.current.lastText())
	case ownHold:
		return fmt.Sprintf("%s did not arrive in %v, and the event horizon says a client of the test's own database %s (%s) has held it back for %v; its newest stall warning was %s",
			what, elapsed, w.current.ownDatabase, w.current.last.Client, w.current.last.heldFor(), w.current.lastText())
	}
	return ""
}

func (w *Watch) observe(now time.Time) {
	w.current.elapsed = now.Sub(w.began)
	w.current.sinceNewWarning = now.Sub(w.rose)
}

func (w *Watch) Poll(t *testing.T, what string, every time.Duration, detail func() string, condition func() bool) {
	t.Helper()
	poll(t, w, what, every, detail, condition)
}

type InProcessWatch struct {
	probe       Querier
	ownDatabase string
	began       time.Time
	drain       time.Time
	read        time.Time
	readErr     error
	held        Warning
	heldAt      time.Time
}

func NewWatchInProcess(t *testing.T, own *store.Store) *InProcessWatch {
	t.Helper()
	return newInProcessWatch(t, own.Pool.Config().ConnConfig.Database, own.Pool)
}

func newInProcessWatch(t *testing.T, ownDatabase string, probe Querier) *InProcessWatch {
	return &InProcessWatch{probe: probe, ownDatabase: ownDatabase, began: time.Now(), drain: drainOf(t)}
}

func (w *InProcessWatch) Failure(what string) string {
	now := time.Now()
	elapsed := now.Sub(w.began).Round(time.Millisecond)
	if !w.drain.IsZero() && !now.Before(w.drain) {
		newest := "none: no read since the wait began found an event write of the database open"
		if !w.heldAt.IsZero() {
			newest = fmt.Sprintf("read %v before this failure, when that holder had held its transaction id for %v: %s",
				now.Sub(w.heldAt).Round(time.Millisecond), w.held.PendingFor.Round(time.Millisecond), w.held.Text)
		}
		failure := fmt.Sprintf("%s did not arrive in the %v the run had left; the newest event writer the wait read of the database was %s",
			what, elapsed, newest)
		if w.readErr != nil {
			failure += fmt.Sprintf("; its last read of the holder failed: %v", w.readErr)
		}
		return failure
	}
	if now.Sub(w.began) < Base || now.Sub(w.read) < Poll || (!w.heldAt.IsZero() && now.Sub(w.heldAt) < Extension) {
		return ""
	}
	w.read = now
	held, found, err := readHolder(w.probe)
	w.readErr = err
	if !found {
		return ""
	}
	w.held, w.heldAt = held, now
	if !held.ownHold(w.ownDatabase) {
		return ""
	}
	return fmt.Sprintf("%s did not arrive in %v, and a client of the test's own database %s (%s) has held the event horizon back for %v, by the wait's own read of the database's oldest event writer: %s",
		what, elapsed, w.ownDatabase, held.Client, held.heldFor(), held.Text)
}

const probeTimeout = 2 * time.Second

func readHolder(db Querier) (Warning, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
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

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

type closingRow struct {
	conn *pgx.Conn
	row  pgx.Row
}

func (r closingRow) Scan(dest ...any) error {
	defer r.conn.Close(context.Background())
	return r.row.Scan(dest...)
}

func WaitInProcess[T any](t *testing.T, what string, arrived <-chan T, own *store.Store) T {
	t.Helper()
	return wait(t, what, arrived, NewWatchInProcess(t, own), nil)
}

type state struct {
	elapsed         time.Duration
	sinceNewWarning time.Duration
	warnings        int
	last            Warning
	ownDatabase     string
}

func (s state) lastText() string {
	if s.warnings == 0 {
		return "(none since the wait began)"
	}
	return s.last.Text
}

type verdict int

const (
	waitOn verdict = iota
	noSignal
	signalStopped
	ownHold
)

func verdictOf(s state) verdict {
	switch {
	case s.warnings > 0 && s.last.ownHold(s.ownDatabase):
		return ownHold
	case s.warnings == 0 && s.elapsed >= Base:
		return noSignal
	case s.warnings > 0 && s.sinceNewWarning >= Extension:
		return signalStopped
	default:
		return waitOn
	}
}

type FirstFrame struct {
	Data []byte
	Type string
	Sub  string
	Err  error
}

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

func AwaitPersisted(t *testing.T, horizon *events.Horizon, newest int64, own *store.Store) {
	t.Helper()
	horizon.SetStallWarning(StallWarning, StallWarning)
	if err := WaitInProcess(t, fmt.Sprintf("a persisted horizon of %d", newest), persistedThrough(t.Context(), horizon, newest), own); err != nil {
		t.Fatal(err)
	}
}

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

func PollInProcess(t *testing.T, what string, own *store.Store, condition func() bool) {
	t.Helper()
	poll(t, NewWatchInProcess(t, own), what, 10*time.Millisecond, nil, condition)
}
