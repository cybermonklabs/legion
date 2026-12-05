package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// incompressible is n bytes a compressor cannot shrink, so a body of it gzips to about n bytes.
func incompressible(n int) []byte {
	source := rand.New(rand.NewPCG(2916, 18))
	body := make([]byte, n)
	for index := range body {
		body[index] = byte(source.UintN(256))
	}
	return body
}

// withinEveryBudget is a read of the evals' first paint that holds every budget judgePaint judges:
// it answered 200, ran a statement of its own, which was planned, in 11 ms of planning and
// execution, and its server time and body are within their budgets.
func withinEveryBudget() measuredCase {
	return measuredCase{
		paintCase: paintCase{name: "list-84d-compare", budgetMs: budget84Ms, serverBudgetMs: budgetServerMs},
		status:    200, body: []byte(`{"items":[]}`), serverMs: 100,
		own:   []statement{{queryID: 1, query: "select figures from eval_range_figures", calls: 1, planMs: 1, execMs: 10}},
		plans: map[int64]string{1: "Index Scan using eval_range_figures_pkey on eval_range_figures"},
	}
}

// TestEachBudgetOfTheFirstPaintFailsItsRead: judgePaint holds each read of the first paint to its
// answer, its own statements, its database time (planning and execution, which a statement prepared
// at the first paint spends both of), its compressed body and its server time, and the paint to a
// plan examined. Each row breaks one of them and nothing else, and is judged one FAIL line, which
// names what it broke; a read within every budget is judged none. The Delivery group's reads over
// their 150 ms together are a RECORD line at this slice, and no FAIL line
// (TestTheDeliveryGroupIsARecordAtThisSlice).
func TestEachBudgetOfTheFirstPaintFailsItsRead(t *testing.T) {
	t.Parallel()
	judged := &report{prefix: "RESULT"}
	judgePaint(judged, options{mode: "head"}, []measuredCase{withinEveryBudget()})
	if len(judged.fails) != 0 {
		t.Fatalf("a read within every budget was judged %q; want no failure", judged.fails)
	}
	for _, row := range []struct {
		name   string
		breaks func(*measuredCase)
		names  string
	}{
		{"an answer other than 200", func(read *measuredCase) { read.status = 500 }, "answered 500"},
		{"no statement of its own", func(read *measuredCase) { read.own = nil }, "no statement of its own"},
		{"database time over the budget, by its planning", func(read *measuredCase) { read.own[0].execMs, read.own[0].planMs = 140, 10.01 },
			"db_ms=150.01 is over its budget of 150 ms"},
		{"a body over 300 KB compressed", func(read *measuredCase) { read.body = incompressible(400 * 1000) }, "gzip_bytes="},
		{"server time over the budget", func(read *measuredCase) { read.serverMs = 401 }, "server_ms=401 is over its budget of 400 ms"},
		{"no server time logged", func(read *measuredCase) { read.serverMs = -1 }, "server_ms=-1"},
		{"no plan examined", func(read *measuredCase) { read.plans = nil }, "no plan examined"},
	} {
		read := withinEveryBudget()
		row.breaks(&read)
		judged := &report{prefix: "RESULT"}
		judgePaint(judged, options{mode: "head"}, []measuredCase{read})
		if len(judged.fails) != 1 || !strings.Contains(judged.fails[0], row.names) {
			t.Errorf("a read with %s was judged %q; want one failure naming %q", row.name, judged.fails, row.names)
		}
	}

	group := func(name string, ms float64) measuredCase {
		read := withinEveryBudget()
		read.name, read.budgetMs, read.group, read.groupBudgetMs, read.delivery = name, 0, "timeline-84d-compare", budget84Ms, true
		read.own[0].planMs, read.own[0].execMs = 0, ms
		return read
	}
	judged = &report{prefix: "RESULT"}
	judgePaint(judged, options{mode: "head"}, []measuredCase{group("timeline-84d", 90), group("measures-compare-84d", 60.5)})
	if len(judged.fails) != 0 || len(judged.records) != 1 || !strings.Contains(judged.records[0], "paint-group group=timeline-84d-compare db_ms=150.50") {
		t.Errorf("the Delivery group's reads at 150.50 ms together, against its 150 ms, were judged %q and recorded %q; want no failure and one record naming the group",
			judged.fails, judged.records)
	}
	informational := withinEveryBudget()
	informational.status, informational.own[0].execMs, informational.serverMs = 500, 900, 900
	judged = &report{prefix: "INFO"}
	judgePaint(judged, options{mode: "head", info: true}, []measuredCase{informational})
	if len(judged.fails) != 0 {
		t.Errorf("the information round, which judges no budget, was judged %q; want no failure", judged.fails)
	}
}

