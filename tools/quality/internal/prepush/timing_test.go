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

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// timingRow is one row of c-local-time: the parity driver's time.json for one push.
type timingRow struct {
	Run       int64   `json:"run"`
	Head      string  `json:"head"`
	Branch    string  `json:"branch"`
	Seconds   float64 `json:"seconds"`
	Verdict   string  `json:"verdict"`
	Bootstrap bool    `json:"bootstrap"`
	// WarmHead and WarmBranch are the head and branch of the run the driver warmed the tree from.
	WarmHead   string `json:"warm_head"`
	WarmBranch string `json:"warm_branch"`
	// Findings are the run's comparison with CI, each read the records did not hold among them.
	Findings []string `json:"findings"`
	// Reads is the seconds the same push's reads of GitHub took live on the devbox, in the same
	// order; the pod's run read them from records.
	Reads float64 `json:"reads_seconds"`
}

// expectedRow is one push c-local-time measures, in its change's order: its run, its head, its
// branch, and the head of the preceding pushed version of the same change (the newest CI run of
// the branch created before this one, of another head), which is its warm state; a change's
// first push has none and is a bootstrap row.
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
// with its live reads, the bootstrap rows' p50 and maximum apart, and every reason the check
// does not pass.
type timingSummary struct {
	Warm, Bootstrap, TimedOut  int
	P50, P95                   float64
	BootstrapP50, BootstrapMax float64
	Problems                   []string
}

