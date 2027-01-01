package experimenttest

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// ModelCall is a call with its timestamp within the fixture hour. A call with NoCost is one whose
// every cost the store read was NULL, whatever its USD: the store counts it in unpriced. A NaN or
// infinite USD is a call the store counts as priced but cannot price: its hour's priced_pusd is
// NULL and its priced_usd is not a finite number.
type ModelCall struct {
	At     time.Time
	USD    float64
	NoCost bool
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
// and ToolFacts. Otherwise a nil PricedUSD means every model call is unpriced, a NaN or infinite
// one is an hour with a call whose cost is not a finite number, and PricedPUSD and PUSDOverflow
// are the hour's priced_pusd and pusd_overflow: where both are unset, a non-nil PricedUSD gives
// them as the price of one call (HourPUSD), exact for any whole number of pico-dollars. A test
// that needs the sum of several calls states it with PricedPUSD, and an hour too large to count
// with PUSDOverflow, whose priced_pusd is then NULL. The issue key and version come from the
// session's tie.
type Hour struct {
	Host, SessionID         string
	HourUTC                 time.Time
	OpenMS                  uint64
	States                  []StateTime
	Tools                   []ToolTime
	PricedUSD               *float64
	PricedPUSD              *int64
	PUSDOverflow            bool
	ModelCalls, Unpriced    uint64
	SessionBatch            int32
	SetVersion, ToolVersion uint64
	UsageBatch              int32
	PublishedAt             time.Time
	ModelFacts              []ModelCall
	ToolFacts               []ToolCall
}

// PicoUSD is the store's price of one model call in whole pico-dollars (10^-12 USD): y = max(usd,
// 0) * 1e12 in float64, then floor(y), plus 1 where y - floor(y) >= 0.5, which is y rounded half
// away from zero. A NaN or infinite usd is a call with no price, and answers priced false. A y of
// 2^63 or more, a finite usd whose product is infinite among them, fits no Int64: the call is
// priced but answers overflow and no pico-dollars. The range is checked on y, before any cast.
func PicoUSD(usd float64) (pico int64, priced, overflow bool) {
	if math.IsNaN(usd) || math.IsInf(usd, 0) {
		return 0, false, false
	}
	y := math.Max(usd, 0) * 1e12
	if y >= 0x1p63 {
		return 0, true, true
	}
	floor := math.Floor(y)
	pico = int64(floor)
	if y-floor >= 0.5 {
		pico++
	}
	return pico, true, false
}

// HourPUSD is an hour's priced_pusd and pusd_overflow for these model calls, by the store's rule:
// the exact sum of each priced call's PicoUSD, or nil where no call has a price. A call whose cost
// is a NaN or an infinity makes the sum nil with no overflow, never the sum of the other calls. An
// hour with a priced call that overflows, or whose sum passes 2^63 - 1, answers a nil sum and
// overflow, with or without such a call: never the sum of the calls that fit.
func HourPUSD(calls ...ModelCall) (*int64, bool) {
	var sum *big.Int
	nonFinite, overflow := false, false
	for _, call := range calls {
		if call.NoCost {
			continue
		}
		pico, priced, tooLarge := PicoUSD(call.USD)
		switch {
		case !priced:
			nonFinite = true
		case tooLarge:
			overflow = true
		default:
			if sum == nil {
				sum = new(big.Int)
			}
			sum.Add(sum, big.NewInt(pico))
		}
	}
	if sum != nil && !sum.IsInt64() {
		overflow = true
	}
	if overflow || nonFinite || sum == nil {
		return nil, overflow
	}
	return new(sum.Int64()), false
}

// PricedPUSD is an hour's priced_pusd for model calls of these USD prices (HourPUSD). Calls too
// large to count are a fixture error here: a test of them states PUSDOverflow or uses HourPUSD.
func PricedPUSD(calls ...float64) *int64 {
	modelCalls := make([]ModelCall, len(calls))
	for i, usd := range calls {
		modelCalls[i] = ModelCall{USD: usd}
	}
	sum, overflow := HourPUSD(modelCalls...)
	if overflow {
		panic(fmt.Sprintf("the calls %v are past the store's Int64 pico-dollars", calls))
	}
	return sum
}

func (hour Hour) pricedPUSD() (*int64, bool) {
	switch {
	case hour.PUSDOverflow && hour.PricedPUSD != nil:
		panic(fmt.Sprintf("hour %s of %s states both a priced_pusd and pusd_overflow, which the store never writes", hour.HourUTC, hour.SessionID))
	case hour.PUSDOverflow:
		return nil, true
	case hour.PricedPUSD == nil && hour.PricedUSD != nil:
		return HourPUSD(ModelCall{USD: *hour.PricedUSD})
	}
	return hour.PricedPUSD, false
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
	PricedUSD    any      `json:"priced_usd"`
	PricedPUSD   *int64   `json:"priced_pusd"`
	PUSDOverflow uint8    `json:"pusd_overflow"`
	ModelCalls   uint64   `json:"model_calls"`
	Unpriced     uint64   `json:"unpriced"`
	SessionBatch int32    `json:"session_batch"`
	SetVersion   uint64   `json:"set_version"`
	ToolVersion  uint64   `json:"tool_version"`
	UsageBatch   int32    `json:"usage_batch"`
	PublishedAt  string   `json:"published_at"`
	ModelFacts   [][3]any `json:"model_facts,omitempty"`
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
		models := make([][3]any, len(hour.ModelFacts))
		for n, call := range hour.ModelFacts {
			models[n] = [3]any{call.At.UTC().Format(millisecondLayout), jsonFloat(call.USD), flag(call.NoCost)}
		}
		timedTools := make([][3]any, len(hour.ToolFacts))
		for n, call := range hour.ToolFacts {
			timedTools[n] = [3]any{call.Class, call.From.UTC().Format(millisecondLayout), call.To.UTC().Format(millisecondLayout)}
		}
		pusd, overflow := hour.pricedPUSD()
		var priced any
		if hour.PricedUSD != nil {
			priced = jsonFloat(*hour.PricedUSD)
		}
		rows[i] = hourRow{Host: hour.Host, SessionID: hour.SessionID, HourUTC: hour.HourUTC.UTC().Format(secondLayout),
			OpenMS: hour.OpenMS, States: states, Tools: tools, PricedUSD: priced, PricedPUSD: pusd, PUSDOverflow: flag(overflow),
			ModelCalls: hour.ModelCalls, Unpriced: hour.Unpriced, SessionBatch: hour.SessionBatch, SetVersion: hour.SetVersion,
			ToolVersion: hour.ToolVersion, UsageBatch: hour.UsageBatch,
			PublishedAt: hour.PublishedAt.UTC().Format(microsecondLayout), ModelFacts: models, ToolFacts: timedTools}
	}
	// Each usd must reach the table with the bits the test states: without precise parsing,
	// ClickHouse reads some shortest decimals one bit off, for example the usd just below a call of
	// 1.5 pico-dollars, which would then round to 2.
	insert(t, store, "INSERT INTO events.experiment_session_hours_fixture SETTINGS precise_float_parsing = 1 FORMAT JSONEachRow\n", rows)
}

