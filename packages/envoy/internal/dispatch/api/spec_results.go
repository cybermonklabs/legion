package api

// spec_results.go holds POST /api/v1/projects/{key}/results, its /api/v2 successor POST
// /api/v2/projects/{key}/spec-check-results, and the read beside each write. A CI job uses a
// results token the secrets broker minted for its run (ciphertoken.Caller.ResultsOnly).
// /api/v1 also takes the job's own GitHub Actions OIDC token (actions_token.go).
// The results list admits those writes from one routeDecl.ResultsScope statement
// (results_policy.go), and a broker's results token can also call caller-introspection routes.
// Dispatch derives the result's recorder and subject from that credential, GitHub and the spec
// files at the result's commit. The body says only what the job observed.
// The recorder is the run, not the person the broker's result entry names: nobody authenticated
// that person for this write, so the person stays inside the server.
// Package specresults owns the GitHub reads and the one writer of the result row.
// Nothing updates or deletes a stored result.
//
// Each version decodes its own request and shares the broker-token write after decoding
// (writeSpecCheckResult) and the stored-results read (specresults.Results).
// /api/v1 reads every row, /api/v2 a page. /api/v1 refuses undeclared body members
// (undeclaredResultInput) and names an unreadable GitHub resource.
// /api/v2 ignores undeclared members and maps an unreadable GitHub resource to one code
// (specCheckReadCodes).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// specCheckResultInput is the body POST /api/v1/projects/{key}/results takes: what the job ran
// and what it observed, and nothing about who the job is. Every other member is refused by name.
type specCheckResultInput struct {
	// Commit is 40 lowercase hex characters: the run's commit for a broker results token,
	// or the job's check-run head_sha for its own GitHub Actions token.
	Commit string `json:"commit" required:"true"`
	// Check is the id of a check of the spec files at that commit.
	Check string `json:"check" required:"true"`
	// Verdict is pass, fail or could_not_run.
	Verdict string `json:"verdict" required:"true"`
	// Observed is what the job observed; the result keeps contracts.SpecCheckObservedMax runes of
	// it (specresults.CutObserved).
	Observed string `json:"observed"`
}

// specCheckResultsQuery is GET /api/v1/projects/{key}/results's query.
type specCheckResultsQuery struct {
	// Commit is the commit whose results the read answers, 40 lowercase hex characters.
	Commit string `query:"commit"`
	// Check, when given, keeps the results of that check alone.
	Check string `query:"check"`
}

// specCheckResults is the body GET /api/v1/projects/{key}/results answers: the results of the
// project at the commit, and beside them every read Dispatch recorded of a CI-results run of the
// project at that commit (specresults.ReadsAt), whatever ?check= keeps of the results, so a
// refusal is read with its code and words through Dispatch itself.
type specCheckResults struct {
	Results  []model.SpecCheckResult  `json:"results"`
	RunReads []model.SpecCheckRunRead `json:"run_reads" nullable:"false"`
}

// specCheckResultV2 is one result as POST and GET /api/v2/projects/{key}/spec-check-results
// answer it: what /api/v1 answers (model.SpecCheckResult), with the commit and the check the
// result is of beside it, from the stored row (specresults.StoredResult), so a client reads both
// without opening the statement.
type specCheckResultV2 struct {
	ID          string                     `json:"id"`
	Seq         int64                      `json:"seq"`
	Commit      string                     `json:"commit"`
	Check       string                     `json:"check"`
	Kind        string                     `json:"kind"`
	Attestation model.SpecCheckAttestation `json:"attestation"`
}

// specCheckResultsV2Query is GET /api/v2/projects/{key}/spec-check-results's query: one page of
// the results of one commit, of one check where it names one.
type specCheckResultsV2Query struct {
	pageQuery
	// Commit is the commit whose results the read answers, 40 lowercase hex characters, which the
	// handler holds it to (400 INVALID_QUERY): a read of every commit's results is no read this
	// route serves.
	Commit string `query:"commit"`
	// Check, when given, keeps the results of that check alone.
	Check string `query:"check"`
}

// specCheckReadCodes are what a version calls a read of GitHub that did not answer, one code per
// read the write makes: /api/v1 names the read that failed, each a 503 that asks for the write
// again (CHECK_RUN_UNREADABLE, FILES_UNREADABLE, WORKFLOW_UNREADABLE), and /api/v2 answers the
// one condition GitHubReadFailed, 502 GITHUB_UNREADABLE. Both
// versions make the same reads and differ in nothing else.
type specCheckReadCodes struct {
	checkRun, files, workflow apicode.Code
}

// The codes of each version (specCheckReadCodes).
var (
	v1SpecCheckReadCodes = specCheckReadCodes{
		checkRun: apicode.CheckRunUnreadable, files: apicode.FilesUnreadable, workflow: apicode.WorkflowUnreadable,
	}
	v2SpecCheckReadCodes = specCheckReadCodes{
		checkRun: apicode.GitHubUnreadable, files: apicode.GitHubUnreadable, workflow: apicode.GitHubUnreadable,
	}
)

