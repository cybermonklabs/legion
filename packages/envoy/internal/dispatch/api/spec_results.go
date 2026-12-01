package api

// spec_results.go is the route a CI job writes the result of a check of the spec files with, POST
// /api/v1/projects/{key}/results and its /api/v2 successor POST
// /api/v2/projects/{key}/spec-check-results, and the read beside each of them (R12 of the spec,
// R1 and R2 of dispatch://INFRA-6278/spec). The job holds a results token the secrets broker
// minted for its run (ciphertoken.Caller.ResultsOnly), and those two routes are the two routes
// that token reaches, one per version, from the one statement its /api/v1 route file makes
// (routeDecl.ResultsScope, results_policy.go). Dispatch takes who wrote the
// result and what it is for from that token, from GitHub and from the spec files at the run's
// commit; the body says only what the job observed. The recorder of a result is the run, and no
// person: the broker's result entry names a person, whom nobody authenticated for this write and
// who ran no test, so that person stays inside the server. Each result is a new row of
// spec_check_results, which nothing updates or deletes.
//
// Each version has a front of its own and shares the rest: the write both make once the body is
// read (writeSpecCheckResult), and the read both make once the query is read
// (readSpecCheckResults). /api/v1 refuses a body member beyond the four (undeclaredResultInput)
// and names the GitHub read that did not answer; /api/v2 ignores such a member, as every /api/v2
// write does, and answers one code for a read of GitHub that did not answer (specCheckReadCodes).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// specDir is the directory of a repository that holds its spec files.
const specDir = ".dispatch/spec"

// The in-toto statement a result is stored as: its own type, and the type of its predicate.
const (
	inTotoStatementType          = "https://in-toto.io/Statement/v1"
	specCheckResultPredicateType = "https://github.com/cybermonklabs/legion/attestations/spec-check-result/v1"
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
	// it (cutObserved).
	Observed string `json:"observed"`
}

// specCheckResultsQuery is GET /api/v1/projects/{key}/results's query.
type specCheckResultsQuery struct {
	// Commit is the commit whose results the read answers, 40 lowercase hex characters.
	Commit string `query:"commit"`
	// Check, when given, keeps the results of that check alone.
	Check string `query:"check"`
}

// specCheckResults is the body GET /api/v1/projects/{key}/results answers.
type specCheckResults struct {
	Results []model.SpecCheckResult `json:"results"`
}

// specCheckResultV2 is one result as POST and GET /api/v2/projects/{key}/spec-check-results
// answer it: what /api/v1 answers (model.SpecCheckResult), with the commit and the check the
// result is of beside it, from the stored row (storedSpecCheckResult), so a client reads both
// without opening the statement (R1).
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

// specCheckFacts is what the route reads of one check of the spec files at a commit: its
// procedure digest, and its test part, empty for a check with none.
type specCheckFacts struct {
	Digest   string `json:"digest"`
	Runner   string `json:"runner"`
	Selector string `json:"selector"`
	Job      string `json:"job"`
}

// specFiles is what the route reads of the spec files at a commit: how many problems the graph
// logic finds in them and the first one, as specgraph.Judge orders them, and, when it finds none,
// their checks by id. A set over notes.MaxFiles or notes.MaxSetSize is one problem, and each file
// over notes.MaxFileSize is one, as they are to every reader of spec files, and then the graph
// logic reads none of them.
type specFiles struct {
	Problems int                       `json:"problems,omitempty"`
	First    string                    `json:"first,omitempty"`
	Checks   map[string]specCheckFacts `json:"checks,omitempty"`
}

