package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

type table struct {
	Runs    tableRuns         `json:"runs"`
	Targets map[string]*row   `json:"targets"`
	Limits  map[string]*limit `json:"limits"`
}

type tableRuns struct {
	Group    []string `json:"group"`
	Fresh    []string `json:"fresh"`
	Ordinary []string `json:"ordinary"`
	Pair     []string `json:"pair"`
}

type row struct {
	UncachedSeconds float64  `json:"uncached_seconds"`
	LeadSeconds     *float64 `json:"lead_seconds,omitempty"`
	UncachedRuns    []string `json:"uncached_runs"`
}

type limit struct {
	OrdinaryMinutes *int `json:"ordinary_minutes"`
	PairMinutes     *int `json:"pair_minutes"`
	SetupMinutes    *int `json:"setup_minutes"`
}

type options struct {
	group, fresh, ordinary, pair []string
	artifacts, popFile           string
}

func runTable(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("test-times table", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var group, fresh, ordinary, pair runIDs
	flags.Var(&group, "group-runs", "completed merge-group runs and train dispatches of ci.yaml; the median of their executed test times packs the legs")
	flags.Var(&fresh, "fresh-runs", "full named-job dispatches whose legs ran every test; they measure a test fewer than 3 group runs executed")
	flags.Var(&ordinary, "ordinary-runs", "named-job dispatches whose successful legs set ordinary limits")
	flags.Var(&pair, "pair-runs", "named-job dispatches whose successful legs set scheduled pair limits")
	artifacts := flags.String("artifacts", "", "directory containing each run's run.json, jobs.json and BEP artifacts")
	population := flags.String("population", "", "labels expected in the measured population, one per line")
	root := flags.String("root", defaultRoot(), "checkout root")
	out := flags.String("out", "", "output file (default .github/ci/test-times.json in --root)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || len(group)+len(fresh) == 0 || *artifacts == "" {
		fmt.Fprint(stderr, "test-times table: requires --group-runs or --fresh-runs, and --artifacts\n"+usage)
		return 2
	}
	target := fromWorkingDirectory(*out)
	if target == "" {
		target = filepath.Join(*root, ".github", "ci", "test-times.json")
	}
	t, err := buildTable(options{group: group, fresh: fresh, ordinary: ordinary, pair: pair, artifacts: fromWorkingDirectory(*artifacts), popFile: fromWorkingDirectory(*population)}, stderr)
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
	fmt.Fprintf(stdout, "test-times: %d measured targets from %d group runs; wrote %s\n", len(t.Targets), len(t.Runs.Group), target)
	for _, family := range families {
		l := t.Limits[family]
		fmt.Fprintf(stdout, "test-times: %s: ordinary %s, pair %s, setup %s minutes\n", family, minutes(l.OrdinaryMinutes), minutes(l.PairMinutes), minutes(l.SetupMinutes))
	}
	return 0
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
	}{{"--group-runs", o.group}, {"--fresh-runs", o.fresh}, {"--ordinary-runs", o.ordinary}, {"--pair-runs", o.pair}} {
		for _, id := range list.ids {
			if other, ok := named[id]; ok {
				if (other == "--group-runs" || other == "--fresh-runs") && list.name == "--pair-runs" {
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
	if len(samples) == 0 {
		return nil, fmt.Errorf("the group and fresh runs executed no tests; their measurements are unavailable")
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
	var unmeasured []string
	for label := range reached {
		if samples[label] == nil {
			unmeasured = append(unmeasured, label)
		}
	}
	if len(unmeasured) > 0 {
		fmt.Fprintf(warn, "test-times: %d targets have no executed measurement and use the selector's default: %s\n", len(unmeasured), sample10(unmeasured))
	}
	t := &table{Runs: tableRuns{Group: nonNil(o.group), Fresh: nonNil(o.fresh), Ordinary: nonNil(o.ordinary), Pair: nonNil(o.pair)}, Targets: map[string]*row{}, Limits: map[string]*limit{}}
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

// minRuns is the number of group runs that measure a target without its fresh runs, and the number
// of kept runs below which a row is named on stderr.
const minRuns = 3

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

// tenth rounds to 0.1.
func tenth(value float64) float64 { return math.Round(value*10) / 10 }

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
