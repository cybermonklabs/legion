package main

// collect reads the test results of one interval of ci.yaml runs into a rows file: the daily
// flaky-test reading's own record of the interval, which analyze joins with the readings before it
// over a week.
//
// The population an interval's rows hold: every bazel-bep-* artifact of each run whose head commit
// is on main, or whose tested tree is the tree of a commit on main (a staging or train run whose
// tested tree landed); and, of every other run that did not succeed, the bazel-bep-* artifacts of
// each job that failed. A run of a fork is no part of it. Every artifact of the population that
// cannot be read is named in the file's unread list with its reason, and the file is complete only
// when that list is empty. An invocation a cancelled run stopped before Bazel finished its files is
// no evidence, and is named in the skipped list instead.
//
// A reading continues the one before it (--continue): its interval starts where that reading's
// ended, and it reads the runs that reading left pending too. A run is pending when it had not
// completed by the cutoff, when the API budget refused a call it needed, when GitHub answered none
// of the tries of one, or when the reading reached its time limit before starting it: collect never
// waits for the budget's reset, which would hold a runner to do nothing, so it leaves the rest to
// the next reading, and names each run it left unread until a later reading reads it.
//
// An invocation tested its run's head commit, or, in a pull-request run, the merge commit of that
// head into its base that GitHub checks out; that commit's tree alone decides whether a
// pull-request run tested a tree of main.

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
	gh "github.com/sjawhar/legion/tools/bazelci/github"
	"github.com/sjawhar/legion/tools/bazelci/results"
)

// rowsVersion is the version of the rows file collect writes and analyze reads.
const rowsVersion = 1

// mainHistory is how far before an interval's start collect lists main's commits: a run of the
// interval can test main's head of a week ago, as a dispatch on main does after a quiet week.
const mainHistory = 8 * 24 * time.Hour

// rowsFile is one interval's rows.
type rowsFile struct {
	Version    int       `json:"version"`
	Repository string    `json:"repository"`
	From       time.Time `json:"from"`
	Through    time.Time `json:"through"`
	// Explicit names the runs of a rehearsal, read whole whatever their head; such a file holds
	// those runs alone, not the interval's population.
	Explicit []int64 `json:"explicit_runs,omitempty"`
	// ContinuesFrom is the ci-test-rows artifact of the reading this one continues, 0 for none.
	ContinuesFrom int64            `json:"continues_from,omitempty"`
	CollectedAt   time.Time        `json:"collected_at"`
	Complete      bool             `json:"complete"`
	Unread        []unread         `json:"unread"`
	Runs          []runFacts       `json:"runs"`
	Invocations   []invocationRows `json:"invocations"`
	// Pending are the runs this reading listed and left to the next one.
	Pending []pendingRun `json:"pending"`
	// Foreign names the build events of the population no bazel-shards invocation wrote, which
	// nothing binds to their run: they are no source of the population, so the file is complete
	// without them.
	Foreign []unread `json:"foreign"`
	// Skipped names the invocations of a cancelled run that Bazel did not finish writing: the run
	// was stopped, so they hold no evidence, and the file is complete without them.
	Skipped []unread `json:"skipped"`
	// Unreadable names the invocations of a run that concluded without being cancelled (failure,
	// timed_out, success or any other conclusion) whose files Bazel did not finish (a cut or id-less
	// log, a leg that failed before Bazel started, an evidence attempt that died): the run is over
	// and its artifact final, so no later read can read them, and the file is complete without them.
	Unreadable []unread    `json:"unreadable"`
	Cost       collectCost `json:"cost"`
}

// pendingRun is a run a reading listed and did not read: it had not completed by the cutoff, the
// API budget refused a call it needed, GitHub answered none of the tries of one, or the reading's
// time ran out. The next reading reads it.
type pendingRun struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Reason    string    `json:"reason"`
}

// unread names a source of the population that was not read, and why.
type unread struct {
	Run      int64  `json:"run,omitempty"`
	Artifact int64  `json:"artifact,omitempty"`
	Name     string `json:"name,omitempty"`
	Reason   string `json:"reason"`
}

// runFacts are a run's facts as GitHub's API gave them, never as a downloaded file asserts them.
type runFacts struct {
	ID         int64     `json:"id"`
	Attempt    int       `json:"run_attempt"`
	Event      string    `json:"event"`
	HeadBranch string    `json:"head_branch"`
	HeadSHA    string    `json:"head_sha"`
	HeadTree   string    `json:"head_tree"`
	CreatedAt  time.Time `json:"created_at"`
	Conclusion string    `json:"conclusion"`
	// TestedCommit and TestedTree are, for a pull-request run, the commit its invocations tested,
	// the merge of its head into its base, and that commit's tree (bindTested).
	TestedCommit string `json:"tested_commit,omitempty"`
	TestedTree   string `json:"tested_tree,omitempty"`
	// MainCommit is the commit of main whose tree the run tested: its head commit (MainBy head),
	// or the earliest listed commit of main with the tree it tested (MainBy tree). A pull-request
	// run's is read from its tested commit alone, never from its head. Empty for a run whose tree
	// main never held in the commits listed.
	MainCommit string `json:"main_commit,omitempty"`
	MainBy     string `json:"main_by,omitempty"`
	// Read is what of the run is in the population: whole, failed-jobs or none.
	Read       string   `json:"read"`
	FailedJobs []string `json:"failed_jobs,omitempty"`
}

