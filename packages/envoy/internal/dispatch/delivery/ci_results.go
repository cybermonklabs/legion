package delivery

// ci_results.go is Dispatch's own read of a CI-results run: a completed run of
// .github/workflows/ci-results-push.yaml on a push, or of .github/workflows/ci-results.yaml on a
// schedule at main, of a project's default repository. Dispatch reads the run, its caller's file,
// the spec files at its commit, its attempt's jobs and each reporting job's artifact with its own
// GitHub App, holds the run to each condition of the read in one order, and writes every result of
// the run in one transaction with the record of the read, or records the first condition it fails
// as its refusal (specresults.RecordRead, specresults.RefuseRead). The intake, which hears of a run
// from GitHub's workflow_run event, and the CI reconcile pass, which lists the runs no event
// brought, read a run through CIResults.Read. The two workflow files, CIResultsPath and
// CIResultsPushPath, are named once, in package contracts, whose GithubEnvelopes relays a run of
// either.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specreport"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// ciResultsBranch is the branch a scheduled run of CIResultsPath runs at, and ciResultsRef the
	// ref a push run's call of CIResultsPath is taken at, as GitHub's referenced workflows name it.
	ciResultsBranch = "main"
	ciResultsRef    = "refs/heads/" + ciResultsBranch
	// specReportPrefix starts the name of the artifact each job of CIResultsPath uploads its report
	// as, spec-report--<job id>--<attempt> (specReportArtifact), and specReportFile is the one file
	// of that artifact's zip: the job's go test -json report.
	specReportPrefix = "spec-report--"
	specReportFile   = "report.jsonl"
)

