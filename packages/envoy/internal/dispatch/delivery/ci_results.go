package delivery

// ci_results.go is Dispatch's own read of a CI run: a completed run of .github/workflows/ci.yaml
// (contracts.CIResultsPath) of a project's default repository. Each leg of that workflow's Bazel
// test jobs uploads its spec report, the artifact spec-report--<job id>--<leg>: the go test -json
// events of every Go test result of the leg's run, executed or reused from Bazel's cache, and each
// go test report its tests leave in their outputs, a formal model's among them
// (.github/scripts/leg-evidence.sh). Dispatch reads the run, the spec files at its commit, its
// attempt's jobs and the report of each leg of each job a program check names with its own GitHub
// App, holds the run to each condition of the read in one order, and writes every result of the
// run in one transaction with the record of the read, or records the first condition it fails as
// its refusal (specresults.RecordRead, specresults.RefuseRead). The intake, which hears of a run
// from GitHub's workflow_run event, and the CI reconcile pass, which lists the runs no event
// brought, read a run through CIResults.Read. The workflow file is named once, in package
// contracts, whose GithubEnvelopes relays a completed run of it.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specreport"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// specReportPrefix starts the name of the artifact each leg uploads its spec report as,
	// spec-report--<job id>--<leg> (specReportArtifact), the name spec-check's citations reads a
	// job's report by too. The artifact's zip holds two files: specTreeFile, the root tree of the
	// commit the leg tested, `git rev-parse HEAD^{tree}` in its checkout, and specReportFile, the
	// report.
	specReportPrefix = "spec-report--"
	specTreeFile     = "tree"
	specReportFile   = "report.jsonl"
)

// specReportArtifact is the name of the artifact leg leg of job id uploads its report as:
// spec-report--<job id>--<leg>.
func specReportArtifact(id, leg string) string {
	return specReportPrefix + id + "--" + leg
}

// The outcomes of CIResults.Read beside specresults.ReadRecorded and specresults.ReadRefused are
// CIRunReadBefore and CIRunPending, neither of which writes anything. CIRunReadBefore is a run and
// attempt whose read is recorded already: ReadOf found the record before any read of GitHub, or
// another reader recorded the run between that and this read's write. CIRunPending is a run whose
// attempt has not completed, or one GitHub names no such attempt of yet: a later read reads it.
const (
	CIRunReadBefore = "read_before"
	CIRunPending    = "pending"
)

// ErrAttemptNotLatest is CIResults.Read's answer for an attempt of a run that GitHub names a later
// attempt of: GitHub's run, its status and its artifacts are those of the latest attempt, so the
// read takes the latest attempt alone, and the caller reads that one. Nothing is written.
var ErrAttemptNotLatest = errors.New("the attempt is not the run's latest")

// CIRunRead is what one CIResults.Read did: its outcome (specresults.ReadRecorded,
// specresults.ReadRefused, CIRunReadBefore or CIRunPending), a refusal's code and words, and how
// many results a recorded read wrote.
type CIRunRead struct {
	Outcome     string
	Code, Words string
	Results     int
}

// CIResults reads CI runs with Dispatch's own GitHub App and records each one's results once
// (Read). It holds the pool it records through, the App's client, the clock its page reads wait
// on, and the reads of GitHub that do not change, held for the life of the process
// (specresults.Reads). Its zero value is not usable: NewCIResults makes one.
type CIResults struct {
	pool   *store.Pool
	github *githubapp.Client
	// clock is what every GitHub page read of a Read waits on between its tries (readGitHubPage):
	// clock.Real, which NewCIResults gives it, or the intake's clock, which newIntake sets.
	clock pageClock
	reads specresults.Reads
}

// NewCIResults is the reader of CI runs that records through pool and reads GitHub with github,
// and whose page reads wait between their tries on the real clock.
func NewCIResults(pool *store.Pool, github *githubapp.Client) *CIResults {
	return &CIResults{pool: pool, github: github, clock: clock.Real()}
}