// invocationRows is one invocation directory of one artifact, and its rows.
type invocationRows struct {
	Run int64 `json:"run"`
	// RunAttempt is the GitHub run attempt the invocation ran in, from its invocation.json, held
	// to at most the run's attempt GitHub gives.
	RunAttempt     int    `json:"run_attempt"`
	Artifact       int64  `json:"artifact"`
	ArtifactName   string `json:"artifact_name"`
	ArtifactSHA256 string `json:"artifact_sha256"`
	// Directory is the invocation's directory inside the artifact, "" for its root.
	Directory string `json:"directory"`
	// Commit is the commit the invocation tested: the run's head, or its merge commit.
	Commit string `json:"tested_commit"`
	results.Invocation
}

// collectOptions are collect's settings.
type collectOptions struct {
	repository    string
	from, through time.Time
	runs          []int64
	// carried are the runs the reading continued left pending, and continuesFrom its artifact.
	carried       []pendingRun
	continuesFrom int64
	// stopAt is when the reading starts no more runs, zero for no limit.
	stopAt  time.Time
	workers int
	scratch string
}

func collectCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("collect", flag.ContinueOnError)
	repository := flags.String("repository", os.Getenv("GITHUB_REPOSITORY"), "owner/name of the repository")
	through := flags.String("through", "", "end of the interval, RFC 3339 (default: today's 00:00Z)")
	hours := flags.Int("hours", 24, "length of the interval in hours, where it continues no reading (the first reading of a chain too)")
	cont := flags.Bool("continue", false, "start the interval where the newest reading of "+dailyWorkflow+" on main ended, and read the runs it left pending too")
	out := flags.String("out", "", "rows file to write")
	workers := flags.Int("workers", 4, "runs read at once")
	stopAfter := flags.Duration("stop-after", 0, "start no run after this long, and leave the rest to the next reading; 0 for no limit")
	var runs runList
	flags.Var(&runs, "run", "a rehearsal: read this run whole, whatever its head (repeatable); the interval is the file's label only")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *out == "" || *repository == "" || *hours < 1 || *workers < 1 || *cont && len(runs) > 0 {
		return 2, fmt.Errorf("collect takes --out, --repository, --hours of at least 1, --workers of at least 1, --continue or --run but not both, and no arguments")
	}
	// The daily reading on main is one chain: a reading of its own interval there would join it,
	// and the next reading would continue from it, leaving the runs the chain left pending unread.
	if !*cont && len(runs) == 0 && os.Getenv("GITHUB_REF") == "refs/heads/main" && os.Getenv("GITHUB_WORKFLOW_REF") == *repository+"/"+dailyWorkflow+"@refs/heads/main" {
		return 2, fmt.Errorf("the daily reading on main continues the last reading (--continue); a reading of days of its own runs on another branch")
	}
	end, err := intervalEnd(*through, time.Now())
	if err != nil {
		return 2, err
	}
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		return 2, fmt.Errorf("collect reads with GITHUB_TOKEN, which is empty")
	}
	scratch, err := os.MkdirTemp("", "ci-test-results-collect-")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(scratch)
	client := gh.NewClient(gh.DefaultAPI(), *repository, token)
	client.KeepBudget(gh.SharedFloor)
	o := collectOptions{repository: *repository, from: end.Add(-time.Duration(*hours) * time.Hour), through: end, runs: runs, workers: *workers, scratch: scratch}
	if *stopAfter > 0 {
		o.stopAt = time.Now().Add(*stopAfter)
	}
	if *cont {
		previous, artifact, err := previousReading(ctx, client, scratch)
		if err != nil {
			return 1, err
		}
		if previous != nil {
			if !previous.Through.Before(end) {
				return 1, fmt.Errorf("the newest reading, artifact %d, already reads through %s", artifact, previous.Through.Format(time.RFC3339))
			}
			o.from, o.carried, o.continuesFrom = previous.Through, previous.Pending, artifact
		}
	}
	file, err := collect(ctx, client, o, time.Now)
	if err != nil {
		return 1, err
	}
	if err := writeJSON(*out, file); err != nil {
		return 1, err
	}
	c := file.Cost
	fmt.Printf("collect: %s to %s, %d runs read, %d invocations, %d unread, %d skipped, %d unreadable, %d foreign, %d pending; complete %v. %.0f s: %d API calls, %d artifacts of %.0f MiB downloaded in %.0f s and read in %.0f s (each summed over %d workers)\n",
		file.From.Format(time.RFC3339), file.Through.Format(time.RFC3339), len(file.Runs), len(file.Invocations), len(file.Unread), len(file.Skipped), len(file.Unreadable), len(file.Foreign), len(file.Pending), file.Complete,
		c.Seconds, c.APICalls, c.Artifacts, float64(c.DownloadedBytes)/(1<<20), c.DownloadSeconds, c.ReadSeconds, *workers)
	byEndpoint := make([]string, 0, len(c.CallsByEndpoint))
	for _, name := range slices.Sorted(maps.Keys(c.CallsByEndpoint)) {
		byEndpoint = append(byEndpoint, fmt.Sprintf("%s %d", name, c.CallsByEndpoint[name]))
	}
	fmt.Printf("collect: API calls by endpoint: %s\n", strings.Join(byEndpoint, ", "))
	if c.Left != "" {
		fmt.Printf("collect: %s; read %d of %d runs; the rest at the next run\n", c.Left, len(file.Runs), c.Runs)
	}
	return 0, nil
}