// workflowJobs is what the route reads of a workflow file at a commit: the name GitHub gives the
// check runs of each of its jobs, the job's `name:` where it sets one and else its id, among the
// names of the jobs with a matrix or among those of the jobs with none. A job whose name holds an
// expression (`${{`) is in neither, since the names of its check runs are known only once a run
// evaluates it. Problem, when set, is why the file says nothing of its jobs: it is over
// notes.MaxFileSize, or it does not read as a workflow file.
type workflowJobs struct {
	Problem string   `json:"problem,omitempty"`
	Matrix  []string `json:"matrix,omitempty"`
	Plain   []string `json:"plain,omitempty"`
	// Expressions is whether a job of the file is named by something a run evaluates: its name
	// holds an expression, or is no scalar. The name of a check run such a job makes is known only
	// to that run, so no name of the file's own says which job made a given check run.
	Expressions bool `json:"expressions,omitempty"`
}

// specResultReads keeps what the route reads of GitHub for the life of the process, since none
// of it changes: a check run's name and commit, by repository and id, what the spec files hold,
// by repository and commit, and the jobs of a workflow file, by repository, commit and path. Each
// is held as JSON in a byte-bounded cache, so many runs and commits cannot grow it without bound
// (bytelru).
type specResultReads struct {
	once      sync.Once
	checkRuns *bytelru.Cache[string, []byte]
	checks    *bytelru.Cache[string, []byte]
	workflows *bytelru.Cache[string, []byte]
}

// The bounds of the three caches: a check run is a hundred bytes, a commit's checks a few hundred
// bytes each, and a workflow file's jobs a name each. The names are a part of a file of at most
// notes.MaxFileSize, so the jobs of every file within that bound fit the workflow cache.
const (
	specCheckRunCacheBytes = 1 << 20
	specChecksCacheBytes   = 16 << 20
	specWorkflowCacheBytes = 4 << 20
)

func (c *specResultReads) init() {
	c.once.Do(func() {
		c.checkRuns = bytelru.New[string, []byte](specCheckRunCacheBytes)
		c.checks = bytelru.New[string, []byte](specChecksCacheBytes)
		c.workflows = bytelru.New[string, []byte](specWorkflowCacheBytes)
	})
}

// specCheckReadCodes are what a version calls a read of GitHub that did not answer, one code per
// read the write makes: /api/v1 names the read that failed, each a 503 that asks for the write
// again (CHECK_RUN_UNREADABLE, FILES_UNREADABLE, WORKFLOW_UNREADABLE), and /api/v2 answers the
// one condition GitHubReadFailed, 502 GITHUB_UNREADABLE (dispatch://INFRA-2946/spec R7). Both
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
// (gateResultsScope, R2).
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
// declare ignored, as on every /api/v2 write (dispatch://INFRA-2946/spec R4) - answered 201 with
// {id, seq, commit, check, kind, attestation} (R1). A credential that is no results token, and a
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
	WriteJSON(w, http.StatusCreated, result.answerV2())
}