// specReportArtifact is the name of the artifact job id of attempt uploads its report as:
// spec-report--<job id>--<attempt>.
func specReportArtifact(id string, attempt int64) string {
	return fmt.Sprintf("%s%s--%d", specReportPrefix, id, attempt)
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

// CIResults reads CI-results runs with Dispatch's own GitHub App and records each one's results
// once (Read). It holds the pool it records through, the App's client, the rename pairs the boot
// read, which a project's stored default repository is read under, and the reads of GitHub that
// do not change, held for the life of the process (specresults.Reads). Its zero value is not
// usable: NewCIResults makes one.
type CIResults struct {
	pool    *store.Pool
	github  *githubapp.Client
	renames refs.Renames
	reads   specresults.Reads
	// ignoreCallerShape turns the test of the caller's shape (callerShape) off: the negative
	// control of the test that holds that rule sets it, and nothing else does.
	ignoreCallerShape bool
	// ignoreModelsJobs turns the rule for the report of a job whose checks are all models checks
	// (modelsOfJob) off, so that every report holds the tests of its job's checks alone
	// (aChecksTest): the negative control of the test that holds that rule sets it, and nothing
	// else does.
	ignoreModelsJobs bool
}

// NewCIResults is the reader of CI-results runs that records through pool and reads GitHub with
// github, reading each project's default repository under renames.
func NewCIResults(pool *store.Pool, github *githubapp.Client, renames refs.Renames) *CIResults {
	return &CIResults{pool: pool, github: github, renames: renames}
}

// Renames is the rename pairs c was built with (NewCIResults), which it reads each project's
// default repository under.
func (c *CIResults) Renames() refs.Renames {
	return c.renames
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
//     repository under the name it has now, and no other project's
//     (specresults.DefaultRepositoryProjects): REPOSITORY_NOT_THE_PROJECTS. The record of a read
//     is one for each run and attempt, whatever its project, so a run of a repository two projects
//     default to is refused, its words naming each of them, rather than recorded for one of them;
//     a person mends it by giving one of the projects another default;
//  2. its path and event are one of the two pairs: CIResultsPushPath on a push, or CIResultsPath
//     on a schedule at the branch main: RUN_NOT_THE_PAIRS;
//  3. a push run's referenced workflows name a call of the run's repository's CIResultsPath at
//     refs/heads/main, at a commit, where the jobs are read; a scheduled run's jobs are read at its
//     own commit (calledMains): CALL_NOT_MAINS;
//  4. a push run's CIResultsPushPath at the run's commit has the shape callerShape documents:
//     CALLER_SHAPE_REFUSED;
//  5. the graph logic takes the spec files at the run's commit (specresults.Reads.FilesAt):
//     SPEC_FILES_REFUSED;
//  6. for each job of the attempt that reports (reportingJob), in the order of the job ids: where
//     GitHub names the job skipped, no job of the attempt that it needs, directly or through a job
//     it needs, in the workflow file the job ran (specresults.Reads.NeededJobs), has a conclusion
//     other than success and skipped (ARTIFACT_MISSING, judgedRun.skipRefusal), and the skipped
//     job then reports nothing, as one its `if:` kept from running; for a job that ran, GitHub
//     names the run's commit as the job's head_sha (CHECK_RUN_NOT_THE_RUNS); its artifact
//     spec-report--<job id>--<attempt> is listed (ARTIFACT_MISSING), every artifact of that name is
//     one of this run (ARTIFACT_NOT_THE_RUNS), and the newest is not expired and not gone
//     (ARTIFACT_EXPIRED), its bytes are its digest (ARTIFACT_NOT_ITS_DIGEST), and it is a zip of
//     the one file report.jsonl within SpecReportLimit that reads as a go test -json report
//     (ARTIFACT_SHAPE_REFUSED); every test of the report is the test of a check of the files that
//     names the job, or, where every check that names the job is a models check, a test of a model
//     one of them names, whatever its property, or a test of a package of no model, which is the
//     models command's copy of the go test of a model's Go comparison (modelsOfJob):
//     CHECK_NOT_IN_FILES; and the workflow file the job ran, CIResultsPath at the commit of
//     condition 3, shows the job's check run to be a run of the job each result's check names
//     (specresults.Reads.JobOfCheckRun): CHECK_NOT_THIS_JOBS.
//
// A run that holds them all has every result of its report written in one transaction with the
// record of the read (specresults.RecordRead): each outcome specreport.PlanReports gives a check
// of a reporting job that specreport.Recorded takes, at the run's commit, with the job and the leg
// JobOfCheckRun read, the run, the attempt and the job's check run, the observed text cut
// (specresults.CutObserved), and Dispatch's read as its recorder. The run's predicate names its
// event and its ref: push and refs/heads/<branch>, or schedule and refs/heads/main, as a results
// token of a job of that run names them.
//
// Only a fact of the run is a refusal. Every other failure is an error, which writes no row and
// leaves the run to the next read: an attempt that is not the run's latest; GitHub's answer to the
// read of the run, of its jobs or of its artifacts that is not a 200, whatever its status (a rate
// limit, a 5xx, a 403 or a 404 for the App's access, ErrRunNotFound and ErrRunRefused among them);
// a failed read of the caller's file, of the spec files or of the workflow file the job ran (the
// App's 403 or 404 for one included, which is the App's access and not the run); a download that
// GitHub refuses with its 403 or that storage does not answer; a timeout; and Postgres not
// answering.
func (c *CIResults) Read(ctx context.Context, project string, key specresults.RunKey) (CIRunRead, error) {
	key.Repository = c.renames.Canonical(key.Repository)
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
	run, err := FetchWorkflowRun(ctx, c.github, owner, name, key.RunID)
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

// judge holds run, attempt key.Attempt of run key.RunID of owner/name, completed, to the
// conditions of Read in their order, and answers every result of its report, or the first
// condition it fails, or an error that leaves the run to the next read.
func (c *CIResults) judge(ctx context.Context, project string, key specresults.RunKey, owner, name string, run FetchedRun) ([]specresults.Row, *ciRunRefusal, error) {
	if !strings.EqualFold(run.Repository, key.Repository) {
		return nil, refusedAs(apicode.RepositoryNotTheProjects,
			"GitHub names %q as the repository of run %d, which was read as a run of %s: a run's results are recorded as a run of its own repository alone, which must be the default repository of project %s",
			githubapp.ShownBody(run.Repository), key.RunID, key.Repository, project), nil
	}
	projects, err := specresults.DefaultRepositoryProjects(ctx, c.pool, c.renames, run.Repository)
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

	event, branch := valueOf(run.Event), valueOf(run.HeadBranch)
	push := run.Path == contracts.CIResultsPushPath && event == "push"
	if !push && (run.Path != contracts.CIResultsPath || event != "schedule" || branch != ciResultsBranch) {
		return nil, refusedAs(apicode.RunNotThePairs,
			"GitHub names run %d a run of %q on the event %q at the branch %q, and Dispatch records the results of a run of %s on a push and of %s on a schedule at the branch %s alone",
			key.RunID, githubapp.ShownBody(run.Path), githubapp.ShownBody(event), githubapp.ShownBody(branch), contracts.CIResultsPushPath, contracts.CIResultsPath, ciResultsBranch), nil
	}

	jobsAt, ref, callerJob := run.HeadSHA, ciResultsRef, ""
	if push {
		ref = "refs/heads/" + branch
		called, why := calledMains(run)
		if why != "" {
			return nil, refusedAs(apicode.CallNotMains, "push run %d %s", key.RunID, why), nil
		}
		jobsAt = called
		job, why, err := c.readCaller(ctx, owner, name, run)
		if err != nil {
			return nil, nil, err
		}
		if why != "" && !c.ignoreCallerShape {
			return nil, refusedAs(apicode.CallerShapeRefused,
				"%s of %s at %s, the caller push run %d ran, %s. Dispatch requires one job with "+
					"permissions: {contents: read}, uses: %s and optionally with: {depth: ci | deep}, with no other keys.",
				contracts.CIResultsPushPath, run.Repository, run.HeadSHA, key.RunID, why, mainsCall(run.Repository)), nil
		}
		callerJob = job
	}

	reader := specresults.NewRepository(c.github, run.Repository)
	files, err := c.reads.FilesAt(ctx, reader, run.HeadSHA)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s of %s at %s: %w", specresults.Dir, run.Repository, run.HeadSHA, err)
	}
	if files.Problems > 0 {
		return nil, refusedAs(apicode.SpecFilesRefused, "%s", files.Refusal(run.Repository, run.HeadSHA)), nil
	}

	jobs, err := ListWorkflowRunAttemptJobs(ctx, c.github, owner, name, key.RunID, int(key.Attempt))
	if err != nil {
		return nil, nil, err
	}
	judged := &judgedRun{
		ci: c, reader: reader, owner: owner, name: name, project: project, tree: files.Tree(), files: files,
		base: oauthwire.Run{
			Repository: run.Repository, WorkflowRef: run.Repository + "/" + contracts.CIResultsPath + "@" + ciResultsRef,
			JobWorkflowSHA: jobsAt, Ref: ref, SHA: run.HeadSHA, EventName: event, Workflow: contracts.CIResultsPath,
			ID: key.RunID, Attempt: key.Attempt,
		},
	}
	// calledAs starts the name GitHub gives the check run of each job of CIResultsPath: the caller
	// job's name and " / " on a push run, which calls the file, and nothing on a scheduled run.
	calledAs := ""
	if push {
		calledAs = callerJob + specresults.CalledJobSeparator
	}
	var rows []specresults.Row
	for _, id := range checksJobs(judged.tree) {
		job, refused := reportingJob(jobs, calledAs+id, id, key)
		if refused != nil {
			return nil, refused, nil
		}
		if job == nil {
			continue
		}
		if job.Conclusion != nil && *job.Conclusion == "skipped" {
			if refused, err := judged.skipRefusal(ctx, jobs, *job, id, calledAs); err != nil || refused != nil {
				return nil, refused, err
			}
			continue
		}
		reported, refused, err := judged.readReport(ctx, id, *job)
		if err != nil || refused != nil {
			return nil, refused, err
		}
		rows = append(rows, reported...)
	}
	return rows, nil, nil
}

// calledMains is the commit a push run ran main's copy of CIResultsPath at, the commit Dispatch
// reads the run's jobs at, or why the run's referenced workflows show none: the first of them that
// calls CIResultsPath of the run's own repository (callsCIResults), at the ref refs/heads/main, at
// a commit. The repository the path names is the run's, compared with GitHub's name of the run's
// repository in any case, as GitHub reads a repository's owner and name, and never a literal
// repository: the file a call names is the repository's own.
func calledMains(run FetchedRun) (commit, why string) {
	var named []string
	for _, called := range run.ReferencedWorkflows {
		if callsCIResults(called.Path, run.Repository) && called.Ref == ciResultsRef && isCommit(called.SHA) {
			return called.SHA, ""
		}
		named = append(named, fmt.Sprintf("%q at the ref %q and the commit %q",
			githubapp.ShownBody(called.Path), githubapp.ShownBody(called.Ref), githubapp.ShownBody(called.SHA)))
	}
	calls := "no workflow"
	if len(named) > 0 {
		calls = strings.Join(named, ", ")
	}
	return "", fmt.Sprintf("called %s, and a push run's results are recorded only where it called %s/%s at %s, at a commit, whose jobs ran",
		calls, run.Repository, contracts.CIResultsPath, ciResultsRef)
}

// callsCIResults reports whether path, a referenced workflow's `<owner>/<repo>/<file>@<ref>`, names
// CIResultsPath of repository: the repository's owner and name in any case, then the file's path
// exactly, then the "@" before the ref.
func callsCIResults(path, repository string) bool {
	return len(path) > len(repository) && strings.EqualFold(path[:len(repository)], repository) &&
		strings.HasPrefix(path[len(repository):], "/"+contracts.CIResultsPath+"@")
}

// mainsCall is the uses: of the one job rule 27 (p) holds CIResultsPushPath to, for repository:
// its CIResultsPath at main.
func mainsCall(repository string) string {
	return repository + "/" + contracts.CIResultsPath + "@" + ciResultsBranch
}

// isCommit reports whether text is a commit as GitHub names one: 40 lowercase hex digits.
func isCommit(text string) bool {
	return len(text) == 40 && strings.Trim(text, "0123456789abcdef") == ""
}

// readCaller reads CIResultsPushPath at run's commit with the App, as specresults reads a workflow
// file, and returns the job id and refusal reason that callerShape found. A file over
// notes.MaxFileSize, or one whose answer exceeds the response limit, is a fact of the file:
// why says so. Any other failed read, including the App's 403 or 404, is an error.
func (c *CIResults) readCaller(ctx context.Context, owner, name string, run FetchedRun) (job, why string, err error) {
	token, err := c.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", "", fmt.Errorf("mint installation token to read %s of %s/%s: %w", contracts.CIResultsPushPath, owner, name, err)
	}
	content, err := c.github.File(ctx, token, owner, name, run.HeadSHA, contracts.CIResultsPushPath)
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.Is(err, notes.ErrFileTooLarge):
		return "", err.Error(), nil
	case errors.As(err, &tooLarge):
		return "", fmt.Sprintf("GitHub's answer for it is over %d bytes, the most Dispatch reads of one file", tooLarge.Limit), nil
	case err != nil:
		return "", "", fmt.Errorf("read %s of %s at %s: %w", contracts.CIResultsPushPath, run.Repository, run.HeadSHA, err)
	}
	job, why = callerShape(content, run.Repository)
	return job, why, nil
}