// runList is a repeatable --run flag.
type runList []int64

func (r *runList) String() string { return fmt.Sprint(*r) }

func (r *runList) Set(value string) error {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("a run id is a positive number, not %q", value)
	}
	*r = append(*r, id)
	return nil
}

// intervalEnd is the interval's end the flag names, or the start of today in UTC. An end after now
// is refused: its rows would miss the runs still to come, and its cutoff would follow its upload.
func intervalEnd(flag string, now time.Time) (time.Time, error) {
	if flag == "" {
		return now.UTC().Truncate(24 * time.Hour), nil
	}
	t, err := time.Parse(time.RFC3339, flag)
	if err != nil {
		return time.Time{}, fmt.Errorf("--through: %w", err)
	}
	if t.After(now) {
		return time.Time{}, fmt.Errorf("--through %s is after now", flag)
	}
	return t.UTC(), nil
}

// collectCost is what a reading spent, so that a slow one says where its time went. The download
// and read times are summed over the workers that ran at once.
type collectCost struct {
	Seconds  float64 `json:"seconds"`
	APICalls int     `json:"api_calls"`
	// CallsByEndpoint splits APICalls by the endpoint each call went to (github.endpoints).
	CallsByEndpoint map[string]int `json:"calls_by_endpoint"`
	Artifacts       int            `json:"artifacts"`
	DownloadedBytes int64          `json:"downloaded_bytes"`
	DownloadSeconds float64        `json:"download_seconds"`
	ReadSeconds     float64        `json:"read_seconds"`
	// Runs counts the completed runs the reading had to read; Left is why it left the first of
	// those it did not read to the next reading, "" where it read them all.
	Runs int    `json:"runs"`
	Left string `json:"left,omitempty"`
}

// meter sums the artifact costs the workers report.
type meter struct {
	mu   sync.Mutex
	cost collectCost
}

func (m *meter) artifact(bytes int64, download, read time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cost.Artifacts++
	m.cost.DownloadedBytes += bytes
	m.cost.DownloadSeconds += download.Seconds()
	m.cost.ReadSeconds += read.Seconds()
}

// runRead is what one worker made of one completed run.
type runRead struct {
	facts       runFacts
	invocations []invocationRows
	unread      []unread
	foreign     []unread
	skipped     []unread
	unreadable  []unread
	// left says why the run is left to the next reading, "" where it was read: the API budget
	// refused a call it needed, GitHub answered none of the tries of one, or the reading reached
	// its time limit before starting it.
	left string
}

