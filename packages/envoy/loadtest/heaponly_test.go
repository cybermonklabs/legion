package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// c-heap-only's verdict is job/issue-list-run.sh heap-only-judge, which reads the heap-only.json of
// two base runs and two head runs from the bucket with gcloud storage cat. These tests run that
// mode with a gcloud on PATH that reads each run from a directory, over the fixtures
// testdata/heaponly/heap-only-base.json and heap-only-head.json, each a heap-only.json as
// heap_only_summary writes it: a base run without issue_last_event, and a head run with that table
// and the two indexes of issues in the list's order that the base lacks, whose kinds phase holds
// more Heap2 and XLOG records over its append and its create than the base's. Each kind of both
// holds its row counts (the inserts, updates and HOT updates of issues and of issue_last_event, and
// the inserts of events), its two readings after its driver stopped, and a few of the relations
// its records hold blocks of, as kinds_summary writes them.

const (
	heapOnlyScript = "job/issue-list-run.sh"
	heapOnlyBucket = "gs://heap-only-test/out"
)

// The names of the terms of c-heap-only's verdict that the tests read.
const (
	termHOT          = "the HOT share of issues updates"
	termIndexes      = "the indexes of issues: those of the base and issues_list_order and issues_project_list_order, and no other"
	termLastEventFmt = "the inserts plus updates of issue_last_event in the %s range, at most the inserts of events"
)

// termChanged is the name of term (d)(1) of the kind kind: its inserts plus updates of issues.
func termChanged(kind string) string {
	return "the inserts plus updates of issues per " + kind + " write"
}

// termCold is the name of term (d)(2) of the kind kind: its updates of issues that are not
// heap-only.
func termCold(kind string) string {
	return "the updates of issues that are not heap-only per " + kind + " write"
}

// termLastEvent is the name of term (d)(3) of the kind kind: its inserts plus updates of
// issue_last_event, at most its inserts of events.
func termLastEvent(kind string) string { return fmt.Sprintf(termLastEventFmt, kind) }

// heapOnlyRun is one run's heap-only.json, as JSON decodes it.
type heapOnlyRun map[string]any

// heapOnlyFixture reads testdata/heaponly/heap-only-<side>.json under the run name run.
func heapOnlyFixture(t *testing.T, side, run string) heapOnlyRun {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "heaponly", "heap-only-"+side+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var r heapOnlyRun
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	r["run"] = run
	return r
}

// heapOnlyRuns are the four runs in heap-only-judge's order: the base fixture as heap-only-base-1
// and heap-only-base-2, then the head fixture as heap-only-head-1 and heap-only-head-2.
func heapOnlyRuns(t *testing.T) []heapOnlyRun {
	t.Helper()
	return []heapOnlyRun{
		heapOnlyFixture(t, "base", "heap-only-base-1"), heapOnlyFixture(t, "base", "heap-only-base-2"),
		heapOnlyFixture(t, "head", "heap-only-head-1"), heapOnlyFixture(t, "head", "heap-only-head-2"),
	}
}

// object is the JSON object at path under r.
func (r heapOnlyRun) object(t *testing.T, path ...string) map[string]any {
	t.Helper()
	m := map[string]any(r)
	for _, key := range path {
		next, ok := m[key].(map[string]any)
		if !ok {
			t.Fatalf("run %v has no object at %s", r["run"], strings.Join(path, "."))
		}
		m = next
	}
	return m
}

// heapOnlyKinds are the kinds phase's kinds of write, as heap-only.json keys them.
var heapOnlyKinds = []string{"append", "create", "status", "rank"}

// addRecords adds n records of the resource manager manager to the kind's WAL, as the kinds phase
// would have read them: its row of wal_stats, its pg_stat_wal records and their figures for each
// write, raw and corrected.
func (r heapOnlyRun) addRecords(t *testing.T, kind, manager string, n float64) {
	t.Helper()
	k := r.object(t, "kinds", kind)
	rows, _ := k["wal_stats"].([]any)
	found := false
	for _, row := range rows {
		if m := row.(map[string]any); m["resource_manager"] == manager {
			m["count"] = m["count"].(float64) + n
			found = true
		}
	}
	if !found {
		k["wal_stats"] = append(rows, map[string]any{"resource_manager": manager, "count": n, "record_size": 0.0, "fpi_size": 0.0, "combined_size": 0.0})
	}
	r.object(t, "kinds", kind, "wal")["records"] = r.object(t, "kinds", kind, "wal")["records"].(float64) + n
	r.recount(t)
}

// recount sets each kind's records for each write, raw and corrected, from its pg_stat_wal records
// and the quiet window's, as kinds_summary computes them.
func (r heapOnlyRun) recount(t *testing.T) {
	t.Helper()
	q := r.object(t, "kinds", "quiet")
	rate := q["records"].(float64) / q["span_s"].(float64)
	for _, kind := range heapOnlyKinds {
		k := r.object(t, "kinds", kind)
		records, writes := k["wal"].(map[string]any)["records"].(float64), k["writes"].(float64)
		k["per_write"].(map[string]any)["records"] = records / writes
		k["corrected_per_write"].(map[string]any)["records"] = (records - rate*k["span_s"].(float64)) / writes
	}
}

// addRows adds n to the kind's row count field (inserts, updates or hot_updates) of the table
// table, where kinds_summary writes it: issues_<field> and events_<field> on the kind,
// issue_last_event_rows.<field> beneath it.
func (r heapOnlyRun) addRows(t *testing.T, kind, table, field string, n float64) {
	t.Helper()
	rows, key := r.object(t, "kinds", kind), table+"_"+field
	if table == "issue_last_event" {
		rows, key = r.object(t, "kinds", kind, "issue_last_event_rows"), field
	}
	count, ok := rows[key].(float64)
	if !ok {
		t.Fatalf("run %v has no %s of %s in its %s", r["run"], field, table, kind)
	}
	rows[key] = count + n
}

