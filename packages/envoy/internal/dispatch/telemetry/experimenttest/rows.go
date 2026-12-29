package experimenttest

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// Period is one period of a session's tie, a half-open window in UTC milliseconds.
type Period struct{ FromMS, ToMS int64 }

// StateTime is one R6 state of an hour and the milliseconds the session spent in it.
type StateTime struct {
	State string
	MS    uint64
}

// ToolTime is one class of tool call of an hour, its milliseconds and the calls that began in it.
type ToolTime struct {
	Class  string
	MS     uint64
	Starts uint64
}

// ModelCall is a priced call with its timestamp within the fixture hour.
type ModelCall struct {
	At  time.Time
	USD float64
}

// ToolCall is a tool invocation whose half-open interval falls within the fixture hour.
type ToolCall struct {
	Class    string
	From, To time.Time
}

// Tie is one row of the ties table: a session tied to an issue, its periods and its version. A nil
// EndedAt is a session still open.
type Tie struct {
	IssueKey, Host, SessionID, WorkerRole, FoundBy string
	StartedAt                                      time.Time
	EndedAt                                        *time.Time
	Version                                        uint64
	Periods                                        []Period
}

// Hour is one row of the hours table. With UseTimedCalls, the view takes its calls from ModelFacts
// and ToolFacts. Otherwise a nil PricedUSD means every model call is unpriced. The issue key and
// version come from the session's tie.
type Hour struct {
	Host, SessionID         string
	HourUTC                 time.Time
	OpenMS                  uint64
	States                  []StateTime
	Tools                   []ToolTime
	PricedUSD               *float64
	ModelCalls, Unpriced    uint64
	SessionBatch            int32
	SetVersion, ToolVersion uint64
	UsageBatch              int32
	PublishedAt             time.Time
	ModelFacts              []ModelCall
	ToolFacts               []ToolCall
}

const (
	millisecondLayout = "2006-01-02 15:04:05.000"
	microsecondLayout = "2006-01-02 15:04:05.000000"
	nanosecondLayout  = "2006-01-02 15:04:05.000000000"
	secondLayout      = "2006-01-02 15:04:05"
)

type tieRow struct {
	IssueKey   string     `json:"issue_key"`
	Host       string     `json:"host"`
	SessionID  string     `json:"session_id"`
	WorkerRole string     `json:"worker_role"`
	FoundBy    string     `json:"found_by"`
	StartedAt  string     `json:"started_at"`
	EndedAt    *string    `json:"ended_at"`
	Version    uint64     `json:"version"`
	Periods    [][2]int64 `json:"periods"`
}

type hourRow struct {
	Host         string   `json:"host"`
	SessionID    string   `json:"session_id"`
	HourUTC      string   `json:"hour_utc"`
	OpenMS       uint64   `json:"open_ms"`
	States       [][]any  `json:"states"`
	Tools        [][]any  `json:"tools"`
	PricedUSD    *float64 `json:"priced_usd"`
	ModelCalls   uint64   `json:"model_calls"`
	Unpriced     uint64   `json:"unpriced"`
	SessionBatch int32    `json:"session_batch"`
	SetVersion   uint64   `json:"set_version"`
	ToolVersion  uint64   `json:"tool_version"`
	UsageBatch   int32    `json:"usage_batch"`
	PublishedAt  string   `json:"published_at"`
	ModelFacts   [][2]any `json:"model_facts,omitempty"`
	ToolFacts    [][3]any `json:"tool_facts,omitempty"`
}

// WriteTies inserts ties into the ties table; none is no insert.
func WriteTies(t testing.TB, store *telemetrytest.Store, ties ...Tie) {
	t.Helper()
	rows := make([]any, len(ties))
	for i, tie := range ties {
		periods := make([][2]int64, len(tie.Periods))
		for p, period := range tie.Periods {
			periods[p] = [2]int64{period.FromMS, period.ToMS}
		}
		var ended *string
		if tie.EndedAt != nil {
			at := tie.EndedAt.UTC().Format(nanosecondLayout)
			ended = &at
		}
		rows[i] = tieRow{IssueKey: tie.IssueKey, Host: tie.Host, SessionID: tie.SessionID, WorkerRole: tie.WorkerRole,
			FoundBy: tie.FoundBy, StartedAt: tie.StartedAt.UTC().Format(nanosecondLayout), EndedAt: ended,
			Version: tie.Version, Periods: periods}
	}
	insert(t, store, "INSERT INTO events.experiment_session_ties_fixture FORMAT JSONEachRow\n", rows)
}