// collect reads the interval's population and the runs carried from the reading it continues. It
// fails only when it cannot list main's commits or the interval's runs; each other source it
// cannot read is named unread. A run that had not completed by the cutoff is pending; so is a run
// left because the API budget refused a call it needed, because GitHub answered none of the tries
// of one, or because the reading reached its time limit before starting it, and such a run is
// also unread until a later reading reads it.
func collect(ctx context.Context, client *gh.Client, o collectOptions, now func() time.Time) (*rowsFile, error) {
	file := &rowsFile{Version: rowsVersion, Repository: o.repository, From: o.from, Through: o.through, Explicit: o.runs, ContinuesFrom: o.continuesFrom,
		Unread: []unread{}, Runs: []runFacts{}, Invocations: []invocationRows{}, Pending: []pendingRun{}, Foreign: []unread{}, Skipped: []unread{}, Unreadable: []unread{}}
	start := now()
	spent := &meter{}
	leave := func(id int64, created time.Time, reason string) {
		if spent.cost.Left == "" {
			spent.cost.Left = reason
		}
		file.Pending = append(file.Pending, pendingRun{ID: id, CreatedAt: created, Reason: reason})
		file.Unread = append(file.Unread, unread{Run: id, Reason: reason + "; the next reading reads it"})
	}
	commits, err := client.BranchCommits(ctx, "main", o.from.Add(-mainHistory))
	if err != nil {
		return nil, fmt.Errorf("main's commits: %w", err)
	}
	tested := &testedCommits{client: client, done: map[string]testedAnswer{}}
	var listed []gh.Run
	ids := slices.Clone(o.runs)
	created := map[int64]time.Time{}
	if len(o.runs) == 0 {
		if listed, err = client.WorkflowRuns(ctx, "ci.yaml", o.from, o.through); err != nil {
			return nil, fmt.Errorf("the interval's ci.yaml runs: %w", err)
		}
		for _, p := range o.carried {
			if !slices.ContainsFunc(listed, func(r gh.Run) bool { return r.ID == p.ID }) {
				ids, created[p.ID] = append(ids, p.ID), p.CreatedAt
			}
		}
	}
	for _, id := range ids {
		if !o.stopAt.IsZero() && now().After(o.stopAt) {
			leave(id, created[id], "the reading reached its time limit before it")
			continue
		}
		run, err := client.Run(ctx, id)
		switch {
		case leftOver(err):
			spent.cost.Runs++
			leave(id, created[id], err.Error())
		case err != nil:
			file.Unread = append(file.Unread, unread{Run: id, Reason: err.Error()})
		default:
			listed = append(listed, *run)
		}
	}
	slices.SortFunc(listed, func(a, b gh.Run) int { return cmp.Compare(a.ID, b.ID) })
	var completed []gh.Run
	for _, run := range listed {
		if run.Path != gh.CIWorkflow || run.Fork() {
			continue
		}
		if run.Status != "completed" {
			file.Pending = append(file.Pending, pendingRun{ID: run.ID, CreatedAt: run.CreatedAt, Reason: "it had not completed by the cutoff (" + run.Status + ")"})
			continue
		}
		completed = append(completed, run)
	}
	// Each worker reads whole runs: their jobs, their artifact lists and their artifacts.
	reads := make([]runRead, len(completed))
	work := make(chan int)
	var wg sync.WaitGroup
	for range o.workers {
		wg.Go(func() {
			for i := range work {
				if !o.stopAt.IsZero() && now().After(o.stopAt) {
					run := completed[i]
					reads[i] = runRead{facts: runFacts{ID: run.ID, CreatedAt: run.CreatedAt}, left: "the reading reached its time limit before it"}
					continue
				}
				reads[i] = readRun(ctx, client, tested, spent, o, commits, completed[i])
			}
		})
	}
	for i := range completed {
		work <- i
	}
	close(work)
	wg.Wait()
	spent.cost.Runs += len(completed)
	for _, r := range reads {
		if r.left != "" {
			leave(r.facts.ID, r.facts.CreatedAt, r.left)
			continue
		}
		file.Runs = append(file.Runs, r.facts)
		file.Invocations = append(file.Invocations, r.invocations...)
		file.Unread = append(file.Unread, r.unread...)
		file.Foreign = append(file.Foreign, r.foreign...)
		file.Skipped = append(file.Skipped, r.skipped...)
		file.Unreadable = append(file.Unreadable, r.unreadable...)
	}
	slices.SortFunc(file.Invocations, func(a, b invocationRows) int {
		return cmp.Or(cmp.Compare(a.Run, b.Run), cmp.Compare(a.Artifact, b.Artifact), cmp.Compare(a.Directory, b.Directory))
	})
	file.Unread = append(file.Unread, bindTested(ctx, file, tested, commits)...)
	slices.SortFunc(file.Unread, func(a, b unread) int {
		return cmp.Or(cmp.Compare(a.Run, b.Run), cmp.Compare(a.Artifact, b.Artifact), cmp.Compare(a.Reason, b.Reason))
	})
	slices.SortFunc(file.Pending, func(a, b pendingRun) int { return cmp.Compare(a.ID, b.ID) })
	file.CollectedAt = now().UTC()
	file.Complete = len(file.Unread) == 0
	file.Cost = spent.cost
	file.Cost.Seconds = file.CollectedAt.Sub(start).Seconds()
	file.Cost.APICalls = client.Calls()
	file.Cost.CallsByEndpoint = client.CallsByEndpoint()
	return file, nil
}