// addRelationRecords adds n records of the record type recordType, each on one block, to the
// kind's records on the relation relation, as pg_get_wal_block_info would have read them.
func (r heapOnlyRun) addRelationRecords(t *testing.T, kind, relation, recordType string, n float64) {
	t.Helper()
	for _, row := range r.object(t, "kinds", kind)["by_relation"].([]any) {
		if m := row.(map[string]any); m["relation"] == relation && m["record_type"] == recordType {
			m["records"], m["block_refs"] = m["records"].(float64)+n, m["block_refs"].(float64)+n
			return
		}
	}
	t.Fatalf("run %v has no %s records on %s in its %s", r["run"], recordType, relation, kind)
}

// addIndex adds the index name of issues with the definition definition to both of r's
// snapshots, one 8 KiB page at each.
func (r heapOnlyRun) addIndex(t *testing.T, name, definition string) {
	t.Helper()
	r.object(t, "issues", "indexes")[name] = []any{8192.0, 8192.0}
	r.object(t, "issues", "index_definitions")[name] = definition
}

// withoutWalinspect makes r a run whose PostgreSQL has no pg_walinspect: its kinds phase turned
// autovacuum off on the tables off, so no phase holds records by resource manager, by record type
// or by relation, and no autovacuum ran in it.
func (r heapOnlyRun) withoutWalinspect(t *testing.T, off ...string) {
	t.Helper()
	kinds := r.object(t, "kinds")
	kinds["walinspect"] = false
	kinds["autovacuum_off"] = off
	for _, phase := range append([]string{"quiet"}, heapOnlyKinds...) {
		p := r.object(t, "kinds", phase)
		p["wal_stats"], p["by_record_type"], p["by_relation"] = nil, nil, nil
		p["issues_autovacuum"], p["issues_autoanalyze"] = 0.0, 0.0
	}
}

// beforeRowCounts makes r a run read before the kinds phase read its row counts, its readings
// after each kind and its records by relation: no phase holds inserts of issues, rows of
// issue_last_event, inserts of events, row readings or records by relation, and only the append
// its updates and HOT updates of issues.
func (r heapOnlyRun) beforeRowCounts(t *testing.T) {
	t.Helper()
	for _, phase := range append([]string{"quiet"}, heapOnlyKinds...) {
		p := r.object(t, "kinds", phase)
		for _, key := range []string{"issues_inserts", "issue_last_event_rows", "events_inserts", "row_readings", "by_relation"} {
			delete(p, key)
		}
		if phase != "append" {
			delete(p, "issues_updates")
			delete(p, "issues_hot_updates")
		}
	}
}

// rowReading is the i-th of the kind's two readings after its driver stopped.
func (r heapOnlyRun) rowReading(t *testing.T, kind string, i int) map[string]any {
	t.Helper()
	readings, ok := r.object(t, "kinds", kind)["row_readings"].([]any)
	if !ok || len(readings) <= i {
		t.Fatalf("run %v has no reading %d after its %s", r["run"], i, kind)
	}
	return readings[i].(map[string]any)
}

// heapOnlyVerdict is what heap-only-judge printed and its exit status.
type heapOnlyVerdict struct {
	code    int
	out     string
	refusal string
}

// last is the verdict's last line.
func (v heapOnlyVerdict) last() string {
	lines := strings.Split(strings.TrimRight(v.out, "\n"), "\n")
	return lines[len(lines)-1]
}

// term is the verdict's line of the term whose name starts with name.
func (v heapOnlyVerdict) term(t *testing.T, name string) string {
	t.Helper()
	for line := range strings.SplitSeq(v.out, "\n") {
		if strings.HasPrefix(line, "heap-only-judge: "+name) {
			return line
		}
	}
	t.Fatalf("the verdict has no term %q:\n%s", name, v.out)
	return ""
}

// row is the verdict's table row that starts with the cells cells.
func (v heapOnlyVerdict) row(t *testing.T, cells ...string) string {
	t.Helper()
	prefix := "| " + strings.Join(cells, " | ") + " |"
	for line := range strings.SplitSeq(v.out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("the verdict has no row starting %q:\n%s", prefix, v.out)
	return ""
}

// tableRows are the rows below the header and its separator of the verdict's table whose header
// starts with header.
func (v heapOnlyVerdict) tableRows(t *testing.T, header string) []string {
	t.Helper()
	lines := strings.Split(v.out, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, header) {
			continue
		}
		var rows []string
		for _, row := range lines[min(i+2, len(lines)):] {
			if !strings.HasPrefix(row, "|") {
				break
			}
			rows = append(rows, row)
		}
		return rows
	}
	t.Fatalf("the verdict has no table %q:\n%s", header, v.out)
	return nil
}

// passes fails t unless the verdict is a pass (exit 0).
func (v heapOnlyVerdict) passes(t *testing.T) {
	t.Helper()
	if v.code != 0 || v.last() != "heap-only-judge: pass" {
		t.Fatalf("heap-only-judge exited %d, want 0 and a pass:\n%s%s", v.code, v.out, v.refusal)
	}
}

