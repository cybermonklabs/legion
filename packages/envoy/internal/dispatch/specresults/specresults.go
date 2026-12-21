// Package specresults is what every recorder of a result of a check of the spec files shares (R12
// of the spec): the reads of GitHub a result is judged by, which the process holds (Reads): the
// check run a job's run names (Reads.CheckRun), what the spec files at a commit hold
// (Reads.FilesAt), whether the workflow file a job ran shows a check run to be a run of a check's
// job (Reads.JobOfCheckRun) and the jobs that file holds (Reads.JobsAt), each for the life of
// the process, and the default branch of a repository, for a few minutes (Reads.DefaultBranch);
// whether a run's repository is its project's default repository (IsProjectsDefaultRepository);
// what a result keeps of what the job observed (CutObserved); the one writer of
// spec_check_results (Insert), which writes each result with the recorder its row names, and its
// read (Results); and the read of spec_check_run_reads, the record of the CI-results runs Dispatch
// read with its own GitHub App, which nothing writes now (ReadsAt, reads.go). The results route,
// POST /api/v1/projects/{key}/results (package api's spec_results.go), judges and writes a CI
// job's result by it. Each result is a new row of spec_check_results, which nothing updates or
// deletes.
package specresults

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Dir is the directory of a repository that holds its spec files.
const Dir = ".dispatch/spec"

// The in-toto statement a result is stored as: its own type, and the type of its predicate.
const (
	inTotoStatementType          = "https://in-toto.io/Statement/v1"
	specCheckResultPredicateType = "https://github.com/cybermonklabs/legion/attestations/spec-check-result/v1"
)

// CheckFacts is what a recorder reads of one check of the spec files at a commit: its procedure
// digest, its procedure (program, query or agent), and its test part, empty for a check with none.
type CheckFacts struct {
	Digest    string `json:"digest"`
	Procedure string `json:"procedure"`
	Runner    string `json:"runner"`
	Selector  string `json:"selector"`
	Job       string `json:"job"`
}

// Files is what a recorder reads of the spec files at a commit: how many problems the graph
// logic finds in them and the first one, as specgraph.Judge orders them, and, when it finds none,
// their checks by id. A set over notes.MaxFiles or notes.MaxSetSize is one problem, and each file
// over notes.MaxFileSize is one, as they are to every reader of spec files, and then the graph
// logic reads none of them.
type Files struct {
	Problems int                   `json:"problems,omitempty"`
	First    string                `json:"first,omitempty"`
	Checks   map[string]CheckFacts `json:"checks,omitempty"`
}

// Tree is the checks of files as a specgraph.Tree that holds checks alone, sorted by id as a
// tree's checks are, each with what a planner of a job's report reads of it
// (specreport.PlanReports): its id, its procedure and its test part, none for a check whose facts
// name no runner, selector or job, since the graph logic refuses a program check's test part that
// names no runner or no selector.
func (files Files) Tree() specgraph.Tree {
	tree := specgraph.Tree{Checks: make([]specgraph.Check, 0, len(files.Checks))}
	for _, id := range slices.Sorted(maps.Keys(files.Checks)) {
		facts := files.Checks[id]
		check := specgraph.Check{ID: id, Procedure: specgraph.Procedure(facts.Procedure)}
		if facts.Runner != "" || facts.Selector != "" || facts.Job != "" {
			check.Test = &specgraph.Test{Runner: facts.Runner, Selector: facts.Selector, Job: facts.Job}
		}
		tree.Checks = append(tree.Checks, check)
	}
	return tree
}

// Refusal is why files, the spec files of repository at commit, hold no check to write a result
// for, where the graph logic finds problems in them: how many it finds, and the first. The
// results route refuses with these words (SPEC_FILES_REFUSED).
func (files Files) Refusal(repository, commit string) string {
	problems := "1 problem"
	if files.Problems != 1 {
		problems = fmt.Sprintf("%d problems", files.Problems)
	}
	return fmt.Sprintf("the spec files of %s at %s have %s, so they hold no check to write a result for. The first: %s",
		repository, commit, problems, files.First)
}

// CheckRunCommitRefusal is why a check run is no job of a run: GitHub names commit headSHA for
// checkRun, which names the check run (`check run 501`), and run, which names the run (`this
// token's run`), tested commit runSHA. The results route refuses with these words
// (CHECK_RUN_NOT_THE_RUNS).
func CheckRunCommitRefusal(headSHA, checkRun, run, runSHA string) string {
	return fmt.Sprintf("GitHub names commit %s for %s, and %s tested commit %s: the check run is no job of this run",
		headSHA, checkRun, run, runSHA)
}

// workflowJobs is what a recorder reads of a workflow file at a commit, the one reading of a
// workflow file's jobs (checkrunjob.ReadJobs, whose checkrunjob.Jobs says what each field holds),
// with the rules by which JobOfCheckRun judges a check run of it. Its Problem is set too where
// the file is over notes.MaxFileSize, or GitHub's answer for it over the response limit
// (workflowAt).
type workflowJobs checkrunjob.Jobs

// Reads keeps what a recorder reads of GitHub for the life of the process, since none of it
// changes: a check run's name and commit, by repository and id, what the spec files hold, by
// repository and commit, and what a workflow file says of its jobs, by repository, commit and
// path. A repository's default branch can change, since its owner can rename it or name another,
// so it is kept by repository and the defaultBranchWindow it was read in, and read again in the
// next (DefaultBranch). Each read is held as JSON in a byte-bounded cache,
// so many runs and commits cannot grow it without bound (bytelru). The zero value is ready: its
// first read makes the caches. The API's server holds one for the results route (package api's
// server.specReads).
type Reads struct {
	once            sync.Once
	checkRuns       *bytelru.Cache[string, []byte]
	checks          *bytelru.Cache[string, []byte]
	workflows       *bytelru.Cache[string, []byte]
	defaultBranches *bytelru.Cache[string, []byte]
	actionsJobs     *bytelru.Cache[string, []byte]
	actionsHeads    *bytelru.Cache[string, []byte]
}