// readRun reads one completed run: whole where it tested a tree of main or is a rehearsal's, its
// failed jobs' artifacts where it did not succeed. It stops at the first call the API budget
// refuses or GitHub never answers (leftOver). A pull-request run tested no commit of its own but
// the merge of its head: for one it reads, it learns that commit from the commit its reusable
// workflows were called at, and reads it whole where that commit's tree is main's. It reads a
// pull-request run whose jobs all passed not at all, which spares one call for each, and
// bindTested says from its invocations alone whether a run it read tested a tree of main.
func readRun(ctx context.Context, client *gh.Client, tested *testedCommits, spent *meter, o collectOptions, commits []gh.Commit, run gh.Run) runRead {
	r := runRead{facts: runFacts{ID: run.ID, Attempt: run.RunAttempt, Event: run.Event, HeadBranch: run.HeadBranch, HeadSHA: run.HeadSHA,
		CreatedAt: run.CreatedAt, Conclusion: run.Conclusion, Read: "none"}}
	if run.HeadCommit != nil {
		r.facts.HeadTree = run.HeadCommit.TreeID
	}
	if run.Event != "pull_request" {
		r.facts.MainCommit, r.facts.MainBy = onMain(commits, r.facts.HeadSHA, r.facts.HeadTree)
	}
	// failed names the source a call could not read, unless the call is left to the next reading.
	failed := func(source string, err error) {
		if leftOver(err) {
			r.left = err.Error()
			return
		}
		r.unread = append(r.unread, unread{Run: run.ID, Reason: source + ": " + err.Error()})
	}
	var failedJobs []failedJob
	switch {
	case len(o.runs) > 0 || r.facts.MainCommit != "":
		r.facts.Read = "whole"
	case run.Conclusion == "failure" || run.Conclusion == "cancelled" || run.Conclusion == "timed_out":
		// Each attempt's failed jobs, each with its own time: a re-run job that failed before its
		// upload leaves the earlier attempt's artifact in place, created in that attempt's window.
		for attempt := 1; attempt <= max(run.RunAttempt, 1); attempt++ {
			jobs, err := client.Jobs(ctx, run.ID, attempt)
			if err != nil {
				failed(fmt.Sprintf("its attempt %d's jobs", attempt), err)
				return r
			}
			for _, j := range jobs {
				if j.Conclusion == "failure" || j.Conclusion == "timed_out" {
					if !slices.Contains(r.facts.FailedJobs, j.Name) {
						r.facts.FailedJobs = append(r.facts.FailedJobs, j.Name)
					}
					failedJobs = append(failedJobs, newFailedJob(j))
				}
			}
		}
		if len(failedJobs) > 0 {
			r.facts.Read = "failed-jobs"
		}
	}
	if r.facts.Read == "none" {
		return r
	}
	if sha := run.CheckedOut(); run.Event == "pull_request" && r.facts.Read == "failed-jobs" && sha != "" {
		// check keeps its answer, which then binds the run's invocations; a commit it refuses
		// is named unread when an invocation names it.
		tree, err := tested.check(ctx, r.facts, sha)
		if leftOver(err) {
			r.left = err.Error()
			return r
		}
		if err == nil {
			if main, by := onMain(commits, sha, tree); main != "" {
				r.facts.Read = "whole"
				r.facts.MainCommit, r.facts.MainBy = main, by
			}
		}
	}
	artifacts, err := client.Artifacts(ctx, run.ID)
	if err != nil {
		failed("its artifacts", err)
		return r
	}
	for _, a := range artifacts {
		if !strings.HasPrefix(a.Name, "bazel-bep-") {
			continue
		}
		if r.facts.Read == "failed-jobs" && !slices.ContainsFunc(failedJobs, func(j failedJob) bool { return j.uploaded(a) }) {
			continue
		}
		if a.Expired {
			r.unread = append(r.unread, unread{Run: run.ID, Artifact: a.ID, Name: a.Name, Reason: "expired"})
			continue
		}
		read := readArtifact(ctx, client, tested, spent, o.scratch, r.facts, a)
		if read.left != "" {
			r.left = read.left
			return r
		}
		r.invocations = append(r.invocations, read.invocations...)
		r.unread = append(r.unread, read.unread...)
		r.foreign = append(r.foreign, read.foreign...)
		r.skipped = append(r.skipped, read.skipped...)
		r.unreadable = append(r.unreadable, read.unreadable...)
	}
	return r
}

// failedJob is a failed job of a run read for its failed jobs, and what picks its artifacts.
type failedJob struct {
	prefix             string
	leg                string
	started, completed time.Time
}

// legJob is a job's name that names its leg, as ".github/ci/configurations.json"'s catalog check
// holds a job named "(leg ${{ matrix.leg }})" to upload only that leg's artifacts.
var legJob = regexp.MustCompile(`\(leg ([0-9]+)\)$`)

// newFailedJob is what picks the artifacts of the failed job j.
func newFailedJob(j gh.Job) failedJob {
	caller, _, _ := strings.Cut(j.Name, " / ")
	f := failedJob{prefix: "bazel-bep-" + caller + "-", started: j.StartedAt, completed: j.CompletedAt}
	if m := legJob.FindStringSubmatch(j.Name); m != nil {
		f.leg = m[1]
	}
	return f
}

// artifactSlack bounds how far an artifact's creation time can fall outside the job that uploaded
// it, for the seconds GitHub's timestamps round to.
const artifactSlack = time.Minute

// uploaded says the job can have uploaded the artifact. A bazel-bep artifact is named for the
// caller, unit and leg of the job that uploads it (bazel-bep-<caller>-<unit>-<leg>), and is
// created while that job runs. A job's name gives its caller but not its units, and a caller's
// prefix can also start another caller's names (dispatch-browser- and dispatch-browser-pr-), so
// the prefix alone names every unit and leg of the caller and of each longer caller. The job's own
// time keeps the artifacts it can have uploaded, and a job named for its leg keeps that leg's:
// the catalog check (configurations.checkTestSteps) holds each such job's bazel-test steps to its
// leg. Every rule reads more, never less: a job with no recorded time keeps every artifact its
// prefix and leg name.
func (j failedJob) uploaded(a gh.Artifact) bool {
	if !strings.HasPrefix(a.Name, j.prefix) {
		return false
	}
	if j.leg != "" && !strings.HasSuffix(a.Name, "-"+j.leg) {
		return false
	}
	if j.started.IsZero() || j.completed.IsZero() || a.CreatedAt.IsZero() {
		return true
	}
	return !a.CreatedAt.Before(j.started.Add(-artifactSlack)) && !a.CreatedAt.After(j.completed.Add(artifactSlack))
}

// leftOver says an error leaves its run to the next reading, which reads it again: the API budget
// refused the call, or GitHub answered none of its tries. Neither says anything about the run.
func leftOver(err error) bool {
	return errors.Is(err, gh.ErrBudget) || errors.Is(err, gh.ErrTransient)
}

