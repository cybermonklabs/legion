package api

// spec_results.go is the route a CI job writes the result of a check of the spec files with, POST
// /api/v1/projects/{key}/results and its /api/v2 successor POST
// /api/v2/projects/{key}/spec-check-results, and the read beside each of them (R12 of the spec).
// The job holds a results token the secrets broker
// minted for its run (ciphertoken.Caller.ResultsOnly), and those two routes are the two routes
// that token reaches, one per version, from the one statement its /api/v1 route file makes
// (routeDecl.ResultsScope, results_policy.go). Dispatch takes who wrote the
// result and what it is for from that token, from GitHub and from the spec files at the run's
// commit; the body says only what the job observed. The recorder of a result is the run, and no
// person: the broker's result entry names a person, whom nobody authenticated for this write and
// who ran no test, so that person stays inside the server. The reads of GitHub the route judges a
// result by, and the one writer of its row, are package specresults', which every recorder of a
// result shares. Each result is a new row of spec_check_results, which nothing updates or deletes.
//
// Each version has a front of its own and shares the write both make once the body is read
// (writeSpecCheckResult), and the read both make, package specresults' (specresults.Results):
// /api/v1 reads every row, /api/v2 a page of them. The run_reads the /api/v1 read answers beside
// its results are a route of their own on /api/v2, GET /api/v2/projects/{key}/spec-check-run-reads,
// which pages the one statement /api/v1 reads them with (specresults.ReadsAt). /api/v1 refuses a
// body member beyond the four (undeclaredResultInput) and names the GitHub read that did not
// answer; /api/v2 ignores such a member, as every /api/v2 write does, and answers one code for a
// read of GitHub that did not answer (specCheckReadCodes).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// specCheckResultInput is the body POST /api/v1/projects/{key}/results takes: what the job ran
// and what it observed, and nothing about who the job is. Every other member is refused by name.
type specCheckResultInput struct {
	// Commit is the commit the job tested, 40 lowercase hex characters; it must be the run's.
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

// specCheckRunReadsV2Query is GET /api/v2/projects/{key}/spec-check-run-reads's query: one page of
// the reads of CI-results runs of one commit.
type specCheckRunReadsV2Query struct {
	pageQuery
	// Commit is the commit whose reads the route answers, 40 lowercase hex characters, which the
	// handler holds it to (400 INVALID_QUERY): a read of every commit's reads is no read this route
	// serves.
	Commit string `query:"commit"`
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

// resultsScopeRequired is the 403 RESULTS_SCOPE_REQUIRED of a write of a result by a credential
// that is no CI job's results token, which both versions answer: /api/v1 in its handler, after
// the keyed layer, and /api/v2 in the route wrapper that runs before its body is read
// (gateResultsScope).
const resultsScopeRequired = "only a CI job's results token writes the result of a spec check, and this request's credential is not one"

// resultsTokenRun is the run of the CI job whose results token actor holds, and false for every
// other credential, which writes no result: the recorder of a result is the run the broker
// authenticated (ciphertoken.Caller.ResultsOnly), never a person a request names.
func resultsTokenRun(actor model.Actor) (oauthwire.Run, bool) {
	if actor.Credential == nil || !actor.Credential.ResultsOnly || actor.Credential.CI == nil {
		return oauthwire.Run{}, false
	}
	return *actor.Credential.CI, true
}

// recordSpecCheckResult is POST /api/v1/projects/{key}/results: the credential is a results
// token, the body names the four fields alone (undeclaredResultInput, /api/v1's own refusal), and
// then the write both versions make (writeSpecCheckResult), answered as /api/v1 answers a stored
// row. The project check of the path is withinProjectScope's, which register puts in front of
// this handler.
func (s *server) recordSpecCheckResult(w http.ResponseWriter, r *http.Request) {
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
	result, wrote := s.writeSpecCheckResult(w, r, actor, run, input, v1SpecCheckReadCodes)
	if !wrote {
		return
	}
	WriteJSON(w, http.StatusCreated, result.SpecCheckResult)
}

// recordSpecCheckResultV2 is POST /api/v2/projects/{key}/spec-check-results: the write
// recordSpecCheckResult makes, from the body the decoder read - a member the route does not
// declare ignored, as on every /api/v2 write - answered 201 with
// {id, seq, commit, check, kind, attestation}. A credential that is no results token, and a
// project that does not exist, were refused before the body was read (gateResultsScope), so the
// run is read off the credential here as /api/v1 reads it; a results token of another project's
// path was refused 403 PROJECT_SCOPE further out (withinProjectScope).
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

// writeSpecCheckResult is the write both versions make once their own front has read who the
// caller is and what the body says. The checks run in this order, each before anything is read of
// GitHub that it does not need: the body's four fields are well formed; its commit is the run's;
// the run's repository is the project's default repository; GitHub names the run's check run at
// that commit; the graph logic takes the files at that commit; the files hold the check; and the
// workflow file the run's job ran, at the commit of it that ran, shows the check run to be a run
// of the check's job (specresults.Reads.JobOfCheckRun). GitHub's 403 or 404 for the check run or
// the workflow file is a final refusal (githubReadRefusal), and any other failure of GitHub's, the
// spec files' read among them, is answered under the code its version gives a read that did not
// answer (specCheckReadCodes). It writes a refusal itself and answers false; else it answers the
// stored row, with the commit and the check the row was written for (specresults.StoredResult).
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
	// The run was read whole once, by the verifier (ciphertoken.Caller.CI, oauthwire.ParseCIRun):
	// its numbers and its workflow's path are read off it, never parsed again here.
	project := r.PathValue("key")
	ctx := r.Context()
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, s.deps.Renames, project, run.Repository)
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
		s.writeHandlerError(w, r, githubReadRefusal(err, fmt.Sprintf("check run %d of %s", run.CheckRun, run.Repository),
			"as it refuses a check run the App cannot see or that does not exist, so this token's run is not proven",
			apicode.CheckRunNotShown, unreadable.checkRun))
		return specresults.StoredResult{}, false
	}
	if checkRun.HeadSHA != run.SHA {
		writeError(w, r, apicode.CheckRunNotTheRuns, specresults.CheckRunCommitRefusal(
			checkRun.HeadSHA, fmt.Sprintf("check run %d", run.CheckRun), "this token's run", run.SHA))
		return specresults.StoredResult{}, false
	}
	files, err := s.specReads.FilesAt(ctx, reader, run.SHA)
	if err != nil {
		s.writeHandlerError(w, r, githubUnanswered(fmt.Sprintf("%s of %s at %s", specresults.Dir, run.Repository, run.SHA), unreadable.files, err))
		return specresults.StoredResult{}, false
	}
	if files.Problems > 0 {
		writeError(w, r, apicode.SpecFilesRefused, files.Refusal(run.Repository, run.SHA))
		return specresults.StoredResult{}, false
	}
	check, held := files.Checks[input.Check]
	if !held {
		writeError(w, r, apicode.CheckNotInFiles, fmt.Sprintf(
			"the spec files of %s at %s hold no check with the id %q, and a result is for a check that the files hold", run.Repository, run.SHA, input.Check))
		return specresults.StoredResult{}, false
	}
	job, leg, err := s.specReads.JobOfCheckRun(ctx, reader, run, checkRun, input.Check, check)
	if err != nil {
		s.writeHandlerError(w, r, jobRefusal(err, unreadable.workflow))
		return specresults.StoredResult{}, false
	}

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
	// The row's commit_sha and check_id are the run's commit and the check the row names, as
	// specresults.Insert wrote them.
	return specresults.StoredResult{SpecCheckResult: result, Commit: run.SHA, Check: input.Check}, true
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
// commit, whatever ?check= says (readSpecCheckResults). A results token never reaches it
// (refuseLimitedToken): it writes results and reads nothing.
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
// and every recorded read of the project's runs at commit (specresults.ReadsAt, with no limit),
// each newest first.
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
	reads, err := specresults.ReadsAt(ctx, tx, project, commit, 0, 0)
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

