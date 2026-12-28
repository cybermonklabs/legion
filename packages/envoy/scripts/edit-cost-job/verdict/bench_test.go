package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// laterPassRows are the passes an edit leaves for later that the head's measurement posts, each
// with the metric its figure is: a settlement of each room, the reconciliation the warm-owed edit
// leaves at 1 MiB, reported beside that row's edit, and the reconciliation of the owed-deferred
// row's index, which is the row's own B/op.
var laterPassRows = []struct{ Row, Metric string }{
	{"settle/warm", bytesPerOp},
	{"settle/cold", bytesPerOp},
	{"warm-owed", "reconcile-B/op"},
	{"owed-deferred", bytesPerOp},
}

// subtractedRows is every row some bound subtracts: the arms of the cold rows.
func subtractedRows() map[benchRef]bool {
	arms := map[benchRef]bool{}
	for _, target := range boundTargets {
		for _, ref := range target.Subtract {
			arms[ref] = true
		}
	}
	return arms
}

// measuredHead is a head every figure of which is within its bound: each bounded row allocates
// 1,000 bytes on the 100 KiB fixture and 2,000 on the 1 MiB one, each arm a quarter of that, so a
// cold row less its two arms is half its own bytes, and each later pass allocates 3,000 bytes.
func measuredHead() map[string]map[string]float64 {
	arms := subtractedRows()
	taken := map[string]map[string]float64{}
	for at, size := range benchSizes {
		markdown := float64(101112 + at*947248)
		for _, row := range measuredRows(boundTargets) {
			allocated := float64(1000 * (at + 1))
			if arms[row] {
				allocated /= 4
			}
			taken[row.key(size)] = map[string]float64{bytesPerOp: allocated, markdownBytes: markdown}
		}
		for _, pass := range laterPassRows {
			key := benchRef{docsBench, pass.Row}.key(size)
			if taken[key] == nil {
				taken[key] = map[string]float64{bytesPerOp: 3000, markdownBytes: markdown}
			}
			taken[key][pass.Metric] = 3000
		}
	}
	return taken
}

// benchJob writes a Job directory of one run in mode of each tree's rows, each row written as
// many times as its tree runs it (benchRuns), as job.sh's runs.jsonl and test2json files hold
// them, and answers the directory.
func benchJob(t *testing.T, mode string, trees map[string]map[string]map[string]float64) string {
	t.Helper()
	out := t.TempDir()
	var records strings.Builder
	for _, tree := range slices.Sorted(maps.Keys(trees)) {
		var lines strings.Builder
		for _, key := range slices.Sorted(maps.Keys(trees[tree])) {
			line := key + "\t6"
			for _, metric := range slices.Sorted(maps.Keys(trees[tree][key])) {
				line += fmt.Sprintf("\t%.0f %s", trees[tree][key][metric], metric)
			}
			encoded, err := json.Marshal(event{Action: "output", Output: line + "\n"})
			if err != nil {
				t.Fatal(err)
			}
			for range benchRuns(tree) {
				lines.Write(encoded)
				lines.WriteByte('\n')
			}
		}
		name := tree + "-bench-rows.json"
		if err := os.WriteFile(filepath.Join(out, name), []byte(lines.String()), 0o600); err != nil {
			t.Fatalf("write the %s tree's reading: %v", tree, err)
		}
		fmt.Fprintf(&records, `{"mode":%q,"tree":%q,"name":"bench-rows","pkg":"./internal/dispatch/docs/","run":"^$","bench":"^BenchmarkAgentEdit$","trees":"base,head","json":%q,"exit":0}`+"\n", mode, tree, name)
	}
	if err := os.WriteFile(filepath.Join(out, "runs.jsonl"), []byte(records.String()), 0o600); err != nil {
		t.Fatalf("write runs.jsonl: %v", err)
	}
	return out
}

// judged runs the bench mode over a Job of the head's rows alone and answers what it printed.
func judged(t *testing.T, head map[string]map[string]float64) (string, error) {
	t.Helper()
	var printed strings.Builder
	err := bench(&printed, "acceptance", benchJob(t, "acceptance", map[string]map[string]map[string]float64{"head": head}))
	return printed.String(), err
}