// previousReading is the newest rows file a daily reading on main of this repository wrote, with
// its artifact; nil where none is published. Every reading on main continues the one before it,
// so the newest uploaded is the chain's end: it reads the uploads newest first and stops at the
// first that is a reading of the daily workflow on main.
func previousReading(ctx context.Context, client *gh.Client, scratch string) (*rowsFile, int64, error) {
	artifacts, err := client.NamedArtifacts(ctx, rowsArtifact)
	if err != nil {
		return nil, 0, fmt.Errorf("the earlier %s artifacts: %w", rowsArtifact, err)
	}
	slices.SortFunc(artifacts, func(a, b gh.Artifact) int { return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID)) })
	for _, a := range artifacts {
		if a.Expired || a.WorkflowRun.HeadBranch != "main" || a.WorkflowRun.RepositoryID != a.WorkflowRun.HeadRepositoryID {
			continue
		}
		run, err := client.Run(ctx, a.WorkflowRun.ID)
		if err != nil {
			return nil, 0, fmt.Errorf("the producer of %s artifact %d: %w", rowsArtifact, a.ID, err)
		}
		if run.Path != dailyWorkflow || run.HeadBranch != "main" || run.Fork() {
			continue
		}
		f := &rowsFile{}
		if err := readArtifactJSON(ctx, client, scratch, a, rowsMember, f); err != nil {
			return nil, 0, fmt.Errorf("%s artifact %d: %w", rowsArtifact, a.ID, err)
		}
		if len(f.Explicit) > 0 {
			continue
		}
		return f, a.ID, nil
	}
	return nil, 0, nil
}

// bindTested sets, for each pull-request run, the commit its invocations tested and that commit's
// tree, and from them alone whether the run tested a tree of main: GitHub runs a pull request's
// checks on the merge of its head into its base, so that tree, not the head's, is the tree the run
// tested, and a run none of whose invocations was read tested no tree this reading knows. All
// invocations of one run name one commit, as all attempts of a run check out one; an invocation
// that names another is dropped and unread. readInvocation held every other run's invocations to
// the run's head.
func bindTested(ctx context.Context, file *rowsFile, tested *testedCommits, commits []gh.Commit) []unread {
	runs := map[int64]*runFacts{}
	for i := range file.Runs {
		runs[file.Runs[i].ID] = &file.Runs[i]
	}
	var missing []unread
	kept := file.Invocations[:0]
	for _, inv := range file.Invocations {
		r := runs[inv.Run]
		switch {
		case r.Event != "pull_request":
		case r.TestedCommit == "":
			// check answers from its cache: readInvocation already bound this commit.
			tree, err := tested.check(ctx, *r, inv.Commit)
			if err != nil {
				missing = append(missing, unread{Run: inv.Run, Artifact: inv.Artifact, Name: inv.ArtifactName, Reason: err.Error()})
				continue
			}
			r.TestedCommit, r.TestedTree = inv.Commit, tree
		case inv.Commit != r.TestedCommit:
			missing = append(missing, unread{Run: inv.Run, Artifact: inv.Artifact, Name: inv.ArtifactName,
				Reason: fmt.Sprintf("its invocation %q tested %s, and another invocation of the run tested %s", inv.Directory, inv.Commit, r.TestedCommit)})
			continue
		}
		kept = append(kept, inv)
	}
	file.Invocations = kept
	for i := range file.Runs {
		if r := &file.Runs[i]; r.Event == "pull_request" {
			r.MainCommit, r.MainBy = "", ""
			if r.TestedCommit != "" {
				r.MainCommit, r.MainBy = onMain(commits, r.TestedCommit, r.TestedTree)
			}
		}
	}
	return missing
}

// testedCommits binds the commit an invocation says it tested to its run, and keeps each answer.
type testedCommits struct {
	client *gh.Client
	mu     sync.Mutex
	done   map[string]testedAnswer
}

type testedAnswer struct {
	tree string
	err  error
}

// check returns the tree of commit, which an invocation of run says it tested: the run's head
// commit, or, for a pull_request run, the merge commit GitHub tested: two parents, the second the
// run's head and the first the head of the pull request's base, which need not be main.
func (t *testedCommits) check(ctx context.Context, run runFacts, commit string) (string, error) {
	if commit == run.HeadSHA {
		return run.HeadTree, nil
	}
	if run.Event != "pull_request" {
		return "", fmt.Errorf("its invocation tested %s, and GitHub gives run %d of event %s at %s", commit, run.ID, run.Event, run.HeadSHA)
	}
	key := commit + " " + run.HeadSHA
	t.mu.Lock()
	a, ok := t.done[key]
	t.mu.Unlock()
	if ok {
		return a.tree, a.err
	}
	c, err := t.client.ReadCommit(ctx, commit)
	switch {
	case err != nil:
		a.err = fmt.Errorf("its invocation tested %s, which could not be read: %w", commit, err)
	case len(c.Parents) != 2 || c.Parents[1] != run.HeadSHA:
		a.err = fmt.Errorf("its invocation tested %s, whose parents %v are no merge of run %d's head %s", commit, c.Parents, run.ID, run.HeadSHA)
	default:
		a.tree = c.Tree
	}
	t.mu.Lock()
	// A call left to the next reading is no answer about the commit: the next reading asks again.
	if !leftOver(a.err) {
		t.done[key] = a
	}
	t.mu.Unlock()
	return a.tree, a.err
}

