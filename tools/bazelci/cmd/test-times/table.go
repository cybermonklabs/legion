package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// table is .github/ci/test-times.json. head and runs name the runs `table` measured;
// supplemental_heads names each later run `supplement` folded rows from, with its head.
type table struct {
	Head              string            `json:"head"`
	Runs              tableRuns         `json:"runs"`
	SupplementalHeads map[string]string `json:"supplemental_heads,omitempty"`
	Targets           map[string]*row   `json:"targets"`
	Limits            map[string]*limit `json:"limits"`
}

type tableRuns struct {
	Pack     []string `json:"pack"`
	Ordinary []string `json:"ordinary"`
	Pair     []string `json:"pair"`
}

// row is a target's measurement: the largest uncached seconds of a pack run (or of the runs
// `supplement` folded in), and, where such a run's leg kept process samples, the cores the latest
// of them measured it holding (the selector reserves at least that many for it when it packs legs).
type row struct {
	UncachedSeconds float64  `json:"uncached_seconds"`
	UncachedRuns    []string `json:"uncached_runs"`
	Cores           *float64 `json:"cores,omitempty"`
}

type limit struct {
	OrdinaryMinutes *int `json:"ordinary_minutes"`
	PairMinutes     *int `json:"pair_minutes"`
	SetupMinutes    *int `json:"setup_minutes"`
}

type options struct {
	pack, ordinary, pair []string
	artifacts, popFile   string
}

// packed is a target's measurement across runs: its largest sample, the cores of the latest run
// that measured any, and the runs that executed it.
type packed struct {
	seconds  float64
	cores    float64
	coresRun string
	runs     []string
}

// addSamples folds run id's samples into pack.
func addSamples(pack map[string]*packed, id string, samples map[string]*sample) {
	for label, sample := range samples {
		p := pack[label]
		if p == nil {
			p = &packed{}
			pack[label] = p
		}
		p.seconds = max(p.seconds, sample.pack)
		// The latest run's cores, not the largest: a maximum over runs only ever grows, and a
		// test that reserves more than it uses takes a leg from the tests that would have run
		// beside it. The seconds stay the largest: a leg must hold its tests' slowest run.
		if sample.cores > 0 && (p.coresRun == "" || runLess(p.coresRun, id)) {
			p.cores, p.coresRun = sample.cores, id
		}
		p.runs = append(p.runs, id)
	}
}

// row is the target's table row: its largest sample, rounded to 0.1 s, its runs in order, and
// its cores, rounded to 0.01, where a run measured them.
func (p *packed) row() *row {
	r := &row{UncachedSeconds: math.Round(p.seconds*10) / 10, UncachedRuns: sortedRuns(p.runs)}
	if p.cores > 0 {
		r.Cores = new(math.Round(p.cores*100) / 100)
	}
	return r
}

func runTable(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("test-times table", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var pack, ordinary, pair runIDs
	flags.Var(&pack, "pack-runs", "fresh named-job dispatches at one head; executed test times pack the legs")
	flags.Var(&ordinary, "ordinary-runs", "named-job dispatches whose successful legs set ordinary limits")
	flags.Var(&pair, "pair-runs", "named-job dispatches whose successful legs set scheduled pair limits")
	artifacts := flags.String("artifacts", "", "directory containing each run's run.json, jobs.json and BEP artifacts")
	population := flags.String("population", "", "labels expected in the measured population, one per line")
	root := flags.String("root", defaultRoot(), "checkout root")
	out := flags.String("out", "", "output file (default .github/ci/test-times.json in --root)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || len(pack) == 0 || *artifacts == "" {
		fmt.Fprint(stderr, "test-times table: requires --pack-runs and --artifacts\n"+usage)
		return 2
	}
	target := tablePath(*root, *out)
	t, err := buildTable(options{pack: pack, ordinary: ordinary, pair: pair, artifacts: fromWorkingDirectory(*artifacts), popFile: fromWorkingDirectory(*population)}, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "test-times table:", err)
		return 1
	}
	data, err := marshalTable(t)
	if err == nil {
		err = os.WriteFile(target, data, 0o644)
	}
	if err != nil {
		fmt.Fprintln(stderr, "test-times table:", err)
		return 1
	}
	fmt.Fprintf(stdout, "test-times: %d measured targets at %s; wrote %s\n", len(t.Targets), t.Head, target)
	for _, family := range families {
		l := t.Limits[family]
		fmt.Fprintf(stdout, "test-times: %s: ordinary %s, pair %s, setup %s minutes\n", family, minutes(l.OrdinaryMinutes), minutes(l.PairMinutes), minutes(l.SetupMinutes))
	}
	return 0
}