func TestTheBoundsRefuseANegativeDifference(t *testing.T) {
	t.Parallel()
	if printed, err := judged(t, measuredHead()); err != nil {
		t.Fatalf("a head whose every figure is within its bound failed: %v\n%s", err, printed)
	}
	cold := benchRef{docsBench, "cold"}
	head := measuredHead()
	// The cold row's two arms allocate 250 bytes each at 100 KiB; the row allocating 400 leaves
	// -100 bytes for the edit, which no edit allocates.
	head[cold.key("100KiB")][bytesPerOp] = 400
	readings, err := boundsOf(head, boundTargets)
	if err != nil {
		t.Fatalf("the bounds of the lowered row: %v", err)
	}
	for _, reading := range readings {
		if reading.Target.benchRef == cold && reading.Size == "100KiB" {
			if reading.Figure != -100 {
				t.Fatalf("the cold row less its arms reads %v bytes, want -100", reading.Figure)
			}
			if reading.Within {
				t.Fatalf("the cold row's difference of %v bytes is within its bound of %v", reading.Figure, reading.Bound)
			}
		}
	}
	printed, err := judged(t, head)
	if err == nil {
		t.Fatalf("a head whose cold difference is below zero passed:\n%s", printed)
	}
	if !strings.Contains(err.Error(), cold.key("100KiB")) || !strings.Contains(err.Error(), "below zero") {
		t.Fatalf("the refusal reads %v, and it does not name the cold row's difference below zero", err)
	}
	if !strings.Contains(printed, "BELOW ZERO") {
		t.Fatalf("the bounds table does not say the difference is below zero:\n%s", printed)
	}
}

func TestAMissingLaterPassRowIsAMissingFigure(t *testing.T) {
	t.Parallel()
	printed, err := judged(t, measuredHead())
	if err != nil {
		t.Fatalf("a head holding every later pass failed: %v\n%s", err, printed)
	}
	if !strings.Contains(printed, "the later passes at the head") {
		t.Fatalf("the reading printed no table of the later passes:\n%s", printed)
	}
	for _, pass := range laterPassRows {
		for _, size := range benchSizes {
			if want := fmt.Sprintf("%s/%s  %s  %s", docsBench, pass.Row, size, pass.Metric); !strings.Contains(strings.Join(strings.Fields(printed), "  "), strings.Join(strings.Fields(want), "  ")) {
				t.Fatalf("the later-pass table holds no line of %s's %s at %s:\n%s", pass.Row, pass.Metric, size, printed)
			}
		}
	}
	for _, pass := range laterPassRows {
		t.Run(pass.Row+" "+pass.Metric, func(t *testing.T) {
			t.Parallel()
			head := measuredHead()
			key := benchRef{docsBench, pass.Row}.key("1MiB")
			want := key
			if pass.Metric == bytesPerOp {
				delete(head, key)
			} else {
				delete(head[key], pass.Metric)
				want = key + " reported no " + pass.Metric
			}
			printed, err := judged(t, head)
			if err == nil {
				t.Fatalf("a head lacking %s passed:\n%s", want, printed)
			}
			if !strings.Contains(err.Error(), "missing") || !strings.Contains(err.Error(), want) {
				t.Fatalf("the refusal reads %v, and it does not name %s missing", err, want)
			}
		})
	}
	t.Run("the base's run holds no owed-deferred row", func(t *testing.T) {
		t.Parallel()
		base := measuredHead()
		for _, size := range benchSizes {
			delete(base, benchRef{docsBench, "owed-deferred"}.key(size))
		}
		var printed strings.Builder
		if err := bench(&printed, "acceptance", benchJob(t, "acceptance", map[string]map[string]map[string]float64{"head": measuredHead(), "base": base})); err != nil {
			t.Fatalf("a base without the head's deferral failed the run: %v\n%s", err, printed.String())
		}
		if strings.Contains(printed.String(), "missing") {
			t.Fatalf("the reading asked the base for a row its run does not hold:\n%s", printed.String())
		}
	})
}