// fails fails t unless the verdict fails (exit 1) the term name in heap-only-head-1.
func (v heapOnlyVerdict) fails(t *testing.T, name string) {
	t.Helper()
	if v.code != 1 || !strings.HasPrefix(v.last(), "heap-only-judge: fail: ") || !strings.Contains(v.last(), name+" (heap-only-head-1)") {
		t.Fatalf("heap-only-judge exited %d with %q, want 1 and a failure of %q in heap-only-head-1:\n%s%s", v.code, v.last(), name, v.out, v.refusal)
	}
}

// judgeHeapOnly runs heap-only-judge over the four runs, each written where the fake gcloud reads
// it: ISSUE_LIST_BUCKET/<run>/heap-only.json.
func judgeHeapOnly(t *testing.T, runs []heapOnlyRun) heapOnlyVerdict {
	t.Helper()
	dir := t.TempDir()
	var names []string
	for _, r := range runs {
		name := r["run"].(string)
		names = append(names, name)
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "runs", name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "runs", name, "heap-only.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gcloud := fmt.Sprintf("#!/bin/sh\n[ \"$1 $2\" = 'storage cat' ] || exit 2\nexec cat %q/runs/\"${3#%s/}\"\n", dir, heapOnlyBucket)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(dir, "bin", "gcloud"), []byte(gcloud), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{heapOnlyScript, "heap-only-judge"}, names...)...)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "ISSUE_LIST_BUCKET="+heapOnlyBucket)
	var out, refusal strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &refusal
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return heapOnlyVerdict{code: cmd.ProcessState.ExitCode(), out: out.String(), refusal: refusal.String()}
}

// TestTheHeapOnlyJudgeFailsEachTermOnItsFixtureCase holds c-heap-only's verdict to the cases its
// negative control names, each in one head run beside the committed runs, which pass: one more
// update of issues per write, heap-only, fails term (d)(1) of that kind alone, for each kind; one
// more update of issues that is not heap-only per create fails (d)(2); two writes of
// issue_last_event per event fail (d)(3); and a third added index of issues fails (c), as does a
// head without one of the two indexes of the list order, and a head without an index of the base,
// whose size term (b) then does not judge in that head.
func TestTheHeapOnlyJudgeFailsEachTermOnItsFixtureCase(t *testing.T) {
	type fixtureCase struct {
		name   string
		change func(t *testing.T, runs []heapOnlyRun)
		fails  string
		holds  string
	}
	cases := []fixtureCase{{"the control: the committed runs", func(*testing.T, []heapOnlyRun) {}, "", ""}}
	for _, kind := range heapOnlyKinds {
		cases = append(cases, fixtureCase{"one more update of issues per " + kind + " write, heap-only, fails (1)", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRows(t, kind, "issues", "updates", 200)
			runs[2].addRows(t, kind, "issues", "hot_updates", 200)
		}, termChanged(kind), termCold(kind)})
	}
	cases = append(cases,
		fixtureCase{"one more update of issues that is not heap-only per create fails (2)", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRows(t, "create", "issues", "updates", 200)
		}, termCold("create"), ""},
		fixtureCase{"two writes of issue_last_event per event fail (3)", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRows(t, "append", "issue_last_event", "updates", 200)
		}, termLastEvent("append"), termChanged("append")},
		fixtureCase{"a third added index of issues fails (c)", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addIndex(t, "issues_title", "CREATE INDEX issues_title ON public.issues USING btree (title)")
		}, termIndexes, "the index issues_title of issues, which the base lacks"},
		fixtureCase{"a head without issues_project_list_order fails (c)", func(t *testing.T, runs []heapOnlyRun) {
			delete(runs[2].object(t, "issues", "indexes"), "issues_project_list_order")
			delete(runs[2].object(t, "issues", "index_definitions"), "issues_project_list_order")
		}, termIndexes, ""},
		fixtureCase{"a head without the base's index issues_repo fails (c)", func(t *testing.T, runs []heapOnlyRun) {
			delete(runs[2].object(t, "issues", "indexes"), "issues_repo")
			delete(runs[2].object(t, "issues", "index_definitions"), "issues_repo")
		}, termIndexes, "the index issues_repo of issues at the first snapshot"},
	)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runs := heapOnlyRuns(t)
			c.change(t, runs)
			v := judgeHeapOnly(t, runs)
			if c.fails == "" {
				v.passes(t)
				for _, kind := range heapOnlyKinds {
					v.term(t, termChanged(kind))
					v.term(t, termLastEvent(kind))
				}
				v.term(t, termCold("append"))
				v.term(t, termCold("create"))
				v.term(t, termIndexes)
				return
			}
			v.fails(t, c.fails)
			if c.holds != "" && strings.Contains(v.last(), c.holds) {
				t.Fatalf("heap-only-judge failed %q, which the change leaves within its bound: %q\n%s", c.holds, v.last(), v.out)
			}
		})
	}
}

