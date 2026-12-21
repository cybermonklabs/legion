package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// fakeKindsDatabase is the database the kinds phase reads, as a test's statement answers: the pick
// of P01-4 (todo) and P01-1 to P01-3; a reading at the clock's time of the counters writes
// moved, each reading itself one WAL record; pg_walinspect in public, and one relation and one
// resource manager for each range.
type fakeKindsDatabase struct {
	mu       sync.Mutex
	now      func() time.Time
	readings []string
	records  int64
	issues   [3]int64
	events   int64
	last     [3]int64
}

type fakeKindsRow struct {
	value any
	err   error
}

func (r fakeKindsRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	switch d := dest[0].(type) {
	case *[]byte:
		*d = r.value.([]byte)
	case *string:
		*d = r.value.(string)
	default:
		return fmt.Errorf("the fake scans no %T", dest[0])
	}
	return nil
}

func (db *fakeKindsDatabase) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(sql, "with eligible"):
		return fakeKindsRow{value: []byte(`{"status": {"key": "P01-4", "number": 4, "status": "todo"},
			"others": [{"key": "P01-1", "number": 1, "status": "todo"}, {"key": "P01-2", "number": 2, "status": "backlog"}, {"key": "P01-3", "number": 3, "status": "todo"}]}`)}
	case strings.Contains(sql, "pg_stat_wal w"):
		db.readings = append(db.readings, args[0].(string)+" "+args[1].(string))
		at := db.now()
		reading := fmt.Sprintf(`{"phase" : %q, "when" : %q, "at" : %q, "epoch" : %d, "lsn" : "0/%X", "records" : %d, "fpi" : 0, "bytes" : %d, `+
			`"n_tup_ins" : %d, "n_tup_upd" : %d, "n_tup_hot_upd" : %d, "autovacuum_count" : 0, "autoanalyze_count" : 0, "total_autovacuum_time" : 0, "total_autoanalyze_time" : 0, `+
			`"issue_last_event" : {"n_tup_ins" : %d, "n_tup_upd" : %d, "n_tup_hot_upd" : %d, "autovacuum_count" : 0, "autoanalyze_count" : 0, "total_autovacuum_time" : 0, "total_autoanalyze_time" : 0}, `+
			`"events_n_tup_ins" : %d}`, args[0], args[1], at.UTC().Format(time.RFC3339), at.Unix(), 0x1000+db.records*100, db.records, db.records*100,
			db.issues[0], db.issues[1], db.issues[2], db.last[0], db.last[1], db.last[2], db.events)
		db.records++
		return fakeKindsRow{value: []byte(reading)}
	case strings.Contains(sql, "pg_extension e join pg_namespace"):
		return fakeKindsRow{value: "public"}
	case strings.Contains(sql, "pg_get_wal_stats"):
		return fakeKindsRow{value: []byte(`{"by_record_type" : [{"record_type" : "Heap/HOT_UPDATE", "count" : 2, "record_size" : 140, "fpi_size" : 0, "combined_size" : 140}],
			"rows" : [{"resource_manager" : "Heap", "count" : 2, "record_size" : 140, "fpi_size" : 0, "combined_size" : 140}]}`)}
	case strings.Contains(sql, "pg_get_wal_block_info"):
		return fakeKindsRow{value: []byte(`[{"reltablespace" : "1663", "reldatabase" : "16384", "relfilenode" : "16500", "database" : "dispatch", "relation" : "issues",
			"relkind" : "r", "owning_table" : "issues", "resource_manager" : "Heap", "record_type" : "HOT_UPDATE", "records" : 2, "bytes" : 140, "block_refs" : 3, "fpi_bytes" : 0, "fpi_images" : 0}]`)}
	}
	return fakeKindsRow{err: fmt.Errorf("the fake answers no statement %q", sql)}
}