// writeSpecCheckResult is the write both versions make once their own front has read who the
// caller is and what the body says. The checks run in this order, each before anything is read of
// GitHub that it does not need: the body's four fields are well formed; its commit is the run's;
// the run's repository is the project's default repository; GitHub names the run's check run at
// that commit; the graph logic takes the files at that commit; the files hold the check; and the
// workflow file the run's job ran, at the commit of it that ran, shows the check run to be a run
// of the check's job (jobOfCheckRun). GitHub's 403 or 404 for the check run or the workflow file
// is a final refusal (githubReadRefusal), and any other failure of GitHub's, the spec files' read
// among them, is answered under the code its version gives a read that did not answer
// (specCheckReadCodes). It writes a refusal itself and answers false; else it answers the stored
// row.
func (s *server) writeSpecCheckResult(
	w http.ResponseWriter, r *http.Request, actor model.Actor, run oauthwire.Run,
	input specCheckResultInput, unreadable specCheckReadCodes,
) (storedSpecCheckResult, bool) {
	if err := validSpecCheckResultInput(input); err != nil {
		s.writeHandlerError(w, r, err)
		return storedSpecCheckResult{}, false
	}
	if input.Commit != run.SHA {
		writeError(w, r, apicode.CommitNotTheRuns, fmt.Sprintf(
			"the result is for commit %s, and this token's run tested commit %s: a job writes results only for the commit that it tested",
			input.Commit, run.SHA))
		return storedSpecCheckResult{}, false
	}
	// The run was read whole once, by the verifier (ciphertoken.Caller.CI, oauthwire.ParseCIRun):
	// its numbers and its workflow's path are read off it, never parsed again here.
	project := r.PathValue("key")
	ctx := r.Context()
	isDefault, err := s.isProjectsDefaultRepository(ctx, project, run.Repository)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return storedSpecCheckResult{}, false
	}
	if !isDefault {
		writeError(w, r, apicode.RepositoryNotTheProjects, fmt.Sprintf(
			"%s, the repository of this token's run, is not the default repository of project %s", run.Repository, project))
		return storedSpecCheckResult{}, false
	}

	owner, name, _ := strings.Cut(run.Repository, "/")
	reader := &repositoryReader{s: s, owner: owner, name: name}
	checkRun, err := s.specCheckRun(ctx, reader, run.Repository, run.CheckRun)
	if err != nil {
		s.writeHandlerError(w, r, githubReadRefusal(err, fmt.Sprintf("check run %d of %s", run.CheckRun, run.Repository),
			"as it refuses a check run the App cannot see or that does not exist, so this token's run is not proven",
			apicode.CheckRunNotShown, unreadable.checkRun))
		return storedSpecCheckResult{}, false
	}
	if checkRun.HeadSHA != run.SHA {
		writeError(w, r, apicode.CheckRunNotTheRuns, fmt.Sprintf(
			"GitHub names commit %s for check run %d, and this token's run tested commit %s: the check run is no job of this run",
			checkRun.HeadSHA, run.CheckRun, run.SHA))
		return storedSpecCheckResult{}, false
	}
	files, err := s.specFilesAt(ctx, reader, run.Repository, run.SHA)
	if err != nil {
		s.writeHandlerError(w, r, githubUnanswered(fmt.Sprintf("%s of %s at %s", specDir, run.Repository, run.SHA), unreadable.files, err))
		return storedSpecCheckResult{}, false
	}
	if files.Problems > 0 {
		problems := "1 problem"
		if files.Problems != 1 {
			problems = fmt.Sprintf("%d problems", files.Problems)
		}
		writeError(w, r, apicode.SpecFilesRefused, fmt.Sprintf(
			"the spec files of %s at %s have %s, so they hold no check to write a result for. The first: %s",
			run.Repository, run.SHA, problems, files.First))
		return storedSpecCheckResult{}, false
	}
	check, held := files.Checks[input.Check]
	if !held {
		writeError(w, r, apicode.CheckNotInFiles, fmt.Sprintf(
			"the spec files of %s at %s hold no check with the id %q, and a result is for a check that the files hold", run.Repository, run.SHA, input.Check))
		return storedSpecCheckResult{}, false
	}
	job, leg, err := s.jobOfCheckRun(ctx, reader, run, checkRun, input.Check, check, unreadable.workflow)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return storedSpecCheckResult{}, false
	}

	row := specCheckRow{
		project: project, check: input.Check, procedureDigest: check.Digest, job: job, leg: leg,
		run: run, verdict: input.Verdict, observed: cutObserved(input.Observed),
		session: actor.Credential.Session,
		test:    model.SpecCheckTest{Runner: check.Runner, Selector: check.Selector, Job: check.Job},
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return storedSpecCheckResult{}, false
	}
	defer tx.Rollback(ctx)
	result, err := insertSpecCheckResult(ctx, tx, row)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return storedSpecCheckResult{}, false
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("commit a spec check result: %w", err))
		return storedSpecCheckResult{}, false
	}
	return result, true
}

// undeclaredResultInput refuses a body that names a member other than the four, 400 RESULT_INPUT
// naming it. Only /api/v1 refuses one: the identity on a result is never a field the caller set,
// and a body that names one is a caller that thinks it sets it, where /api/v2 ignores every member
// its route does not declare, as it does on every write (dispatch://INFRA-2946/spec R4).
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

