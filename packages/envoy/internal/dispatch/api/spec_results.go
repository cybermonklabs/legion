package api

// spec_results.go is the route a CI job writes the result of a check of the spec files with,
// POST /api/v1/projects/{key}/results, and the read beside it (R12 of the spec). The job holds one
// of two credentials: a results token the secrets broker minted for its run
// (ciphertoken.Caller.ResultsOnly), or its own GitHub Actions OIDC token (actions_token.go, R5 of
// INFRA-6586's spec). Either reaches the results write (routeDecl.ResultsScope), and a results
// token also caller-introspection routes. Dispatch takes who wrote the result and what it is for
// from that credential, from GitHub and from the spec files at the result's commit; the body says
// only what the job observed. The recorder of a result is the run, and no person: the broker's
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
	if err := s.requireDefaultRepository(ctx, project, run.Repository); err != nil {
		s.writeHandlerError(w, r, err)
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
	s.insertSpecCheckResult(w, r, specresults.Row{
		Project: project, Check: input.Check, ProcedureDigest: check.Digest, Job: job, Leg: leg,
		Run: run, Verdict: input.Verdict, Observed: specresults.CutObserved(input.Observed),
		Test: model.SpecCheckTest{Runner: check.Runner, Selector: check.Selector, Job: check.Job},
		// The principal is the broker's own spelling of the run's workflow (oauthwire.ResultPrincipal),
		// so the identity on a result is the one the broker authenticated.
		Recorder: model.SpecCheckRecorder{Session: session, Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow)},
	})
}

// actionsResultEvents are the events whose runs a GitHub Actions token writes the results of: a
// pull request's, a merge queue's and a scheduled run of ci.yaml, and a pull request review's run
// of large-pr-lanes.yaml, which runs a large pull request's slow jobs of ci.yaml at its approval.
var actionsResultEvents = []string{"pull_request", "merge_group", "schedule", "pull_request_review"}

// actionsResultWorkflow is the workflow file whose pull_request, merge_group and schedule runs a
// GitHub Actions token writes the results of, the token's workflow_ref: the file its run entered
// through.
const actionsResultWorkflow = ".github/workflows/ci.yaml"

// actionsReviewWorkflow is the workflow file whose pull_request_review runs a GitHub Actions token
// writes the results of, the token's workflow_ref: large-pr-lanes.yaml, whose job that calls
// ci.yaml (checkrunjob.CICall) starts the name of each check run of the run.
const actionsReviewWorkflow = ".github/workflows/large-pr-lanes.yaml"

