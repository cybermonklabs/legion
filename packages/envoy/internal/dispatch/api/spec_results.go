package api

// spec_results.go is the route a CI job writes the result of a check of the spec files with,
// POST /api/v1/projects/{key}/results, and the read beside it (R12 of the spec). The job holds one
// of two credentials: a results token the secrets broker minted for its run
// (ciphertoken.Caller.ResultsOnly), or its own GitHub Actions OIDC token (actions_token.go). Either
// reaches the results write (routeDecl.ResultsScope), and a results token also the
// caller-introspection routes. Dispatch takes who wrote the result and what it is for from that
// credential, from GitHub and from the spec files at the result's commit; the body says only what
// the job observed. The recorder of a result is the run, and no person: the broker's
// result entry names a person, whom nobody authenticated for this write and who ran no test, so
// that person stays inside the server. The reads of GitHub the route judges a result by, and the
// one writer of its row, are package specresults', which every recorder of a result shares. Each
// result is a new row of spec_check_results, which nothing updates or deletes.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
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
	// Commit is a whole commit id: the run's commit for a broker results token, or the job's
	// check-run head_sha for its own GitHub Actions token.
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
	// Commit is the commit whose results the read answers, 40 lowercase hex characters, or 64 for a
	// SHA-256 repository.
	Commit string `query:"commit"`
	// Check, when given, keeps the results of that check alone.
	Check string `query:"check"`
}

// specCheckResults is the body GET /api/v1/projects/{key}/results answers: the results of the
// project at the commit, and beside them every read Dispatch recorded of a CI-results run of the
// project at that commit (specresults.ReadsAt), whatever ?check= keeps of the results. Nothing
// records such a read now; run_reads stays for the clients that read it (specresults' reads.go).
type specCheckResults struct {
	Results  []model.SpecCheckResult  `json:"results"`
	RunReads []model.SpecCheckRunRead `json:"run_reads" nullable:"false"`
}

// recordSpecCheckResult is POST /api/v1/projects/{key}/results. The credential is a results token
// or a GitHub Actions token, and the body names the four fields alone, well formed; then a result
// is judged by its credential's rules, a results token's (recordResultsTokenResult) or a GitHub
// Actions token's (recordActionsTokenResult), each check before anything is read of GitHub that
// it does not need. GitHub's 403 or 404 for the repository's default branch, a pull request
// review run's merge commit or its compare with that branch, the check run or a workflow file is
// a final refusal (githubReadRefusal), and any other failure of GitHub's, the spec files' read
// among them, a 503 that asks for the write again (githubUnanswered). The project
// check of the path is withinProjectScope's, which register puts in front of this handler.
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
	if err := validSpecCheckResultInput(input, body); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if credential.Actions != nil {
		s.recordActionsTokenResult(w, r, *credential.Actions, input)
		return
	}
	s.recordResultsTokenResult(w, r, credential.Session, *credential.CI, input)
}

// recordResultsTokenResult judges and writes input, the result a results token of run, which
// proved session, wrote. The checks run in this order: its commit is the run's; the run's
// repository is the project's default repository; GitHub names the run's check run at that
// commit; the graph logic takes the files at that commit; the files hold the check; and the
// workflow file the run's job ran, at the commit of it that ran, shows the check run to be a run
// of the check's job (specresults.Reads.JobOfCheckRun).
func (s *server) recordResultsTokenResult(w http.ResponseWriter, r *http.Request, session string, run oauthwire.Run, input specCheckResultInput) {
	if input.Commit != run.SHA {
		writeError(w, r, apicode.CommitNotTheRuns, fmt.Sprintf(
			"the result is for commit %s, and this token's run tested commit %s: a job writes results only for the commit that it tested",
			input.Commit, run.SHA))
		return
	}
	// The run was read whole once, by the verifier (ciphertoken.Caller.CI, oauthwire.ParseCIRun):
	// its numbers and its workflow's path are read off it, never parsed again here.
	project := r.PathValue("key")
	ctx := r.Context()
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, project, run.Repository)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !isDefault {
		writeError(w, r, apicode.RepositoryNotTheProjects, fmt.Sprintf(
			"%s, the repository of this token's run, is not the default repository of project %s", run.Repository, project))
		return
	}

	reader := specresults.NewRepository(s.deps.GitHub, run.Repository)
	checkRun, err := s.specReads.CheckRun(ctx, reader, run.CheckRun)
	if err != nil {
		s.writeHandlerError(w, r, checkRunRefusal(err, run))
		return
	}
	if checkRun.HeadSHA != run.SHA {
		writeError(w, r, apicode.CheckRunNotTheRuns, specresults.CheckRunCommitRefusal(
			checkRun.HeadSHA, fmt.Sprintf("check run %d", run.CheckRun), "this token's run", run.SHA))
		return
	}
	check, refused := s.checkAt(ctx, reader, run.Repository, run.SHA, input.Check)
	if refused != nil {
		s.writeHandlerError(w, r, refused)
		return
	}
	job, leg, err := s.specReads.JobOfCheckRun(ctx, reader, run, checkRun, input.Check, check)
	if err != nil {
		s.writeHandlerError(w, r, jobRefusal(err))
		return
	}

	// What the job observed is stored with line feeds alone and cut to its bound
	// (specresults.CutObserved).
	s.insertSpecCheckResult(w, r, specresults.Row{
		Project: project, Check: input.Check, ProcedureDigest: check.Digest, Job: job, Leg: leg,
		Run: run, Verdict: input.Verdict, Observed: specresults.CutObserved(input.Observed),
		Test: model.SpecCheckTest{Runner: check.Runner, Selector: check.Selector, Job: check.Job},
		// The principal is the broker's own spelling of the run's workflow (oauthwire.ResultPrincipal),
		// so the identity on a result is the one the broker authenticated.
		Recorder: model.SpecCheckRecorder{Session: session, Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow)},
	})
}

