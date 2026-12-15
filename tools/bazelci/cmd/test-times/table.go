package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
)

// table is the test-times artifact. runs names the runs this write read, and runs.read every run
// recent writes read; each row names the runs its value was kept from and holds its recent
// samples, and each family's limits the runs that bound them, so a later write that does not read
// those runs keeps them.
type table struct {
	Runs    tableRuns         `json:"runs"`
	Targets map[string]*row   `json:"targets"`
	Limits  map[string]*limit `json:"limits"`
}

type tableRuns struct {
	Group      []string `json:"group"`
	Fresh      []string `json:"fresh"`
	Ordinary   []string `json:"ordinary"`
	Pair       []string `json:"pair"`
	Unmeasured []string `json:"unmeasured"`
	// Read is the readKeep newest of the group, fresh and unmeasured runs this write and earlier
	// ones read: a later write reads the runs it does not hold, whatever order they ended in.
	Read []string `json:"read"`
}

// readKeep is how many run ids runs.read keeps. A write reads only runs that started within 12 hours
// before the newest run the table read (test-times.sh, LOOKBACK_SECONDS), far fewer than readKeep,
// so every run a write can still read is held. A run read twice all the same changes no row: its
// sample replaces its own.
const readKeep = 500

type row struct {
	UncachedSeconds float64  `json:"uncached_seconds"`
	LeadSeconds     *float64 `json:"lead_seconds,omitempty"`
	UncachedRuns    []string `json:"uncached_runs"`
	// Samples are the row's window newest samples by run, oldest first: the row is their median, so
	// a later write adds its samples to them.
	Samples []rowSample `json:"samples"`
}

// rowSample is a sample as the table keeps it: Lead is absent where the sample has none.
type rowSample struct {
	Run     string   `json:"run"`
	Seconds float64  `json:"seconds"`
	Lead    *float64 `json:"lead,omitempty"`
}

// limit is a family's leg limits. ordinary_runs are the --ordinary-runs with a successful leg of
// the family, which bound ordinary_minutes and setup_minutes; pair_runs the --pair-runs that
// bound pair_minutes.
type limit struct {
	OrdinaryMinutes *int     `json:"ordinary_minutes"`
	PairMinutes     *int     `json:"pair_minutes"`
	SetupMinutes    *int     `json:"setup_minutes"`
	OrdinaryRuns    []string `json:"ordinary_runs"`
	PairRuns        []string `json:"pair_runs"`
}

type options struct {
	group, fresh, ordinary, pair, unmeasured []string
	artifacts, popFile                       string
	// previous is the table already at the output path, or nil where there is none.
	previous *table
}