// The bounds of the caches: a check run, job or pull request head is about a hundred bytes, a commit's checks a few hundred
// bytes each, and a workflow file's jobs a name each. The names are a part of a file of at most
// notes.MaxFileSize, so the jobs of every file within that bound fit the workflow cache. A default
// branch is a name of a few bytes, charged its JSON alone, so its cache holds some thousands of
// reads, a repository's reads of earlier windows among them until newer ones push them out.
const (
	specCheckRunCacheBytes      = 1 << 20
	specChecksCacheBytes        = 16 << 20
	specWorkflowCacheBytes      = 4 << 20
	specDefaultBranchCacheBytes = 16 << 10
	actionsIdentityCacheBytes   = 1 << 20
)

// defaultBranchWindow is how long DefaultBranch holds what GitHub named a repository's default
// branch: a rename reaches the results route within it, and a read in each later window asks
// GitHub again.
const defaultBranchWindow = 5 * time.Minute

func (c *Reads) init() {
	c.once.Do(func() {
		c.checkRuns = bytelru.New[string, []byte](specCheckRunCacheBytes)
		c.checks = bytelru.New[string, []byte](specChecksCacheBytes)
		c.workflows = bytelru.New[string, []byte](specWorkflowCacheBytes)
		c.defaultBranches = bytelru.New[string, []byte](specDefaultBranchCacheBytes)
		c.actionsJobs = bytelru.New[string, []byte](actionsIdentityCacheBytes)
		c.actionsHeads = bytelru.New[string, []byte](actionsIdentityCacheBytes)
	})
}

// Repository reads one repository of GitHub through the App's client, and mints the repository's
// installation token once a read needs it, so a request whose reads are all cached mints none.
type Repository struct {
	github *githubapp.Client
	// full is the repository as GitHub names a run's repository, "<owner>/<name>", which the
	// caches key the repository's reads by; owner and name are its two parts.
	full, owner, name string
	token             string
}

// NewRepository is the reader of repository, "<owner>/<name>" as GitHub names a run's
// repository, through github.
func NewRepository(github *githubapp.Client, repository string) *Repository {
	owner, name, _ := strings.Cut(repository, "/")
	return &Repository{github: github, full: repository, owner: owner, name: name}
}

func (r *Repository) installationToken(ctx context.Context) (string, error) {
	if r.token != "" {
		return r.token, nil
	}
	token, err := r.github.RepositoryToken(ctx, r.owner, r.name)
	if err != nil {
		return "", err
	}
	r.token = token
	return token, nil
}

// readCached is what cache holds under key, decoded from the JSON it is held as, or, where it holds
// nothing that decodes, what read answers, which is then held as JSON. An error of read is answered
// with the zero value, and nothing is held.
func readCached[T any](cache *bytelru.Cache[string, []byte], key string, read func() (T, error)) (T, error) {
	if cached, ok := cache.Get(key); ok {
		var value T
		if err := json.Unmarshal(cached, &value); err == nil {
			return value, nil
		}
	}
	value, err := read()
	if err != nil {
		var zero T
		return zero, err
	}
	if encoded, err := json.Marshal(value); err == nil {
		cache.Put(key, encoded)
	}
	return value, nil
}

// CheckRun is check run id of reader's repository: the process's cached answer, or GitHub's.
func (c *Reads) CheckRun(ctx context.Context, reader *Repository, id int64) (githubapp.CheckRun, error) {
	c.init()
	return readCached(c.checkRuns, reader.full+"#"+strconv.FormatInt(id, 10), func() (githubapp.CheckRun, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return githubapp.CheckRun{}, err
		}
		return reader.github.CheckRun(ctx, token, reader.owner, reader.name, id)
	})
}

// ActionsJob reads the immutable producer job GitHub associates with a selection check run.
func (c *Reads) ActionsJob(ctx context.Context, reader *Repository, repositoryID, checkRunID int64) (githubapp.ActionsJob, error) {
	c.init()
	key := reader.full + "#" + strconv.FormatInt(repositoryID, 10) + "#" + strconv.FormatInt(checkRunID, 10)
	return readCached(c.actionsJobs, key, func() (githubapp.ActionsJob, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return githubapp.ActionsJob{}, err
		}
		return reader.github.ActionsJobOfCheckRun(ctx, token, reader.owner, reader.name, checkRunID)
	})
}

// ActionsPullRequestHead reads the head repository from the authenticated attempt, not the
// token's repository claim, which names the base repository even for a fork.
func (c *Reads) ActionsPullRequestHead(ctx context.Context, reader *Repository, repositoryID int64, workflow string, run, attempt int64) (githubapp.ActionsPullRequestHead, error) {
	c.init()
	key := reader.full + "#" + strconv.FormatInt(repositoryID, 10) + "#" + strconv.FormatInt(run, 10) + "#" + strconv.FormatInt(attempt, 10) + "#" + workflow
	return readCached(c.actionsHeads, key, func() (githubapp.ActionsPullRequestHead, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return githubapp.ActionsPullRequestHead{}, err
		}
		return reader.github.ActionsRunPullRequestHead(ctx, token, reader.owner, reader.name, workflow, run, attempt)
	})
}