// callerShape returns the id of the first job that calls main's CIResultsPath and the reason
// Dispatch refuses the caller, if any. Dispatch requires exactly one job with permissions:
// {contents: read}, uses: mainsCall(repository), and optionally with: {depth: ci | deep}.
// It compares the repository's owner and name without regard to case. It resolves aliases
// in values, not keys. Extra or repeated keys, including merge keys, are not allowed in the job,
// permissions or with mappings.
func callerShape(content []byte, repository string) (job, why string) {
	var document yaml.Node
	if err := yaml.Unmarshal(content, &document); err != nil {
		return "", fmt.Sprintf("does not read as YAML: %v", err)
	}
	root := &document
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	jobsNode, why := onlyValue(specresults.YAMLValue(root), "jobs", "it")
	if why != "" {
		return "", why
	}
	if jobsNode.Kind != yaml.MappingNode {
		return "", "holds jobs that are no mapping of jobs"
	}
	var ids []string
	for i := 0; i+1 < len(jobsNode.Content); i += 2 {
		id, called := jobsNode.Content[i].Value, specresults.YAMLValue(jobsNode.Content[i+1])
		ids = append(ids, fmt.Sprintf("%q", githubapp.ShownBody(id)))
		if uses, why := onlyValue(called, "uses", "job"); job == "" && why == "" && isCallOf(uses, repository) {
			job = id
		}
	}
	if len(ids) != 1 {
		return job, fmt.Sprintf("holds %d jobs (%s)", len(ids), strings.Join(ids, ", "))
	}
	id, called := jobsNode.Content[0].Value, specresults.YAMLValue(jobsNode.Content[1])
	if called.Kind != yaml.MappingNode {
		return job, fmt.Sprintf("holds the job %s, which is no mapping of keys", ids[0])
	}
	permissions, whyPermissions := onlyValue(called, "permissions", "job")
	uses, whyUses := onlyValue(called, "uses", "job")
	with, _ := onlyValue(called, "with", "job") // nil where absent or named twice
	wantPairs := 2
	if with != nil {
		wantPairs++
	}
	if whyPermissions != "" || whyUses != "" || len(called.Content) != 2*wantPairs {
		return job, fmt.Sprintf("holds the job %s, whose keys are %s", ids[0], callerKeys(called))
	}
	if permissions.Kind != yaml.MappingNode || len(permissions.Content) != 2 || !isString(permissions.Content[0]) ||
		permissions.Content[0].Value != "contents" || !isString(specresults.YAMLValue(permissions.Content[1])) || specresults.YAMLValue(permissions.Content[1]).Value != "read" {
		return job, fmt.Sprintf("holds the job %s, whose permissions are not exactly {contents: read}", ids[0])
	}
	if !isCallOf(uses, repository) {
		return job, fmt.Sprintf("holds the job %s, whose uses is %q", ids[0], githubapp.ShownBody(uses.Value))
	}
	if with != nil {
		switch {
		case with.Kind != yaml.MappingNode:
			return job, fmt.Sprintf("holds the job %s, whose with is %s", ids[0], callerValue(with))
		case len(with.Content) == 0:
			return job, fmt.Sprintf("holds the job %s, whose with is an empty mapping", ids[0])
		case len(with.Content) != 2 || !isString(with.Content[0]) || with.Content[0].Value != "depth":
			return job, fmt.Sprintf("holds the job %s, whose with has keys %s", ids[0], callerKeys(with))
		}
		depth := specresults.YAMLValue(with.Content[1])
		if !isString(depth) || depth.Value != "ci" && depth.Value != "deep" {
			return job, fmt.Sprintf("holds the job %s, whose with.depth is %s", ids[0], callerValue(depth))
		}
	}
	return id, ""
}