// An acceptance run's base is held to no bound, but a row the bounds read or a later pass it makes
// that its reading does not hold is a missing figure, which fails the run as a missing head row
// does; the owed-deferred row, which the head alone makes, is not asked of it. A baseline run's
// base is posted as it is, and what it lacks is printed.
func TestAMissingBaseRowFailsAnAcceptanceRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		missing benchRef
	}{
		{"a bounded row", benchRef{docsBench, "warm"}},
		{"a cold arm of a route row", benchRef{routeBench, "load"}},
		{"a later pass", benchRef{docsBench, "settle/cold"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base := measuredHead()
			delete(base, row.missing.key("100KiB"))
			trees := map[string]map[string]map[string]float64{"head": measuredHead(), "base": base}
			var printed strings.Builder
			err := bench(&printed, "acceptance", benchJob(t, "acceptance", trees))
			if err == nil {
				t.Fatalf("an acceptance run whose base lacks %s passed:\n%s", row.missing.key("100KiB"), printed.String())
			}
			if !strings.Contains(err.Error(), "the base tree's posting is short") || !strings.Contains(err.Error(), row.missing.key("100KiB")) {
				t.Fatalf("the refusal reads %v, and it does not name the base's missing %s", err, row.missing.key("100KiB"))
			}
			printed.Reset()
			if err := bench(&printed, "baseline", benchJob(t, "baseline", trees)); err != nil {
				t.Fatalf("a baseline run whose base lacks %s failed: %v\n%s", row.missing.key("100KiB"), err, printed.String())
			}
			if !strings.Contains(printed.String(), "the base tree's posting is short, which it is not held to") {
				t.Fatalf("the baseline reading did not print what its base lacks:\n%s", printed.String())
			}
		})
	}
}

func TestTheRouteColdRowsSubtractTheirOwnArms(t *testing.T) {
	t.Parallel()
	head := measuredHead()
	for _, size := range benchSizes {
		for _, arm := range []string{"load", "render", "cold-anchored-load", "cold-anchored-render"} {
			if _, held := head[benchRef{routeBench, arm}.key(size)]; !held {
				t.Fatalf("the rows job.sh measures hold no route %s row at %s", arm, size)
			}
			// The docs arms allocate more than any route row, so a route row less them would
			// read below zero.
			head[benchRef{docsBench, arm}.key(size)][bytesPerOp] = 10000
		}
	}
	readings, err := boundsOf(head, boundTargets)
	if err != nil {
		t.Fatalf("the bounds of the measured head: %v", err)
	}
	for _, reading := range readings {
		if reading.Target.Bench != routeBench || len(reading.Target.Subtract) == 0 {
			continue
		}
		if want := head[reading.Target.key(reading.Size)][bytesPerOp] / 2; reading.Taken != want {
			t.Fatalf("%s at %s took %v bytes off, want its own route arms' %v", reading.Target.Row, reading.Size, reading.Taken, want)
		}
	}
	for _, size := range benchSizes {
		for _, arm := range []string{"load", "render", "cold-anchored-load", "cold-anchored-render"} {
			missing := benchRef{routeBench, arm}.key(size)
			head := measuredHead()
			delete(head, missing)
			printed, err := judged(t, head)
			if err == nil {
				t.Fatalf("a head lacking its route cold arm %s passed:\n%s", missing, printed)
			}
			if !strings.Contains(err.Error(), "missing") || !strings.Contains(err.Error(), missing) {
				t.Fatalf("the refusal reads %v, want the missing route cold arm %s", err, missing)
			}
		}
	}
}

func TestTheBaseTreesColdDifferencesArePrinted(t *testing.T) {
	t.Parallel()
	base := measuredHead()
	base[benchRef{docsBench, "cold"}.key("100KiB")][bytesPerOp] = 1234
	base[benchRef{docsBench, "warm"}.key("100KiB")]["compact-B/op"] = 4321
	var printed strings.Builder
	if err := bench(&printed, "acceptance", benchJob(t, "acceptance", map[string]map[string]map[string]float64{"head": measuredHead(), "base": base})); err != nil {
		t.Fatalf("the run failed: %v\n%s", err, printed.String())
	}
	// The base's cold row allocated 1,234 bytes and its arms 500: its difference is 734.
	line := strings.Join(strings.Fields(docsBench+"/cold 100KiB 1234 500 734"), " ")
	if !strings.Contains(strings.Join(strings.Fields(printed.String()), " "), line) {
		t.Fatalf("the reading printed no line %q of the base's cold difference:\n%s", line, printed.String())
	}
	if !strings.Contains(printed.String(), "4321") {
		t.Fatalf("the reading printed no compact-B/op of the base's warm row:\n%s", printed.String())
	}
}