// actionsResultEvents are the events every run of ci.yaml of which a GitHub Actions token writes
// the results of: a pull request's, a merge queue's and a scheduled run. A push is not among them:
// actionsResultRun admits a push only on the merge bot's staging branches, so a reader of the run's
// event asks actionsResultRun, never this list.
var actionsResultEvents = []string{"pull_request", "merge_group", "schedule"}

// actionsResultRuns names the runs actionsResultRun admits, as each refusal of another says.
const actionsResultRuns = "a pull_request, merge_group or schedule run, or a push run of the merge bot's staging branches (refs/heads/" + mergeBotStagingBranches + "*)"

// actionsResultRun reports whether token's run is one whose results a GitHub Actions token
// writes: a pull_request, merge_group or schedule run, or a push of one of the merge bot's
// staging branches, automation/merge-bot/<staging>/<n>. ci.yaml runs on a push of those branches
// alone (its `on: push: branches`), and the bot pushes each staging to test the group it holds, as
// a merge group's run tests the queue's group; a push of any other ref, main's among them, is no
// run the route takes.
func actionsResultRun(token model.ActionsRun) bool {
	if token.EventName == "push" {
		return strings.HasPrefix(token.Ref, "refs/heads/"+mergeBotStagingBranches)
	}
	return slices.Contains(actionsResultEvents, token.EventName)
}

// actionsResultWorkflow is the workflow file whose runs a GitHub Actions token writes the results
// of (actionsResultRun), the token's workflow_ref: the file its run entered through.
const actionsResultWorkflow = ".github/workflows/ci.yaml"