// resultsScopeRequired is the 403 RESULTS_SCOPE_REQUIRED of a /api/v2 write of a result by a
// credential that is no CI job's results token, which the route wrapper answers before the body is
// read (gateResultsScope). /api/v1 answers its own refusal in its handler, which also takes a CI
// job's own GitHub Actions token.
const resultsScopeRequired = "only a CI job's results token writes the result of a spec check, and this request's credential is not one"

// resultsTokenRun is the run of the CI job whose broker-minted results token actor holds, and false
// for every other credential: a GitHub Actions token writes only on /api/v1, through its own path
// (recordActionsTokenResult). The recorder of a result is the run the broker authenticated
// (ciphertoken.Caller.ResultsOnly), never a person a request names.
func resultsTokenRun(actor model.Actor) (oauthwire.Run, bool) {
	if actor.Credential == nil || !actor.Credential.ResultsOnly || actor.Credential.CI == nil {
		return oauthwire.Run{}, false
	}
	return *actor.Credential.CI, true
}

// recordSpecCheckResult is POST /api/v1/projects/{key}/results. The credential is a results token
// or a GitHub Actions token, and the body names the four fields alone, well formed.
// Each credential uses its own checks before any GitHub read that does not need to run yet.
// A broker's results token uses writeSpecCheckResult, and a GitHub Actions token uses
// recordActionsTokenResult. The project check of the path is withinProjectScope's, which register
// puts in front of this handler.
func (s *server) recordSpecCheckResult(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	credential := actor.Credential
	if credential == nil || !credential.ResultsOnly || credential.CI == nil && credential.Actions == nil {
		writeError(w, r, apicode.ResultsScopeRequired,
			"only a CI job's results token or its own GitHub Actions token writes the result of a spec check, and this request's credential is neither")
		return
	}
	var input specCheckResultInput
	body, err := readJSONBody(r, &input, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := undeclaredResultInput(input, body); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if credential.Actions != nil {
		if err := validSpecCheckResultInput(input); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.recordActionsTokenResult(w, r, *credential.Actions, input)
		return
	}
	result, wrote := s.writeSpecCheckResult(w, r, actor, *credential.CI, input, v1SpecCheckReadCodes)
	if !wrote {
		return
	}
	WriteJSON(w, http.StatusCreated, result.SpecCheckResult)
}

// recordSpecCheckResultV2 is POST /api/v2/projects/{key}/spec-check-results: the write a results
// token makes on /api/v1 (writeSpecCheckResult), from the body the decoder read - a member the
// route does not declare ignored, as on every /api/v2 write - answered 201 with
// {id, seq, commit, check, kind, attestation}. A credential that is no results token, and a
// project that does not exist, were refused before the body was read (gateResultsScope), so the
// run is read off the results token here; a results token of another project's path was refused
// 403 PROJECT_SCOPE further out (withinProjectScope).
func (s *server) recordSpecCheckResultV2(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	run, held := resultsTokenRun(actor)
	if !held {
		writeError(w, r, apicode.ResultsScopeRequired, resultsScopeRequired)
		return
	}
	result, wrote := s.writeSpecCheckResult(w, r, actor, run, v2Body[specCheckResultInput](r), v2SpecCheckReadCodes)
	if !wrote {
		return
	}
	WriteJSON(w, http.StatusCreated, answerV2(result))
}

// writeSpecCheckResult is the broker-token write both versions make after decoding.
// The checks run in this order: the body's four fields are well formed, its commit is the run's,
// and the run's repository is the project's default repository. GitHub must name the run's check
// run at that commit, and the spec files there must hold the check. The workflow file the job ran
// must show that the check run is a run of the check's job (specresults.Reads.JobOfCheckRun).
// Each check precedes any GitHub read that does not need to run yet.
// GitHub's 403 or 404 is a final refusal (githubReadRefusal). Any other GitHub failure uses the
// code its version gives an unanswered read (specCheckReadCodes).
// It writes a refusal and answers false, or answers the stored row with its commit and check.
func (s *server) writeSpecCheckResult(
	w http.ResponseWriter, r *http.Request, actor model.Actor, run oauthwire.Run,
	input specCheckResultInput, unreadable specCheckReadCodes,
) (specresults.StoredResult, bool) {
	if err := validSpecCheckResultInput(input); err != nil {
		s.writeHandlerError(w, r, err)
		return specresults.StoredResult{}, false
	}
	if input.Commit != run.SHA {
		writeError(w, r, apicode.CommitNotTheRuns, fmt.Sprintf(
			"the result is for commit %s, and this token's run tested commit %s: a job writes results only for the commit that it tested",
			input.Commit, run.SHA))
		return specresults.StoredResult{}, false
	}
	// The verifier read the run whole (ciphertoken.Caller.CI, oauthwire.ParseCIRun).
	// Its numbers and workflow path need no parsing here.
	project := r.PathValue("key")
	ctx := r.Context()
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, project, run.Repository)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return specresults.StoredResult{}, false
	}
	if !isDefault {
		writeError(w, r, apicode.RepositoryNotTheProjects, fmt.Sprintf(
			"%s, the repository of this token's run, is not the default repository of project %s", run.Repository, project))
		return specresults.StoredResult{}, false
	}

	reader := specresults.NewRepository(s.deps.GitHub, run.Repository)
	checkRun, err := s.specReads.CheckRun(ctx, reader, run.CheckRun)
	if err != nil {
		s.writeHandlerError(w, r, checkRunRefusal(err, run, unreadable.checkRun))
		return specresults.StoredResult{}, false
	}
	if checkRun.HeadSHA != run.SHA {
		writeError(w, r, apicode.CheckRunNotTheRuns, specresults.CheckRunCommitRefusal(
			checkRun.HeadSHA, fmt.Sprintf("check run %d", run.CheckRun), "this token's run", run.SHA))
		return specresults.StoredResult{}, false
	}
	check, refused := s.checkAt(ctx, reader, run.Repository, run.SHA, input.Check, unreadable.files)
	if refused != nil {
		s.writeHandlerError(w, r, refused)
		return specresults.StoredResult{}, false
	}
	job, leg, err := s.specReads.JobOfCheckRun(ctx, reader, run, checkRun, input.Check, check)
	if err != nil {
		s.writeHandlerError(w, r, jobRefusal(err, unreadable.workflow))
		return specresults.StoredResult{}, false
	}

	// Store line feeds alone and keep the observation within its bound (specresults.CutObserved).
	return s.insertSpecCheckResult(w, r, specresults.Row{
		Project: project, Check: input.Check, ProcedureDigest: check.Digest, Job: job, Leg: leg,
		Run: run, Verdict: input.Verdict, Observed: specresults.CutObserved(input.Observed),
		Test: model.SpecCheckTest{Runner: check.Runner, Selector: check.Selector, Job: check.Job},
		// Keep the principal the broker authenticated (oauthwire.ResultPrincipal).
		Recorder: model.SpecCheckRecorder{
			Session: actor.Credential.Session, Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow),
		},
	})
}