// jsonFloat is a float64 as a JSON value ClickHouse reads as that Float64: JSON has no NaN or
// infinity, and ClickHouse reads them from these strings.
func jsonFloat(value float64) any {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return strconv.FormatFloat(value, 'g', -1, 64)
	}
	return value
}

func flag(set bool) uint8 {
	if set {
		return 1
	}
	return 0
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
	priced, pricedPUSD := "NULL", "NULL"
	if hour.PricedUSD != nil {
		priced = strconv.FormatFloat(*hour.PricedUSD, 'f', -1, 64)
	}
	pusd, overflow := hour.pricedPUSD()
	if pusd != nil {
		pricedPUSD = strconv.FormatInt(*pusd, 10)
	}
	hours := max(fill.Hours, 1)
	id = "concat(" + quote(fill.Prefix) + ", leftPad(toString(intDiv(number, " + strconv.Itoa(hours) + ")), " + strconv.Itoa(fill.Digits) + ", '0'))"
	exec(t, store, "INSERT INTO events.experiment_session_hours_fixture\nSELECT "+
		strings.Join([]string{quote(hour.Host), id,
			"toDateTime(" + quote(hour.HourUTC.UTC().Format(secondLayout)) + ", 'UTC') + toIntervalHour(number % " + strconv.Itoa(hours) + ")",
			strconv.FormatUint(hour.OpenMS, 10), "[" + strings.Join(states, ", ") + "]", "[" + strings.Join(tools, ", ") + "]",
			priced, pricedPUSD, strconv.Itoa(int(flag(overflow))), strconv.FormatUint(hour.ModelCalls, 10), strconv.FormatUint(hour.Unpriced, 10),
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

// ReadBytes runs read, which must send login's one statement that names view, and is the bytes
// ClickHouse read for that statement. It finds the statement by the query ID of its QueryStart row,
// which the server logs before it runs the statement, and waits for that query ID's QueryFinish
// row: the server can log it after the reader has the whole answer.
func ReadBytes(t testing.TB, store *telemetrytest.Store, login telemetry.Login, view string, read func()) uint64 {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	ask := func(statement string) string {
		t.Helper()
		answer, err := admin.Query(t.Context(), statement+" FORMAT TabSeparated")
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return strings.TrimSpace(answer)
	}
	flush := func() {
		t.Helper()
		if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
			t.Fatalf("flush the store's logs: %v", err)
		}
	}
	since := ask("SELECT toString(now64(6))")
	read()
	flush()
	started := ask("SELECT arrayStringConcat(arraySort(groupArray(query_id)), ' ') FROM system.query_log WHERE type = 'QueryStart' AND is_initial_query = 1 AND user = " +
		quote(login.User) + " AND position(query, " + quote(view) + ") > 0 AND position(query, 'system.query_log') = 0 AND event_time_microseconds >= " + quote(since))
	if started == "" || strings.Contains(started, " ") {
		t.Fatalf("UNKNOWN: %s started the statements [%s] that name %s since %s, want one", login.User, started, view, since)
	}
	ended := testwait.Until(t, "the query log to hold how the statement "+started+" of "+login.User+" ended", func() (string, bool) {
		flush()
		ended := ask("SELECT concat(toString(type), ' ', toString(read_bytes)) FROM system.query_log WHERE query_id = " + quote(started) + " AND type != 'QueryStart'")
		return ended, ended != ""
	})
	kind, count, _ := strings.Cut(ended, " ")
	bytes, err := strconv.ParseUint(count, 10, 64)
	if kind != "QueryFinish" || err != nil || bytes == 0 {
		t.Fatalf("UNKNOWN: the statement %s of %s that names %s ended %q, want a QueryFinish row that read some bytes", started, login.User, view, ended)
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
