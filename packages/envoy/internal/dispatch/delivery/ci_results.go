package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/commitid"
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
	ciResultsBranch  = "main"
	ciResultsRef     = "refs/heads/" + ciResultsBranch
	specReportPrefix = "spec-report--"
	specReportFile   = "report.jsonl"
)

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
// many results a recorded read wrote. A CIRunPending read of the run's latest attempt also names
// the status GitHub gives that attempt (queued, in_progress, waiting, ...) and when it started
// (run_started_at); one of an attempt GitHub names no such attempt of yet names neither.
type CIRunRead struct {
	Outcome     string
	Code, Words string
	Results     int
	Status      string
	StartedAt   time.Time
}

// CIResults reads CI-results runs with Dispatch's own GitHub App and records each one's results
// once (Read). It holds the pool it records through, the App's client, the clock its page reads
// wait on, and the answers of GitHub that do not change, held for the life of the process: the
// spec files of a commit, a check run and the jobs a workflow file names at a commit
// (specresults.Reads). The delivery reconcile's reader (NewReconcile) also keeps, in Postgres for
// each attempt it reads (ci_results_read_answers), each answer of GitHub that does not change as it
// gets it: the listing of the spec directory at the run's commit, each spec file by its blob, a push
// run's caller file, the completed attempt's jobs, each reporting job's artifact and the bytes of
// its report, each check run and the jobs of the workflow file the job ran. So a read its
// catch-up's bound on a pass's requests cuts short asks GitHub only for the rest the next time, in
// this process or after a restart. An answer is kept whole up to CIReadAnswerBytes, and an attempt's
// answers up to CIReadAnswersBytes in all; past either its size is kept and its bytes are not, and
// the next read asks GitHub for it again. A read that records or refuses the run, finds it read
// before or not its latest attempt, or that GitHub answers 404 (ErrRunNotFound), deletes its
// attempt's answers and those of its earlier attempts, as does each pass for the answers kept
// CIResultsRetention ago or earlier. The intake's reader keeps none of those: a read
// the intake cannot finish is owed at once, and the delivery reconcile's reader reads it again. Its
// zero value is not usable: NewCIResults makes one.
type CIResults struct {
	pool   *store.Pool
	github *githubapp.Client
	clock  pageClock
	reads  specresults.Reads
	keeps  bool
}

// CIReadAnswerBytes is the most bytes of one answer of GitHub the delivery reconcile's CI-results
// reader keeps in Postgres (CIResults): a spec file and a caller file are at most 1 MiB, and a
// report SpecReportLimit.
const CIReadAnswerBytes = SpecReportLimit

// CIReadAnswersBytes is the most bytes of the answers of one attempt the delivery reconcile's
// CI-results reader keeps in Postgres (CIResults): a set of spec files is at most 16 MiB, and the
// rest of the 32 is a few reports.
const CIReadAnswersBytes = 32 << 20

const ciReadAnswerKeepTimeout = 10 * time.Second

type ciReadAnswers struct {
	pool *store.Pool
	key  specresults.RunKey
}

func (a ciReadAnswers) Answer(ctx context.Context, answer string) ([]byte, bool) {
	var body []byte
	err := a.pool.QueryRow(ctx, `
		select body from ci_results_read_answers
		where repo = $1 and run_id = $2 and attempt = $3 and answer = $4 and body is not null`,
		strings.ToLower(a.key.Repository), a.key.RunID, a.key.Attempt, answer).Scan(&body)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			slog.Warn("dispatch delivery: read no kept answer of a CI-results read; GitHub is asked again",
				"repo", a.key.Repository, "run_id", a.key.RunID, "attempt", a.key.Attempt, "answer", answer, "error", err)
		}
		return nil, false
	}
	return body, true
}

func (a ciReadAnswers) Keep(ctx context.Context, answer string, value []byte) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ciReadAnswerKeepTimeout)
	defer cancel()
	err := a.keep(ctx, answer, value)
	if err != nil {
		slog.Warn("dispatch delivery: did not keep an answer of a CI-results read; the next read asks GitHub again",
			"repo", a.key.Repository, "run_id", a.key.RunID, "attempt", a.key.Attempt, "answer", answer, "error", err)
	}
}