// isProjectsDefaultRepository answers whether repository, the repository GitHub names a run by,
// is the default repository of project (projects.default_repo), the one repository Dispatch gives
// a project: a project has one or none (project_default_repository.go), so a project with none is
// the project of no run. The stored default is read under the name its repository is called today
// (refs.CanonicalRepoSQL over the column and Deps.Renames), as PUT
// /api/v1/projects/{key}/default-repository stores the default, so a default that a build before
// this one stored under a name its repository was renamed away from is still the run's
// repository. The run's repository is compared as the broker authenticated it and never renamed:
// GitHub names a renamed repository's runs by its new name, so a run named by an old name is a run
// of a repository made under that name since the rename, which is not the project's. GitHub spells
// a repository as its owner does and Dispatch stores the default lowercased (parseIssueRepo), so
// both sides are compared lowercased, as every comparison of a repository is.
func (s *server) isProjectsDefaultRepository(ctx context.Context, project, repository string) (bool, error) {
	var isDefault bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select exists (select 1 from projects where key = $1 and lower(`+refs.CanonicalRepoSQL(s.deps.Renames, "default_repo")+`) = lower($2))`,
		project, repository).Scan(&isDefault); err != nil {
		return false, fmt.Errorf("read whether %s is the default repository of %s: %w", repository, project, err)
	}
	return isDefault, nil
}

// repositoryReader mints the installation token of one repository once a read needs it, so a
// request whose two reads are both cached mints none.
type repositoryReader struct {
	s           *server
	owner, name string
	token       string
}

func (r *repositoryReader) installationToken(ctx context.Context) (string, error) {
	if r.token != "" {
		return r.token, nil
	}
	token, err := r.s.deps.GitHub.RepositoryToken(ctx, r.owner, r.name)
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

// specCheckRun is check run id of repository: the process's cached answer, or GitHub's.
func (s *server) specCheckRun(ctx context.Context, reader *repositoryReader, repository string, id int64) (githubapp.CheckRun, error) {
	s.specReads.init()
	return readCached(s.specReads.checkRuns, repository+"#"+strconv.FormatInt(id, 10), func() (githubapp.CheckRun, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return githubapp.CheckRun{}, err
		}
		return s.deps.GitHub.CheckRun(ctx, token, reader.owner, reader.name, id)
	})
}

// specFilesAt is what the spec files of repository at commit hold: the process's cached answer, or
// the files GitHub serves read with the graph logic's one reading of them (specgraph.Judge), with
// no retired list, since the files hold no history. The spec files are the entries of the spec
// directory that specgraph.IsFile keeps, the rule spec-check reads a directory by, and a commit
// whose tree holds no spec directory holds no check. A set over the bounds of the notes package is
// a problem of the files, not a GitHub that did not answer, found from GitHub's listing before any
// file is read, as spec-check finds it (notes.ReadSet): a listing over notes.MaxFiles files or
// notes.MaxSetSize bytes in sum is one problem (notes.CheckSet), and else each listed file over
// notes.MaxFileSize is one; where none is, a file GitHub serves over it is one. A listing GitHub
// truncates, or one over the response limit Dispatch reads it within, is one problem too: a
// commit's tree never changes, so every read of it answers the same, and a write again could
// never be judged.
func (s *server) specFilesAt(ctx context.Context, reader *repositoryReader, repository, commit string) (specFiles, error) {
	s.specReads.init()
	return readCached(s.specReads.checks, repository+"@"+commit, func() (specFiles, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return specFiles{}, err
		}
		listing, err := s.deps.GitHub.Dir(ctx, token, reader.owner, reader.name, commit, specDir, specgraph.IsFile)
		var tooLarge *githubapp.ResponseTooLargeError
		switch {
		case errors.Is(err, githubapp.ErrTreeTruncated):
			return specFiles{Problems: 1, First: fmt.Sprintf("%v: GitHub truncated its listing of %s, as it does past 100,000 entries or 7 MB; a set holds at most %d files", notes.ErrSetTooLarge, specDir, notes.MaxFiles)}, nil
		case errors.As(err, &tooLarge):
			return specFiles{Problems: 1, First: fmt.Sprintf("%v: GitHub's listing of %s is over %d bytes, the most Dispatch reads of one listing; a set holds at most %d files, whose listing fits", notes.ErrSetTooLarge, specDir, tooLarge.Limit, notes.MaxFiles)}, nil
		case err != nil:
			return specFiles{}, err
		}
		var listed int64
		for _, file := range listing.Files {
			listed += file.Size
		}
		if err := notes.CheckSet(specDir, len(listing.Files), listed); err != nil {
			return specFiles{Problems: 1, First: err.Error()}, nil
		}
		var files specFiles
		for _, file := range listing.Files {
			if err := notes.CheckSize(file.Path, file.Size); err != nil {
				if files.Problems == 0 {
					files.First = err.Error()
				}
				files.Problems++
			}
		}
		if files.Problems == 0 {
			read, err := s.deps.GitHub.DirFiles(ctx, token, reader.owner, reader.name, listing)
			switch {
			case errors.Is(err, notes.ErrFileTooLarge), errors.Is(err, notes.ErrSetTooLarge):
				files = specFiles{Problems: 1, First: err.Error()}
			case err != nil:
				return specFiles{}, err
			default:
				files = judgeSpecFiles(read)
			}
		}
		return files, nil
	})
}

// judgeSpecFiles is what the route keeps of files as specgraph.Judge reads them: how many
// problems they have and the first, written as spec-check writes one, "<dir>/<file>:<line>:
// <node>: <detail>" with each value of the input in it cut (specgraph.Problem.Text), or, with
// none, every check by id.
func judgeSpecFiles(read map[string][]byte) specFiles {
	tree, problems := specgraph.Judge(read, specgraph.Options{})
	if len(problems) > 0 {
		first := problems[0]
		return specFiles{Problems: len(problems), First: fmt.Sprintf("%s/%s:%d: %s", specDir, first.Pos.File, first.Pos.Line, first.Text())}
	}
	files := specFiles{Checks: make(map[string]specCheckFacts, len(tree.Checks))}
	for _, check := range tree.Checks {
		facts := specCheckFacts{Digest: check.Digest()}
		if check.Test != nil {
			facts.Runner, facts.Selector, facts.Job = check.Test.Runner, check.Test.Selector, check.Test.Job
		}
		files.Checks[check.ID] = facts
	}
	return files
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

// jobOfCheckRun is the job and the leg that checkRun, this token's check run, ran, where the
// workflow file the job ran shows that job to be the one check names (check being the facts the
// files give the check of that id), or the refusal: 409 CHECK_NOT_THIS_JOBS saying why, or
// githubReadRefusal's for the file. That file is the run's workflow at run.JobWorkflowSHA, the
// commit of it whose jobs ran, and not at run.SHA, the commit the run tested: for a run of a
// branch that calls the default branch's file, the branch's own copy at its commit can hold a job
// the copy that ran lacks, or lack one it holds. The name is read every way readingsOf reads it.
// A reading is the job's where its part is the job's name and workflowJobs.whyNotTheJob finds
// nothing against it, or where legOf reads its part as a leg of the job and
// workflowJobs.whyNotALeg finds nothing against it, and no job of the file makes another reading
// (workflowJobs.otherReading). A name with no reading of either shape is refused before the file
// is read. unreadable is what the request's version calls a read of GitHub that did not answer
// (specCheckReadCodes).
func (s *server) jobOfCheckRun(
	ctx context.Context, reader *repositoryReader, run oauthwire.Run, checkRun githubapp.CheckRun,
	id string, check specCheckFacts, unreadable apicode.Code,
) (job, leg string, err error) {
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
		return "", "", errorf(apicode.CheckNotThisJobs,
			"check %s %s, and this token's job is %q (check run %d): a job writes results only for the checks that name it",
			id, checkNames, checkRun.Name, run.CheckRun)
	}
	jobs, err := s.specWorkflowAt(ctx, reader, run.Repository, run.JobWorkflowSHA, run.Workflow)
	if err != nil {
		return "", "", githubReadRefusal(err, fmt.Sprintf("%s of %s at %s, the workflow file the job ran", run.Workflow, run.Repository, run.JobWorkflowSHA),
			fmt.Sprintf("which says which job makes the check run %d, %q", run.CheckRun, checkRun.Name),
			apicode.WorkflowNotShown, unreadable)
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
			refusal = errorf(apicode.CheckNotThisJobs,
				"check %s names the job %q, and this token's check run %d is named %s, %s: a job writes results only for the checks that name it",
				id, check.Job, run.CheckRun, reading.of(checkRun.Name), why)
		}
	}
	return "", "", refusal
}

// calledJobSeparator is what GitHub writes between the calling job's name and the called job's in
// the name of the check run of a job of a called (reusable) workflow.
const calledJobSeparator = " / "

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
	for at := 1; at+len(calledJobSeparator) < len(name); at++ {
		if strings.HasPrefix(name[at:], calledJobSeparator) {
			readings = append(readings, checkRunReading{caller: name[:at], part: name[at+len(calledJobSeparator):]})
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
// whose own name ends in parentheses, so the shape alone makes no check run a leg: the route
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
// that name at all. The route takes a name only where one job of the file has it, so the name is
// refused where a second job has it, whatever its kind (named counts both). The name is refused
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

// specWorkflowAt is what the workflow file at path in repository at commit says of its jobs: the
// process's cached answer, or the file GitHub serves read with readWorkflowJobs. A file over
// notes.MaxFileSize, or one whose answer is over the response limit Dispatch reads a file within,
// is a problem of the file and not a GitHub that did not answer: a commit's file never changes, so
// every read of it answers the same.
func (s *server) specWorkflowAt(ctx context.Context, reader *repositoryReader, repository, commit, path string) (workflowJobs, error) {
	s.specReads.init()
	return readCached(s.specReads.workflows, repository+"@"+commit+":"+path, func() (workflowJobs, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return workflowJobs{}, err
		}
		content, err := s.deps.GitHub.File(ctx, token, reader.owner, reader.name, commit, path)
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
// when the run starts. A file that YAML cannot read into jobs is a problem of the file.
func readWorkflowJobs(content []byte) workflowJobs {
	var workflow struct {
		Jobs map[string]struct {
			Name     yaml.Node `yaml:"name"`
			Strategy struct {
				Matrix yaml.Node `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(content, &workflow); err != nil {
		return workflowJobs{Problem: fmt.Sprintf("it does not read as a workflow file: %v", err)}
	}
	var jobs workflowJobs
	for id, job := range workflow.Jobs {
		name := id
		if node := yamlValue(&job.Name); node.Kind != 0 && node.Tag != "!!null" {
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
		matrix := yamlValue(&job.Strategy.Matrix)
		if matrix.Kind == yaml.MappingNode && len(matrix.Content) > 0 ||
			matrix.Kind == yaml.ScalarNode && matrix.Tag != "!!null" && matrix.Value != "" {
			jobs.Matrix = append(jobs.Matrix, name)
		} else {
			jobs.Plain = append(jobs.Plain, name)
		}
	}
	// Sorted, so one file is held as one encoding whatever order the map gives its jobs in.
	slices.Sort(jobs.Matrix)
	slices.Sort(jobs.Plain)
	return jobs
}

// yamlValue is the node an alias names, followed to the end, or node itself where it is no alias.
func yamlValue(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

// cutObserved is what a result keeps of what a job observed: the text whole when it is
// contracts.SpecCheckObservedMax runes or fewer, else its first contracts.SpecCheckObservedStart
// runes, contracts.SpecCheckObservedCutNote and its last contracts.SpecCheckObservedEnd runes,
// that many runes in all, so the stored text keeps the test's name at its start and why it failed
// at its end, and says that the middle was cut. `dispatch result --project` cuts by the same rule
// before it sends the text.
func cutObserved(text string) string {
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

// specCheckRow is one row of spec_check_results before it is written: what the request and the
// spec files gave, and its token's run read whole (oauthwire.Run), from which the row's
// repository, commit, check run, run and attempt columns and the attestation's subject, run and
// recorder are all derived. The attestation the row stores is built from it alone
// (insertSpecCheckResult).
type specCheckRow struct {
	project, check, procedureDigest, job, leg string
	run                                       oauthwire.Run
	verdict, observed, session                string
	test                                      model.SpecCheckTest
}

// storedSpecCheckResult is one stored result as both versions read it: the row /api/v1 answers
// (model.SpecCheckResult), and the commit and the check it is of, read from the stored commit_sha
// and check_id columns, which /api/v2 carries beside it (specCheckResultV2).
type storedSpecCheckResult struct {
	model.SpecCheckResult
	Commit string
	Check  string
}

// answerV2 is the row as /api/v2 answers it: {id, seq, commit, check, kind, attestation} (R1).
func (row storedSpecCheckResult) answerV2() specCheckResultV2 {
	return specCheckResultV2{
		ID: row.ID, Seq: row.Seq, Commit: row.Commit, Check: row.Check, Kind: row.Kind, Attestation: row.Attestation,
	}
}

// insertSpecCheckResult is the one writer of spec_check_results: it appends row with the in-toto
// statement of it, whose recorded_at is the row's own (the transaction's now(), written in UTC
// with a Z so every reader decodes one instant the same way), and answers the row as the read
// answers it. Nothing updates or deletes a row.
func insertSpecCheckResult(ctx context.Context, q queryer, row specCheckRow) (storedSpecCheckResult, error) {
	run := row.run
	statement := model.SpecCheckAttestation{
		Type: inTotoStatementType,
		Subject: []model.AttestationSubject{{
			Name: "git+https://github.com/" + run.Repository, Digest: map[string]string{"gitCommit": run.SHA},
		}},
		PredicateType: specCheckResultPredicateType,
		Predicate: model.SpecCheckPredicate{
			Project: row.project, Check: row.check, ProcedureDigest: row.procedureDigest, Test: row.test,
			Verdict: row.verdict, Observed: row.observed, Job: row.job, Leg: row.leg,
			Run: model.SpecCheckRun{
				Repository: run.Repository, WorkflowRef: run.WorkflowRef, Ref: run.Ref, EventName: run.EventName,
				RunID: strconv.FormatInt(run.ID, 10), Attempt: int(run.Attempt), CheckRunID: strconv.FormatInt(run.CheckRun, 10),
				RunnerEnvironment: run.RunnerEnvironment,
			},
			// The principal is the broker's own spelling of the run's workflow (oauthwire.ResultPrincipal),
			// so the identity on a result is the one the broker authenticated.
			Recorder: model.SpecCheckRecorder{
				Session: row.session, Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow),
			},
		},
	}
	encoded, err := json.Marshal(statement)
	if err != nil {
		return storedSpecCheckResult{}, fmt.Errorf("encode a spec check result: %w", err)
	}
	var (
		result storedSpecCheckResult
		stored []byte
	)
	if err := q.QueryRow(ctx, `
		insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
			check_run_id, run_id, attempt, verdict, attestation, session)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
			jsonb_set($12::jsonb, '{predicate,recorded_at}',
				to_jsonb(to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))), $13)
		returning id::text, seq, commit_sha, check_id, attestation`,
		row.project, run.Repository, row.check, run.SHA, row.procedureDigest, row.job, row.leg,
		run.CheckRun, run.ID, run.Attempt, row.verdict, encoded, row.session,
	).Scan(&result.ID, &result.Seq, &result.Commit, &result.Check, &stored); err != nil {
		return storedSpecCheckResult{}, fmt.Errorf("insert a spec check result: %w", err)
	}
	if err := json.Unmarshal(stored, &result.Attestation); err != nil {
		return storedSpecCheckResult{}, fmt.Errorf("decode a stored spec check result: %w", err)
	}
	result.Kind = model.SpecCheckResultKindRun
	return result, nil
}

// The reads of a project's stored results at one commit, both versions': the rows of ?commit=
// ($2), of ?check= ($3) alone when it is given, newest first by record number, $4 of them from $5
// where $4 is a limit and every one of them where it is 0 (/api/v1, which pages none); and how
// many rows there are, which the /api/v2 envelope carries.
const (
	specCheckResultsRowsQuery = `
select id::text, seq, commit_sha, check_id, attestation
  from spec_check_results
 where project_key = $1 and commit_sha = $2 and ($3 = '' or check_id = $3)
 order by seq desc
 limit nullif($4::int, 0) offset $5`
	specCheckResultsCountQuery = `
select count(*)
  from spec_check_results
 where project_key = $1 and commit_sha = $2 and ($3 = '' or check_id = $3)`
)

// readSpecCheckResults is every stored result of project at commit, of check alone when it is not
// empty, newest first by record number, limit of them from offset where limit is 1 or more and
// every one of them where it is 0. It is the read both versions make, each from the query its own
// route read.
func (s *server) readSpecCheckResults(ctx context.Context, q queryer, project, commit, check string, limit, offset int) ([]storedSpecCheckResult, error) {
	rows, err := q.Query(ctx, specCheckResultsRowsQuery, project, commit, check, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("read spec check results: %w", err)
	}
	defer rows.Close()
	results := []storedSpecCheckResult{}
	for rows.Next() {
		result := storedSpecCheckResult{SpecCheckResult: model.SpecCheckResult{Kind: model.SpecCheckResultKindRun}}
		var stored []byte
		if err := rows.Scan(&result.ID, &result.Seq, &result.Commit, &result.Check, &stored); err != nil {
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

// listSpecCheckResults is GET /api/v1/projects/{key}/results: every stored result of the project
// at ?commit=, of ?check= alone when it is given, newest first by record number, read from the
// raw query. A results token never reaches it (refuseLimitedToken): it writes results and reads
// nothing.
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
	results, err := s.readSpecCheckResults(r.Context(), s.deps.Store.Pool, r.PathValue("key"), commit, check, 0, 0)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := specCheckResults{Results: make([]model.SpecCheckResult, 0, len(results))}
	for _, result := range results {
		answer.Results = append(answer.Results, result.SpecCheckResult)
	}
	WriteJSON(w, http.StatusOK, answer)
}

// listSpecCheckResultsV2 is GET /api/v2/projects/{key}/spec-check-results: the rows GET
// /api/v1/projects/{key}/results answers at ?commit=, in the envelope, paged by limit and offset
// (R1.4) and newest first by record number, as the /api/v1 read answers them. The project must
// exist (404 PROJECT_NOT_FOUND, dispatch://INFRA-2946/spec R7) and the commit is required, 40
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
	var total int
	if err := pool.QueryRow(r.Context(), specCheckResultsCountQuery, key, query.Commit, query.Check).Scan(&total); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("count spec check results: %w", err))
		return
	}
	page := []specCheckResultV2{}
	if query.Offset < total {
		results, err := s.readSpecCheckResults(r.Context(), pool, key, query.Commit, query.Check, query.Limit, query.Offset)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		page = make([]specCheckResultV2, 0, len(results))
		for _, result := range results {
			page = append(page, result.answerV2())
		}
	}
	WriteJSON(w, http.StatusOK, newPage(page, total, query.pageQuery))
}