// DefaultBranch is the name of the default branch of reader's repository: the process's answer
// cached within this defaultBranchWindow, or GitHub's (githubapp.Client.DefaultBranch, whose 403
// or 404 is githubapp.ErrRepositoryUnreadable, which the caller judges). Each answer is kept under
// the window it was read in, so the first read in each later window asks GitHub again, and a
// rename of the default branch reaches the reader within one window; a failed read is kept not at
// all, and reads that miss together each ask GitHub. The results route reads it for a
// pull_request run, whose base must be that branch (package api's spec_results.go).
func (c *Reads) DefaultBranch(ctx context.Context, reader *Repository) (string, error) {
	c.init()
	window := time.Now().Truncate(defaultBranchWindow).Unix()
	return readCached(c.defaultBranches, reader.full+"@"+strconv.FormatInt(window, 10), func() (string, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return "", err
		}
		return reader.github.DefaultBranch(ctx, token, reader.owner, reader.name)
	})
}

// FilesAt is what the spec files of reader's repository at commit hold: the process's cached
// answer, or the files GitHub serves read with the graph logic's one reading of them
// (specgraph.Judge), with no retired list, since the files hold no history. The spec files are the
// entries of the spec directory that specgraph.IsFile keeps, the rule spec-check reads a directory
// by, and a commit whose tree holds no spec directory holds no check. A set over the bounds of the
// notes package is a problem of the files, not a GitHub that did not answer, found from GitHub's
// listing before any file is read, as spec-check finds it (notes.ReadSet): a listing over
// notes.MaxFiles files or notes.MaxSetSize bytes in sum is one problem (notes.CheckSet), and else
// each listed file over notes.MaxFileSize is one; where none is, a file GitHub serves over it is
// one. A listing GitHub truncates, or one over the response limit Dispatch reads it within, is one
// problem too: a commit's tree never changes, so every read of it answers the same, and a write
// again could never be judged.
func (c *Reads) FilesAt(ctx context.Context, reader *Repository, commit string) (Files, error) {
	c.init()
	return readCached(c.checks, reader.full+"@"+commit, func() (Files, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return Files{}, err
		}
		listing, err := reader.github.Dir(ctx, token, reader.owner, reader.name, commit, Dir, specgraph.IsFile)
		var tooLarge *githubapp.ResponseTooLargeError
		switch {
		case errors.Is(err, githubapp.ErrTreeTruncated):
			return Files{Problems: 1, First: fmt.Sprintf("%v: GitHub truncated its listing of %s, as it does past 100,000 entries or 7 MB; a set holds at most %d files", notes.ErrSetTooLarge, Dir, notes.MaxFiles)}, nil
		case errors.As(err, &tooLarge):
			return Files{Problems: 1, First: fmt.Sprintf("%v: GitHub's listing of %s is over %d bytes, the most Dispatch reads of one listing; a set holds at most %d files, whose listing fits", notes.ErrSetTooLarge, Dir, tooLarge.Limit, notes.MaxFiles)}, nil
		case err != nil:
			return Files{}, err
		}
		var listed int64
		for _, file := range listing.Files {
			listed += file.Size
		}
		if err := notes.CheckSet(Dir, len(listing.Files), listed); err != nil {
			return Files{Problems: 1, First: err.Error()}, nil
		}
		var files Files
		for _, file := range listing.Files {
			if err := notes.CheckSize(file.Path, file.Size); err != nil {
				if files.Problems == 0 {
					files.First = err.Error()
				}
				files.Problems++
			}
		}
		if files.Problems == 0 {
			read, err := reader.github.DirFiles(ctx, token, reader.owner, reader.name, listing)
			switch {
			case errors.Is(err, notes.ErrFileTooLarge), errors.Is(err, notes.ErrSetTooLarge):
				files = Files{Problems: 1, First: err.Error()}
			case err != nil:
				return Files{}, err
			default:
				files = judgeSpecFiles(read)
			}
		}
		return files, nil
	})
}

// judgeSpecFiles is what a recorder keeps of files as specgraph.Judge reads them: how many
// problems they have and the first, written as spec-check writes one, "<dir>/<file>:<line>:
// <node>: <detail>" with each value of the input in it cut (specgraph.Problem.Text), or, with
// none, every check by id.
func judgeSpecFiles(read map[string][]byte) Files {
	tree, problems := specgraph.Judge(read, specgraph.Options{})
	if len(problems) > 0 {
		first := problems[0]
		return Files{Problems: len(problems), First: fmt.Sprintf("%s/%s:%d: %s", Dir, first.Pos.File, first.Pos.Line, first.Text())}
	}
	files := Files{Checks: make(map[string]CheckFacts, len(tree.Checks))}
	for _, check := range tree.Checks {
		facts := CheckFacts{Digest: check.Digest(), Procedure: string(check.Procedure)}
		if check.Test != nil {
			facts.Runner, facts.Selector, facts.Job = check.Test.Runner, check.Test.Selector, check.Test.Job
		}
		files.Checks[check.ID] = facts
	}
	return files
}

// NotThisJobError is JobOfCheckRun's refusal of a check run that the workflow file the job ran
// does not show to be a run of the check's job, Words saying why. The results route answers it
// with 409 CHECK_NOT_THIS_JOBS and those words.
type NotThisJobError struct{ Words string }

func (e *NotThisJobError) Error() string { return e.Words }

