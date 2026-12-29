package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	specResultsProject        = "ACME"
	specResultsRepository     = "example-org/example-repo"
	specResultsCommit         = "0123456789abcdef0123456789abcdef01234567"
	specResultsOtherCommit    = "89abcdef0123456789abcdef0123456789abcdef"
	specResultsWorkflowCommit = "fedcba9876543210fedcba9876543210fedcba98"
	specResultsCheckRun       = 97
)

const (
	probeCheck         = "probe-passes"
	otherJobsCheck     = "second-probe-passes"
	matrixCheck        = "matrix-probe-passes"
	parenthesizedCheck = "parenthesized-probe-passes"
	buildCheck         = "build-probe-passes"
)

var specResultsFiles = map[string]string{
	"probe.yaml": `---
type: requirement
id: the-probe-holds
kind: behavior
text:
  - The probe test passes on each commit.
---
type: check
id: probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestP
  job: go-checks
claim: The probe test passes.
procedure_text:
  - The program runs the probe test one time.
failing_example:
  - A probe test that fails.
---
type: check
id: second-probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestQ
  job: envoy-go
claim: The second probe test passes.
procedure_text:
  - The program runs the second probe test one time.
failing_example:
  - A second probe test that fails.
---
type: check
id: matrix-probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestM
  job: m
claim: The matrix probe test passes on each leg.
procedure_text:
  - The program runs the matrix probe test on each leg.
failing_example:
  - A matrix probe test that fails on one leg.
---
type: check
id: parenthesized-probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestR
  job: foo (bar)
claim: The parenthesized probe test passes.
procedure_text:
  - The program runs the parenthesized probe test one time.
failing_example:
  - A parenthesized probe test that fails.
---
type: check
id: build-probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestB
  job: build
claim: The build probe test passes on each leg.
procedure_text:
  - The program runs the build probe test on each leg.
failing_example:
  - A build probe test that fails on one leg.
`,
}

func specPaddingFile(n, size int) (string, error) {
	term := specgraph.Term{ID: fmt.Sprintf("padding-term%04d", n), Name: "padding", Definition: "a"}
	shortest, err := term.Print()
	if err != nil || size < len(shortest) {
		return "", fmt.Errorf("a padding file of %d bytes: the shortest is %d bytes (%v)", size, len(shortest), err)
	}
	const definition = "definition:\n  - a\n"
	prefix, ok := strings.CutSuffix(shortest, definition)
	if !ok {
		return "", fmt.Errorf("the padding term's print does not end in %q", definition)
	}
	return prefix + "definition:\n  - " + strings.Repeat("a", size-len(shortest)+1) + "\n", nil
}

const specResultsWorkflowPath = ".github/workflows/ci-results.yaml"

const specResultsWorkflow = `name: ci-results
on: push
jobs:
  go-checks:
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  envoy-go:
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  m:
    strategy:
      matrix:
        leg: [a, b]
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  foo:
    name: foo (bar)
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  build:
    strategy:
      matrix:
        os: [linux, "linux (arm)"]
    runs-on: ${{ matrix.os }}
    steps:
      - run: go test ./...
`

func specCheckDigest(t *testing.T, id string) string {
	t.Helper()
	files := map[string][]byte{}
	for name, content := range specResultsFiles {
		files[name] = []byte(content)
	}
	tree, problems := specgraph.Judge(files, specgraph.Options{})
	if len(problems) > 0 {
		t.Fatalf("the graph logic refuses the fixture files: %+v", problems)
	}
	check, ok := tree.CheckByID(id)
	if !ok {
		t.Fatalf("the fixture files hold no check %s", id)
	}
	return check.Digest()
}

type specGitHub struct {
	mu             sync.Mutex
	files          map[string]map[string]string
	workflows      map[string]map[string]string
	filesStatus    int
	workflowStatus int
	truncated      bool
	padding        int
	treeReads      int
	blobReads      int
	workflowsAsked []string
}