// ciRunRefusal is the first condition of the read a run fails: its code and its words, which name
// what GitHub's record of the run showed.
type ciRunRefusal struct {
	code  apicode.Code
	words string
}

// refusedAs is the refusal of code, its words written from format and args.
func refusedAs(code apicode.Code, format string, args ...any) *ciRunRefusal {
	return &ciRunRefusal{code: code, words: fmt.Sprintf(format, args...)}
}

// Read reads attempt key.Attempt of run key.RunID of key.Repository, the default repository of
// project, and records it once: every result of the run, or the first condition the run fails.
//
// It asks first whether a read of the run and attempt is recorded (specresults.ReadOf), and reads
// nothing of GitHub where one is (CIRunReadBefore). Then it reads the run: an attempt later than
// the run's latest, or the latest while it has not completed, is CIRunPending, and an attempt
// before the latest is ErrAttemptNotLatest, each with nothing written. A completed run is held to
// these conditions in this order, and the first it fails is its refusal (specresults.RefuseRead):
//
//  1. the repository GitHub names the run by is the one read, and it is project's default
//     repository, and no other project's (specresults.DefaultRepositoryProjects):
//     REPOSITORY_NOT_THE_PROJECTS. The record of a read is one for each run and attempt, whatever
//     its project, so a run of a repository two projects default to is refused, its words naming
//     each of them, rather than recorded for one of them; a person mends it by giving one of the
//     projects another default;
//  2. its path is CIResultsPath: RUN_NOT_CI;
//  3. its head repository is its own repository, so no fork's code ran in it: RUN_OF_A_FORK;
//  4. the graph logic takes the spec files at the run's commit (specresults.Reads.FilesAt):
//     SPEC_FILES_REFUSED;
//  5. for each job a program check of the files names, in the order of the job ids, each leg of it
//     in the attempt (legsOf), in the order of the legs: one job of the attempt has the leg's name
//     (CHECK_NOT_THIS_JOBS); GitHub names the run's commit as the leg's head_sha
//     (CHECK_RUN_NOT_THE_RUNS); its artifact spec-report--<job id>--<leg> is listed, and the newest
//     of that name was created while the leg ran (ARTIFACT_MISSING), every artifact of that name
//     is one of this run (ARTIFACT_NOT_THE_RUNS), the newest is not expired and not gone
//     (ARTIFACT_EXPIRED), its bytes are its digest (ARTIFACT_NOT_ITS_DIGEST), and it is a zip of
//     the two files tree and report.jsonl within SpecReportZipLimit, SpecTreeLimit and
//     SpecReportLimit, tree a tree's 40 hex digits (ARTIFACT_SHAPE_REFUSED); the tree the leg
//     tested is the run's commit's (TREE_NOT_THE_COMMITS), which a pull request's run tests only
//     where its head holds its base, since it tests GitHub's merge of the two; report.jsonl reads
//     as a go test -json report (ARTIFACT_SHAPE_REFUSED); and GitHub names the check run of the
//     leg whose report holds a check's test (CHECK_NOT_THIS_JOBS).
//
// A run that holds them all has every result of its reports written in one transaction with the
// record of the read (specresults.RecordRead): each outcome specreport.PlanReports gives a check
// of a job over the reports of all the job's legs together, which specreport.Recorded takes, at
// the run's commit, with the job, the leg whose report holds the check's test and that leg's check
// run, the run and the attempt, the observed text cut (specresults.CutObserved), and Dispatch's
// read as its recorder. A report holds every Go test its leg ran, so the read takes the tests the
// checks name and leaves the others. The run's predicate names GitHub's event of the run and the
// ref of its head branch, refs/heads/<head_branch>, whose head is the commit the results are of: a
// pull request's head branch for a pull_request run.
//
// Only a fact of the run is a refusal. Every other failure is an error, which writes no row and
// leaves the run to the next read: an attempt that is not the run's latest, which the read asks
// GitHub again before it records a refusal, since a re-run that starts during the read replaces
// the earlier attempt's artifacts of the legs it runs again; GitHub's answer to the read of the
// run, of its jobs, of its commit's tree or of its artifacts that is not a 200, whatever its
// status (a rate limit, a 5xx, a 403 or a 404 for the App's access, ErrRunNotFound and
// ErrRunRefused among them); a failed read of the spec files (the App's 403 or 404 for one
// included, which is the App's access and not the run); a download that GitHub refuses with its
// 403 or that storage does not answer; a timeout; and Postgres not answering.
func (c *CIResults) Read(ctx context.Context, project string, key specresults.RunKey) (CIRunRead, error) {
	owner, name, err := refs.SplitGitHubRepo(key.Repository)
	if err != nil {
		return CIRunRead{}, fmt.Errorf("read CI-results run %d attempt %d: %w", key.RunID, key.Attempt, err)
	}
	if key.RunID <= 0 || key.Attempt <= 0 {
		return CIRunRead{}, fmt.Errorf("read CI-results run %d attempt %d of %q: no attempt of a run of an owner/name", key.RunID, key.Attempt, key.Repository)
	}
	if _, found, err := specresults.ReadOf(ctx, c.pool, key); err != nil {
		return CIRunRead{}, err
	} else if found {
		return CIRunRead{Outcome: CIRunReadBefore}, nil
	}
	run, err := FetchWorkflowRun(ctx, c.clock, c.github, owner, name, key.RunID)
	if err != nil {
		return CIRunRead{}, fmt.Errorf("read CI-results run %d attempt %d: %w", key.RunID, key.Attempt, err)
	}
	if run.RunAttempt == nil {
		return CIRunRead{}, fmt.Errorf("read CI-results run %d of %s: GitHub names no attempt of it", key.RunID, key.Repository)
	}
	switch latest := int64(*run.RunAttempt); {
	case latest < key.Attempt:
		return CIRunRead{Outcome: CIRunPending}, nil
	case latest > key.Attempt:
		return CIRunRead{}, fmt.Errorf("read CI-results run %d attempt %d of %s: GitHub names attempt %d its latest: %w", key.RunID, key.Attempt, key.Repository, latest, ErrAttemptNotLatest)
	case run.Status != "completed":
		return CIRunRead{Outcome: CIRunPending}, nil
	}

	read := specresults.RunRead{RunKey: key, Project: project, WorkflowPath: run.Path, Event: valueOf(run.Event), HeadSHA: run.HeadSHA}
	rows, refused, err := c.judge(ctx, project, key, owner, name, run)
	if err != nil {
		return CIRunRead{}, err
	}
	if refused != nil {
		if err := c.stillLatest(ctx, owner, name, key); err != nil {
			return CIRunRead{}, err
		}
		alreadyRead, err := specresults.RefuseRead(ctx, c.pool, read, refused.code.V1Name(), refused.words)
		switch {
		case err != nil:
			return CIRunRead{}, err
		case alreadyRead:
			return CIRunRead{Outcome: CIRunReadBefore}, nil
		}
		return CIRunRead{Outcome: specresults.ReadRefused, Code: refused.code.V1Name(), Words: refused.words}, nil
	}
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return CIRunRead{}, fmt.Errorf("record the results of CI-results run %d attempt %d: %w", key.RunID, key.Attempt, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, alreadyRead, err := specresults.RecordRead(ctx, tx, read, rows)
	if err != nil {
		return CIRunRead{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CIRunRead{}, fmt.Errorf("commit the results of CI-results run %d attempt %d: %w", key.RunID, key.Attempt, err)
	}
	if alreadyRead {
		return CIRunRead{Outcome: CIRunReadBefore}, nil
	}
	return CIRunRead{Outcome: specresults.ReadRecorded, Results: len(results)}, nil
}

// stillLatest answers ErrAttemptNotLatest where GitHub now names a later attempt of run key.RunID
// than key.Attempt, and nil where key.Attempt is still its latest.
func (c *CIResults) stillLatest(ctx context.Context, owner, name string, key specresults.RunKey) error {
	run, err := FetchWorkflowRun(ctx, c.clock, c.github, owner, name, key.RunID)
	if err != nil {
		return fmt.Errorf("read CI-results run %d attempt %d again: %w", key.RunID, key.Attempt, err)
	}
	if run.RunAttempt != nil && int64(*run.RunAttempt) > key.Attempt {
		return fmt.Errorf("read CI-results run %d attempt %d of %s: GitHub names attempt %d its latest: %w", key.RunID, key.Attempt, key.Repository, *run.RunAttempt, ErrAttemptNotLatest)
	}
	return nil
}

// judge holds run, attempt key.Attempt of run key.RunID of owner/name, completed, to the
// conditions of Read in their order, and answers every result of its reports, or the first
// condition it fails, or an error that leaves the run to the next read.
func (c *CIResults) judge(ctx context.Context, project string, key specresults.RunKey, owner, name string, run FetchedRun) ([]specresults.Row, *ciRunRefusal, error) {
	if !strings.EqualFold(run.Repository, key.Repository) {
		return nil, refusedAs(apicode.RepositoryNotTheProjects,
			"GitHub names %q as the repository of run %d, which was read as a run of %s: a run's results are recorded as a run of its own repository alone, which must be the default repository of project %s",
			githubapp.ShownBody(run.Repository), key.RunID, key.Repository, project), nil
	}
	projects, err := specresults.DefaultRepositoryProjects(ctx, c.pool, run.Repository)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case !slices.Contains(projects, project):
		return nil, refusedAs(apicode.RepositoryNotTheProjects,
			"%s, the repository GitHub names run %d by, is not the default repository of project %s", run.Repository, key.RunID, project), nil
	case len(projects) > 1:
		return nil, refusedAs(apicode.RepositoryNotTheProjects,
			"%s, the repository GitHub names run %d by, is the default repository of the projects %s: a run's results are recorded for the one project whose default repository the run's repository is, so Dispatch records them for none of these until one of them defaults to another repository",
			run.Repository, key.RunID, strings.Join(projects, ", ")), nil
	}
	if run.Path != contracts.CIResultsPath {
		return nil, refusedAs(apicode.RunNotCI,
			"GitHub names run %d a run of %q, and Dispatch records the results of a run of %s alone",
			key.RunID, githubapp.ShownBody(run.Path), contracts.CIResultsPath), nil
	}
	if !strings.EqualFold(run.HeadRepository, run.Repository) {
		head := "no head repository"
		if run.HeadRepository != "" {
			head = fmt.Sprintf("the head repository %q", githubapp.ShownBody(run.HeadRepository))
		}
		return nil, refusedAs(apicode.RunOfAFork,
			"GitHub names %s for run %d of %s: a run whose head is another repository's, a pull request's from a fork among them, runs code nobody pushed to %s, so Dispatch records none of its results",
			head, key.RunID, run.Repository, run.Repository), nil
	}

	reader := specresults.NewRepository(c.github, run.Repository)
	files, err := c.reads.FilesAt(ctx, reader, run.HeadSHA)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s of %s at %s: %w", specresults.Dir, run.Repository, run.HeadSHA, err)
	}
	if files.Problems > 0 {
		return nil, refusedAs(apicode.SpecFilesRefused, "%s", files.Refusal(run.Repository, run.HeadSHA)), nil
	}
	tree := files.Tree()
	named := checksJobs(tree)
	if len(named) == 0 {
		return nil, nil, nil
	}

	jobs, err := ListWorkflowRunAttemptJobs(ctx, c.clock, c.github, owner, name, key.RunID, int(key.Attempt))
	if err != nil {
		return nil, nil, err
	}
	ref := ""
	if branch := valueOf(run.HeadBranch); branch != "" {
		ref = "refs/heads/" + branch
	}
	judged := &judgedRun{
		ci: c, owner: owner, name: name, project: project, tree: tree, files: files,
		base: oauthwire.Run{
			Repository: run.Repository, WorkflowRef: run.Repository + "/" + contracts.CIResultsPath + "@" + ref,
			Ref: ref, SHA: run.HeadSHA, EventName: valueOf(run.Event), Workflow: contracts.CIResultsPath,
			ID: key.RunID, Attempt: key.Attempt,
		},
	}
	var rows []specresults.Row
	for _, id := range named {
		var reports []legReport
		for _, leg := range legsOf(jobs, id) {
			report, refused, err := judged.readReport(ctx, id, leg)
			if err != nil || refused != nil {
				return nil, refused, err
			}
			reports = append(reports, report)
		}
		planned, refused := judged.rowsOf(id, reports)
		if refused != nil {
			return nil, refused, nil
		}
		rows = append(rows, planned...)
	}
	return rows, nil, nil
}

