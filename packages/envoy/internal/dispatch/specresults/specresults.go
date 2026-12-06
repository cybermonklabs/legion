// Package specresults is what every recorder of a result of a check of the spec files shares (R12
// of the spec): the reads of GitHub a result is judged by, each held for the life of the process
// (Reads), which are the check run a job's run names (Reads.CheckRun), what the spec files at a
// commit hold (Reads.FilesAt), whether the workflow file a job ran shows a check run to be a run
// of a check's job (Reads.JobOfCheckRun) and the jobs a job of that file needs (Reads.NeededJobs);
// whether a run's repository is its project's default repository, and which projects default to a
// repository (IsProjectsDefaultRepository, DefaultRepositoryProjects); what a result keeps of what
// the job observed (CutObserved); the one writer of spec_check_results (Insert), which writes each
// result with the recorder its row names, and its read (Results); and the record of Dispatch's own
// reads of CI-results runs, one for each run and attempt, with the results each read wrote or its
// refusal (ReadOf, RecordRead, RefuseRead, reads.go). The results route, POST
// /api/v1/projects/{key}/results (package api's spec_results.go), judges and writes a CI job's
// result by it, and so does Dispatch's read of a CI-results run (package delivery's
// ci_results.go). Each result is a new row of spec_check_results, which nothing updates or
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
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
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
// results route and the reader of a CI-results run refuse with these words (SPEC_FILES_REFUSED).
func (files Files) Refusal(repository, commit string) string {
	problems := "1 problem"
	if files.Problems != 1 {
		problems = fmt.Sprintf("%d problems", files.Problems)
	}
	return fmt.Sprintf("the spec files of %s at %s have %s, so they hold no check to write a result for. The first: %s",
		repository, commit, problems, files.First)
}

// CheckRunCommitRefusal is why a check run is no job of a run: GitHub names commit headSHA for
// checkRun, which names the check run (`check run 501`, or `job "ci-results / go-checks" (check
// run 501)`), and run, which names the run (`this token's run`, or `run 7001`), tested commit
// runSHA. The results route and the reader of a CI-results run refuse with these words
// (CHECK_RUN_NOT_THE_RUNS).
func CheckRunCommitRefusal(headSHA, checkRun, run, runSHA string) string {
	return fmt.Sprintf("GitHub names commit %s for %s, and %s tested commit %s: the check run is no job of this run",
		headSHA, checkRun, run, runSHA)
}

// workflowJobs is what a recorder reads of a workflow file at a commit: the name GitHub gives the
// check runs of each of its jobs, the job's `name:` where it sets one and else its id, among the
// names of the jobs with a matrix or among those of the jobs with none, and, by that name, the
// names of the jobs each job needs. A job whose name holds an expression (`${{`) is in none of
// them, since the names of its check runs are known only once a run evaluates it. Problem, when
// set, is why the file says nothing of its jobs: it is over notes.MaxFileSize, or it does not read
// as a workflow file.
type workflowJobs struct {
	Problem string   `json:"problem,omitempty"`
	Matrix  []string `json:"matrix,omitempty"`
	Plain   []string `json:"plain,omitempty"`
	// Needs is, for each job whose `needs:` names a job, the names of the jobs it names, sorted,
	// each once, under the job's own name as Matrix or Plain holds it. A job named by an
	// expression has no entry and is the need of none, since no name of the file's own is its.
	Needs map[string][]string `json:"needs,omitempty"`
	// Expressions is whether a job of the file is named by something a run evaluates: its name
	// holds an expression, or is no scalar. The name of a check run such a job makes is known only
	// to that run, so no name of the file's own says which job made a given check run.
	Expressions bool `json:"expressions,omitempty"`
}

// Reads keeps what a recorder reads of GitHub for the life of the process, since none of it
// changes: a check run's name and commit, by repository and id, what the spec files hold, by
// repository and commit, and the jobs of a workflow file, by repository, commit and path. Each is
// held as JSON in a byte-bounded cache, so many runs and commits cannot grow it without bound
// (bytelru). The zero value is ready: its first read makes the caches. The API's server holds one
// for the results route (package api's server.specReads).
type Reads struct {
	once      sync.Once
	checkRuns *bytelru.Cache[string, []byte]
	checks    *bytelru.Cache[string, []byte]
	workflows *bytelru.Cache[string, []byte]
}