// actionsResultEvents are the events whose runs a GitHub Actions token writes the results of: a
// pull request's, a merge queue's and a scheduled run of ci.yaml, and a pull request review's run
// of large-pr-lanes.yaml, a caller of ci.yaml at a large pull request's approval, which this
// repository no longer has.
var actionsResultEvents = []string{"pull_request", "merge_group", "schedule", "pull_request_review"}

// actionsResultWorkflow is the workflow file whose pull_request, merge_group and schedule runs a
// GitHub Actions token writes the results of, the token's workflow_ref: the file its run entered
// through.
const actionsResultWorkflow = ".github/workflows/ci.yaml"

// actionsReviewWorkflow is the workflow file whose pull_request_review runs a GitHub Actions token
// writes the results of, the token's workflow_ref: large-pr-lanes.yaml, whose job that calls
// ci.yaml (checkrunjob.CICall) starts the name of each check run of the run.
const actionsReviewWorkflow = ".github/workflows/large-pr-lanes.yaml"

// recordActionsTokenResult judges and writes input, the result a CI job's own GitHub Actions token
// of run wrote (R5 of INFRA-6586's spec). The checks run in this order, each refusal its own code:
//
//   - the run is a pull_request, merge_group, schedule or pull_request_review run (403
//     RUN_EVENT_REFUSED);
//   - its workflow_ref is the repository's ci.yaml, or on pull_request_review its
//     large-pr-lanes.yaml, and its job_workflow_ref a workflow file of the repository, both at the
//     run's own ref (403 WORKFLOW_NOT_CI; on pull_request_review 403 WORKFLOW_NOT_LARGE_PR_LANES),
//     so a job of a file ci.yaml calls at the run's ref is admitted, and the path of the job's file
//     is read here, never taken as a branch's (oauthwire.WorkflowPath, not JobWorkflowPath);
//   - the run's repository is the project's default repository (403 REPOSITORY_NOT_THE_PROJECTS);
//   - on pull_request, and on pull_request_review where the token names a base_ref, that base_ref
//     is the repository's default branch, which Dispatch reads of GitHub (403
//     PULL_REQUEST_BASE_NOT_DEFAULT, an empty base_ref of a pull_request run among them; 403
//     DEFAULT_BRANCH_NOT_SHOWN or 503 DEFAULT_BRANCH_UNREADABLE where GitHub refuses that read or
//     does not answer it): a run of a pull request into another branch tests its head merged into
//     code the default branch does not hold, and its check run's head_sha can be the head of
//     another pull request, so its result would stand at a commit whose own code it did not test;
//   - on pull_request_review where the token names no base_ref, as GitHub writes it (run
//     47834167184), the first parent of the merge commit the run tested, the token's sha, which
//     Dispatch reads of GitHub, is a commit of the default branch: GitHub's compare of the two reads
//     behind or identical (403 TESTED_BASE_NOT_DEFAULT, a merge commit with no parent among them;
//     403 TESTED_BASE_NOT_SHOWN or 503 TESTED_BASE_UNREADABLE where GitHub refuses either read or
//     does not answer it). It is the base the run tested on that decides, never the pull
//     request's base read now, which a person can change after the run started. These come
//     before the check run's read, since they need only the token and the repository;
//   - GitHub names the token's check run, whose head_sha is the result's commit: the input's
//     commit is that head_sha (403 COMMIT_NOT_THE_CHECK_RUNS), and on merge_group and schedule
//     that head_sha is the token's sha too (403 CHECK_RUN_NOT_THE_RUNS). A pull request's run, of
//     either pull request event, tested its merge commit, the token's sha, and GitHub names the
//     pull request's head as the check run's head_sha. GitHub's answer of a check run always names
//     a whole commit (githubapp.Client.CheckRun refuses one that does not);
//   - on pull_request_review where the token names no base_ref, the merge commit the run tested,
//     read above, has exactly two parents, the second of them that head_sha (403
//     TESTED_HEAD_NOT_THE_CHECK_RUNS): a stale refs/pull/<n>/merge could run an older head while
//     the run's check runs name the newer one;
//   - the graph logic takes the files at that commit, and they hold the check;
//   - the check run's name maps to a job of the file the job ran, read at the token's
//     job_workflow_sha (checkrunjob.JobOf; on pull_request_review JobOf maps the name
//     checkrunjob.CalledName gives, the name after the name of large-pr-lanes.yaml's job that
//     calls ci.yaml, read at the token's workflow_sha, which checkrunjob.LegOf reads the leg from
//     too; 409 WORKFLOW_NOT_SHOWN or 503 WORKFLOW_UNREADABLE for either file's read): 409
//     CHECK_RUN_TWO_JOBS where the name reads two ways, two of its candidates giving two outcomes,
//     else the one outcome that every candidate a job can make gives, by the rule for one
//     candidate: 409 CHECK_RUN_JOB_NAME_SHARED where the job name it would map to is the job name
//     of two jobs of the file, a matrix job one of them, else 409 CHECK_RUN_TWO_JOBS where two or
//     more jobs of the file can make it, else 409 CHECK_RUN_NO_JOB, each with the function's
//     reason; and that job is the check's test.job (409 CHECK_NOT_THIS_JOBS).
//
// The row is written as a results token's is: the run, the attempt and the check run from the
// token, the commit the check run's head_sha, and as recorder the session and the principal a
// results token of the job's workflow file writes under, ci-results:<repository>/<path> and
// oauthwire.ResultPrincipal. Its keys are the run's (requestKeyLogin).
func (s *server) recordActionsTokenResult(w http.ResponseWriter, r *http.Request, token model.ActionsRun, input specCheckResultInput) {
	if !slices.Contains(actionsResultEvents, token.EventName) {
		writeError(w, r, apicode.RunEventRefused, fmt.Sprintf(
			"this token's run was started by the event %s, and a GitHub Actions token writes the results of a pull_request, merge_group or schedule run, or a pull_request_review run, alone",
			token.EventName))
		return
	}
	review := token.EventName == "pull_request_review"
	entry, notEntry := actionsResultWorkflow, apicode.WorkflowNotCI
	if review {
		entry, notEntry = actionsReviewWorkflow, apicode.WorkflowNotLargePRLanes
	}
	caller, isCaller := oauthwire.WorkflowPath(token.WorkflowRef, token.Repository, token.Ref)
	workflow, isWorkflow := oauthwire.WorkflowPath(token.JobWorkflowRef, token.Repository, token.Ref)
	file, inWorkflows := strings.CutPrefix(workflow, ".github/workflows/")
	if !isCaller || caller != entry || !isWorkflow || !inWorkflows || file == "" || strings.Contains(file, "/") {
		writeError(w, r, notEntry, fmt.Sprintf(
			"this token's %s run entered through %s and its job is written in %s, and a GitHub Actions token writes the results of a %s run only for a run of %s/%s@%s whose job is written in a file of %s/.github/workflows/ at %s",
			token.EventName, token.WorkflowRef, token.JobWorkflowRef, token.EventName, token.Repository, entry, token.Ref, token.Repository, token.Ref))
		return
	}
	project := r.PathValue("key")
	ctx := r.Context()
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, project, token.Repository)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !isDefault {
		writeError(w, r, apicode.RepositoryNotTheProjects, fmt.Sprintf(
			"%s, the repository of this token's run, is not the default repository of project %s", token.Repository, project))
		return
	}
	reader := specresults.NewRepository(s.deps.GitHub, token.Repository)
	// merged is the parents of the merge commit a pull_request_review run whose token names no
	// base_ref tested, which pullRequestBaseRefusal reads, and nil for every other run.
	var merged []string
	if token.EventName == "pull_request" || review {
		var refused error
		if merged, refused = s.pullRequestBaseRefusal(ctx, reader, token); refused != nil {
			s.writeHandlerError(w, r, refused)
			return
		}
	}
	run := oauthwire.Run{
		Repository: token.Repository, WorkflowRef: token.JobWorkflowRef, JobWorkflowSHA: token.JobWorkflowSHA,
		Ref: token.Ref, EventName: token.EventName, RunnerEnvironment: token.RunnerEnvironment, Workflow: workflow,
		ID: token.ID, Attempt: token.Attempt, CheckRun: token.CheckRun,
	}

	checkRun, err := s.specReads.CheckRun(ctx, reader, token.CheckRun)
	if err != nil {
		s.writeHandlerError(w, r, checkRunRefusal(err, run, v1SpecCheckReadCodes.checkRun))
		return
	}
	if input.Commit != checkRun.HeadSHA {
		writeError(w, r, apicode.CommitNotTheCheckRuns, fmt.Sprintf(
			"the result is for commit %s, and GitHub names commit %s for this token's check run %d: a job writes results only for the commit of its check run",
			input.Commit, checkRun.HeadSHA, token.CheckRun))
		return
	}
	if (token.EventName == "merge_group" || token.EventName == "schedule") && checkRun.HeadSHA != token.SHA {
		writeError(w, r, apicode.CheckRunNotTheRuns, specresults.CheckRunCommitRefusal(
			checkRun.HeadSHA, fmt.Sprintf("check run %d", token.CheckRun), "this token's "+token.EventName+" run", token.SHA))
		return
	}
	if review && token.BaseRef == "" && (len(merged) != 2 || merged[1] != checkRun.HeadSHA) {
		writeError(w, r, apicode.TestedHeadNotTheCheckRuns, fmt.Sprintf(
			"this token names no base_ref, and the merge commit %s of %s, which its pull_request_review run tested, has the parents %s, and GitHub names commit %s for this token's check run %d: a pull request's merge commit has two parents, the base the run tested on and the head it tested, and a run writes results only where that head is its check run's, which a stale refs/pull/<n>/merge is not",
			token.SHA, token.Repository, strings.Join(merged, ", "), checkRun.HeadSHA, token.CheckRun))
		return
	}
	// The result's commit is its check run's, which for a pull request's run is the pull request's
	// head and not the merge commit the run tested (the token's sha).
	run.SHA = checkRun.HeadSHA
	check, refused := s.checkAt(ctx, reader, run.Repository, run.SHA, input.Check, v1SpecCheckReadCodes.files)
	if refused != nil {
		s.writeHandlerError(w, r, refused)
		return
	}
	jobs, err := s.specReads.JobsAt(ctx, reader, run.JobWorkflowSHA, workflow)
	if err != nil {
		s.writeHandlerError(w, r, githubReadRefusal(err,
			fmt.Sprintf("%s of %s at %s, the workflow file the job ran", workflow, run.Repository, run.JobWorkflowSHA),
			fmt.Sprintf("which says which job makes the check run %d, %q", run.CheckRun, checkRun.Name),
			apicode.WorkflowNotShown, apicode.WorkflowUnreadable))
		return
	}
	// named is the check run's name as a run of ci.yaml names it: on pull_request_review, the name
	// after the name of large-pr-lanes.yaml's job that calls ci.yaml.
	named := checkRun.Name
	var job string
	if review {
		calling, readErr := s.specReads.CallerAt(ctx, reader, token.WorkflowSHA, caller)
		if readErr != nil {
			s.writeHandlerError(w, r, githubReadRefusal(readErr,
				fmt.Sprintf("%s of %s at %s, the workflow file the run entered through", caller, run.Repository, token.WorkflowSHA),
				fmt.Sprintf("whose job that calls ci.yaml names the start of the check run %d, %q", run.CheckRun, checkRun.Name),
				apicode.WorkflowNotShown, apicode.WorkflowUnreadable))
			return
		}
		named, err = checkrunjob.CalledName(checkRun.Name, calling)
		if err == nil {
			job, err = checkrunjob.JobOf(named, jobs)
		}
	} else {
		job, err = checkrunjob.JobOf(checkRun.Name, jobs)
	}
	if err != nil {
		code := apicode.CheckRunNoJob
		var twoJobs *checkrunjob.TwoJobsError
		var shared *checkrunjob.SharedJobNameError
		switch {
		case errors.As(err, &shared):
			code = apicode.CheckRunJobNameShared
		case errors.As(err, &twoJobs):
			code = apicode.CheckRunTwoJobs
		}
		writeError(w, r, code, fmt.Sprintf(
			"the check run %d of this token's job is named %q, which names no job of %s at %s: %v",
			run.CheckRun, checkRun.Name, workflow, run.JobWorkflowSHA, err))
		return
	}
	if job != check.Job {
		checkNames := "names no job"
		if check.Job != "" {
			checkNames = fmt.Sprintf("names the job %q", check.Job)
		}
		writeError(w, r, apicode.CheckNotThisJobs, fmt.Sprintf(
			"check %s %s, and the run's check run %d, %q, is a run of the job %q of %s at %s: a job writes results only for the checks that name it",
			input.Check, checkNames, run.CheckRun, checkRun.Name, job, workflow, run.JobWorkflowSHA))
		return
	}
	// A leg's check run is the job's name and the leg's matrix values in parentheses, as JobOf
	// reads it; a job with no matrix has the job's own name and no leg.
	leg, _ := checkrunjob.LegOf(named, job)
	result, wrote := s.insertSpecCheckResult(w, r, specresults.Row{
		Project: project, Check: input.Check, ProcedureDigest: check.Digest, Job: job, Leg: leg,
		Run: run, Verdict: input.Verdict, Observed: specresults.CutObserved(input.Observed),
		Test: model.SpecCheckTest{Runner: check.Runner, Selector: check.Selector, Job: check.Job},
		// The session and the principal a results token of the job's workflow file writes under
		// (the broker's ResultSession, oauthwire.ResultPrincipal), so a reader finds one writer of
		// the workflow's results whichever credential its job held.
		Recorder: model.SpecCheckRecorder{
			Session:   brokerResultsWriterPrefix + run.Repository + "/" + run.Workflow,
			Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow),
		},
	})
	if wrote {
		WriteJSON(w, http.StatusCreated, result.SpecCheckResult)
	}
}