// TestATenTimesRunRecordsTheBudgetsNoCheckGatesThere: the root's R14 and k8 state the first
// paint's database-time budgets at the stated run rate, and at ten times that rate the database
// time is judged by the head's reads set beside the base's. So at ten times a read over its
// database budget and a read over its budget in one of the runs each print a RECORD line, which
// names the budget, and fail nothing, where at the stated rate each fails; the Delivery group over
// its budget prints a RECORD line at either rate at this slice. A base within this head's budget
// (k8's control) is recorded at either rate and fails neither. A stale cut's read over its
// database budget after its first paint prints a RECORD line at ten times too, its database time
// counted inside its 0.4 s of server time (INFRA-6238 Verification v15 k3). What ten times changes
// nothing of still fails there: the first paint's limit, which R14 holds at ten times too (a server
// time over 0.4 s, a body over 300 KB compressed), a stale cut's read over that 0.4 s, a read that
// answered 500, and a read whose server time the server did not log.
func TestATenTimesRunRecordsTheBudgetsNoCheckGatesThere(t *testing.T) {
	t.Parallel()
	over := withinEveryBudget()
	over.own[0].planMs, over.own[0].execMs, over.serverMs, over.body = 0, 200, 900, incompressible(400*1000)
	group := func(name string, ms float64) measuredCase {
		read := withinEveryBudget()
		read.name, read.budgetMs, read.serverBudgetMs, read.group, read.groupBudgetMs, read.delivery = name, 0, 0, "timeline-84d-compare", budget84Ms, true
		read.own[0].planMs, read.own[0].execMs = 0, ms
		return read
	}
	paint := []measuredCase{over, group("timeline-84d", 120), group("measures-compare-84d", 60)}
	// runs judges eight runs of a 28-day read, at 72 ms against its 60 ms in run 5.
	runs := func(t *testing.T, judged *report) {
		path := filepath.Join(t.TempDir(), "paint-runs.jsonl")
		for run := 1; run <= 8; run++ {
			ms := 40.0
			if run == 5 {
				ms = 72
			}
			read := measuredCase{paintCase: paintCase{name: "list-28d", budgetMs: budget28Ms}, own: []statement{{queryID: 1, query: "select 1", calls: 1, execMs: ms}}}
			if err := recordRun(path, runOf(run, []measuredCase{read})); err != nil {
				t.Fatalf("record run %d: %v", run, err)
			}
		}
		recorded, err := readRuns(path)
		if err != nil {
			t.Fatalf("read the runs: %v", err)
		}
		judgeRuns(judged, recorded, 8)
	}
	// base is the base's first paint at 120 ms of database time at 84 days with a compare range,
	// within this head's 150 ms, with history on its page and a run-jobs read of the failed jobs.
	base := func() []measuredCase {
		var reads []measuredCase
		for _, one := range baseCases("", time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)) {
			reads = append(reads, measuredCase{paintCase: one, status: 200,
				body:       []byte(`{"prs":[{"issue":"INFRA-1"}],"measures":{"measures":{"change_failure_rate":{"per_pr":{"total":3}}}}}`),
				own:        []statement{{queryID: 1, query: "select run_id from delivery_run_jobs", calls: 1, execMs: 60}},
				plans:      map[int64]string{1: "Index Scan using delivery_run_jobs_failed on delivery_run_jobs"},
				statements: map[int64]string{1: "select run_id from delivery_run_jobs where conclusion = 'failure'"}})
		}
		return reads
	}
	judge := func(tenTimes bool) *report {
		judged := &report{prefix: "RESULT", tenTimes: tenTimes}
		judgePaint(judged, options{mode: "head"}, paint)
		runs(t, judged)
		baseControls(judged, base(), map[string]bool{"delivery_run_jobs_failed": true})
		return judged
	}
	stated := []string{"db_ms=200.00 is over its budget of 150 ms", "k8 case=list-28d is over its budget of 60 ms in 1 of 8 runs: run 5 (72.00 ms)"}
	delivery := []string{"group=timeline-84d-compare db_ms=180.00 is over its budget of 150 ms"}
	failed := []string{"gzip_bytes=400055 is over its budget of 300000", "server_ms=900 is over its budget of 400 ms"}
	// names reports whether each of wants is named by one of lines, in any order.
	names := func(lines, wants []string) bool {
		for _, want := range wants {
			if !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, want) }) {
				return false
			}
		}
		return true
	}
	if judged := judge(false); len(judged.fails) != len(stated)+len(failed) || !names(judged.fails, append(slices.Clone(stated), failed...)) ||
		len(judged.records) != len(delivery) || !names(judged.records, delivery) {
		t.Errorf("at the stated rate the reads over their budgets were judged %q and recorded %q; want a failure naming each of %q and the records %q",
			judged.fails, judged.records, append(slices.Clone(stated), failed...), delivery)
	}
	recorded := append(slices.Clone(stated), delivery...)
	if tenTimes := judge(true); len(tenTimes.fails) != len(failed) || !names(tenTimes.fails, failed) || len(tenTimes.records) != len(recorded) || !names(tenTimes.records, recorded) {
		t.Errorf("at ten times the stated rate the reads over their budgets were judged %q and recorded %q; want the failures %q and the records %q",
			tenTimes.fails, tenTimes.records, failed, recorded)
	}

	broken := withinEveryBudget()
	broken.status, broken.serverMs = 500, -1
	judged := &report{prefix: "RESULT", tenTimes: true}
	judgePaint(judged, options{mode: "head"}, []measuredCase{broken})
	if len(judged.fails) != 2 || !strings.Contains(judged.fails[0], "answered 500") || !strings.Contains(judged.fails[1], "server_ms=-1") || len(judged.records) != 0 {
		t.Errorf("at ten times a read that answered 500 with no server time logged was judged %q and recorded %q; want the two failures", judged.fails, judged.records)
	}
	judged = &report{prefix: "RESULT", tenTimes: true}
	judgeStaleReads(judged, false, []staleRead{{name: "list-84d-compare-repo-stale-ready", line: "k16 fallback case=list-84d-compare-repo-stale-ready",
		dbMs: 150.01, budgetMs: budget84Ms, serverMs: 300, serverBudgetMs: budgetServerMs, statements: 12, painted: true, equal: true}})
	if len(judged.fails) != 0 || len(judged.records) != 1 || !strings.Contains(judged.records[0], "150.01 ms of database time") {
		t.Errorf("at ten times a stale cut's read of 150.01 ms and 300 ms of server time after its first paint was judged %q and recorded %q; want one record and no failure",
			judged.fails, judged.records)
	}
	judged = &report{prefix: "RESULT", tenTimes: true}
	judgeStaleReads(judged, false, []staleRead{{name: "list-84d-compare-repo-stale-ready", line: "k16 fallback case=list-84d-compare-repo-stale-ready",
		dbMs: 40, budgetMs: budget84Ms, serverMs: 401, serverBudgetMs: budgetServerMs, statements: 12, painted: true, equal: true}})
	if len(judged.fails) != 1 || !strings.Contains(judged.fails[0], "401 ms of server time") || len(judged.records) != 0 {
		t.Errorf("at ten times a stale cut's read of 401 ms of server time after its first paint was judged %q and recorded %q; want one failure", judged.fails, judged.records)
	}
}

