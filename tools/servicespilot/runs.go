package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// apiJob is one job of a run's jobs API.
type apiJob struct {
	ID          int64     `json:"id"`
	RunID       int64     `json:"run_id"`
	RunAttempt  int       `json:"run_attempt"`
	HeadSHA     string    `json:"head_sha"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Labels      []string  `json:"labels"`
	Steps       []apiStep `json:"steps"`
}

// apiStep is one step of a job in the jobs API.
type apiStep struct {
	Name        string    `json:"name"`
	CompletedAt time.Time `json:"completed_at"`
}

// containersStep is the step GitHub Actions runs first in a job that declares service containers
// (or a container of its own): it creates and starts them, and Stop containers ends the job
// (.github/scripts/go_cpu_record.py's SETUP_STEPS and NOT_TEST_STEP_NAMES).
const containersStep = "Initialize containers"

// startedContainers is true when the jobs API lists the job's containersStep: the job started
// service containers, a Postgres service among those it may have started.
func (j apiJob) startedContainers() bool {
	return slices.ContainsFunc(j.Steps, func(s apiStep) bool { return s.Name == containersStep })
}

// seconds is the job's run time: from its start to the end of its last step, or to the job's own
// end where the jobs API lists no step.
func (j apiJob) seconds() float64 {
	end := j.CompletedAt
	if len(j.Steps) > 0 {
		end = j.Steps[0].CompletedAt
		for _, step := range j.Steps[1:] {
			if step.CompletedAt.After(end) {
				end = step.CompletedAt
			}
		}
	}
	if j.StartedAt.IsZero() || end.Before(j.StartedAt) {
		return 0
	}
	return end.Sub(j.StartedAt).Seconds()
}

// ran is false for a job the run skipped or never started.
func (j apiJob) ran() bool {
	return j.Conclusion != "skipped" && !j.StartedAt.IsZero()
}

// finished is true for a job that ran to its end and succeeded: only its run time is a whole one.
// A failed, cancelled or timed-out job stopped early, and one still queued or running has no end.
func (j apiJob) finished() bool { return j.Status == "completed" && j.Conclusion == "success" }

// state is how the jobs API says the job ended, or that it has not.
func (j apiJob) state() string {
	if j.Status != "completed" {
		return "still " + dash(j.Status)
	}
	return "ended " + dash(j.Conclusion)
}

// round is the original execution's identity from the resolved jobs API entry, never the
// snapshot alias. Carried jobs keep their earlier run_attempt; incomplete entries supply none.
func (j *apiJob) round() (runRef, bool) {
	if j == nil || j.RunID <= 0 || j.RunAttempt <= 0 {
		return runRef{}, false
	}
	return runRef{ID: j.RunID, Attempt: j.RunAttempt}, true
}

// holds is true when the moment ms (since the epoch) falls within the job's run. The jobs API gives
// whole seconds, cut down: the job began no earlier than its started_at, and it ended before the
// second after its completed_at, so a test that ended in the job's last second still falls within
// it. A job still running holds every moment after its start.
func (j apiJob) holds(ms int64) bool {
	t := time.UnixMilli(ms)
	if j.StartedAt.IsZero() || t.Before(j.StartedAt) {
		return false
	}
	return j.CompletedAt.IsZero() || t.Before(j.CompletedAt.Add(time.Second))
}

// artifact is one downloaded bazel-bep-* artifact of a run.
type artifact struct {
	Name  string
	Dir   string
	Suite string  // the ci.yaml job its unit belongs to
	Job   *apiJob // the job that ran its Bazel command (resolve); nil when no job is shown to run it
	// Candidates are the jobs of the run's jobs API whose units write an artifact of its name. A
	// job-only re-run uploads its artifact over the earlier attempt's, and an attempt's jobs API
	// lists the jobs it carried from an earlier attempt, so the name alone does not show which job's
	// command the files are: resolve tells by the times.
	Candidates []*apiJob
	// Workflow is the job of the workflow files (--workflows) that runs Job; nil when none does.
	Workflow *wfJob
	// LocalTestJobs is the --local_test_jobs its BEP shows, 0 when the command set none.
	LocalTestJobs int
}

// resolve sets Job to the candidate whose run holds each moment of bep's command (its start and
// each test attempt's start and end), with its workflow job, and answers why no candidate does. An
// artifact with no candidate is one no job of the jobs API writes: its Job stays nil, and it is no
// such disagreement.
func (a *artifact) resolve(bep *bepFile, wf *workflows) string {
	a.Job, a.Workflow = nil, nil
	if len(a.Candidates) == 0 {
		return ""
	}
	for _, job := range a.Candidates {
		if slices.ContainsFunc(bep.moments(), func(ms int64) bool { return !job.holds(ms) }) {
			continue
		}
		a.Job = job
		if called, ok := wf.jobOf(job.Name); ok {
			a.Workflow = &called
		}
		return ""
	}
	var jobs []string
	for _, job := range a.Candidates {
		jobs = append(jobs, fmt.Sprintf("job %d (attempt %d, %s to %s)", job.ID, job.RunAttempt, stamp(job.StartedAt), stamp(job.CompletedAt)))
	}
	return fmt.Sprintf("its Bazel command (invocation %s, started %s) ran outside each job this jobs API lists for it, %s: a job-only re-run uploads its artifact over the earlier attempt's, so these files are another attempt's",
		bep.UUID, stamp(time.UnixMilli(bep.StartMillis).UTC()), strings.Join(jobs, ", "))
}

// stamp is a time as the record names it; "still running" for none.
func stamp(t time.Time) string {
	if t.IsZero() {
		return "still running"
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// runRef names a run, or one attempt of it: <id> reads the run's latest attempt, <id>@<n> its
// attempt n. A job-only re-run (gh run rerun <run> --job <id>) is the run's next attempt, and its
// job uploads its bazel-bep-* artifact over the earlier attempt's (the bazel-test action uploads
// with overwrite), so an earlier attempt's artifacts are read only from a --dir that downloaded
// them before the re-run.
type runRef struct {
	ID      int64
	Attempt int // 0 for the latest
}

func (r runRef) String() string {
	if r.Attempt == 0 {
		return strconv.FormatInt(r.ID, 10)
	}
	return fmt.Sprintf("%d@%d", r.ID, r.Attempt)
}

func parseRunRef(s string) (runRef, error) {
	id, attempt, hasAttempt := strings.Cut(s, "@")
	var r runRef
	var err error
	if r.ID, err = strconv.ParseInt(id, 10, 64); err != nil || r.ID <= 0 {
		return r, fmt.Errorf("%q is no run id, <id> or <id>@<attempt>", s)
	}
	if hasAttempt {
		if r.Attempt, err = strconv.Atoi(attempt); err != nil || r.Attempt <= 0 {
			return r, fmt.Errorf("%q is no run id, <id> or <id>@<attempt>", s)
		}
	}
	return r, nil
}

// runData is what the reader read of one run.
type runData struct {
	Ref       runRef
	Jobs      []apiJob
	Artifacts []*artifact
	Cache     map[int64]cacheState // by job id, for each job whose log was read
}

func (r *runData) name() string { return r.Ref.String() }

// attempt is the run's attempt the jobs API shows: the latest of its jobs', since an attempt's jobs
// API lists the jobs it carried from an earlier attempt with that attempt's number.
func (r *runData) attempt() int {
	attempt := 0
	for _, job := range r.Jobs {
		attempt = max(attempt, job.RunAttempt)
	}
	return attempt
}

func (r *runData) head() string {
	if len(r.Jobs) == 0 {
		return ""
	}
	return r.Jobs[0].HeadSHA
}

// readJobs reads a jobs API answer, which gh api --paginate writes as one JSON object for each page.
func readJobs(path string) ([]apiJob, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(f)
	var jobs []apiJob
	for {
		var page struct {
			Jobs []apiJob `json:"jobs"`
		}
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			return jobs, nil
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		jobs = append(jobs, page.Jobs...)
	}
}

// jobLogsDir is the directory of a run's directory that holds the kept lines of each job's log,
// <job id>.txt. Not "logs": the repository's .gitignore leaves out every directory of that name,
// and the captured fixtures under testdata must be tracked.
const jobLogsDir = "joblogs"

// loadRun reads a run's directory: jobs.json, artifacts/<name>/ and joblogs/<job id>.txt.
func loadRun(dir string, ref runRef, wf *workflows) (*runData, error) {
	jobs, err := readJobs(filepath.Join(dir, "jobs.json"))
	if err != nil {
		return nil, err
	}
	r := &runData{Ref: ref, Jobs: jobs, Cache: map[int64]cacheState{}}
	candidates := map[string][]*apiJob{}
	for i := range r.Jobs {
		if !r.Jobs[i].ran() {
			continue
		}
		for _, name := range wf.artifactNames(r.Jobs[i].Name) {
			candidates[name] = append(candidates[name], &r.Jobs[i])
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "artifacts"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "bazel-bep-") {
			continue
		}
		a := &artifact{Name: entry.Name(), Dir: filepath.Join(dir, "artifacts", entry.Name()), Candidates: candidates[entry.Name()]}
		if len(a.Candidates) > 0 {
			a.Suite, _ = splitJobName(a.Candidates[0].Name)
		} else {
			a.Suite = wf.suiteOfArtifact(a.Name)
		}
		r.Artifacts = append(r.Artifacts, a)
	}
	logs, err := os.ReadDir(filepath.Join(dir, jobLogsDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range logs {
		jobID, err := strconv.ParseInt(strings.TrimSuffix(entry.Name(), ".txt"), 10, 64)
		if err != nil || !strings.HasSuffix(entry.Name(), ".txt") {
			continue
		}
		state, err := readCacheState(filepath.Join(dir, jobLogsDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		r.Cache[jobID] = state
	}
	return r, nil
}

// chain is a suite's longest chain of jobs through their needs in one run. Unfinished names each job
// of the suite that failed, was cancelled, or had not ended when the jobs API was read: its run
// time is cut short, so the chain is no work path of the suite, and it shows neither that the suite
// is within 480 s nor that it is over.
type chain struct {
	Seconds    float64
	Jobs       []*apiJob
	Unfinished []string
}

// suiteJobs are the jobs of the suite in run r that ran or were to run, each name once: the copy
// of its latest attempt, since an attempt's jobs API lists a job that a job-only re-run ran again
// beside the jobs it carried, and the later attempt's run replaces the earlier one. A job the run
// skipped is none of them.
func suiteJobs(r *runData, suite string) []*apiJob {
	latest := map[string]*apiJob{}
	var names []string
	for i := range r.Jobs {
		job := &r.Jobs[i]
		if caller, _ := splitJobName(job.Name); caller != suite || job.Conclusion == "skipped" {
			continue
		}
		switch prev, ok := latest[job.Name]; {
		case !ok:
			names = append(names, job.Name)
			latest[job.Name] = job
		case job.RunAttempt > prev.RunAttempt || job.RunAttempt == prev.RunAttempt && job.ID > prev.ID:
			latest[job.Name] = job
		}
	}
	jobs := make([]*apiJob, 0, len(names))
	for _, name := range names {
		jobs = append(jobs, latest[name])
	}
	return jobs
}

// workPath is the longest chain of job run times through the needs of the suite's jobs in run r,
// leaving out `changes`, which no called workflow's job names: the run time of a job that a matrix
// runs several times is its longest copy's, since the job that needs it waits for every copy. The
// chain keeps the run times as the jobs API gives them, and names each job that did not finish.
func workPath(r *runData, wf *workflows, suite string) chain {
	type node struct {
		seconds float64
		job     *apiJob
	}
	nodes := map[string]node{}
	var unfinished []string
	for _, job := range suiteJobs(r, suite) {
		if !job.finished() {
			unfinished = append(unfinished, fmt.Sprintf("%s (attempt %d) %s", job.Name, job.RunAttempt, job.state()))
		}
		if !job.ran() {
			continue
		}
		_, name := splitJobName(job.Name)
		id := job.Name
		if called, _, ok := wf.callee(suite, name); ok {
			id = called.ID
		}
		if n, ok := nodes[id]; !ok || job.seconds() > n.seconds {
			nodes[id] = node{seconds: job.seconds(), job: job}
		}
	}
	memo := map[string]chain{}
	var longest func(id string, seen []string) chain
	longest = func(id string, seen []string) chain {
		if c, ok := memo[id]; ok {
			return c
		}
		var best chain
		for _, need := range wf.needsOf(suite, id) {
			if _, ok := nodes[need]; !ok || slices.Contains(seen, need) {
				continue
			}
			if c := longest(need, append(seen, need)); c.Seconds > best.Seconds {
				best = c
			}
		}
		c := chain{Seconds: best.Seconds + nodes[id].seconds, Jobs: append(slices.Clone(best.Jobs), nodes[id].job)}
		memo[id] = c
		return c
	}
	ids := make([]string, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var best chain
	for _, id := range ids {
		if c := longest(id, []string{id}); c.Seconds > best.Seconds {
			best = c
		}
	}
	best.Unfinished = unfinished
	return best
}

// cacheState is what a job's log says of its Bazel setup (.github/actions/setup-bazel): what its two
// cache restores (the shared repository cache, then the job's disk cache) found, and the runner's
// CPU count, which the action prints on its runnerCPUsLine.
type cacheState struct {
	Disk, Repository string // "exact", "restore-key" (an older entry by its prefix), "none", or "" when the log says nothing
	RunnerCPUs       int    // 0 when the log holds no runnerCPUsLine (a run before the action printed it)
}

// runnerCPUsLine starts the line .github/actions/setup-bazel prints with the runner's nproc.
const runnerCPUsLine = "servicespilot: runner_cpus="

// cacheLine is a log line that says what a Bazel cache restore looked for or found, or the runner's
// CPU count; the reader keeps only these lines of a job's log.
func cacheLine(line string) bool {
	text := logText(line)
	return strings.HasPrefix(text, "Cache restored from key: bazel-") ||
		strings.HasPrefix(text, "Cache not found for input keys: bazel-") ||
		strings.HasPrefix(strings.TrimLeft(text, " "), "key: bazel-") ||
		strings.HasPrefix(text, runnerCPUsLine)
}

// logText is a log line without the timestamp the Actions log puts before each line.
func logText(line string) string {
	line = strings.TrimRight(line, "\r\n")
	if stamp, rest, ok := strings.Cut(line, " "); ok && len(stamp) > 20 && stamp[4] == '-' && strings.HasSuffix(stamp, "Z") {
		return rest
	}
	return line
}

func readCacheState(path string) (cacheState, error) {
	f, err := os.Open(path)
	if err != nil {
		return cacheState{}, err
	}
	defer func() { _ = f.Close() }()
	var state cacheState
	keys := map[string]string{} // the cache's kind → the key its restore asked for
	kind := func(k string) string {
		switch {
		case strings.HasPrefix(k, "bazel-disk-"):
			return "disk"
		case strings.HasPrefix(k, "bazel-repository-"):
			return "repository"
		}
		return ""
	}
	set := func(k, value string) {
		switch kind(k) {
		case "disk":
			state.Disk = value
		case "repository":
			state.Repository = value
		}
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		text := logText(scanner.Text())
		switch {
		case strings.HasPrefix(strings.TrimLeft(text, " "), "key: bazel-"):
			k := strings.TrimPrefix(strings.TrimLeft(text, " "), "key: ")
			keys[kind(k)] = k
		case strings.HasPrefix(text, "Cache restored from key: "):
			k := strings.TrimPrefix(text, "Cache restored from key: ")
			if k == keys[kind(k)] {
				set(k, "exact")
			} else {
				set(k, "restore-key")
			}
		case strings.HasPrefix(text, "Cache not found for input keys: "):
			k, _, _ := strings.Cut(strings.TrimPrefix(text, "Cache not found for input keys: "), ",")
			set(k, "none")
		case strings.HasPrefix(text, runnerCPUsLine):
			cpus, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(text, runnerCPUsLine)))
			if err != nil || cpus <= 0 {
				return state, fmt.Errorf("%s: %q gives no CPU count", path, text)
			}
			state.RunnerCPUs = cpus
		}
	}
	return state, scanner.Err()
}