// WorkflowReadError is JobOfCheckRun's failed read of the workflow file the job ran: What names
// that file at its commit, Why says what the result needs it for, and Err is GitHub's failure,
// which the caller judges (GitHub's 403 or 404 is githubapp.ErrRepositoryUnreadable). The results
// route answers it as githubReadRefusal's (package api's spec_results.go).
type WorkflowReadError struct {
	What, Why string
	Err       error
}

func (e *WorkflowReadError) Error() string { return "read " + e.What + ": " + e.Err.Error() }

func (e *WorkflowReadError) Unwrap() error { return e.Err }

// JobOfCheckRun is the job and the leg that checkRun ran, checkRun being the check run of run, the
// run of the result's token, and reader the reader of run's repository, where the workflow file
// the job ran shows that job to be the one check names (check being the facts the files give the
// check of that id), or the refusal: a *NotThisJobError saying why, or a
// *WorkflowReadError for the file. That file is the run's workflow at run.JobWorkflowSHA, the
// commit of it whose jobs ran, and not at run.SHA, the commit the run tested: for a run of a
// branch that calls the default branch's file, the branch's own copy at its commit can hold a job
// the copy that ran lacks, or lack one it holds. The name is read every way readingsOf reads it.
// A reading is the job's where its part is the job's name and workflowJobs.whyNotTheJob finds
// nothing against it, or where checkrunjob.LegOf reads its part as a leg of the job and
// workflowJobs.whyNotALeg finds nothing against it, and no job of the file makes another reading
// (workflowJobs.otherReading). A name with no reading of either shape is refused before the file
// is read.
func (c *Reads) JobOfCheckRun(ctx context.Context, reader *Repository, run oauthwire.Run, checkRun githubapp.CheckRun, id string, check CheckFacts) (job, leg string, err error) {
	readings := readingsOf(checkRun.Name)
	var shaped []checkRunReading
	for _, reading := range readings {
		if _, isLeg := checkrunjob.LegOf(reading.part, check.Job); isLeg || reading.part == check.Job {
			shaped = append(shaped, reading)
		}
	}
	if len(shaped) == 0 {
		checkNames := "names no job"
		if check.Job != "" {
			checkNames = fmt.Sprintf("names the job %q", check.Job)
		}
		return "", "", &NotThisJobError{Words: fmt.Sprintf(
			"check %s %s, and the run's check run %d is named %q: a job writes results only for the checks that name it",
			id, checkNames, run.CheckRun, checkRun.Name)}
	}
	jobs, err := c.workflowAt(ctx, reader, run.JobWorkflowSHA, run.Workflow)
	if err != nil {
		return "", "", &WorkflowReadError{
			What: fmt.Sprintf("%s of %s at %s, the workflow file the job ran", run.Workflow, run.Repository, run.JobWorkflowSHA),
			Why:  fmt.Sprintf("which says which job makes the check run %d, %q", run.CheckRun, checkRun.Name),
			Err:  err,
		}
	}
	where := run.Workflow + " at " + run.JobWorkflowSHA
	var refusal error
	for _, reading := range shaped {
		job, leg, why := reading.part, "", ""
		if readLeg, isLeg := checkrunjob.LegOf(reading.part, check.Job); isLeg {
			job, leg = check.Job, readLeg
			if why = jobs.whyNotALeg(reading.part, check.Job, where); why != "" {
				why = fmt.Sprintf("a leg of %q only where the workflow file the job ran makes %q a matrix job, and %s", check.Job, check.Job, why)
			}
		} else if why = jobs.whyNotTheJob(reading.part, where); why != "" {
			why = "that job's check run only where the workflow file the job ran says so, and " + why
		}
		if why == "" {
			why = jobs.otherReading(readings, reading, where)
		}
		if why == "" {
			return job, leg, nil
		}
		if refusal == nil {
			refusal = &NotThisJobError{Words: fmt.Sprintf(
				"check %s names the job %q, and the run's check run %d is named %s, %s: a job writes results only for the checks that name it",
				id, check.Job, run.CheckRun, reading.of(checkRun.Name), why)}
		}
	}
	return "", "", refusal
}

// checkRunReading is one way to read a check run's name: part is the name GitHub gives the check
// run of a job of the workflow file the job ran, and caller the name of the job that called that
// file, "" where part is the whole name.
type checkRunReading struct{ caller, part string }

// of is the check run called name, as this reading reads it, for a refusal to say.
func (r checkRunReading) of(name string) string {
	if r.caller == "" {
		return fmt.Sprintf("%q", name)
	}
	return fmt.Sprintf("%q, read as %q of the workflow file the job ran, called by the job %q", name, r.part, r.caller)
}

// readingsOf is every reading of name, a check run's name: the whole name, as GitHub names the
// check run of a job of the file the job ran, and the rest after each " / " that has a name before
// it and after it, as GitHub names the check run of a job of a called workflow: the calling job's
// name, " / ", and the called job's own check run's name. The calling job is written in the
// calling file, which names it as it likes, and a leg of a called matrix job carries its matrix
// values, so either can hold " / ", and no one " / " is where the calling job's name ends
// (checkrunjob.CalledJobSeparator).
func readingsOf(name string) []checkRunReading {
	readings := []checkRunReading{{part: name}}
	for at := 1; at+len(checkrunjob.CalledJobSeparator) < len(name); at++ {
		if strings.HasPrefix(name[at:], checkrunjob.CalledJobSeparator) {
			readings = append(readings, checkRunReading{caller: name[:at], part: name[at+len(checkrunjob.CalledJobSeparator):]})
		}
	}
	return readings
}

