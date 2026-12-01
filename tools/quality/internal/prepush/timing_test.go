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
	Merge     string   `json:"merge"`
	Seconds   float64  `json:"seconds"`
	Verdict   string   `json:"verdict"`
	Bootstrap bool     `json:"bootstrap"`
	WarmRun   int64    `json:"warm_run"`
	WarmMerge string   `json:"warm_merge"`
	Findings  []string `json:"findings"`
	// Reads is the seconds the same push's reads of GitHub took live on the devbox, in the same
	// order; the pod's run read them from records.
	Reads float64 `json:"reads_seconds"`
}

// timingSummary is c-local-time over the rows: the warm rows' p50 and p95 of the command's time
// with its live reads, the bootstrap rows apart, and every reason the check does not pass.
type timingSummary struct {
	Warm, Bootstrap int
	P50, P95        float64
	Problems        []string
}

// summarizeTiming judges c-local-time: a warm row's warm state must be the preceding pushed
// version (its warm merge is not its own merge), every row must have complete CI parity (no
// finding), and over the warm rows p50 <= 300 s and p95 <= 600 s, each row's time the pod's run
// plus its live reads.
func summarizeTiming(rows []timingRow) timingSummary {
	var s timingSummary
	var warm []float64
	for _, r := range rows {
		if len(r.Findings) > 0 {
			s.Problems = append(s.Problems, fmt.Sprintf("run %d: not complete CI parity: %d findings, the first %s", r.Run, len(r.Findings), r.Findings[0]))
		}
		switch {
		case r.Bootstrap:
			s.Bootstrap++
		case r.WarmMerge == "" || r.WarmMerge == r.Merge:
			s.Problems = append(s.Problems, fmt.Sprintf("run %d: its warm state is not the preceding pushed version (warm merge %q, merge %s)", r.Run, r.WarmMerge, r.Merge))
		default:
			s.Warm++
			warm = append(warm, r.Seconds+r.Reads)
		}
	}
	if len(warm) == 0 {
		s.Problems = append(s.Problems, "UNKNOWN: no warm row was measured")
		return s
	}
	slices.Sort(warm)
	s.P50, s.P95 = percentile(warm, 50), percentile(warm, 95)
	if s.P50 > 300 {
		s.Problems = append(s.Problems, fmt.Sprintf("warm p50 %.0f s is over 300 s", s.P50))
	}
	if s.P95 > 600 {
		s.Problems = append(s.Problems, fmt.Sprintf("warm p95 %.0f s is over 600 s", s.P95))
	}
	return s
}

// percentile is the nearest-rank p-th percentile of the sorted values.
func percentile(sorted []float64, p float64) float64 {
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[max(rank, 1)-1]
}

func warmRows(n int, seconds float64) []timingRow {
	var rows []timingRow
	for i := range n {
		rows = append(rows, timingRow{Run: int64(i + 1), Merge: fmt.Sprintf("m%d", i), WarmMerge: fmt.Sprintf("w%d", i), Seconds: seconds, Verdict: "passed"})
	}
	return rows
}

// c-local-time's negative controls: a command over 600 s in more than five percent of the rows
// fails p95; a removed selected result fails completeness; a row primed with its own head fails
// the warm-state rule; healthy rows pass.
func TestSummarizeTimingFailsEachNegativeControl(t *testing.T) {
	if s := summarizeTiming(warmRows(100, 200)); len(s.Problems) != 0 || s.P50 != 200 || s.P95 != 200 {
		t.Fatalf("healthy rows: %+v", s)
	}
	seeded := warmRows(100, 200)
	for i := range 6 {
		seeded[i*10].Seconds = 601
	}
	if s := summarizeTiming(seeded); !slices.ContainsFunc(s.Problems, func(p string) bool { return strings.Contains(p, "p95") }) {
		t.Errorf("6%% of rows over 600 s: %+v", s)
	}
	removed := warmRows(100, 200)
	removed[3].Findings = []string{"lint / lint: Lint (step 3): CI ran it and the local run did not"}
	if s := summarizeTiming(removed); !slices.ContainsFunc(s.Problems, func(p string) bool { return strings.Contains(p, "not complete CI parity") }) {
		t.Errorf("a removed selected result: %+v", s)
	}
	primed := warmRows(100, 200)
	primed[5].WarmMerge = primed[5].Merge
	if s := summarizeTiming(primed); !slices.ContainsFunc(s.Problems, func(p string) bool { return strings.Contains(p, "not the preceding pushed version") }) {
		t.Errorf("a row primed with its own head: %+v", s)
	}
	if s := summarizeTiming(nil); len(s.Problems) == 0 {
		t.Error("no rows passed")
	}
	// The reads count: rows whose pod time is under the limit but whose live reads take them
	// over it fail.
	reads := warmRows(100, 290)
	for i := range reads {
		reads[i].Reads = 20
	}
	if s := summarizeTiming(reads); !slices.ContainsFunc(s.Problems, func(p string) bool { return strings.Contains(p, "p50") }) {
		t.Errorf("the live reads are not counted: %+v", s)
	}
}

// TestLocalTimeSummary judges the rows under QUALITY_PARITY_TIME_ROWS (one directory per row,
// holding the driver's time.json and the devbox's reads.json) and prints the summary.
func TestLocalTimeSummary(t *testing.T) {
	dir := os.Getenv("QUALITY_PARITY_TIME_ROWS")
	if dir == "" {
		t.Skip("set QUALITY_PARITY_TIME_ROWS")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*", "time.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("UNKNOWN: no time.json under %s (%v)", dir, err)
	}
	var rows []timingRow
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
		rows = append(rows, r)
	}
	s := summarizeTiming(rows)
	raw, _ := json.MarshalIndent(s, "", "  ")
	t.Logf("%s", raw)
	for _, p := range s.Problems {
		t.Errorf("c-local-time: %s", p)
	}
}
