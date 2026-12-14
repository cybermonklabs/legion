package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// c-heap-only's verdict is job/issue-list-run.sh heap-only-judge, which reads the heap-only.json of
// two base runs and two head runs from the bucket with gcloud storage cat. These tests run that
// mode with a gcloud on PATH that reads each run from a directory, over the fixtures
// testdata/heaponly/heap-only-base.json and heap-only-head.json, each a heap-only.json as
// heap_only_summary writes it: a base run without issue_last_event, and a head run with that table
// and the two indexes of issues in the list's order that the base lacks, whose kinds phase holds
// more Heap2 and XLOG records over its append and its create than the base's.

const (
	heapOnlyScript = "job/issue-list-run.sh"
	heapOnlyBucket = "gs://heap-only-test/out"
)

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

// countedManagers are the resource managers whose records the terms on each kind of write count.
var countedManagers = []string{"Heap", "Btree", "Transaction"}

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

// withoutWalinspect makes r a run whose PostgreSQL has no pg_walinspect: its kinds phase turned
// autovacuum off on the tables off, so no phase holds records by resource manager, and each phase's
// pg_stat_wal records are the counted managers' records alone.
func (r heapOnlyRun) withoutWalinspect(t *testing.T, off ...string) {
	t.Helper()
	kinds := r.object(t, "kinds")
	kinds["walinspect"] = false
	kinds["autovacuum_off"] = off
	for _, phase := range append([]string{"quiet"}, heapOnlyKinds...) {
		p := r.object(t, "kinds", phase)
		var own float64
		for _, row := range p["wal_stats"].([]any) {
			if m := row.(map[string]any); slices.Contains(countedManagers, m["resource_manager"].(string)) {
				own += m["count"].(float64)
			}
		}
		p["wal_stats"] = nil
		p["issues_autovacuum"], p["issues_autoanalyze"] = 0.0, 0.0
		if phase == "quiet" {
			p["records"] = own
		} else {
			p["wal"].(map[string]any)["records"] = own
		}
	}
	r.recount(t)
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
	if err := os.WriteFile(filepath.Join(dir, "bin", "gcloud"), []byte(gcloud), 0o755); err != nil {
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

// TestTheHeapOnlyJudgeCountsHeapBtreeAndTransactionRecordsOfEachKind holds c-heap-only's terms on
// each kind of write to the records of Heap, Btree and Transaction over the kind's WAL range, less
// the same population at the quiet window's rate, as pg_walinspect read them. The control, the
// committed runs, passes: the head's Heap2 and XLOG records over its append and its create put
// their whole records over the base's by more than the terms allow, and its counted records are
// within them. A head whose create writes three Btree records more for each write than the base
// plus one for each index of issues the base lacks fails the create's term; a head whose append
// writes one Heap record more for each write than the base plus its row and indexes of
// issue_last_event fails the append's; and a head with 2,000 more Heap2 records over its status
// changes still passes.
func TestTheHeapOnlyJudgeCountsHeapBtreeAndTransactionRecordsOfEachKind(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, runs []heapOnlyRun)
		fails  string
	}{
		{"the control: the committed runs", func(*testing.T, []heapOnlyRun) {}, ""},
		{"a create with three more Btree records a write", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRecords(t, "create", "Btree", 600)
		}, "the WAL records of each create write"},
		{"an append with one more Heap record a write", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRecords(t, "append", "Heap", 200)
		}, "the WAL records of each append"},
		{"a status change with 2,000 more Heap2 records", func(t *testing.T, runs []heapOnlyRun) {
			runs[2].addRecords(t, "status", "Heap2", 2000)
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			runs := heapOnlyRuns(t)
			c.change(t, runs)
			v := judgeHeapOnly(t, runs)
			if c.fails == "" {
				if v.code != 0 || v.last() != "heap-only-judge: pass" {
					t.Fatalf("heap-only-judge exited %d, want 0 and a pass:\n%s%s", v.code, v.out, v.refusal)
				}
			} else if v.code != 1 || !strings.HasPrefix(v.last(), "heap-only-judge: fail: ") ||
				!strings.Contains(v.last(), c.fails) || !strings.Contains(v.last(), "(heap-only-head-1)") {
				t.Fatalf("heap-only-judge exited %d with %q, want 1 and a failure of %q in heap-only-head-1:\n%s%s", v.code, v.last(), c.fails, v.out, v.refusal)
			}
			if c.fails == "" {
				v.term(t, "the WAL records of each append")
			}
		})
	}
}