// TestTheHeapOnlyJudgeHoldsTheRowTermsToTheHigherBaseRunPlusHalfAWrite holds terms (d)(1) and
// (d)(2) to at most the higher base run's value plus the larger of the two base runs' difference
// and 0.5, and (d)(2) to the append and the create alone: half an update more a status write
// passes at the bound; 1.75 inserts more a create write pass beside base runs a whole insert a
// write apart and fail beside base runs alike; and a rank change or a status change whose
// heap-only update is not heap-only passes, since (d)(2) judges neither and (1) does not move.
func TestTheHeapOnlyJudgeHoldsTheRowTermsToTheHigherBaseRunPlusHalfAWrite(t *testing.T) {
	for _, c := range []struct {
		name        string
		change      func(t *testing.T, runs []heapOnlyRun)
		fails       string
		term, saith string
	}{
		{"half an update of issues more a status write", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRows(t, "status", "issues", "updates", 100)
			runs[2].addRows(t, "status", "issues", "hot_updates", 100)
		}, "", termChanged("status"), "so at most 1.50, the higher base value plus 0.5, as the difference of the two, 0.00, is less; heap-only-head-1 1.50 passes"},
		{"1.75 more inserts a create write beside base runs a whole insert a write apart", func(t *testing.T, runs []heapOnlyRun) {
			runs[1].addRows(t, "create", "issues", "inserts", 200)
			runs[2].addRows(t, "create", "issues", "inserts", 350)
		}, "", termChanged("create"), "the base runs 1.00 and 2.00, so at most 3.00, the higher base value plus the difference of the two, 1.00; heap-only-head-1 2.75 passes"},
		{"1.75 more inserts a create write beside base runs alike", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRows(t, "create", "issues", "inserts", 350)
		}, termChanged("create"), termChanged("create"), "heap-only-head-1 2.75 fails"},
		{"a rank change whose heap-only update is not heap-only", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRows(t, "rank", "issues", "hot_updates", -200)
		}, "", termChanged("rank"), "heap-only-head-1 1.00 passes"},
		{"a status change whose heap-only update is not heap-only", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRows(t, "status", "issues", "hot_updates", -200)
		}, "", termChanged("status"), "heap-only-head-1 1.00 passes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			runs := heapOnlyRuns(t)
			c.change(t, runs)
			v := judgeHeapOnly(t, runs)
			if c.fails == "" {
				v.passes(t)
			} else {
				v.fails(t, c.fails)
			}
			if term := v.term(t, c.term); !strings.Contains(term, c.saith) {
				t.Fatalf("the term %q says %q, want it to say %q", c.term, term, c.saith)
			}
			for _, kind := range []string{"status", "rank"} {
				if strings.Contains(v.out, "heap-only-judge: "+termCold(kind)) {
					t.Fatalf("heap-only-judge judged %q, which c-heap-only leaves to (1):\n%s", termCold(kind), v.out)
				}
			}
		})
	}
}

// TestTheHeapOnlyJudgeHoldsTheHOTShareToTheLowerBaseShareLessTwoHundredthsOfAPoint holds term (a)
// to the check's words: a head whose share of issues updates that are heap-only is 0.02
// percentage point below the lower base share passes, and one 0.0201 point below it fails.
func TestTheHeapOnlyJudgeHoldsTheHOTShareToTheLowerBaseShareLessTwoHundredthsOfAPoint(t *testing.T) {
	for _, c := range []struct {
		name  string
		below float64
		fails bool
	}{
		{"0.02 percentage point below the lower base share", 0.0002, false},
		{"0.0201 percentage point below the lower base share", 0.000201, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			runs := heapOnlyRuns(t)
			low := min(runs[0].object(t, "issues")["hot_share"].(float64), runs[1].object(t, "issues")["hot_share"].(float64))
			runs[2].object(t, "issues")["hot_share"] = low - c.below
			v := judgeHeapOnly(t, runs)
			if c.fails {
				v.fails(t, termHOT)
			} else {
				v.passes(t)
			}
			if term := v.term(t, termHOT); !strings.Contains(term, "so at least 70.30%, the lower base share less 0.02 percentage point") {
				t.Fatalf("the HOT term says %q, want its bound 70.30%%, the lower base share 70.32%% less 0.02 point", term)
			}
		})
	}
}

// TestTheHeapOnlyJudgeHoldsEachSizeToTheLargerBaseValuePlusOnePage holds term (b) to the check's
// words beside two base runs alike: a head whose heap of issues, or whose index issues_pkey, at its
// first snapshot is the larger base value plus one 8 KiB page passes, as the committed head's heap
// is, and one page and one byte past the larger base value fails that size alone.
func TestTheHeapOnlyJudgeHoldsEachSizeToTheLargerBaseValuePlusOnePage(t *testing.T) {
	for _, c := range []struct {
		name, term string
		path       []string
		key        string
		over       float64
	}{
		{"the heap at one page past the larger base value", "the heap of issues at the first snapshot", []string{"issues"}, "heap_bytes", 0},
		{"the heap at one page and one byte past it", "the heap of issues at the first snapshot", []string{"issues"}, "heap_bytes", 1},
		{"issues_pkey at one page past the larger base value", "the index issues_pkey of issues at the first snapshot", []string{"issues", "indexes"}, "issues_pkey", 0},
		{"issues_pkey at one page and one byte past it", "the index issues_pkey of issues at the first snapshot", []string{"issues", "indexes"}, "issues_pkey", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			runs := heapOnlyRuns(t)
			high := max(runs[0].object(t, c.path...)[c.key].([]any)[0].(float64), runs[1].object(t, c.path...)[c.key].([]any)[0].(float64))
			size := high + 8192 + c.over
			runs[2].object(t, c.path...)[c.key].([]any)[0] = size
			v := judgeHeapOnly(t, runs)
			verdict := "passes"
			if c.over > 0 {
				verdict = "fails"
				v.fails(t, c.term)
				if strings.Count(v.last(), "(heap-only-head-1)") != 1 {
					t.Fatalf("heap-only-judge failed more than %q in heap-only-head-1: %q", c.term, v.last())
				}
			} else {
				v.passes(t)
			}
			want := fmt.Sprintf("so at most %s bytes, the larger base value plus one 8 KiB page, 8,192 bytes, as the difference of the two, 0 bytes, is less; heap-only-head-1 %s bytes %s", grouped(high+8192), grouped(size), verdict)
			if term := v.term(t, c.term); !strings.Contains(term, want) {
				t.Fatalf("the term %q says %q, want %q", c.term, term, want)
			}
		})
	}
}