// otherReading is why jobs, the jobs of the workflow file the job ran (where names that file at
// its commit), show a reading of readings other than taken to be a check run a job of theirs
// makes, or "" where they show none: such a name reads as two check runs, so it does not say
// which job ran. A job with no matrix makes the check run of its name, and a matrix job can make
// one that checkrunjob.LegOf reads as a leg of it, since Dispatch reads no matrix values.
func (jobs workflowJobs) otherReading(readings []checkRunReading, taken checkRunReading, where string) string {
	for _, reading := range readings {
		if reading == taken {
			continue
		}
		called := ""
		if reading.caller != "" {
			called = fmt.Sprintf(", called by the job %q", reading.caller)
		}
		if slices.Contains(jobs.Plain, reading.part) {
			return fmt.Sprintf("and it reads too as %q%s, which the job of that name in %s makes, so the name does not say which job ran", reading.part, called, where)
		}
		for _, matrixJob := range jobs.Matrix {
			if leg, ok := checkrunjob.LegOf(reading.part, matrixJob); ok {
				return fmt.Sprintf("and it reads too as %q%s, which the matrix job %q in %s can make for its leg %q, so the name does not say which job ran", reading.part, called, matrixJob, where, leg)
			}
		}
	}
	return ""
}

// whyNotTheJob is why jobs, the jobs of the workflow file the job ran (where names that file at
// its commit), do not show the check run called name to be the job of that very name, or "" where
// they show it. The one job of the file named name must have no matrix, since every leg of a
// matrix job carries its values in its name, so a matrix job named name makes no check run of
// that name at all. JobOfCheckRun takes a name only where one job of the file has it, so the name
// is refused where a second job has it, whatever its kind (named counts both). The name is refused
// too where a matrix job J can make it for a leg (checkrunjob.LegOf(name, J)), and where a job's
// name holds an expression. A matrix job's legs are known only once a run expands its matrix, and
// Dispatch reads no matrix values, so the leg's shape alone refuses the name.
func (jobs workflowJobs) whyNotTheJob(name, where string) string {
	switch {
	case jobs.Problem != "":
		return fmt.Sprintf("%s does not say which jobs make a check run of that name: %s", where, jobs.Problem)
	case jobs.Expressions:
		return fmt.Sprintf("a job in %s is named by an expression, so the name of a check run its run makes is known only to that run, and this name does not say which job ran", where)
	case jobs.named(name) > 1:
		return fmt.Sprintf("%d jobs in %s are named %q, and a check run's name says its job only where one job of the file has it", jobs.named(name), where, name)
	case !slices.Contains(jobs.Plain, name):
		return fmt.Sprintf("no job with no matrix in %s is named %q, and a matrix job of that name makes no check run of it", where, name)
	}
	return jobs.otherMatrixJobsLeg(name, "", where)
}

// whyNotALeg is why jobs, the jobs of the workflow file the job ran (where names that file at
// its commit), do not show the check run called name, which checkrunjob.LegOf reads as a leg of
// job, to be a leg of job, or "" where they show it. They show it where some job named job has a
// matrix, no job with no matrix is named name, no other matrix job can make the name for a leg of
// its own, and no job's name holds an expression: such a job, or a name a run evaluates, can make
// a check run of that very name, so the name would not say which job ran. A file that says
// nothing of its jobs shows nothing.
func (jobs workflowJobs) whyNotALeg(name, job, where string) string {
	switch {
	case jobs.Problem != "":
		return fmt.Sprintf("%s does not say which jobs have a matrix: %s", where, jobs.Problem)
	case jobs.Expressions:
		return fmt.Sprintf("a job in %s is named by an expression, so the name of a check run its run makes is known only to that run, and this name does not say which job ran", where)
	case !slices.Contains(jobs.Matrix, job):
		return fmt.Sprintf("no job named %q in %s has a matrix", job, where)
	case slices.Contains(jobs.Plain, name):
		return fmt.Sprintf("the job named %q in %s has no matrix, so its check run has that name too, and the name does not say which job ran", name, where)
	}
	return jobs.otherMatrixJobsLeg(name, job, where)
}

// otherMatrixJobsLeg is why a matrix job of jobs other than one named own ("" for none) can make
// a check run called name for a leg of its own (checkrunjob.LegOf), so the name does not say which
// job ran, or "" where none can. A second matrix job named own is such another job. Dispatch reads
// no matrix values, so a job whose legs' names can be name is one that can make it.
func (jobs workflowJobs) otherMatrixJobsLeg(name, own, where string) string {
	skipped := own == ""
	for _, matrixJob := range jobs.Matrix {
		if !skipped && matrixJob == own {
			skipped = true
			continue
		}
		if leg, ok := checkrunjob.LegOf(name, matrixJob); ok {
			return fmt.Sprintf("the matrix job %q in %s can make a check run of that name for its leg %q, so the name does not say which job ran", matrixJob, where, leg)
		}
	}
	return ""
}

// named is how many of the file's jobs, with a matrix or without, are named name.
func (jobs workflowJobs) named(name string) int {
	count := 0
	for _, held := range [][]string{jobs.Matrix, jobs.Plain} {
		for _, job := range held {
			if job == name {
				count++
			}
		}
	}
	return count
}

