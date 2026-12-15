package main

// collect reads the test results of one interval of ci.yaml runs into a rows file: the daily
// flaky-test reading's own record of the interval, which analyze joins with the six intervals
// before it.
//
// The population an interval's rows hold: every bazel-bep-* artifact of each run whose head commit
// is on main, or whose head commit's tree is the tree of a commit on main (a staging or train run
// whose tested tree landed); and, of every other run that did not succeed, the bazel-bep-*
// artifacts of each job that failed. A run of a fork is no part of it. Every artifact of the
// population that cannot be read is named in the file's unread list with its reason, and the file
// is complete only when that list is empty.
//
// An invocation tested its run's head commit, or, in a pull-request run, the merge commit of that
// head into main that GitHub checks out; its tree decides whether a pull-request run tested a tree
// of main.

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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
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
	Explicit    []int64          `json:"explicit_runs,omitempty"`
	CollectedAt time.Time        `json:"collected_at"`
	Complete    bool             `json:"complete"`
	Unread      []unread         `json:"unread"`
	Runs        []runFacts       `json:"runs"`
	Invocations []invocationRows `json:"invocations"`
	Cost        collectCost      `json:"cost"`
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
	// TestedCommit and TestedTree are, for a pull-request run, the merge commit GitHub tested
	// and its tree, where its invocations name one (bindTested).
	TestedCommit string `json:"tested_commit,omitempty"`
	TestedTree   string `json:"tested_tree,omitempty"`
	// MainCommit is the commit of main whose tree the run tested: its head commit (MainBy head),
	// or the earliest listed commit of main with the tree of its head or of its tested merge commit
	// (MainBy tree). Empty for a run whose tree main never held in the commits listed.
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
	workers       int
	scratch       string
}

func collectCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("collect", flag.ContinueOnError)
	repository := flags.String("repository", os.Getenv("GITHUB_REPOSITORY"), "owner/name of the repository")
	through := flags.String("through", "", "end of the interval, RFC 3339 (default: today's 00:00Z)")
	hours := flags.Int("hours", 24, "length of the interval in hours")
	out := flags.String("out", "", "rows file to write")
	workers := flags.Int("workers", 4, "artifacts read at once")
	readFor := flags.Duration("read-for", 0, "how long, from its start, collect may wait for the API budget's hourly reset once it falls under the floor; 0 stops at the floor")
	var runs runList
	flags.Var(&runs, "run", "a rehearsal: read this run whole, whatever its head (repeatable); the interval is the file's label only")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *out == "" || *repository == "" || *hours < 1 || *workers < 1 {
		return 2, fmt.Errorf("collect takes --out, --repository, --hours of at least 1, --workers of at least 1, and no arguments")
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
	if *readFor > 0 {
		client.WaitForBudget(time.Now().Add(*readFor))
	}
	o := collectOptions{repository: *repository, from: end.Add(-time.Duration(*hours) * time.Hour), through: end, runs: runs, workers: *workers, scratch: scratch}
	file := collect(ctx, client, o, time.Now)
	if err := writeJSON(*out, file); err != nil {
		return 1, err
	}
	c := file.Cost
	fmt.Printf("collect: %d runs, %d invocations, %d unread; complete %v. %.0f s: %d API calls, %.0f s waiting for the budget's reset, %d artifacts of %.0f MiB downloaded in %.0f s and read in %.0f s (each summed over %d workers)\n",
		len(file.Runs), len(file.Invocations), len(file.Unread), file.Complete, c.Seconds, c.APICalls, c.WaitedSeconds, c.Artifacts, float64(c.DownloadedBytes)/(1<<20), c.DownloadSeconds, c.ReadSeconds, *workers)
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
	Seconds         float64 `json:"seconds"`
	APICalls        int     `json:"api_calls"`
	WaitedSeconds   float64 `json:"waited_seconds"`
	Artifacts       int     `json:"artifacts"`
	DownloadedBytes int64   `json:"downloaded_bytes"`
	DownloadSeconds float64 `json:"download_seconds"`
	ReadSeconds     float64 `json:"read_seconds"`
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

// artifactTask is one artifact to read, of one run.
type artifactTask struct {
	run      runFacts
	artifact gh.Artifact
}

// collect reads the interval's population. It never fails as a whole: what it cannot read is
// named in the file's unread list.
func collect(ctx context.Context, client *gh.Client, o collectOptions, now func() time.Time) *rowsFile {
	file := &rowsFile{Version: rowsVersion, Repository: o.repository, From: o.from, Through: o.through, Explicit: o.runs,
		Unread: []unread{}, Runs: []runFacts{}, Invocations: []invocationRows{}}
	start := now()
	spent := &meter{}
	defer func() {
		file.CollectedAt = now().UTC()
		file.Complete = len(file.Unread) == 0
		file.Cost = spent.cost
		file.Cost.Seconds = file.CollectedAt.Sub(start).Seconds()
		calls, waited := client.Spent()
		file.Cost.APICalls, file.Cost.WaitedSeconds = calls, waited.Seconds()
	}()
	commits, err := client.BranchCommits(ctx, "main", o.from.Add(-mainHistory))
	if err != nil {
		file.Unread = append(file.Unread, unread{Reason: "main's commits: " + err.Error()})
		return file
	}
	tested := &testedCommits{client: client, main: map[string]bool{}, done: map[string]testedAnswer{}}
	for _, c := range commits {
		tested.main[c.SHA] = true
	}
	var listed []gh.Run
	if len(o.runs) > 0 {
		for _, id := range o.runs {
			run, err := client.Run(ctx, id)
			if err != nil {
				file.Unread = append(file.Unread, unread{Run: id, Reason: err.Error()})
				continue
			}
			listed = append(listed, *run)
		}
	} else if listed, err = client.WorkflowRuns(ctx, "ci.yaml", o.from, o.through); err != nil {
		file.Unread = append(file.Unread, unread{Reason: "the interval's ci.yaml runs: " + err.Error()})
		return file
	}
	slices.SortFunc(listed, func(a, b gh.Run) int { return cmp.Compare(a.ID, b.ID) })
	var tasks []artifactTask
	for _, run := range listed {
		if run.Path != gh.CIWorkflow || run.Fork() {
			continue
		}
		facts := runFacts{ID: run.ID, Attempt: run.RunAttempt, Event: run.Event, HeadBranch: run.HeadBranch, HeadSHA: run.HeadSHA,
			CreatedAt: run.CreatedAt, Conclusion: run.Conclusion, Read: "none"}
		if run.HeadCommit != nil {
			facts.HeadTree = run.HeadCommit.TreeID
		}
		facts.MainCommit, facts.MainBy = onMain(commits, facts.HeadSHA, facts.HeadTree)
		if run.Status != "completed" {
			file.Unread = append(file.Unread, unread{Run: run.ID, Reason: "the run had not completed (" + run.Status + ")"})
			file.Runs = append(file.Runs, facts)
			continue
		}
		var prefixes []string
		switch {
		case len(o.runs) > 0 || facts.MainCommit != "":
			facts.Read = "whole"
		case run.Conclusion == "failure" || run.Conclusion == "cancelled" || run.Conclusion == "timed_out":
			jobs, err := client.Jobs(ctx, run.ID, run.RunAttempt)
			if err != nil {
				file.Unread = append(file.Unread, unread{Run: run.ID, Reason: "its jobs: " + err.Error()})
				break
			}
			for _, j := range jobs {
				if j.Conclusion == "failure" || j.Conclusion == "timed_out" {
					facts.FailedJobs = append(facts.FailedJobs, j.Name)
					caller, _, _ := strings.Cut(j.Name, " / ")
					prefixes = append(prefixes, "bazel-bep-"+caller+"-")
				}
			}
			if len(prefixes) > 0 {
				facts.Read = "failed-jobs"
			}
		}
		file.Runs = append(file.Runs, facts)
		if facts.Read == "none" {
			continue
		}
		artifacts, err := client.Artifacts(ctx, run.ID)
		if err != nil {
			file.Unread = append(file.Unread, unread{Run: run.ID, Reason: "its artifacts: " + err.Error()})
			continue
		}
		for _, a := range artifacts {
			if !strings.HasPrefix(a.Name, "bazel-bep-") {
				continue
			}
			// A failed job's caller prefix can also start a longer caller's names
			// (envoy-go-race- and envoy-go-race-api-): that reads more, never less.
			if facts.Read == "failed-jobs" && !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(a.Name, p) }) {
				continue
			}
			if a.Expired {
				file.Unread = append(file.Unread, unread{Run: run.ID, Artifact: a.ID, Name: a.Name, Reason: "expired"})
				continue
			}
			tasks = append(tasks, artifactTask{run: facts, artifact: a})
		}
	}
	var mu sync.Mutex
	work := make(chan artifactTask)
	var wg sync.WaitGroup
	for range o.workers {
		wg.Go(func() {
			for t := range work {
				invocations, missing := readArtifact(ctx, client, tested, spent, o.scratch, t.run, t.artifact)
				mu.Lock()
				file.Invocations = append(file.Invocations, invocations...)
				file.Unread = append(file.Unread, missing...)
				mu.Unlock()
			}
		})
	}
	for _, t := range tasks {
		work <- t
	}
	close(work)
	wg.Wait()
	slices.SortFunc(file.Invocations, func(a, b invocationRows) int {
		return cmp.Or(cmp.Compare(a.Run, b.Run), cmp.Compare(a.Artifact, b.Artifact), cmp.Compare(a.Directory, b.Directory))
	})
	file.Unread = append(file.Unread, bindTested(ctx, file, tested, commits)...)
	slices.SortFunc(file.Unread, func(a, b unread) int {
		return cmp.Or(cmp.Compare(a.Run, b.Run), cmp.Compare(a.Artifact, b.Artifact), cmp.Compare(a.Reason, b.Reason))
	})
	return file
}

