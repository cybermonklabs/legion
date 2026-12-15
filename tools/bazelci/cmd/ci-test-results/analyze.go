package main

// analyze joins the rows of the intervals of a reading's window and writes main-confirmed.json:
// the confirmations of flaky tests at main's key and the failures at main's key that the flaky-test
// record publishes (docs/testing/the-flaky-test-record.md).
//
// An entry names a target and an input key K, and holds only when three things are true:
//  1. K is main's key: a row of the target with K, executed or served by a remote or disk cache
//     with its own logged spawn, is in a run that tested a tree of main (collect's MainCommit);
//  2. a whole test action of the target at K failed (FAILED or TIMEOUT) in a run of the last
//     failure window, and another passed at K in the window, both executed in their invocation;
//  3. the failure's invocation is whole, and not one of at least 10 executed test actions of
//     which more than 80% failed.
// A failure that meets the first and third rules is a failure on main: failing_on_main lists each
// such target and key once, with the earliest run that shows it.

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/execlog"
	gh "github.com/sjawhar/legion/tools/bazelci/github"
	"github.com/sjawhar/legion/tools/bazelci/results"
)

// evidenceVersion is the version of main-confirmed.json.
const evidenceVersion = 1

// The daily reading's producer workflow and its two artifacts.
const (
	dailyWorkflow    = ".github/workflows/ci-test-daily.yaml"
	rowsArtifact     = "ci-test-rows"
	rowsMember       = "rows.json"
	evidenceArtifact = "main-confirmed"
	evidenceMember   = "main-confirmed.json"
)

// The joins analyze can make between a failure and a pass. joinTarget is the control that shows
// the check can fail: it pairs a failure with a pass of the same target at any key.
const (
	joinKey    = "key"
	joinTarget = "target"
)

// evidence is main-confirmed.json.
type evidence struct {
	Version     int       `json:"version"`
	Repository  string    `json:"repository"`
	ReadFrom    time.Time `json:"read_from"`
	ReadThrough time.Time `json:"read_through"`
	// FailuresFrom starts the window in which a failure establishes a new confirmation.
	FailuresFrom time.Time `json:"failures_from"`
	// Complete says every source of the window was read, but for those Skipped, Unreadable and
	// Foreign name, which hold no test result to read: invocations a cancelled run stopped before
	// Bazel finished their files, invocations of a concluded run whose files Bazel never finished,
	// and build events no invocation of bazel-shards binds to their run.
	Complete   bool       `json:"complete"`
	Unread     []unread   `json:"unread"`
	Skipped    []unread   `json:"skipped"`
	Unreadable []unread   `json:"unreadable"`
	Foreign    []unread   `json:"foreign"`
	Intervals  []interval `json:"intervals"`
	// Rehearsal is set where the reading took commits off main as main's: no publisher takes it.
	Rehearsal *rehearsal `json:"rehearsal,omitempty"`
	// Control is set where the reading joined failures and passes by target alone: no publisher
	// takes it.
	Control       string        `json:"control,omitempty"`
	Entries       []entry       `json:"entries"`
	FailingOnMain []mainFailure `json:"failing_on_main"`
	// Diagnosis says, of each executed failure in the failure window, whether it is a confirmation,
	// and the rule that kept it from one.
	Diagnosis []diagnosis `json:"diagnosis"`
}

type interval struct {
	From        time.Time `json:"from"`
	Through     time.Time `json:"through"`
	CollectedAt time.Time `json:"collected_at"`
	Complete    bool      `json:"complete"`
	Explicit    []int64   `json:"explicit_runs,omitempty"`
	Runs        int       `json:"runs"`
	Invocations int       `json:"invocations"`
}

type rehearsal struct {
	AssumedOnMain []string `json:"assumed_on_main"`
}