// TestTheTimelineBodyIsNoBoundOfTheFirstPaint: spec R8 bounds each body of the first paint at
// 300 KB compressed, and the root's R3 keeps the row-level merge timeline out of the first paint
// (it pages, dispatch://INFRA-2918 R13). So the bench judges a read of the eval first paint whose
// body is over 300 KB a failure, and does not judge the Delivery timeline's body by that bound: a
// head whose every bound of R8 holds prints no FAIL line, and its verdict can pass. With the
// timeline judged by the first paint's body budget, every run of the head fails, and a run that
// always fails tells a regression from nothing.
func TestTheTimelineBodyIsNoBoundOfTheFirstPaint(t *testing.T) {
	t.Parallel()
	body := incompressible(400 * 1000)
	if size := gzipSize(body); size <= budgetGzip {
		t.Fatalf("the test body gzips to %d bytes, within the %d budget, so it tests nothing", size, budgetGzip)
	}
	own := []statement{{queryID: 1, query: "select 1", calls: 1, execMs: 10}}
	plans := map[int64]string{1: "Index Scan using eval_days_window on eval_days"}
	timeline := []measuredCase{
		{paintCase: paintCase{name: "timeline-84d", group: "timeline-84d-compare", groupBudgetMs: budget84Ms, delivery: true},
			status: 200, body: body, own: own, plans: plans, serverMs: 100},
		{paintCase: paintCase{name: "measures-compare-84d", group: "timeline-84d-compare", groupBudgetMs: budget84Ms, delivery: true},
			status: 200, body: []byte("{}"), own: own, plans: plans, serverMs: 100},
		{paintCase: paintCase{name: "timeline-28d", budgetMs: budget28Ms, delivery: true},
			status: 200, body: body, own: own, plans: plans, serverMs: 40},
	}
	judged := &report{prefix: "RESULT"}
	judgePaint(judged, options{mode: "head"}, timeline)
	if len(judged.fails) != 0 {
		t.Errorf("the Delivery timeline's reads, every database bound held, were judged %q for a body over %d bytes; want none",
			judged.fails, budgetGzip)
	}

	evals := []measuredCase{
		{paintCase: paintCase{name: "list-84d-compare", budgetMs: budget84Ms}, status: 200, body: body, own: own, plans: plans, serverMs: 100},
	}
	control := &report{prefix: "RESULT"}
	judgePaint(control, options{mode: "head"}, evals)
	if len(control.fails) != 1 || !strings.Contains(control.fails[0], "gzip_bytes=") {
		t.Errorf("an eval read of the first paint whose body is over %d bytes, every other budget held, was judged %q; want one failure of its body, which R8 bounds",
			budgetGzip, control.fails)
	}
}

// TestTheDeliveryGroupIsARecordAtThisSlice: at this slice the Delivery group times main's
// /api/v1/delivery/timeline and /api/v1/delivery/measures reads that Slice 9 (#3976) replaces, which
// no bound of the evals' first paint bounds (INFRA-6238 Verification v13 k3). So in each mode a head
// runs (head, and failure-day over the history with a failure day added) and at either rate, a
// 28-day timeline at 73.11 ms against its 60 ms and an 84-day timeline with its compare range's
// measures at 161.82 ms together against their 150 ms, the trial run's times, print RECORD lines
// naming the bound and no FAIL line, in one paint and in one of eight runs. The evals list's first
// paint keeps its bound: a 28-day list read at 73.11 ms in the same paint fails at the stated rate.
func TestTheDeliveryGroupIsARecordAtThisSlice(t *testing.T) {
	t.Parallel()
	today := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	// read is one read, answered 200 in 40 ms of server time, with one planned statement of its own
	// of ms.
	read := func(one paintCase, ms float64) measuredCase {
		return measuredCase{paintCase: one, status: 200, body: []byte(`{}`), serverMs: 40,
			own:   []statement{{queryID: 1, query: "select run_id from delivery_run_jobs", calls: 1, execMs: ms}},
			plans: map[int64]string{1: "Index Scan using delivery_run_jobs_failed on delivery_run_jobs"}}
	}
	// slow is the Delivery group's reads (timelineCases) of the history prefix names, each over its
	// bound: the 84-day timeline at 100 ms with its compare range's measures at 61.82 ms, and the
	// 28-day timeline at 73.11 ms.
	slow := func(prefix string) []measuredCase {
		times := map[string]float64{prefix + "timeline-84d": 100, prefix + "measures-compare-84d": 61.82, prefix + "timeline-28d": 73.11}
		var measured []measuredCase
		for _, one := range timelineCases(prefix, today) {
			measured = append(measured, read(one, times[one.name]))
		}
		return measured
	}
	for _, row := range []struct{ mode, prefix string }{{"head", ""}, {"failure-day", "failure-day-"}} {
		for _, tenTimes := range []bool{false, true} {
			judged := &report{prefix: "RESULT", tenTimes: tenTimes}
			judgePaint(judged, options{mode: row.mode}, slow(row.prefix))
			// Eight runs, each read at 30 ms but in run 5, where each is as slow.
			path := filepath.Join(t.TempDir(), "paint-runs.jsonl")
			for run := 1; run <= 8; run++ {
				measured := slow(row.prefix)
				for index := range measured {
					if run != 5 {
						measured[index].own[0].execMs = 30
					}
				}
				if err := recordRun(path, runOf(run, measured)); err != nil {
					t.Fatalf("record run %d: %v", run, err)
				}
			}
			runs, err := readRuns(path)
			if err != nil {
				t.Fatalf("read the runs: %v", err)
			}
			judgeRuns(judged, runs, 8)
			if len(judged.fails) != 0 {
				t.Errorf("in mode %s (ten times %t) the Delivery group over its 60 ms and 150 ms was judged %q; want no failure", row.mode, tenTimes, judged.fails)
			}
			for _, want := range []string{
				"paint case=" + row.prefix + "timeline-28d db_ms=73.11 is over its budget of 60 ms",
				"paint-group group=" + row.prefix + "timeline-84d-compare db_ms=161.82 is over its budget of 150 ms",
				"k8 case=" + row.prefix + "timeline-28d is over its budget of 60 ms in 1 of 8 runs: run 5 (73.11 ms)",
				"k8 group=" + row.prefix + "timeline-84d-compare is over its budget of 150 ms in 1 of 8 runs: run 5 (161.82 ms)",
			} {
				if !slices.ContainsFunc(judged.records, func(line string) bool { return strings.Contains(line, want) }) {
					t.Errorf("in mode %s (ten times %t) the Delivery group was recorded %q; want a record naming %q", row.mode, tenTimes, judged.records, want)
				}
			}
		}
	}
	list := read(paintCase{name: "list-28d", budgetMs: budget28Ms, serverBudgetMs: budgetServerMs, storedFigures: true}, 73.11)
	judged := &report{prefix: "RESULT"}
	judgePaint(judged, options{mode: "head"}, append([]measuredCase{list}, slow("")...))
	if len(judged.fails) != 1 || !strings.Contains(judged.fails[0], "paint case=list-28d db_ms=73.11 is over its budget of 60 ms") {
		t.Errorf("a 28-day list read of the evals' first paint at 73.11 ms beside the Delivery group was judged %q; want one failure naming it and its 60 ms", judged.fails)
	}
}