// callerKeys lists the keys of a refused mapping in file order, without resolving key aliases.
func callerKeys(mapping *yaml.Node) string {
	keys := make([]string, 0, len(mapping.Content)/2)
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		keys = append(keys, callerValue(mapping.Content[i]))
	}
	if len(keys) == 0 {
		return "absent"
	}
	return strings.Join(keys, ", ")
}

// callerValue describes a YAML node in a refusal without printing a list or mapping's contents.
func callerValue(node *yaml.Node) string {
	switch node.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	case yaml.AliasNode:
		return fmt.Sprintf("the alias %q", githubapp.ShownBody(node.Value))
	case yaml.ScalarNode:
		if isString(node) {
			return fmt.Sprintf("%q", githubapp.ShownBody(node.Value))
		}
		if node.Tag == "!!null" && node.Value == "" {
			return "empty (YAML null)"
		}
		return fmt.Sprintf("%q (YAML type %q)", githubapp.ShownBody(node.Value), githubapp.ShownBody(node.Tag))
	default:
		return fmt.Sprintf("a YAML node of kind %d", node.Kind)
	}
}

// onlyValue is the value of the one key named key of mapping, what names the mapping in why, or
// why there is no one such value: mapping is no mapping, holds no such key, or holds it twice.
func onlyValue(mapping *yaml.Node, key, what string) (*yaml.Node, string) {
	if mapping.Kind != yaml.MappingNode {
		return nil, fmt.Sprintf("%s is no mapping of keys", what)
	}
	var value *yaml.Node
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if isString(mapping.Content[i]) && mapping.Content[i].Value == key {
			if value != nil {
				return nil, fmt.Sprintf("%s names %s twice", what, key)
			}
			value = specresults.YAMLValue(mapping.Content[i+1])
		}
	}
	if value == nil {
		return nil, fmt.Sprintf("%s holds no %s", what, key)
	}
	return value, ""
}