// pullRequestBaseRefusal is the refusal of a result of token, the GitHub Actions token of a
// pull_request or a pull_request_review run, whose pull request's base is not proven the default
// branch of reader's repository, or nil where it is proven (recordActionsTokenResult's order). A
// token that names a base_ref, as every pull_request run's does, is judged by it, and an empty
// one is refused; a pull_request_review run's token names none (run 47834167184), so its base is
// the first parent of the merge commit the run tested, the token's sha, which must be a commit of
// the default branch: a person can change the pull request's base after the run started, so the
// base it reads at the write is no evidence of the one the run tested on. For such a token it
// answers the parents of that merge commit too, which recordActionsTokenResult holds to the check
// run's head_sha once it has read the check run; for every other token, none.
func (s *server) pullRequestBaseRefusal(ctx context.Context, reader *specresults.Repository, token model.ActionsRun) ([]string, error) {
	defaultBranch, err := s.specReads.DefaultBranch(ctx, reader)
	if err != nil {
		return nil, githubReadRefusal(err, "the repository "+token.Repository,
			"which names its default branch, the one base of a pull request whose run writes results",
			apicode.DefaultBranchNotShown, apicode.DefaultBranchUnreadable)
	}
	if token.EventName == "pull_request" || token.BaseRef != "" {
		if token.BaseRef != defaultBranch {
			return nil, errorf(apicode.PullRequestBaseNotDefault,
				"this token's pull request is into the branch %q, and the default branch of %s is %q: a GitHub Actions token writes the results of a pull request into the default branch alone, since a run of a pull request into another branch tests its head merged into code the default branch does not hold",
				token.BaseRef, token.Repository, defaultBranch)
		}
		return nil, nil
	}
	tested := fmt.Sprintf("the merge commit %s of %s, which this token's %s run tested", token.SHA, token.Repository, token.EventName)
	parents, err := s.specReads.Parents(ctx, reader, token.SHA)
	if err != nil {
		return nil, githubReadRefusal(err, tested, "whose first parent is the base the run tested on, which must be a commit of the default branch",
			apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
	}
	if len(parents) == 0 {
		return nil, errorf(apicode.TestedBaseNotDefault,
			"this token names no base_ref, and %s, has no parent, so it names no base the run tested on: a GitHub Actions token writes the results of a pull request into the default branch alone",
			tested)
	}
	base := parents[0]
	onDefault, err := s.specReads.OnBranch(ctx, reader, defaultBranch, base)
	if err != nil {
		return nil, githubReadRefusal(err, fmt.Sprintf("the compare of %s, the first parent of %s, with %s, the default branch of %s", base, token.SHA, defaultBranch, token.Repository),
			"which says whether the base the run tested on is a commit of the default branch",
			apicode.TestedBaseNotShown, apicode.TestedBaseUnreadable)
	}
	if !onDefault {
		return nil, errorf(apicode.TestedBaseNotDefault,
			"this token names no base_ref, and the base its run tested on, %s, the first parent of %s, is no commit of %q, the default branch of %s: a GitHub Actions token writes the results of a pull request into the default branch alone, since a run of a pull request into another branch tests its head merged into code the default branch does not hold, whatever its base reads now",
			base, tested, defaultBranch, token.Repository)
	}
	return parents, nil
}

// checkRunRefusal is the refusal of a result whose read of run's check run, GitHub's, failed with
// err (githubReadRefusal). An unanswered read uses the request version's unreadable code.
func checkRunRefusal(err error, run oauthwire.Run, unreadable apicode.Code) *apiError {
	return githubReadRefusal(err, fmt.Sprintf("check run %d of %s", run.CheckRun, run.Repository),
		"as it refuses a check run the App cannot see or that does not exist, so this token's run is not proven",
		apicode.CheckRunNotShown, unreadable)
}

// checkAt is the facts the spec files of reader's repository at commit give the check called id,
// or the refusal of a result for it. An unanswered GitHub read uses unreadable, the request
// version's code. Refused files get 409 SPEC_FILES_REFUSED, and a missing check 409 CHECK_NOT_IN_FILES.
func (s *server) checkAt(ctx context.Context, reader *specresults.Repository, repository, commit, id string, unreadable apicode.Code) (specresults.CheckFacts, error) {
	files, err := s.specReads.FilesAt(ctx, reader, commit)
	if err != nil {
		return specresults.CheckFacts{}, githubUnanswered(fmt.Sprintf("%s of %s at %s", specresults.Dir, repository, commit), unreadable, err)
	}
	if files.Problems > 0 {
		return specresults.CheckFacts{}, errorf(apicode.SpecFilesRefused, "%s", files.Refusal(repository, commit))
	}
	check, held := files.Checks[id]
	if !held {
		return specresults.CheckFacts{}, errorf(apicode.CheckNotInFiles,
			"the spec files of %s at %s hold no check with the id %q, and a result is for a check that the files hold", repository, commit, id)
	}
	return check, nil
}

// insertSpecCheckResult writes row in its own transaction and returns the stored result.
// Each handler answers it in its API version's shape.
func (s *server) insertSpecCheckResult(w http.ResponseWriter, r *http.Request, row specresults.Row) (specresults.StoredResult, bool) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return specresults.StoredResult{}, false
	}
	defer tx.Rollback(ctx)
	result, err := specresults.Insert(ctx, tx, row)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return specresults.StoredResult{}, false
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("commit a spec check result: %w", err))
		return specresults.StoredResult{}, false
	}
	// Insert derives these two columns from the same row.
	return specresults.StoredResult{SpecCheckResult: result, Commit: row.Run.SHA, Check: row.Check}, true
}