// compressedAt is how many bytes body takes compressed at level.
func compressedAt(t *testing.T, body []byte, level int) int {
	t.Helper()
	var packed bytes.Buffer
	writer, err := gzip.NewWriterLevel(&packed, level)
	if err != nil {
		t.Fatalf("a gzip writer at level %d: %v", level, err)
	}
	if _, err := writer.Write(body); err != nil {
		t.Fatalf("compress: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("compress: %v", err)
	}
	return packed.Len()
}

// TestABodyIsJudgedByTheBytesTheServerSends: the server compresses its answers at gzip.BestSpeed
// (api/response_compression.go, gzipWriters), which sends about a ninth more bytes than the default
// level 6. An eval list whose body the server sends in more than 300 KB fails R8's body budget,
// although level 6 would pack it under the budget: the bench judges the bytes on the wire.
func TestABodyIsJudgedByTheBytesTheServerSends(t *testing.T) {
	t.Parallel()
	source := rand.New(rand.NewPCG(2916, 50))
	var items []string
	list := func(n int) []byte {
		for len(items) < n {
			index := len(items)
			items = append(items, fmt.Sprintf(`{"id":"INFRA/eval-%d","series":[{"series":"minutes","window":{"n":%d,"median":%.4f,"p90":%.4f},"compare":{"n":%d,"median":%.4f}}]}`,
				index, source.IntN(500), source.Float64()*100, source.Float64()*400, source.IntN(500), source.Float64()*100))
		}
		return []byte(`{"items":[` + strings.Join(items[:n], ",") + `]}`)
	}
	// The fewest items whose list the server sends in more than the budget.
	low, high := 1, 1024
	for compressedAt(t, list(high), gzip.BestSpeed) <= budgetGzip {
		low, high = high, high*2
	}
	for low < high {
		middle := (low + high) / 2
		if compressedAt(t, list(middle), gzip.BestSpeed) > budgetGzip {
			high = middle
		} else {
			low = middle + 1
		}
	}
	body := list(high)
	if packed := compressedAt(t, body, gzip.DefaultCompression); packed > budgetGzip {
		t.Fatalf("the test body packs into %d bytes at level 6, over the %d budget, so it tells the two levels apart in nothing", packed, budgetGzip)
	}
	read := withinEveryBudget()
	read.body = body
	judged := &report{prefix: "RESULT"}
	judgePaint(judged, options{mode: "head"}, []measuredCase{read})
	if len(judged.fails) != 1 || !strings.Contains(judged.fails[0], fmt.Sprintf("gzip_bytes=%d", compressedAt(t, body, gzip.BestSpeed))) {
		t.Errorf("an eval list the server sends in %d bytes (%d at level 6) was judged %q; want one failure of its body at the bytes the server sends",
			compressedAt(t, body, gzip.BestSpeed), compressedAt(t, body, gzip.DefaultCompression), judged.fails)
	}
}

// TestEachListReadOfTheFirstPaintComesFirstAfterARestart: R8 holds each read of the first paint to
// its budget on the first read after a restart, the 28-day reads as well as the 84-day ones, so over
// k8's eight runs each of the four list reads leads two of them, every run makes the same reads, and
// every read of the evals' first paint, with a repository or with none, is held to the first
// paint's server time (R16's 0.4 s).
func TestEachListReadOfTheFirstPaintComesFirstAfterARestart(t *testing.T) {
	t.Parallel()
	today := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	firsts := map[string]int{}
	var first []string
	for run := 1; run <= 8; run++ {
		cases := headCases("INFRA", today, run)
		firsts[cases[0].name]++
		var names []string
		for _, one := range cases {
			names = append(names, one.name)
			if !one.delivery && one.serverBudgetMs != budgetServerMs {
				t.Errorf("run %d: %s is held to a server budget of %.0f ms; want the first paint's %d", run, one.name, one.serverBudgetMs, budgetServerMs)
			}
		}
		names = slices.Sorted(slices.Values(names))
		if first == nil {
			first = names
		} else if !slices.Equal(names, first) {
			t.Errorf("run %d makes the reads %q; run 1 made %q", run, names, first)
		}
	}
	for _, name := range []string{"list-84d-compare", "list-84d-compare-repo", "list-28d", "list-28d-repo"} {
		if firsts[name] != 2 {
			t.Errorf("%s is the first read after the restart in %d of eight runs; want 2 (firsts %v)", name, firsts[name], firsts)
		}
	}
}

// TestNoReadOfTheEvalsFirstPaintReadsThePopulation: k8 holds that no read of the page reads a
// project's population, which each plan shows. A read of the evals' first paint may read the
// stored figures, events by their id alone, and issues through issues_open_p0, the open P0 issues
// alone; a scan of any other table of the population fails, by index as well as in whole, and so
// does any other scan of issues. The Delivery timeline's reads are not this rule's.
func TestNoReadOfTheEvalsFirstPaintReadsThePopulation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		plan  string
		fails bool
	}{
		{"Index Scan using eval_range_figures_pkey on eval_range_figures", false},
		{"Index Scan using issues_open_p0 on issues", false},
		{"Index Only Scan using events_pkey on events", false},
		{"Index Scan using delivery_pull_requests_merged on delivery_pull_requests", true},
		{"Bitmap Heap Scan on delivery_runs\n  ->  Bitmap Index Scan on delivery_runs_repo", true},
		{"Index Scan using eval_readings_row on eval_readings", true},
		{"Index Scan using issues_pkey on issues", true},
		{"Seq Scan on issues", true},
		{"Seq Scan on issue_facts", true},
		{"Index Scan using legion_observations_pkey on legion_observations", true},
	} {
		read := measuredCase{paintCase: paintCase{name: "list-84d-compare"},
			plans: map[int64]string{1: row.plan}, statements: map[int64]string{1: "select key from t"}}
		judged := &report{prefix: "RESULT"}
		checkFirstPaintReads(judged, []measuredCase{read})
		if failed := len(judged.fails) > 0; failed != row.fails {
			t.Errorf("a read of the evals' first paint with the plan %q was judged %q; want failed=%t", row.plan, judged.fails, row.fails)
		}
		timeline := measuredCase{paintCase: paintCase{name: "timeline-84d", delivery: true},
			plans: map[int64]string{1: row.plan}, statements: map[int64]string{1: "select key from t"}}
		evals := measuredCase{paintCase: paintCase{name: "list-28d"},
			plans: map[int64]string{2: "Index Scan using eval_day_figures_pkey on eval_day_figures"}, statements: map[int64]string{2: "select figures from eval_day_figures"}}
		judged = &report{prefix: "RESULT"}
		checkFirstPaintReads(judged, []measuredCase{timeline, evals})
		if len(judged.fails) != 0 {
			t.Errorf("a Delivery read with the plan %q was judged %q by the evals' population rule; want none", row.plan, judged.fails)
		}
	}
}