func (a ciReadAnswers) keep(ctx context.Context, answer string, value []byte) error {
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `
		insert into ci_results_read_answers (repo, run_id, attempt, answer, size, body)
		select $1, $2, $3, $4, octet_length($5::bytea),
			case when octet_length($5::bytea) <= $6 and octet_length($5::bytea) + coalesce((select sum(octet_length(k.body)) from ci_results_read_answers k
				where k.repo = $1 and k.run_id = $2 and k.attempt = $3), 0) <= $7 then $5::bytea end
		on conflict (repo, run_id, attempt, answer) do nothing`,
		strings.ToLower(a.key.Repository), a.key.RunID, a.key.Attempt, answer, value, CIReadAnswerBytes, CIReadAnswersBytes); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (c *CIResults) answersOf(key specresults.RunKey) specresults.Answers {
	if !c.keeps {
		return nil
	}
	return ciReadAnswers{pool: c.pool, key: key}
}

func (c *CIResults) forgetAnswers(ctx context.Context, key specresults.RunKey) {
	if !c.keeps {
		return
	}
	if _, err := c.pool.Exec(ctx, `delete from ci_results_read_answers where repo = $1 and run_id = $2 and attempt <= $3`,
		strings.ToLower(key.Repository), key.RunID, key.Attempt); err != nil && ctx.Err() == nil {
		slog.Warn("dispatch delivery: did not delete the kept answers of a finished CI-results read", "repo", key.Repository,
			"run_id", key.RunID, "attempt", key.Attempt, "error", err)
	}
}

func ciReadAnswersKept(ctx context.Context, pool *store.Pool, key specresults.RunKey) (int64, error) {
	var kept int64
	err := pool.QueryRow(ctx, `select count(*) from ci_results_read_answers where repo = $1 and run_id = $2 and attempt = $3`,
		strings.ToLower(key.Repository), key.RunID, key.Attempt).Scan(&kept)
	return kept, err
}

// NewCIResults is the reader of CI-results runs that records through pool and reads GitHub with
// github, and whose page reads wait between their tries on the real clock. It keeps what
// specresults.Reads keeps (the spec files, check runs and workflow files it reads) and no other
// answer; the delivery reconcile's reader keeps more (CIResults).
func NewCIResults(pool *store.Pool, github *githubapp.Client) *CIResults {
	return &CIResults{pool: pool, github: github, clock: clock.Real()}
}

func newResumingCIResults(pool *store.Pool, github *githubapp.Client) *CIResults {
	reader := NewCIResults(pool, github)
	reader.keeps = true
	return reader
}

type ciRunRefusal struct {
	code  apicode.Code
	words string
}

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
//  2. its path and event are one of the two pairs: CIResultsPushPath on a push, or CIResultsPath
//     on a schedule at the branch main: RUN_NOT_THE_PAIRS;
//  3. a push run's referenced workflows name a call of the run's repository's CIResultsPath at
//     refs/heads/main, at a commit, where the jobs are read; a scheduled run's jobs are read at its
//     own commit (calledMains): CALL_NOT_MAINS;
//  4. a push run's CIResultsPushPath at the run's commit has the shape callerShape documents:
//     CALLER_SHAPE_REFUSED;
//  5. the graph logic takes the spec files at the run's commit (specresults.Reads.FilesAt):
//     SPEC_FILES_REFUSED;
//  6. for each job of the attempt that reports (reportingJob), in the order of the job ids: GitHub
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
// answering. The delivery reconcile's reader keeps each answer that does not change as it gets it
// (CIResults), so the next read of an attempt a failure cut short asks GitHub only for the rest.
func (c *CIResults) Read(ctx context.Context, project string, key specresults.RunKey) (CIRunRead, error) {
	read, err := c.read(ctx, project, key)
	if err == nil && read.Outcome != CIRunPending || errors.Is(err, ErrAttemptNotLatest) || errors.Is(err, ErrRunNotFound) {
		c.forgetAnswers(ctx, key)
	}
	return read, err
}