// witness is one result with its whole identity.
type witness struct {
	Run        int64  `json:"run"`
	RunAttempt int    `json:"run_attempt"`
	RunEvent   string `json:"run_event"`
	HeadBranch string `json:"head_branch"`
	HeadSHA    string `json:"head_sha"`
	// TestedCommit is the commit the invocation tested: the head, or a pull request's merge commit.
	TestedCommit       string   `json:"tested_commit"`
	MainCommit         string   `json:"main_commit,omitempty"`
	Artifact           int64    `json:"artifact"`
	ArtifactName       string   `json:"artifact_name"`
	ArtifactSHA256     string   `json:"artifact_sha256"`
	Directory          string   `json:"directory"`
	Invocation         string   `json:"invocation"`
	Configs            []string `json:"configs"`
	InvocationExecuted int      `json:"invocation_executed"`
	InvocationFailed   int      `json:"invocation_failed"`
	results.Row
}

type entry struct {
	Target     string  `json:"target"`
	InputKey   string  `json:"input_key"`
	MainCommit string  `json:"main_commit"`
	KeyRow     witness `json:"key_row"`
	Failed     witness `json:"failed"`
	Passed     witness `json:"passed"`
	// ExcludedRuns are the runs of the two witnesses and of the key row: no attempt of them may
	// pass on this confirmation.
	ExcludedRuns []int64   `json:"excluded_runs"`
	EvidenceEnd  time.Time `json:"evidence_end"`
}

type mainFailure struct {
	Target   string  `json:"target"`
	InputKey string  `json:"input_key"`
	SinceRun int64   `json:"since_run"`
	Since    witness `json:"since"`
}

type diagnosis struct {
	Target    string  `json:"target"`
	InputKey  string  `json:"input_key"`
	Confirmed bool    `json:"confirmed"`
	Reason    string  `json:"reason"`
	Failure   witness `json:"failure"`
}

type analyzeOptions struct {
	repository             string
	from, through, failure time.Time
	assumed                []string
	join                   string
}

func analyzeCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("analyze", flag.ContinueOnError)
	repository := flags.String("repository", os.Getenv("GITHUB_REPOSITORY"), "owner/name of the repository")
	through := flags.String("through", "", "end of the window, RFC 3339 (default: today's 00:00Z)")
	from := flags.String("from", "", "start of the window, RFC 3339 (default: 7 days before its end)")
	failureHours := flags.Int("failure-hours", 24, "hours before the window's end in which a failure establishes a confirmation")
	previous := flags.Bool("previous", false, "read the window's other intervals from the ci-test-rows artifacts of "+dailyWorkflow+" on main, with GITHUB_TOKEN")
	join := flags.String("join", joinKey, "key, or target: the control that pairs a failure with a pass of the target at any key")
	out := flags.String("out", "", "main-confirmed.json to write")
	summary := flags.String("summary", "", "Markdown summary to write")
	var rows, assumed stringList
	flags.Var(&rows, "rows", "a rows file collect wrote (repeatable)")
	flags.Var(&assumed, "assume-on-main", "a rehearsal: take this commit's runs as runs on main (repeatable); no publisher takes the result")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *out == "" || *repository == "" || *failureHours < 1 || (*join != joinKey && *join != joinTarget) {
		return 2, fmt.Errorf("analyze takes --out, --repository, --failure-hours of at least 1, --join key or target, and no arguments")
	}
	for _, sha := range assumed {
		if !fullCommitPattern(sha) {
			return 2, fmt.Errorf("--assume-on-main takes a whole commit, not %q", sha)
		}
	}
	end, err := intervalEnd(*through, time.Now())
	if err != nil {
		return 2, err
	}
	start := end.Add(-7 * 24 * time.Hour)
	if *from != "" {
		if start, err = time.Parse(time.RFC3339, *from); err != nil || !start.Before(end) {
			return 2, fmt.Errorf("--from must be an RFC 3339 time before the window's end")
		}
		start = start.UTC()
	}
	var files []*rowsFile
	for _, name := range rows {
		f := &rowsFile{}
		if err := readJSON(name, f); err != nil {
			return 1, err
		}
		files = append(files, f)
	}
	var fetchErrors []unread
	if *previous {
		token := os.Getenv("GITHUB_TOKEN")
		if token == "" {
			return 2, fmt.Errorf("--previous reads with GITHUB_TOKEN, which is empty")
		}
		client := gh.NewClient(gh.DefaultAPI(), *repository, token)
		client.KeepBudget(gh.SharedFloor)
		scratch, err := os.MkdirTemp("", "ci-test-results-analyze-")
		if err != nil {
			return 1, err
		}
		defer os.RemoveAll(scratch)
		var more []*rowsFile
		more, fetchErrors = previousRows(ctx, client, scratch, start, end, files)
		files = append(files, more...)
	}
	o := analyzeOptions{repository: *repository, from: start, through: end, failure: end.Add(-time.Duration(*failureHours) * time.Hour), assumed: assumed, join: *join}
	if o.failure.Before(start) {
		o.failure = start
	}
	ev, err := analyze(files, o)
	if err != nil {
		return 1, err
	}
	ev.Unread = append(ev.Unread, fetchErrors...)
	ev.Complete = ev.Complete && len(fetchErrors) == 0
	if err := writeJSON(*out, ev); err != nil {
		return 1, err
	}
	if *summary != "" {
		if err := writePrivate(*summary, []byte(summarize(ev))); err != nil {
			return 1, err
		}
	}
	fmt.Printf("analyze: %d confirmations, %d failing on main, %d failures diagnosed, %d unread, %d skipped, %d unreadable, %d foreign; complete %v\n",
		len(ev.Entries), len(ev.FailingOnMain), len(ev.Diagnosis), len(ev.Unread), len(ev.Skipped), len(ev.Unreadable), len(ev.Foreign), ev.Complete)
	return 0, nil
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func fullCommitPattern(s string) bool {
	return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == ""
}