// write moves the counters a write of kind moves: an append and a change of status or rank update
// issues heap-only and issue_last_event and insert an event; a create inserts into issues,
// issue_last_event and events. Each write is ten WAL records.
func (db *fakeKindsDatabase) write(kind string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.records += 10
	db.events++
	if kind == "create" {
		db.issues[0]++
		db.last[0]++
		return
	}
	db.issues[1]++
	db.issues[2]++
	db.last[1]++
}

// TestHeapOnlyKindsWritesWhatKindsSummaryReads runs `loadgen heap-only-kinds`'s phase against a
// fake Dispatch and a fake database and job/issue-list-run.sh's own kinds_summary over its files,
// so c-heap-only's kinds.json keeps its meaning: the gate's readings and last span, the quiet
// window, each kind's writes, answers, row counts between its readings and its two readings after
// its driver stopped, each of those the row counts the phase settled on, its WAL raw and for each
// write, the request each kind sent as the person, with the status issue's two statuses and the
// rank's anchor after and before, a refused write in refused.txt, a write that got no answer and
// one whose answer was cut each as status 000 in writes.tsv and refused.txt with the phase going
// on, and with pg_walinspect each phase's records by resource manager and by relation.
func TestHeapOnlyKindsWritesWhatKindsSummaryReads(t *testing.T) {
	start := time.Unix(1_000, 0)
	fake := clocktest.New(start)
	fake.MoveAtEachArm(t)
	db := &fakeKindsDatabase{now: fake.Now, issues: [3]int64{10, 20, 5}, events: 100, last: [3]int64{10, 30, 0}}
	var mu sync.Mutex
	var sent []string
	written := map[string]int{}
	// cut ends the request's connection, after the start of an answer that announces more body than
	// it holds where answer is set, so the client reads a transport error.
	cut := func(w http.ResponseWriter, answer string) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("the fake Dispatch cannot take the connection: %v", err)
			return
		}
		_, _ = io.WriteString(conn, answer)
		_ = conn.Close()
	}
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Dispatch-User")+" "+string(body))
		kind := map[string]string{"/api/v1/issues/P01-1/comments": "append", "/api/v1/issues": "create", "/api/v1/issues/P01-4": "status", "/api/v1/issues/P01-2": "rank"}[r.URL.Path]
		written[kind]++
		switch {
		case kind == "create" && written[kind] == 2:
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, "a copy\nof P01-9")
			return
		case kind == "status" && written[kind] == 2:
			cut(w, "")
			return
		case kind == "rank" && written[kind] == 2:
			db.write(kind)
			cut(w, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{}")
			return
		}
		db.write(kind)
		w.WriteHeader(map[bool]int{true: http.StatusCreated, false: http.StatusOK}[r.Method == http.MethodPost])
		_, _ = io.WriteString(w, `{}`)
	}))
	defer dispatch.Close()

	dir := t.TempDir()
	k := &heapOnlyKindsPhase{
		api: newAPI(dispatch.URL, "", 1), db: db, clock: fake, out: io.Discard, dir: dir,
		person: "person-0", writes: 2, project: "P01", listed: []string{"P01-4"},
		gate:       walGate{Every: 10 * time.Second, Span: 30 * time.Second, Bound: 5, Limit: 600 * time.Second},
		quiet:      60 * time.Second,
		settle:     flushSettle{Flush: 12 * time.Second, Every: 5 * time.Second, Limit: 60 * time.Second},
		walinspect: true, autovacuumOff: []string{},
	}
	if err := k.run(context.Background()); err != nil {
		t.Fatal(err)
	}

	wantReadings := []string{"settle reading", "settle reading", "settle reading", "settle reading", "quiet before", "quiet after"}
	for _, kind := range heapOnlyWriteKinds {
		wantReadings = append(wantReadings, kind+" before", kind+" after", kind+" after")
	}
	if !reflect.DeepEqual(db.readings, wantReadings) {
		t.Errorf("the phase read %v, want %v", db.readings, wantReadings)
	}
	appendBody := func(i int) string {
		return fmt.Sprintf(`{"body":"kinds append %d of 2: The kinds phase writes this comment to read the write-ahead log of one event append and of its update of the issue row, alone, while Dispatch and Postgres carry no other load at all."}`, i)
	}
	wantSent := []string{
		"POST /api/v1/issues/P01-1/comments person-0 " + appendBody(1), "POST /api/v1/issues/P01-1/comments person-0 " + appendBody(2),
		`POST /api/v1/issues person-0 {"project":"P01","title":"Kinds create bomegdgbeadcnmhd"}`,
		`POST /api/v1/issues person-0 {"project":"P01","title":"Kinds create pdcbahbdjljddpef"}`,
		`PATCH /api/v1/issues/P01-4 person-0 {"status":"backlog"}`, `PATCH /api/v1/issues/P01-4 person-0 {"status":"todo"}`,
		`PATCH /api/v1/issues/P01-2 person-0 {"rank":{"after":"P01-3"}}`, `PATCH /api/v1/issues/P01-2 person-0 {"rank":{"before":"P01-3"}}`,
	}
	if !reflect.DeepEqual(sent, wantSent) {
		t.Errorf("the phase sent\n%s\nwant\n%s", strings.Join(sent, "\n"), strings.Join(wantSent, "\n"))
	}
	refused, err := os.ReadFile(filepath.Join(dir, "refused.txt"))
	lines := strings.Split(strings.TrimSuffix(string(refused), "\n"), "\n")
	if err != nil || len(lines) != 3 || lines[0] != "create write 2: 409 a copy of P01-9" ||
		!strings.HasPrefix(lines[1], "status write 2: 000 ") || !strings.HasSuffix(lines[1], "EOF") ||
		!strings.HasPrefix(lines[2], "rank write 2: 000 ") || !strings.HasSuffix(lines[2], "unexpected EOF") {
		t.Errorf("refused.txt holds %q (%v), want the second create's 409 and its answer on one line, then the second status change and rank change each as 000 with its transport error", refused, err)
	}

	work := t.TempDir()
	cmd := exec.Command("bash", writeIssueListHarness(t, work, scriptDefinitions(t, heapOnlyScript)+"\nkinds_summary \"$TEST_DIR\"\n"))
	cmd.Env = append(os.Environ(), "TEST_DIR="+dir)
	summary, err := cmd.Output()
	if err != nil {
		t.Fatalf("kinds_summary over the phase's files: %v", err)
	}
	var kinds map[string]any
	if err := json.Unmarshal(summary, &kinds); err != nil {
		t.Fatalf("kinds.json is no JSON: %v\n%s", err, summary)
	}
	at := func(path string) any {
		var v any = kinds
		for _, key := range strings.Split(path, ".") {
			switch node := v.(type) {
			case map[string]any:
				v = node[key]
			case []any:
				var i int
				_, _ = fmt.Sscan(key, &i)
				v = node[i]
			default:
				return nil
			}
		}
		return v
	}
	// The gate read 0 to 3 records 10 s apart; the quiet window one record (its after reading's) in
	// 60 s; each kind's range its two writes' 20 records and its two readings after; each reading
	// after 12 s and 17 s after its driver stopped.
	for path, want := range map[string]any{
		"person": "person-0", "writes": 2.0, "walinspect": true, "quiet_s": 60.0, "flush_s": 12.0,
		"gate.bound_per_s": 5.0, "gate.limit_s": 600.0, "gate.readings": 4.0, "gate.waited_s": 30.0,
		"gate.last_span.records": 3.0, "gate.last_span.span_s": 30.0,
		"quiet.records": 1.0, "quiet.span_s": 60.0,
		"append.request": "POST /api/v1/issues/P01-1/comments", "append.issue": "P01-1",
		"append.writes": 2.0, "append.answers.201": 2.0, "append.span_s": 17.0, "append.wal.records": 22.0, "append.per_write.records": 11.0,
		"append.issues_updates": 2.0, "append.issues_hot_updates": 2.0, "append.issues_inserts": 0.0, "append.events_inserts": 2.0,
		"append.issue_last_event_rows.updates": 2.0, "append.issues_updates_per_append": 1.0,
		"append.row_readings.0.after_stop_s": 12.0, "append.row_readings.1.after_stop_s": 17.0, "append.row_readings.1.events": 102.0,
		"create.project": "P01", "create.answers.201": 1.0, "create.answers.409": 1.0, "create.issues_inserts": 1.0,
		"status.issue": "P01-4", "status.statuses.0": "todo", "status.statuses.1": "backlog", "status.issues_updates": 1.0,
		"status.answers.200": 1.0, "status.answers.000": 1.0,
		"rank.issue": "P01-2", "rank.after_and_before": "P01-3", "rank.answers.200": 1.0, "rank.answers.000": 1.0,
		"append.by_relation.0.table": "issues", "append.by_relation.0.record_type": "Heap/HOT_UPDATE", "append.by_relation.0.records": 2.0,
		"append.by_relation.0.block_refs": 3.0, "append.by_relation.0.reltablespace": 1663.0,
		"append.wal_stats.0.resource_manager": "Heap", "quiet.by_record_type.0.record_type": "Heap/HOT_UPDATE",
	} {
		if got := at(path); !reflect.DeepEqual(got, want) {
			t.Errorf("kinds.json's %s is %v, want %v", path, got, want)
		}
	}

	after, err := os.ReadFile(filepath.Join(dir, "after.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range heapOnlyWriteKinds {
		var settled []heapOnlyRowCounts
		for _, line := range strings.Split(strings.TrimSpace(string(after)), "\n") {
			var r struct {
				heapOnlyReading
				Phase, When string
			}
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatalf("after.jsonl's line %s: %v", line, err)
			}
			if r.Phase == kind && r.When == "after" {
				settled = append(settled, r.rowCounts())
			}
		}
		readings, _ := at(kind + ".row_readings").([]any)
		if len(settled) < 2 || len(readings) != 2 {
			t.Errorf("the %s phase read %d readings after its driver stopped and kinds.json reports %d, want two at least and the last two", kind, len(settled), len(readings))
			continue
		}
		for i, counts := range settled[len(settled)-2:] {
			var want map[string]any
			if err := json.Unmarshal([]byte(counts.String()), &want); err != nil {
				t.Fatal(err)
			}
			got, _ := readings[i].(map[string]any)
			got = maps.Clone(got)
			delete(got, "at")
			delete(got, "after_stop_s")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("kinds.json's %s.row_readings.%d holds the row counts %v, want %s, the counts the phase settled on", kind, i, got, counts)
			}
		}
	}
}