// bindTested sets, for each pull-request run whose invocations tested a merge commit, that commit
// and its tree, and the commit of main that tree is, if any: GitHub runs a pull request's checks on
// the merge of its head into its base, so that tree, not the head's, is the tree the run tested.
// All invocations of one run share it, as all attempts of a run check out one commit; an
// invocation that names another is dropped and unread.
func bindTested(ctx context.Context, file *rowsFile, tested *testedCommits, commits []gh.Commit) []unread {
	runs := map[int64]*runFacts{}
	for i := range file.Runs {
		runs[file.Runs[i].ID] = &file.Runs[i]
	}
	var missing []unread
	kept := file.Invocations[:0]
	for _, inv := range file.Invocations {
		r := runs[inv.Run]
		if inv.Commit != r.HeadSHA {
			if r.TestedCommit == "" {
				// check answers from its cache: readInvocation already bound this commit.
				tree, err := tested.check(ctx, *r, inv.Commit)
				if err != nil {
					missing = append(missing, unread{Run: inv.Run, Artifact: inv.Artifact, Name: inv.ArtifactName, Reason: err.Error()})
					continue
				}
				r.TestedCommit, r.TestedTree = inv.Commit, tree
			} else if inv.Commit != r.TestedCommit {
				missing = append(missing, unread{Run: inv.Run, Artifact: inv.Artifact, Name: inv.ArtifactName,
					Reason: fmt.Sprintf("its invocation %q tested %s, and another invocation of the run tested %s", inv.Directory, inv.Commit, r.TestedCommit)})
				continue
			}
		}
		kept = append(kept, inv)
	}
	file.Invocations = kept
	for i := range file.Runs {
		if r := &file.Runs[i]; r.TestedCommit != "" && r.MainCommit == "" {
			r.MainCommit, r.MainBy = onMain(commits, r.TestedCommit, r.TestedTree)
		}
	}
	return missing
}

// testedCommits binds the commit an invocation says it tested to its run, and keeps each answer.
type testedCommits struct {
	client *gh.Client
	// main holds the listed commits of main.
	main map[string]bool
	mu   sync.Mutex
	done map[string]testedAnswer
}

type testedAnswer struct {
	tree string
	err  error
}