// observation is one row, with the run and the invocation it came from.
type observation struct {
	run *runFacts
	inv *invocationRows
	row *results.Row
}

// at is when the observation's attempt started, or its run's creation where the build events give
// no start.
func (o observation) at() time.Time {
	if o.row.Start.IsZero() {
		return o.run.CreatedAt
	}
	return o.row.Start
}

func (o observation) witness(mainCommit string) witness {
	return witness{Run: o.run.ID, RunAttempt: o.inv.RunAttempt, RunEvent: o.run.Event, HeadBranch: o.run.HeadBranch, HeadSHA: o.run.HeadSHA, TestedCommit: o.inv.Commit,
		MainCommit: mainCommit, Artifact: o.inv.Artifact, ArtifactName: o.inv.ArtifactName, ArtifactSHA256: o.inv.ArtifactSHA256,
		Directory: o.inv.Directory, Invocation: o.inv.UUID, Configs: o.inv.Configs, InvocationExecuted: o.inv.Executed,
		InvocationFailed: o.inv.Failed, Row: *o.row}
}

// targetKey is a target at one input key.
type targetKey struct{ target, key string }

// analyze reads the files' rows over the window. It refuses files of another repository or
// version, a file that reaches outside the window and two files that overlap; a part of the window
// no file covers is unread.
func analyze(files []*rowsFile, o analyzeOptions) (*evidence, error) {
	ev := &evidence{Version: evidenceVersion, Repository: o.repository, ReadFrom: o.from, ReadThrough: o.through, FailuresFrom: o.failure,
		Unread: []unread{}, Skipped: []unread{}, Unreadable: []unread{}, Foreign: []unread{}, Intervals: []interval{}, Entries: []entry{}, FailingOnMain: []mainFailure{}, Diagnosis: []diagnosis{}}
	if len(o.assumed) > 0 {
		ev.Rehearsal = &rehearsal{AssumedOnMain: slices.Sorted(slices.Values(o.assumed))}
	}
	if o.join == joinTarget {
		ev.Control = "target-only-join"
	}
	slices.SortFunc(files, func(a, b *rowsFile) int { return a.From.Compare(b.From) })
	// Each reading continues the one before it, so the earliest of the window's can start before
	// the window: it counts toward the window's coverage, and its runs created before the window
	// are no part of it (below).
	cursor := o.from
	var held []*rowsFile
	for _, f := range files {
		if f.Version != rowsVersion || f.Repository != o.repository {
			return nil, fmt.Errorf("rows of %s..%s: version %d of %s, want version %d of %s", f.From.Format(time.RFC3339), f.Through.Format(time.RFC3339), f.Version, f.Repository, rowsVersion, o.repository)
		}
		if f.Through.After(o.through) || !f.From.Before(f.Through) {
			return nil, fmt.Errorf("rows of %s..%s reach past the window's end %s", f.From.Format(time.RFC3339), f.Through.Format(time.RFC3339), o.through.Format(time.RFC3339))
		}
		if !f.Through.After(o.from) {
			continue
		}
		if len(held) > 0 && f.From.Before(held[len(held)-1].Through) {
			return nil, fmt.Errorf("rows of %s..%s overlap the rows before them", f.From.Format(time.RFC3339), f.Through.Format(time.RFC3339))
		}
		if f.From.After(cursor) {
			ev.Unread = append(ev.Unread, unread{Reason: fmt.Sprintf("no rows of %s..%s", cursor.Format(time.RFC3339), f.From.Format(time.RFC3339))})
		}
		cursor = f.Through
		held = append(held, f)
	}
	files = held
	// A run one reading names unread because the API budget refused it is read by a later one.
	readBy := map[int64]int{}
	for i, f := range files {
		for _, r := range f.Runs {
			readBy[r.ID] = i
		}
	}
	for i, f := range files {
		ev.Intervals = append(ev.Intervals, interval{From: f.From, Through: f.Through, CollectedAt: f.CollectedAt, Complete: f.Complete,
			Explicit: f.Explicit, Runs: len(f.Runs), Invocations: len(f.Invocations)})
		for _, u := range f.Unread {
			if j, read := readBy[u.Run]; u.Run != 0 && read && j != i {
				continue
			}
			ev.Unread = append(ev.Unread, u)
		}
		ev.Skipped = append(ev.Skipped, f.Skipped...)
		ev.Unreadable = append(ev.Unreadable, f.Unreadable...)
		ev.Foreign = append(ev.Foreign, f.Foreign...)
		if !f.Complete && len(f.Unread) == 0 {
			ev.Unread = append(ev.Unread, unread{Reason: fmt.Sprintf("the rows of %s..%s say they are incomplete and name nothing unread", f.From.Format(time.RFC3339), f.Through.Format(time.RFC3339))})
		}
	}
	if cursor.Before(o.through) {
		ev.Unread = append(ev.Unread, unread{Reason: fmt.Sprintf("no rows of %s..%s", cursor.Format(time.RFC3339), o.through.Format(time.RFC3339))})
	}
	ev.Complete = len(ev.Unread) == 0
	// The runs the newest reading read, its own and the ones it carried: each failure of theirs is
	// judged, whenever its attempt started.
	newestRuns := map[int64]bool{}
	if len(files) > 0 {
		for _, r := range files[len(files)-1].Runs {
			newestRuns[r.ID] = true
		}
	}

	assumed := map[string]bool{}
	for _, sha := range o.assumed {
		assumed[sha] = true
	}
	mainCommit := func(r *runFacts) string {
		if r.MainCommit != "" {
			return r.MainCommit
		}
		if assumed[r.HeadSHA] {
			return r.HeadSHA
		}
		return ""
	}
	join := func(tk targetKey) targetKey {
		if o.join == joinTarget {
			return targetKey{target: tk.target}
		}
		return tk
	}
	bound := map[targetKey][]observation{}
	passes := map[targetKey][]observation{}
	var failures []observation
	for _, f := range files {
		runs := map[int64]*runFacts{}
		for i := range f.Runs {
			runs[f.Runs[i].ID] = &f.Runs[i]
		}
		for i := range f.Invocations {
			inv := &f.Invocations[i]
			run := runs[inv.Run]
			if run == nil {
				return nil, fmt.Errorf("rows of %s..%s: an invocation of run %d, which the file does not list", f.From.Format(time.RFC3339), f.Through.Format(time.RFC3339), inv.Run)
			}
			for j := range inv.Rows {
				obs := observation{run: run, inv: inv, row: &inv.Rows[j]}
				// An attempt that started outside the window gives no observation: neither an
				// older pass nor an older failure enters the evidence.
				if at := obs.at(); at.Before(o.from) || !at.Before(o.through) {
					continue
				}
				r := obs.row
				tk := targetKey{r.Result.Label, r.Key}
				keyed := execlog.IsSHA256Hex(r.Key)
				if keyed && r.Source != results.SourceLocalCache && mainCommit(run) != "" {
					bound[tk] = append(bound[tk], obs)
				}
				if !r.Executed() {
					continue
				}
				// A cut invocation gives no witness, a pass as little as a failure.
				if keyed && r.Passed() && obs.inv.Whole {
					passes[join(tk)] = append(passes[join(tk)], obs)
				}
				if r.Failed() {
					failures = append(failures, obs)
				}
			}
		}
	}
	byStart := func(a, b observation) int {
		return cmp.Or(a.row.Start.Compare(b.row.Start), cmp.Compare(a.run.ID, b.run.ID), cmp.Compare(a.inv.Artifact, b.inv.Artifact), cmp.Compare(a.row.Event, b.row.Event))
	}
	slices.SortFunc(failures, byStart)
	confirmed := map[targetKey][]observation{}
	onMainFailures := map[targetKey][]observation{}
	for _, f := range failures {
		r := f.row
		tk := targetKey{r.Result.Label, r.Key}
		reason := ""
		switch {
		case !execlog.IsSHA256Hex(r.Key):
			reason = "its key is unknown: " + r.KeyReason
		case !f.inv.Whole:
			reason = "its invocation's build events stop before BuildFinished, so the 80% rule cannot be read"
		case f.inv.Executed >= 10 && f.inv.Failed*5 > f.inv.Executed*4:
			reason = fmt.Sprintf("%d of the %d test actions its invocation executed did not pass (the 80%% rule)", f.inv.Failed, f.inv.Executed)
		case len(bound[tk]) == 0:
			reason = "no run on main shows this key"
		}
		if reason == "" {
			onMainFailures[tk] = append(onMainFailures[tk], f)
		}
		// The failure window is the failed attempt's own, and every failure of a run the newest
		// reading read is judged too: a run the reading before left pending was created before
		// that reading's end, and some of its attempts can have started before it, which no
		// earlier reading judged.
		if f.at().Before(o.failure) && !newestRuns[f.run.ID] {
			continue
		}
		if reason == "" && len(passes[join(tk)]) == 0 {
			reason = "no executed pass at this key in the window"
		}
		d := diagnosis{Target: r.Result.Label, InputKey: r.Key, Confirmed: reason == "", Reason: reason, Failure: f.witness(mainCommit(f.run))}
		if reason == "" {
			d.Reason = "confirmed"
			confirmed[tk] = append(confirmed[tk], f)
		}
		ev.Diagnosis = append(ev.Diagnosis, d)
	}
	for tk, failed := range confirmed {
		first := failed[0]
		passed := preferred(passes[join(tk)], first.run.ID)
		keyRow := preferred(bound[tk], first.run.ID)
		main := mainCommit(keyRow.run)
		e := entry{Target: tk.target, InputKey: tk.key, MainCommit: main, KeyRow: keyRow.witness(main),
			Failed: first.witness(mainCommit(first.run)), Passed: passed.witness(mainCommit(passed.run))}
		e.ExcludedRuns = slices.Compact(slices.Sorted(slices.Values([]int64{first.run.ID, passed.run.ID, keyRow.run.ID})))
		for _, end := range []time.Time{first.row.End(), passed.row.End(), keyRow.row.End()} {
			if end.After(e.EvidenceEnd) {
				e.EvidenceEnd = end
			}
		}
		ev.Entries = append(ev.Entries, e)
	}
	for tk, failed := range onMainFailures {
		first := failed[0]
		for _, f := range failed {
			if c := cmp.Or(f.run.CreatedAt.Compare(first.run.CreatedAt), cmp.Compare(f.run.ID, first.run.ID)); c < 0 {
				first = f
			}
		}
		ev.FailingOnMain = append(ev.FailingOnMain, mainFailure{Target: tk.target, InputKey: tk.key, SinceRun: first.run.ID, Since: first.witness(mainCommit(first.run))})
	}
	slices.SortFunc(ev.Entries, func(a, b entry) int {
		return cmp.Or(cmp.Compare(a.Target, b.Target), cmp.Compare(a.InputKey, b.InputKey))
	})
	slices.SortFunc(ev.FailingOnMain, func(a, b mainFailure) int {
		return cmp.Or(cmp.Compare(a.Target, b.Target), cmp.Compare(a.InputKey, b.InputKey))
	})
	slices.SortFunc(ev.Unread, func(a, b unread) int {
		return cmp.Or(cmp.Compare(a.Run, b.Run), cmp.Compare(a.Artifact, b.Artifact), cmp.Compare(a.Reason, b.Reason))
	})
	return ev, nil
}

