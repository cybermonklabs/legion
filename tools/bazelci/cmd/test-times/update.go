package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// rowChange is one row update rewrote or added: the row before (nil where the target had none),
// the row after, and how many runs measured it.
type rowChange struct {
	label   string
	before  *row
	after   *row
	samples int
}

// runUpdate refreshes the rows of an existing table from passed merge-group runs, which run the
// queue's heads under the load a leg really carries: test-times update --runs <ids> --artifacts
// <dir>. Each target a run executed has one sample from that run, the largest sum of its executed
// attempts over its shards (readRun). Its measurement is the nearest-rank --percentile (90 by
// default) of its samples. A row whose seconds differ from that by more than --tolerance of the
// row's own seconds (a quarter by default) takes it, as does a target with no row; every other row,
// the head, the runs and the limits stay as they are. A row of 0 s therefore takes any nonzero
// measurement. A target no run executed gets a row from the stored executions the runs read from
// the cache, each counted once, where it has no row or only one the cache gave (updateTable).
func runUpdate(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("test-times update", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var runs runIDs
	flags.Var(&runs, "runs", "passed merge-group runs whose executed test times refresh the rows")
	artifacts := flags.String("artifacts", "", "directory containing each run's run.json and its ci-targets and bazel-bep-* artifacts")
	percentile := flags.Float64("percentile", 90, "nearest-rank percentile of a target's per-run executed seconds that its row takes")
	tolerance := flags.Float64("tolerance", 0.25, "rewrite a row whose seconds differ from that percentile by more than this share of the row's own seconds")
	root := flags.String("root", defaultRoot(), "checkout root")
	in := flags.String("table", "", "table to refresh (default .github/ci/test-times.json in --root)")
	measuredPath := flags.String("measured", "", "a table an earlier update wrote, whose rows replace the table's where their latest run is newer")
	out := flags.String("out", "", "output file (default: the table it refreshes)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || len(runs) == 0 || *artifacts == "" {
		fmt.Fprint(stderr, "test-times update: requires --runs and --artifacts\n"+usage)
		return 2
	}
	if !(*percentile > 0 && *percentile <= 100) || !(*tolerance >= 0) {
		fmt.Fprint(stderr, "test-times update: --percentile must be above 0 and at most 100, and --tolerance at least 0\n")
		return 2
	}
	source := fromWorkingDirectory(*in)
	if source == "" {
		source = filepath.Join(*root, ".github", "ci", "test-times.json")
	}
	target := fromWorkingDirectory(*out)
	if target == "" {
		target = source
	}
	t, err := readTable(source)
	if err == nil && *measuredPath != "" {
		var measured *table
		if measured, err = readTable(fromWorkingDirectory(*measuredPath)); err == nil {
			mergeMeasured(t, measured)
		}
	}
	if err == nil {
		var changes []rowChange
		changes, err = updateTable(t, runs, fromWorkingDirectory(*artifacts), *percentile, *tolerance, stderr)
		if err == nil {
			var data []byte
			if data, err = marshalTable(t); err == nil {
				err = os.WriteFile(target, data, 0o644)
			}
			if err == nil {
				report(stdout, changes, len(runs), *percentile, *tolerance, target)
				return 0
			}
		}
	}
	fmt.Fprintln(stderr, "test-times update:", err)
	return 1
}

// mergeMeasured takes into t each row of measured, a table an earlier update wrote, that replaces
// t's row of its label (replaces) or whose label t holds no row of, with the heads of the runs that
// row names. Everything else, the head, the runs, the limits and every other row, stays t's: the
// refresh starts from the committed table, so a limit or a row edited there since reaches the table
// it writes, and from the newest table it wrote, so a row no run measured since keeps its
// measurement.
func mergeMeasured(t, measured *table) {
	if t.SupplementalHeads == nil {
		t.SupplementalHeads = map[string]string{}
	}
	own := tableRunSet(t)
	measuredOwn := tableRunSet(measured)
	for label, r := range measured.Targets {
		if before := t.Targets[label]; before != nil && !replaces(before, r) {
			continue
		}
		t.Targets[label] = r
		// A run's head: measured's supplemental head of it, or measured's head where the run is one
		// of measured's own runs. A run of t's own needs none, since t's head is its head.
		for _, id := range r.UncachedRuns {
			if own[id] {
				continue
			}
			if head, ok := measured.SupplementalHeads[id]; ok {
				t.SupplementalHeads[id] = head
			} else if measuredOwn[id] {
				t.SupplementalHeads[id] = measured.Head
			}
		}
	}
}

// replaces says whether row r, of an earlier table, replaces row before: a row measured from
// executed attempts outranks one the cache gave, whatever their runs, as updateTable never lets a
// cache-given row replace an executed one; between two rows of one kind, the one whose latest run is
// newer.
func replaces(before, r *row) bool {
	if before.FromCache != r.FromCache {
		return before.FromCache
	}
	return runLess(latestRun(before), latestRun(r))
}

// tableRunSet is the runs a table's head is the head of: its pack, ordinary and pair runs.
func tableRunSet(t *table) map[string]bool {
	runs := map[string]bool{}
	for _, list := range [][]string{t.Runs.Pack, t.Runs.Ordinary, t.Runs.Pair} {
		for _, id := range list {
			runs[id] = true
		}
	}
	return runs
}

// latestRun is the newest run a row names, "" where it names none.
func latestRun(r *row) string {
	latest := ""
	for _, id := range r.UncachedRuns {
		if latest == "" || runLess(latest, id) {
			latest = id
		}
	}
	return latest
}

// readTable reads a table to refresh, refusing a key the table type does not hold, since writing
// the table back would drop it.
func readTable(path string) (*table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var t table
	if err := decoder.Decode(&t); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if t.Targets == nil {
		return nil, fmt.Errorf("%s holds no targets", path)
	}
	return &t, nil
}

// updateTable applies the runs' measurements to t (runUpdate) and returns the rows it rewrote or
// added. A target the runs executed is measured by its executed samples alone, and they replace a
// row the cache gave, within the tolerance or not. A target none of them executed, which has no
// row or one the cache gave, is measured by the executions that stored the results the runs took
// from the cache: each stored execution counts once, however many runs read it (stored's key), and
// its row says FromCache and names the earliest run that read each one: the runs are read oldest
// first, whatever order --runs names them in, so the table does not depend on that order. A
// rewritten row names the runs that measured it and keeps its cores unless one of them sampled
// some, when it takes the latest run's, as buildTable does. Each run a row now names goes into
// supplemental_heads with its head, and a supplemental head that neither a row nor the table's runs
// name is dropped. Only a passed merge-group run is read: a failed run's tests may have stopped at
// their failure or their timeout.
func updateTable(t *table, ids []string, artifacts string, percentile, tolerance float64, warn io.Writer) ([]rowChange, error) {
	type measured struct {
		samples  []float64
		runs     []string
		cores    float64
		coresRun string
		// keys holds each stored execution's identity, so that it counts once.
		keys map[string]bool
	}
	heads := map[string]string{}
	executedBy, storedBy := map[string]*measured{}, map[string]*measured{}
	entry := func(by map[string]*measured, label string) *measured {
		if by[label] == nil {
			by[label] = &measured{keys: map[string]bool{}}
		}
		return by[label]
	}
	ordered := slices.Clone(ids)
	slices.SortStableFunc(ordered, func(a, b string) int {
		switch {
		case runLess(a, b):
			return -1
		case runLess(b, a):
			return 1
		}
		return 0
	})
	for _, id := range ordered {
		if _, ok := heads[id]; ok {
			return nil, fmt.Errorf("run %s is named twice", id)
		}
		r, err := readRun(artifacts, id, "merge_group", warn)
		if err != nil {
			return nil, err
		}
		if r.info.Conclusion != "success" {
			return nil, fmt.Errorf("run %s concluded %q: only a passed run refreshes rows, since a failed run's tests may have stopped at their failure or their timeout", id, r.info.Conclusion)
		}
		heads[id] = r.info.HeadSHA
		for label, s := range r.samples {
			m := entry(executedBy, label)
			m.samples = append(m.samples, s.pack)
			m.runs = append(m.runs, id)
			if s.cores > 0 && (m.coresRun == "" || runLess(m.coresRun, id)) {
				m.cores, m.coresRun = s.cores, id
			}
		}
		for label, s := range r.stored {
			if m := entry(storedBy, label); !m.keys[s.key] {
				m.keys[s.key] = true
				m.samples = append(m.samples, s.seconds)
				m.runs = append(m.runs, id)
			}
		}
	}
	if len(executedBy) == 0 && len(storedBy) == 0 {
		return nil, fmt.Errorf("the runs executed no tests and took none from the cache; their measurements are unavailable")
	}
	if t.SupplementalHeads == nil {
		t.SupplementalHeads = map[string]string{}
	}
	var changes []rowChange
	apply := func(label string, m *measured, fromCache bool) {
		seconds := math.Round(nearestRank(m.samples, percentile)*10) / 10
		before := t.Targets[label]
		if before != nil && before.FromCache == fromCache &&
			math.Abs(seconds-before.UncachedSeconds) <= tolerance*before.UncachedSeconds+1e-9 {
			return
		}
		after := &row{UncachedSeconds: seconds, UncachedRuns: sortedRuns(m.runs), FromCache: fromCache}
		if before != nil {
			after.Cores = before.Cores
		}
		if m.cores > 0 {
			after.Cores = new(math.Round(m.cores*100) / 100)
		}
		t.Targets[label] = after
		for _, id := range after.UncachedRuns {
			t.SupplementalHeads[id] = heads[id]
		}
		changes = append(changes, rowChange{label: label, before: before, after: after, samples: len(m.samples)})
	}
	for label, m := range executedBy {
		apply(label, m, false)
	}
	for label, m := range storedBy {
		if before := t.Targets[label]; executedBy[label] == nil && (before == nil || before.FromCache) {
			apply(label, m, true)
		}
	}
	// A supplemental head stays while a row or the table's runs (pack, ordinary and pair) name its
	// run: those say where each row and limit came from, and the heads of runs neither names any
	// more are a list that only grows.
	named := tableRunSet(t)
	for _, r := range t.Targets {
		for _, id := range r.UncachedRuns {
			named[id] = true
		}
	}
	for id := range t.SupplementalHeads {
		if !named[id] {
			delete(t.SupplementalHeads, id)
		}
	}
	slices.SortFunc(changes, func(a, b rowChange) int { return strings.Compare(a.label, b.label) })
	return changes, nil
}

// nearestRank is the nearest-rank percentile of values: the smallest value at or above which lie
// percentile percent of them.
func nearestRank(values []float64, percentile float64) float64 {
	ordered := slices.Clone(values)
	slices.Sort(ordered)
	return ordered[max(int(math.Ceil(percentile/100*float64(len(ordered))))-1, 0)]
}

func report(w io.Writer, changes []rowChange, runs int, percentile, tolerance float64, target string) {
	added, cached := 0, 0
	for _, c := range changes {
		what := fmt.Sprintf("%d runs", c.samples)
		if c.after.FromCache {
			cached++
			what = fmt.Sprintf("%d stored executions the runs took from the cache", c.samples)
		}
		if c.before == nil {
			added++
			fmt.Fprintf(w, "test-times: %s: added at %g s (%s)\n", c.label, c.after.UncachedSeconds, what)
		} else {
			fmt.Fprintf(w, "test-times: %s: %g s -> %g s (%s)\n", c.label, c.before.UncachedSeconds, c.after.UncachedSeconds, what)
		}
	}
	fmt.Fprintf(w, "test-times: %d rows rewritten and %d added from %d runs (%d of them from the cache), at the %gth percentile beyond %g of a row; wrote %s\n",
		len(changes)-added, added, runs, cached, percentile, tolerance, target)
}