// WriteHours inserts hours into the hours table; none is no insert.
func WriteHours(t testing.TB, store *telemetrytest.Store, hours ...Hour) {
	t.Helper()
	rows := make([]any, len(hours))
	for i, hour := range hours {
		states := make([][]any, len(hour.States))
		for s, state := range hour.States {
			states[s] = []any{state.State, state.MS}
		}
		tools := make([][]any, len(hour.Tools))
		for c, tool := range hour.Tools {
			tools[c] = []any{tool.Class, tool.MS, tool.Starts}
		}
		models := make([][2]any, len(hour.ModelFacts))
		for n, call := range hour.ModelFacts {
			models[n] = [2]any{call.At.UTC().Format(millisecondLayout), call.USD}
		}
		timedTools := make([][3]any, len(hour.ToolFacts))
		for n, call := range hour.ToolFacts {
			timedTools[n] = [3]any{call.Class, call.From.UTC().Format(millisecondLayout), call.To.UTC().Format(millisecondLayout)}
		}
		rows[i] = hourRow{Host: hour.Host, SessionID: hour.SessionID, HourUTC: hour.HourUTC.UTC().Format(secondLayout),
			OpenMS: hour.OpenMS, States: states, Tools: tools, PricedUSD: hour.PricedUSD, ModelCalls: hour.ModelCalls,
			Unpriced: hour.Unpriced, SessionBatch: hour.SessionBatch, SetVersion: hour.SetVersion,
			ToolVersion: hour.ToolVersion, UsageBatch: hour.UsageBatch,
			PublishedAt: hour.PublishedAt.UTC().Format(microsecondLayout), ModelFacts: models, ToolFacts: timedTools}
	}
	insert(t, store, "INSERT INTO events.experiment_session_hours_fixture FORMAT JSONEachRow\n", rows)
}

func insert(t testing.TB, store *telemetrytest.Store, statement string, rows []any) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	var body strings.Builder
	body.WriteString(statement)
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode a fixture row: %v", err)
		}
		body.Write(line)
		body.WriteByte('\n')
	}
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), body.String()); err != nil {
		t.Fatalf("write %d fixture rows: %v", len(rows), err)
	}
}

// Fill is a bulk of Count sessions, which WriteSessions writes in one insert a table: each session
// takes Tie and Hour as they stand, with the session id Prefix and the session's number counted
// from 0 and padded to Digits, and has a row for each of Hours consecutive hours from
// Hour.HourUTC, one where Hours is 0. A zero Hour.HourUTC fills no hour row.
type Fill struct {
	Count, Digits, Hours int
	Prefix               string
	Tie                  Tie
	Hour                 Hour
}

// ID is the session id of the fill's session number i, counted from 0.
func (f Fill) ID(i int) string { return fmt.Sprintf("%s%0*d", f.Prefix, f.Digits, i) }

