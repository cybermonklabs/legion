package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const nearCopyChecksStatement = `select count(*), percentile_cont(0.5) within group (order by read_ms) as p50,
       percentile_cont(0.95) within group (order by read_ms) as p95,
       percentile_cont(0.99) within group (order by read_ms) as p99
from near_copy_checks
where outcome <> 'refused' and created_at >= $1 and created_at < $2;
`

const keyFillsStatement = `select (select paused from public.key_fill_control) as paused,
       count(*) as tables_begun,
       count(done_at) as tables_done,
       coalesce(sum(filled), 0) as rows_filled,
       min(started_at) as first_start,
       max(done_at) as last_done,
       coalesce(jsonb_agg(jsonb_build_object('table', table_name, 'next_block', next_block, 'filled', filled, 'started_at', started_at) order by table_name)
                filter (where done_at is null), '[]') as not_done
  from public.key_fills
`

func dbReadingsTestDB(t *testing.T) (*pgx.Conn, string) {
	t.Helper()
	url := storetest.Empty(t)
	ctx, cancel := context.WithTimeout(context.Background(), pgReadTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn, url
}

func dbReadingsExec(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func dbReadingFile(t *testing.T, name, sql string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".sql")
	if err := os.WriteFile(path, []byte(sql), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func dbReadingOf(t *testing.T, spec, sql string) dbReading {
	t.Helper()
	name, _, _ := strings.Cut(spec, ":")
	var readings dbReadingFlags
	if err := readings.Set(spec + "=" + dbReadingFile(t, name, sql)); err != nil {
		t.Fatalf("-reading %s: %v", spec, err)
	}
	return readings[0]
}

func dbReadingRow(t *testing.T, res dbReadingResult) []json.RawMessage {
	t.Helper()
	if res.State != dbReadingOK || len(res.Rows) != 1 {
		t.Fatalf("the %s edge's reading is %s with %d rows (%s %s), want ok with one row", res.Edge, res.State, len(res.Rows), res.SQLState, res.Reason)
	}
	var row []json.RawMessage
	if err := json.Unmarshal(res.Rows[0], &row); err != nil {
		t.Fatalf("the row %s is no JSON array: %v", res.Rows[0], err)
	}
	return row
}

// TestADBReadingCountsTheRowsBetweenTheWindowsEdges: the near-copy checks' statement counts the
// three rows of near_copy_checks created between the window's start ($1) and its end ($2), and not
// the one created before the start.
func TestADBReadingCountsTheRowsBetweenTheWindowsEdges(t *testing.T) {
	t.Parallel()
	conn, _ := dbReadingsTestDB(t)
	dbReadingsExec(t, conn, `create table near_copy_checks (outcome text not null, read_ms double precision not null, created_at timestamptz not null)`)
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	for _, r := range []struct {
		ms float64
		at time.Time
	}{{10, start}, {20, start.Add(10 * time.Minute)}, {30, end.Add(-time.Second)}, {40, start.Add(-time.Minute)}} {
		dbReadingsExec(t, conn, `insert into near_copy_checks values ('kept', $1, $2)`, r.ms, r.at)
	}
	run := newDBReadingsRun(conn, []dbReading{dbReadingOf(t, "near-copy-checks:end:10s", nearCopyChecksStatement)})
	run.atEdge(dbReadingEdgeStart, start)
	run.atEdge(dbReadingEdgeEnd, end)

	results := run.file.Readings[0].Results
	if len(results) != 1 || results[0].Edge != dbReadingEdgeEnd {
		t.Fatalf("a reading of the end edge alone has results %+v, want one at the end", results)
	}
	if want := []string{"count", "p50", "p95", "p99"}; !slices.Equal(results[0].Columns, want) {
		t.Errorf("the reading's columns are %v, want %v", results[0].Columns, want)
	}
	row := dbReadingRow(t, results[0])
	if string(row[0]) != "3" || string(row[1]) != "20" {
		t.Errorf("the reading counts %s rows with a p50 of %s ms, want 3 and 20: the rows from $1 %s to $2 %s", row[0], row[1], start, end)
	}
}

// TestADBReadingOfATableTheBuildLacksIsNotRun: the key fills' statement over a database without
// key_fills is not run at the start edge, naming SQLSTATE 42P01 and the missing table, and once the
// tables are made it reads them at the end edge.
func TestADBReadingOfATableTheBuildLacksIsNotRun(t *testing.T) {
	t.Parallel()
	conn, _ := dbReadingsTestDB(t)
	run := newDBReadingsRun(conn, []dbReading{dbReadingOf(t, "key-fills:start,end:5s", keyFillsStatement)})
	start := time.Now().UTC()
	run.atEdge(dbReadingEdgeStart, start)

	dbReadingsExec(t, conn, `create table public.key_fill_control (paused boolean not null)`)
	dbReadingsExec(t, conn, `create table public.key_fills (table_name text primary key, next_block bigint, filled bigint not null, started_at timestamptz not null, done_at timestamptz)`)
	dbReadingsExec(t, conn, `insert into public.key_fill_control values (false)`)
	dbReadingsExec(t, conn, `insert into public.key_fills values ('events', null, 900, now(), now()), ('issues', 40, 12, now(), null)`)
	run.atEdge(dbReadingEdgeEnd, start.Add(time.Minute))

	results := run.file.Readings[0].Results
	if len(results) != 2 {
		t.Fatalf("a reading of both edges has %d results, want 2: %+v", len(results), results)
	}
	if r := results[0]; r.Edge != dbReadingEdgeStart || r.State != dbReadingNotRun || r.SQLState != "42P01" || !strings.Contains(r.Reason, "key_fills") || len(r.Rows) != 0 {
		t.Errorf("before key_fills exists the start edge's reading is %+v, want not_run with 42P01 naming key_fills and no rows", r)
	}
	row := dbReadingRow(t, results[1])
	if string(row[0]) != "false" || string(row[1]) != "2" || string(row[2]) != "1" || string(row[3]) != "912" {
		t.Errorf("once the tables exist the end edge reads paused %s, %s tables begun, %s done and %s rows filled, want false, 2, 1 and 912", row[0], row[1], row[2], row[3])
	}
	var notDone []map[string]any
	if err := json.Unmarshal(row[6], &notDone); err != nil || len(notDone) != 1 || notDone[0]["table"] != "issues" {
		t.Errorf("the end edge's not_done is %s, want the jsonb list of the one table not done, issues", row[6])
	}
}

// TestADBReadingThatWritesFailsAndWritesNothing: a reading runs in a read-only transaction, so an
// insert fails with SQLSTATE 25006 and its row is not in the table afterwards.
func TestADBReadingThatWritesFailsAndWritesNothing(t *testing.T) {
	t.Parallel()
	conn, _ := dbReadingsTestDB(t)
	dbReadingsExec(t, conn, `create table reading_writes (id int)`)
	run := newDBReadingsRun(conn, []dbReading{dbReadingOf(t, "writes:end:5s", `insert into reading_writes values (1)`)})
	at := time.Now().UTC()
	run.atEdge(dbReadingEdgeStart, at)
	run.atEdge(dbReadingEdgeEnd, at.Add(time.Minute))

	if r := run.file.Readings[0].Results[0]; r.State != dbReadingFailed || r.SQLState != "25006" {
		t.Errorf("an insert's reading is %+v, want failed with SQLSTATE 25006", r)
	}
	var rows int
	if err := conn.QueryRow(context.Background(), `select count(*) from reading_writes`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("after the insert's reading reading_writes holds %d rows (%v), want 0", rows, err)
	}
}

// TestADBReadingPastItsLimitTimesOut: Postgres cancels a statement that runs past the reading's
// limit, so select pg_sleep(2) under a limit of 1 s is timed_out, after about 1 s.
func TestADBReadingPastItsLimitTimesOut(t *testing.T) {
	t.Parallel()
	conn, _ := dbReadingsTestDB(t)
	run := newDBReadingsRun(conn, []dbReading{dbReadingOf(t, "sleeps:end:1s", `select pg_sleep(2)`)})
	at := time.Now().UTC()
	run.atEdge(dbReadingEdgeStart, at)
	run.atEdge(dbReadingEdgeEnd, at.Add(time.Minute))

	if r := run.file.Readings[0].Results[0]; r.State != dbReadingTimedOut || r.SQLState != "57014" || r.DurationMs < 900 || r.DurationMs >= 2000 {
		t.Errorf("select pg_sleep(2) under a 1 s limit is %+v, want timed_out with SQLSTATE 57014 after 900 to 2000 ms", r)
	}
}

// TestADBReadingsThirdParameterIsTheStartEdgesXmax: $3 is pg_current_snapshot()'s xmax read at the
// start edge, so at the end edge it is the file's start_xmax, at most the id of a transaction that
// committed after the start edge, and the transactions since it count that one.
func TestADBReadingsThirdParameterIsTheStartEdgesXmax(t *testing.T) {
	t.Parallel()
	conn, _ := dbReadingsTestDB(t)
	run := newDBReadingsRun(conn, []dbReading{dbReadingOf(t, "since-start:end:5s",
		`select $3 as since, pg_snapshot_xmax(pg_current_snapshot())::text::bigint - $3 as transactions`)})
	at := time.Now().UTC()
	run.atEdge(dbReadingEdgeStart, at)

	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var written int64
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text::bigint`).Scan(&written); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	run.atEdge(dbReadingEdgeEnd, at.Add(time.Minute))

	if run.file.StartXmax == nil {
		t.Fatalf("the start edge recorded no xmax: %+v", run.file)
	}
	row := dbReadingRow(t, run.file.Readings[0].Results[0])
	var since, transactions int64
	if json.Unmarshal(row[0], &since) != nil || json.Unmarshal(row[1], &transactions) != nil {
		t.Fatalf("the row %s %s holds no two numbers", row[0], row[1])
	}
	if since != *run.file.StartXmax || since > written || transactions < 1 {
		t.Errorf("$3 at the end edge is %d with %d transactions since; want the start edge's xmax %d, at most %d (the transaction after the start edge), and at least 1 since",
			since, transactions, *run.file.StartXmax, written)
	}
}

func runPGStatementsReading(t *testing.T, url string, extra ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	withFakePGStats(t, newFakePGStats())
	args := append([]string{"-step", dir, "-pg-file", credentialFileAt(t, "pg-url", url+"\n"), "-window", "60ms", "-interval", "20ms"}, extra...)
	return dir, runPGStatements(args)
}

// TestPGStatementsKeepsItsDBReadingsBesideItsStatements: pg-statements runs each -reading at its
// edges on the -pg-file database and writes db-readings.json beside pg-statements.json, $1 the start
// edge's time; with no -reading it writes no such file, and a statement of more than three
// parameters is refused before the window, writing neither file.
//
//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsKeepsItsDBReadingsBesideItsStatements(t *testing.T) {
	_, url := dbReadingsTestDB(t)
	dir, err := runPGStatementsReading(t, url,
		"-reading", "one:start,end:5s="+dbReadingFile(t, "one", `select 1 as one`),
		"-reading", "window:end:5s="+dbReadingFile(t, "window", `select $1 < $2 as ordered, $1 as start`))
	if err != nil {
		t.Fatalf("pg-statements with two readings: %v", err)
	}
	var stats pgStatementsOut
	if b, err := os.ReadFile(filepath.Join(dir, pgStatementsFileName)); err != nil || json.Unmarshal(b, &stats) != nil {
		t.Fatalf("pg-statements wrote no %s: %v", pgStatementsFileName, err)
	}
	var file dbReadingsFile
	b, err := os.ReadFile(filepath.Join(dir, dbReadingsFileName))
	if err != nil || json.Unmarshal(b, &file) != nil {
		t.Fatalf("pg-statements with -reading wrote no %s beside %s: %v", dbReadingsFileName, pgStatementsFileName, err)
	}
	if len(file.Readings) != 2 || file.Readings[0].Name != "one" || file.Readings[1].Name != "window" {
		t.Fatalf("%s holds readings %s, want one and window in the order given", dbReadingsFileName, b)
	}
	if one := file.Readings[0]; !slices.Equal(one.Edges, []string{dbReadingEdgeStart, dbReadingEdgeEnd}) || one.Limit != "5s" || len(one.SHA256) != 64 ||
		len(one.Results) != 2 || one.Results[0].Edge != dbReadingEdgeStart || one.Results[1].Edge != dbReadingEdgeEnd {
		t.Errorf("the reading one is %+v, want edges start and end, limit 5s, its statement's sha256 and a result at each edge", one)
	}
	if file.WindowStart == nil || !file.WindowStart.Equal(stats.StartedAt) || file.WindowEnd == nil || !file.WindowEnd.After(*file.WindowStart) {
		t.Errorf("%s's window is %v to %v, want from %s's started_at %s to a later end", dbReadingsFileName, file.WindowStart, file.WindowEnd, pgStatementsFileName, stats.StartedAt)
	}
	if row := dbReadingRow(t, file.Readings[1].Results[0]); string(row[0]) != "true" {
		t.Errorf("the reading window has $1 < $2 %s, want true", row[0])
	}

	dir, err = runPGStatementsReading(t, url)
	if err != nil {
		t.Fatalf("pg-statements with no reading: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, dbReadingsFileName)); !os.IsNotExist(err) {
		t.Errorf("pg-statements with no -reading left %s (%v)", dbReadingsFileName, err)
	}

	dir, err = runPGStatementsReading(t, url, "-reading", "four:end:5s="+dbReadingFile(t, "four", `select $1::timestamptz, $2::timestamptz, $3::bigint, $4::int`))
	if err == nil || !strings.Contains(err.Error(), "four") || !strings.Contains(err.Error(), "4 parameters") {
		t.Errorf("pg-statements with a reading of 4 parameters answered %v, want a refusal naming the reading and its 4 parameters", err)
	}
	for _, f := range []string{pgStatementsFileName, dbReadingsFileName} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("pg-statements refused a reading of 4 parameters and left %s (%v)", f, err)
		}
	}
}

// TestPGStatementsRefusesAMalformedReading: a -reading whose name, edges, limit or file is not
// NAME:EDGES:LIMIT=FILE's, or a name given twice, is a flag refusal, before any connection.
func TestPGStatementsRefusesAMalformedReading(t *testing.T) {
	t.Parallel()
	statement := dbReadingFile(t, "ok", `select 1`)
	empty := dbReadingFile(t, "empty", " \n\t")
	large := dbReadingFile(t, "large", "select 1 "+strings.Repeat("-", dbReadingStatementMax))
	for _, tc := range []struct {
		values []string
		want   string
	}{
		{[]string{"one:end:5s"}, "NAME:EDGES:LIMIT=FILE"},
		{[]string{"One:end:5s=" + statement}, "name"},
		{[]string{"one_two:end:5s=" + statement}, "name"},
		{[]string{"one:middle:5s=" + statement}, "edges"},
		{[]string{"one:end,start:5s=" + statement}, "edges"},
		{[]string{"one:end:soon=" + statement}, "limit"},
		{[]string{"one:end:0s=" + statement}, "limit"},
		{[]string{"one:end:121s=" + statement}, "limit"},
		{[]string{"one:end:5s=" + filepath.Join(t.TempDir(), "absent.sql")}, "absent.sql"},
		{[]string{"one:end:5s=" + empty}, "no statement"},
		{[]string{"one:end:5s=" + large}, "65536"},
		{[]string{"one:end:5s=" + statement, "one:start:5s=" + statement}, "twice"},
	} {
		args := []string{"pg-statements", "-step", t.TempDir(), "-pg", "postgres://loadgen@127.0.0.1:1/dispatch"}
		for _, v := range tc.values {
			args = append(args, "-reading", v)
		}
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen(args, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "-reading") || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("-reading %v: exit %d, stderr %q; want exit 2 and a refusal naming %s", tc.values, code, &stderr, tc.want)
		}
	}
}

type judgedDBReadings struct {
	DBReadings *reportDBReadings `json:"db_readings"`
	Measures   []measure         `json:"measures"`
}

func judgeDBReadings(t *testing.T, dir string) (judgedDBReadings, string, int) {
	t.Helper()
	_, md, code := judgeStep(t, dir)
	b, err := os.ReadFile(filepath.Join(dir, reportFile))
	if err != nil {
		t.Fatal(err)
	}
	var rep judgedDBReadings
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	return rep, md, code
}

// TestTheJudgeReportsEachDBReadingAndDecidesNothing: a step with db-readings.json gets a line in
// report.json's db_readings and REPORT.md's Database readings for each reading at each of its edges,
// with its state, its row count and, for at most dbReadingFewRows rows, the rows; a failed or timed
// out reading changes no measure and no exit. A step without the file gets no line and is judged.
func TestTheJudgeReportsEachDBReadingAndDecidesNothing(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	readAssembledInput(t, dir)
	bare, bareMD, bareCode := judgeDBReadings(t, dir)
	if bare.DBReadings != nil || strings.Contains(bareMD, "## Database readings") {
		t.Errorf("a step without %s has the readings %+v and REPORT.md section %t, want none", dbReadingsFileName, bare.DBReadings, strings.Contains(bareMD, "## Database readings"))
	}

	at := winStart.Add(30 * time.Minute)
	many := make([]json.RawMessage, dbReadingFewRows+1)
	for i := range many {
		many[i] = json.RawMessage(`[1]`)
	}
	writeJudgeStepJSON(t, dir, dbReadingsFileName, dbReadingsFile{WindowStart: &winStart, WindowEnd: &at, Readings: []dbReadingRecord{
		{Name: "near-copy-checks", Edges: []string{dbReadingEdgeEnd}, Limit: "10s", SHA256: strings.Repeat("a", 64), Results: []dbReadingResult{
			{Edge: dbReadingEdgeEnd, At: at, DurationMs: 12, State: dbReadingOK, Columns: []string{"count", "p50"}, Rows: []json.RawMessage{json.RawMessage(`[3,20]`)}}}},
		{Name: "key-fills", Edges: []string{dbReadingEdgeStart, dbReadingEdgeEnd}, Limit: "5s", SHA256: strings.Repeat("b", 64), Results: []dbReadingResult{
			{Edge: dbReadingEdgeStart, At: winStart, DurationMs: 3, State: dbReadingNotRun, SQLState: "42P01", Reason: `relation "public.key_fills" does not exist`}}},
		{Name: "events-published", Edges: []string{dbReadingEdgeEnd}, Limit: "60s", SHA256: strings.Repeat("c", 64), Results: []dbReadingResult{
			{Edge: dbReadingEdgeEnd, At: at, DurationMs: 60000, State: dbReadingTimedOut, SQLState: "57014", Reason: "canceling statement due to statement timeout"}}},
		{Name: "writes", Edges: []string{dbReadingEdgeEnd}, Limit: "5s", SHA256: strings.Repeat("d", 64), Results: []dbReadingResult{
			{Edge: dbReadingEdgeEnd, At: at, DurationMs: 1, State: dbReadingFailed, SQLState: "25006", Reason: "cannot execute INSERT in a read-only transaction"}}},
		{Name: "many", Edges: []string{dbReadingEdgeEnd}, Limit: "5s", SHA256: strings.Repeat("e", 64), Results: []dbReadingResult{
			{Edge: dbReadingEdgeEnd, At: at, DurationMs: 2, State: dbReadingOK, Columns: []string{"n"}, Rows: many}}},
	}})
	got, md, code := judgeDBReadings(t, dir)
	if code != bareCode || !slices.EqualFunc(got.Measures, bare.Measures, func(a, b measure) bool { return a.ID == b.ID && a.State == b.State && a.Gated == b.Gated }) {
		t.Errorf("the readings changed the judgment: exit %d, want %d, or a measure's state", code, bareCode)
	}
	if got.DBReadings == nil {
		t.Fatalf("report.json holds no db_readings for a step with %s", dbReadingsFileName)
	}
	type line struct {
		name, edge, state string
		rows              int
		given             bool
	}
	var lines []line
	for _, l := range got.DBReadings.Lines {
		lines = append(lines, line{l.Name, l.Edge, l.State, l.RowCount, l.Rows != nil})
	}
	want := []line{
		{"near-copy-checks", "end", "ok", 1, true},
		{"key-fills", "start", "not_run", 0, false},
		{"key-fills", "end", dbReadingMissing, 0, false},
		{"events-published", "end", "timed_out", 0, false},
		{"writes", "end", "failed", 0, false},
		{"many", "end", "ok", dbReadingFewRows + 1, false},
	}
	if !slices.Equal(lines, want) {
		t.Errorf("report.json's db_readings lines are %+v, want %+v", lines, want)
	}
	for _, s := range []string{
		"## Database readings",
		"| near-copy-checks | end | " + at.Format(time.RFC3339) + " | ok | 1 | 12 ms | count, p50: [3,20] |",
		"| key-fills | start | " + winStart.Format(time.RFC3339) + " | not_run | 0 | 3 ms | 42P01: relation \"public.key_fills\" does not exist |",
		"| key-fills | end | — | " + dbReadingMissing + " | 0 | — |",
		"| events-published | end | " + at.Format(time.RFC3339) + " | timed_out | 0 | 60000 ms | 57014: canceling statement due to statement timeout |",
		"| writes | end | " + at.Format(time.RFC3339) + " | failed | 0 | 1 ms | 25006: cannot execute INSERT in a read-only transaction |",
		"| many | end | " + at.Format(time.RFC3339) + " | ok | 6 | 2 ms | rows not given:",
	} {
		if !strings.Contains(md, s) {
			_, section, _ := strings.Cut(md, "## Database readings")
			t.Errorf("REPORT.md lacks %q; its Database readings section is:\n%s", s, section)
		}
	}
}