// The bounds of the three caches: a check run is a hundred bytes, a commit's checks a few hundred
// bytes each, and a workflow file's jobs a name each and the names of the jobs each needs. The
// names are a part of a file of at most notes.MaxFileSize, so the jobs of a file within that bound
// fit the workflow cache, but for a file whose needs name one long name many times: bytelru keeps
// no entry over its whole bound, so GitHub is asked for that file at each read of it.
const (
	specCheckRunCacheBytes = 1 << 20
	specChecksCacheBytes   = 16 << 20
	specWorkflowCacheBytes = 4 << 20
)

func (c *Reads) init() {
	c.once.Do(func() {
		c.checkRuns = bytelru.New[string, []byte](specCheckRunCacheBytes)
		c.checks = bytelru.New[string, []byte](specChecksCacheBytes)
		c.workflows = bytelru.New[string, []byte](specWorkflowCacheBytes)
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

// JobOfCheckRun is the job and the leg that checkRun ran, checkRun being the check run of run (to
// the results route, the run of the result's token; to Dispatch's read of a CI-results run, the
// run read, delivery.CIResults) and reader the reader of run's repository,
// where the workflow file the job ran shows that job to be the one check names (check being the
// facts the files give the check of that id), or the refusal: a *NotThisJobError saying why, or a
// *WorkflowReadError for the file. That file is the run's workflow at run.JobWorkflowSHA, the
// commit of it whose jobs ran, and not at run.SHA, the commit the run tested: for a run of a
// branch that calls the default branch's file, the branch's own copy at its commit can hold a job
// the copy that ran lacks, or lack one it holds. The name is read every way readingsOf reads it.
// A reading is the job's where its part is the job's name and workflowJobs.whyNotTheJob finds
// nothing against it, or where legOf reads its part as a leg of the job and
// workflowJobs.whyNotALeg finds nothing against it, and no job of the file makes another reading
// (workflowJobs.otherReading). A name with no reading of either shape is refused before the file
// is read.
func (c *Reads) JobOfCheckRun(ctx context.Context, reader *Repository, run oauthwire.Run, checkRun githubapp.CheckRun, id string, check CheckFacts) (job, leg string, err error) {
	readings := readingsOf(checkRun.Name)
	var shaped []checkRunReading
	for _, reading := range readings {
		if _, isLeg := legOf(reading.part, check.Job); isLeg || reading.part == check.Job {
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
		if readLeg, isLeg := legOf(reading.part, check.Job); isLeg {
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

// NeededJobs is the names of the jobs that the job named name, in the workflow file at path in
// reader's repository at commit, needs, directly or through a job it needs, each once and sorted
// (workflowJobs.Needs). GitHub skips a job one of whose needs did not succeed, unless its `if:`
// says otherwise, so Dispatch's read of a CI-results run asks it of a reporting job GitHub skipped.
// The file is read as JobOfCheckRun reads it (workflowAt), so an error is GitHub's or the read's,
// and a file that says nothing of its jobs, its Problem set, names none.
func (c *Reads) NeededJobs(ctx context.Context, reader *Repository, commit, path, name string) ([]string, error) {
	jobs, err := c.workflowAt(ctx, reader, commit, path)
	if err != nil {
		return nil, err
	}
	needed := map[string]bool{}
	pending := slices.Clone(jobs.Needs[name])
	for len(pending) > 0 {
		job := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if !needed[job] {
			needed[job] = true
			pending = append(pending, jobs.Needs[job]...)
		}
	}
	return slices.Sorted(maps.Keys(needed)), nil
}

// CalledJobSeparator is what GitHub writes between the calling job's name and the called job's in
// the name of the check run of a job of a called (reusable) workflow.
const CalledJobSeparator = " / "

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
// values, so either can hold " / ", and no one " / " is where the calling job's name ends.
func readingsOf(name string) []checkRunReading {
	readings := []checkRunReading{{part: name}}
	for at := 1; at+len(CalledJobSeparator) < len(name); at++ {
		if strings.HasPrefix(name[at:], CalledJobSeparator) {
			readings = append(readings, checkRunReading{caller: name[:at], part: name[at+len(CalledJobSeparator):]})
		}
	}
	return readings
}

// otherReading is why jobs, the jobs of the workflow file the job ran (where names that file at
// its commit), show a reading of readings other than taken to be a check run a job of theirs
// makes, or "" where they show none: such a name reads as two check runs, so it does not say
// which job ran. A job with no matrix makes the check run of its name, and a matrix job can make
// one that legOf reads as a leg of it, since Dispatch reads no matrix values.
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
			if leg, ok := legOf(reading.part, matrixJob); ok {
				return fmt.Sprintf("and it reads too as %q%s, which the matrix job %q in %s can make for its leg %q, so the name does not say which job ran", reading.part, called, matrixJob, where, leg)
			}
		}
	}
	return ""
}

// legOf reads name, a check run's name, as GitHub names the check run of one leg of a matrix job
// called job: the job's name, " (", the leg's matrix values, ")". The leg is all that the
// parentheses hold, a matrix value that holds parentheses of its own included; ok is false for any
// other name, and for a job of no name. GitHub writes that shape for a job that is no leg too, one
// whose own name ends in parentheses, so the shape alone makes no check run a leg: JobOfCheckRun
// takes the leg only where the workflow file the job ran says so (workflowJobs.whyNotALeg).
func legOf(name, job string) (leg string, ok bool) {
	if job == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(name, job+" (")
	if !ok {
		return "", false
	}
	leg, ok = strings.CutSuffix(rest, ")")
	return leg, ok && leg != ""
}

// whyNotTheJob is why jobs, the jobs of the workflow file the job ran (where names that file at
// its commit), do not show the check run called name to be the job of that very name, or "" where
// they show it. The one job of the file named name must have no matrix, since every leg of a
// matrix job carries its values in its name, so a matrix job named name makes no check run of
// that name at all. JobOfCheckRun takes a name only where one job of the file has it, so the name
// is refused where a second job has it, whatever its kind (named counts both). The name is refused
// too where a matrix job J can make it for a leg (legOf(name, J)), and where a job's name holds
// an expression. A matrix job's legs are known only once a run expands its matrix, and Dispatch
// reads no matrix values, so the leg's shape alone refuses the name.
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
// its commit), do not show the check run called name, which legOf reads as a leg of job, to be a
// leg of job, or "" where they show it. They show it where some job named job has a matrix, no
// job with no matrix is named name, no other matrix job can make the name for a leg of its own,
// and no job's name holds an expression: such a job, or a name a run evaluates, can make a check
// run of that very name, so the name would not say which job ran. A file that says nothing of its
// jobs shows nothing.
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
// a check run called name for a leg of its own (legOf), so the name does not say which job ran, or
// "" where none can. A second matrix job named own is such another job. Dispatch reads no matrix
// values, so a job whose legs' names can be name is one that can make it.
func (jobs workflowJobs) otherMatrixJobsLeg(name, own, where string) string {
	skipped := own == ""
	for _, matrixJob := range jobs.Matrix {
		if !skipped && matrixJob == own {
			skipped = true
			continue
		}
		if leg, ok := legOf(name, matrixJob); ok {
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
// the process's cached answer, or the file GitHub serves read with readWorkflowJobs. A file over
// notes.MaxFileSize, or one whose answer is over the response limit Dispatch reads a file within,
// is a problem of the file and not a GitHub that did not answer: a commit's file never changes, so
// every read of it answers the same.
func (c *Reads) workflowAt(ctx context.Context, reader *Repository, commit, path string) (workflowJobs, error) {
	c.init()
	return readCached(c.workflows, reader.full+"@"+commit+":"+path, func() (workflowJobs, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return workflowJobs{}, err
		}
		content, err := reader.github.File(ctx, token, reader.owner, reader.name, commit, path)
		var tooLarge *githubapp.ResponseTooLargeError
		switch {
		case errors.Is(err, notes.ErrFileTooLarge):
			return workflowJobs{Problem: err.Error()}, nil
		case errors.As(err, &tooLarge):
			return workflowJobs{Problem: fmt.Sprintf("GitHub's answer for it is over %d bytes, the most Dispatch reads of one file", tooLarge.Limit)}, nil
		case err != nil:
			return workflowJobs{}, err
		}
		return readWorkflowJobs(content), nil
	})
}

// readWorkflowJobs reads the jobs of a workflow file (workflowJobs). A job's name is its `name:`
// where that is set, else its id, as GitHub names the job's check runs. A job has a matrix where
// its `strategy.matrix` is a mapping with a key, or an expression, which GitHub expands into legs
// when the run starts. A job's needs are the jobs its `needs:` names, one id or a sequence of
// them, an alias read as what it names, each by its name; an id of no job, or of a job named by an
// expression, is left out. A file that YAML cannot read into jobs is a problem of the file.
func readWorkflowJobs(content []byte) workflowJobs {
	var workflow struct {
		Jobs map[string]struct {
			Name     yaml.Node `yaml:"name"`
			Needs    yaml.Node `yaml:"needs"`
			Strategy struct {
				Matrix yaml.Node `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(content, &workflow); err != nil {
		return workflowJobs{Problem: fmt.Sprintf("it does not read as a workflow file: %v", err)}
	}
	var jobs workflowJobs
	// names is the name of each job, by id, that is named by no expression: the jobs a `needs:`
	// can name.
	names := make(map[string]string, len(workflow.Jobs))
	for id, job := range workflow.Jobs {
		name := id
		if node := YAMLValue(&job.Name); node.Kind != 0 && node.Tag != "!!null" {
			if node.Kind != yaml.ScalarNode {
				jobs.Expressions = true
				continue
			}
			name = node.Value
		}
		if strings.Contains(name, "${{") {
			jobs.Expressions = true
			continue
		}
		names[id] = name
		matrix := YAMLValue(&job.Strategy.Matrix)
		if matrix.Kind == yaml.MappingNode && len(matrix.Content) > 0 ||
			matrix.Kind == yaml.ScalarNode && matrix.Tag != "!!null" && matrix.Value != "" {
			jobs.Matrix = append(jobs.Matrix, name)
		} else {
			jobs.Plain = append(jobs.Plain, name)
		}
	}
	for id, job := range workflow.Jobs {
		name, named := names[id]
		if !named {
			continue
		}
		needs := YAMLValue(&job.Needs)
		items := []*yaml.Node{needs}
		if needs.Kind == yaml.SequenceNode {
			items = needs.Content
		}
		for _, item := range items {
			item = YAMLValue(item)
			needed, isJob := names[item.Value]
			if item.Kind != yaml.ScalarNode || item.Tag == "!!null" || !isJob {
				continue
			}
			if jobs.Needs == nil {
				jobs.Needs = map[string][]string{}
			}
			jobs.Needs[name] = append(jobs.Needs[name], needed)
		}
	}
	// Sorted, so one file is held as one encoding whatever order the map gives its jobs in; the
	// encoding writes Needs' keys sorted.
	slices.Sort(jobs.Matrix)
	slices.Sort(jobs.Plain)
	for name, needed := range jobs.Needs {
		slices.Sort(needed)
		jobs.Needs[name] = slices.Compact(needed)
	}
	return jobs
}

// YAMLValue is the node an alias names, followed to the end, or node itself where it is no alias.
func YAMLValue(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

// CutObserved is what a result keeps of what a job observed: the text whole when it is
// contracts.SpecCheckObservedMax runes or fewer, else its first contracts.SpecCheckObservedStart
// runes, contracts.SpecCheckObservedCutNote and its last contracts.SpecCheckObservedEnd runes,
// that many runes in all, so the stored text keeps the test's name at its start and why it failed
// at its end, and says that the middle was cut. `dispatch result --project` cuts by the same rule
// before it sends the text.
func CutObserved(text string) string {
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

// RowQueryer is what Insert writes a row through: a transaction (pgx.Tx) or a pool.
type RowQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Row is one row of spec_check_results before it is written: what the request or Dispatch's read
// of the run and the spec files gave, the run read whole (oauthwire.Run), from which the row's
// repository, commit, check run, run and attempt columns and the attestation's subject and run are
// all derived, and its recorder, which the attestation carries whole and whose session the row's
// session column holds. The attestation the row stores is built from it alone (Insert).
type Row struct {
	Project, Check, ProcedureDigest, Job, Leg string
	Run                                       oauthwire.Run
	Verdict, Observed                         string
	Test                                      model.SpecCheckTest
	Recorder                                  model.SpecCheckRecorder
}

// Insert is the one writer of spec_check_results: it appends row with the in-toto statement of
// it, whose recorded_at is the row's own (the transaction's now(), written in UTC with a Z so
// every reader decodes one instant the same way), and answers the row as the read answers it.
// Nothing updates or deletes a row.
func Insert(ctx context.Context, q RowQueryer, row Row) (model.SpecCheckResult, error) {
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
		return model.SpecCheckResult{}, fmt.Errorf("encode a spec check result: %w", err)
	}
	var (
		result model.SpecCheckResult
		stored []byte
	)
	if err := q.QueryRow(ctx, `
		insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
			check_run_id, run_id, attempt, verdict, attestation, session)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
			jsonb_set($12::jsonb, '{predicate,recorded_at}',
				to_jsonb(to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))), $13)
		returning id::text, seq, attestation`,
		row.Project, run.Repository, row.Check, run.SHA, row.ProcedureDigest, row.Job, row.Leg,
		run.CheckRun, run.ID, run.Attempt, row.Verdict, encoded, row.Recorder.Session,
	).Scan(&result.ID, &result.Seq, &stored); err != nil {
		return model.SpecCheckResult{}, fmt.Errorf("insert a spec check result: %w", err)
	}
	if err := json.Unmarshal(stored, &result.Attestation); err != nil {
		return model.SpecCheckResult{}, fmt.Errorf("decode a stored spec check result: %w", err)
	}
	result.Kind = model.SpecCheckResultKindRun
	return result, nil
}

// IsProjectsDefaultRepository answers whether repository, the repository GitHub names a run by,
// is the default repository of project (projects.default_repo), the one repository Dispatch gives
// a project: a project has one or none (package api's project_default_repository.go), so a project
// with none is the project of no run. The stored default is read under the name its repository is
// called today (refs.CanonicalRepoSQL over the column and renames, the pairs the boot read), as PUT
// /api/v1/projects/{key}/default-repository stores the default, so a default that a build before
// this one stored under a name its repository was renamed away from is still the run's
// repository. The run's repository is compared as GitHub names it, in the broker's token of the
// run or in GitHub's answer for the run, and never renamed: GitHub names a renamed repository's
// runs by its new name, so a run named by an old name is a run of a repository made under that
// name since the rename, which is not the project's. GitHub spells a repository as its owner does
// and Dispatch stores the default lowercased, so both sides are compared lowercased, as every
// comparison of a repository is (defaultRepositoryIs). The results route asks it of the run its
// token names; Dispatch's read of a CI-results run asks DefaultRepositoryProjects, by the same test.
func IsProjectsDefaultRepository(ctx context.Context, q RowQueryer, renames refs.Renames, project, repository string) (bool, error) {
	var isDefault bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from projects where key = $1 and `+defaultRepositoryIs(renames, "$2")+`)`,
		project, repository).Scan(&isDefault); err != nil {
		return false, fmt.Errorf("read whether %s is the default repository of %s: %w", repository, project, err)
	}
	return isDefault, nil
}

// DefaultRepositoryProjects is every project whose default repository is repository, by key, as
// IsProjectsDefaultRepository compares the two (defaultRepositoryIs), and none for a repository no
// project defaults to. The schema lets two projects default to one repository (projects.default_repo
// carries no unique index), and a rename can make two stored defaults one repository, so a caller
// is given every such project rather than one: Dispatch's intake and its CI reconcile pass ask it
// which project a CI-results run of the repository is read for, and the read refuses a run of a
// repository two projects default to.
func DefaultRepositoryProjects(ctx context.Context, q Queryer, renames refs.Renames, repository string) ([]string, error) {
	rows, err := q.Query(ctx, `select key from projects where `+defaultRepositoryIs(renames, "$1")+` order by key`, repository)
	if err != nil {
		return nil, fmt.Errorf("read the projects whose default repository is %s: %w", repository, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects whose default repository is %s: %w", repository, err)
	}
	return projects, nil
}

// defaultRepositoryIs is the SQL test that a row of projects defaults to the repository the
// parameter repository names: the stored default under the name its repository is called today
// (refs.CanonicalRepoSQL over renames) and the repository as GitHub names it, never renamed, each
// lowercased (IsProjectsDefaultRepository).
func defaultRepositoryIs(renames refs.Renames, repository string) string {
	return `lower(` + refs.CanonicalRepoSQL(renames, "default_repo") + `) = lower(` + repository + `)`
}

// Queryer is what Results, ReadsAt and DefaultRepositoryProjects read rows through: a transaction
// (pgx.Tx) or a pool.
type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Results is the results read, GET /api/v1/projects/{key}/results's: every stored result of
// project at commit, of check alone where check is not empty, newest first by record number, each
// as Insert answered it.
func Results(ctx context.Context, q Queryer, project, commit, check string) ([]model.SpecCheckResult, error) {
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
