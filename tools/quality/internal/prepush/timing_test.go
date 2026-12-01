package prepush

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// timingRow is one row of c-local-time: the parity driver's time.json for one push.
type timingRow struct {
	Run       int64    `json:"run"`
	Head      string   `json:"head"`
	Merge     string   `json:"merge"`
	Seconds   float64  `json:"seconds"`
	Verdict   string   `json:"verdict"`
	Bootstrap bool     `json:"bootstrap"`
	WarmRun   int64    `json:"warm_run"`
	WarmHead  string   `json:"warm_head"`
	Findings  []string `json:"findings"`
	// Misses are the reads of GitHub the records did not hold, which the run's steps then failed on.
	Misses int `json:"misses"`
	// Reads is the seconds the same push's reads of GitHub took live on the devbox, in the same
	// order; the pod's run read them from records.
	Reads float64 `json:"reads_seconds"`
}

// expectedRow is one push c-local-time measures, in its change's order: its run, its head, and
// the head of the preceding pushed version of the same change, which is its warm state; a
// change's first push has none and is a bootstrap row.
type expectedRow struct {
	Run      int64  `json:"run"`
	Head     string `json:"head"`
	Branch   string `json:"branch"`
	WarmHead string `json:"warm_head"`
	// TimedOut is the seconds a run the pod's deadline ended had taken: it has no time.json, and is
	// kept, at that time, among the rows.
	TimedOut float64 `json:"timed_out"`
}

// timingSummary is c-local-time over the rows: the warm rows' p50 and p95 of the command's time
// with its live reads, the bootstrap rows apart, and every reason the check does not pass.
type timingSummary struct {
	Warm, Bootstrap, TimedOut int
	P50, P95                  float64
	Problems                  []string
}

// summarizeTiming judges c-local-time over every expected row: a row with no time.json fails it
// (so dropping a slow row cannot improve it) unless the pod's deadline ended it, when it is kept
// at that time and fails completeness; a change's first push is bootstrap, apart, and any other
// row's warm state must be the preceding pushed version of its change (its warm head that
// version's head, never its own); every row must have complete CI parity (no finding, no read the
// records missed, a verdict that is not incomplete); and over the warm rows, each the pod's run
// plus its live reads, p50 <= 300 s and p95 <= 600 s.
func summarizeTiming(expected []expectedRow, rows map[int64]timingRow) timingSummary {
	var s timingSummary
	var warm []float64
	problem := func(format string, args ...any) { s.Problems = append(s.Problems, fmt.Sprintf(format, args...)) }
	for _, e := range expected {
		r, ok := rows[e.Run]
		switch {
		case !ok && e.TimedOut > 0:
			s.TimedOut++
			problem("run %d: the pod's deadline ended it after %.0f s: kept at that time, and not complete", e.Run, e.TimedOut)
			if e.WarmHead != "" {
				warm = append(warm, e.TimedOut)
			}
			continue
		case !ok:
			problem("run %d: no row: a push that was not measured fails the check, never leaves it", e.Run)
			continue
		case r.Head != e.Head:
			problem("run %d: measured head %s, not the push's head %s", e.Run, r.Head, e.Head)
		}
		if len(r.Findings) > 0 {
			problem("run %d: not complete CI parity: %d findings, the first %s", e.Run, len(r.Findings), r.Findings[0])
		}
		if r.Misses > 0 {
			problem("run %d: %d reads of GitHub the records did not hold", e.Run, r.Misses)
		}
		if r.Verdict == "incomplete" && len(r.Findings) == 0 {
			problem("run %d: the run is incomplete, and no finding names why", e.Run)
		}
		switch {
		case e.WarmHead == "" && r.Bootstrap:
			s.Bootstrap++
		case e.WarmHead == "":
			problem("run %d: a change's first push is a bootstrap, and this one was warmed from %s", e.Run, r.WarmHead)
		case r.Bootstrap:
			problem("run %d: a bootstrap row, though its change has a preceding pushed version %s", e.Run, e.WarmHead)
		case r.WarmHead != e.WarmHead || r.WarmHead == r.Head:
			problem("run %d: its warm state is %s, not the preceding pushed version %s", e.Run, r.WarmHead, e.WarmHead)
		default:
			s.Warm++
			warm = append(warm, r.Seconds+r.Reads)
		}
	}
	if len(warm) == 0 {
		problem("UNKNOWN: no warm row was measured")
		return s
	}
	slices.Sort(warm)
	s.P50, s.P95 = percentile(warm, 50), percentile(warm, 95)
	if s.P50 > 300 {
		problem("warm p50 %.0f s is over 300 s", s.P50)
	}
	if s.P95 > 600 {
		problem("warm p95 %.0f s is over 600 s", s.P95)
	}
	return s
}

// percentile is the nearest-rank p-th percentile of the sorted values.
func percentile(sorted []float64, p float64) float64 {
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[max(rank, 1)-1]
}

// healthy is n pushes of one change, each warmed from the one before but the first, each taking
// seconds, and their rows.
func healthy(n int, seconds float64) ([]expectedRow, map[int64]timingRow) {
	var expected []expectedRow
	rows := map[int64]timingRow{}
	for i := range n {
		e := expectedRow{Run: int64(i + 1), Head: fmt.Sprintf("h%d", i), Branch: "feat/x"}
		r := timingRow{Run: e.Run, Head: e.Head, Seconds: seconds, Verdict: "passed", Bootstrap: i == 0}
		if i > 0 {
			e.WarmHead, r.WarmHead = fmt.Sprintf("h%d", i-1), fmt.Sprintf("h%d", i-1)
		}
		expected, rows[e.Run] = append(expected, e), r
	}
	return expected, rows
}