// TestTheBaseControlRecordsTheBasesDatabaseTimeAndFailsNothingOnIt: k8's time control is a
// test-only build of this head (dispatch://INFRA-2916/comment/dc765824-4689-44bc-bb4d-4abb393b003a),
// and the base's database time depends on the node, so the base's first paint of 84 days with a
// compare range (the reads of baseCases' group, not its 28-day read beside it) is recorded on a
// RESULT line and fails nothing, whatever it costs: a base at 120 ms, within this head's 150 ms,
// and a base at 564 ms are each recorded at their own time, at the stated rate and at ten times
// it, with no FAIL and no RECORD line.
func TestTheBaseControlRecordsTheBasesDatabaseTimeAndFailsNothingOnIt(t *testing.T) {
	failed := map[string]bool{"delivery_run_jobs_failed": true}
	timeline := `{"prs":[{"issue":"INFRA-1"}],"measures":{"measures":{"change_failure_rate":{"per_pr":{"total":3}}}}}`
	measures := `{"measures":{"change_failure_rate":{"per_pr":{"total":2}}}}`
	today := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	base := func(ms, ms28 float64) []measuredCase {
		var reads []measuredCase
		for _, one := range baseCases("", today) {
			cost, body := ms/2, timeline
			if one.group == "" {
				cost = ms28
			}
			if one.kind == "measures" {
				body = measures
			}
			reads = append(reads, measuredCase{paintCase: one, status: 200, body: []byte(body),
				own:        []statement{{queryID: 1, query: "select run_id from delivery_run_jobs", calls: 1, execMs: cost}},
				plans:      map[int64]string{1: "Index Scan using delivery_run_jobs_failed on delivery_run_jobs"},
				statements: map[int64]string{1: "select run_id from delivery_run_jobs where conclusion = 'failure'"}})
		}
		return reads
	}
	for _, ms := range []float64{120, 564} {
		for _, tenTimes := range []bool{false, true} {
			judged := &report{prefix: "RESULT", tenTimes: tenTimes}
			lines := printed(t, func() { baseControls(judged, base(ms, 500), failed) })
			if want := fmt.Sprintf("RESULT k8-control base_first_paint_db_ms=%.2f ", ms); !strings.Contains(lines, want) {
				t.Errorf("a base whose first paint costs %.0f ms (ten times %t) printed %q; want the RESULT line %q", ms, tenTimes, lines, want)
			}
			if len(judged.fails) != 0 || len(judged.records) != 0 {
				t.Errorf("a base whose first paint costs %.0f ms beside a 28-day read of 500 ms (ten times %t) was judged %q and recorded %q; want neither",
					ms, tenTimes, judged.fails, judged.records)
			}
		}
	}
}

// TestTheBasesFirstPaintBodyIsHeldToTheSizeBudget: k8's size control. In mode base the base's
// three reads (baseCases with no prefix) are the base's first paint, so each body is held to the
// first paint's 300 KB compressed: a base read whose body the server sends in 472,005 bytes fails
// naming its size and the bound, with no edit to the judge. In mode base-failure-day, and at the
// head's own timeline reads (timelineCases), a Delivery read's body is judged by no budget
// (TestTheTimelineBodyIsNoBoundOfTheFirstPaint).
func TestTheBasesFirstPaintBodyIsHeldToTheSizeBudget(t *testing.T) {
	t.Parallel()
	body := incompressible(471945)
	if size := gzipSize(body); size != 472005 {
		t.Fatalf("the test body gzips to %d bytes; want the base's 472005", size)
	}
	today := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	// reads is cases, each within every bound but its body: the one named big sends body.
	reads := func(cases []paintCase, big string) []measuredCase {
		var measured []measuredCase
		for _, one := range cases {
			read := measuredCase{paintCase: one, status: 200, body: []byte(`{}`), serverMs: 100,
				own:   []statement{{queryID: 1, query: "select run_id from delivery_run_jobs", calls: 1, execMs: 10}},
				plans: map[int64]string{1: "Index Scan using delivery_run_jobs_failed on delivery_run_jobs"}}
			if one.name == big {
				read.body = body
			}
			measured = append(measured, read)
		}
		return measured
	}
	for _, one := range baseCases("", today) {
		judged := &report{prefix: "RESULT"}
		judgePaint(judged, options{mode: "base"}, reads(baseCases("", today), one.name))
		if len(judged.fails) != 1 || !strings.Contains(judged.fails[0], "case="+one.name+" gzip_bytes=472005") || !strings.Contains(judged.fails[0], "300000") {
			t.Errorf("in mode base, the base read %s with a body of 472005 bytes compressed was judged %q; want one failure naming its size and 300000", one.name, judged.fails)
		}
	}
	for _, row := range []struct {
		mode  string
		cases []paintCase
	}{
		{"base-failure-day", baseCases("failure-day-", today)},
		{"head", timelineCases("", today)},
		{"failure-day", timelineCases("failure-day-", today)},
	} {
		for _, one := range row.cases {
			judged := &report{prefix: "RESULT"}
			judgePaint(judged, options{mode: row.mode}, reads(row.cases, one.name))
			if len(judged.fails) != 0 {
				t.Errorf("in mode %s, the Delivery read %s with a body of 472005 bytes compressed was judged %q; want none", row.mode, one.name, judged.fails)
			}
		}
	}
}

