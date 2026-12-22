package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	gh "github.com/sjawhar/legion/tools/bazelci/github"
	"github.com/sjawhar/legion/tools/bazelci/results"
)

// The daily reading (.github/workflows/ci-test-daily.yaml) reads seven daily intervals, each
// [until-24h, until), the newest ending at the reading's cutoff. A row is published when its
// original leg artifact was, as GitHub's API lists that artifact: a report that republishes an
// earlier leg never makes its rows newer. A failure counts when it was published in the last hours
// before the cutoff, 24 by default; a pass counts when it was published in the last days, 7 by
// default. A row read in one interval may be older than it, and counts at its own age.
const (
	readingDays   = 7
	infraMinimum  = 10
	outputSchema  = 1
	flakyFile     = "flaky-tests.json"
	confirmedFile = "main-confirmed.json"
	unreadFile    = "unread.json"
	manifestFile  = "manifest.json"
	summaryFile   = "summary.md"
	workflowCI    = ".github/workflows/ci.yaml"
)

// window is how far back a reading counts failures, in hours, and passes, in days.
type window struct{ hours, days int }

var dailyWindow = window{hours: 24, days: readingDays}

// published is when the row's original leg artifact was published.
func published(r sourceRow) time.Time { return r.Artifact.CreatedAt }

// witness is one whole test action (one attempt of one shard and run), with its whole identity.
type witness struct {
	RunID              int64             `json:"run_id"`
	RunAttempt         int               `json:"run_attempt"`
	Link               string            `json:"link"`
	Job                jobIdentity       `json:"job"`
	Event              string            `json:"event"`
	HeadRepository     string            `json:"head_repository"`
	HeadSHA            string            `json:"head_sha"`
	Ref                string            `json:"ref"`
	Artifact           artifactIdentity  `json:"artifact"`
	Report             *artifactIdentity `json:"report,omitempty"`
	InvocationUUID     string            `json:"invocation_uuid"`
	InvocationExecuted int               `json:"invocation_executed"`
	InvocationFailed   int               `json:"invocation_failed"`
	ResultID           bep.ResultID      `json:"result_id"`
	Configs            []string          `json:"configs"`
	CPU                string            `json:"cpu"`
	Source             string            `json:"source"`
	Candidates         []int             `json:"candidates"`
	Status             string            `json:"status"`
	ExitCode           int32             `json:"exit_code"`
	Start              time.Time         `json:"start"`
	DurationMillis     int64             `json:"duration_ms"`
	Cases              []results.Case    `json:"cases,omitempty"`
}

func runLink(repository string, run int64, attempt int) string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/%d", repository, run, attempt)
}

func witnessOf(r sourceRow) witness {
	return witness{RunID: r.Run.ID, RunAttempt: r.Run.Attempt, Link: runLink(r.Run.Repository, r.Run.ID, r.Run.Attempt), Job: r.Job, Event: r.Run.Event,
		HeadRepository: r.Run.HeadRepository, HeadSHA: r.Run.HeadSHA, Ref: r.Run.HeadBranch, Artifact: r.Artifact, Report: r.Report,
		InvocationUUID: r.Invocation.UUID, InvocationExecuted: r.Invocation.Executed, InvocationFailed: r.Invocation.Failed, ResultID: r.Result,
		Configs: r.Invocation.Configs, CPU: r.CPU, Source: r.Source, Candidates: r.Candidates, Status: r.Status, ExitCode: r.ExitCode,
		Start: r.Start, DurationMillis: r.DurationMillis, Cases: r.Cases}
}

// flakyTest is one name of flaky-tests.json: a target, or one case of it, that failed at a key in
// the newest interval and passed at that key in the seven.
type flakyTest struct {
	Target   string           `json:"target"`
	InputKey string           `json:"input_key"`
	Case     *results.CaseID  `json:"case,omitempty"`
	Cases    []results.CaseID `json:"cases,omitempty"`
	Failures int              `json:"failures"`
	Passes   int              `json:"passes"`
	Failed   []string         `json:"failed_runs"`
	Passed   []string         `json:"passed_runs"`
}

type flakyOutput struct {
	Version    int         `json:"version"`
	Repository string      `json:"repository"`
	Cutoff     time.Time   `json:"source_cutoff"`
	Complete   bool        `json:"complete"`
	Tests      []flakyTest `json:"tests"`
}