func hasProblem(s timingSummary, words string) bool {
	return slices.ContainsFunc(s.Problems, func(p string) bool { return strings.Contains(p, words) })
}

// c-local-time's negative controls: a command over 600 s in more than five percent of the rows
// fails p95; a removed selected result, or a read the records missed, fails completeness; a slow
// row dropped fails, as a missing row; a row primed with its own head, or with any head but the
// preceding pushed version's, fails the warm-state rule; a bootstrap row that is not a change's
// first push, or a first push warmed, fails; a row the pod's deadline ended is kept at its time
// and fails completeness; healthy rows pass.
func TestSummarizeTimingFailsEachNegativeControl(t *testing.T) {
	if s := summarizeTiming(healthy(101, 200)); len(s.Problems) != 0 || s.P50 != 200 || s.P95 != 200 || s.Bootstrap != 1 || s.Warm != 100 {
		t.Fatalf("healthy rows: %+v", s)
	}
	controls := []struct {
		name   string
		words  string
		break_ func([]expectedRow, map[int64]timingRow) []expectedRow
	}{
		{"6% of rows over 600 s", "p95", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			for i := 1; i <= 6; i++ {
				row := r[int64(i*10)]
				row.Seconds = 601
				r[int64(i*10)] = row
			}
			return e
		}},
		{"a removed selected result", "not complete CI parity", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[4]
			row.Findings = []string{"lint / lint: Lint (step 3): CI ran it and the local run did not"}
			r[4] = row
			return e
		}},
		{"a read the records missed", "the records did not hold", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[5]
			row.Misses = 1
			r[5] = row
			return e
		}},
		{"the slow rows dropped", "no row", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			delete(r, 7)
			return e
		}},
		{"a row primed with its own head", "not the preceding pushed version", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[6]
			row.WarmHead = row.Head
			r[6] = row
			return e
		}},
		{"a row warmed from an older push", "not the preceding pushed version", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[8]
			row.WarmHead = "h0"
			r[8] = row
			return e
		}},
		{"a bootstrap row that is no first push", "a bootstrap row, though", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[9]
			row.Bootstrap, row.WarmHead = true, ""
			r[9] = row
			return e
		}},
		{"a first push warmed", "a change's first push is a bootstrap", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[1]
			row.Bootstrap, row.WarmHead = false, "h9"
			r[1] = row
			return e
		}},
		{"a row the pod's deadline ended", "the pod's deadline ended it", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			delete(r, 11)
			e[10].TimedOut = 9000
			return e
		}},
		{"a measured head that is not the push's", "not the push's head", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[12]
			row.Head = "other"
			r[12] = row
			return e
		}},
	}
	for _, c := range controls {
		e, r := healthy(101, 200)
		if s := summarizeTiming(c.break_(e, r), r); !hasProblem(s, c.words) {
			t.Errorf("%s: %+v", c.name, s)
		}
	}
	// The live reads count: rows whose pod time is under the limit but whose reads take them over.
	e, r := healthy(101, 290)
	for k, row := range r {
		row.Reads = 20
		r[k] = row
	}
	if s := summarizeTiming(e, r); !hasProblem(s, "p50") {
		t.Errorf("the live reads are not counted: %+v", s)
	}
	if s := summarizeTiming(nil, nil); len(s.Problems) == 0 {
		t.Error("no rows passed")
	}
}

// TestLocalTimeSummary judges the rows under QUALITY_PARITY_TIME_ROWS (one directory per row,
// holding the driver's time.json and the devbox's reads.json) against the pushes
// QUALITY_PARITY_TIME_EXPECTED lists (a JSON list of expectedRow), and prints the summary.
func TestLocalTimeSummary(t *testing.T) {
	dir, list := os.Getenv("QUALITY_PARITY_TIME_ROWS"), os.Getenv("QUALITY_PARITY_TIME_EXPECTED")
	if dir == "" || list == "" {
		t.Skip("set QUALITY_PARITY_TIME_ROWS and QUALITY_PARITY_TIME_EXPECTED")
	}
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	var expected []expectedRow
	if err := json.Unmarshal(raw, &expected); err != nil || len(expected) == 0 {
		t.Fatalf("UNKNOWN: %s lists no push (%v)", list, err)
	}
	rows := map[int64]timingRow{}
	paths, err := filepath.Glob(filepath.Join(dir, "*", "time.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var r timingRow
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if raw, err := os.ReadFile(filepath.Join(filepath.Dir(p), "reads.json")); err == nil {
			var reads struct {
				Seconds float64 `json:"seconds"`
			}
			if err := json.Unmarshal(raw, &reads); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			r.Reads = reads.Seconds
		} else {
			t.Errorf("run %d: UNKNOWN: its live reads were not timed", r.Run)
		}
		rows[r.Run] = r
	}
	s := summarizeTiming(expected, rows)
	out, _ := json.MarshalIndent(s, "", "  ")
	t.Logf("%s", out)
	for _, p := range s.Problems {
		t.Errorf("c-local-time: %s", p)
	}
}