// TestTheBasesReadsAreTheHeadsTimelineReads: the base's Delivery page is read at 84 days with a
// compare range, as one group, and at 28 days, the reads the head's timeline reads are set beside,
// each under a budget of none, and the history a failure day is added to is read as the history
// without it, its reads named with the prefix the head's failure-day reads carry.
func TestTheBasesReadsAreTheHeadsTimelineReads(t *testing.T) {
	t.Parallel()
	today := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	for _, prefix := range []string{"", "failure-day-"} {
		head := timelineCases(prefix, today)
		var names, groups []string
		for _, one := range baseCases(prefix, today) {
			names = append(names, one.name)
			groups = append(groups, one.group)
			if one.budgetMs != 0 || one.groupBudgetMs != 0 || one.serverBudgetMs != 0 || !one.delivery || one.view == nil {
				t.Errorf("the base's read %s (prefix %q) carries a budget, is no Delivery read or is no live view: %+v", one.name, prefix, one)
			}
		}
		wantNames := []string{prefix + "base-timeline-84d", prefix + "base-measures-compare-84d", prefix + "base-timeline-28d"}
		wantGroups := []string{head[0].group, head[1].group, ""}
		if !slices.Equal(names, wantNames) || !slices.Equal(groups, wantGroups) {
			t.Errorf("the base's reads (prefix %q) are %q in groups %q; want %q in groups %q, the head's timeline reads' own", prefix, names, groups, wantNames, wantGroups)
		}
	}
}

// TestAStatementTheCatalogueHoldsCountsForTheReadThatRanIt: for a read in no transaction of its
// own (a Delivery read, which reads side by side on several connections), a statement the
// background catalogue holds, which a background loop also runs, is the read's own as far as the
// read ran it, on its own backend, and the background's where a loop ran it on another; a statement
// on the read's backend alone is the read's whole; a write is background whatever runs it. So a
// read's own statement is not lost from its time because a loop runs the same text.
func TestAStatementTheCatalogueHoldsCountsForTheReadThatRanIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ms := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	all := []statement{
		{queryID: 1, query: "select figures from eval_range_figures", calls: 1, execMs: 10},
		{queryID: 2, query: "select through from eval_figures_built", calls: 2, execMs: 4},
		{queryID: 3, query: "select project_key from eval_figure_cuts_stale", calls: 1, execMs: 6},
		{queryID: 4, query: "select position from eval_days_cursor", calls: 1, execMs: 3},
		{queryID: 5, query: "insert into issue_facts (key) values ($1)", calls: 1, execMs: 5},
	}
	catalog := map[int64]bool{2: true, 3: true, 4: true}
	executions := []logged{
		{at: ms(10), pid: 7, queryID: 1},
		{at: ms(20), pid: 7, queryID: 2},
		{at: ms(40), pid: 9, queryID: 2},
		{at: ms(50), pid: 7, queryID: 3},
		{at: ms(60), pid: 9, queryID: 4},
		{at: ms(70), pid: 7, queryID: 5},
	}
	own, background, catalogued := ownAndBackground(all, catalog, executions, false, at, ms(100), ms(600))
	if got := dbMs(own); got != 18 {
		t.Errorf("the read's own time is %.2f ms (%+v); want 18: its own statement, half the calls of the statement a loop shares, and the catalogued statement it alone ran", got, own)
	}
	if got := dbMs(background); got != 10 {
		t.Errorf("the background's time is %.2f ms (%+v); want 10: the loop's half of the shared statement, the loop's own statement and the write", got, background)
	}
	if catalogued != 2 {
		t.Errorf("%d catalogued statements were counted as the read's own; want 2", catalogued)
	}
}

// TestAReadOfTheEvalListCountsTheStatementsOfItsTransaction: the server answers a read of the
// eval list in one read-only transaction on one connection (api's readEvalList), so its own
// statements are that transaction's, as far as the statement log shows them in it. A statement the
// catalogue does not hold, which only another backend ran within the read's span (the live hub's
// open-P0 read at its start, which once failed k8's plan check on the evals view), is background;
// so is one the read's own backend ran after the read's transaction ended (the event horizon's
// check, on the connection the pool handed on), and a read-only transaction a refold opened before
// the read began. One the transaction ran is the read's, the slow one among them (k8's
// pg_sleep(0.2) control, which must still fail the read); a statement the catalogue holds is split
// between the read's transaction and the loop that also ran it; a write is background.
func TestAReadOfTheEvalListCountsTheStatementsOfItsTransaction(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC)
	ms := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	all := []statement{
		{queryID: 1, query: "select days, end_day, eval_id, fold_key, figures from eval_range_figures where project_key = any($1::text[])", calls: 1, execMs: 10},
		{queryID: 2, query: "select through from eval_figures_built", calls: 2, execMs: 4},
		{queryID: 3, query: "select eval_id, day, fold_key, figures from eval_day_figures where (select 1 from pg_sleep(0.2)) = 1", calls: 1, execMs: 200},
		{queryID: 4, query: "with recursive p0 as (select c.key from issues c where priority = 0) select key from p0 where status <> 'done'", calls: 1, execMs: 18},
		{queryID: 5, query: "select exists (select 1 from public.events where id = $1 and created_at = $2)", calls: 1, execMs: 1},
		{queryID: 6, query: "insert into eval_range_figures (project_key) values ($1)", calls: 1, execMs: 5},
		{queryID: 7, query: "select eval_id, day, n from eval_days where project_key = $1", calls: 1, execMs: 100},
	}
	catalog := map[int64]bool{2: true}
	executions := []logged{
		{at: ms(-50), pid: 12, vxid: "12/3", queryID: 102, text: "begin isolation level repeatable read read only"},
		{at: ms(5), pid: 7, vxid: "7/11", queryID: 100, text: "begin isolation level repeatable read read only"},
		{at: ms(10), pid: 7, vxid: "7/11", queryID: 1, text: all[0].query},
		{at: ms(20), pid: 7, vxid: "7/11", queryID: 2, text: all[1].query},
		{at: ms(30), pid: 9, vxid: "9/40", queryID: 2, text: all[1].query},
		{at: ms(35), pid: 9, vxid: "9/41", queryID: 4, text: all[3].query},
		{at: ms(40), pid: 11, vxid: "11/7", xid: 812, queryID: 6, text: all[5].query},
		{at: ms(150), pid: 12, vxid: "12/3", queryID: 7, text: all[6].query},
		{at: ms(230), pid: 7, vxid: "7/11", queryID: 3, text: all[2].query},
		{at: ms(231), pid: 7, vxid: "7/0", queryID: 101, text: "commit"},
		{at: ms(260), pid: 7, vxid: "7/12", queryID: 5, text: all[4].query},
	}
	own, background, catalogued := ownAndBackground(all, catalog, executions, true, at, ms(300), ms(800))
	if got := dbMs(own); got != 212 {
		t.Errorf("the read's own time is %.2f ms (%+v); want 212: the statements of its transaction, the slow one's 200 ms among them, and the half of the catalogued statement it ran there", got, own)
	}
	if got := dbMs(background); got != 126 {
		t.Errorf("the background's time is %.2f ms (%+v); want 126: the loop's half of the catalogued statement, the open-P0 read on another backend, the check on the read's backend after its transaction, the write and the refold's read", got, background)
	}
	if catalogued != 1 {
		t.Errorf("%d catalogued statements were counted as the read's own; want 1", catalogued)
	}
	for _, one := range own {
		if one.queryID == 4 || one.queryID == 5 {
			t.Errorf("statement %d, which the read's transaction did not run, is counted as the read's own: %s", one.queryID, one.query)
		}
	}
}