// recordActionsTokenResult judges and writes input, the result a CI job's own GitHub Actions token
// of run wrote. The checks run in this order, each refusal its own code:
//
//   - the run is a pull_request, merge_group or schedule run, or a push run of the merge bot's
//     staging branches (actionsResultRun; 403 RUN_EVENT_REFUSED, a push of another ref among
//     them);
//   - its workflow_ref is the repository's ci.yaml and its job_workflow_ref a workflow file of the
//     repository, both at the run's own ref (403 WORKFLOW_NOT_CI), so a job of a file ci.yaml
//     calls at the run's ref is admitted, and the path of the job's file is read here, never
//     taken as a branch's (oauthwire.WorkflowPath, not JobWorkflowPath);
//   - the run's repository is the project's default repository (403 REPOSITORY_NOT_THE_PROJECTS),
//     and the token's repository_id and repository_owner_id are the ids Dispatch recorded of that
//     repository and its owner (403 REPOSITORY_ID_NOT_THE_PROJECTS naming both ids): recorded when
//     a person set the default, or, for a project with none, by Dispatch's fill at boot and every
//     interval after, read through its own GitHub App and checked against the ids Dispatch
//     recorded for that name before (RunDefaultRepositoryIDsFill). The route never reads GitHub for
//     them, and a token's claims never supply them. 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED where
//     Dispatch has no App, or the fill recorded a refusal (an id that disagrees), naming the set
//     that records them by hand; 503 REPOSITORY_IDS_UNREADABLE where the fill has not read them
//     yet, as while GitHub does not answer or refuses the App the repository
//     (defaultRepositoryIDsRefusal).
//     So a repository another account registers under a name Dispatch has seen with another id
//     writes no result, and once recorded the ids are never read again; a name Dispatch never saw
//     is taken as GitHub names it at the fill (project_default_repository.go);
//   - on pull_request, the token's base_ref is the repository's default branch, which Dispatch
//     reads of GitHub (403 PULL_REQUEST_BASE_NOT_DEFAULT, an empty base_ref among them; 403
//     DEFAULT_BRANCH_NOT_SHOWN or 503 DEFAULT_BRANCH_UNREADABLE where GitHub refuses that read or
//     does not answer it): a run of a pull request into another branch tests its head merged into
//     code the default branch does not hold, and its check run's head_sha can be the head of
//     another pull request, so its result would stand at a commit whose own code it did not test.
//     This comes before the check run's read, since it needs only the token and the repository;
//   - GitHub names the token's check run, whose head_sha is the result's commit: the input's
//     commit is that head_sha (403 COMMIT_NOT_THE_CHECK_RUNS), and on merge_group, schedule and
//     push that head_sha is the token's sha too (403 CHECK_RUN_NOT_THE_RUNS). A pull request's run
//     tested its merge commit, the token's sha, and GitHub names the pull request's head as the
//     check run's head_sha. GitHub's answer of a check run always names a whole commit
//     (githubapp.Client.CheckRun refuses one that does not);
//   - the graph logic takes the files at that commit, and they hold the check;
//   - the check run's name maps to a job of the file the job ran, read at the token's
//     job_workflow_sha (checkrunjob.JobOf, which checkrunjob.LegOf reads the leg from too; 409
//     WORKFLOW_NOT_SHOWN or 503 WORKFLOW_UNREADABLE for the file's read): 409 CHECK_RUN_TWO_JOBS
//     where the name reads two ways, two of its candidates giving two outcomes, else the one
//     outcome that every candidate a job can make gives, by the rule for one candidate: 409
//     CHECK_RUN_JOB_NAME_SHARED where the job name it would map to is the job name of two jobs of
//     the file, a matrix job one of them, else 409 CHECK_RUN_TWO_JOBS where two or more jobs of the
//     file can make it, else 409 CHECK_RUN_NO_JOB, each with the function's reason; and that job
//     is the check's test.job (409 CHECK_NOT_THIS_JOBS).
//
// The row is written as a results token's is: the run, the attempt and the check run from the
// token, the commit the check run's head_sha, and as recorder the session and the principal a
// results token of the job's workflow file writes under, ci-results:<repository>/<path> and
// oauthwire.ResultPrincipal. Its keys are the run's (requestKeyLogin).
func (s *server) recordActionsTokenResult(w http.ResponseWriter, r *http.Request, token model.ActionsRun, input specCheckResultInput) {
	if !actionsResultRun(token) {
		writeError(w, r, apicode.RunEventRefused, fmt.Sprintf(
			"this token's run was started by the event %s at %s, and a GitHub Actions token writes the results of %s alone",
			token.EventName, token.Ref, actionsResultRuns))
		return
	}
	caller, isCaller := oauthwire.WorkflowPath(token.WorkflowRef, token.Repository, token.Ref)
	workflow, isWorkflow := oauthwire.WorkflowPath(token.JobWorkflowRef, token.Repository, token.Ref)
	file, inWorkflows := strings.CutPrefix(workflow, ".github/workflows/")
	if !isCaller || caller != actionsResultWorkflow || !isWorkflow || !inWorkflows || file == "" || strings.Contains(file, "/") {
		writeError(w, r, apicode.WorkflowNotCI, fmt.Sprintf(
			"this token's %s run entered through %s and its job is written in %s, and a GitHub Actions token writes the results of a %s run only for a run of %s/%s@%s whose job is written in a file of %s/.github/workflows/ at %s",
			token.EventName, token.WorkflowRef, token.JobWorkflowRef, token.EventName, token.Repository, actionsResultWorkflow, token.Ref, token.Repository, token.Ref))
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
	recorded, refusal, err := specresults.DefaultRepositoryIDs(ctx, s.deps.Store.Pool, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if recorded == nil {
		s.writeHandlerError(w, r, s.defaultRepositoryIDsRefusal(project, token.Repository, refusal))
		return
	}
	if token.RepositoryID != recorded.ID || token.RepositoryOwnerID != recorded.OwnerID {
		writeError(w, r, apicode.RepositoryIDNotTheProjects, fmt.Sprintf(
			"this token's run is of the repository %d owned by %d, and the default repository of project %s, %s, is the repository %d owned by %d, as Dispatch recorded it",
			token.RepositoryID, token.RepositoryOwnerID, project, token.Repository, recorded.ID, recorded.OwnerID))
		return
	}
	reader := specresults.NewRepository(s.deps.GitHub, token.Repository)
	if token.EventName == "pull_request" {
		if refused := s.pullRequestBaseRefusal(ctx, reader, token); refused != nil {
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
		s.writeHandlerError(w, r, checkRunRefusal(err, run))
		return
	}
	if input.Commit != checkRun.HeadSHA {
		writeError(w, r, apicode.CommitNotTheCheckRuns, fmt.Sprintf(
			"the result is for commit %s, and GitHub names commit %s for this token's check run %d: a job writes results only for the commit of its check run",
			input.Commit, checkRun.HeadSHA, token.CheckRun))
		return
	}
	// Every admitted run but a pull request's tested the commit its token names.
	if token.EventName != "pull_request" && checkRun.HeadSHA != token.SHA {
		writeError(w, r, apicode.CheckRunNotTheRuns, specresults.CheckRunCommitRefusal(
			checkRun.HeadSHA, fmt.Sprintf("check run %d", token.CheckRun), "this token's "+token.EventName+" run", token.SHA))
		return
	}
	// The result's commit is its check run's, which for a pull request's run is the pull request's
	// head and not the merge commit the run tested (the token's sha).
	run.SHA = checkRun.HeadSHA
	check, refused := s.checkAt(ctx, reader, run.Repository, run.SHA, input.Check)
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
	job, err := checkrunjob.JobOf(checkRun.Name, jobs)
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
	leg, _ := checkrunjob.LegOf(checkRun.Name, job)
	s.insertSpecCheckResult(w, r, specresults.Row{
		Project: project, Check: input.Check, ProcedureDigest: check.Digest, Job: job, Leg: leg,
		Run: run, Verdict: input.Verdict, Observed: specresults.CutObserved(input.Observed),
		Test: model.SpecCheckTest{Runner: check.Runner, Selector: check.Selector, Job: check.Job},
		// The session and the principal a results token of the job's workflow file writes under
		// (oauthwire.ResultSession, oauthwire.ResultPrincipal), so a reader finds one writer of the
		// workflow's results whichever credential its job held.
		Recorder: model.SpecCheckRecorder{
			Session:   oauthwire.ResultSession(run.Repository, run.Workflow),
			Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow),
		},
	})
}

// pullRequestBaseRefusal is the refusal of a result of token, the GitHub Actions token of a
// pull_request run, whose base_ref is not the default branch of reader's repository, an empty one
// among them, or nil where it is (recordActionsTokenResult's order).
func (s *server) pullRequestBaseRefusal(ctx context.Context, reader *specresults.Repository, token model.ActionsRun) error {
	defaultBranch, err := s.specReads.DefaultBranch(ctx, reader)
	if err != nil {
		return githubReadRefusal(err, "the repository "+token.Repository,
			"which names its default branch, the one base of a pull request whose run writes results",
			apicode.DefaultBranchNotShown, apicode.DefaultBranchUnreadable)
	}
	if token.BaseRef != defaultBranch {
		return errorf(apicode.PullRequestBaseNotDefault,
			"this token's pull request is into the branch %q, and the default branch of %s is %q: a GitHub Actions token writes the results of a pull request into the default branch alone, since a run of a pull request into another branch tests its head merged into code the default branch does not hold",
			token.BaseRef, token.Repository, defaultBranch)
	}
	return nil
}

// checkRunRefusal is the refusal of a result whose read of run's check run, GitHub's, failed with
// err (githubReadRefusal).
func checkRunRefusal(err error, run oauthwire.Run) *apiError {
	return githubReadRefusal(err, fmt.Sprintf("check run %d of %s", run.CheckRun, run.Repository),
		"as it refuses a check run the App cannot see or that does not exist, so this token's run is not proven",
		apicode.CheckRunNotShown, apicode.CheckRunUnreadable)
}

// checkAt is the facts the spec files of reader's repository at commit give the check called id,
// or the refusal of a result for it: GitHub not answering the files' read (503 FILES_UNREADABLE),
// files the graph logic refuses (409 SPEC_FILES_REFUSED), and files that hold no check of that id
// (409 CHECK_NOT_IN_FILES).
func (s *server) checkAt(ctx context.Context, reader *specresults.Repository, repository, commit, id string) (specresults.CheckFacts, error) {
	files, err := s.specReads.FilesAt(ctx, reader, commit)
	if err != nil {
		return specresults.CheckFacts{}, githubUnanswered(fmt.Sprintf("%s of %s at %s", specresults.Dir, repository, commit), apicode.FilesUnreadable, err)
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

// insertSpecCheckResult writes row, a result the route judged, in a transaction of its own, and
// answers 201 with the stored row (specresults.Insert). Where a row of the same check, run, attempt
// and check run is stored already, it writes nothing: a stored row of the same verdict, the job's
// retry of a write whose answer it lost, answers 200 with that row, and one of another verdict
// answers 409 RESULT_ALREADY_RECORDED, since one job's run of one check has one outcome.
func (s *server) insertSpecCheckResult(w http.ResponseWriter, r *http.Request, row specresults.Row) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	result, created, err := specresults.Insert(ctx, tx, row)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !created && result.Attestation.Predicate.Verdict != row.Verdict {
		writeError(w, r, apicode.ResultAlreadyRecorded, fmt.Sprintf(
			"result %s records the verdict %q of check %s for check run %d of run %d attempt %d, and this write's %q is another: one job's run of a check has one outcome",
			result.ID, result.Attestation.Predicate.Verdict, row.Check, row.Run.CheckRun, row.Run.ID, row.Run.Attempt, row.Verdict))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("commit a spec check result: %w", err))
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	WriteJSON(w, status, result)
}

// validSpecCheckResultInput refuses a body that names a member other than the four, or whose
// four are not well formed, each with RESULT_INPUT naming what is wrong. A member the body names
// beyond the four is refused rather than ignored, as decodeJSON ignores one: the identity on a
// result is never a field the caller set, and a body that names one is a caller that thinks it
// sets it.
func validSpecCheckResultInput(input specCheckResultInput, body []byte) error {
	if undeclared := undeclaredMembers(&input, body); len(undeclared) > 0 {
		return errorf(apicode.ResultInput,
			"the body takes commit, check, verdict and observed alone, and names %s: Dispatch reads who wrote a result from its token, never from its body",
			strings.Join(undeclared, ", "))
	}
	if !commitid.Valid(input.Commit) {
		return errorf(apicode.ResultInput, "commit is the commit the job tested: "+commitid.Words)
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

// githubUnanswered is the 503 under code of a result whose read of what, GitHub's, failed with err
// and was not answered: the result was not judged, so the 503 asks for the write again. Every 503
// the route answers of a read of GitHub is this one; the 503s of the broker's token and of the
// database (BROKER_UNAVAILABLE, DATABASE_UNAVAILABLE) are answered by the layers that read them.
func githubUnanswered(what string, code apicode.Code, err error) *apiError {
	return errorf(code, "GitHub did not answer the read of %s, so the result was not judged; write it again: %v", what, err)
}

// jobRefusal is the refusal of a result whose check run specresults.Reads.JobOfCheckRun did not
// take for a run of the check's job, err being its answer: its *specresults.NotThisJobError is 409
// CHECK_NOT_THIS_JOBS in its words, and its *specresults.WorkflowReadError, its failed read of the
// workflow file the job ran, githubReadRefusal's for that file. Any other error is answered as
// the handler answers one.
func jobRefusal(err error) error {
	var notThisJob *specresults.NotThisJobError
	if errors.As(err, &notThisJob) {
		return errorf(apicode.CheckNotThisJobs, "%s", notThisJob.Words)
	}
	var unread *specresults.WorkflowReadError
	if errors.As(err, &unread) {
		return githubReadRefusal(unread.Err, unread.What, unread.Why, apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	return err
}

// listSpecCheckResults is GET /api/v1/projects/{key}/results: every stored result of the project
// at ?commit=, of ?check= alone when it is given, newest first by record number, and every read
// Dispatch recorded of a CI-results run of the project at that commit, whatever ?check= says
// (readSpecCheckResults). A results token never reaches this read (refuseLimitedToken): it is
// neither a results write nor a caller-introspection route.
func (s *server) listSpecCheckResults(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	commit, check := query.Get("commit"), query.Get("check")
	if !commitid.Valid(commit) {
		writeError(w, r, apicode.InvalidQuery, "commit is the commit whose results to read: "+commitid.Words)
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
// the stored results (specresults.Results), of check alone when it is not empty, and the recorded
// reads of the project's runs at commit (specresults.ReadsAt), each newest first, both read in one
// read-only transaction at one snapshot.
func (s *server) readSpecCheckResults(ctx context.Context, project, commit, check string) (specCheckResults, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return specCheckResults{}, fmt.Errorf("read spec check results: %w", err)
	}
	defer tx.Rollback(ctx)
	results, err := specresults.Results(ctx, tx, project, commit, check)
	if err != nil {
		return specCheckResults{}, err
	}
	reads, err := specresults.ReadsAt(ctx, tx, project, commit)
	if err != nil {
		return specCheckResults{}, err
	}
	return specCheckResults{Results: results, RunReads: reads}, tx.Commit(ctx)
}