// TestTheHeapOnlyJudgeReportsTheOtherManagersBesideEachKind holds the records of the resource
// managers the terms do not count, and the autovacuum and autoanalyze runs of issues between the
// kind's readings, to the judge's tables beside each kind's counted records: the head's create has
// its counted records (1,000 Heap, 2,180 Btree and 200 Transaction: 16.90 a write, 16.62
// corrected), its Heap2, Standby and XLOG records and the runs on its row, and the quiet window its
// own.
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
	v.term(t, "the WAL records of each create")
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

// TestTheHeapOnlyJudgeJudgesWholeRecordsWithAutovacuumOffWithoutPgWalinspect holds the terms of a
// kinds phase that the stack's PostgreSQL read without pg_walinspect, with autovacuum off on issues
// and on issue_last_event, to the kind's whole records: the control, the runs without pg_walinspect,
// passes on their whole records; a head whose create writes three more records a write fails its
// term.
func TestTheHeapOnlyJudgeJudgesWholeRecordsWithAutovacuumOffWithoutPgWalinspect(t *testing.T) {
	t.Run("the control: whole records within the terms", func(t *testing.T) {
		v := judgeHeapOnly(t, heapOnlyFallback(t))
		if v.code != 0 || v.last() != "heap-only-judge: pass" {
			t.Fatalf("heap-only-judge exited %d, want 0 and a pass:\n%s%s", v.code, v.out, v.refusal)
		}
		v.term(t, "the WAL records of each create")
	})
	t.Run("a create with three more records a write", func(t *testing.T) {
		runs := heapOnlyFallback(t)
		runs[2].object(t, "kinds", "create", "wal")["records"] = runs[2].object(t, "kinds", "create", "wal")["records"].(float64) + 600
		runs[2].recount(t)
		v := judgeHeapOnly(t, runs)
		if v.code != 1 || !strings.Contains(v.last(), "the WAL records of each create write") || !strings.Contains(v.last(), "(heap-only-head-1)") {
			t.Fatalf("heap-only-judge exited %d with %q, want 1 and the create's term failing in heap-only-head-1:\n%s%s", v.code, v.last(), v.out, v.refusal)
		}
	})
}

// TestTheHeapOnlyJudgeRefusesKindsItCannotJudge holds the runs whose kinds phase the terms cannot
// judge to a refusal (exit 2) that names the run: a run without pg_walinspect whose kinds phase
// left autovacuum on issues; a head run that left it on issue_last_event, which it has; runs of
// which some read the phase with pg_walinspect and some without, whose records are not alike; and a
// run read with pg_walinspect that holds no records by resource manager for a kind.
func TestTheHeapOnlyJudgeRefusesKindsItCannotJudge(t *testing.T) {
	for _, c := range []struct {
		name    string
		runs    func(t *testing.T) []heapOnlyRun
		refusal string
	}{
		{"autovacuum left on issues", func(t *testing.T) []heapOnlyRun {
			runs := heapOnlyFallback(t)
			runs[1].object(t, "kinds")["autovacuum_off"] = []string{}
			return runs
		}, "heap-only-base-2 (autovacuum on issues)"},
		{"autovacuum left on issue_last_event", func(t *testing.T) []heapOnlyRun {
			runs := heapOnlyFallback(t)
			runs[3].object(t, "kinds")["autovacuum_off"] = []string{"issues"}
			return runs
		}, "heap-only-head-2 (autovacuum on issue_last_event)"},
		{"pg_walinspect in the head runs alone", func(t *testing.T) []heapOnlyRun {
			runs := heapOnlyRuns(t)
			runs[0].withoutWalinspect(t, "issues")
			runs[1].withoutWalinspect(t, "issues")
			return runs
		}, "pg_walinspect read the kinds phase of heap-only-head-1 heap-only-head-2 and not of heap-only-base-1 heap-only-base-2"},
		{"a kind without its records by resource manager", func(t *testing.T) []heapOnlyRun {
			runs := heapOnlyRuns(t)
			runs[2].object(t, "kinds", "create")["wal_stats"] = nil
			return runs
		}, "heap-only-head-1 create"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := judgeHeapOnly(t, c.runs(t))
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
// record type over its range (- for a run that read none of that phase), and of the append phase
// to its updates and HOT updates of issues per append.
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
		{"append", "`Heap/UPDATE`", "0", "-", "200", "200"},
		{"append", "`Heap2/PRUNE_VACUUM_SCAN`", "0", "-", "400", "400"},
		{"create", "`Btree/INSERT_LEAF`", "-", "-", "1,400", "-"},
	} {
		v.row(t, cells...)
	}
}

// TestTheHeapOnlyJudgeFailsAnIndexTheBaseLacksOnAColumnTheAppendWrites holds the size terms' rule
// for an index of issues that the base lacks: it is reported at both snapshots and fails when it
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