func (c *CIResults) read(ctx context.Context, project string, key specresults.RunKey) (CIRunRead, error) {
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
		return CIRunRead{Outcome: CIRunPending, Status: run.Status, StartedAt: run.StartedAt}, nil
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

	event, branch := valueOf(run.Event), valueOf(run.HeadBranch)
	push := run.Path == contracts.CIResultsPushPath && event == "push"
	if !push && (run.Path != contracts.CIResultsPath || event != "schedule" || branch != ciResultsBranch) {
		return nil, refusedAs(apicode.RunNotThePairs,
			"GitHub names run %d a run of %q on the event %q at the branch %q, and Dispatch records the results of a run of %s on a push and of %s on a schedule at the branch %s alone",
			key.RunID, githubapp.ShownBody(run.Path), githubapp.ShownBody(event), githubapp.ShownBody(branch), contracts.CIResultsPushPath, contracts.CIResultsPath, ciResultsBranch), nil
	}

	answers := c.answersOf(key)
	jobsAt, ref, callerJob := run.HeadSHA, ciResultsRef, ""
	if push {
		ref = "refs/heads/" + branch
		called, why := calledMains(run)
		if why != "" {
			return nil, refusedAs(apicode.CallNotMains, "push run %d %s", key.RunID, why), nil
		}
		jobsAt = called
		job, why, err := c.readCaller(ctx, answers, owner, name, run)
		if err != nil {
			return nil, nil, err
		}
		if why != "" {
			return nil, refusedAs(apicode.CallerShapeRefused,
				"%s of %s at %s, the caller push run %d ran, %s. Dispatch requires one job with "+
					"permissions: {contents: read}, uses: %s and optionally with: {depth: ci | deep}, with no other keys.",
				contracts.CIResultsPushPath, run.Repository, run.HeadSHA, key.RunID, why, mainsCall(run.Repository)), nil
		}
		callerJob = job
	}

	reader := specresults.NewRepository(c.github, run.Repository)
	if answers != nil {
		reader.KeepingAnswers(answers)
	}
	files, err := c.reads.FilesAt(ctx, reader, run.HeadSHA)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s of %s at %s: %w", specresults.Dir, run.Repository, run.HeadSHA, err)
	}
	if files.Problems > 0 {
		return nil, refusedAs(apicode.SpecFilesRefused, "%s", files.Refusal(run.Repository, run.HeadSHA)), nil
	}

	jobs, err := c.attemptJobs(ctx, answers, owner, name, key)
	if err != nil {
		return nil, nil, err
	}
	judged := &judgedRun{
		ci: c, answers: answers, reader: reader, owner: owner, name: name, project: project, tree: files.Tree(), files: files,
		base: oauthwire.Run{
			Repository: run.Repository, WorkflowRef: run.Repository + "/" + contracts.CIResultsPath + "@" + ciResultsRef,
			JobWorkflowSHA: jobsAt, Ref: ref, SHA: run.HeadSHA, EventName: event, Workflow: contracts.CIResultsPath,
			ID: key.RunID, Attempt: key.Attempt,
		},
	}
	var rows []specresults.Row
	for _, id := range checksJobs(judged.tree) {
		checkRun := id
		if push {
			checkRun = callerJob + specresults.CalledJobSeparator + id
		}
		job, refused := reportingJob(jobs, checkRun, id, key)
		if refused != nil {
			return nil, refused, nil
		}
		if job == nil {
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

func calledMains(run FetchedRun) (commit, why string) {
	var named []string
	for _, called := range run.ReferencedWorkflows {
		if callsCIResults(called.Path, run.Repository) && called.Ref == ciResultsRef && commitid.Valid(called.SHA) {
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

func callsCIResults(path, repository string) bool {
	return len(path) > len(repository) && strings.EqualFold(path[:len(repository)], repository) &&
		strings.HasPrefix(path[len(repository):], "/"+contracts.CIResultsPath+"@")
}

func mainsCall(repository string) string {
	return repository + "/" + contracts.CIResultsPath + "@" + ciResultsBranch
}

func (c *CIResults) readCaller(ctx context.Context, answers specresults.Answers, owner, name string, run FetchedRun) (job, why string, err error) {
	key := "caller@" + run.HeadSHA
	var content []byte
	held := false
	if answers != nil {
		content, held = answers.Answer(ctx, key)
	}
	if !held {
		var token string
		if token, err = c.github.RepositoryToken(ctx, owner, name); err != nil {
			return "", "", fmt.Errorf("mint installation token to read %s of %s/%s: %w", contracts.CIResultsPushPath, owner, name, err)
		}
		content, err = c.github.File(ctx, token, owner, name, run.HeadSHA, contracts.CIResultsPushPath)
		var tooLarge *githubapp.ResponseTooLargeError
		switch {
		case errors.Is(err, notes.ErrFileTooLarge):
			return "", err.Error(), nil
		case errors.As(err, &tooLarge):
			return "", fmt.Sprintf("GitHub's answer for it is over %d bytes, the most Dispatch reads of one file", tooLarge.Limit), nil
		case err != nil:
			return "", "", fmt.Errorf("read %s of %s at %s: %w", contracts.CIResultsPushPath, run.Repository, run.HeadSHA, err)
		}
		if answers != nil {
			answers.Keep(ctx, key, content)
		}
	}
	job, why = callerShape(content, run.Repository)
	return job, why, nil
}

func (c *CIResults) attemptJobs(ctx context.Context, answers specresults.Answers, owner, name string, run specresults.RunKey) ([]FetchedJob, error) {
	const key = "jobs"
	if answers != nil {
		if held, ok := answers.Answer(ctx, key); ok {
			var jobs []FetchedJob
			if err := json.Unmarshal(held, &jobs); err == nil {
				return jobs, nil
			}
		}
	}
	jobs, err := ListWorkflowRunAttemptJobs(ctx, c.clock, c.github, owner, name, run.RunID, int(run.Attempt))
	if err != nil {
		return nil, err
	}
	if answers != nil {
		if encoded, err := json.Marshal(jobs); err == nil {
			answers.Keep(ctx, key, encoded)
		}
	}
	return jobs, nil
}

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
	with, _ := onlyValue(called, "with", "job")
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

func isCallOf(uses *yaml.Node, repository string) bool {
	call := mainsCall(repository)
	return isString(uses) && len(uses.Value) == len(call) &&
		strings.EqualFold(uses.Value[:len(repository)], repository) && uses.Value[len(repository):] == call[len(repository):]
}

func isString(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.Tag == "!!str"
}

func checksJobs(tree specgraph.Tree) []string {
	jobs := map[string]bool{}
	for _, check := range tree.Checks {
		if check.Procedure == specgraph.ProcedureProgram && check.Test != nil && check.Test.Job != "" {
			jobs[check.Test.Job] = true
		}
	}
	return slices.Sorted(maps.Keys(jobs))
}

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
	case named[0].Conclusion != nil && *named[0].Conclusion == "skipped":
		return nil, nil
	}
	return &named[0], nil
}

type judgedRun struct {
	ci                   *CIResults
	answers              specresults.Answers
	reader               *specresults.Repository
	owner, name, project string
	tree                 specgraph.Tree
	files                specresults.Files
	base                 oauthwire.Run
}

func (r *judgedRun) readReport(ctx context.Context, id string, job FetchedJob) ([]specresults.Row, *ciRunRefusal, error) {
	if job.HeadSHA != r.base.SHA {
		return nil, refusedAs(apicode.CheckRunNotTheRuns, "%s", specresults.CheckRunCommitRefusal(
			githubapp.ShownBody(job.HeadSHA), fmt.Sprintf("job %q (check run %d)", job.Name, job.CheckRunID),
			fmt.Sprintf("run %d", r.base.ID), r.base.SHA)), nil
	}
	artifact, content, refused, err := r.report(ctx, id, job)
	if err != nil || refused != nil {
		return nil, refused, err
	}
	what := fmt.Sprintf("artifact %d, %s, of run %d", artifact.ID, artifact.Name, r.base.ID)
	ran, err := specgraph.ReadGoTestJSON(bytes.NewReader(content))
	if err != nil {
		return nil, refusedAs(apicode.ArtifactShapeRefused, "%s of %s, the report of job %q, is no go test -json report: %v", specReportFile, what, job.Name, err), nil
	}
	planned := specreport.PlanReports(r.tree, id, ran)
	models, modelsJob := modelsOfJob(r.tree, id)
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

func (r *judgedRun) report(ctx context.Context, id string, job FetchedJob) (FetchedArtifact, []byte, *ciRunRefusal, error) {
	artifactKey, reportKey := "artifact:"+id, "report:"+id
	artifact, listed := FetchedArtifact{}, false
	if r.answers != nil {
		if encoded, held := r.answers.Answer(ctx, artifactKey); held && json.Unmarshal(encoded, &artifact) == nil {
			listed = true
			if content, held := r.answers.Answer(ctx, reportKey); held {
				return artifact, content, nil, nil
			}
		}
	}
	if !listed {
		var refused *ciRunRefusal
		var err error
		artifact, refused, err = r.listedReport(ctx, id, job)
		if err != nil || refused != nil {
			return FetchedArtifact{}, nil, refused, err
		}
		if encoded, err := json.Marshal(artifact); err == nil && r.answers != nil {
			r.answers.Keep(ctx, artifactKey, encoded)
		}
	}
	what := fmt.Sprintf("artifact %d, %s, of run %d", artifact.ID, artifact.Name, r.base.ID)
	content, err := ReadArtifactFile(ctx, r.ci.clock, r.ci.github, r.owner, r.name, artifact, specReportFile, SpecReportLimit)
	switch {
	case errors.Is(err, ErrArtifactNotFound):
		return FetchedArtifact{}, nil, refusedAs(apicode.ArtifactExpired, "GitHub no longer holds %s, the report of job %q: %v", what, job.Name, err), nil
	case errors.Is(err, ErrArtifactDigestMismatch):
		return FetchedArtifact{}, nil, refusedAs(apicode.ArtifactNotItsDigest, "the bytes of %s, the report of job %q, are not its digest: %v", what, job.Name, err), nil
	case errors.Is(err, ErrArtifactTooLarge), errors.Is(err, ErrArtifactShape):
		return FetchedArtifact{}, nil, refusedAs(apicode.ArtifactShapeRefused, "%s, the report of job %q, is no zip of the one file %s within %d bytes: %v", what, job.Name, specReportFile, SpecReportLimit, err), nil
	case err != nil:
		return FetchedArtifact{}, nil, nil, fmt.Errorf("read the report of job %q of run %d: %w", job.Name, r.base.ID, err)
	}
	if r.answers != nil {
		r.answers.Keep(ctx, reportKey, content)
	}
	return artifact, content, nil, nil
}

func (r *judgedRun) listedReport(ctx context.Context, id string, job FetchedJob) (FetchedArtifact, *ciRunRefusal, error) {
	report, runID := specReportArtifact(id, r.base.Attempt), r.base.ID
	listed, err := ListWorkflowRunArtifacts(ctx, r.ci.clock, r.ci.github, r.owner, r.name, runID, report)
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

func aChecksTest(tree specgraph.Tree, id string, outcome specgraph.TestOutcome) bool {
	return slices.ContainsFunc(tree.Checks, func(check specgraph.Check) bool {
		if !ofJob(check, id) {
			return false
		}
		matched, err := specgraph.MatchTests(*check.Test, []specgraph.TestOutcome{outcome})
		return err == nil && len(matched) == 1
	})
}

func ofJob(check specgraph.Check, id string) bool {
	return check.Procedure == specgraph.ProcedureProgram && check.Test != nil && check.Test.Job == id
}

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

func valueOf(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