// confirmedEntry is one target and key of main-confirmed.json.
type confirmedEntry struct {
	Target      string           `json:"target"`
	InputKey    string           `json:"input_key"`
	MainCommit  string           `json:"main_commit"`
	KeyRow      witness          `json:"key_row"`
	Failed      []witness        `json:"failed"`
	Passed      []witness        `json:"passed"`
	Cases       []results.CaseID `json:"cases"`
	Runs        []int64          `json:"runs"`
	EvidenceEnd time.Time        `json:"evidence_end"`
}

// confirmedCase is one case confirmation of main-confirmed.json: it confirms that case alone.
type confirmedCase struct {
	Target      string         `json:"target"`
	InputKey    string         `json:"input_key"`
	Case        results.CaseID `json:"case"`
	MainCommit  string         `json:"main_commit"`
	KeyRow      witness        `json:"key_row"`
	Failed      []witness      `json:"failed"`
	Passed      []witness      `json:"passed"`
	Runs        []int64        `json:"runs"`
	EvidenceEnd time.Time      `json:"evidence_end"`
}

type confirmedOutput struct {
	Version     int              `json:"version"`
	Repository  string           `json:"repository"`
	Cutoff      time.Time        `json:"source_cutoff"`
	WindowStart time.Time        `json:"window_start"`
	FailedSince time.Time        `json:"failures_since"`
	Complete    bool             `json:"complete"`
	Unread      int              `json:"unread"`
	Entries     []confirmedEntry `json:"entries"`
	Cases       []confirmedCase  `json:"case_confirmations"`
}

// analysis is what a reading publishes.
type analysis struct {
	Flaky     flakyOutput
	Confirmed confirmedOutput
	Unread    []unreadSource
	Complete  bool
	Problems  []string
}

type targetKey struct{ target, key string }

type caseKey struct {
	targetKey
	id results.CaseID
}

// rowKey is a row's original source identity: its GitHub run and run_attempt, the job that ran it,
// its Bazel invocation and its whole result id (label, configuration, run, shard and Bazel's
// attempt). A report and its leg's original, or two days' collections, can hold the same row; the
// 7-day join keeps one copy of each.
type rowKey struct {
	run     int64
	attempt int
	job     int64
	uuid    string
	result  bep.ResultID
}

func keyOf(r sourceRow) rowKey {
	return rowKey{r.Run.ID, r.Run.Attempt, r.Job.ID, r.Invocation.UUID, r.Result}
}

// infrastructure says the row's invocation ran at least 10 test actions and more than 80% of them
// failed: its failures are no witness.
func infrastructure(r sourceRow) bool {
	return r.Invocation.Executed >= infraMinimum && r.Invocation.Failed*5 > r.Invocation.Executed*4
}