// TestAReadOfTheEvalListWhoseTransactionTheLogDoesNotShowKeepsItsBackends: where the statement
// log shows no transaction of the read's (a log that names none), the read keeps every statement
// run within its span on the backends that ran a statement the catalogue does not hold, as a read
// in no transaction does, so no statement of the read is lost from its time for want of a
// transaction id.
func TestAReadOfTheEvalListWhoseTransactionTheLogDoesNotShowKeepsItsBackends(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC)
	ms := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	all := []statement{
		{queryID: 1, query: "select figures from eval_range_figures", calls: 1, execMs: 10},
		{queryID: 2, query: "select figures from eval_day_figures where (select 1 from pg_sleep(0.2)) = 1", calls: 1, execMs: 200},
		{queryID: 3, query: "select through from eval_figures_built", calls: 1, execMs: 4},
	}
	executions := []logged{
		{at: ms(10), pid: 7, queryID: 1, text: all[0].query},
		{at: ms(220), pid: 7, queryID: 2, text: all[1].query},
		{at: ms(230), pid: 9, queryID: 3, text: all[2].query},
	}
	own, background, _ := ownAndBackground(all, map[int64]bool{3: true}, executions, true, at, ms(300), ms(800))
	if got := dbMs(own); got != 210 {
		t.Errorf("the read's own time is %.2f ms (%+v); want 210: both statements its backend ran", got, own)
	}
	if got := dbMs(background); got != 4 {
		t.Errorf("the background's time is %.2f ms (%+v); want 4: the catalogued statement another backend ran", got, background)
	}
}

// TestAnExecutionAfterTheReadAnsweredIsTheBackgrounds: a read runs no statement once it has its
// answer, so of a statement the catalogue does not hold, which a read in no transaction ran within
// its span and a background loop ran again after it, the read's own time counts the read's
// execution and the background the loop's.
func TestAnExecutionAfterTheReadAnsweredIsTheBackgrounds(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC)
	ms := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	all := []statement{{queryID: 1, query: "select repo, run_id, name from delivery_run_jobs where repo = $1", calls: 2, execMs: 8}}
	executions := []logged{
		{at: ms(30), pid: 7, queryID: 1, text: all[0].query},
		{at: ms(400), pid: 7, queryID: 1, text: all[0].query},
	}
	own, background, _ := ownAndBackground(all, nil, executions, false, at, ms(100), ms(600))
	if got := dbMs(own); got != 4 {
		t.Errorf("the read's own time is %.2f ms (%+v); want 4: its one execution within its span", got, own)
	}
	if got := dbMs(background); got != 4 {
		t.Errorf("the background's time is %.2f ms (%+v); want 4: the loop's execution after the read answered", got, background)
	}
}

// TestTheStatementLogNamesEachExecutionsTransaction: readStatementLog reads, from Postgres's
// jsonlog, each execution's backend, the virtual transaction id every statement of its transaction
// carries and the transaction id it holds, with the parse and bind lines of the extended protocol
// left out; the lines are as Postgres 18 writes them for a read-only transaction and a write.
func TestTheStatementLogNamesEachExecutionsTransaction(t *testing.T) {
	t.Parallel()
	log := strings.Join([]string{
		`{"timestamp":"2026-11-29 17:07:46.147 UTC","user":"postgres","dbname":"evalbench","pid":41405,"remote_host":"[local]","session_id":"6b0c5be2.a1bd","line_num":1,"ps":"BEGIN","vxid":"1/2","txid":0,"error_severity":"LOG","message":"duration: 0.116 ms  statement: begin isolation level repeatable read read only","backend_type":"client backend","query_id":-4546083800965935814}`,
		`{"timestamp":"2026-11-29 17:07:46.148 UTC","user":"postgres","dbname":"evalbench","pid":41405,"ps":"PARSE","vxid":"1/2","txid":0,"error_severity":"LOG","message":"duration: 0.779 ms  parse <unnamed>: select count(*) from eval_days where project_key = $1","backend_type":"client backend","query_id":802010206175301301}`,
		`{"timestamp":"2026-11-29 17:07:46.148 UTC","user":"postgres","dbname":"evalbench","pid":41405,"ps":"BIND","vxid":"1/2","txid":0,"error_severity":"LOG","message":"duration: 0.480 ms  bind <unnamed>: select count(*) from eval_days where project_key = $1","detail":"Parameters: $1 = 'INFRA'","backend_type":"client backend","query_id":802010206175301301}`,
		`{"timestamp":"2026-11-29 17:07:46.149 UTC","user":"postgres","dbname":"evalbench","pid":41405,"ps":"SELECT","vxid":"1/2","txid":0,"error_severity":"LOG","message":"duration: 0.014 ms  execute <unnamed>: select count(*) from eval_days where project_key = $1","detail":"Parameters: $1 = 'INFRA'","backend_type":"client backend","query_id":802010206175301301}`,
		`{"timestamp":"2026-11-29 17:07:46.149 UTC","user":"postgres","dbname":"evalbench","pid":41405,"ps":"COMMIT","vxid":"1/0","txid":0,"error_severity":"LOG","message":"duration: 0.022 ms  statement: commit","backend_type":"client backend","query_id":6097083398544187049}`,
		`{"timestamp":"2026-11-29 17:07:46.150 UTC","user":"postgres","dbname":"evalbench","pid":41406,"ps":"INSERT","vxid":"2/9","txid":753,"error_severity":"LOG","message":"duration: 0.181 ms  execute <unnamed>: insert into eval_range_figures (project_key) values ($1)","detail":"Parameters: $1 = 'INFRA'","backend_type":"client backend","query_id":3697691337086333490}`,
	}, "\n") + "\n"
	path := filepath.Join(t.TempDir(), "postgres.json")
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatalf("write the log: %v", err)
	}
	executions, err := readStatementLog(path, 0)
	if err != nil {
		t.Fatalf("readStatementLog: %v", err)
	}
	type seen struct {
		pid       int64
		vxid      string
		xid       int64
		text      string
		inOne     bool
		params    int
		statement int64
	}
	var got []seen
	for _, one := range executions {
		_, inOne := transactionOf(one)
		got = append(got, seen{one.pid, one.vxid, one.xid, one.text, inOne, len(one.params), one.queryID})
	}
	want := []seen{
		{41405, "1/2", 0, "begin isolation level repeatable read read only", true, 0, -4546083800965935814},
		{41405, "1/2", 0, "select count(*) from eval_days where project_key = $1", true, 1, 802010206175301301},
		{41405, "1/0", 0, "commit", false, 0, 6097083398544187049},
		{41406, "2/9", 753, "insert into eval_range_figures (project_key) values ($1)", true, 1, 3697691337086333490},
	}
	if !slices.Equal(got, want) {
		t.Errorf("readStatementLog read\n%+v\nwant\n%+v", got, want)
	}
}

