package api

// spec_results.go is the route a CI job writes the result of a check of the spec files with,
// POST /api/v1/projects/{key}/results, and the read beside it (R12 of the spec). The job holds a
// results token the secrets broker minted for its run (ciphertoken.Caller.ResultsOnly). It
// reaches the results write (routeDecl.ResultsScope) and caller-introspection routes. Dispatch
// takes who wrote the result and what it is for from that token, from GitHub and from the spec
// files at the run's commit; the body says only what the job observed. The recorder of a result
// is the run, and no person: the broker's result entry names a person, whom nobody authenticated
// for this write and who ran no test, so that person stays inside the server. The reads of GitHub
// the route judges a result by, and the one writer of its row, are package specresults', which
// every recorder of a result shares. Each result is a new row of spec_check_results, which
// nothing updates or deletes.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// specCheckResultInput is the body POST /api/v1/projects/{key}/results takes: what the job ran
// and what it observed, and nothing about who the job is. Every other member is refused by name.
type specCheckResultInput struct {
	// Commit is the commit the job tested, a whole commit id (commitid.Valid); it must be the
	// run's.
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
// project at that commit (specresults.ReadsAt), whatever ?check= keeps of the results, so a
// refusal is read with its code and words through Dispatch itself.
type specCheckResults struct {
	Results  []model.SpecCheckResult  `json:"results"`
	RunReads []model.SpecCheckRunRead `json:"run_reads" nullable:"false"`
}

// recordSpecCheckResult is POST /api/v1/projects/{key}/results. The checks run in this order,
// each before anything is read of GitHub that it does not need: the credential is a results
// token; the body names the four fields alone, well formed; its commit is the run's; the run's
// repository is the project's default repository; GitHub names the run's check run at that
// commit; the graph logic takes the files at that commit; the files hold the check; and the
// workflow file the run's job ran, at the commit of it that ran, shows the check run to be a run
// of the check's job (specresults.Reads.JobOfCheckRun).
// GitHub's 403 or 404 for the check run or the workflow file is a final refusal (githubReadRefusal),
// and any other failure of GitHub's, the spec files' read among them, a 503 that asks for the write
// again (githubUnanswered). The project check of the path is withinProjectScope's, which register
// puts in front of this handler.
func (s *server) recordSpecCheckResult(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if actor.Credential == nil || !actor.Credential.ResultsOnly || actor.Credential.CI == nil {
		writeError(w, r, apicode.ResultsScopeRequired,
			"only a CI job's results token writes the result of a spec check, and this request's credential is not one")
		return
	}
	run := *actor.Credential.CI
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
		s.writeHandlerError(w, r, githubReadRefusal(err, fmt.Sprintf("check run %d of %s", run.CheckRun, run.Repository),
			"as it refuses a check run the App cannot see or that does not exist, so this token's run is not proven",
			apicode.CheckRunNotShown, apicode.CheckRunUnreadable))
		return
	}
	if checkRun.HeadSHA != run.SHA {
		writeError(w, r, apicode.CheckRunNotTheRuns, specresults.CheckRunCommitRefusal(
			checkRun.HeadSHA, fmt.Sprintf("check run %d", run.CheckRun), "this token's run", run.SHA))
		return
	}
	files, err := s.specReads.FilesAt(ctx, reader, run.SHA)
	if err != nil {
		s.writeHandlerError(w, r, githubUnanswered(fmt.Sprintf("%s of %s at %s", specresults.Dir, run.Repository, run.SHA), apicode.FilesUnreadable, err))
		return
	}
	if files.Problems > 0 {
		writeError(w, r, apicode.SpecFilesRefused, files.Refusal(run.Repository, run.SHA))
		return
	}
	check, held := files.Checks[input.Check]
	if !held {
		writeError(w, r, apicode.CheckNotInFiles, fmt.Sprintf(
			"the spec files of %s at %s hold no check with the id %q, and a result is for a check that the files hold", run.Repository, run.SHA, input.Check))
		return
	}
	job, leg, err := s.specReads.JobOfCheckRun(ctx, reader, run, checkRun, input.Check, check)
	if err != nil {
		s.writeHandlerError(w, r, jobRefusal(err))
		return
	}

	// What the job observed is stored with line feeds alone and cut to its bound
	// (specresults.CutObserved), as Dispatch's read of a CI-results run stores it.
	row := specresults.Row{
		Project: project, Check: input.Check, ProcedureDigest: check.Digest, Job: job, Leg: leg,
		Run: run, Verdict: input.Verdict, Observed: specresults.CutObserved(input.Observed),
		Test: model.SpecCheckTest{Runner: check.Runner, Selector: check.Selector, Job: check.Job},
		// The principal is the broker's own spelling of the run's workflow (oauthwire.ResultPrincipal),
		// so the identity on a result is the one the broker authenticated.
		Recorder: model.SpecCheckRecorder{
			Session: actor.Credential.Session, Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow),
		},
	}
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
// what. Any other failure is GitHub not answering (githubUnanswered, with unreadable). Neither
// message holds a word of err, which is GitHub's or the token mint's: the log line of the
// refusal holds its class and status instead (apirefusal.LogFields).
func githubReadRefusal(err error, what, why string, notShown, unreadable apicode.Code) *apiError {
	if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		slog.Warn("dispatch: GitHub refused Dispatch a read that a result needs",
			append([]any{"read", what, "code", notShown.String()}, apirefusal.LogFields(err)...)...)
		return errorf(notShown, "GitHub refuses Dispatch the read of %s, %s: the result is refused, and a write again is refused the same", what, why)
	}
	return githubUnanswered(what, unreadable, err)
}

// githubUnanswered is the 503 under code of a result whose read of what, GitHub's, failed with err
// and was not answered: the result was not judged, so the 503 asks for the write again. Every 503
// the route answers of a read of GitHub is this one; the 503s of the broker's token, of its
// proof's store and of the database (BROKER_UNAVAILABLE, PROOF_STORE_UNAVAILABLE,
// DATABASE_UNAVAILABLE) are answered by the layers that read them.
// The message holds no word of err: its log line holds its class and status instead.
func githubUnanswered(what string, code apicode.Code, err error) *apiError {
	slog.Warn("dispatch: GitHub did not answer a read that a result needs",
		append([]any{"read", what, "code", code.String()}, apirefusal.LogFields(err)...)...)
	return errorf(code, "GitHub did not answer the read of %s, so the result was not judged; write it again", what)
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