// isCallOf reports whether uses, a job's uses: value, is the string mainsCall(repository), the
// repository's owner and name in any case and the rest exactly.
func isCallOf(uses *yaml.Node, repository string) bool {
	call := mainsCall(repository)
	return isString(uses) && len(uses.Value) == len(call) &&
		strings.EqualFold(uses.Value[:len(repository)], repository) && uses.Value[len(repository):] == call[len(repository):]
}

// isString reports whether node is a scalar YAML reads as a string.
func isString(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.Tag == "!!str"
}

// checksJobs is the jobs the checks of tree name, sorted and each once: the job id the test part
// of each program check names, the jobs whose report the read looks for.
func checksJobs(tree specgraph.Tree) []string {
	jobs := map[string]bool{}
	for _, check := range tree.Checks {
		if check.Procedure == specgraph.ProcedureProgram && check.Test != nil && check.Test.Job != "" {
			jobs[check.Test.Job] = true
		}
	}
	return slices.Sorted(maps.Keys(jobs))
}

// reportingJob is the job of the attempt's jobs whose check run GitHub names checkRun, the check
// run of job id of CIResultsPath (`<caller job> / <job id>` on a push run, which calls the file,
// and `<job id>` on a scheduled run), where that job reports: nil where the attempt has no job of
// that name, and a job of the run whose name no check names reports nothing. A job GitHub names
// skipped is answered too, though it uploaded no report: whether its checks get no result from the
// run or the run is refused is judgedRun.skipRefusal's. Two jobs of the name are a refusal: the
// name does not say whose report the one artifact of the job id is.
func reportingJob(jobs []FetchedJob, checkRun, id string, key specresults.RunKey) (*FetchedJob, *ciRunRefusal) {
	var named []FetchedJob
	for _, job := range jobs {
		if job.Name == checkRun {
			named = append(named, job)
		}
	}
	switch {
	case len(named) > 1:
		return nil, refusedAs(apicode.CheckNotThisJobs,
			"attempt %d of run %d has %d jobs named %q, so the name does not say whose report %s is", key.Attempt, key.RunID, len(named), checkRun, specReportArtifact(id, key.Attempt))
	case len(named) == 0:
		return nil, nil
	}
	return &named[0], nil
}

