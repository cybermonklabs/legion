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

const StallWarning = 250 * time.Millisecond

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

// heldIn reports whether the warning names a holder in database. A warning whose diagnosis failed
// names no database (horizon.go's diagnosis_error arm), and neither does one that found no holder
// ("none open now"), so neither names a hold in any. The warning names only the oldest holder at
// diagnosis time, so a foreign holder can mask one of Dispatch's own.
func (w Warning) heldIn(database string) bool {
	return w.Named && w.Database == database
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

type Watch struct {
	warnings    func() []Warning
	ownDatabase string
	probe       Querier
	reading     context.Context
	before      int
}

type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func NewWatch(t *testing.T, warnings func() []Warning, ownDatabase string, probe Querier) *Watch {
	t.Helper()
	return &Watch{warnings: warnings, ownDatabase: ownDatabase, probe: probe, reading: testwait.ReadingContext(t), before: len(warnings())}
}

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

func (w *Watch) Poll(t *testing.T, what string, detail func() string, condition func() bool) {
	t.Helper()
	returned := false
	defer func() {
		if !returned && detail != nil {
			t.Log(detail())
		}
	}()
	testwait.Until(t, what, func() (*Watch, bool) { return w, condition() })
	returned = true
}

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
	NewWatchInProcess(t, own).Poll(t, what, nil, condition)
}