// grouped writes a whole number of bytes with a comma between each three digits, as the judge's
// num writes it.
func grouped(n float64) string {
	s := strconv.FormatInt(int64(n), 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// TestTheHeapOnlyJudgeJudgesNoWALRecords holds the verdict to its row and size terms alone: no
// term judges WAL, so a head whose append writes two more Heap records a write, whose create
// writes three more Btree records a write or 10,000 more records on an index the base lacks,
// whose status changes write 2,000 more Heap2 records, or whose rank changes hold no records by
// resource manager passes, and the report says so of the rank.
func TestTheHeapOnlyJudgeJudgesNoWALRecords(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, runs []heapOnlyRun)
	}{
		{"the control: the committed runs", func(*testing.T, []heapOnlyRun) {}},
		{"an append with two more Heap records a write", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRecords(t, "append", "Heap", 400)
		}},
		{"a create with three more Btree records a write", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRecords(t, "create", "Btree", 600)
		}},
		{"a create with 10,000 more records on an index the base lacks", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRelationRecords(t, "create", "issues_list_order", "Btree/INSERT_LEAF", 10000)
		}},
		{"a status change with 2,000 more Heap2 records", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRecords(t, "status", "Heap2", 2000)
		}},
		{"a rank change without its records by resource manager", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].object(t, "kinds", "rank")["wal_stats"] = nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			runs := heapOnlyRuns(t)
			c.change(t, runs)
			v := judgeHeapOnly(t, runs)
			v.passes(t)
			if strings.Contains(v.out, "heap-only-judge: the WAL records") {
				t.Fatalf("heap-only-judge judged WAL records:\n%s", v.out)
			}
			v.row(t, "heap-only-head-2", "rank", "400", "890", "200", "1,490")
		})
	}
	runs := heapOnlyRuns(t)
	runs[2].object(t, "kinds", "rank")["wal_stats"] = nil
	judgeHeapOnly(t, runs).row(t, "heap-only-head-1", "rank", "-", "-", "-", "-", "-", "not read")
}

// TestTheHeapOnlyJudgeReportsTheOtherManagersBesideEachKind holds the records of every resource
// manager, and the autovacuum and autoanalyze runs of issues between the kind's readings, to the
// judge's tables beside each kind's row terms: the head's create has its Heap, Btree and
// Transaction records (1,000, 2,180 and 200: 16.90 a write, 16.62 less the quiet window), its
// Heap2, Standby and XLOG records and the runs on its row, and the quiet window its own.
func TestTheHeapOnlyJudgeReportsTheOtherManagersBesideEachKind(t *testing.T) {
	v := judgeHeapOnly(t, heapOnlyRuns(t))
	if v.code != 0 {
		t.Fatalf("heap-only-judge exited %d, want 0:\n%s%s", v.code, v.out, v.refusal)
	}
	for _, want := range []struct{ cells []string }{
		{[]string{"heap-only-head-1", "create", "1,000", "2,180", "200", "3,380", "16.90 / 16.62", "Heap2 1,200, Standby 30, XLOG 400", "1", "1"}},
		{[]string{"heap-only-head-1", "append", "1,000", "1,150", "200", "2,350", "11.75 / 11.54", "Heap2 900, Standby 20, XLOG 300", "1", "0"}},
		{[]string{"heap-only-base-1", "create", "1,000", "1,800", "200", "3,000", "15.00 / 14.72", "Heap2 450, Standby 30, XLOG 120", "0", "0"}},
		{[]string{"heap-only-head-2", "quiet", "36", "24", "24", "84", "-", "Standby 6, XLOG 6", "0", "0"}},
	} {
		v.row(t, want.cells...)
	}
	v.term(t, termChanged("append"))
}

// heapOnlyFallback are heapOnlyRuns read without pg_walinspect, each kinds phase with autovacuum
// off on issues and, in the head runs, which have it, on issue_last_event.
func heapOnlyFallback(t *testing.T) []heapOnlyRun {
	t.Helper()
	runs := heapOnlyRuns(t)
	runs[0].withoutWalinspect(t, "issues")
	runs[1].withoutWalinspect(t, "issues")
	runs[2].withoutWalinspect(t, "issues", "issue_last_event")
	runs[3].withoutWalinspect(t, "issues", "issue_last_event")
	return runs
}

// TestTheHeapOnlyJudgeJudgesTheRowsWithoutPgWalinspect holds the terms, which are row counts and
// need no pg_walinspect, to the same rows whatever read the kinds phase's WAL: runs without
// pg_walinspect pass, and its report gives their whole records with autovacuum off; head runs with
// it beside base runs without it pass; and a head without it whose status changes update issues
// once more a write fails (d)(1).
func TestTheHeapOnlyJudgeJudgesTheRowsWithoutPgWalinspect(t *testing.T) {
	t.Run("the control: runs without pg_walinspect", func(t *testing.T) {
		v := judgeHeapOnly(t, heapOnlyFallback(t))
		v.passes(t)
		v.row(t, "heap-only-head-1", "create", "-", "-", "-", "-", "-", "no pg_walinspect: autovacuum off on issues, issue_last_event")
		v.row(t, "heap-only-head-1", "create", "`POST /api/v1/issues`", "200", "200 201", "40.00 s", "5,010")
	})
	t.Run("pg_walinspect in the head runs alone", func(t *testing.T) {
		runs := heapOnlyRuns(t)
		runs[0].withoutWalinspect(t, "issues")
		runs[1].withoutWalinspect(t, "issues")
		judgeHeapOnly(t, runs).passes(t)
	})
	t.Run("a status change with one more update of issues a write", func(t *testing.T) {
		runs := heapOnlyFallback(t)
		runs[2].addRows(t, "status", "issues", "updates", 200)
		judgeHeapOnly(t, runs).fails(t, termChanged("status"))
	})
}