// check returns the tree of commit, which an invocation of run says it tested: the run's head
// commit, or, for a pull_request run, the merge commit GitHub tested, whose first parent is a
// listed commit of main and whose second parent is the run's head.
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
	case len(c.Parents) != 2 || c.Parents[1] != run.HeadSHA || !t.main[c.Parents[0]]:
		a.err = fmt.Errorf("its invocation tested %s, whose parents %v are not a listed commit of main and run %d's head %s", commit, c.Parents, run.ID, run.HeadSHA)
	default:
		a.tree = c.Tree
	}
	t.mu.Lock()
	t.done[key] = a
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

// readArtifact downloads one artifact and reads each invocation directory in it: a directory
// holding bep.json, invocation.json, or a targets.txt that requests a target, each written for an
// invocation of Bazel (bazel-shards run). Such a directory needs all three native files; one
// without build events, as when the test process ended before Bazel wrote them, is unread. A
// directory with none of the three, such as an upload of diagnostics before Bazel started, holds
// no invocation.
func readArtifact(ctx context.Context, client *gh.Client, tested *testedCommits, spent *meter, scratch string, run runFacts, a gh.Artifact) ([]invocationRows, []unread) {
	miss := func(reason string) []unread {
		return []unread{{Run: run.ID, Artifact: a.ID, Name: a.Name, Reason: reason}}
	}
	f, err := os.CreateTemp(scratch, "artifact-*.zip")
	if err != nil {
		return nil, miss(err.Error())
	}
	name := f.Name()
	f.Close()
	defer os.Remove(name)
	started := time.Now()
	if err := client.Download(ctx, a, name); err != nil {
		return nil, miss(err.Error())
	}
	downloaded := time.Now()
	digest, size, err := bep.FileDigest(name)
	if err != nil {
		return nil, miss(err.Error())
	}
	defer func() { spent.artifact(size, downloaded.Sub(started), time.Since(downloaded)) }()
	z, err := zip.OpenReader(name)
	if err != nil {
		return nil, miss("its archive: " + err.Error())
	}
	defer z.Close()
	members := map[string]*zip.File{}
	invocations := map[string]bool{}
	for _, m := range z.File {
		if members[m.Name] != nil {
			return nil, miss(fmt.Sprintf("its archive holds %q twice", m.Name))
		}
		members[m.Name] = m
		dir := path.Dir(m.Name)
		if dir == "." {
			dir = ""
		}
		switch path.Base(m.Name) {
		case "bep.json", "invocation.json":
			invocations[dir] = true
		case "targets.txt":
			raw, err := readMember(m, 64<<20)
			if err != nil {
				return nil, miss(err.Error())
			}
			if strings.TrimSpace(string(raw)) != "" {
				invocations[dir] = true
			}
		}
	}
	dirs := slices.Sorted(maps.Keys(invocations))
	var out []invocationRows
	var missing []unread
	for _, dir := range dirs {
		member := func(base string) *zip.File {
			if dir == "" {
				return members[base]
			}
			return members[dir+"/"+base]
		}
		inv, err := readInvocation(ctx, tested, member("bep.json"), member("execution-log.binpb.zst"), member("invocation.json"), run)
		if err != nil {
			where := "its invocation"
			if dir != "" {
				where = "its invocation " + dir
			}
			missing = append(missing, miss(where+": "+err.Error())...)
			continue
		}
		inv.Artifact, inv.ArtifactName, inv.ArtifactSHA256, inv.Directory = a.ID, a.Name, digest, dir
		out = append(out, *inv)
	}
	return out, missing
}

// readInvocation reads one invocation's three files from the archive, and holds its identity to
// the run GitHub gives: the run and an attempt of it, and the commit tested (testedCommits).
func readInvocation(ctx context.Context, tested *testedCommits, events, compact, ident *zip.File, run runFacts) (*invocationRows, error) {
	if events == nil {
		return nil, errors.New("no bep.json: Bazel wrote no build events for it, so none of its results was read")
	}
	if compact == nil || ident == nil {
		return nil, errors.New("bep.json without execution-log.binpb.zst and invocation.json beside it")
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