// preferred is the witness of pool a confirmation names: one of run, the failure's run, where pool
// holds one, and of those the latest start, the earliest listed on a tie.
func preferred(pool []observation, run int64) observation {
	best := pool[0]
	for _, o := range pool[1:] {
		sameRun, bestSameRun := o.run.ID == run, best.run.ID == run
		if sameRun && !bestSameRun || sameRun == bestSameRun && o.row.Start.After(best.row.Start) {
			best = o
		}
	}
	return best
}

// previousRows reads the readings that came before the earliest file of have, back over the
// window's start, by the reading each continued (continues_from): collect chose that reading, so
// the chain is the one collect read. Each must be a reading of the daily workflow on main that ends
// where the reading after it starts. A link it cannot read or that breaks the chain is unread, and
// analyze names the part of the window no reading covers.
func previousRows(ctx context.Context, client *gh.Client, scratch string, from, through time.Time, have []*rowsFile) ([]*rowsFile, []unread) {
	if len(have) == 0 {
		return nil, nil
	}
	earliest := slices.MinFunc(have, func(a, b *rowsFile) int { return a.From.Compare(b.From) })
	start, next := earliest.From, earliest.ContinuesFrom
	var out []*rowsFile
	for next != 0 && start.After(from) {
		f, err := dailyReading(ctx, client, scratch, next)
		if err == nil && !f.Through.Equal(start) {
			err = fmt.Errorf("it reads %s..%s, which does not end where the reading after it starts, %s", f.From.Format(time.RFC3339), f.Through.Format(time.RFC3339), start.Format(time.RFC3339))
		}
		if err != nil {
			return out, []unread{{Artifact: next, Name: rowsArtifact, Reason: "the reading continued: " + err.Error()}}
		}
		out = append(out, f)
		start, next = f.From, f.ContinuesFrom
	}
	return out, nil
}