// analyzeCollection joins the collection's rows over the window. Only executed rows of runs whose
// head is in the repository, holding a whole key and a whole action's status, are failures or
// passes. Each of the window's days must be an interval of the collection, and complete.
func analyzeCollection(c collection, w window) analysis {
	a := analysis{Unread: []unreadSource{}}
	windowStart := c.Until.Add(-time.Duration(w.days) * 24 * time.Hour)
	failedSince := c.Until.Add(-time.Duration(w.hours) * time.Hour)
	have := map[string]loadedInterval{}
	for _, iv := range c.Intervals {
		have[stamp(iv.Record.Until)] = iv
	}
	// fresh says the row at the same place of all was published after failedSince, where failures
	// count.
	var all []sourceRow
	var fresh []bool
	seen := map[rowKey]bool{}
	for k := range w.days {
		until := c.Until.Add(-time.Duration(k) * 24 * time.Hour)
		iv, ok := have[stamp(until)]
		if !ok {
			if !c.Diagnostic || k == 0 {
				a.Problems = append(a.Problems, fmt.Sprintf("the interval ending %s is missing", stamp(until)))
			}
			continue
		}
		if !iv.Record.Complete {
			a.Problems = append(a.Problems, fmt.Sprintf("the interval ending %s is incomplete", stamp(until)))
		}
		a.Unread = append(a.Unread, iv.Record.Unread...)
		for _, r := range iv.Rows {
			key := keyOf(r)
			at := published(r)
			// A diagnosis reads its named runs whenever they published.
			inWindow := c.Diagnostic || (!at.Before(windowStart) && at.Before(c.Until))
			if seen[key] || !inWindow {
				continue
			}
			seen[key] = true
			all = append(all, r)
			fresh = append(fresh, c.Diagnostic || !at.Before(failedSince))
		}
	}
	a.Complete = len(a.Problems) == 0
	eligible := func(r sourceRow) bool {
		return r.Executed() && r.Keyed() && r.Run.HeadRepository == c.Repository && (r.Passed() || r.Failed())
	}
	failures := map[targetKey][]sourceRow{}
	passes := map[targetKey][]sourceRow{}
	caseFailures := map[caseKey][]sourceRow{}
	casePasses := map[caseKey][]sourceRow{}
	keyRows := map[targetKey][]sourceRow{}
	onMain := map[string]bool{}
	for _, sha := range c.Commits {
		onMain[sha] = true
	}
	for i, r := range all {
		if r.Keyed() && r.Run.HeadRepository == c.Repository && onMain[r.Run.HeadSHA] && r.Source != results.SourceLocalCache {
			tk := targetKey{r.Target, r.Key}
			keyRows[tk] = append(keyRows[tk], r)
		}
		if !eligible(r) {
			continue
		}
		tk := targetKey{r.Target, r.Key}
		if r.Failed() && fresh[i] {
			failures[tk] = append(failures[tk], r)
		}
		if r.Passed() {
			passes[tk] = append(passes[tk], r)
		}
		for _, cs := range r.Cases {
			ck := caseKey{tk, cs.ID()}
			if cs.FailedOnce() && fresh[i] {
				caseFailures[ck] = append(caseFailures[ck], r)
			}
			if cs.Passed() {
				casePasses[ck] = append(casePasses[ck], r)
			}
		}
	}

	a.Flaky = flakyOutput{Version: outputSchema, Repository: c.Repository, Cutoff: c.Until, Complete: a.Complete, Tests: []flakyTest{}}
	a.Confirmed = confirmedOutput{Version: outputSchema, Repository: c.Repository, Cutoff: c.Until, WindowStart: windowStart, FailedSince: failedSince,
		Complete: a.Complete, Entries: []confirmedEntry{}, Cases: []confirmedCase{}}
	for _, u := range a.Unread {
		if !u.Final {
			a.Confirmed.Unread++
		}
	}
	for _, tk := range slices.SortedFunc(maps.Keys(failures), compareTargetKeys) {
		fs, ps := failures[tk], passes[tk]
		if len(ps) == 0 {
			continue
		}
		a.Flaky.Tests = append(a.Flaky.Tests, flakyTest{Target: tk.target, InputKey: tk.key, Cases: pairedCases(fs, ps),
			Failures: len(fs), Passes: len(ps), Failed: links(fs), Passed: links(ps)})
		if e, ok := confirm(tk, fs, ps, keyRows[tk]); ok {
			a.Confirmed.Entries = append(a.Confirmed.Entries, e)
		}
	}
	named := map[targetKey]bool{}
	for _, f := range a.Flaky.Tests {
		named[targetKey{f.Target, f.InputKey}] = true
	}
	for _, ck := range slices.SortedFunc(maps.Keys(caseFailures), compareCaseKeys) {
		fs, ps := caseFailures[ck], casePasses[ck]
		if len(ps) == 0 {
			continue
		}
		id := ck.id
		if !named[ck.targetKey] || !slices.Contains(a.flakyCases(ck.targetKey), id) {
			a.Flaky.Tests = append(a.Flaky.Tests, flakyTest{Target: ck.target, InputKey: ck.key, Case: &id, Failures: len(fs), Passes: len(ps), Failed: links(fs), Passed: links(ps)})
		}
		if cc, ok := confirmCase(ck, fs, ps, keyRows[ck.targetKey]); ok {
			a.Confirmed.Cases = append(a.Confirmed.Cases, cc)
		}
	}
	return a
}

func (a analysis) flakyCases(tk targetKey) []results.CaseID {
	for _, f := range a.Flaky.Tests {
		if f.Case == nil && f.Target == tk.target && f.InputKey == tk.key {
			return f.Cases
		}
	}
	return nil
}

func compareTargetKeys(a, b targetKey) int {
	return cmp.Or(strings.Compare(a.target, b.target), strings.Compare(a.key, b.key))
}

func compareCaseKeys(a, b caseKey) int {
	return cmp.Or(compareTargetKeys(a.targetKey, b.targetKey), strings.Compare(a.id.File, b.id.File),
		strings.Compare(a.id.Classname, b.id.Classname), strings.Compare(a.id.Name, b.id.Name))
}