// onMain is the commit of main the run's head is, or whose tree its head holds, with how it was
// found. commits are main's, newest first; a tree's earliest commit is the one that landed it.
func onMain(commits []gh.Commit, head, tree string) (string, string) {
	for _, c := range commits {
		if c.SHA == head {
			return c.SHA, "head"
		}
	}
	if tree == "" {
		return "", ""
	}
	for i := len(commits) - 1; i >= 0; i-- {
		if commits[i].Tree == tree {
			return commits[i].SHA, "tree"
		}
	}
	return "", ""
}

// identity is the part of a leg's invocation.json (bazel-shards run) collect holds to the run.
type identity struct {
	Head       string `json:"head"`
	RunID      string `json:"run_id"`
	RunAttempt string `json:"run_attempt"`
}

// artifactRead is what readArtifact made of one artifact.
type artifactRead struct {
	invocations []invocationRows
	unread      []unread
	// foreign names each directory of build events that no bazel-shards invocation wrote: neither
	// it nor a directory above it holds an invocation.json, which bazel-shards writes before Bazel
	// starts, so nothing binds it to the run.
	foreign []unread
	// skipped names each invocation of a cancelled run that Bazel did not finish writing.
	skipped []unread
	// unreadable names each invocation that Bazel did not finish of a run that concluded without
	// being cancelled.
	unreadable []unread
	// left is why the run is left to the next reading (leftOver), "" where it is not; the read
	// then holds nothing else.
	left string
}

// errCut is an invocation whose native files Bazel did not finish: no build events, no compact
// log beside them, a log cut short, or a pair that names no invocation. A pair that is malformed or
// of two invocations is no errCut.
var errCut = errors.New("Bazel did not finish this invocation's files")

// unfinished says the native reader refused a pair because Bazel did not finish writing it.
func unfinished(err error) bool {
	var cut *execlog.Cut
	return errors.As(err, &cut) || errors.Is(err, bep.ErrNoInvocationID) || errors.Is(err, bep.ErrNoBuildStarted)
}

// readArtifact downloads one artifact and reads each invocation in it. bazel-shards run writes,
// before Bazel starts, an invocation.json for each invocation it runs: the leg's, at the archive's
// root with its targets.txt, and the evidence attempt's, in evidence/. Such a directory, or the root
// with bep.json or a targets.txt that requests a target, is an invocation, and needs bep.json and
// execution-log.binpb.zst: one Bazel did not finish is unread, unless its run was cancelled, which
// stopped it, and then it is skipped. A subdirectory with build events and no invocation.json of
// its own is another tool's further invocation of the leg, such as uncached/: it ran in the same
// checkout and run attempt, so it is read under the nearest invocation.json above it where it holds
// the compact log too, and is foreign otherwise. A directory with none of these, such as an upload
// of diagnostics before Bazel started, holds no invocation.
func readArtifact(ctx context.Context, client *gh.Client, tested *testedCommits, spent *meter, scratch string, run runFacts, a gh.Artifact) artifactRead {
	miss := func(reason string) artifactRead {
		return artifactRead{unread: []unread{{Run: run.ID, Artifact: a.ID, Name: a.Name, Reason: reason}}}
	}
	f, err := os.CreateTemp(scratch, "artifact-*.zip")
	if err != nil {
		return miss(err.Error())
	}
	name := f.Name()
	f.Close()
	defer os.Remove(name)
	started := time.Now()
	if err := client.Download(ctx, a, name); err != nil {
		if leftOver(err) {
			return artifactRead{left: err.Error()}
		}
		return miss(err.Error())
	}
	downloaded := time.Now()
	digest, size, err := bep.FileDigest(name)
	if err != nil {
		return miss(err.Error())
	}
	defer func() { spent.artifact(size, downloaded.Sub(started), time.Since(downloaded)) }()
	z, err := zip.OpenReader(name)
	if err != nil {
		return miss("its archive: " + err.Error())
	}
	defer z.Close()
	members := map[string]*zip.File{}
	identities, requests, events := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range z.File {
		if members[m.Name] != nil {
			return miss(fmt.Sprintf("its archive holds %q twice", m.Name))
		}
		members[m.Name] = m
		dir := path.Dir(m.Name)
		if dir == "." {
			dir = ""
		}
		switch path.Base(m.Name) {
		case "bep.json":
			events[dir] = true
		case "invocation.json":
			identities[dir] = true
		case "targets.txt":
			raw, err := readMember(m, 64<<20)
			if err != nil {
				return miss(err.Error())
			}
			if strings.TrimSpace(string(raw)) != "" {
				requests[dir] = true
			}
		}
	}
	// identityOf is the directory whose invocation.json names dir's invocation, and false where
	// neither dir nor a directory above it holds one.
	identityOf := func(dir string) (string, bool) {
		for {
			if identities[dir] {
				return dir, true
			}
			if dir == "" {
				return "", false
			}
			if dir = path.Dir(dir); dir == "." {
				dir = ""
			}
		}
	}
	member := func(dir, base string) *zip.File {
		if dir == "" {
			return members[base]
		}
		return members[dir+"/"+base]
	}
	var read artifactRead
	// The leg's root is its invocation where bazel-shards wrote its identity or its request there.
	// bazel-shards writes the identity before Bazel starts, so build events at the root with neither
	// an identity nor a compact log beside them were written by another tool, as an older tool or a
	// branch's own changed CI writes them: they are foreign. A request with no build events is a leg
	// that ended before Bazel wrote them, which readInvocation names.
	invocations := maps.Clone(identities)
	if requests[""] && (!events[""] || member("", "execution-log.binpb.zst") != nil) {
		invocations[""] = true
	}
	for _, dir := range slices.Sorted(maps.Keys(events)) {
		if invocations[dir] {
			continue
		}
		if _, bound := identityOf(dir); bound && member(dir, "execution-log.binpb.zst") != nil {
			invocations[dir] = true
			continue
		}
		read.foreign = append(read.foreign, unread{Run: run.ID, Artifact: a.ID, Name: a.Name,
			Reason: fmt.Sprintf("its directory %q holds build events another tool wrote with no invocation.json above it or no compact log beside them, so nothing keys them to the run", dir)})
	}
	for _, dir := range slices.Sorted(maps.Keys(invocations)) {
		var ident *zip.File
		if at, bound := identityOf(dir); bound {
			ident = member(at, "invocation.json")
		}
		inv, err := readInvocation(ctx, tested, member(dir, "bep.json"), member(dir, "execution-log.binpb.zst"), ident, run)
		if leftOver(err) {
			return artifactRead{left: err.Error()}
		}
		if err != nil {
			where := "its invocation"
			if dir != "" {
				where = "its invocation " + dir
			}
			// Every run collect reads has concluded, and its artifacts are final: files Bazel did not
			// finish can never be read.
			if errors.Is(err, errCut) && run.Conclusion == "cancelled" {
				read.skipped = append(read.skipped, unread{Run: run.ID, Artifact: a.ID, Name: a.Name,
					Reason: fmt.Sprintf("%s: run %d was cancelled, which stopped it, so it is no evidence: %v", where, run.ID, err)})
				continue
			}
			if errors.Is(err, errCut) {
				read.unreadable = append(read.unreadable, unread{Run: run.ID, Artifact: a.ID, Name: a.Name,
					Reason: fmt.Sprintf("%s: run %d concluded %s, so no later read can finish it: %v", where, run.ID, run.Conclusion, err)})
				continue
			}
			read.unread = append(read.unread, unread{Run: run.ID, Artifact: a.ID, Name: a.Name, Reason: where + ": " + err.Error()})
			continue
		}
		inv.Artifact, inv.ArtifactName, inv.ArtifactSHA256, inv.Directory = a.ID, a.Name, digest, dir
		read.invocations = append(read.invocations, *inv)
	}
	return read
}