// tablePath is --out, or .github/ci/test-times.json in the checkout root.
func tablePath(root, out string) string {
	if target := fromWorkingDirectory(out); target != "" {
		return target
	}
	return filepath.Join(root, ".github", "ci", "test-times.json")
}

func runSupplement(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("test-times supplement", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var runs runIDs
	flags.Var(&runs, "runs", "CI runs of any event and head whose executed test times replace their targets' rows")
	artifacts := flags.String("artifacts", "", "directory containing each run's run.json, ci-targets and BEP artifacts")
	root := flags.String("root", defaultRoot(), "checkout root")
	out := flags.String("out", "", "table to read and rewrite (default .github/ci/test-times.json in --root)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || len(runs) == 0 || *artifacts == "" {
		fmt.Fprint(stderr, "test-times supplement: requires --runs and --artifacts\n"+usage)
		return 2
	}
	target := tablePath(*root, *out)
	t, err := readTable(target)
	var s *supplemented
	if err == nil {
		s, err = supplementTable(t, runs, fromWorkingDirectory(*artifacts), stderr)
	}
	var data []byte
	if err == nil {
		data, err = marshalTable(t)
	}
	if err == nil {
		err = os.WriteFile(target, data, 0o644)
	}
	if err != nil {
		fmt.Fprintln(stderr, "test-times supplement:", err)
		return 1
	}
	for _, r := range s.runs {
		fmt.Fprintf(stdout, "test-times: run %d (%s at %s) executed %d target(s)\n", r.info.ID, r.info.Event, r.info.HeadSHA, len(r.samples))
	}
	fmt.Fprintf(stdout, "test-times: %d row(s) replaced, %d added, %d kept unchanged; wrote %s\n", s.replaced, s.added, s.kept, target)
	return 0
}

// readTable reads a table. A key the table does not know is refused, since a rewrite would drop it.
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

// supplemented is what supplementTable did: the rows it replaced, added and kept, and each run it
// read, in the order given.
type supplemented struct {
	replaced, added, kept int
	runs                  []*runRead
}

// supplementTable folds runs of any event and head into t (readPartialRun): each target they
// executed gets the row of its largest sample across them, with the cores of the latest of them
// that measured any, and each run joins supplemental_heads with its head. Rows of targets no run
// executed, head, runs and limits stay as they were.
func supplementTable(t *table, ids []string, artifacts string, warn io.Writer) (*supplemented, error) {
	s := &supplemented{}
	measured := map[string]*packed{}
	for _, id := range ids {
		r, err := readPartialRun(artifacts, id, warn)
		if err != nil {
			return nil, err
		}
		s.runs = append(s.runs, r)
		addSamples(measured, id, r.samples)
	}
	for label, p := range measured {
		if t.Targets[label] == nil {
			s.added++
		} else {
			s.replaced++
		}
		t.Targets[label] = p.row()
	}
	s.kept = len(t.Targets) - s.replaced - s.added
	if t.SupplementalHeads == nil {
		t.SupplementalHeads = map[string]string{}
	}
	for _, r := range s.runs {
		t.SupplementalHeads[strconv.FormatInt(r.info.ID, 10)] = r.info.HeadSHA
	}
	return s, nil
}

// marshalTable follows the repository's Biome JSON style: two-space indentation,
// with string arrays on one line when they fit within the 100-column limit.
func marshalTable(t *table) ([]byte, error) {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	var out strings.Builder
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasSuffix(line, ": [") {
			end := i + 1
			for end < len(lines) && strings.TrimSpace(lines[end]) != "]" && strings.TrimSpace(lines[end]) != "]," {
				end++
			}
			if end < len(lines) {
				values := make([]string, 0, end-i-1)
				for _, value := range lines[i+1 : end] {
					values = append(values, strings.TrimSuffix(strings.TrimSpace(value), ","))
				}
				closing := strings.TrimSpace(lines[end])
				inline := line + strings.Join(values, ", ") + closing
				if len(inline) <= 100 {
					line = inline
					i = end
				}
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return []byte(out.String()), nil
}

func minutes(value *int) string {
	if value == nil {
		return "pending"
	}
	return fmt.Sprint(*value)
}

func buildTable(o options, warn io.Writer) (*table, error) {
	named := map[string]string{}
	for _, list := range []struct {
		name string
		ids  []string
	}{{"--pack-runs", o.pack}, {"--ordinary-runs", o.ordinary}, {"--pair-runs", o.pair}} {
		for _, id := range list.ids {
			if other, ok := named[id]; ok {
				if other == "--pack-runs" && list.name == "--pair-runs" {
					continue
				}
				return nil, fmt.Errorf("run %s is in %s and in %s", id, other, list.name)
			}
			named[id] = list.name
		}
	}
	pack := map[string]*packed{}
	reached := map[string]bool{}
	head := ""
	for _, id := range o.pack {
		r, err := readRun(o.artifacts, id, "workflow_dispatch", warn)
		if err != nil {
			return nil, err
		}
		if head != "" && r.info.HeadSHA != head {
			return nil, fmt.Errorf("pack run %s tested %s and an earlier pack run %s: the pack runs measure one candidate head", id, r.info.HeadSHA, head)
		}
		head = r.info.HeadSHA
		for label := range r.reached {
			reached[label] = true
		}
		addSamples(pack, id, r.samples)
	}
	if len(pack) == 0 {
		return nil, fmt.Errorf("the pack runs executed no tests; their measurements are unavailable")
	}
	if o.popFile != "" {
		population, err := readLabels(o.popFile)
		if err != nil {
			return nil, err
		}
		if len(population) == 0 {
			return nil, fmt.Errorf("%s holds no test labels", o.popFile)
		}
		var extra []string
		for label := range pack {
			if !population[label] {
				extra = append(extra, label)
			}
		}
		if len(extra) > 0 {
			return nil, fmt.Errorf("the pack runs executed %s, which the population does not hold", sample10(extra))
		}
		for label := range population {
			reached[label] = true
		}
	}
	var unmeasured []string
	for label := range reached {
		if pack[label] == nil {
			unmeasured = append(unmeasured, label)
		}
	}
	if len(unmeasured) > 0 {
		fmt.Fprintf(warn, "test-times: %d targets have no executed measurement and use the selector's default: %s\n", len(unmeasured), sample10(unmeasured))
	}
	t := &table{Head: head, Runs: tableRuns{Pack: nonNil(o.pack), Ordinary: nonNil(o.ordinary), Pair: nonNil(o.pair)}, Targets: map[string]*row{}, Limits: map[string]*limit{}}
	for label, p := range pack {
		t.Targets[label] = p.row()
	}
	ordinaryLongest, setup, err := legTimes(o.artifacts, o.ordinary)
	if err != nil {
		return nil, err
	}
	pairLongest, _, err := legTimes(o.artifacts, o.pair)
	if err != nil {
		return nil, err
	}
	for _, family := range families {
		l := &limit{}
		if seconds, ok := ordinaryLongest[family]; ok {
			l.OrdinaryMinutes = new(limitMinutes(seconds))
		}
		if seconds, ok := pairLongest[family]; ok {
			l.PairMinutes = new(limitMinutes(seconds))
		}
		if seconds, ok := setup[family]; ok {
			l.SetupMinutes = new(int(math.Ceil(seconds / 60)))
		}
		t.Limits[family] = l
	}
	return t, nil
}

func nonNil[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}
func sortedRuns(ids []string) []string {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	sort.Slice(ids, func(i, j int) bool { return runLess(ids[i], ids[j]) })
	return nonNil(ids)
}
func runLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}
func sample10(labels []string) string {
	slices.Sort(labels)
	if len(labels) <= 10 {
		return strings.Join(labels, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(labels[:10], ", "), len(labels)-10)
}
func readLabels(path string) (map[string]bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	labels := map[string]bool{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			labels[line] = true
		}
	}
	return labels, scanner.Err()
}