// judgedRun is what judge reads the report of each reporting job of a run with, the same for every
// job: the reader of CI-results runs (ci), the reader of the run's repository (reader), the run's
// owner and name, the project it is read for, the spec files at the run's commit (files) and their
// checks as specresults.Files.Tree reads them (tree), and the run every row is of, but for its
// check run (base).
type judgedRun struct {
	ci                   *CIResults
	reader               *specresults.Repository
	owner, name, project string
	tree                 specgraph.Tree
	files                specresults.Files
	base                 oauthwire.Run
}

// skipRefusal is the refusal of a run whose reporting job GitHub skipped because a job it needs
// did not succeed, or nil where no such job made GitHub skip it. job is the job of jobs, the
// attempt's, whose check run is calledAs+id and which GitHub names skipped, so it uploaded no
// report. GitHub skips a job whose `if:` is false, as each reporting job's is on a scheduled run,
// at the depth deep, and a job one of whose needs failed, was cancelled or was skipped, unless its
// `if:` says otherwise. A run of the first kind gives the job's checks no result; a run of the
// second gave no report the job was to give, so it is refused ARTIFACT_MISSING, as a run whose
// job failed before its upload is, with words that name the needed job and its conclusion. The
// jobs id needs are those the workflow file the job ran, r.base.Workflow at r.base.JobWorkflowSHA,
// names, directly or through a job they need (specresults.Reads.NeededJobs), each looked for in
// jobs under the name GitHub gives its check run, calledAs and its name, or that of a leg of it,
// `<name> (<values>)`. The first by name, and of a matrix job the first leg in jobs, whose
// conclusion is set and is neither success nor skipped is the refusal; a need skipped in turn is
// passed over, since the jobs it needs are looked for too. A failed read of the file is an error.
func (r *judgedRun) skipRefusal(ctx context.Context, jobs []FetchedJob, job FetchedJob, id, calledAs string) (*ciRunRefusal, error) {
	needed, err := r.ci.reads.NeededJobs(ctx, r.reader, r.base.JobWorkflowSHA, r.base.Workflow, id)
	if err != nil {
		return nil, fmt.Errorf("read %s of %s at %s, the workflow file job %q ran, for the jobs it needs: %w",
			r.base.Workflow, r.base.Repository, r.base.JobWorkflowSHA, job.Name, err)
	}
	for _, name := range needed {
		checkRun := calledAs + name
		for _, other := range jobs {
			isNeed := other.Name == checkRun || strings.HasPrefix(other.Name, checkRun+" (") && strings.HasSuffix(other.Name, ")")
			if !isNeed || other.Conclusion == nil || *other.Conclusion == "success" || *other.Conclusion == "skipped" {
				continue
			}
			return refusedAs(apicode.ArtifactMissing,
				"GitHub skipped job %q of attempt %d of run %d, so it uploaded no artifact %s, because job %q, which it needs, concluded %q",
				job.Name, r.base.Attempt, r.base.ID, specReportArtifact(id, r.base.Attempt), other.Name, githubapp.ShownBody(*other.Conclusion)), nil
		}
	}
	return nil, nil
}