func (g *specGitHub) serve(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"token":"ghs_fake_77","expires_at":"2099-01-01T00:00:00Z"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/check-runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.treeReads++
		if g.filesStatus != 0 {
			w.WriteHeader(g.filesStatus)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		files, ok := g.files[commit]
		if dir != ".dispatch/spec" || !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		var entries []map[string]any
		for _, name := range slices.Sorted(maps.Keys(files)) {
			entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + commit + "-" + name, "size": len(files[name])})
		}
		for i := range g.padding {
			entries = append(entries, map[string]any{"path": fmt.Sprintf("nested-%04d-%s", i, strings.Repeat("d", 200)), "mode": "040000", "type": "tree", "sha": fmt.Sprintf("%040d", i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": "tree-" + commit, "truncated": g.truncated, "tree": entries})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.blobReads++
		commit, name, _ := strings.Cut(strings.TrimPrefix(r.PathValue("sha"), "blob-"), "-")
		content, ok := g.files[commit][name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		commit, path := r.URL.Query().Get("ref"), r.PathValue("path")
		g.workflowsAsked = append(g.workflowsAsked, commit+" "+path)
		if g.workflowStatus != 0 {
			w.WriteHeader(g.workflowStatus)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		content, ok := g.workflows[commit][path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		answer := map[string]any{"type": "file", "path": path, "size": len(content), "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}
		if len(content) > 1<<20 {
			answer["encoding"], answer["content"] = "none", ""
		}
		_ = json.NewEncoder(w).Encode(answer)
	})
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

type specResultsRig struct {
	*brokerTokenRig
	github *specGitHub
	ci     *cieventstest.Writer
	caller *brokerCaller
	tokens int
}

func newSpecResultsRig(t *testing.T) *specResultsRig {
	t.Helper()
	return newSpecResultsRigOn(t, testServerOptions{})
}

func newSpecResultsRigOn(t *testing.T, serving testServerOptions) *specResultsRig {
	t.Helper()
	github := &specGitHub{
		files:     map[string]map[string]string{specResultsCommit: specResultsFiles},
		workflows: map[string]map[string]string{specResultsCommit: {specResultsWorkflowPath: specResultsWorkflow}},
	}
	pemText := fixtureAppPEM(t)
	serving.app = &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}
	serving.githubAPIBase = github.serve(t)
	rig := newBrokerTokenRigOn(t, serving)
	for _, project := range []string{specResultsProject, "OTHER"} {
		if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	if set := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+specResultsProject+"/default-repository", map[string]any{"repo": specResultsRepository}); set.Code != http.StatusOK {
		t.Fatalf("set %s's default repository to %s: status=%d body=%s", specResultsProject, specResultsRepository, set.Code, set.Body.String())
	}
	ci := cieventstest.New(t, rig.database.Pool)
	ci.Runs(specResultCheckRun(specResultsCheckRun, "go-checks", specResultsCommit))
	return &specResultsRig{brokerTokenRig: rig, github: github, ci: ci, caller: newBrokerCaller(t)}
}

func specResultCheckRun(id int64, name, headSHA string) cieventstest.Run {
	return cieventstest.Run{
		Repo: specResultsRepository, SHA: headSHA, ID: id, SuiteID: 7, Name: name, Status: "in_progress",
	}
}

func (r *specResultsRig) token(change func(*ciphertoken.Introspection)) string {
	r.tokens++
	token := fmt.Sprintf("a-results-token-%d", r.tokens)
	answer := resultsOnlyToken(r.caller.jkt, specResultsProject)
	if change != nil {
		change(&answer)
	}
	r.broker.Says(token, answer)
	return token
}

func (r *specResultsRig) post(t *testing.T, project, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.serve(r.caller.presenting(t, http.MethodPost, "/api/v1/projects/"+project+"/results", token, body))
}

func passOf(check string) map[string]any {
	return map[string]any{"commit": specResultsCommit, "check": check, "verdict": "pass", "observed": "ok  \texample.com/m/p\t0.01s"}
}

func (r *specResultsRig) getResults(t *testing.T, project, commit, check string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	path := "/api/v1/projects/" + project + "/results?commit=" + commit
	if check != "" {
		path += "&check=" + check
	}
	response := r.asPerson(t, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return path, response
}

func (r *specResultsRig) read(t *testing.T, commit, check string) []model.SpecCheckResult {
	t.Helper()
	_, response := r.getResults(t, specResultsProject, commit, check)
	return decodeBody[struct {
		Results []model.SpecCheckResult `json:"results"`
	}](t, response).Results
}

func (r *specResultsRig) stored(t *testing.T) int {
	t.Helper()
	var count int
	if err := r.database.Pool.QueryRow(context.Background(), `select count(*) from spec_check_results`).Scan(&count); err != nil {
		t.Fatalf("count spec_check_results: %v", err)
	}
	return count
}

func (r *specResultsRig) refusedWith(t *testing.T, response *httptest.ResponseRecorder, status int, code string) refusalAnswer {
	t.Helper()
	refusal := decodeBody[refusalAnswer](t, response)
	if response.Code != status || refusal.Code != code {
		t.Fatalf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	if held := r.stored(t); held != 0 {
		t.Fatalf("the refused write left %d results, want none", held)
	}
	return refusal
}

func stored201(t *testing.T, response *httptest.ResponseRecorder) model.SpecCheckResult {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	return decodeBody[model.SpecCheckResult](t, response)
}

func TestTheSpecFileRouteTakesTheCheckRunFromDispatchsRecord(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	rig.github.workflows = map[string]map[string]string{
		specResultsWorkflowCommit: {specResultsWorkflowPath: specResultsWorkflow},
	}
	const checkRunID = 98
	token := rig.token(func(answer *ciphertoken.Introspection) {
		answer.CI.CheckRunID = "98"
		answer.CI.JobWorkflowSHA = specResultsWorkflowCommit
	})
	body := passOf(probeCheck)
	submit := func() *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPost, "/api/v1/projects/"+specResultsProject+"/results", token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, "same-spec-result")
		return rig.serve(request)
	}

	rig.refusedWith(t, submit(), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	at := time.Now()
	failedRead := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: specResultsRepository, ObjectID: checkRunID,
		Need: "1", HeadSHA: specResultsCommit, Reason: contracts.RepairOverdue,
		BoundaryEpoch: at.UnixMicro(), ReadAt: at, Status: http.StatusServiceUnavailable, Phase: contracts.RepairPhaseObject,
	})
	record, err := json.Marshal(failedRead)
	if err != nil {
		t.Fatal(err)
	}
	cieventstest.Apply(t, rig.database.Pool, cievents.Raw{
		Subject: failedRead.Topic, Data: record, StreamEpoch: at.UnixMicro(), StreamSeq: 1, PublishedAt: at,
	})
	var stub bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select stub from ci_check_runs where check_run_id = $1`, checkRunID).Scan(&stub); err != nil || !stub {
		t.Fatalf("the failed repair left stub=%t, err=%v for check run %d", stub, err, checkRunID)
	}
	rig.refusedWith(t, submit(), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	nameless := specResultCheckRun(checkRunID+1, "", specResultsCommit)
	rig.ci.Runs(nameless)
	namelessToken := rig.token(func(answer *ciphertoken.Introspection) {
		answer.CI.CheckRunID = strconv.FormatInt(nameless.ID, 10)
	})
	rig.refusedWith(t, rig.post(t, specResultsProject, namelessToken, body), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	other := specResultCheckRun(checkRunID+2, "go-checks", specResultsCommit)
	other.Repo = "other-org/other-repo"
	rig.ci.Runs(other)
	otherToken := rig.token(func(answer *ciphertoken.Introspection) {
		answer.CI.CheckRunID = strconv.FormatInt(other.ID, 10)
	})
	rig.refusedWith(t, rig.post(t, specResultsProject, otherToken, body), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	rig.ci.Runs(specResultCheckRun(checkRunID, "go-checks", specResultsCommit))
	written := stored201(t, submit())
	if p := written.Attestation.Predicate; p.Run.CheckRunID != "98" || p.Job != "go-checks" || p.Check != probeCheck {
		t.Fatalf("stored result is for check run %q, job %q and check %q", p.Run.CheckRunID, p.Job, p.Check)
	}
	if held := rig.read(t, specResultsCommit, ""); len(held) != 1 || held[0].ID != written.ID {
		t.Fatalf("stored results are %+v, want the one result from the retry", held)
	}
	rig.github.mu.Lock()
	treeReads, blobReads := rig.github.treeReads, rig.github.blobReads
	rig.github.mu.Unlock()
	if treeReads == 0 || blobReads == 0 {
		t.Fatalf("GitHub spec reads: %d trees and %d blobs, want both at the token's commit", treeReads, blobReads)
	}
	if asked, want := rig.workflowsAsked(), []string{specResultsWorkflowCommit + " " + specResultsWorkflowPath}; !slices.Equal(asked, want) {
		t.Fatalf("GitHub was asked for workflows %q, want %q", asked, want)
	}
}

func TestOnlyTheNamedJobOrLegWritesASpecCheck(t *testing.T) {
	t.Parallel()
	const otherWorkflow = ".github/workflows/other.yaml"
	for _, row := range []struct {
		label, runName, workflow, check, wantJob, wantLeg string
		id                                                int64
	}{
		{label: "sibling job", runName: "envoy-go", workflow: specResultsWorkflowPath, check: probeCheck, id: 101},
		{label: "leg of a job that does not run the check", runName: "m (b)", workflow: specResultsWorkflowPath, check: probeCheck, id: 102},
		{label: "run of a workflow without the named matrix job", runName: "m (a)", workflow: otherWorkflow, check: matrixCheck, id: 103},
		{label: "named job", runName: "go-checks", workflow: specResultsWorkflowPath, check: probeCheck, id: 104, wantJob: "go-checks"},
		{label: "leg of the named matrix job", runName: "m (a)", workflow: specResultsWorkflowPath, check: matrixCheck, id: 105, wantJob: "m", wantLeg: "a"},
	} {
		t.Run(row.label, func(t *testing.T) {
			rig := newSpecResultsRig(t)
			rig.github.workflows[specResultsCommit][otherWorkflow] = "jobs:\n" + job("other", "    name: m (a)\n")
			rig.ci.Runs(specResultCheckRun(row.id, row.runName, specResultsCommit))
			token := rig.token(func(answer *ciphertoken.Introspection) {
				workflow := specResultsRepository + "/" + row.workflow
				answer.Session = "ci-results:" + workflow
				answer.CI.WorkflowRef = workflow + "@" + answer.CI.Ref
				answer.CI.CheckRunID = strconv.FormatInt(row.id, 10)
			})
			response := rig.post(t, specResultsProject, token, passOf(row.check))
			if row.wantJob == "" {
				rig.refusedWith(t, response, http.StatusConflict, "CHECK_NOT_THIS_JOBS")
				return
			}
			result := stored201(t, response)
			if p := result.Attestation.Predicate; p.Check != row.check || p.Job != row.wantJob || p.Leg != row.wantLeg {
				t.Fatalf("stored result is for check %q, job %q and leg %q, want %q, %q and %q", p.Check, p.Job, p.Leg, row.check, row.wantJob, row.wantLeg)
			}
			if held := rig.stored(t); held != 1 {
				t.Fatalf("stored %d results, want one", held)
			}
		})
	}
}

func TestAJobsResultIsStoredAsAnAttestationOfItsRun(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	result := stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)))

	statement := result.Attestation
	if statement.Type != "https://in-toto.io/Statement/v1" ||
		statement.PredicateType != "https://github.com/cybermonklabs/legion/attestations/spec-check-result/v1" {
		t.Fatalf("the statement is %q of %q, want an in-toto Statement v1 of a spec check result", statement.Type, statement.PredicateType)
	}
	if len(statement.Subject) != 1 || statement.Subject[0].Name != "git+https://github.com/"+specResultsRepository ||
		statement.Subject[0].Digest["gitCommit"] != specResultsCommit {
		t.Fatalf("the subject is %+v, want the repository at the token's commit", statement.Subject)
	}
	predicate := statement.Predicate
	want := model.SpecCheckPredicate{
		Project: specResultsProject, Check: probeCheck, ProcedureDigest: specCheckDigest(t, probeCheck),
		Test:    model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
		Verdict: "pass", Observed: "ok  \texample.com/m/p\t0.01s", Job: "go-checks", Leg: "",
		Run: model.SpecCheckRun{
			Repository: specResultsRepository, WorkflowRef: specResultsRepository + "/.github/workflows/ci-results.yaml@refs/heads/topic",
			Ref: "refs/heads/topic", EventName: "push", RunID: "7", Attempt: 1, CheckRunID: "97", RunnerEnvironment: "github-hosted",
		},
		Recorder: model.SpecCheckRecorder{
			Session:   "ci-results:" + specResultsRepository + "/.github/workflows/ci-results.yaml",
			Principal: "workflow-results:" + specResultsRepository + "/.github/workflows/ci-results.yaml",
		},
		RecordedAt: predicate.RecordedAt,
	}
	if predicate != want || predicate.RecordedAt.IsZero() {
		t.Fatalf("the predicate is\n%+v\nwant\n%+v", predicate, want)
	}
	if result.Kind != "run" || result.Seq <= 0 || result.ID == "" {
		t.Fatalf("the row is kind %q, seq %d, id %q, want a run with Dispatch's record number and an id", result.Kind, result.Seq, result.ID)
	}
	read := rig.read(t, specResultsCommit, probeCheck)
	if len(read) != 1 || read[0].ID != result.ID || read[0].Seq != result.Seq || read[0].Attestation.Predicate != predicate {
		t.Fatalf("the read answered %+v, want the one row the write answered", read)
	}
}

func TestAResultNamesItsRunAndNoPerson(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	person := resultsOnlyToken(rig.caller.jkt, specResultsProject).Person
	written := rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck))
	result := stored201(t, written)
	read := rig.asPerson(t, http.MethodGet, "/api/v1/projects/"+specResultsProject+"/results?commit="+specResultsCommit, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("the read: status=%d body=%s", read.Code, read.Body.String())
	}
	for _, text := range []struct{ what, text string }{
		{"the write's answer", written.Body.String()},
		{"the stored row", storedRow(t, rig, result.ID)},
		{"the read's answer", read.Body.String()},
	} {
		if strings.Contains(text.text, person) {
			t.Errorf("%s names the result entry's person %s: %s", text.what, person, text.text)
		}
	}
}

func TestTheRecorderIsThePrincipalTheBrokerAuthenticated(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, path, ref string }{
		{"a plain path on a plain branch", ".github/workflows/ci-results.yaml", "refs/heads/topic"},
		{"a workflow file whose name holds an @", ".github/workflows/ci@probe.yaml", "refs/heads/topic"},
		{"a branch whose name holds an @", ".github/workflows/ci-results.yaml", "refs/heads/legion/a@b"},
		{"both at one time", ".github/workflows/ci@probe.yaml", "refs/heads/legion/a@b"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			rig.github.workflows[specResultsCommit][row.path] = specResultsWorkflow
			workflow := specResultsRepository + "/" + row.path
			token := rig.token(func(answer *ciphertoken.Introspection) {
				answer.Session = "ci-results:" + workflow
				answer.CI.WorkflowRef, answer.CI.Ref = workflow+"@"+row.ref, row.ref
			})
			result := stored201(t, rig.post(t, specResultsProject, token, passOf(probeCheck)))
			want := model.SpecCheckRecorder{Session: "ci-results:" + workflow, Principal: "workflow-results:" + workflow}
			if got := result.Attestation.Predicate.Recorder; got != want {
				t.Fatalf("the recorder is %+v, want %+v", got, want)
			}
			if read := rig.read(t, specResultsCommit, probeCheck); len(read) != 1 || read[0].Attestation.Predicate.Recorder != want {
				t.Fatalf("the read answered %+v, want the one row with the recorder %+v", read, want)
			}
		})
	}
}

func seedHistoricalRunRead(t *testing.T, ctx context.Context, tx pgx.Tx, read specresults.RunRead, outcome, code, words string, count int) {
	t.Helper()
	if _, err := tx.Exec(ctx, `
		insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha,
			outcome, reason_code, reason, results)
		values ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, ''), nullif($10, ''), $11)`,
		strings.ToLower(read.Repository), read.RunID, read.Attempt, read.Project, read.WorkflowPath,
		read.Event, read.HeadSHA, outcome, code, words, count,
	); err != nil {
		t.Fatalf("seed historical read for run %d attempt %d: %v", read.RunID, read.Attempt, err)
	}
}

func seedHistoricalSpecResult(t *testing.T, ctx context.Context, tx pgx.Tx, read specresults.RunRead, row specresults.Row) model.SpecCheckResult {
	t.Helper()
	seedHistoricalRunRead(t, ctx, tx, read, "recorded", "", "", 1)
	row.Recorder = model.SpecCheckRecorder{
		Session: "dispatch:ci-results-read", Principal: "workflow-results:" + row.Run.Repository + "/" + row.Run.Workflow,
		Read: model.SpecCheckRead{
			Repository: strings.ToLower(read.Repository), RunID: strconv.FormatInt(read.RunID, 10), Attempt: int(read.Attempt),
		},
	}
	result, err := specresults.Insert(ctx, tx, row)
	if err != nil {
		t.Fatalf("seed a result of run %d attempt %d: %v", read.RunID, read.Attempt, err)
	}
	return result
}

func TestAResultDispatchsReadWroteIsReadWithItsRecorder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newSpecResultsRig(t)
	token := stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)))
	workflow := ".github/workflows/ci-results.yaml"
	read := specresults.RunRead{
		RunKey:  specresults.RunKey{Repository: specResultsRepository, RunID: 8, Attempt: 1},
		Project: specResultsProject, WorkflowPath: ".github/workflows/ci-results-push.yaml", Event: "push", HeadSHA: specResultsCommit,
	}
	row := specresults.Row{
		Project: specResultsProject, Check: probeCheck, ProcedureDigest: specCheckDigest(t, probeCheck), Job: "go-checks",
		Run: oauthwire.Run{
			Repository: specResultsRepository, WorkflowRef: specResultsRepository + "/" + workflow + "@refs/heads/main",
			Ref: "refs/heads/topic", SHA: specResultsCommit, JobWorkflowSHA: specResultsWorkflowCommit, EventName: "push",
			RunnerEnvironment: "github-hosted", Workflow: workflow, ID: 8, Attempt: 1, CheckRun: 98,
		},
		Verdict: "pass", Test: model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
	}
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	written := seedHistoricalSpecResult(t, ctx, tx, read, row)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	byRead := model.SpecCheckRecorder{
		Session: "dispatch:ci-results-read", Principal: "workflow-results:" + specResultsRepository + "/" + workflow,
		Read: model.SpecCheckRead{Repository: specResultsRepository, RunID: "8", Attempt: 1},
	}
	byToken := model.SpecCheckRecorder{
		Session:   "ci-results:" + specResultsRepository + "/" + workflow,
		Principal: "workflow-results:" + specResultsRepository + "/" + workflow,
	}
	results := rig.read(t, specResultsCommit, probeCheck)
	if len(results) != 2 || results[0].ID != written.ID || results[0].Attestation.Predicate.Recorder != byRead ||
		results[1].ID != token.ID || results[1].Attestation.Predicate.Recorder != byToken {
		t.Fatalf("the read answered %+v, want the read's result with recorder %+v, then the token's with %+v", results, byRead, byToken)
	}
	if tokens := storedRow(t, rig, token.ID); strings.Contains(tokens, `"read"`) {
		t.Fatalf("the token's stored row names a read: %s", tokens)
	}

	response := rig.asPerson(t, http.MethodGet, "/api/v1/projects/"+specResultsProject+"/results?commit="+specResultsCommit, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("the read: status=%d body=%s", response.Code, response.Body.String())
	}
	type knownRecorder struct {
		Session   string `json:"session"`
		Principal string `json:"principal"`
	}
	known := decodeBody[struct {
		Results []struct {
			Attestation struct {
				Predicate struct {
					Recorder knownRecorder `json:"recorder"`
				} `json:"predicate"`
			} `json:"attestation"`
		} `json:"results"`
	}](t, response).Results
	if len(known) != 2 || known[0].Attestation.Predicate.Recorder != (knownRecorder{byRead.Session, byRead.Principal}) ||
		known[1].Attestation.Predicate.Recorder != (knownRecorder{byToken.Session, byToken.Principal}) {
		t.Fatalf("a reader of the session and principal alone reads %+v, want each result's own two", known)
	}
}

func TestAnotherCommitIsRefusedNamingBoth(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	body := passOf(probeCheck)
	body["commit"] = specResultsOtherCommit
	rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), body), http.StatusForbidden, "COMMIT_NOT_THE_RUNS")
}

func TestAnIdentityFieldInTheBodyIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	for _, field := range []string{"actor", "job", "leg", "attempt", "role", "session", "repository", "run_id", "check_run_id", "procedure_digest", "subject"} {
		t.Run(field, func(t *testing.T) {
			body := passOf(probeCheck)
			body[field] = "chosen-by-the-caller"
			rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), body), http.StatusBadRequest, "RESULT_INPUT")
		})
	}
}

func TestACheckTheFilesDoNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), passOf("no-such-check")), http.StatusConflict, "CHECK_NOT_IN_FILES")
}

func TestSpecFilesTheGraphLogicRefusesAreRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, file, content string
	}{
		{
			name: "a statement no check serves, in another file", file: "broken.yaml",
			content: "---\ntype: requirement\nid: broken\nkind: behavior\ntext:\n  - No check serves this statement.\n",
		},
		{
			name: "a check without its failing example", file: "probe.yaml",
			content: strings.Replace(specResultsFiles["probe.yaml"], "failing_example:\n  - A probe test that fails.\n", "", 1),
		},
		{name: "a spec file that holds a NUL byte", file: "nul.yaml", content: "# A heading\n\x00\n"},
		{name: "a spec file over the size bound", file: "big.yaml", content: strings.Repeat("\n", notes.MaxFileSize+1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			files := maps.Clone(specResultsFiles)
			files[row.file] = row.content
			rig.github.files[specResultsCommit] = files
			rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)), http.StatusConflict, "SPEC_FILES_REFUSED")
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEachFileOverTheBoundIsAProblem(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	files := maps.Clone(specResultsFiles)
	files["big-b.yaml"] = strings.Repeat("\n", notes.MaxFileSize+2)
	files["big-a.yaml"] = strings.Repeat("\n", notes.MaxFileSize+1)
	rig.github.files[specResultsCommit] = files
	refusal := rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)), http.StatusConflict, "SPEC_FILES_REFUSED")
	const want = "have 2 problems, so they hold no check to write a result for. The first: file too large: .dispatch/spec/big-a.yaml is 1048577 bytes (limit 1048576)"
	if !strings.Contains(refusal.Error, want) {
		t.Fatalf("the refusal %q does not say %q", refusal.Error, want)
	}
}

func TestASpecDirectoryOverASetBoundIsRefusedBeforeAnyFileIsRead(t *testing.T) {
	t.Parallel()
	type paddingKey struct{ n, size int }
	var mu sync.Mutex
	prints := map[paddingKey]func() (string, error){}
	paddingFile := func(t *testing.T, n, size int) string {
		t.Helper()
		mu.Lock()
		printOnce, ok := prints[paddingKey{n, size}]
		if !ok {
			printOnce = sync.OnceValues(func() (string, error) { return specPaddingFile(n, size) })
			prints[paddingKey{n, size}] = printOnce
		}
		mu.Unlock()
		file, err := printOnce()
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	padded := func(t *testing.T, count int) map[string]string {
		files := maps.Clone(specResultsFiles)
		for i := 0; len(files) < count; i++ {
			files[fmt.Sprintf("n%04d.yaml", i)] = paddingFile(t, i, 100)
		}
		return files
	}
	summing := func(t *testing.T, total int) map[string]string {
		files := maps.Clone(specResultsFiles)
		left := total - len(files["probe.yaml"])
		for i := 0; left > 0; i++ {
			size := min(left, notes.MaxFileSize)
			files[fmt.Sprintf("padding-%02d.yaml", i)] = paddingFile(t, i, size)
			left -= size
		}
		return files
	}
	for _, row := range []struct {
		name  string
		files func(*testing.T) map[string]string
	}{
		{name: "one file over MaxFiles", files: func(t *testing.T) map[string]string { return padded(t, notes.MaxFiles+1) }},
		{name: "one byte over MaxSetSize", files: func(t *testing.T) map[string]string { return summing(t, notes.MaxSetSize+1) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			rig.github.files[specResultsCommit] = row.files(t)
			rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)), http.StatusConflict, "SPEC_FILES_REFUSED")
			rig.github.mu.Lock()
			defer rig.github.mu.Unlock()
			if rig.github.blobReads != 0 {
				t.Errorf("GitHub was asked for %d files, want none: the listing refuses the set", rig.github.blobReads)
			}
		})
	}
	for _, row := range []struct {
		name  string
		files func(*testing.T) map[string]string
	}{
		{name: "MaxFiles files", files: func(t *testing.T) map[string]string { return padded(t, notes.MaxFiles) }},
		{name: "files summing MaxSetSize", files: func(t *testing.T) map[string]string { return summing(t, notes.MaxSetSize) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			rig.github.files[specResultsCommit] = row.files(t)
			stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)))
		})
	}
}

func TestASpecDirectoryGitHubCannotListWholeIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setUp func(*specGitHub)
	}{
		{name: "a truncated listing", setUp: func(g *specGitHub) { g.truncated = true }},
		{name: "a listing over 1 MiB", setUp: func(g *specGitHub) { g.padding = 4000 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			row.setUp(rig.github)
			for range 2 {
				rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)), http.StatusConflict, "SPEC_FILES_REFUSED")
			}
			rig.github.mu.Lock()
			defer rig.github.mu.Unlock()
			if rig.github.blobReads != 0 {
				t.Errorf("GitHub was asked for %d files, want none", rig.github.blobReads)
			}
		})
	}
}

func TestACheckOfAnotherJobIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), passOf(otherJobsCheck)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
}

func (r *specResultsRig) checkRunNamed(id int64, name string) string {
	r.ci.Runs(specResultCheckRun(id, name, specResultsCommit))
	return r.token(func(answer *ciphertoken.Introspection) { answer.CI.CheckRunID = fmt.Sprint(id) })
}

func (r *specResultsRig) workflowsAsked() []string {
	r.github.mu.Lock()
	defer r.github.mu.Unlock()
	return slices.Clone(r.github.workflowsAsked)
}

func TestAJobWhoseNameEndsInParenthesesWritesItsOwnCheck(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	result := stored201(t, rig.post(t, specResultsProject, rig.checkRunNamed(31, "foo (bar)"), passOf(parenthesizedCheck)))
	if p := result.Attestation.Predicate; p.Job != "foo (bar)" || p.Leg != "" {
		t.Fatalf("the result is of job %q, leg %q; want the job %q and no leg", p.Job, p.Leg, "foo (bar)")
	}
	if asked, want := rig.workflowsAsked(), []string{specResultsCommit + " " + specResultsWorkflowPath}; !slices.Equal(asked, want) {
		t.Fatalf("GitHub was asked for the workflow files %q, want %q, once", asked, want)
	}
}

func TestAnExactNameThatALegOfAMatrixJobMakesSaysNoJob(t *testing.T) {
	t.Parallel()
	const check = "unit-probe-passes"
	files := maps.Clone(specResultsFiles)
	files["probe.yaml"] += "---\ntype: check\nid: " + check + "\nserves: the-probe-holds\nsubject: code\nprocedure: program\n" +
		"test:\n  runner: go\n  selector: example.com/m/p TestU\n  job: test (unit)\n" +
		"claim: The unit probe test passes.\nprocedure_text:\n  - The program runs the unit probe test one time.\n" +
		"failing_example:\n  - A unit probe test that fails.\n"
	workflow := func(matrixJob string) string {
		return "jobs:\n" +
			job(matrixJob, "    strategy:\n      matrix:\n        suite: [unit]\n") +
			job("other", "    name: test (unit)\n")
	}
	rigWith := func(t *testing.T, matrixJob string) *specResultsRig {
		rig := newSpecResultsRig(t)
		rig.github.files[specResultsCommit] = files
		rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = workflow(matrixJob)
		return rig
	}
	t.Run("a matrix job test beside the plain job test (unit)", func(t *testing.T) {
		t.Parallel()
		rig := rigWith(t, "test")
		rig.refusedWith(t, rig.post(t, specResultsProject, rig.checkRunNamed(71, "test (unit)"), passOf(check)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
	})
	t.Run("the control: the matrix job named tests", func(t *testing.T) {
		t.Parallel()
		rig := rigWith(t, "tests")
		result := stored201(t, rig.post(t, specResultsProject, rig.checkRunNamed(71, "test (unit)"), passOf(check)))
		if p := result.Attestation.Predicate; p.Job != "test (unit)" || p.Leg != "" {
			t.Fatalf("the result is of job %q, leg %q; want the job %q and no leg", p.Job, p.Leg, "test (unit)")
		}
	})
}

func TestALegOfAMatrixJobWritesItsJobsCheck(t *testing.T) {
	t.Parallel()
	t.Run("a matrix of values", func(t *testing.T) {
		t.Parallel()
		rig := newSpecResultsRig(t)
		for i, leg := range []string{"linux", "linux (arm)"} {
			result := stored201(t, rig.post(t, specResultsProject, rig.checkRunNamed(int64(41+i), "build ("+leg+")"), passOf(buildCheck)))
			if p := result.Attestation.Predicate; p.Job != "build" || p.Leg != leg {
				t.Fatalf("the result is of job %q, leg %q; want the job build and the leg %q", p.Job, p.Leg, leg)
			}
		}
		if asked, want := rig.workflowsAsked(), []string{specResultsCommit + " " + specResultsWorkflowPath}; !slices.Equal(asked, want) {
			t.Fatalf("GitHub was asked for the workflow files %q, want %q, once", asked, want)
		}
	})
	t.Run("a matrix written as an expression", func(t *testing.T) {
		t.Parallel()
		rig := newSpecResultsRig(t)
		rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = "jobs:\n" + job("build", "    strategy:\n      matrix: ${{ fromJSON(needs.setup.outputs.legs) }}\n")
		result := stored201(t, rig.post(t, specResultsProject, rig.checkRunNamed(41, "build (linux)"), passOf(buildCheck)))
		if p := result.Attestation.Predicate; p.Job != "build" || p.Leg != "linux" {
			t.Fatalf("the result is of job %q, leg %q; want the job build and the leg linux", p.Job, p.Leg)
		}
	})
}

func job(id, body string) string {
	return "  " + id + ":\n" + body + "    runs-on: ubuntu-latest\n    steps:\n      - run: go test ./...\n"
}

const linuxMatrix = "    strategy:\n      matrix:\n        os: [linux]\n"

func TestANameThatOnlyStartsWithAJobsNameIsNoLegOfIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, workflow string
	}{
		{name: "the job build has no matrix", workflow: "jobs:\n" + job("build", "")},
		{name: "the job build has an empty matrix", workflow: "jobs:\n" + job("build", "    strategy:\n      matrix: {}\n")},
		{name: "no job is named build", workflow: "jobs:\n" + job("test", linuxMatrix)},
		{name: "the job's name is an expression", workflow: "jobs:\n" + job("build", "    name: ${{ 'build' }}\n"+linuxMatrix)},
		{name: "a job named build (linux) with no matrix beside the matrix job build", workflow: "jobs:\n" + job("build", linuxMatrix) + job("other", "    name: build (linux)\n")},
		{
			name:     "a workflow file over the size bound",
			workflow: "jobs:\n" + job("build", linuxMatrix) + strings.Repeat("#", notes.MaxFileSize+1-len("jobs:\n"+job("build", linuxMatrix))),
		},
		{name: "a file that does not read as a workflow file", workflow: "jobs: [\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = row.workflow
			rig.refusedWith(t, rig.post(t, specResultsProject, rig.checkRunNamed(51, "build (linux)"), passOf(buildCheck)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
		})
	}
}

func TestALegNameThatAnotherMatrixJobCanMakeSaysNoLeg(t *testing.T) {
	t.Parallel()
	build := job("build", linuxMatrix)
	for _, row := range []struct {
		name, workflow, checkRun string
	}{
		{
			name:     "the matrix job build (linux) beside the matrix job build",
			workflow: "jobs:\n" + build + job("other", "    name: build (linux)\n    strategy:\n      matrix:\n        arch: [x64]\n"),
			checkRun: "build (linux) (x64)",
		},
		{
			name:     "a second matrix job named build",
			workflow: "jobs:\n" + build + job("other", "    name: build\n    strategy:\n      matrix:\n        arch: [x64]\n"),
			checkRun: "build (linux)",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = row.workflow
			rig.refusedWith(t, rig.post(t, specResultsProject, rig.checkRunNamed(61, row.checkRun), passOf(buildCheck)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
		})
	}
	t.Run("the control: build is the one matrix job that can make the name", func(t *testing.T) {
		t.Parallel()
		rig := newSpecResultsRig(t)
		rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = "jobs:\n" + build + job("other", "    name: test\n    strategy:\n      matrix:\n        arch: [x64]\n")
		result := stored201(t, rig.post(t, specResultsProject, rig.checkRunNamed(61, "build (linux) (x64)"), passOf(buildCheck)))
		if p := result.Attestation.Predicate; p.Job != "build" || p.Leg != "linux) (x64" {
			t.Fatalf("the result is of job %q, leg %q; want the job build and the leg %q", p.Job, p.Leg, "linux) (x64")
		}
	})
}

func TestTheWorkflowFileReadIsTheOneTheJobRan(t *testing.T) {
	t.Parallel()
	rigOf := func(t *testing.T) *specResultsRig {
		rig := newSpecResultsRig(t)
		rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = "jobs:\n" + job("envoy-go", "")
		rig.github.workflows[specResultsWorkflowCommit] = map[string]string{specResultsWorkflowPath: "jobs:\n" + job("go-checks", "")}
		return rig
	}
	ranThere := func(answer *ciphertoken.Introspection) { answer.CI.JobWorkflowSHA = specResultsWorkflowCommit }
	t.Run("a job of the copy that ran", func(t *testing.T) {
		t.Parallel()
		rig := rigOf(t)
		result := stored201(t, rig.post(t, specResultsProject, rig.token(ranThere), passOf(probeCheck)))
		if p := result.Attestation.Predicate; p.Job != "go-checks" || p.Leg != "" {
			t.Fatalf("the result is of job %q, leg %q; want the job go-checks and no leg", p.Job, p.Leg)
		}
		if asked, want := rig.workflowsAsked(), []string{specResultsWorkflowCommit + " " + specResultsWorkflowPath}; !slices.Equal(asked, want) {
			t.Fatalf("GitHub was asked for the workflow files %q, want %q, once", asked, want)
		}
	})
	t.Run("a job of the run's commit's copy alone", func(t *testing.T) {
		t.Parallel()
		rig := rigOf(t)
		rig.ci.Runs(specResultCheckRun(98, "envoy-go", specResultsCommit))
		token := rig.token(func(answer *ciphertoken.Introspection) {
			ranThere(answer)
			answer.CI.CheckRunID = "98"
		})
		refusal := rig.refusedWith(t, rig.post(t, specResultsProject, token, passOf(otherJobsCheck)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
		if says := "no job with no matrix in " + specResultsWorkflowPath + " at " + specResultsWorkflowCommit + ` is named "envoy-go"`; !strings.Contains(refusal.Error, says) {
			t.Fatalf("the refusal %q does not say %q", refusal.Error, says)
		}
	})
}

func TestAJobOfACalledWorkflowWritesItsCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, checkRun, workflow, check, job, leg string
	}{
		{name: "a job", checkRun: "push / go-checks", check: probeCheck, job: "go-checks"},
		{name: "a job called by a leg of a matrix job", checkRun: "push (linux) / go-checks", check: probeCheck, job: "go-checks"},
		{name: `a job called by a job whose name holds " / "`, checkRun: "ci / push / go-checks", check: probeCheck, job: "go-checks"},
		{
			name:     "a leg of a matrix job",
			checkRun: "push / go-checks (1.25)",
			workflow: "jobs:\n" + job("go-checks", "    strategy:\n      matrix:\n        go: ['1.25']\n"),
			check:    probeCheck, job: "go-checks", leg: "1.25",
		},
		{name: `a leg whose matrix value holds " / "`, checkRun: "push / build (linux / arm64)", check: buildCheck, job: "build", leg: "linux / arm64"},
		{name: `a leg whose matrix value holds " / ", of a job that was not called`, checkRun: "build (linux / arm64)", check: buildCheck, job: "build", leg: "linux / arm64"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			if row.workflow != "" {
				rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = row.workflow
			}
			result := stored201(t, rig.post(t, specResultsProject, rig.checkRunNamed(81, row.checkRun), passOf(row.check)))
			if p := result.Attestation.Predicate; p.Job != row.job || p.Leg != row.leg {
				t.Fatalf("the result is of job %q, leg %q; want the job %q and the leg %q", p.Job, p.Leg, row.job, row.leg)
			}
		})
	}
}

func TestANameThatReadsAsTwoCheckRunsSaysNoJob(t *testing.T) {
	t.Parallel()
	plain := "jobs:\n" + job("go-checks", "")
	slashed := plain + job("other", "    name: a / go-checks\n")
	for _, row := range []struct {
		name, workflow, checkRun, check string
	}{
		{name: `a job named "a / go-checks"`, workflow: slashed, checkRun: "p / a / go-checks", check: probeCheck},
		{name: `a matrix job build, whose leg can hold " / "`, workflow: specResultsWorkflow, checkRun: "caller / build (x / m (q)", check: matrixCheck},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = row.workflow
			rig.refusedWith(t, rig.post(t, specResultsProject, rig.checkRunNamed(91, row.checkRun), passOf(row.check)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
		})
	}
	for _, row := range []struct{ name, workflow, checkRun, check, job, leg string }{
		{name: `the control: no job named "a / go-checks"`, workflow: plain, checkRun: "p / a / go-checks", check: probeCheck, job: "go-checks"},
		{name: `the control: a name with no " / "`, workflow: slashed, checkRun: "go-checks", check: probeCheck, job: "go-checks"},
		{name: "the control: no matrix job build", workflow: "jobs:\n" + job("m", linuxMatrix), checkRun: "caller / build (x / m (q)", check: matrixCheck, job: "m", leg: "q"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			rig.github.workflows[specResultsCommit][specResultsWorkflowPath] = row.workflow
			result := stored201(t, rig.post(t, specResultsProject, rig.checkRunNamed(91, row.checkRun), passOf(row.check)))
			if p := result.Attestation.Predicate; p.Job != row.job || p.Leg != row.leg {
				t.Fatalf("the result is of job %q, leg %q; want the job %q and the leg %q", p.Job, p.Leg, row.job, row.leg)
			}
		})
	}
}

func TestACheckRunOfAnotherCommitIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	rig.ci.Runs(specResultCheckRun(98, "go-checks", specResultsOtherCommit))
	token := rig.token(func(answer *ciphertoken.Introspection) { answer.CI.CheckRunID = "98" })
	rig.refusedWith(t, rig.post(t, specResultsProject, token, passOf(probeCheck)), http.StatusForbidden, "CHECK_RUN_NOT_THE_RUNS")
}

func TestAForgedAccessTokenIsRefusedAtTheRoute(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	rig.refusedWith(t, rig.post(t, specResultsProject, "a-token-the-broker-never-issued", passOf(probeCheck)), http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
}

func TestOnlyAResultsTokenWritesTheRoute(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	named := liveNamedToken(rig.caller.jkt)
	named.Projects = []string{specResultsProject}
	const session = "a-session-token-of-the-project"
	rig.broker.Says(session, named)
	rig.refusedWith(t, rig.post(t, specResultsProject, session, passOf(probeCheck)), http.StatusForbidden, "RESULTS_SCOPE_REQUIRED")
	rig.refusedWith(t, rig.asPerson(t, http.MethodPost, "/api/v1/projects/"+specResultsProject+"/results", passOf(probeCheck)), http.StatusForbidden, "RESULTS_SCOPE_REQUIRED")

	for name, caller := range map[string]resolvedCaller{
		"the shared token":     {actor: model.Actor{Credential: scopelessCredential}},
		"no credential at all": {actor: model.Actor{Kind: "session", ID: "s-1"}},
		"a credential that names a run and is no results token": {actor: model.Actor{Owner: new("alice@example.com"),
			Credential: &model.Credential{CI: &oauthwire.Run{Repository: "example-org/example-repo", CheckRun: 1}}}},
	} {
		request := brokerRequest(t, http.MethodPost, "/api/v1/projects/"+specResultsProject+"/results", passOf(probeCheck), "", "")
		request.SetPathValue("key", specResultsProject)
		request = request.WithContext(context.WithValue(request.Context(), admittedCallerKey{}, caller))
		response := httptest.NewRecorder()
		withAPIVersion(apiV1, rig.served.recordSpecCheckResult)(response, request)
		rig.refusedWith(t, response, http.StatusForbidden, "RESULTS_SCOPE_REQUIRED")
		t.Logf("the handler refused %s: %d %s", name, response.Code, strings.TrimSpace(response.Body.String()))
	}
}

func TestAProjectNotTheTokensIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("a public project", func(t *testing.T) {
		t.Parallel()
		rig := newSpecResultsRig(t)
		rig.refusedWith(t, rig.post(t, "OTHER", rig.token(nil), passOf(probeCheck)), http.StatusForbidden, apicode.ProjectScope.Name())
	})
	t.Run("a public project whose default repository is the run's", func(t *testing.T) {
		t.Parallel()
		rig := newSpecResultsRig(t)
		for _, set := range []struct{ project, repository string }{{specResultsProject, "example-org/another-repo"}, {"OTHER", specResultsRepository}} {
			if written := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+set.project+"/default-repository", map[string]any{"repo": set.repository}); written.Code != http.StatusOK {
				t.Fatalf("set %s's default repository to %s: status=%d body=%s", set.project, set.repository, written.Code, written.Body.String())
			}
		}
		rig.refusedWith(t, rig.post(t, "OTHER", rig.token(nil), passOf(probeCheck)), http.StatusForbidden, apicode.ProjectScope.Name())
	})
}

func TestARepositoryTheProjectDoesNotMapIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("another repository", func(t *testing.T) {
		t.Parallel()
		rig := newSpecResultsRig(t)
		token := rig.token(func(answer *ciphertoken.Introspection) {
			answer.CI.Repository = "example-org/another-repo"
			answer.CI.WorkflowRef = "example-org/another-repo/.github/workflows/ci-results.yaml@refs/heads/topic"
		})
		rig.refusedWith(t, rig.post(t, specResultsProject, token, passOf(probeCheck)), http.StatusForbidden, "REPOSITORY_NOT_THE_PROJECTS")
	})
	t.Run("a project with no default repository", func(t *testing.T) {
		t.Parallel()
		rig := newSpecResultsRig(t)
		if cleared := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+specResultsProject+"/default-repository", map[string]any{"repo": nil}); cleared.Code != http.StatusOK {
			t.Fatalf("clear %s's default repository: status=%d body=%s", specResultsProject, cleared.Code, cleared.Body.String())
		}
		rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)), http.StatusForbidden, "REPOSITORY_NOT_THE_PROJECTS")
	})
	t.Run("the default repository of another project", func(t *testing.T) {
		t.Parallel()
		rig := newSpecResultsRig(t)
		for _, set := range []struct{ project, repository string }{{specResultsProject, "example-org/another-repo"}, {"OTHER", specResultsRepository}} {
			if written := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+set.project+"/default-repository", map[string]any{"repo": set.repository}); written.Code != http.StatusOK {
				t.Fatalf("set %s's default repository to %s: status=%d body=%s", set.project, set.repository, written.Code, written.Body.String())
			}
		}
		rig.refusedWith(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)), http.StatusForbidden, "REPOSITORY_NOT_THE_PROJECTS")
	})
}

func TestARepositorySpelledWithCapitalsIsTheProjectsRepository(t *testing.T) {
	t.Parallel()
	const repository = "Example-Org/Example-Repo"
	rig := newSpecResultsRig(t)
	token := rig.token(func(answer *ciphertoken.Introspection) {
		answer.Session = "ci-results:" + repository + "/.github/workflows/ci-results.yaml"
		answer.CI.Repository = repository
		answer.CI.WorkflowRef = repository + "/.github/workflows/ci-results.yaml@refs/heads/topic"
	})
	result := stored201(t, rig.post(t, specResultsProject, token, passOf(probeCheck)))
	if got := result.Attestation.Predicate.Run.Repository; got != repository {
		t.Fatalf("the result is stored under the repository %q, want %q as the run names it", got, repository)
	}
}

func TestGitHubUnreadableIsAServiceError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		setUp  func(*specGitHub)
		status int
		code   string
	}{
		{name: "the files, GitHub answering 502", setUp: func(g *specGitHub) { g.filesStatus = http.StatusBadGateway }, status: http.StatusServiceUnavailable, code: "FILES_UNREADABLE"},
		{name: "the workflow file, GitHub answering 500", setUp: func(g *specGitHub) { g.workflowStatus = http.StatusInternalServerError }, status: http.StatusServiceUnavailable, code: "WORKFLOW_UNREADABLE"},
		{name: "the workflow file, GitHub answering 404", setUp: func(g *specGitHub) { g.workflowStatus = http.StatusNotFound }, status: http.StatusConflict, code: "WORKFLOW_NOT_SHOWN"},
		{name: "the workflow file, GitHub answering 403", setUp: func(g *specGitHub) { g.workflowStatus = http.StatusForbidden }, status: http.StatusConflict, code: "WORKFLOW_NOT_SHOWN"},
		{name: "a workflow file the commit does not hold", setUp: func(g *specGitHub) { g.workflows = nil }, status: http.StatusConflict, code: "WORKFLOW_NOT_SHOWN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			row.setUp(rig.github)
			rig.refusedWith(t, rig.post(t, specResultsProject, rig.checkRunNamed(61, "build (linux)"), passOf(buildCheck)), row.status, row.code)
		})
	}
}

func storedRow(t *testing.T, rig *specResultsRig, id string) string {
	t.Helper()
	var row string
	if err := rig.database.Pool.QueryRow(context.Background(), `select row_to_json(r)::text from spec_check_results r where id = $1`, id).Scan(&row); err != nil {
		t.Fatalf("read row %s: %v", id, err)
	}
	return row
}

func TestAResultIsAppendedAndNeverEdited(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	first := stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)))
	before := storedRow(t, rig, first.ID)
	failed := passOf(probeCheck)
	failed["verdict"] = "fail"
	second := stored201(t, rig.post(t, specResultsProject, rig.token(nil), failed))
	if second.ID == first.ID || second.Seq <= first.Seq {
		t.Fatalf("the second result is id %s seq %d beside the first's %s %d, want a new row after it", second.ID, second.Seq, first.ID, first.Seq)
	}
	if after := storedRow(t, rig, first.ID); after != before {
		t.Fatalf("the first row changed:\n%s\nto\n%s", before, after)
	}
	if held := rig.stored(t); held != 2 {
		t.Fatalf("spec_check_results holds %d rows, want 2", held)
	}
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	workflow := []string{specResultsCommit + " " + specResultsWorkflowPath}
	if rig.github.treeReads != 1 || !slices.Equal(rig.github.workflowsAsked, workflow) {
		t.Fatalf("GitHub was read %d times for the spec files and for the workflow files %q, want once and %q once",
			rig.github.treeReads, rig.github.workflowsAsked, workflow)
	}
}

func TestTheReadIsInRecordOrderNewestFirst(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	var wrote []int64
	for range 3 {
		wrote = append(wrote, stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck))).Seq)
	}
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	workflow := ".github/workflows/ci-results.yaml"
	run := oauthwire.Run{
		Repository: specResultsRepository, WorkflowRef: specResultsRepository + "/" + workflow + "@refs/heads/topic",
		Ref: "refs/heads/topic", SHA: specResultsCommit, JobWorkflowSHA: specResultsCommit, EventName: "push", RunnerEnvironment: "github-hosted",
		Workflow: workflow, ID: 7, Attempt: 1, CheckRun: specResultsCheckRun,
	}
	for range 2 {
		row := specresults.Row{
			Project: specResultsProject, Check: probeCheck, ProcedureDigest: specCheckDigest(t, probeCheck),
			Job: "go-checks", Run: run, Verdict: "pass",
			Recorder: model.SpecCheckRecorder{
				Session:   "ci-results:" + specResultsRepository + "/" + workflow,
				Principal: "workflow-results:" + specResultsRepository + "/" + workflow,
			},
		}
		stored, err := specresults.Insert(ctx, tx, row)
		if err != nil {
			t.Fatalf("insert in one transaction: %v", err)
		}
		wrote = append(wrote, stored.Seq)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	read := rig.read(t, specResultsCommit, "")
	if len(read) != len(wrote) {
		t.Fatalf("the read answered %d rows, want %d", len(read), len(wrote))
	}
	for i, result := range read {
		if want := wrote[len(wrote)-1-i]; result.Seq != want {
			t.Fatalf("row %d of the read is seq %d, want %d: the rows newest first are %v", i, result.Seq, want, wrote)
		}
	}
}

type wireRunRead struct {
	Repository   string `json:"repository"`
	RunID        string `json:"run_id"`
	Attempt      int    `json:"attempt"`
	WorkflowPath string `json:"workflow_path"`
	Event        string `json:"event"`
	Outcome      string `json:"outcome"`
	ReasonCode   string `json:"reason_code"`
	Reason       string `json:"reason"`
	Results      int    `json:"results"`
	ReadAt       string `json:"read_at"`
}

func (r *specResultsRig) readWhole(t *testing.T, project, commit, check string) (map[string]json.RawMessage, []model.SpecCheckResult, []wireRunRead) {
	t.Helper()
	path, response := r.getResults(t, project, commit, check)
	members := decodeBody[map[string]json.RawMessage](t, response)
	var results []model.SpecCheckResult
	var reads []wireRunRead
	for _, member := range []struct {
		raw  json.RawMessage
		into any
	}{{members["results"], &results}, {members["run_reads"], &reads}} {
		if err := json.Unmarshal(member.raw, member.into); err != nil {
			t.Fatalf("GET %s: decode %s: %v", path, member.raw, err)
		}
	}
	return members, results, reads
}

func TestTheReadAnswersEachRecordedReadOfTheCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newSpecResultsRig(t)
	const pushWorkflow, code = ".github/workflows/ci-results-push.yaml", "CALLER_NOT_THE_SHAPE"
	words := func(run, attempt int64) string {
		return fmt.Sprintf("run %d attempt %d: ci-results-push.yaml holds 2 jobs, and the caller holds one job, ci-results", run, attempt)
	}
	readOf := func(project, repository, commit string, run, attempt int64) specresults.RunRead {
		return specresults.RunRead{
			RunKey:  specresults.RunKey{Repository: repository, RunID: run, Attempt: attempt},
			Project: project, WorkflowPath: pushWorkflow, Event: "push", HeadSHA: commit,
		}
	}
	committed := func(write func(tx pgx.Tx)) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
			write(tx)
			return nil
		}); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	workflow := ".github/workflows/ci-results.yaml"
	recorded := readOf(specResultsProject, specResultsRepository, specResultsCommit, 9, 1)
	row := specresults.Row{
		Project: specResultsProject, Check: probeCheck, ProcedureDigest: specCheckDigest(t, probeCheck), Job: "go-checks",
		Run: oauthwire.Run{
			Repository: specResultsRepository, WorkflowRef: specResultsRepository + "/" + workflow + "@refs/heads/main",
			Ref: "refs/heads/main", SHA: specResultsCommit, JobWorkflowSHA: specResultsCommit, EventName: "push",
			RunnerEnvironment: "github-hosted", Workflow: workflow, ID: 9, Attempt: 1, CheckRun: 99,
		},
		Verdict: "pass", Test: model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
	}
	var written model.SpecCheckResult
	committed(func(tx pgx.Tx) {
		written = seedHistoricalSpecResult(t, ctx, tx, recorded, row)
	})
	refused := []specresults.RunRead{
		readOf(specResultsProject, specResultsRepository, specResultsCommit, 3, 1),
		readOf(specResultsProject, specResultsRepository, specResultsCommit, 8, 1),
		readOf(specResultsProject, "Example-Org/Example-Repo", specResultsCommit, 8, 2),
	}
	elsewhere := readOf(specResultsProject, specResultsRepository, specResultsOtherCommit, 6, 1)
	otherProjects := readOf("OTHER", specResultsRepository, specResultsCommit, 5, 1)
	committed(func(tx pgx.Tx) {
		for _, read := range append(slices.Clone(refused), elsewhere, otherProjects) {
			seedHistoricalRunRead(t, ctx, tx, read, "refused", code, words(read.RunID, read.Attempt), 0)
		}
	})

	setReadAt := func(read specresults.RunRead, at time.Time) {
		t.Helper()
		tag, err := rig.database.Pool.Exec(ctx,
			`update spec_check_run_reads set read_at = $1 where repository = $2 and run_id = $3 and attempt = $4`,
			at, strings.ToLower(read.Repository), read.RunID, read.Attempt)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set read_at of %+v: rows=%d err=%v, want 1 row updated", read.RunKey, tag.RowsAffected(), err)
		}
	}
	recordedAt := time.Date(2026, 12, 3, 10, 0, 0, 500_000_000, time.UTC)
	refusedAt := time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC)
	elsewhereAt := time.Date(2026, 12, 3, 10, 10, 0, 0, time.UTC)
	otherProjectsAt := time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC)
	setReadAt(recorded, recordedAt)
	for _, read := range refused {
		setReadAt(read, refusedAt)
	}
	setReadAt(elsewhere, elsewhereAt)
	setReadAt(otherProjects, otherProjectsAt)

	entry := func(read specresults.RunRead, outcome, reasonCode, reason string, results int, at time.Time) wireRunRead {
		return wireRunRead{
			Repository: specResultsRepository, RunID: strconv.FormatInt(read.RunID, 10), Attempt: int(read.Attempt),
			WorkflowPath: pushWorkflow, Event: "push", Outcome: outcome, ReasonCode: reasonCode, Reason: reason, Results: results,
			ReadAt: at.UTC().Format(time.RFC3339Nano),
		}
	}
	refusal := func(read specresults.RunRead, at time.Time) wireRunRead {
		return entry(read, specresults.ReadRefused, code, words(read.RunID, read.Attempt), 0, at)
	}
	want := []wireRunRead{
		refusal(refused[2], refusedAt), refusal(refused[1], refusedAt), refusal(refused[0], refusedAt),
		entry(recorded, specresults.ReadRecorded, "", "", 1, recordedAt),
	}

	_, results, reads := rig.readWhole(t, specResultsProject, specResultsCommit, "")
	if !slices.Equal(reads, want) {
		t.Fatalf("run_reads at the commit is\n%+v\nwant\n%+v", reads, want)
	}
	if len(results) != 1 || results[0].ID != written.ID || results[0].Seq != written.Seq ||
		results[0].Attestation.Predicate.Check != probeCheck {
		t.Fatalf("results at the commit is %+v, want the recorded read's one result %s", results, written.ID)
	}
	for _, check := range []struct {
		name    string
		results int
	}{{probeCheck, 1}, {otherJobsCheck, 0}} {
		_, narrowed, narrowedReads := rig.readWhole(t, specResultsProject, specResultsCommit, check.name)
		if len(narrowed) != check.results || !slices.Equal(narrowedReads, want) {
			t.Fatalf("?check=%s answers %d results and run_reads\n%+v\nwant %d results and every read\n%+v", check.name, len(narrowed), narrowedReads, check.results, want)
		}
	}

	if _, _, others := rig.readWhole(t, specResultsProject, specResultsOtherCommit, ""); !slices.Equal(others, []wireRunRead{refusal(elsewhere, elsewhereAt)}) {
		t.Fatalf("run_reads at the other commit is %+v, want its one read, run %d", others, elsewhere.RunID)
	}
	if _, _, others := rig.readWhole(t, "OTHER", specResultsCommit, ""); !slices.Equal(others, []wireRunRead{refusal(otherProjects, otherProjectsAt)}) {
		t.Fatalf("run_reads of OTHER at the commit is %+v, want its one read, run %d", others, otherProjects.RunID)
	}

	members, none, noReads := rig.readWhole(t, specResultsProject, strings.Repeat("c", 40), "")
	if string(members["run_reads"]) != "[]" || len(noReads) != 0 || len(none) != 0 {
		t.Fatalf("a commit with no read answers run_reads %s and %d results, want [] and none", members["run_reads"], len(none))
	}
}

func TestEveryAttemptAndLegIsKept(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	runs := []struct {
		id      int64
		name    string
		attempt string
		verdict string
	}{{21, "m (a)", "1", "fail"}, {22, "m (b)", "1", "pass"}, {23, "m (a)", "2", "pass"}}
	for _, run := range runs {
		rig.ci.Runs(specResultCheckRun(run.id, run.name, specResultsCommit))
		token := rig.token(func(answer *ciphertoken.Introspection) {
			answer.CI.CheckRunID, answer.CI.RunAttempt = fmt.Sprint(run.id), run.attempt
		})
		body := passOf(matrixCheck)
		body["verdict"] = run.verdict
		stored201(t, rig.post(t, specResultsProject, token, body))
	}
	read := rig.read(t, specResultsCommit, matrixCheck)
	type kept struct {
		job, leg, verdict string
		attempt           int
	}
	var got []kept
	for _, result := range read {
		p := result.Attestation.Predicate
		got = append(got, kept{p.Job, p.Leg, p.Verdict, p.Run.Attempt})
	}
	want := []kept{{"m", "a", "pass", 2}, {"m", "b", "pass", 1}, {"m", "a", "fail", 1}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the read answered %v, want %v newest first", got, want)
	}
	if asked := rig.workflowsAsked(); len(asked) != 1 {
		t.Fatalf("GitHub was asked for the workflow files %q, want one read for the commit", asked)
	}
}

func TestTwoLegsOfOneNameInOneAttemptAreTwoRows(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	for _, id := range []int64{11, 12} {
		stored201(t, rig.post(t, specResultsProject, rig.checkRunNamed(id, "go-checks"), passOf(probeCheck)))
	}
	read := rig.read(t, specResultsCommit, probeCheck)
	if len(read) != 2 || read[0].Attestation.Predicate.Run.CheckRunID != "12" || read[1].Attestation.Predicate.Run.CheckRunID != "11" {
		t.Fatalf("the read answered %+v, want the rows of check runs 12 and 11", read)
	}
}

func TestAKeyOfOneRunNeverAnswersAnotherRun(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	first := rig.token(nil)
	other := rig.checkRunNamed(11, "go-checks")
	keyed := func(token string) *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPost, "/api/v1/projects/"+specResultsProject+"/results", token, passOf(probeCheck))
		request.Header.Set(contracts.IdempotencyKeyHeader, "one-key")
		return rig.serve(request)
	}
	written := keyed(first)
	if written.Code != http.StatusCreated || replayed(written) {
		t.Fatalf("the first run's write: status=%d replayed=%v body=%s, want 201 written", written.Code, replayed(written), written.Body.String())
	}
	if another := keyed(other); another.Code != http.StatusCreated || replayed(another) {
		t.Fatalf("the other run's write under the same key: status=%d replayed=%v body=%s, want 201 of its own", another.Code, replayed(another), another.Body.String())
	}
	if again := keyed(first); !replayed(again) || again.Body.String() != written.Body.String() {
		t.Fatalf("the first run's repeat: replayed=%v body=%s, want the first answer %s", replayed(again), again.Body.String(), written.Body.String())
	}
	if held := rig.stored(t); held != 2 {
		t.Fatalf("spec_check_results holds %d rows, want one for each run", held)
	}
}

func TestTwoRunsAtOneCommitAreTwoRows(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	for _, run := range []string{"1", "2"} {
		stored201(t, rig.post(t, specResultsProject, rig.token(func(answer *ciphertoken.Introspection) { answer.CI.RunID = run }), passOf(probeCheck)))
	}
	read := rig.read(t, specResultsCommit, probeCheck)
	if len(read) != 2 || read[0].Attestation.Predicate.Run.RunID != "2" || read[1].Attestation.Predicate.Run.RunID != "1" {
		t.Fatalf("the read answered %+v, want the rows of runs 2 and 1", read)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnObservedTextPastTheBoundIsCutAndSaysSo(t *testing.T) {
	t.Parallel()
	const start, end, note = contracts.SpecCheckObservedStart, contracts.SpecCheckObservedEnd, contracts.SpecCheckObservedCutNote
	for _, row := range []struct {
		name, sent, kept string
	}{
		{"a text of the bound", strings.Repeat("é", contracts.SpecCheckObservedMax), strings.Repeat("é", contracts.SpecCheckObservedMax)},
		{"a text one past the bound", "s" + strings.Repeat("é", contracts.SpecCheckObservedMax-1) + "e",
			"s" + strings.Repeat("é", start-1) + note + strings.Repeat("é", end-1) + "e"},
		{"a text outside the basic plane", strings.Repeat("🙂", 2500), strings.Repeat("🙂", start) + note + strings.Repeat("🙂", end)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			body := passOf(probeCheck)
			body["observed"] = row.sent
			observed := stored201(t, rig.post(t, specResultsProject, rig.token(nil), body)).Attestation.Predicate.Observed
			if observed != row.kept || utf8.RuneCountInString(observed) != contracts.SpecCheckObservedMax {
				t.Fatalf("observed holds %d runes, starting %q and ending %q; want %d, starting %q and ending %q",
					utf8.RuneCountInString(observed), observed[:min(len(observed), 60)], observed[max(0, len(observed)-160):],
					contracts.SpecCheckObservedMax, row.kept[:min(len(row.kept), 60)], row.kept[max(0, len(row.kept)-160):])
			}
		})
	}
}

func TestACouldNotRunResultIsStored(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	body := passOf(probeCheck)
	body["verdict"] = "could_not_run"
	if verdict := stored201(t, rig.post(t, specResultsProject, rig.token(nil), body)).Attestation.Predicate.Verdict; verdict != "could_not_run" {
		t.Fatalf("the stored verdict is %q, want could_not_run", verdict)
	}
}

func TestTheReadIsRefusedToAResultsToken(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	response := rig.serve(rig.caller.presenting(t, http.MethodGet, "/api/v1/projects/"+specResultsProject+"/results?commit="+specResultsCommit, rig.token(nil), nil))
	if why := notTheGatesRefusal(response, apicode.ResultsOnlyToken.Name(), ""); why != "" {
		t.Fatalf("the read %s, want 403 %s", why, apicode.ResultsOnlyToken.Name())
	}
}