// readInvocation reads one invocation's native files and the identity that names it, and holds the
// identity to the run GitHub gives: the run and an attempt of it, and the commit tested
// (testedCommits). Files Bazel did not finish are errCut.
func readInvocation(ctx context.Context, tested *testedCommits, events, compact, ident *zip.File, run runFacts) (*invocationRows, error) {
	if events == nil {
		return nil, fmt.Errorf("%w: no bep.json, so none of its results was read", errCut)
	}
	if ident == nil {
		return nil, errors.New("no invocation.json in it or above it binds it to the run")
	}
	raw, err := readMember(ident, 1<<20)
	if err != nil {
		return nil, err
	}
	var id identity
	if err := json.Unmarshal(raw, &id); err != nil {
		return nil, fmt.Errorf("invocation.json: %w", err)
	}
	attempt, err := strconv.Atoi(id.RunAttempt)
	if id.RunID != strconv.FormatInt(run.ID, 10) || err != nil || attempt < 1 || attempt > run.Attempt {
		return nil, fmt.Errorf("invocation.json names run %q attempt %q, and GitHub gives run %d attempt %d", id.RunID, id.RunAttempt, run.ID, run.Attempt)
	}
	if _, err := tested.check(ctx, run, id.Head); err != nil {
		return nil, err
	}
	if compact == nil {
		return nil, fmt.Errorf("%w: bep.json without execution-log.binpb.zst beside it", errCut)
	}
	e, err := events.Open()
	if err != nil {
		return nil, err
	}
	defer e.Close()
	c, err := compact.Open()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	inv, err := results.Read(e, c)
	if err != nil && unfinished(err) {
		return nil, fmt.Errorf("%w: %w", errCut, err)
	}
	if err != nil {
		return nil, err
	}
	return &invocationRows{Run: run.ID, RunAttempt: attempt, Commit: id.Head, Invocation: *inv}, nil
}

// readMember reads a small archive member whole, refusing one longer than limit.
func readMember(f *zip.File, limit int64) ([]byte, error) {
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is longer than %d bytes", f.Name, limit)
	}
	return b, err
}

// writeJSON writes v, indented, to the file name, through a temporary file beside it.
func writeJSON(name string, v any) error {
	content, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := writePrivate(name+".tmp", append(content, '\n')); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

// readJSON reads the file name into v.
func readJSON(name string, v any) error {
	raw, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