// listSpecCheckRunReadsV2 is GET /api/v2/projects/{key}/spec-check-run-reads: the run_reads GET
// /api/v1/projects/{key}/results answers at ?commit=, in the envelope, paged by limit and offset in
// the /api/v1 read's order, from the one statement both versions read (specresults.ReadsAt) and
// its count (specresults.ReadsAtCount). The project must exist (404 PROJECT_NOT_FOUND) and the
// commit is required, 40 lowercase hex characters. A page that holds no read, none at the commit
// or an offset at or past the last, is answered without the page's read.
func (s *server) listSpecCheckRunReadsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	// Ahead of the project check, which reads the pool too, as the results read does.
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !s.requireProjectV2(w, r, key) {
		return
	}
	query := v2Query[specCheckRunReadsV2Query](r)
	if !resultCommitSHA.MatchString(query.Commit) {
		writeError(w, r, apicode.InvalidQuery, "commit is the 40-character lowercase hex commit whose reads of CI-results runs to read")
		return
	}
	total, err := specresults.ReadsAtCount(r.Context(), pool, key, query.Commit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reads := []model.SpecCheckRunRead{}
	if query.Offset < total {
		if reads, err = specresults.ReadsAt(r.Context(), pool, key, query.Commit, query.Limit, query.Offset); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, newPage(reads, total, query.pageQuery))
}