// WriteSessions fills the two tables with the fill's sessions, one insert each, so that a test
// reaches past the reader's page rank without a row at a time.
func WriteSessions(t testing.TB, store *telemetrytest.Store, fill Fill) {
	t.Helper()
	if fill.Count <= 0 {
		t.Fatalf("a fill of %d sessions writes nothing: give it a count", fill.Count)
	}
	id := "concat(" + quote(fill.Prefix) + ", leftPad(toString(number), " + strconv.Itoa(fill.Digits) + ", '0'))"
	from := "\nFROM numbers(" + strconv.Itoa(fill.Count) + ")"
	tie := fill.Tie
	ended := "NULL"
	if tie.EndedAt != nil {
		ended = storeTime(*tie.EndedAt, 9, nanosecondLayout)
	}
	periods := make([]string, len(tie.Periods))
	for i, period := range tie.Periods {
		periods[i] = "(" + strconv.FormatInt(period.FromMS, 10) + ", " + strconv.FormatInt(period.ToMS, 10) + ")"
	}
	exec(t, store, "INSERT INTO events.experiment_session_ties_fixture\nSELECT "+
		strings.Join([]string{id, quote(tie.Host), quote(tie.IssueKey), strconv.FormatUint(tie.Version, 10), quote(tie.WorkerRole),
			quote(tie.FoundBy), storeTime(tie.StartedAt, 9, nanosecondLayout), ended,
			"[" + strings.Join(periods, ", ") + "]"}, ", ")+from)
	if fill.Hour.HourUTC.IsZero() {
		return
	}
	hour := fill.Hour
	states := make([]string, len(hour.States))
	for i, state := range hour.States {
		states[i] = "(" + quote(state.State) + ", " + strconv.FormatUint(state.MS, 10) + ")"
	}
	tools := make([]string, len(hour.Tools))
	for i, tool := range hour.Tools {
		tools[i] = "(" + quote(tool.Class) + ", " + strconv.FormatUint(tool.MS, 10) + ", " + strconv.FormatUint(tool.Starts, 10) + ")"
	}
	priced := "NULL"
	if hour.PricedUSD != nil {
		priced = strconv.FormatFloat(*hour.PricedUSD, 'f', -1, 64)
	}
	hours := max(fill.Hours, 1)
	id = "concat(" + quote(fill.Prefix) + ", leftPad(toString(intDiv(number, " + strconv.Itoa(hours) + ")), " + strconv.Itoa(fill.Digits) + ", '0'))"
	exec(t, store, "INSERT INTO events.experiment_session_hours_fixture\nSELECT "+
		strings.Join([]string{quote(hour.Host), id,
			"toDateTime(" + quote(hour.HourUTC.UTC().Format(secondLayout)) + ", 'UTC') + toIntervalHour(number % " + strconv.Itoa(hours) + ")",
			strconv.FormatUint(hour.OpenMS, 10), "[" + strings.Join(states, ", ") + "]", "[" + strings.Join(tools, ", ") + "]",
			priced, strconv.FormatUint(hour.ModelCalls, 10), strconv.FormatUint(hour.Unpriced, 10),
			strconv.FormatInt(int64(hour.SessionBatch), 10), strconv.FormatUint(hour.SetVersion, 10),
			strconv.FormatUint(hour.ToolVersion, 10), strconv.FormatInt(int64(hour.UsageBatch), 10),
			storeTime(hour.PublishedAt, 6, microsecondLayout)}, ", ")+"\nFROM numbers("+strconv.Itoa(fill.Count*hours)+")")
}

// LimitedReader makes a login of telemetry.RoleDispatchReader whose own max_bytes_to_read is
// bytes, below the role's limit, which the role's constraint allows, and answers it: a read of a
// small fixture passes its read limit and is refused as one of the role's reads past the role's
// limit is (ClickHouse's code 307).
func LimitedReader(t testing.TB, store *telemetrytest.Store, bytes uint64) telemetry.Login {
	t.Helper()
	login := telemetry.Login{User: fmt.Sprintf("legion_dispatch_within_%d", bytes), Password: "within"}
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"CREATE USER IF NOT EXISTS " + login.User + " IDENTIFIED WITH sha256_password BY '" + login.Password + "' SETTINGS max_bytes_to_read = " +
			strconv.FormatUint(bytes, 10),
		"GRANT " + telemetry.RoleDispatchReader + " TO " + login.User,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make a reader within %d bytes: %s: %v", bytes, statement, err)
		}
	}
	limit, err := store.Client(login).Query(t.Context(), "SELECT getSetting('max_bytes_to_read') FORMAT TabSeparated")
	if err != nil || strings.TrimSpace(limit) != strconv.FormatUint(bytes, 10) {
		t.Fatalf("the reader within %d bytes reads with max_bytes_to_read %q (%v), want %d", bytes, strings.TrimSpace(limit), err, bytes)
	}
	return login
}

// LastReadBytes is the bytes ClickHouse read for the newest statement login finished that names
// view, from the store's query log.
func LastReadBytes(t testing.TB, store *telemetrytest.Store, login telemetry.Login, view string) uint64 {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatalf("flush the store's logs: %v", err)
	}
	answer, err := admin.Query(t.Context(), "SELECT read_bytes FROM system.query_log WHERE type = 'QueryFinish' AND user = "+quote(login.User)+
		" AND position(query, "+quote(view)+") > 0 AND position(query, 'system.query_log') = 0 ORDER BY event_time_microseconds DESC LIMIT 1 FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("read the bytes of %s's newest read of %s: %v", login.User, view, err)
	}
	bytes, err := strconv.ParseUint(strings.TrimSpace(answer), 10, 64)
	if err != nil || bytes == 0 {
		t.Fatalf("UNKNOWN: the query log holds no finished read of %s by %s (%q)", view, login.User, answer)
	}
	return bytes
}

func exec(t testing.TB, store *telemetrytest.Store, statement string) {
	t.Helper()
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func storeTime(at time.Time, places int, layout string) string {
	return "toDateTime64(" + quote(at.UTC().Format(layout)) + ", " + strconv.Itoa(places) + ", 'UTC')"
}

var literalEscapes = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

func quote(text string) string { return "'" + literalEscapes.Replace(text) + "'" }