func runTable(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("test-times table", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var group, fresh, ordinary, pair, unmeasured runIDs
	flags.Var(&group, "group-runs", "completed merge-group runs, train dispatches and scheduled runs of ci.yaml; the median of their executed test times packs the legs")
	flags.Var(&fresh, "fresh-runs", "full named-job dispatches whose legs ran every test; they measure a test fewer than 3 group runs executed")
	flags.Var(&ordinary, "ordinary-runs", "named-job dispatches whose successful legs set ordinary limits")
	flags.Var(&pair, "pair-runs", "named-job dispatches and scheduled runs whose successful legs, and legs cut at the pair limit, set scheduled pair limits")
	flags.Var(&unmeasured, "unmeasured-runs", "group runs read that kept no build events; they are recorded as read and measure nothing")
	artifacts := flags.String("artifacts", "", "directory containing each run's run.json, jobs.json and BEP artifacts")
	population := flags.String("population", "", "labels expected in the measured population, one per line")
	out := flags.String("out", "", "the table: read where it exists, then rewritten")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || len(group)+len(fresh)+len(pair)+len(unmeasured) == 0 || *artifacts == "" || *out == "" {
		fmt.Fprint(stderr, "test-times table: requires --group-runs, --fresh-runs, --pair-runs or --unmeasured-runs, --artifacts and --out\n"+usage)
		return 2
	}
	target := fromWorkingDirectory(*out)
	previous, err := readTable(target)
	if err != nil {
		fmt.Fprintln(stderr, "test-times table:", err)
		return 1
	}
	t, err := buildTable(options{group: group, fresh: fresh, ordinary: ordinary, pair: pair, unmeasured: unmeasured, artifacts: fromWorkingDirectory(*artifacts), popFile: fromWorkingDirectory(*population), previous: previous}, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "test-times table:", err)
		return 1
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err == nil {
		err = os.WriteFile(target, append(data, '\n'), 0o644)
	}
	if err != nil {
		fmt.Fprintln(stderr, "test-times table:", err)
		return 1
	}
	fmt.Fprintf(stdout, "test-times: %d rows after %d group and %d fresh runs; wrote %s\n", len(t.Targets), len(group), len(fresh), target)
	for _, family := range families {
		l := t.Limits[family]
		fmt.Fprintf(stdout, "test-times: %s: ordinary %s, pair %s, setup %s minutes\n", family, minutes(l.OrdinaryMinutes), minutes(l.PairMinutes), minutes(l.SetupMinutes))
	}
	return 0
}

// readTable reads the table at path, or returns nil where there is none. A field the writer does
// not write refuses: the rewrite would drop it.
func readTable(path string) (*table, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var t table
	if err := decoder.Decode(&t); err != nil {
		return nil, fmt.Errorf("%s: %w: the table holds only what this writer writes, so a rewrite keeps all of it", path, err)
	}
	return &t, nil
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
	}{{"--group-runs", o.group}, {"--fresh-runs", o.fresh}, {"--unmeasured-runs", o.unmeasured}, {"--ordinary-runs", o.ordinary}, {"--pair-runs", o.pair}} {
		for _, id := range list.ids {
			if other, ok := named[id]; ok {
				if (other == "--group-runs" || other == "--fresh-runs" || other == "--unmeasured-runs") && list.name == "--pair-runs" {
					continue
				}
				return nil, fmt.Errorf("run %s is in %s and in %s", id, other, list.name)
			}
			named[id] = list.name
		}
	}
	reached := map[string]bool{}
	samples, err := readRuns(o.artifacts, o.group, reached, groupEvents...)
	if err != nil {
		return nil, err
	}
	fresh, err := readRuns(o.artifacts, o.fresh, reached, "workflow_dispatch")
	if err != nil {
		return nil, err
	}
	// A fresh run's legs hold hundreds of uncached tests, so an attempt's start there includes its
	// wait for one of Bazel's action slots, not only its build: a fresh run gives no lead.
	for label, runs := range fresh {
		if len(samples[label]) >= minRuns {
			continue
		}
		for _, s := range runs {
			s.lead, s.hasLead = 0, false
			samples[label] = append(samples[label], s)
		}
	}
	// Runs whose every test the cache answered measure nothing: over an earlier table that leaves
	// it as it was, but a first table needs a measurement.
	if len(samples) == 0 && o.previous == nil {
		return nil, fmt.Errorf("the group and fresh runs executed no tests; their measurements are unavailable")
	}
	var population map[string]bool
	if o.popFile != "" {
		population, err = readLabels(o.popFile)
		if err != nil {
			return nil, err
		}
		if len(population) == 0 {
			return nil, fmt.Errorf("%s holds no test labels", o.popFile)
		}
		var extra []string
		for label := range samples {
			if !population[label] {
				extra = append(extra, label)
			}
		}
		if len(extra) > 0 {
			return nil, fmt.Errorf("the group and fresh runs executed %s, which the population does not hold", sample10(extra))
		}
		for label := range population {
			reached[label] = true
		}
	}
	// A test the runs executed adds their samples to its earlier row's, and its row is the median of
	// its window newest samples by run, not the last run's alone, which one slow runner would set,
	// and whatever order the runs were read in: a run read late enters only where it is among the
	// newest, and a run read again replaces its own earlier sample.
	for label, fresh := range samples {
		var earlier []rowSample
		if o.previous != nil && o.previous.Targets[label] != nil {
			earlier = o.previous.Targets[label].Samples
		}
		samples[label] = newest(fresh, earlier)
	}
	var read []string
	if o.previous != nil {
		read = o.previous.Runs.Read
	}
	read = sortedRuns(slices.Concat(read, o.group, o.fresh, o.unmeasured))
	t := &table{Runs: tableRuns{Group: nonNil(o.group), Fresh: nonNil(o.fresh), Ordinary: nonNil(o.ordinary), Pair: nonNil(o.pair), Unmeasured: nonNil(o.unmeasured), Read: read[len(read)-min(len(read), readKeep):]}, Targets: map[string]*row{}, Limits: map[string]*limit{}}
	var few []string
	for _, label := range slices.Sorted(maps.Keys(samples)) {
		r := medianRow(label, samples[label], warn)
		if len(r.UncachedRuns) < minRuns {
			few = append(few, label)
		}
		t.Targets[label] = r
	}
	if len(few) > 0 {
		fmt.Fprintf(warn, "test-times: %d targets have fewer than %d kept runs: %s\n", len(few), minRuns, sample10(few))
	}
	// A row the runs did not measure keeps its value and its runs: a test the cache answered in
	// every run has not changed since it was measured. With a population, an earlier row whose test
	// it does not hold is dropped and named.
	if o.previous != nil {
		var kept, dropped []string
		for label, r := range o.previous.Targets {
			switch {
			case t.Targets[label] != nil:
			case population != nil && !population[label]:
				dropped = append(dropped, label)
			default:
				t.Targets[label] = r
				kept = append(kept, label)
			}
		}
		if len(kept) > 0 {
			fmt.Fprintf(warn, "test-times: %d earlier rows the runs did not measure are kept as they were\n", len(kept))
		}
		if len(dropped) > 0 {
			fmt.Fprintf(warn, "test-times: %d earlier rows are dropped, as the population does not hold their tests: %s\n", len(dropped), sample10(dropped))
		}
	}
	var unmeasured []string
	for label := range reached {
		if t.Targets[label] == nil {
			unmeasured = append(unmeasured, label)
		}
	}
	if len(unmeasured) > 0 {
		fmt.Fprintf(warn, "test-times: %d targets have no executed measurement and use the selector's default: %s\n", len(unmeasured), sample10(unmeasured))
	}
	ordinaryLongest, setup, ordinaryRuns, err := legTimes(o.artifacts, o.ordinary, nil, warn, "workflow_dispatch")
	if err != nil {
		return nil, err
	}
	// A pair leg cut at the family's pair limit bounds it as a successful leg would, so a limit
	// that cuts the daily run's legs rises with them.
	cutAt := map[string]int{}
	if o.previous != nil {
		for family, l := range o.previous.Limits {
			if l != nil && l.PairMinutes != nil {
				cutAt[family] = *l.PairMinutes
			}
		}
	}
	pairLongest, _, pairRuns, err := legTimes(o.artifacts, o.pair, cutAt, warn, pairEvents...)
	if err != nil {
		return nil, err
	}
	// A family the runs do not bound keeps its earlier limits and their runs.
	for _, family := range families {
		l := &limit{}
		if o.previous != nil && o.previous.Limits[family] != nil {
			*l = *o.previous.Limits[family]
		}
		if seconds, ok := ordinaryLongest[family]; ok {
			l.OrdinaryMinutes, l.SetupMinutes, l.OrdinaryRuns = new(limitMinutes(seconds)), nil, ordinaryRuns[family]
			if seconds, ok := setup[family]; ok {
				l.SetupMinutes = new(int(math.Ceil(seconds / 60)))
			}
		}
		if seconds, ok := pairLongest[family]; ok {
			l.PairMinutes, l.PairRuns = new(limitMinutes(seconds)), pairRuns[family]
		}
		l.OrdinaryRuns, l.PairRuns = sortedRuns(l.OrdinaryRuns), sortedRuns(l.PairRuns)
		t.Limits[family] = l
	}
	return t, nil
}