// workflowAt is what the workflow file at path in reader's repository at commit says of its jobs:
// the process's cached answer, or the file GitHub serves read with checkrunjob.ReadJobs. A file over
// notes.MaxFileSize, or one whose answer is over the response limit Dispatch reads a file within,
// is a problem of the file and not a GitHub that did not answer: a commit's file never changes, so
// every read of it answers the same.
func (c *Reads) workflowAt(ctx context.Context, reader *Repository, commit, path string) (workflowJobs, error) {
	c.init()
	return readCached(c.workflows, reader.full+"@"+commit+":"+path, func() (workflowJobs, error) {
		content, problem, err := reader.workflowFile(ctx, commit, path)
		if err != nil || problem != "" {
			return workflowJobs{Problem: problem}, err
		}
		return workflowJobs(checkrunjob.ReadJobs(content)), nil
	})
}

// workflowFile is the workflow file at path in reader's repository at commit, as GitHub serves it,
// or the problem of a file over notes.MaxFileSize or of an answer over the response limit
// Dispatch reads a file within, or GitHub's failure to answer.
func (r *Repository) workflowFile(ctx context.Context, commit, path string) (content []byte, problem string, err error) {
	token, err := r.installationToken(ctx)
	if err != nil {
		return nil, "", err
	}
	content, err = r.github.File(ctx, token, r.owner, r.name, commit, path)
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.Is(err, notes.ErrFileTooLarge):
		return nil, err.Error(), nil
	case errors.As(err, &tooLarge):
		return nil, fmt.Sprintf("GitHub's answer for it is over %d bytes, the most Dispatch reads of one file", tooLarge.Limit), nil
	}
	return content, "", err
}

// JobsAt is what the workflow file at path in reader's repository at commit says of its jobs, read
// as JobOfCheckRun reads the file (workflowAt): the process's cached answer, or the file GitHub
// serves read with checkrunjob.ReadJobs, whose Problem is set too where the file is over
// notes.MaxFileSize or GitHub's answer for it over the response limit. An error is GitHub's
// failure to answer, which the caller judges (GitHub's 403 or 404 is
// githubapp.ErrRepositoryUnreadable). The results route reads with it the jobs of the file a GitHub
// Actions token's job ran, at the token's job_workflow_sha, and maps the check run's name to its
// job with checkrunjob.JobOf (package api's spec_results.go).
func (c *Reads) JobsAt(ctx context.Context, reader *Repository, commit, path string) (checkrunjob.Jobs, error) {
	jobs, err := c.workflowAt(ctx, reader, commit, path)
	return checkrunjob.Jobs(jobs), err
}

// CutObserved is what a result keeps of what a job observed: the text with line feeds alone
// (pmdoc.LineFeeds), as every text a write stores is, then whole when it is
// contracts.SpecCheckObservedMax runes or fewer, else its first contracts.SpecCheckObservedStart
// runes, contracts.SpecCheckObservedCutNote and its last contracts.SpecCheckObservedEnd runes,
// that many runes in all, so the stored text keeps the test's name at its start and why it failed
// at its end, and says that the middle was cut. The results route cuts through it, so it stores no
// carriage return of a job's output. `dispatch result --project` cuts by the same bounds before it
// sends the text, and Dispatch converts what it receives to line feeds.
func CutObserved(text string) string {
	text = pmdoc.LineFeeds(text)
	runes := utf8.RuneCountInString(text)
	if runes <= contracts.SpecCheckObservedMax {
		return text
	}
	return text[:runeOffset(text, contracts.SpecCheckObservedStart)] + contracts.SpecCheckObservedCutNote +
		text[runeOffset(text, runes-contracts.SpecCheckObservedEnd):]
}

// runeOffset is the byte offset in text of its rune numbered n, counted from 0, and len(text)
// for an n past its last rune.
func runeOffset(text string, n int) int {
	runes := 0
	for i := range text {
		if runes == n {
			return i
		}
		runes++
	}
	return len(text)
}

// Row is one row of spec_check_results before it is written: what the request and the spec files
// gave, the run read whole (oauthwire.Run), from which the row's repository, commit, check run, run
// and attempt columns and the attestation's subject and run are all derived, and its recorder,
// which the attestation carries whole and whose session the row's session column holds. The
// attestation the row stores is built from it alone (Insert).
type Row struct {
	Project, Check, ProcedureDigest, Job, Leg string
	Run                                       oauthwire.Run
	Verdict, Observed                         string
	Test                                      model.SpecCheckTest
	Recorder                                  model.SpecCheckRecorder
}