// undeclaredResultInput refuses a body that names a member other than the four, 400 RESULT_INPUT
// naming it. Only /api/v1 refuses one: the identity on a result is never a field the caller set,
// and a body that names one is a caller that thinks it sets it, where /api/v2 ignores every member
// its route does not declare, as it does on every write.
func undeclaredResultInput(input specCheckResultInput, body []byte) error {
	if undeclared := undeclaredMembers(&input, body); len(undeclared) > 0 {
		return errorf(apicode.ResultInput,
			"the body takes commit, check, verdict and observed alone, and names %s: Dispatch reads who wrote a result from its token, never from its body",
			strings.Join(undeclared, ", "))
	}
	return nil
}

// validSpecCheckResultInput refuses a body whose four fields are not well formed, each with
// RESULT_INPUT naming what is wrong. Both versions run it, on the body each of them read.
func validSpecCheckResultInput(input specCheckResultInput) error {
	if !resultCommitSHA.MatchString(input.Commit) {
		return errorf(apicode.ResultInput, "commit is the 40-character lowercase hex commit the job tested")
	}
	if strings.TrimSpace(input.Check) == "" {
		return errorf(apicode.ResultInput, "check names a check of the spec files at the commit")
	}
	switch input.Verdict {
	case "pass", "fail", "could_not_run":
	default:
		return errorf(apicode.ResultInput, "verdict is pass, fail or could_not_run")
	}
	return nil
}