// TestHeapOnlyReadingHoldsWhatKindsSummaryReads holds the kinds phase's reading
// (heapOnlyReadingStatement) against Dispatch's schema: it names its phase and its moment and
// holds every field that kinds_summary and the phase's row counts read.
func TestHeapOnlyReadingHoldsWhatKindsSummaryReads(t *testing.T) {
	ctx := context.Background()
	db := storetest.Open(t)
	var raw []byte
	if err := db.Pool.QueryRow(ctx, heapOnlyReadingStatement, "append", "after").Scan(&raw); err != nil {
		t.Fatalf("the heap-only reading on Dispatch's schema: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"phase", "when", "at", "epoch", "lsn", "records", "fpi", "bytes", "n_tup_ins", "n_tup_upd", "n_tup_hot_upd",
		"autovacuum_count", "autoanalyze_count", "total_autovacuum_time", "total_autoanalyze_time", "issue_last_event", "events_n_tup_ins"} {
		if _, ok := fields[field]; !ok {
			t.Errorf("the heap-only reading holds no %s, which kinds_summary reads: %s", field, raw)
		}
	}
	if fields["phase"] != "append" || fields["when"] != "after" {
		t.Errorf("the reading names the phase %v at %v, want append after", fields["phase"], fields["when"])
	}
}