// dailyReading reads the rows of the ci-test-rows artifact id, which must be a reading of the
// daily workflow on main of this repository.
func dailyReading(ctx context.Context, client *gh.Client, scratch string, id int64) (*rowsFile, error) {
	a, err := client.ArtifactByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.Name != rowsArtifact || a.Expired || a.WorkflowRun.HeadBranch != "main" || a.WorkflowRun.RepositoryID != a.WorkflowRun.HeadRepositoryID {
		return nil, fmt.Errorf("artifact %d is %q of branch %q, expired %v: no kept reading on main", id, a.Name, a.WorkflowRun.HeadBranch, a.Expired)
	}
	run, err := client.Run(ctx, a.WorkflowRun.ID)
	if err != nil {
		return nil, err
	}
	if run.Path != dailyWorkflow || run.HeadBranch != "main" || run.Fork() {
		return nil, fmt.Errorf("artifact %d comes from run %d of %s on %s, not the daily reading on main", id, run.ID, run.Path, run.HeadBranch)
	}
	f := &rowsFile{}
	if err := readArtifactJSON(ctx, client, scratch, *a, rowsMember, f); err != nil {
		return nil, err
	}
	if len(f.Explicit) > 0 {
		return nil, fmt.Errorf("artifact %d is a rehearsal's rows", id)
	}
	return f, nil
}