// githubReadRefusal is the refusal of a result whose read of what, GitHub's, failed with err.
// GitHub's 403 or 404 (githubapp.ErrRepositoryUnreadable) refuses Dispatch the read for good, so
// a write again is answered the same: the final refusal notShown, saying why the result needs
// what. Any other failure is GitHub not answering (githubUnanswered, with unreadable).
func githubReadRefusal(err error, what, why string, notShown, unreadable apicode.Code) *apiError {
	if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		return errorf(notShown, "GitHub refuses Dispatch the read of %s, %s: the result is refused, and a write again is refused the same: %v", what, why, err)
	}
	return githubUnanswered(what, unreadable, err)
}

// githubUnanswered is the refusal under code, at code's status, of a result whose read of what,
// GitHub's, failed with err and was not answered: the result was not judged, so the refusal asks
// for the write again. Its code is the request's version's (specCheckReadCodes): a 503 on
// /api/v1, 502 GITHUB_UNREADABLE on /api/v2. Every refusal the route answers of a read of GitHub
// that did not answer is this one; the 503s of the broker's token and of the database
// (BROKER_UNAVAILABLE, DATABASE_UNAVAILABLE) are answered by the layers that read them.
func githubUnanswered(what string, code apicode.Code, err error) *apiError {
	return errorf(code, "GitHub did not answer the read of %s, so the result was not judged; write it again: %v", what, err)
}