// TestTheStatementLogLeavesOutAnExecutionWithNoQueryIDOrNoTime: readStatementLog keeps only an
// execution that names a query id, by which a statement of pg_stat_statements names it, and a
// timestamp it reads, which places it in a read's span. An execution whose query id is 0, one with
// no query id, one with no timestamp and one whose timestamp is no jsonlog's are left out, before
// their parameters are read, so one whose parameters do not parse fails nothing; the one execution
// left keeps its time, in UTC, its parameters and its query id.
func TestTheStatementLogLeavesOutAnExecutionWithNoQueryIDOrNoTime(t *testing.T) {
	t.Parallel()
	log := strings.Join([]string{
		`{"timestamp":"2026-11-29 17:07:46.150 UTC","pid":41405,"vxid":"1/2","txid":0,"message":"duration: 0.014 ms  execute <unnamed>: select 1 where $1 = 'a'","detail":"Parameters: $1 = 'a'","query_id":0}`,
		`{"timestamp":"2026-11-29 17:07:46.151 UTC","pid":41405,"vxid":"1/3","txid":0,"message":"duration: 0.014 ms  statement: select 2"}`,
		`{"pid":41405,"vxid":"1/4","txid":0,"message":"duration: 0.014 ms  statement: select 3","query_id":11}`,
		`{"timestamp":"2026-11-29T17:07:46Z","pid":41405,"vxid":"1/5","txid":0,"message":"duration: 0.014 ms  execute <unnamed>: select 4 where $1 = 1","detail":"Parameters: $1 = 1","query_id":12}`,
		`{"timestamp":"2026-11-29 17:07:46.152 UTC","pid":41405,"vxid":"1/6","txid":0,"message":"duration: 0.014 ms  execute <unnamed>: select 5 where $1 = 2","detail":"Parameters: $1 = 2","query_id":0}`,
		`{"timestamp":"2026-11-29 17:07:46.153 UTC","pid":41406,"vxid":"2/7","txid":0,"message":"duration: 0.020 ms  execute <unnamed>: select count(*) from eval_days where project_key = $1","detail":"Parameters: $1 = 'INFRA'","query_id":802010206175301301}`,
	}, "\n") + "\n"
	path := filepath.Join(t.TempDir(), "postgres.json")
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatalf("write the log: %v", err)
	}
	executions, err := readStatementLog(path, 0)
	if err != nil {
		t.Fatalf("readStatementLog of a log whose left-out executions hold parameters that do not parse: %v", err)
	}
	want := logged{at: time.Date(2026, 11, 29, 17, 7, 46, 153_000_000, time.UTC), pid: 41406, vxid: "2/7", queryID: 802010206175301301,
		text: "select count(*) from eval_days where project_key = $1", params: []string{"'INFRA'"}}
	if len(executions) != 1 || !executions[0].at.Equal(want.at) || executions[0].at.Location() != time.UTC || executions[0].pid != want.pid ||
		executions[0].vxid != want.vxid || executions[0].queryID != want.queryID || executions[0].text != want.text || !slices.Equal(executions[0].params, want.params) {
		t.Errorf("readStatementLog read %+v; want the one execution with a query id and a time, %+v", executions, want)
	}
}

// TestAWriteInAReadsWindowIsNoTimeOfTheRead: a background writer whose statement first runs while a
// read is in flight (a Legion facts pass's insert, which once counted 267 ms against a 28-day
// read) is the server's background, not the read's own time, while every statement a read runs
// stays its own.
func TestAWriteInAReadsWindowIsNoTimeOfTheRead(t *testing.T) {
	t.Parallel()
	for _, query := range []string{
		"insert into issue_facts (key, project) values ($1, $2) on conflict (key) do update set project = excluded.project",
		"update eval_days set listed = $4 where project_key = $1",
		"delete from delivery_changes_pending where id = any($1)",
		"with moved as (delete from delivery_changes_pending returning *) insert into delivery_changes select * from moved",
		"\n\t\tINSERT INTO issue_facts (key) VALUES ($1)",
	} {
		if !writes(query) {
			t.Errorf("%q is counted as a read's own statement, want the background", query)
		}
	}
	for _, query := range []string{
		"select id, updated_at from evals_current where project_key = $1",
		"select d.day, d.n from eval_days d where d.project_key = $1 and d.listed order by d.day",
		"select count(*) from issues where deleted_at is null and status <> 'done'",
	} {
		if writes(query) {
			t.Errorf("%q is counted as the background, want a read's own statement", query)
		}
	}
}