func links(rows []sourceRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, runLink(r.Run.Repository, r.Run.ID, r.Run.Attempt))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// pairedCases are the cases that failed in one of the rows fs and passed in one of ps.
func pairedCases(fs, ps []sourceRow) []results.CaseID {
	failed, passed := map[results.CaseID]bool{}, map[results.CaseID]bool{}
	for _, r := range fs {
		for _, c := range r.Cases {
			if c.FailedOnce() {
				failed[c.ID()] = true
			}
		}
	}
	for _, r := range ps {
		for _, c := range r.Cases {
			if c.Passed() {
				passed[c.ID()] = true
			}
		}
	}
	var out []results.CaseID
	for id := range failed {
		if passed[id] {
			out = append(out, id)
		}
	}
	slices.SortFunc(out, func(a, b results.CaseID) int {
		return cmp.Or(strings.Compare(a.File, b.File), strings.Compare(a.Classname, b.Classname), strings.Compare(a.Name, b.Name))
	})
	return out
}

// keyRow is the earliest row that binds the key to main, and its commit.
func keyRow(rows []sourceRow) (sourceRow, bool) {
	if len(rows) == 0 {
		return sourceRow{}, false
	}
	return slices.MinFunc(rows, func(a, b sourceRow) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.Run.ID, b.Run.ID), cmp.Compare(a.Artifact.ID, b.Artifact.ID), cmp.Compare(a.Event, b.Event))
	}), true
}

func witnesses(rows []sourceRow) []witness {
	out := make([]witness, 0, len(rows))
	for _, r := range rows {
		out = append(out, witnessOf(r))
	}
	slices.SortFunc(out, func(a, b witness) int {
		return cmp.Or(cmp.Compare(a.RunID, b.RunID), cmp.Compare(a.RunAttempt, b.RunAttempt), cmp.Compare(a.Artifact.ID, b.Artifact.ID),
			strings.Compare(a.InvocationUUID, b.InvocationUUID), cmp.Compare(a.ResultID.Shard, b.ResultID.Shard), cmp.Compare(a.ResultID.Attempt, b.ResultID.Attempt))
	})
	return out
}

// evidence is the runs of the witnesses and the key row, and the latest end among them.
func evidence(key sourceRow, groups ...[]sourceRow) ([]int64, time.Time) {
	runs := []int64{key.Run.ID}
	end := key.End()
	for _, g := range groups {
		for _, r := range g {
			runs = append(runs, r.Run.ID)
			if r.End().After(end) {
				end = r.End()
			}
		}
	}
	slices.Sort(runs)
	return slices.Compact(runs), end
}

// confirm makes an entry of the target and key: K is main's key, and whole actions at K failed,
// outside an infrastructure fault, and passed.
func confirm(tk targetKey, fs, ps, keys []sourceRow) (confirmedEntry, bool) {
	key, ok := keyRow(keys)
	if !ok {
		return confirmedEntry{}, false
	}
	fs = slices.DeleteFunc(slices.Clone(fs), infrastructure)
	if len(fs) == 0 || len(ps) == 0 {
		return confirmedEntry{}, false
	}
	runs, end := evidence(key, fs, ps)
	cases := pairedCases(fs, ps)
	if cases == nil {
		cases = []results.CaseID{}
	}
	return confirmedEntry{Target: tk.target, InputKey: tk.key, MainCommit: key.Run.HeadSHA, KeyRow: witnessOf(key),
		Failed: witnesses(fs), Passed: witnesses(ps), Cases: cases, Runs: runs, EvidenceEnd: end}, true
}

// confirmCase makes a case confirmation: K is main's key, and the case failed in an executed
// action at K outside an infrastructure fault and passed in one.
func confirmCase(ck caseKey, fs, ps, keys []sourceRow) (confirmedCase, bool) {
	key, ok := keyRow(keys)
	if !ok {
		return confirmedCase{}, false
	}
	fs = slices.DeleteFunc(slices.Clone(fs), infrastructure)
	if len(fs) == 0 || len(ps) == 0 {
		return confirmedCase{}, false
	}
	runs, end := evidence(key, fs, ps)
	return confirmedCase{Target: ck.target, InputKey: ck.key, Case: ck.id, MainCommit: key.Run.HeadSHA, KeyRow: witnessOf(key),
		Failed: witnesses(fs), Passed: witnesses(ps), Runs: runs, EvidenceEnd: end}, true
}