// TestTheHeapOnlyJudgeRefusesKindsItCannotJudge holds the runs whose kinds phase the terms cannot
// judge to a refusal (exit 2) that names the run: a run without the kinds phase; a run read before
// the kinds phase read its row counts, as the committed runs at 456f6f7a were; a head run with
// issue_last_event that holds no rows of it for a kind; a kind whose two readings after its driver
// stopped differ, whose first was read less than 10 s after it, or that was read once; and a head
// run without the definition of an index the base lacks. It refuses alike the runs whose sizes or
// builds the terms cannot judge: a run with no size at its first snapshot of the heap of issues, a
// base run with none of an index of issues the base has, and a head run with none of such an index
// it has, which term (b) would otherwise read as 0; a run given in the place of the other side's;
// two base runs of two builds, two head runs of two builds, and head runs of the base runs' build;
// and one run given twice, as a base run or as a head run, since the terms compare two runs of each
// side.
func TestTheHeapOnlyJudgeRefusesKindsItCannotJudge(t *testing.T) {
	for _, c := range []struct {
		name    string
		change  func(t *testing.T, runs []heapOnlyRun)
		refusal string
	}{
		{"a run without the kinds phase", func(t *testing.T, runs []heapOnlyRun) {
			delete(runs[0], "kinds")
		}, "no kinds phase to judge in heap-only-base-1"},
		{"a run read before the row counts", func(t *testing.T, runs []heapOnlyRun) {
			runs[3].beforeRowCounts(t)
		}, "heap-only-head-2 append, heap-only-head-2 create, heap-only-head-2 status, heap-only-head-2 rank"},
		{"a head run without the rows of its issue_last_event", func(t *testing.T, runs []heapOnlyRun) {
			delete(runs[2].object(t, "kinds", "status"), "issue_last_event_rows")
		}, "no row counts of issues, issue_last_event and events in heap-only-head-1 status"},
		{"a kind whose two readings after its driver stopped differ", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].rowReading(t, "create", 1)["issues"].([]any)[0] = runs[2].rowReading(t, "create", 1)["issues"].([]any)[0].(float64) + 1
		}, "the row counts of heap-only-head-1 create were not read"},
		{"a kind first read less than 10 s after its driver stopped", func(t *testing.T, runs []heapOnlyRun) {
			runs[3].rowReading(t, "rank", 0)["after_stop_s"] = 8.0
		}, "the row counts of heap-only-head-2 rank were not read"},
		{"a kind read once after its driver stopped", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].object(t, "kinds", "append")["row_readings"] = []any{runs[2].rowReading(t, "append", 0)}
		}, "the row counts of heap-only-head-1 append were not read"},
		{"a head run without the definition of an index the base lacks", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].object(t, "issues", "index_definitions")["issues_list_order"] = nil
		}, "heap-only-head-1: issues_list_order"},
		{"a run without the heap size of issues", func(t *testing.T, runs []heapOnlyRun) {
			delete(runs[3].object(t, "issues"), "heap_bytes")
		}, "no size at the first snapshot of heap-only-head-2's heap of issues, which term (b) judges"},
		{"a head run with a null size of an index the base has", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].object(t, "issues", "indexes")["issues_repo"] = []any{nil, 122880.0}
		}, "no size at the first snapshot of heap-only-head-1's index issues_repo of issues, which term (b) judges"},
		{"a base run with a null size of an index", func(t *testing.T, runs []heapOnlyRun) {
			runs[1].object(t, "issues", "indexes")["issues_pkey"] = []any{nil, 983040.0}
		}, "no size at the first snapshot of heap-only-base-2's index issues_pkey of issues, which term (b) judges"},
		{"a head run in the place of a base run", func(t *testing.T, runs []heapOnlyRun) {
			runs[1]["side"] = "head"
		}, "heap-only-base-2 is a run of the head, given in the place of a base run"},
		{"a base run in the place of a head run", func(t *testing.T, runs []heapOnlyRun) {
			runs[3]["side"] = "base"
		}, "heap-only-head-2 is a run of the base, given in the place of a head run"},
		{"two base runs of two builds", func(t *testing.T, runs []heapOnlyRun) {
			runs[1]["dispatch_commit"] = strings.Repeat("1", 40)
		}, "the two base runs name the dispatch_commit 0e86f0fabf735b4a2fa51064d0cd3395b43ffd2a and 1111111111111111111111111111111111111111, and must name one"},
		{"two head runs of two builds", func(t *testing.T, runs []heapOnlyRun) {
			runs[3]["dispatch_commit"] = strings.Repeat("2", 40)
		}, "the two head runs name the dispatch_commit 37796d387b4c8971d5298bee11ccda8bf441fb90 and 2222222222222222222222222222222222222222, and must name one"},
		{"head runs of the base runs' build", func(t *testing.T, runs []heapOnlyRun) {
			runs[2]["dispatch_commit"], runs[3]["dispatch_commit"] = runs[0]["dispatch_commit"], runs[0]["dispatch_commit"]
		}, "the head runs name the base runs' dispatch_commit 0e86f0fabf735b4a2fa51064d0cd3395b43ffd2a, and must name another"},
		{"one base run given twice", func(t *testing.T, runs []heapOnlyRun) {
			runs[1] = heapOnlyFixture(t, "base", "heap-only-base-1")
		}, "heap-only-base-1 is given more than once"},
		{"one head run given twice", func(t *testing.T, runs []heapOnlyRun) {
			runs[3] = heapOnlyFixture(t, "head", "heap-only-head-1")
		}, "heap-only-head-1 is given more than once"},
	} {
		t.Run(c.name, func(t *testing.T) {
			runs := heapOnlyRuns(t)
			c.change(t, runs)
			v := judgeHeapOnly(t, runs)
			if v.code != 2 || !strings.Contains(v.refusal, c.refusal) {
				t.Fatalf("heap-only-judge exited %d saying %q, want 2 naming %q:\n%s", v.code, v.refusal, c.refusal, v.out)
			}
		})
	}
}