// summarizeTiming judges c-local-time over every expected row: a row with no time.json fails it
// (so dropping a slow row cannot improve it) unless the pod's deadline ended it, when it is kept
// at that time and fails completeness; a row's head and branch must be its push's; a change's
// first push is bootstrap, reported apart, and any other row's warm state must be the preceding
// pushed version of the same change (its warm head that version's head, never its own, and its
// warm run of the same branch); every row must have complete CI parity (no finding, and a verdict
// that is not incomplete); and over the warm rows, each the pod's run plus its live reads,
// p50 <= 300 s and p95 <= 600 s.
func summarizeTiming(expected []expectedRow, rows map[int64]timingRow) timingSummary {
	var s timingSummary
	var warm, bootstrap []float64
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
		}
		if r.Head != e.Head || r.Branch != e.Branch {
			problem("run %d: measured head %s of %s, not the push's head %s of %s", e.Run, r.Head, r.Branch, e.Head, e.Branch)
		}
		if len(r.Findings) > 0 {
			problem("run %d: not complete CI parity: %d findings, the first %s", e.Run, len(r.Findings), r.Findings[0])
		} else if r.Verdict == run.StepIncomplete {
			problem("run %d: the run is incomplete, and no finding names why", e.Run)
		}
		time := r.Seconds + r.Reads
		switch {
		case e.WarmHead == "" && r.Bootstrap:
			s.Bootstrap++
			bootstrap = append(bootstrap, time)
		case e.WarmHead == "":
			problem("run %d: a change's first push is a bootstrap, and this one was warmed from %s", e.Run, r.WarmHead)
		case r.Bootstrap:
			problem("run %d: a bootstrap row, though its change has a preceding pushed version %s", e.Run, e.WarmHead)
		case r.WarmHead != e.WarmHead || e.WarmHead == e.Head:
			problem("run %d: its warm state is %s, not the preceding pushed version %s", e.Run, r.WarmHead, e.WarmHead)
		case r.WarmBranch != e.Branch:
			problem("run %d: its warm run is of %s, not of the change's branch %s", e.Run, r.WarmBranch, e.Branch)
		default:
			s.Warm++
			warm = append(warm, time)
		}
	}
	if len(bootstrap) > 0 {
		slices.Sort(bootstrap)
		s.BootstrapP50, s.BootstrapMax = percentile(bootstrap, 50), bootstrap[len(bootstrap)-1]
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

// loadTimingRows reads every row under dir (one directory per run, holding the driver's time.json
// and the devbox's reads.json), each run's once: a second row of a run, or a row whose live reads
// were not timed, is a problem, never a silent choice.
func loadTimingRows(dir string) (map[int64]timingRow, []string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*", "time.json"))
	if err != nil {
		return nil, nil, err
	}
	rows, from := map[int64]timingRow{}, map[int64]string{}
	var problems []string
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, err
		}
		var r timingRow
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p, err)
		}
		if first, ok := from[r.Run]; ok {
			problems = append(problems, fmt.Sprintf("run %d: two rows, %s and %s: a run is measured once", r.Run, first, p))
			continue
		}
		if raw, err := os.ReadFile(filepath.Join(filepath.Dir(p), "reads.json")); err == nil {
			var reads struct {
				Seconds float64 `json:"seconds"`
			}
			if err := json.Unmarshal(raw, &reads); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", p, err)
			}
			r.Reads = reads.Seconds
		} else {
			problems = append(problems, fmt.Sprintf("run %d: UNKNOWN: its live reads were not timed", r.Run))
		}
		rows[r.Run], from[r.Run] = r, p
	}
	return rows, problems, nil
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
		r := timingRow{Run: e.Run, Head: e.Head, Branch: e.Branch, Seconds: seconds, Verdict: run.StepPassed, Bootstrap: i == 0}
		if i > 0 {
			e.WarmHead, r.WarmHead, r.WarmBranch = fmt.Sprintf("h%d", i-1), fmt.Sprintf("h%d", i-1), e.Branch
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
		{"an incomplete run that names no reason", "the run is incomplete", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[5]
			row.Verdict = run.StepIncomplete
			r[5] = row
			return e
		}},
		{"an expected list that warms a push from its own head", "not the preceding pushed version", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			e[13].WarmHead = e[13].Head
			row := r[14]
			row.WarmHead = row.Head
			r[14] = row
			return e
		}},
		{"a warm run of another change", "not of the change's branch", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[15]
			row.WarmBranch = "feat/other"
			r[15] = row
			return e
		}},
		{"a row of another branch", "not the push's head", func(e []expectedRow, r map[int64]timingRow) []expectedRow {
			row := r[16]
			row.Branch = "feat/other"
			r[16] = row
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
	// Bootstrap rows are reported apart, with their own p50 and maximum.
	e, r = healthy(101, 200)
	row := r[1]
	row.Seconds = 900
	r[1] = row
	if s := summarizeTiming(e, r); s.BootstrapP50 != 900 || s.BootstrapMax != 900 || s.P95 != 200 {
		t.Errorf("the bootstrap row: %+v", s)
	}
}

// A second row of a run is a problem naming both files, and a row whose live reads were not timed
// is UNKNOWN: neither is a silent choice.
func TestLoadTimingRowsRefusesASecondRowOfARun(t *testing.T) {
	dir := t.TempDir()
	write := func(sub string, r timingRow, reads bool) {
		raw, _ := json.Marshal(r)
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sub, "time.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if reads {
			if err := os.WriteFile(filepath.Join(dir, sub, "reads.json"), []byte(`{"seconds":3}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("a", timingRow{Run: 7, Seconds: 900}, true)
	write("b", timingRow{Run: 7, Seconds: 100}, true)
	write("c", timingRow{Run: 8, Seconds: 100}, false)
	rows, problems, err := loadTimingRows(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[7].Reads != 3 {
		t.Errorf("rows %+v", rows)
	}
	joined := strings.Join(problems, "\n")
	if !strings.Contains(joined, "run 7: two rows") || !strings.Contains(joined, filepath.Join(dir, "a", "time.json")) || !strings.Contains(joined, filepath.Join(dir, "b", "time.json")) {
		t.Errorf("the second row of run 7 is not named with both files: %v", problems)
	}
	if !strings.Contains(joined, "run 8: UNKNOWN: its live reads were not timed") {
		t.Errorf("the untimed reads of run 8 are not named: %v", problems)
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
	rows, problems, err := loadTimingRows(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("c-local-time: %s", p)
	}
	s := summarizeTiming(expected, rows)
	out, _ := json.MarshalIndent(s, "", "  ")
	t.Logf("%s", out)
	for _, p := range s.Problems {
		t.Errorf("c-local-time: %s", p)
	}
}