// addProblems marks the analysis incomplete, naming why.
func (a *analysis) addProblems(problems ...string) {
	if len(problems) == 0 {
		return
	}
	a.Problems = append(a.Problems, problems...)
	a.Complete, a.Flaky.Complete, a.Confirmed.Complete = false, false, false
}

// readingManifest is the reading's manifest.json. ListingDisorderSeconds is the largest disorder
// any interval's name listings saw (github.NamedListing), which github.ListingDisorderLimit holds
// a complete interval to. FirstRate is the reading token's hourly limit and what remained of it,
// from GitHub's first answer to the collection.
type readingManifest struct {
	Schema                 int              `json:"schema"`
	Repository             string           `json:"repository"`
	Cutoff                 time.Time        `json:"source_cutoff"`
	Run                    int64            `json:"run,omitempty"`
	Attempt                int              `json:"attempt,omitempty"`
	Hours                  int              `json:"hours"`
	Days                   int              `json:"days"`
	Diagnostic             bool             `json:"diagnostic"`
	Complete               bool             `json:"complete"`
	Problems               []string         `json:"problems"`
	ListingDisorderSeconds int64            `json:"listing_disorder_seconds"`
	Intervals              []intervalRecord `json:"intervals"`
	Own                    []string         `json:"own_intervals"`
	FirstRate              *gh.RateHeaders  `json:"first_rate,omitempty"`
	Readings               []gh.RateReading `json:"rate_readings"`
}

// collectionDirOf is the collection directory of an input: the input itself, or the collection/
// of a reading's artifact.
func collectionDirOf(input string) string {
	if _, err := os.Stat(filepath.Join(input, collectionFile)); err != nil {
		if _, err := os.Stat(filepath.Join(input, collectionDir, collectionFile)); err == nil {
			return filepath.Join(input, collectionDir)
		}
	}
	return input
}

// addPrior adds to c each whole, complete interval of a prior reading's collection that c does
// not hold, in its window and before its cutoff: a prior reading never stands for the new
// interval, which c must have read itself.
func addPrior(c *collection, dir string) error {
	prior, _, err := loadCollection(collectionDirOf(dir))
	if err != nil {
		return fmt.Errorf("the prior reading %s: %w", dir, err)
	}
	if prior.Repository != c.Repository {
		return fmt.Errorf("the prior reading %s is of %s, and the collection of %s", dir, prior.Repository, c.Repository)
	}
	for _, iv := range prior.Intervals {
		d := c.Until.Sub(iv.Record.Until)
		if d <= 0 || d >= readingDays*24*time.Hour || d%(24*time.Hour) != 0 || !iv.Record.Complete ||
			slices.ContainsFunc(c.Intervals, func(o loadedInterval) bool { return o.Record.Until.Equal(iv.Record.Until) }) {
			continue
		}
		if faults := iv.faults(); len(faults) > 0 {
			return fmt.Errorf("the prior reading %s: %s", dir, strings.Join(faults, "; "))
		}
		c.Intervals = append(c.Intervals, iv)
	}
	return nil
}