// TestTheHeapOnlyTablesGiveTheMixedWindowBesideTheBases holds the report of each run's WAL between
// its two snapshots, beside the base's: its exact LSN range, the step's total WAL records, the sum
// of the counted managers' records and of the others, every resource manager's records and every
// record type's, and the measured autovacuum and analyze runs and time on issues. A run whose
// PostgreSQL had no record types gives - for each of them.
func TestTheHeapOnlyTablesGiveTheMixedWindowBesideTheBases(t *testing.T) {
	runs := heapOnlyRuns(t)
	runs[1].object(t, "wal")["by_record_type"] = nil
	v := judgeHeapOnly(t, runs)
	if v.code != 0 {
		t.Fatalf("heap-only-judge exited %d, want 0:\n%s%s", v.code, v.out, v.refusal)
	}
	for _, cells := range [][]string{
		{"heap-only-base-1", "7,090,943", "6,539,100", "551,843", "0", "1", "0.00 ms", "412.50 ms"},
		{"heap-only-base-2", "7,090,943", "-", "-", "0", "1", "0.00 ms", "412.50 ms"},
		{"heap-only-head-1", "7,314,610", "6,689,400", "625,210", "4", "3", "2,840.20 ms", "1,210.80 ms"},
		{"`Heap/UPDATE`", "210,000", "-", "228,000", "228,000"},
		{"`Transaction/COMMIT`", "420,000", "-", "420,100", "420,100"},
		{"`Heap2/PRUNE_VACUUM_SCAN`", "61,000", "-", "95,000", "95,000"},
		{"`XLOG/FPI_FOR_HINT`", "41,022", "-", "52,000", "52,000"},
	} {
		v.row(t, cells...)
	}
	for _, cells := range [][]string{
		{"heap-only-base-1", "0/10000000", "0/69999999"},
		{"heap-only-head-1", "0/10000000", "0/6D0B4232"},
		{"`Heap2`", "505,000", "505,000", "567,000", "567,000"},
		{"`Transaction`", "420,000", "420,000", "420,100", "420,100"},
	} {
		v.row(t, cells...)
	}
}

// TestTheHeapOnlyTablesGiveTheSeparateAppendPhase holds the report of each phase of the kinds
// phase to its exact LSN range, its operations and the measured autovacuum and analyze runs and
// time of issues and of issue_last_event (- for a build without that table), to its records by
// record type over its range, raw and per operation (- for a run that read none of that phase),
// and of the append phase to its updates and HOT updates of issues per append.
func TestTheHeapOnlyTablesGiveTheSeparateAppendPhase(t *testing.T) {
	runs := heapOnlyRuns(t)
	runs[1].object(t, "kinds", "append")["by_record_type"] = nil
	runs[2].object(t, "kinds", "create")["by_record_type"] = []any{
		map[string]any{"record_type": "Btree/INSERT_LEAF", "count": 1400.0, "record_size": 0.0, "fpi_size": 0.0, "combined_size": 0.0},
	}
	v := judgeHeapOnly(t, runs)
	if v.code != 0 {
		t.Fatalf("heap-only-judge exited %d, want 0:\n%s%s", v.code, v.out, v.refusal)
	}
	for _, cells := range [][]string{
		{"heap-only-head-1", "append", "0/70010000", "0/702A3E98", "200", "1", "0", "140.50 ms", "0.00 ms", "0", "0", "0.00", "0.00"},
		{"heap-only-base-1", "append", "0/70010000", "0/70074D48", "200", "0", "0", "0.00 ms", "0.00 ms", "-", "-", "-", "-"},
		{"heap-only-head-1", "0/70010000", "0/702A3E98", "200", "1.00", "1.00"},
		{"append", "`Heap/UPDATE`", "0 / 0.00", "-", "200 / 1.00", "200 / 1.00"},
		{"append", "`Heap2/PRUNE_VACUUM_SCAN`", "0 / 0.00", "-", "400 / 2.00", "400 / 2.00"},
		{"create", "`Btree/INSERT_LEAF`", "-", "-", "1,400 / 7.00", "-"},
	} {
		v.row(t, cells...)
	}
}

// TestTheHeapOnlyTablesGiveEachPhasesRowCounts holds the report of each phase of the kinds phase
// to the rows of issues, of issue_last_event and of events that it inserted, updated and
// HOT-updated, with its counts per operation of (d)(1) and (d)(2): a head whose status changes
// update issues once more a write, not heap-only, gives 2.00 and 1.00 of them beside the other
// head's 1.00 and 0.00; a base run, which has no issue_last_event, gives - for its rows; and the
// quiet window, which has no operation, - for its counts per operation.
func TestTheHeapOnlyTablesGiveEachPhasesRowCounts(t *testing.T) {
	runs := heapOnlyRuns(t)
	runs[2].addRows(t, "status", "issues", "updates", 200)
	v := judgeHeapOnly(t, runs)
	v.fails(t, termChanged("status"))
	for _, cells := range [][]string{
		{"heap-only-head-1", "status", "200", "0", "400", "200", "2.00", "1.00", "0", "200", "0", "200"},
		{"heap-only-head-2", "status", "200", "0", "200", "200", "1.00", "0.00", "0", "200", "0", "200"},
		{"heap-only-head-1", "create", "200", "200", "0", "0", "1.00", "0.00", "200", "0", "0", "200"},
		{"heap-only-base-1", "append", "200", "0", "200", "200", "1.00", "0.00", "-", "-", "-", "200"},
		{"heap-only-head-1", "quiet", "-", "0", "0", "0", "-", "-", "0", "0", "0", "0"},
	} {
		v.row(t, cells...)
	}
}