// readReport reads the report of job, the job of attempt r.base.Attempt of run r.base.ID of
// r.owner/r.name whose job id is id, and answers a row for each outcome that gets a result, each a
// result of the checks of r.tree that name the job, or the first condition of Read the job's
// report fails, or an error that leaves the run to the next read.
func (r *judgedRun) readReport(ctx context.Context, id string, job FetchedJob) ([]specresults.Row, *ciRunRefusal, error) {
	if job.HeadSHA != r.base.SHA {
		return nil, refusedAs(apicode.CheckRunNotTheRuns, "%s", specresults.CheckRunCommitRefusal(
			githubapp.ShownBody(job.HeadSHA), fmt.Sprintf("job %q (check run %d)", job.Name, job.CheckRunID),
			fmt.Sprintf("run %d", r.base.ID), r.base.SHA)), nil
	}
	artifact, refused, err := r.listedReport(ctx, id, job)
	if err != nil || refused != nil {
		return nil, refused, err
	}
	what := fmt.Sprintf("artifact %d, %s, of run %d", artifact.ID, artifact.Name, r.base.ID)
	content, err := ReadArtifactFile(ctx, r.ci.github, r.owner, r.name, artifact, specReportFile, SpecReportLimit)
	switch {
	case errors.Is(err, ErrArtifactNotFound):
		return nil, refusedAs(apicode.ArtifactExpired, "GitHub no longer holds %s, the report of job %q: %v", what, job.Name, err), nil
	case errors.Is(err, ErrArtifactDigestMismatch):
		return nil, refusedAs(apicode.ArtifactNotItsDigest, "the bytes of %s, the report of job %q, are not its digest: %v", what, job.Name, err), nil
	case errors.Is(err, ErrArtifactTooLarge), errors.Is(err, ErrArtifactShape):
		return nil, refusedAs(apicode.ArtifactShapeRefused, "%s, the report of job %q, is no zip of the one file %s within %d bytes: %v", what, job.Name, specReportFile, SpecReportLimit, err), nil
	case err != nil:
		return nil, nil, fmt.Errorf("read the report of job %q of run %d: %w", job.Name, r.base.ID, err)
	}
	ran, err := specgraph.ReadGoTestJSON(bytes.NewReader(content))
	if err != nil {
		return nil, refusedAs(apicode.ArtifactShapeRefused, "%s of %s, the report of job %q, is no go test -json report: %v", specReportFile, what, job.Name, err), nil
	}
	planned := specreport.PlanReports(r.tree, id, ran)
	models, modelsJob := modelsOfJob(r.tree, id)
	modelsJob = modelsJob && !r.ci.ignoreModelsJobs
	for _, outcome := range ran {
		if aChecksTest(r.tree, id, outcome) {
			continue
		}
		why := "whose test it is: a job's report holds the tests of the checks that the files at the run's commit hold"
		if modelsJob {
			modelID, ofAModel := strings.CutPrefix(outcome.Package, specgraph.ModelsPackagePrefix)
			if !ofAModel || models[modelID] {
				continue
			}
			why = fmt.Sprintf("of the model %q: the report of a job whose checks are all models checks holds the properties of the models they name and the go tests of those models' Go comparisons",
				githubapp.ShownBody(modelID))
		}
		return nil, refusedAs(apicode.CheckNotInFiles,
			"the report of job %q, %s, holds a run of the test %q of %q, and the spec files of %s at %s hold no check of job %q %s",
			job.Name, what, githubapp.ShownBody(outcome.Test), githubapp.ShownBody(outcome.Package), r.base.Repository, r.base.SHA, id, why), nil
	}
	var rows []specresults.Row
	for _, p := range planned {
		if !specreport.Recorded(p.Outcome) {
			continue
		}
		if job.CheckRunID == 0 {
			return nil, refusedAs(apicode.CheckNotThisJobs,
				"GitHub names no check run of job %q of attempt %d of run %d, and a result names the check run of its job", job.Name, r.base.Attempt, r.base.ID), nil
		}
		facts := r.files.Checks[p.Check]
		run := r.base
		run.CheckRun = job.CheckRunID
		jobName, leg, err := r.ci.reads.JobOfCheckRun(ctx, r.reader, run, githubapp.CheckRun{ID: job.CheckRunID, Name: job.Name, HeadSHA: job.HeadSHA}, p.Check, facts)
		var notThisJob *specresults.NotThisJobError
		switch {
		case errors.As(err, &notThisJob):
			return nil, refusedAs(apicode.CheckNotThisJobs, "%s", notThisJob.Words), nil
		case err != nil:
			return nil, nil, err
		}
		rows = append(rows, specresults.Row{
			Project: r.project, Check: p.Check, ProcedureDigest: facts.Digest, Job: jobName, Leg: leg, Run: run,
			Verdict: p.Outcome, Observed: specresults.CutObserved(p.Observed),
			Test: model.SpecCheckTest{Runner: facts.Runner, Selector: facts.Selector, Job: facts.Job},
		})
	}
	return rows, nil, nil
}