// analyzeCommand is `analyze --input <collection> [--input <prior reading>]... [--cutoff <UTC>]
// [--hours 24] [--days 7] --out <dir>`, and `analyze --incomplete [--run <id>] [--cutoff <UTC>]
// [--input <dir>]... --out <dir>`. It writes flaky-tests.json, main-confirmed.json, unread.json,
// manifest.json and summary.md.
//
// The strict reading refuses, writing nothing, a collection whose cutoff is not the expected one
// (--cutoff, else the start of the current UTC day), or whose new interval, catalogs or cutoff
// disagree (collectionFaults); it exits 1 after writing when the reading is incomplete. The
// incomplete mode publishes what a stopped reading has: the valid intervals, every catalog source
// neither read nor unread named unread, and an unknown discovery named; it always exits 1.
func analyzeCommand(args []string) (int, error) {
	flags := flag.NewFlagSet("analyze", flag.ContinueOnError)
	var inputs stringValues
	flags.Var(&inputs, "input", "the collection, then prior readings' collections (repeatable)")
	out := flags.String("out", "", "the output directory")
	hours := flags.Int("hours", dailyWindow.hours, "how many hours before the cutoff a failure counts")
	days := flags.Int("days", dailyWindow.days, "how many days before the cutoff a pass counts")
	incomplete := flags.Bool("incomplete", false, "publish a stopped reading's progress, and exit 1")
	run := flags.Int64("run", 0, "the reading's run (--incomplete)")
	cutoffFlag := flags.String("cutoff", "", "the reading's cutoff (RFC 3339): the one a strict reading's collection must have, and the one an incomplete reading names where no collection does")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	w := window{hours: *hours, days: *days}
	if *out == "" || flags.NArg() != 0 || w.hours < 1 || w.hours > 24 || w.days < 1 || w.days > readingDays || (!*incomplete && len(inputs) == 0) {
		return 2, errors.New("analyze takes --input and --out, --hours from 1 to 24 and --days from 1 to 7")
	}
	var c collection
	var rec collectionRecord
	var problems []string
	if *incomplete {
		c, rec, problems = loadAvailable(inputs, *cutoffFlag)
		if *run != 0 {
			rec.Run = *run
		}
	} else {
		expected := time.Now().UTC().Truncate(24 * time.Hour)
		if *cutoffFlag != "" {
			t, err := time.Parse(time.RFC3339, *cutoffFlag)
			if err != nil {
				return 2, fmt.Errorf("--cutoff: %w", err)
			}
			expected = t.UTC()
		}
		dir := inputs[0]
		if _, err := os.Stat(filepath.Join(dir, manifestFile)); err == nil {
			return 1, fmt.Errorf("%s is a reading's output, not the new interval's collection", dir)
		}
		var err error
		if c, rec, err = loadCollection(dir); err != nil {
			return 1, err
		}
		if !rec.Until.Equal(expected) {
			return 1, fmt.Errorf("the collection %s is of the cutoff %s, and this reading's cutoff is %s", dir, rec.Until.Format(time.RFC3339), expected.Format(time.RFC3339))
		}
		if faults := collectionFaults(c, rec); len(faults) > 0 {
			for _, f := range faults {
				fmt.Fprintln(os.Stderr, "analyze:", f)
			}
			return 1, fmt.Errorf("the collection %s is refused: %s", dir, strings.Join(faults, "; "))
		}
		for _, prior := range inputs[1:] {
			if err := addPrior(&c, prior); err != nil {
				return 1, err
			}
		}
		problems = rec.Problems
	}
	a := analyzeCollection(c, w)
	a.addProblems(problems...)
	if *incomplete {
		a.addProblems("this is a stopped reading's progress, published incomplete")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return 1, err
	}
	manifest := readingManifest{Schema: outputSchema, Repository: c.Repository, Cutoff: c.Until, Run: rec.Run, Attempt: rec.Attempt, Hours: w.hours, Days: w.days,
		Diagnostic: c.Diagnostic, Complete: a.Complete, Problems: a.Problems, Intervals: []intervalRecord{}, Own: rec.Own, FirstRate: rec.FirstRate, Readings: rec.Readings}
	if manifest.Problems == nil {
		manifest.Problems = []string{}
	}
	if manifest.Own == nil {
		manifest.Own = []string{}
	}
	if manifest.Readings == nil {
		manifest.Readings = []gh.RateReading{}
	}
	for _, iv := range c.Intervals {
		manifest.Intervals = append(manifest.Intervals, iv.Record)
		manifest.ListingDisorderSeconds = max(manifest.ListingDisorderSeconds, iv.Record.ListingDisorderSeconds)
	}
	for name, v := range map[string]any{flakyFile: a.Flaky, confirmedFile: a.Confirmed, unreadFile: a.Unread, manifestFile: manifest} {
		if err := writeJSONFile(filepath.Join(*out, name), v); err != nil {
			return 1, err
		}
	}
	summary := summarize(c, a)
	if err := os.WriteFile(filepath.Join(*out, summaryFile), []byte(summary), 0o644); err != nil {
		return 1, err
	}
	fmt.Print(summary)
	if !a.Complete {
		return 1, nil
	}
	return 0, nil
}