// Insert is the one writer of spec_check_results: it appends row with the in-toto statement of
// it, whose recorded_at is the row's own (the transaction's now(), written in UTC with a Z so
// every reader decodes one instant the same way), and answers the row as the read answers it, and
// true. A row is one for each project, check, run, attempt and check run
// (spec_check_results_run_check): where one of row's is stored already, a write the job retried
// after it lost the answer, or another write of that check of that attempt, it writes nothing and
// answers the stored row, and false, and the caller tells the two apart by the stored verdict.
// Nothing updates or deletes a row.
func Insert(ctx context.Context, q store.Queryer, row Row) (model.SpecCheckResult, bool, error) {
	run := row.Run
	statement := model.SpecCheckAttestation{
		Type: inTotoStatementType,
		Subject: []model.AttestationSubject{{
			Name: "git+https://github.com/" + run.Repository, Digest: map[string]string{"gitCommit": run.SHA},
		}},
		PredicateType: specCheckResultPredicateType,
		Predicate: model.SpecCheckPredicate{
			Project: row.Project, Check: row.Check, ProcedureDigest: row.ProcedureDigest, Test: row.Test,
			Verdict: row.Verdict, Observed: row.Observed, Job: row.Job, Leg: row.Leg,
			Run: model.SpecCheckRun{
				Repository: run.Repository, WorkflowRef: run.WorkflowRef, Ref: run.Ref, EventName: run.EventName,
				RunID: strconv.FormatInt(run.ID, 10), Attempt: int(run.Attempt), CheckRunID: strconv.FormatInt(run.CheckRun, 10),
				RunnerEnvironment: run.RunnerEnvironment,
			},
			Recorder: row.Recorder,
		},
	}
	encoded, err := json.Marshal(statement)
	if err != nil {
		return model.SpecCheckResult{}, false, fmt.Errorf("encode a spec check result: %w", err)
	}
	var (
		result model.SpecCheckResult
		stored []byte
	)
	err = q.QueryRow(ctx, `
		insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
			check_run_id, run_id, attempt, verdict, attestation, session)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
			jsonb_set($12::jsonb, '{predicate,recorded_at}',
				to_jsonb(to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))), $13)
		on conflict (project_key, check_id, run_id, attempt, check_run_id) do nothing
		returning id::text, seq, attestation`,
		row.Project, run.Repository, row.Check, run.SHA, row.ProcedureDigest, row.Job, row.Leg,
		run.CheckRun, run.ID, run.Attempt, row.Verdict, encoded, row.Recorder.Session,
	).Scan(&result.ID, &result.Seq, &stored)
	created := true
	if errors.Is(err, pgx.ErrNoRows) {
		// The insert met the key and waited for the row that holds it to commit, so this statement,
		// a new one, reads that row.
		created = false
		err = q.QueryRow(ctx, `
			select id::text, seq, attestation from spec_check_results
			where project_key = $1 and check_id = $2 and run_id = $3 and attempt = $4 and check_run_id = $5`,
			row.Project, row.Check, run.ID, run.Attempt, run.CheckRun,
		).Scan(&result.ID, &result.Seq, &stored)
	}
	if err != nil {
		return model.SpecCheckResult{}, false, fmt.Errorf("insert a spec check result: %w", err)
	}
	if err := json.Unmarshal(stored, &result.Attestation); err != nil {
		return model.SpecCheckResult{}, false, fmt.Errorf("decode a stored spec check result: %w", err)
	}
	result.Kind = model.SpecCheckResultKindRun
	return result, created, nil
}