// minRuns is the number of group runs that measure a target without its fresh runs, and the number
// of kept runs below which a row is named on stderr.
const minRuns = 3

// window is how many samples a row keeps: its newest, by run.
const window = 5

// newest is a test's window newest samples by run, oldest first, of this write's and its earlier
// row's. A run this write read again keeps this write's sample.
func newest(fresh []sample, earlier []rowSample) []sample {
	byRun := map[string]sample{}
	for _, e := range earlier {
		s := sample{run: e.Run, seconds: e.Seconds}
		if e.Lead != nil {
			s.lead, s.hasLead = *e.Lead, true
		}
		byRun[e.Run] = s
	}
	for _, s := range fresh {
		byRun[s.run] = s
	}
	all := slices.Collect(maps.Values(byRun))
	slices.SortFunc(all, func(a, b sample) int { return compareRuns(a.run, b.run) })
	return all[len(all)-min(len(all), window):]
}

// medianRow makes a target's row from its group runs' samples. A sample more than 1.5 times above
// or below the median of all of them is named on warn and left out, so that one slow runner does
// not set the row; the row is the median of the rest, and its lead the median of their leads.
// Where every sample is that far off the median, as two samples 3 times apart are, it keeps them
// all and says so.
func medianRow(label string, samples []sample, warn io.Writer) *row {
	all := make([]float64, 0, len(samples))
	for _, s := range samples {
		all = append(all, s.seconds)
	}
	m := median(all)
	off := func(s sample) bool { return s.seconds > 1.5*m || s.seconds < m/1.5 }
	kept := slices.DeleteFunc(slices.Clone(samples), off)
	if len(kept) == 0 {
		fmt.Fprintf(warn, "test-times: %s: no run within 1.5x of the median %.1f s; all %d kept\n", label, m, len(samples))
		kept = samples
	} else {
		for _, s := range samples {
			if off(s) {
				fmt.Fprintf(warn, "test-times: %s: run %s measured %.1f s, more than 1.5x off the median %.1f s; left out\n", label, s.run, s.seconds, m)
			}
		}
	}
	var seconds, leads []float64
	var runs []string
	for _, s := range kept {
		seconds = append(seconds, s.seconds)
		runs = append(runs, s.run)
		if s.hasLead {
			leads = append(leads, s.lead)
		}
	}
	r := &row{UncachedSeconds: tenth(median(seconds)), UncachedRuns: sortedRuns(runs)}
	if len(leads) > 0 {
		r.LeadSeconds = new(tenth(median(leads)))
	}
	for _, s := range samples {
		kept := rowSample{Run: s.run, Seconds: milli(s.seconds)}
		if s.hasLead {
			kept.Lead = new(milli(s.lead))
		}
		r.Samples = append(r.Samples, kept)
	}
	slices.SortFunc(r.Samples, func(a, b rowSample) int { return compareRuns(a.Run, b.Run) })
	return r
}

// median is the middle value, or the mean of the middle two of an even count.
func median(values []float64) float64 {
	values = slices.Sorted(slices.Values(values))
	n := len(values)
	if n%2 == 1 {
		return values[n/2]
	}
	return (values[n/2-1] + values[n/2]) / 2
}

// tenth rounds to 0.1, and milli to 0.001.
func tenth(value float64) float64 { return math.Round(value*10) / 10 }
func milli(value float64) float64 { return math.Round(value*1000) / 1000 }

func nonNil[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}
func sortedRuns(ids []string) []string {
	ids = slices.Clone(ids)
	slices.SortFunc(ids, compareRuns)
	return nonNil(slices.Compact(ids))
}

// compareRuns orders run ids by their number: a shorter id is an older run.
func compareRuns(a, b string) int {
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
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