// listedReport is the artifact of job's report, spec-report--<id>--<attempt>, of run r.base.ID of
// r.owner/r.name, or the refusal of a run whose listing shows none: GitHub lists no artifact of
// the name (ARTIFACT_MISSING), names one of them an artifact of another run
// (ARTIFACT_NOT_THE_RUNS), or lists the newest, the one of the highest id, which is the latest
// upload, as expired (ARTIFACT_EXPIRED). A failed listing is an error.
func (r *judgedRun) listedReport(ctx context.Context, id string, job FetchedJob) (FetchedArtifact, *ciRunRefusal, error) {
	report, runID := specReportArtifact(id, r.base.Attempt), r.base.ID
	listed, err := ListWorkflowRunArtifacts(ctx, r.ci.github, r.owner, r.name, runID, report)
	if err != nil {
		return FetchedArtifact{}, nil, err
	}
	var newest *FetchedArtifact
	for i, artifact := range listed {
		if artifact.Name != report {
			continue
		}
		if artifact.RunID != runID {
			return FetchedArtifact{}, refusedAs(apicode.ArtifactNotTheRuns,
				"GitHub lists artifact %d, %s, among the artifacts of run %d, and names it an artifact of run %d: a job's report is an artifact of its own run",
				artifact.ID, report, runID, artifact.RunID), nil
		}
		if newest == nil || artifact.ID > newest.ID {
			newest = &listed[i]
		}
	}
	switch {
	case newest == nil:
		return FetchedArtifact{}, refusedAs(apicode.ArtifactMissing,
			"GitHub lists no artifact %s of attempt %d of run %d, the report job %q (check run %d) uploads for the checks of the spec files that name it", report, r.base.Attempt, runID, job.Name, job.CheckRunID), nil
	case newest.Expired:
		return FetchedArtifact{}, refusedAs(apicode.ArtifactExpired,
			"GitHub lists artifact %d, %s, of run %d, the report of job %q, as expired: its bytes are no longer kept", newest.ID, report, runID, job.Name), nil
	}
	return *newest, nil, nil
}

// aChecksTest reports whether outcome, one test of the report of job id, is the test of a program
// check of tree that names the job: a go check whose selector picks it (specgraph.MatchTests).
func aChecksTest(tree specgraph.Tree, id string, outcome specgraph.TestOutcome) bool {
	return slices.ContainsFunc(tree.Checks, func(check specgraph.Check) bool {
		if !ofJob(check, id) {
			return false
		}
		matched, err := specgraph.MatchTests(*check.Test, []specgraph.TestOutcome{outcome})
		return err == nil && len(matched) == 1
	})
}

// ofJob reports whether check is a program check whose test part names job id.
func ofJob(check specgraph.Check, id string) bool {
	return check.Procedure == specgraph.ProcedureProgram && check.Test != nil && check.Test.Job == id
}

// modelsOfJob is the models that the program checks of tree naming job id name (a check whose
// selector specgraph.ParseModelSelector refuses adds none), and whether job id is a models job,
// one whose every program check has the runner models: nil and false at the first check of the
// job with another runner, and false where no check names the job. A models job runs the models
// command (tools/models), whose report holds a package models:<id> for each model it runs, with a
// test for each property of the model whether or not a check names the property, and then the go
// test events of each model's Go comparison under their own package and test names. So the read
// takes a test of a package models:<id> where a check of the job names the model <id>, whatever
// its property, and a test of any other package as the command's copy of a Go comparison, which
// no models check reads; neither gets a result where no check's selector picks it
// (specreport.PlanReports). A test of a model that no check of the job names is not taken: the
// job runs the models its checks name. A job with a check of another runner, as go-checks with
// its go checks, is no models job: its report is go test's, which holds the tests of its checks
// alone (aChecksTest).
func modelsOfJob(tree specgraph.Tree, id string) (models map[string]bool, modelsJob bool) {
	for _, check := range tree.Checks {
		if !ofJob(check, id) {
			continue
		}
		if check.Test.Runner != "models" {
			return nil, false
		}
		if !modelsJob {
			models, modelsJob = map[string]bool{}, true
		}
		if modelID, _, err := specgraph.ParseModelSelector(check.Test.Selector); err == nil {
			models[modelID] = true
		}
	}
	return models, modelsJob
}

// valueOf is what s points at, and "" for nil: GitHub's event or branch, which a run read names as
// nil where GitHub sent none.
func valueOf(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