// jobRefusal is the refusal of a result whose check run specresults.Reads.JobOfCheckRun did not
// take for a run of the check's job, err being its answer: its *specresults.NotThisJobError is 409
// CHECK_NOT_THIS_JOBS in its words, and its *specresults.WorkflowReadError, its failed read of the
// workflow file the job ran, githubReadRefusal's for that file, under unreadable, what the
// request's version calls a read of GitHub that did not answer (specCheckReadCodes). Any other
// error is answered as the handler answers one.
func jobRefusal(err error, unreadable apicode.Code) error {
	var notThisJob *specresults.NotThisJobError
	if errors.As(err, &notThisJob) {
		return errorf(apicode.CheckNotThisJobs, "%s", notThisJob.Words)
	}
	var unread *specresults.WorkflowReadError
	if errors.As(err, &unread) {
		return githubReadRefusal(unread.Err, unread.What, unread.Why, apicode.WorkflowNotShown, unreadable)
	}
	return err
}

// answerV2 is a stored result as /api/v2 answers it: {id, seq, commit, check, kind, attestation}.
// The write of both versions answers the row it just stored with the commit and the check
// specresults.Insert wrote to its commit_sha and check_id columns, the run's commit and the check
// the body names (writeSpecCheckResult); the read takes both from those columns (specresults.Results).
func answerV2(row specresults.StoredResult) specCheckResultV2 {
	return specCheckResultV2{
		ID: row.ID, Seq: row.Seq, Commit: row.Commit, Check: row.Check, Kind: row.Kind, Attestation: row.Attestation,
	}
}