// loadAvailable reads what a stopped reading left: its collection where one is readable, else the
// cutoff alone. It keeps each interval that is whole, names each catalog source neither read nor
// unread unread, and names what is unknown.
func loadAvailable(inputs []string, cutoff string) (collection, collectionRecord, []string) {
	var problems []string
	rec := collectionRecord{Repository: os.Getenv("GITHUB_REPOSITORY")}
	c := collection{Repository: rec.Repository}
	if t, err := time.Parse(time.RFC3339, cutoff); err == nil {
		rec.Until, c.Until = t.UTC(), t.UTC()
	}
	loaded := false
	for _, dir := range inputs {
		got, gotRec, err := loadCollection(collectionDirOf(dir))
		if err != nil {
			problems = append(problems, fmt.Sprintf("the collection %s is not read: %v", dir, err))
			continue
		}
		if !loaded {
			c, rec, loaded = got, gotRec, true
			c.Intervals = nil
			problems = append(problems, gotRec.Problems...)
		}
		for _, iv := range got.Intervals {
			if slices.ContainsFunc(c.Intervals, func(o loadedInterval) bool { return o.Record.Until.Equal(iv.Record.Until) }) {
				continue
			}
			if iv.Catalog != nil {
				done := iv.processed()
				for _, s := range iv.Catalog.Sources {
					if !done[s.ID] && !slices.ContainsFunc(iv.Record.Unread, func(u unreadSource) bool { return u.Source == s.ID }) {
						iv.Record.Unread = append(iv.Record.Unread, unreadSource{Source: s.ID, Run: s.Run, Attempt: s.Attempt,
							Reason: "the reading stopped before it read this source"})
					}
				}
				iv.Record.Complete = iv.complete()
			}
			if faults := iv.faults(); len(faults) > 0 {
				problems = append(problems, faults...)
				continue
			}
			if iv.Catalog != nil && !iv.Catalog.Discovery {
				problems = append(problems, fmt.Sprintf("the discovery of the interval ending %s stopped: its sources are unknown", stamp(iv.Record.Until)))
			}
			c.Intervals = append(c.Intervals, iv)
		}
	}
	switch {
	case !loaded && c.Until.IsZero():
		problems = append(problems, "discovery is unknown: no collection was read and no cutoff was given")
	case !loaded:
		problems = append(problems, fmt.Sprintf("discovery is unknown: no collection was read for the cutoff %s", stamp(c.Until)))
	case !slices.ContainsFunc(c.Intervals, func(iv loadedInterval) bool { return iv.Record.Until.Equal(c.Until) && iv.Catalog != nil }):
		problems = append(problems, fmt.Sprintf("discovery is unknown: the new interval %s has no valid catalog", stamp(c.Until)))
	}
	return c, rec, problems
}

// summarize is the job summary: the names, each with its links, and what the reading did not read.
func summarize(c collection, a analysis) string {
	var b strings.Builder
	state := "complete"
	if !a.Complete {
		state = "INCOMPLETE"
	}
	fmt.Fprintf(&b, "## Flaky tests: reading through %s (%s)\n\n", c.Until.UTC().Format(time.RFC3339), state)
	for _, p := range a.Problems {
		fmt.Fprintf(&b, "- %s\n", p)
	}
	if len(a.Flaky.Tests) == 0 {
		b.WriteString("\nNo test failed and passed at one input key.\n")
	} else {
		b.WriteString("\n| Target | Case | Input key | Failed | Passed |\n| --- | --- | --- | --- | --- |\n")
		for _, f := range a.Flaky.Tests {
			name := ""
			if f.Case != nil {
				name = strings.TrimPrefix(f.Case.File+" ", " ") + f.Case.Classname + " " + f.Case.Name
			} else if len(f.Cases) > 0 {
				var names []string
				for _, cs := range f.Cases {
					names = append(names, cs.Name)
				}
				name = strings.Join(names, ", ")
			}
			fmt.Fprintf(&b, "| `%s` | %s | `%s` | %s | %s |\n", f.Target, name, f.InputKey[:12], f.Failed[0], f.Passed[0])
		}
	}
	fmt.Fprintf(&b, "\n%d confirmation(s) at main's key, %d case confirmation(s).\n", len(a.Confirmed.Entries), len(a.Confirmed.Cases))
	final := 0
	for _, u := range a.Unread {
		if u.Final {
			final++
		}
	}
	fmt.Fprintf(&b, "%d source(s) unread, %d of them never readable (unread.json).\n", len(a.Unread), final)
	for _, r := range c.Readings {
		line := fmt.Sprintf("Rate headers, hour %s: lowest remaining %d of %d, %d call(s).", r.Hour.Format(time.RFC3339), r.Lowest, r.Limit, r.Calls)
		if r.Low() {
			line = "**Warning:** " + line + " Below a fifth of the limit."
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}