// actionsEntry is the workflow file a run of event, one of actionsResultEvents, enters through
// for its results to be written: large-pr-lanes.yaml on pull_request_review, and ci.yaml on each
// other event. verifyActionsRun holds a GitHub Actions token's workflow_ref to it, and
// verifyBrokerReportRun a broker run attempt's entry.
func actionsEntry(event string) string {
	if event == "pull_request_review" {
		return actionsReviewWorkflow
	}
	return actionsResultWorkflow
}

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
// verifyActionsRun makes the checks before the spec files' read, and the target and selection
// report routes verify a GitHub Actions token with it too (ciReportIdentity); verifiedJob maps
// the check run to its job, as those routes map every check run.
//
// The row is written as a results token's is: the run, the attempt and the check run from the
// token, the commit the check run's head_sha, and as recorder the session and the principal a
// results token of the job's workflow file writes under, ci-results:<repository>/<path> and
// oauthwire.ResultPrincipal. Its keys are the run's (requestKeyLogin).
func (s *server) recordActionsTokenResult(w http.ResponseWriter, r *http.Request, token model.ActionsRun, input specCheckResultInput) {
	project := r.PathValue("key")
	ctx := r.Context()
	verified, err := s.verifyActionsRun(ctx, project, token, input.Commit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The result's commit is its check run's, which for a pull request's run is the pull request's
	// head and not the merge commit the run tested (the token's sha).
	run, checkRun := verified.run, &verified.checkRun
	run.SHA = checkRun.HeadSHA
	check, refused := s.checkAt(ctx, verified.reader, run.Repository, run.SHA, input.Check)
	if refused != nil {
		s.writeHandlerError(w, r, refused)
		return
	}
	job, named, err := s.verifiedJob(ctx, &verified)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if job != check.Job {
		checkNames := "names no job"
		if check.Job != "" {
			checkNames = fmt.Sprintf("names the job %q", check.Job)
		}
		writeError(w, r, apicode.CheckNotThisJobs, fmt.Sprintf(
			"check %s %s, and the run's check run %d, %q, is a run of the job %q of %s at %s: a job writes results only for the checks that name it",
			input.Check, checkNames, run.CheckRun, checkRun.Name, job, run.Workflow, run.JobWorkflowSHA))
		return
	}
	// A leg's check run is the job's name and the leg's matrix values in parentheses, as JobOf
	// reads it; a job with no matrix has the job's own name and no leg.
	leg, _ := checkrunjob.LegOf(named, job)
	s.insertSpecCheckResult(w, r, specresults.Row{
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
}

// verifiedRun is a CI run whose credential and GitHub's answers proved it a run whose results
// these routes take: reader, the reader of its repository, which keeps the installation token its
// reads were made with; run, whose SHA is the tree the run tested; checkRun, its check run as
// GitHub names it, whose head_sha is the commit the run writes for; and entry, the workflow file
// the run entered through, which verifiedJob reads at entrySHA for a pull_request_review run.
type verifiedRun struct {
	reader          *specresults.Repository
	run             oauthwire.Run
	checkRun        githubapp.CheckRun
	entry, entrySHA string
}

// verifyActionsRun verifies token, a CI job's own GitHub Actions token, for a write at commit to
// project: recordActionsTokenResult's checks, in its order, from the run's event to the merge
// commit that binds a pull_request_review run's check run, each refusal its own code and words,
// and no read of GitHub before the checks that need none. It answers the run they proved: its
// SHA the token's, the tree the run tested, and its entry the token's workflow_ref file, read at
// the token's workflow_sha. It reads no spec file, and of the project only whether its default
// repository is the run's, so a project that does not exist is refused as a run of another
// repository (403 REPOSITORY_NOT_THE_PROJECTS).
func (s *server) verifyActionsRun(ctx context.Context, project string, token model.ActionsRun, commit string) (verifiedRun, error) {
	if !slices.Contains(actionsResultEvents, token.EventName) {
		return verifiedRun{}, errorf(apicode.RunEventRefused,
			"this token's run was started by the event %s, and a GitHub Actions token writes the results of a pull_request, merge_group or schedule run, or a pull_request_review run, alone",
			token.EventName)
	}
	review := token.EventName == "pull_request_review"
	entry, notEntry := actionsEntry(token.EventName), apicode.WorkflowNotCI
	if review {
		notEntry = apicode.WorkflowNotLargePRLanes
	}
	caller, isCaller := oauthwire.WorkflowPath(token.WorkflowRef, token.Repository, token.Ref)
	workflow, isWorkflow := oauthwire.WorkflowPath(token.JobWorkflowRef, token.Repository, token.Ref)
	file, inWorkflows := strings.CutPrefix(workflow, ".github/workflows/")
	if !isCaller || caller != entry || !isWorkflow || !inWorkflows || file == "" || strings.Contains(file, "/") {
		return verifiedRun{}, errorf(notEntry,
			"this token's %s run entered through %s and its job is written in %s, and a GitHub Actions token writes the results of a %s run only for a run of %s/%s@%s whose job is written in a file of %s/.github/workflows/ at %s",
			token.EventName, token.WorkflowRef, token.JobWorkflowRef, token.EventName, token.Repository, entry, token.Ref, token.Repository, token.Ref)
	}
	if err := s.requireDefaultRepository(ctx, project, token.Repository); err != nil {
		return verifiedRun{}, err
	}
	reader := specresults.NewRepository(s.deps.GitHub, token.Repository)
	// merged is the parents of the merge commit a pull_request_review run whose token names no
	// base_ref tested, which pullRequestBaseRefusal reads, and nil for every other run.
	var merged []string
	if token.EventName == "pull_request" || review {
		var refused error
		if merged, refused = s.pullRequestBaseRefusal(ctx, reader, token); refused != nil {
			return verifiedRun{}, refused
		}
	}
	run := oauthwire.Run{
		Repository: token.Repository, WorkflowRef: token.JobWorkflowRef, JobWorkflowSHA: token.JobWorkflowSHA,
		Ref: token.Ref, SHA: token.SHA, EventName: token.EventName, RunnerEnvironment: token.RunnerEnvironment, Workflow: workflow,
		ID: token.ID, Attempt: token.Attempt, CheckRun: token.CheckRun,
	}
	checkRun, err := s.specReads.CheckRun(ctx, reader, token.CheckRun)
	if err != nil {
		return verifiedRun{}, checkRunRefusal(err, run)
	}
	if commit != checkRun.HeadSHA {
		return verifiedRun{}, errorf(apicode.CommitNotTheCheckRuns,
			"the result is for commit %s, and GitHub names commit %s for this token's check run %d: a job writes results only for the commit of its check run",
			commit, checkRun.HeadSHA, token.CheckRun)
	}
	if (token.EventName == "merge_group" || token.EventName == "schedule") && checkRun.HeadSHA != token.SHA {
		return verifiedRun{}, errorf(apicode.CheckRunNotTheRuns, "%s", specresults.CheckRunCommitRefusal(
			checkRun.HeadSHA, fmt.Sprintf("check run %d", token.CheckRun), "this token's "+token.EventName+" run", token.SHA))
	}
	if review && token.BaseRef == "" && (len(merged) != 2 || merged[1] != checkRun.HeadSHA) {
		return verifiedRun{}, errorf(apicode.TestedHeadNotTheCheckRuns,
			"this token names no base_ref, and the merge commit %s of %s, which its pull_request_review run tested, has the parents %s, and GitHub names commit %s for this token's check run %d: a pull request's merge commit has two parents, the base the run tested on and the head it tested, and a run writes results only where that head is its check run's, which a stale refs/pull/<n>/merge is not",
			token.SHA, token.Repository, strings.Join(merged, ", "), checkRun.HeadSHA, token.CheckRun)
	}
	return verifiedRun{reader: reader, run: run, checkRun: checkRun, entry: caller, entrySHA: token.WorkflowSHA}, nil
}

// requireDefaultRepository refuses a run of repository, as the run's credential names it, that is
// not the default repository of project, read through the rename pairs
// (specresults.IsProjectsDefaultRepository): 403 REPOSITORY_NOT_THE_PROJECTS. Every credential
// of a CI run that writes a result or a report is held to it.
func (s *server) requireDefaultRepository(ctx context.Context, project, repository string) error {
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, s.deps.Renames, project, repository)
	if err != nil {
		return err
	}
	if !isDefault {
		return errorf(apicode.RepositoryNotTheProjects,
			"%s, the repository of this token's run, is not the default repository of project %s", repository, project)
	}
	return nil
}

// verifiedJob is the job of verified's check run, the one job of the file the job ran, read at
// its job_workflow_sha, that makes the check run's name (checkrunjob.JobOf), and named, that name
// as a run of ci.yaml names it, which checkrunjob.LegOf reads a leg from: on pull_request_review,
// the name after the name of the job of the entry file, read at entrySHA, that calls ci.yaml
// (checkrunjob.CalledName). Either file's read GitHub refuses or does not answer is 409
// WORKFLOW_NOT_SHOWN or 503 WORKFLOW_UNREADABLE, and a name that maps to no one job 409
// CHECK_RUN_JOB_NAME_SHARED, CHECK_RUN_TWO_JOBS or CHECK_RUN_NO_JOB (checkRunJobErrorCode). The
// YAML-check route maps a GitHub Actions token's check run with it, and the target and selection
// report routes every check run (ciReportIdentity).
func (s *server) verifiedJob(ctx context.Context, verified *verifiedRun) (job, named string, err error) {
	return s.jobOfCheckRunNamed(ctx, verified, verified.run.CheckRun, verified.checkRun.Name, "of this token's job")
}

// jobOfCheckRunNamed is verifiedJob's mapping of any check run of verified's run: the check run
// id, named name, maps to the one job of the file verified's job ran, read at its
// job_workflow_sha, that makes that name, after the name of the entry file's job that calls
// ci.yaml on pull_request_review, with verifiedJob's refusals; whose says which check run it is in
// a refusal's words. The selection route maps the check run a snapshot names as its producer with
// it (verifyCISelectionProducer).
func (s *server) jobOfCheckRunNamed(ctx context.Context, verified *verifiedRun, id int64, name, whose string) (job, named string, err error) {
	reader, run := verified.reader, &verified.run
	jobs, err := s.specReads.JobsAt(ctx, reader, run.JobWorkflowSHA, run.Workflow)
	if err != nil {
		return "", "", githubReadRefusal(err,
			fmt.Sprintf("%s of %s at %s, the workflow file the job ran", run.Workflow, run.Repository, run.JobWorkflowSHA),
			fmt.Sprintf("which says which job makes the check run %d, %q", id, name),
			apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	// named is the check run's name as a run of ci.yaml names it: on pull_request_review, the name
	// after the name of the entry file's job that calls ci.yaml.
	named = name
	if run.EventName == "pull_request_review" {
		calling, readErr := s.specReads.CallerAt(ctx, reader, verified.entrySHA, verified.entry)
		if readErr != nil {
			return "", "", githubReadRefusal(readErr,
				fmt.Sprintf("%s of %s at %s, the workflow file the run entered through", verified.entry, run.Repository, verified.entrySHA),
				fmt.Sprintf("whose job that calls ci.yaml names the start of the check run %d, %q", id, name),
				apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
		}
		named, err = checkrunjob.CalledName(name, calling)
	}
	if err == nil {
		job, err = checkrunjob.JobOf(named, jobs)
	}
	if err != nil {
		return "", "", errorf(checkRunJobErrorCode(err),
			"the check run %d %s is named %q, which names no job of %s at %s: %v",
			id, whose, name, run.Workflow, run.JobWorkflowSHA, err)
	}
	return job, named, nil
}

// pullRequestBaseRefusal is the refusal of a result of token, the GitHub Actions token of a
// pull_request or a pull_request_review run, whose pull request's base is not proven the default
// branch of reader's repository, or nil where it is proven (verifyActionsRun's order). A
// token that names a base_ref, as every pull_request run's does, is judged by it, and an empty
// one is refused; a pull_request_review run's token names none (run 47834167184), so its base is
// the first parent of the merge commit the run tested, the token's sha, which must be a commit of
// the default branch: a person can change the pull request's base after the run started, so the
// base it reads at the write is no evidence of the one the run tested on. For such a token it
// answers the parents of that merge commit too, which verifyActionsRun holds to the check run's
// head_sha once it has read the check run; for every other token, none.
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
// answers 201 with the stored row (specresults.Insert).
func (s *server) insertSpecCheckResult(w http.ResponseWriter, r *http.Request, row specresults.Row) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	result, err := specresults.Insert(ctx, tx, row)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("commit a spec check result: %w", err))
		return
	}
	WriteJSON(w, http.StatusCreated, result)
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
// the stored results (specresults.Results), of check alone when it is not empty, and the recorded
// reads of the project's runs at commit (specresults.ReadsAt), each newest first. Both are read in
// one read-only transaction at one snapshot, so a recorded read's count of results and the results
// answered beside it are of one moment, as the read's row and its results commit together
// (specresults.RecordRead).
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

// checkRunJobErrorCode keeps ambiguous job names distinct from a missing job.
func checkRunJobErrorCode(err error) apicode.Code {
	var twoJobs *checkrunjob.TwoJobsError
	var shared *checkrunjob.SharedJobNameError
	switch {
	case errors.As(err, &shared):
		return apicode.CheckRunJobNameShared
	case errors.As(err, &twoJobs):
		return apicode.CheckRunTwoJobs
	default:
		return apicode.CheckRunNoJob
	}
}