// listSpecCheckResults is GET /api/v1/projects/{key}/results: every stored result of the project
// at ?commit=, of ?check= alone when it is given, both read from the raw query, newest first by
// record number, and every read Dispatch recorded of a CI-results run of the project at that
// commit, whatever ?check= says (readSpecCheckResults). A results token never reaches this read
// (refuseLimitedToken): it is neither a results write nor a caller-introspection route.
func (s *server) listSpecCheckResults(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	commit, check := query.Get("commit"), query.Get("check")
	if !resultCommitSHA.MatchString(commit) {
		writeError(w, r, apicode.InvalidQuery, "commit is the 40-character lowercase hex commit whose results to read")
		return
	}
	answer, err := s.readSpecCheckResults(r.Context(), r.PathValue("key"), commit, check)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// readSpecCheckResults is the answer of GET /api/v1/projects/{key}/results for project at commit:
// every stored result (specresults.Results, with no limit), of check alone when it is not empty,
// and the recorded reads of the project's runs at commit (specresults.ReadsAt), each newest first.
// Both are read in one read-only transaction at one snapshot, so a recorded read's count of
// results and the results answered beside it are of one moment, as the read's row and its results
// commit together (specresults.RecordRead).
func (s *server) readSpecCheckResults(ctx context.Context, project, commit, check string) (specCheckResults, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return specCheckResults{}, fmt.Errorf("read spec check results: %w", err)
	}
	defer tx.Rollback(ctx)
	stored, err := specresults.Results(ctx, tx, project, commit, check, 0, 0)
	if err != nil {
		return specCheckResults{}, err
	}
	results := make([]model.SpecCheckResult, 0, len(stored))
	for _, result := range stored {
		results = append(results, result.SpecCheckResult)
	}
	reads, err := specresults.ReadsAt(ctx, tx, project, commit)
	if err != nil {
		return specCheckResults{}, err
	}
	return specCheckResults{Results: results, RunReads: reads}, tx.Commit(ctx)
}

// listSpecCheckResultsV2 is GET /api/v2/projects/{key}/spec-check-results: the results GET
// /api/v1/projects/{key}/results answers at ?commit=, and not its run_reads, in the envelope, paged
// by limit and offset and newest first by record number, as the /api/v1 read answers them. The project must
// exist (404 PROJECT_NOT_FOUND) and the commit is required, 40
// lowercase hex characters. A page that holds no row, none at the commit or an offset at or past
// the last, is answered without the page's read.
func (s *server) listSpecCheckResultsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	// Ahead of the project check, which reads the pool too: a server with no store is answered
	// DATABASE_UNAVAILABLE rather than a read of a pool it does not have.
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	query := v2Query[specCheckResultsV2Query](r)
	if !resultCommitSHA.MatchString(query.Commit) {
		writeError(w, r, apicode.InvalidQuery, "commit is the 40-character lowercase hex commit whose results to read")
		return
	}
	total, err := specresults.ResultsCount(r.Context(), pool, key, query.Commit, query.Check)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	page := []specCheckResultV2{}
	if query.Offset < total {
		results, err := specresults.Results(r.Context(), pool, key, query.Commit, query.Check, query.Limit, query.Offset)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		page = make([]specCheckResultV2, 0, len(results))
		for _, result := range results {
			page = append(page, answerV2(result))
		}
	}
	WriteJSON(w, http.StatusOK, newPage(page, total, query.pageQuery))
}