// checksJobs is the jobs the checks of tree name, sorted and each once: the job id the test part
// of each program check names, the jobs whose legs' reports the read looks for.
func checksJobs(tree specgraph.Tree) []string {
	jobs := map[string]bool{}
	for _, check := range tree.Checks {
		if check.Procedure == specgraph.ProcedureProgram && check.Test != nil && check.Test.Job != "" {
			jobs[check.Test.Job] = true
		}
	}
	return slices.Sorted(maps.Keys(jobs))
}

// legJob is one leg of a job of the attempt: the job as GitHub lists it, its leg, and how many jobs
// of the attempt GitHub names as that leg.
type legJob struct {
	job   FetchedJob
	leg   string
	named int
}

// legsOf is the legs of job id among the attempt's jobs, in the order of their numbers: each job
// GitHub names `<id> (<leg>)`, the leg a number from 1, as GitHub names the check run of each leg
// of a matrix job whose one matrix key is the leg, as each Bazel test job of ci.yaml is, but one
// whose conclusion GitHub names skipped, since a job its `if:` kept from running uploads no report.
// A leg two jobs are named as is one leg here, which its read refuses (readReport).
func legsOf(jobs []FetchedJob, id string) []legJob {
	byLeg := map[string][]FetchedJob{}
	for _, job := range jobs {
		leg, ok := strings.CutPrefix(job.Name, id+" (")
		if !ok {
			continue
		}
		if leg, ok = strings.CutSuffix(leg, ")"); ok && isLegNumber(leg) {
			byLeg[leg] = append(byLeg[leg], job)
		}
	}
	numbers := slices.SortedFunc(maps.Keys(byLeg), func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	var legs []legJob
	for _, leg := range numbers {
		named := byLeg[leg]
		if len(named) == 1 && named[0].Conclusion != nil && *named[0].Conclusion == "skipped" {
			continue
		}
		legs = append(legs, legJob{job: named[0], leg: leg, named: len(named)})
	}
	return legs
}

// isLegNumber reports whether text is a leg's number as a test job's matrix names it: digits, the
// first of them not 0.
func isLegNumber(text string) bool {
	return text != "" && text[0] != '0' && strings.Trim(text, "0123456789") == ""
}

// judgedRun is what judge reads the report of each leg of a run with, the same for every leg: the
// reader of CI runs (ci), the run's owner and name, the project it is read for, the spec files at
// the run's commit (files) and their checks as specresults.Files.Tree reads them (tree), the run
// every row is of, but for its check run (base), and the root tree of the run's commit, which the
// first leg's read asks GitHub for (commitTree).
type judgedRun struct {
	ci                   *CIResults
	owner, name, project string
	tree                 specgraph.Tree
	files                specresults.Files
	base                 oauthwire.Run
	headTree             string
}

// commitTree is the root tree of the run's commit, as GitHub names it, read once a run.
func (r *judgedRun) commitTree(ctx context.Context) (string, error) {
	if r.headTree != "" {
		return r.headTree, nil
	}
	token, err := r.ci.github.RepositoryToken(ctx, r.owner, r.name)
	if err != nil {
		return "", fmt.Errorf("mint installation token to read the tree of %s at %s: %w", r.base.Repository, r.base.SHA, err)
	}
	tree, err := r.ci.github.CommitTree(ctx, token, r.owner, r.name, r.base.SHA)
	if err != nil {
		return "", fmt.Errorf("read the tree of %s at %s: %w", r.base.Repository, r.base.SHA, err)
	}
	r.headTree = tree
	return tree, nil
}

// legReport is the report of one leg: the leg, and the outcome of each test of its report as
// specgraph.ReadGoTestJSON reads it.
type legReport struct {
	legJob
	ran []specgraph.TestOutcome
}

// errTreeShape and errAnotherTree end the read of a leg's report at its file tree: one that is no
// tree's 40 hex digits, and one that is not the run's commit's tree.
var (
	errTreeShape   = errors.New("the file tree is no tree's 40 hex digits")
	errAnotherTree = errors.New("the leg tested another tree")
)

// readReport reads the report of leg, a leg of job id of attempt r.base.Attempt of run r.base.ID
// of r.owner/r.name, or the first condition of Read the leg's report fails, or an error that
// leaves the run to the next read. The report is read as it is unzipped, never held whole: it is
// every Go test the leg ran.
func (r *judgedRun) readReport(ctx context.Context, id string, leg legJob) (legReport, *ciRunRefusal, error) {
	job := leg.job
	if leg.named > 1 {
		return legReport{}, refusedAs(apicode.CheckNotThisJobs,
			"attempt %d of run %d has %d jobs named %q, so the name does not say whose report %s is", r.base.Attempt, r.base.ID, leg.named, job.Name, specReportArtifact(id, leg.leg)), nil
	}
	if job.HeadSHA != r.base.SHA {
		return legReport{}, refusedAs(apicode.CheckRunNotTheRuns, "%s", specresults.CheckRunCommitRefusal(
			githubapp.ShownBody(job.HeadSHA), fmt.Sprintf("job %q (check run %d)", job.Name, job.CheckRunID),
			fmt.Sprintf("run %d", r.base.ID), r.base.SHA)), nil
	}
	artifact, refused, err := r.listedReport(ctx, id, leg)
	if err != nil || refused != nil {
		return legReport{}, refused, err
	}
	what := fmt.Sprintf("artifact %d, %s, of run %d", artifact.ID, artifact.Name, r.base.ID)
	var (
		tested, commitTree string
		ran                []specgraph.TestOutcome
		unread             error
	)
	err = ReadArtifactEntries(ctx, r.ci.clock, r.ci.github, r.owner, r.name, artifact, SpecReportZipLimit,
		ArtifactEntry{Name: specTreeFile, Limit: SpecTreeLimit, Read: func(file io.Reader) error {
			read, err := io.ReadAll(file)
			if err != nil {
				return err
			}
			if tested = strings.TrimSuffix(string(read), "\n"); !isCommit(tested) {
				return errTreeShape
			}
			if commitTree, err = r.commitTree(ctx); err != nil {
				return err
			}
			if tested != commitTree {
				return errAnotherTree
			}
			return nil
		}},
		ArtifactEntry{Name: specReportFile, Limit: SpecReportLimit, Read: func(report io.Reader) error {
			ran, unread = specgraph.ReadGoTestJSON(report)
			return unread
		}})
	switch {
	case errors.Is(err, ErrArtifactNotFound):
		return legReport{}, refusedAs(apicode.ArtifactExpired, "GitHub no longer holds %s, the report of job %q: %v", what, job.Name, err), nil
	case errors.Is(err, ErrArtifactDigestMismatch):
		return legReport{}, refusedAs(apicode.ArtifactNotItsDigest, "the bytes of %s, the report of job %q, are not its digest: %v", what, job.Name, err), nil
	case errors.Is(err, ErrArtifactTooLarge), errors.Is(err, ErrArtifactShape):
		return legReport{}, refusedAs(apicode.ArtifactShapeRefused, "%s, the report of job %q, is no zip of the two files %s and %s within %d bytes zipped and %d and %d unzipped: %v",
			what, job.Name, specTreeFile, specReportFile, SpecReportZipLimit, SpecTreeLimit, SpecReportLimit, err), nil
	case errors.Is(err, errTreeShape):
		return legReport{}, refusedAs(apicode.ArtifactShapeRefused, "%s of %s, the report of job %q, holds %q, which is no tree's 40 hex digits",
			specTreeFile, what, job.Name, githubapp.ShownBody(tested)), nil
	case errors.Is(err, errAnotherTree):
		return legReport{}, refusedAs(apicode.TreeNotTheCommits,
			"job %q (check run %d) tested tree %s, and commit %s, whose results run %d's are, has tree %s: a pull request's run tests GitHub's merge of its head into its base, which holds the head's tree only where the head holds its base",
			job.Name, job.CheckRunID, tested, r.base.SHA, r.base.ID, commitTree), nil
	case unread != nil:
		return legReport{}, refusedAs(apicode.ArtifactShapeRefused, "%s of %s, the report of job %q, is no go test -json report: %v", specReportFile, what, job.Name, unread), nil
	case err != nil:
		return legReport{}, nil, fmt.Errorf("read the report of job %q of run %d: %w", job.Name, r.base.ID, err)
	}
	return legReport{legJob: leg, ran: ran}, nil, nil
}

// listedReport is the artifact of leg's report, spec-report--<id>--<leg>, of run r.base.ID of
// r.owner/r.name, or the refusal of a run whose listing shows none: GitHub lists no artifact of
// the name, or the newest, the one of the highest id, which is the latest upload, was created
// outside the leg's run (uploadedWhile), so it is an earlier attempt's upload and the leg uploaded
// none of its own (ARTIFACT_MISSING); names one of them an artifact of another run
// (ARTIFACT_NOT_THE_RUNS); or lists the newest as expired (ARTIFACT_EXPIRED), in that order. A
// failed listing is an error.
func (r *judgedRun) listedReport(ctx context.Context, id string, leg legJob) (FetchedArtifact, *ciRunRefusal, error) {
	report, runID, job := specReportArtifact(id, leg.leg), r.base.ID, leg.job
	listed, err := ListWorkflowRunArtifacts(ctx, r.ci.clock, r.ci.github, r.owner, r.name, runID, report)
	if err != nil {
		return FetchedArtifact{}, nil, err
	}
	var newest, foreign *FetchedArtifact
	for i, artifact := range listed {
		if artifact.Name != report {
			continue
		}
		if artifact.RunID != runID && foreign == nil {
			foreign = &listed[i]
		}
		if newest == nil || artifact.ID > newest.ID {
			newest = &listed[i]
		}
	}
	switch {
	case newest == nil:
		return FetchedArtifact{}, refusedAs(apicode.ArtifactMissing,
			"GitHub lists no artifact %s of run %d, the report job %q (check run %d) uploads for the checks of the spec files that name job %q", report, runID, job.Name, job.CheckRunID, id), nil
	case !uploadedWhile(*newest, job):
		return FetchedArtifact{}, refusedAs(apicode.ArtifactMissing,
			"GitHub lists artifact %d, %s, of run %d as created at %s, and job %q (check run %d) of attempt %d as run %s: the artifact is no upload of that job, so it is an earlier attempt's report, and the job uploaded none",
			newest.ID, report, runID, shownTime(newest.CreatedAt), job.Name, job.CheckRunID, r.base.Attempt, jobSpan(job)), nil
	case foreign != nil:
		return FetchedArtifact{}, refusedAs(apicode.ArtifactNotTheRuns,
			"GitHub lists artifact %d, %s, among the artifacts of run %d, and names it an artifact of run %d: a leg's report is an artifact of its own run",
			foreign.ID, report, runID, foreign.RunID), nil
	case newest.Expired:
		return FetchedArtifact{}, refusedAs(apicode.ArtifactExpired,
			"GitHub lists artifact %d, %s, of run %d, the report of job %q, as expired: its bytes are no longer kept", newest.ID, report, runID, job.Name), nil
	}
	return *newest, nil, nil
}

// uploadedWhile reports whether GitHub names artifact created between job's start and its
// completion, both included, as GitHub names each to the second. A re-run of a run's failed jobs
// lists each job it did not run again in the new attempt with that job's own start and completion,
// so the report such a job uploaded in the earlier attempt is its upload still, and a job the
// re-run ran again whose upload failed leaves the earlier attempt's artifact of its name, created
// before it started.
func uploadedWhile(artifact FetchedArtifact, job FetchedJob) bool {
	return !artifact.CreatedAt.IsZero() && job.StartedAt != nil && job.CompletedAt != nil &&
		!artifact.CreatedAt.Before(*job.StartedAt) && !artifact.CreatedAt.After(*job.CompletedAt)
}

// jobSpan is the start and completion of job as GitHub names them, for a refusal's words.
func jobSpan(job FetchedJob) string {
	start, end := "with no start", "no completion"
	if job.StartedAt != nil {
		start = "from " + shownTime(*job.StartedAt)
	}
	if job.CompletedAt != nil {
		end = shownTime(*job.CompletedAt)
	}
	return start + " to " + end
}

// shownTime is at as a refusal's words name a time GitHub gave: RFC 3339 in UTC, or "no time" for
// a time GitHub named none of.
func shownTime(at time.Time) string {
	if at.IsZero() {
		return "no time"
	}
	return at.UTC().Format(time.RFC3339)
}

// rowsOf is a row for each check of job id that gets a result from reports, the reports of every
// leg of the job (specreport.PlanReports over their tests together, so a test two legs hold gets
// no result), each with the leg whose report holds the check's test and that leg's check run; or
// the refusal of a run where GitHub names no check run of that leg.
func (r *judgedRun) rowsOf(id string, reports []legReport) ([]specresults.Row, *ciRunRefusal) {
	var ran []specgraph.TestOutcome
	for _, report := range reports {
		ran = append(ran, report.ran...)
	}
	var rows []specresults.Row
	for _, p := range specreport.PlanReports(r.tree, id, ran) {
		if !specreport.Recorded(p.Outcome) {
			continue
		}
		facts := r.files.Checks[p.Check]
		leg := legHolding(reports, specgraph.Test{Runner: facts.Runner, Selector: facts.Selector, Job: facts.Job})
		if leg.job.CheckRunID == 0 {
			return nil, refusedAs(apicode.CheckNotThisJobs,
				"GitHub names no check run of job %q of attempt %d of run %d, and a result names the check run of its job", leg.job.Name, r.base.Attempt, r.base.ID)
		}
		run := r.base
		run.CheckRun = leg.job.CheckRunID
		rows = append(rows, specresults.Row{
			Project: r.project, Check: p.Check, ProcedureDigest: facts.Digest, Job: id, Leg: leg.leg, Run: run,
			Verdict: p.Outcome, Observed: specresults.CutObserved(p.Observed),
			Test: model.SpecCheckTest{Runner: facts.Runner, Selector: facts.Selector, Job: facts.Job},
		})
	}
	return rows, nil
}

// legHolding is the leg of reports whose report holds test, a test specreport.PlanReports found
// once in the reports together, so one leg holds it.
func legHolding(reports []legReport, test specgraph.Test) legJob {
	for _, report := range reports {
		if matched, err := specgraph.MatchTests(test, report.ran); err == nil && len(matched) == 1 {
			return report.legJob
		}
	}
	return legJob{}
}

// valueOf is what s points at, and "" for nil: GitHub's event or branch, which a run read names as
// nil where GitHub sent none.
func valueOf(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