// readArtifactJSON downloads an artifact and decodes its one JSON member.
func readArtifactJSON(ctx context.Context, client *gh.Client, scratch string, a gh.Artifact, member string, v any) error {
	f, err := os.CreateTemp(scratch, "artifact-*.zip")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	defer os.Remove(name)
	if err := client.Download(ctx, a, name); err != nil {
		return err
	}
	z, err := zip.OpenReader(name)
	if err != nil {
		return err
	}
	defer z.Close()
	for _, m := range z.File {
		if m.Name != member {
			continue
		}
		raw, err := readMember(m, 1<<30)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, v); err != nil {
			return fmt.Errorf("%s: %w", member, err)
		}
		return nil
	}
	return errors.New("the artifact holds no " + member)
}

// summarize is the reading's Markdown summary.
func summarize(ev *evidence) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Flaky tests at main's key, %s to %s\n\n", ev.ReadFrom.Format(time.RFC3339), ev.ReadThrough.Format(time.RFC3339))
	if ev.Rehearsal != nil {
		fmt.Fprintf(&b, "A rehearsal: it took %s as main's. No publisher takes it.\n\n", strings.Join(ev.Rehearsal.AssumedOnMain, ", "))
	}
	if ev.Control != "" {
		fmt.Fprintf(&b, "A control (%s): no publisher takes it.\n\n", ev.Control)
	}
	fmt.Fprintf(&b, "Complete: %v. %d confirmations, %d targets and keys failing on main, %d failures since %s diagnosed, %d sources unread.\n\n",
		ev.Complete, len(ev.Entries), len(ev.FailingOnMain), len(ev.Diagnosis), ev.FailuresFrom.Format(time.RFC3339), len(ev.Unread))
	if len(ev.Entries) > 0 {
		b.WriteString("| Target | Key | Failed | Passed | Main commit |\n| --- | --- | --- | --- | --- |\n")
		for _, e := range ev.Entries {
			fmt.Fprintf(&b, "| `%s` | `%.12s` | run %d attempt %d | run %d attempt %d | `%.12s` |\n", e.Target, e.InputKey, e.Failed.Run, e.Failed.Result.Attempt, e.Passed.Run, e.Passed.Result.Attempt, e.MainCommit)
		}
		b.WriteString("\n")
	}
	reasons := map[string]int{}
	for _, d := range ev.Diagnosis {
		reason := d.Reason
		if strings.HasPrefix(reason, "its key is unknown") {
			reason = "its key is unknown"
		} else if strings.HasSuffix(reason, "(the 80% rule)") {
			reason = "the 80% rule"
		}
		reasons[reason]++
	}
	if len(reasons) > 0 {
		b.WriteString("| Failures by reason | Count |\n| --- | ---: |\n")
		for _, reason := range slices.Sorted(func(yield func(string) bool) {
			for r := range reasons {
				if !yield(r) {
					return
				}
			}
		}) {
			fmt.Fprintf(&b, "| %s | %d |\n", reason, reasons[reason])
		}
		b.WriteString("\n")
	}
	const shown = 50
	if len(ev.Unread) > 0 {
		fmt.Fprintf(&b, "Unread sources (%d):\n\n", len(ev.Unread))
		for i, u := range ev.Unread {
			if i == shown {
				fmt.Fprintf(&b, "- and %d more, in main-confirmed.json\n", len(ev.Unread)-shown)
				break
			}
			fmt.Fprintf(&b, "- %s\n", describeUnread(u))
		}
	}
	return b.String()
}

func describeUnread(u unread) string {
	var where []string
	if u.Run != 0 {
		where = append(where, "run "+strconv.FormatInt(u.Run, 10))
	}
	if u.Artifact != 0 {
		where = append(where, fmt.Sprintf("artifact %s (%d)", u.Name, u.Artifact))
	}
	if len(where) == 0 {
		return u.Reason
	}
	return strings.Join(where, ", ") + ": " + u.Reason
}