// TestTheHeapOnlyTablesGiveEachPhasesRecordsByRelation holds the report of each phase of the kinds
// phase by relation and record type, as pg_get_wal_block_info read it, beside each run's: each
// relation's records once a record however many of its blocks the record holds (the events heap's
// 200 Heap2/VISIBLE records on 400 blocks), raw and per operation of the kind; an index by its
// table, a TOAST table by its owner; a relation the measured database did not resolve, its own or
// another database's, kept by its tablespace, database and relfilenode; 0 for a run that read
// relations of the phase and none of that one, and - for a run that read none of the phase; and
// beside them each run's count of relations and unresolved relations, or "not read" for a run with
// pg_walinspect that read none. Without pg_walinspect the report names that and gives no relation.
func TestTheHeapOnlyTablesGiveEachPhasesRecordsByRelation(t *testing.T) {
	t.Run("with pg_walinspect", func(t *testing.T) {
		runs := heapOnlyRuns(t)
		delete(runs[1].object(t, "kinds", "create"), "by_relation")
		runs[2].addRelationRecords(t, "create", "issues_list_order", "Btree/INSERT_LEAF", 10000)
		v := judgeHeapOnly(t, runs)
		v.passes(t)
		for _, cells := range [][]string{
			{"heap-only-head-1", "append", "12", "2"},
			{"heap-only-base-1", "create", "8", "0"},
			{"heap-only-base-2", "create", "not read", "-"},
			{"quiet", "`delivery_reconcile_progress`", "`Heap/HOT_UPDATE`", "6", "6", "6", "6"},
			{"append", "`events`", "`Heap2/VISIBLE`", "0 / 0.00", "0 / 0.00", "200 / 1.00", "200 / 1.00"},
			{"append", "`events` (TOAST)", "`Heap/INSERT`", "0 / 0.00", "0 / 0.00", "2 / 0.01", "2 / 0.01"},
			{"append", "`issue_last_event`", "`Heap/UPDATE`", "0 / 0.00", "0 / 0.00", "200 / 1.00", "200 / 1.00"},
			{"append", "unresolved rel 1663/5/16390 in `postgres`", "`Heap/HOT_UPDATE`", "0 / 0.00", "0 / 0.00", "2 / 0.01", "2 / 0.01"},
			{"append", "unresolved rel 1663/16384/16999 in `dispatch`", "`Heap/INSERT`", "0 / 0.00", "0 / 0.00", "4 / 0.02", "4 / 0.02"},
			{"create", "`issues_list_order` of `issues`", "`Btree/INSERT_LEAF`", "0 / 0.00", "-", "10,200 / 51.00", "200 / 1.00"},
			{"create", "`issues_pkey` of `issues`", "`Btree/INSERT_LEAF`", "200 / 1.00", "-", "200 / 1.00", "200 / 1.00"},
		} {
			v.row(t, cells...)
		}
	})
	t.Run("without pg_walinspect", func(t *testing.T) {
		v := judgeHeapOnly(t, heapOnlyFallback(t))
		v.passes(t)
		v.row(t, "heap-only-head-1", "append", "no pg_walinspect", "-")
		if rows := v.tableRows(t, "| phase | relation | record type |"); len(rows) != 0 {
			t.Fatalf("the report gives records by relation without pg_walinspect: %q", rows)
		}
	})
}

// TestTheHeapOnlyJudgeFailsAnIndexTheBaseLacksOnAColumnTheAppendWrites holds term (c)'s rule for
// an index of issues that the base lacks: it is reported at both snapshots and fails when it
// covers a column the append writes. The control, the committed head's two indexes in the list's
// order, passes; the same index with updated_at in its keys fails.
func TestTheHeapOnlyJudgeFailsAnIndexTheBaseLacksOnAColumnTheAppendWrites(t *testing.T) {
	runs := heapOnlyRuns(t)
	v := judgeHeapOnly(t, runs)
	term := v.term(t, "the index issues_list_order of issues, which the base lacks")
	if v.code != 0 || !strings.Contains(term, "heap-only-head-1 (1,936 / 2,304 KiB at the two snapshots;") || !strings.Contains(term, "names none of them passes") {
		t.Fatalf("heap-only-judge exited %d with the term %q, want 0 and the index reported at both snapshots, naming no column of the append:\n%s%s", v.code, term, v.out, v.refusal)
	}
	defs := runs[2].object(t, "issues", "index_definitions")
	defs["issues_list_order"] = strings.Replace(defs["issues_list_order"].(string), "created_at, key)", "updated_at, key)", 1)
	v = judgeHeapOnly(t, runs)
	if v.code != 1 || !strings.Contains(v.last(), "the index issues_list_order of issues, which the base lacks (heap-only-head-1)") {
		t.Fatalf("heap-only-judge exited %d with %q, want 1 and the index failing in heap-only-head-1:\n%s%s", v.code, v.last(), v.out, v.refusal)
	}
}