// IsProjectsDefaultRepository answers whether repository, the repository GitHub names a run by,
// is the default repository of project (projects.default_repo), the one repository Dispatch gives
// a project: a project has one or none (package api's project_default_repository.go), so a project
// with none is the project of no run. GitHub spells a repository as its owner does and Dispatch
// stores the default lowercased, so both sides are compared lowercased, as every comparison of a
// repository is (defaultRepositoryIs). The results route asks it of the run its token names.
func IsProjectsDefaultRepository(ctx context.Context, q store.Queryer, project, repository string) (bool, error) {
	var isDefault bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from projects where key = $1 and `+defaultRepositoryIs("$2")+`)`,
		project, repository).Scan(&isDefault); err != nil {
		return false, fmt.Errorf("read whether %s is the default repository of %s: %w", repository, project, err)
	}
	return isDefault, nil
}

// DefaultRepositoryIDs is what Dispatch recorded in project_default_repo_ids for the repository
// project defaults to now: GitHub's ids of that repository and of its owner, or refusal, why it
// recorded none, or neither where it holds no row for that repository yet. A person's set of the
// default writes the ids (package api's project_default_repository.go, RecordDefaultRepositoryIDs),
// and Dispatch's fill writes the ids or a refusal for a project with no row (package api's
// RunDefaultRepositoryIDsFill, FillDefaultRepositoryIDs). The results route holds a GitHub Actions
// token's repository_id and repository_owner_id to the ids, and reads no GitHub for them.
func DefaultRepositoryIDs(ctx context.Context, q store.Queryer, project string) (ids *githubapp.RepositoryIDs, refusal string, err error) {
	var id, ownerID *int64
	var refused *string
	err = q.QueryRow(ctx, `
		select i.repo_id, i.owner_id, i.refusal from project_default_repo_ids i join projects p on p.key = i.project
		where i.project = $1 and lower(i.repo) = lower(p.default_repo)
	`, project).Scan(&id, &ownerID, &refused)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, "", nil
	case err != nil:
		return nil, "", fmt.Errorf("read the GitHub ids of the default repository of %s: %w", project, err)
	case refused != nil:
		return nil, *refused, nil
	}
	return &githubapp.RepositoryIDs{ID: *id, OwnerID: *ownerID}, "", nil
}

// RecordDefaultRepositoryIDs writes ids, GitHub's ids of repository and of its owner, as the
// project's row of project_default_repo_ids, in place of the one it holds, a refusal among them: a
// person's set of the default repository, in its transaction q.
func RecordDefaultRepositoryIDs(ctx context.Context, q store.Queryer, project, repository string, ids githubapp.RepositoryIDs) error {
	var written string
	err := q.QueryRow(ctx, `
		insert into project_default_repo_ids (project, repo, repo_id, owner_id) values ($1, $2, $3, $4)
		on conflict (project) do update set repo = excluded.repo, repo_id = excluded.repo_id, owner_id = excluded.owner_id, refusal = null
		where (project_default_repo_ids.repo, project_default_repo_ids.repo_id, project_default_repo_ids.owner_id)
			is distinct from (excluded.repo, excluded.repo_id, excluded.owner_id) or project_default_repo_ids.refusal is not null
		returning project
	`, project, repository, ids.ID, ids.OwnerID).Scan(&written)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("record the GitHub ids of the default repository of %s: %w", project, err)
	}
	return nil
}

// ProjectOwingIDs is a project whose default repository, Repo, has no row of
// project_default_repo_ids.
type ProjectOwingIDs struct {
	Project, Repo string
}

// ProjectsOwingRepositoryIDs is every project with a default repository and no row of
// project_default_repo_ids for it, by key: what Dispatch's fill reads GitHub for.
func ProjectsOwingRepositoryIDs(ctx context.Context, q store.Queryer) ([]ProjectOwingIDs, error) {
	rows, err := q.Query(ctx, `
		select p.key, p.default_repo from projects p
		where p.default_repo is not null and not exists (
			select 1 from project_default_repo_ids i where i.project = p.key and lower(i.repo) = lower(p.default_repo))
		order by p.key
	`)
	if err != nil {
		return nil, fmt.Errorf("list the projects that owe their default repository's GitHub ids: %w", err)
	}
	owing, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ProjectOwingIDs])
	if err != nil {
		return nil, fmt.Errorf("list the projects that owe their default repository's GitHub ids: %w", err)
	}
	return owing, nil
}

// KnownRepositoryIDs is the GitHub ids Dispatch recorded for the repository named repository
// before, compared without case, distinct and in order: the base_repo_id of each of its pull
// requests' texts, every one stored, and the repository_id of its visibility record, which keeps
// only the latest id read for the name (an upsert). A repository keeps its id through a rename,
// and one another account registers under the name has another.
func KnownRepositoryIDs(ctx context.Context, q store.Queryer, repository string) ([]int64, error) {
	rows, err := q.Query(ctx, `
		select base_repo_id from pull_request_texts where lower(repo) = lower($1) and base_repo_id is not null
		union
		select repository_id from github_repository_visibility where lower(repository) = lower($1)
		order by 1
	`, repository)
	if err != nil {
		return nil, fmt.Errorf("read the GitHub ids Dispatch recorded for %s: %w", repository, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the GitHub ids Dispatch recorded for %s: %w", repository, err)
	}
	return ids, nil
}

// Beginner starts a transaction: a pool's connection, or a savepoint of a transaction.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// FillDefaultRepositoryIDs writes, for project, where the project still defaults to repository and
// holds no row for it (none at all, or one of an earlier default), either ids, GitHub's ids of
// repository and of its owner as Dispatch's own GitHub App read them, or, where ids is nil,
// refusal, why Dispatch records none; it answers whether it wrote the row. A project's row is
// filled once: a later fill finds it and writes nothing, so a repository another account
// registers under the same name after the fill never replaces the ids.
//
// It writes in a transaction of its own that takes the project's owner lock first, as a set of the
// default repository does (package api's writeProjectDefaultRepository), so the two never
// interleave: without it, a fill that read the old default could wait on a set's uncommitted row
// and, once the set committed, replace the ids the set recorded with the old repository's.
func FillDefaultRepositoryIDs(ctx context.Context, db Beginner, project, repository string, ids *githubapp.RepositoryIDs, refusal string) (bool, error) {
	var id, ownerID *int64
	var refused *string
	if ids != nil {
		id, ownerID = &ids.ID, &ids.OwnerID
	} else {
		refused = &refusal
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("record the GitHub ids of the default repository of %s: %w", project, err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
		return false, err
	}
	var written string
	err = tx.QueryRow(ctx, `
		insert into project_default_repo_ids (project, repo, repo_id, owner_id, refusal)
		select p.key, p.default_repo, $3, $4, $5 from projects p where p.key = $1 and `+defaultRepositoryIs("$2")+`
		on conflict (project) do update set repo = excluded.repo, repo_id = excluded.repo_id, owner_id = excluded.owner_id, refusal = excluded.refusal
		where lower(project_default_repo_ids.repo) <> lower(excluded.repo)
		returning project
	`, project, repository, id, ownerID, refused).Scan(&written)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// A set or fill wrote the row of repository first, or the project no longer defaults to it.
		return false, nil
	case err != nil:
		return false, fmt.Errorf("record the GitHub ids of the default repository of %s: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("record the GitHub ids of the default repository of %s: %w", project, err)
	}
	return true, nil
}

// defaultRepositoryIs is the SQL test that a row of projects defaults to the repository the
// parameter repository names: the stored default and the repository as GitHub names it, each
// lowercased (IsProjectsDefaultRepository).
func defaultRepositoryIs(repository string) string {
	return `lower(default_repo) = lower(` + repository + `)`
}

// Results is the results read, GET /api/v1/projects/{key}/results's: every stored result of
// project at commit, of check alone where check is not empty, newest first by record number, each
// as Insert answered it.
func Results(ctx context.Context, q store.Queryer, project, commit, check string) ([]model.SpecCheckResult, error) {
	rows, err := q.Query(ctx, `
		select id::text, seq, attestation from spec_check_results
		where project_key = $1 and commit_sha = $2 and ($3 = '' or check_id = $3)
		order by seq desc`, project, commit, check)
	if err != nil {
		return nil, fmt.Errorf("read spec check results: %w", err)
	}
	defer rows.Close()
	results := []model.SpecCheckResult{}
	for rows.Next() {
		result := model.SpecCheckResult{Kind: model.SpecCheckResultKindRun}
		var stored []byte
		if err := rows.Scan(&result.ID, &result.Seq, &stored); err != nil {
			return nil, fmt.Errorf("read a spec check result: %w", err)
		}
		if err := json.Unmarshal(stored, &result.Attestation); err != nil {
			return nil, fmt.Errorf("decode a stored spec check result: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read spec check results: %w", err)
	}
	return results, nil
}
