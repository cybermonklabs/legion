// spec_results_actions_test.go holds POST /api/v1/projects/{key}/results to its rules for a result
// a CI job signs with its own GitHub Actions OIDC token. oidctest stands in for
// GitHub's issuer, specGitHub for GitHub's API, and each token carries the claims GitHub minted for
// the probe run 47761148249 of cybermonklabs/legion, a pull request's run (a job of its own file,
// and a job of a file it called), or the claims of a merge queue's and a scheduled run of ci.yaml
// built from them, or for the probe run 47834167184, a pull request review's run, which the route
// refuses.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	// actionsAudience is a served Dispatch origin for the job's token in these tests.
	actionsAudience = "https://dispatch.example.test"
	// actionsProject is the project whose default repository is the probe run's.
	actionsProject    = "LEGION"
	actionsRepository = "cybermonklabs/legion"
	// actionsPullHead is the head of the probe's pull request, #7706: the head_sha GitHub names
	// for each of the probe's check runs.
	actionsPullHead = "7fe5554d7e23678ed99b940e41b4f22beef2d66c"
	// actionsMergeCommit is the commit the probe's run tested, refs/pull/7706/merge: its sha,
	// workflow_sha and job_workflow_sha.
	actionsMergeCommit = "186752ec00fa5a3b20b9db1cfeed0499764020d4"
	// actionsQueueCommit, actionsScheduleCommit and actionsStagingCommit are the commits of a merge
	// queue's run, of a scheduled run and of the merge bot's staging push, and actionsOtherCommit
	// a commit that is none of them.
	actionsQueueCommit    = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	actionsScheduleCommit = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c"
	actionsStagingCommit  = "2468ace013579bdf2468ace013579bdf2468ace0"
	actionsOtherCommit    = "13579bdf02468ace13579bdf02468ace13579bdf"
	// The check runs GitHub names: the probe's two, of a job of the run's own file and of a job of
	// the file it called, and one each of the merge queue's run, the scheduled run and the staging
	// push's run.
	actionsOwnCheckRun      = 146435644447
	actionsCalledCheckRun   = 146435644869
	actionsQueueCheckRun    = 146500000001
	actionsScheduleCheckRun = 146500000002
	actionsStagingCheckRun  = 146500000005
	// actionsQueueStrayCheckRun, actionsScheduleStrayCheckRun and actionsStagingStrayCheckRun are
	// check runs GitHub names for actionsOtherCommit, of jobs of the merge queue's run, the
	// scheduled run and the staging push's run; actionsLintCheckRun one of the pull request's run
	// named lint, a name no job of ci.yaml has.
	actionsQueueStrayCheckRun    = 146500000003
	actionsScheduleStrayCheckRun = 146500000004
	actionsStagingStrayCheckRun  = 146500000006
	actionsLintCheckRun          = 146435699999
	// actionsCIWorkflowPath is the workflow file a run of which a GitHub Actions token writes the
	// results of, and actionsCalledWorkflowPath the file its job envoy-go calls.
	actionsCIWorkflowPath     = ".github/workflows/ci.yaml"
	actionsCalledWorkflowPath = ".github/workflows/ci-job-envoy-go.yaml"
	// The check runs of two files of a pull request's run: a name two jobs of the one can make and
	// a name of a job name two jobs of the other have.
	actionsTwoJobsCheckRun = 146435699997
	actionsSharedCheckRun  = 146435699998
	// The files of a pull request's run whose job names two jobs can make, and whose job name two
	// jobs have.
	actionsTwoJobsPath = ".github/workflows/ci-job-two-jobs.yaml"
	actionsSharedPath  = ".github/workflows/ci-job-shared.yaml"
)

// The claims GitHub minted for two jobs of the probe run 47761148249 (draft pull request #7706),
// as the run printed them but for the enterprise's two claims, which no reader takes: a job of the
// run's own file (check run 146435644447), and a job of the file it called (check run
// 146435644869). A test changes the audience, the issuer and the times, and the two workflow refs
// to the ci.yaml shape its case needs (actionsClaims).
const (
	actionsProbeOwnClaims = `{
  "actor": "legion-implementer[bot]",
  "actor_id": "343353655",
  "aud": "dispatch-claims-probe",
  "base_ref": "main",
  "check_run_id": "146435644447",
  "event_name": "pull_request",
  "exp": 1796623902,
  "head_ref": "legion/INFRA-6586-oidc-probe",
  "iat": 1796623602,
  "iss": "https://token.actions.githubusercontent.com",
  "job_workflow_ref": "cybermonklabs/legion/.github/workflows/oidc-claims-probe.yaml@refs/pull/7706/merge",
  "job_workflow_sha": "186752ec00fa5a3b20b9db1cfeed0499764020d4",
  "jti": "f3bbd1d1-7e29-4268-b49d-28af43212029",
  "nbf": 1796623302,
  "ref": "refs/pull/7706/merge",
  "ref_protected": "false",
  "ref_type": "branch",
  "repository": "cybermonklabs/legion",
  "repository_id": "1146927990",
  "repository_owner": "cybermonklabs",
  "repository_owner_id": "351170127",
  "repository_visibility": "public",
  "run_attempt": "1",
  "run_id": "47761148249",
  "run_number": "1",
  "runner_environment": "github-hosted",
  "sha": "186752ec00fa5a3b20b9db1cfeed0499764020d4",
  "sub": "repo:cybermonklabs@351170127/legion@1146927990:pull_request",
  "workflow": "OIDC claims probe",
  "workflow_ref": "cybermonklabs/legion/.github/workflows/oidc-claims-probe.yaml@refs/pull/7706/merge",
  "workflow_sha": "186752ec00fa5a3b20b9db1cfeed0499764020d4"
}`
	actionsProbeCalledClaims = `{
  "actor": "legion-implementer[bot]",
  "actor_id": "343353655",
  "aud": "dispatch-claims-probe",
  "base_ref": "main",
  "check_run_id": "146435644869",
  "event_name": "pull_request",
  "exp": 1796623904,
  "head_ref": "legion/INFRA-6586-oidc-probe",
  "iat": 1796623604,
  "iss": "https://token.actions.githubusercontent.com",
  "job_workflow_ref": "cybermonklabs/legion/.github/workflows/oidc-claims-probe-called.yaml@refs/pull/7706/merge",
  "job_workflow_sha": "186752ec00fa5a3b20b9db1cfeed0499764020d4",
  "jti": "eac7d2a8-fdd6-4046-a6fb-05b9466eaa9f",
  "nbf": 1796623304,
  "ref": "refs/pull/7706/merge",
  "ref_protected": "false",
  "ref_type": "branch",
  "repository": "cybermonklabs/legion",
  "repository_id": "1146927990",
  "repository_owner": "cybermonklabs",
  "repository_owner_id": "351170127",
  "repository_visibility": "public",
  "run_attempt": "1",
  "run_id": "47761148249",
  "run_number": "1",
  "runner_environment": "github-hosted",
  "sha": "186752ec00fa5a3b20b9db1cfeed0499764020d4",
  "sub": "repo:cybermonklabs@351170127/legion@1146927990:pull_request",
  "workflow": "OIDC claims probe",
  "workflow_ref": "cybermonklabs/legion/.github/workflows/oidc-claims-probe.yaml@refs/pull/7706/merge",
  "workflow_sha": "186752ec00fa5a3b20b9db1cfeed0499764020d4"
}`
	// The claims GitHub minted for a leg of the pull_request_review run 47834167184 of a workflow
	// that called ci.yaml, at the approval of pull request #7753, as the run printed them but for
	// the enterprise's two claims, which no reader takes. The route takes no result of that event.
	actionsProbeReviewClaims = `{
  "actor": "legion-reviewer[bot]",
  "actor_id": "343353696",
  "aud": "dispatch-claims-probe",
  "base_ref": "",
  "check_run_id": "146686249952",
  "event_name": "pull_request_review",
  "exp": 1796652369,
  "head_ref": "",
  "iat": 1796652069,
  "iss": "https://token.actions.githubusercontent.com",
  "job_workflow_ref": "cybermonklabs/legion/.github/workflows/oidc-claims-probe-called.yaml@refs/pull/7753/merge",
  "job_workflow_sha": "f78705c95cf078c4d3a57e57b9b884b22b3d27b5",
  "jti": "2cc3687c-8f29-4103-8c4a-37279786654d",
  "nbf": 1796651769,
  "ref": "refs/pull/7753/merge",
  "ref_protected": "false",
  "ref_type": "branch",
  "repository": "cybermonklabs/legion",
  "repository_id": "1146927990",
  "repository_owner": "cybermonklabs",
  "repository_owner_id": "351170127",
  "repository_visibility": "public",
  "run_attempt": "1",
  "run_id": "47834167184",
  "run_number": "28720",
  "runner_environment": "github-hosted",
  "sha": "f78705c95cf078c4d3a57e57b9b884b22b3d27b5",
  "sub": "repo:cybermonklabs@351170127/legion@1146927990:pull_request",
  "workflow": "Large PR lanes",
  "workflow_ref": "cybermonklabs/legion/.github/workflows/large-pr-lanes.yaml@refs/pull/7753/merge",
  "workflow_sha": "f78705c95cf078c4d3a57e57b9b884b22b3d27b5"
}`
)

// The checks of actionsSpecFiles: one of the job go-checks of ci.yaml, and one of the job envoy-go
// that ci.yaml's job envoy-go calls, `envoy-go / envoy-go`, whose check runs are its legs.
const (
	actionsGoChecksCheck = "go-checks-probe-passes"
	actionsEnvoyGoCheck  = "envoy-go-probe-passes"
)

// actionsSpecFiles is .dispatch/spec at each commit a result is written for: a tree the graph logic
// takes, with the two checks.
var actionsSpecFiles = map[string]string{
	"ci-probes.yaml": `---
type: requirement
id: the-ci-probes-hold
kind: behavior
text:
  - The CI probe tests pass on each commit.
---
type: check
id: go-checks-probe-passes
serves: the-ci-probes-hold
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestP
  job: go-checks
claim: The go-checks probe test passes.
procedure_text:
  - The program runs the go-checks probe test one time.
failing_example:
  - A go-checks probe test that fails.
---
type: check
id: envoy-go-probe-passes
serves: the-ci-probes-hold
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestE
  job: envoy-go / envoy-go
claim: The envoy-go probe test passes on each leg.
procedure_text:
  - The program runs the envoy-go probe test on each leg.
failing_example:
  - An envoy-go probe test that fails on one leg.
`,
}

// actionsCIWorkflow is ci.yaml at each commit a job ran it at: the job go-checks, with no matrix,
// and the job envoy-go, which calls actionsCalledWorkflow.
const actionsCIWorkflow = `name: ci
on:
  pull_request:
  merge_group:
  schedule:
    - cron: "0 6 * * *"
jobs:
  go-checks:
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  envoy-go:
    uses: ./.github/workflows/ci-job-envoy-go.yaml
`

// actionsCalledWorkflow is the file ci.yaml's envoy-go calls: the matrix job envoy-go, whose name
// holds an expression, so GitHub names the check run of its leg 3, called by envoy-go,
// `envoy-go / envoy-go (leg 3)`.
const actionsCalledWorkflow = `name: envoy-go
on:
  workflow_call:
jobs:
  envoy-go:
    name: envoy-go (leg ${{ matrix.leg }})
    strategy:
      matrix:
        leg: [1, 2, 3]
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
`

// actionsTwoJobsWorkflow is a called file with a job with no matrix named build (linux) beside the
// matrix job build, so two jobs can make `build (linux)`; actionsSharedWorkflow one with the
// matrix job build beside a job with no matrix named build, two jobs of the job name build.
const (
	actionsTwoJobsWorkflow = "on:\n  workflow_call:\njobs:\n  build:\n    strategy:\n      matrix:\n        os: [linux, darwin]\n  build-linux:\n    name: build (linux)\n"
	actionsSharedWorkflow  = "on:\n  workflow_call:\njobs:\n  build:\n    strategy:\n      matrix:\n        os: [linux, darwin]\n  build-alone:\n    name: build\n"
)

// actionsResultsRig is specResultsRig's Dispatch, its broker's results tokens and project ACME
// among them, with a GitHub Actions token verifier of a stand-in issuer for actionsAudience and a
// service-token verifier, as a deployment has both, and project LEGION, whose default repository
// is the probe's. Its GitHub names main the repository's default branch, the base_ref of the
// probe's pull request, and holds the check runs, files and workflow files of the probe's run, a
// merge queue's run and a scheduled run.
type actionsResultsRig struct {
	*specResultsRig
	issuer  *oidctest.Issuer
	signing *oidctest.Key
	service *serviceTokenIssuer
}

func newActionsResultsRig(t *testing.T) *actionsResultsRig {
	t.Helper()
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "github-actions-key")
	service := newServiceTokenIssuer(t)
	rig := newSpecResultsRigOn(t, testServerOptions{
		actionsTokens: oidc.NewLazyVerifier(issuer.URL(), actionsAudience),
		oidc:          service.verifier(t),
	})
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": actionsProject, "name": actionsProject}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", actionsProject, created.Code, created.Body.String())
	}
	if set := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+actionsProject+"/default-repository", map[string]any{"repo": actionsRepository}); set.Code != http.StatusOK {
		t.Fatalf("set %s's default repository to %s: status=%d body=%s", actionsProject, actionsRepository, set.Code, set.Body.String())
	}
	github := rig.github
	github.reportAttemptHead, github.reportHeadRepositoryID = actionsPullHead, specGitHubRepositoryID
	for id, run := range map[int64]specCheckRunAnswer{
		actionsOwnCheckRun:           {name: "go-checks", headSHA: actionsPullHead},
		actionsCalledCheckRun:        {name: "envoy-go / envoy-go (leg 3)", headSHA: actionsPullHead},
		actionsLintCheckRun:          {name: "lint", headSHA: actionsPullHead},
		actionsTwoJobsCheckRun:       {name: "build / build (linux)", headSHA: actionsPullHead},
		actionsSharedCheckRun:        {name: "build / build", headSHA: actionsPullHead},
		actionsQueueCheckRun:         {name: "go-checks", headSHA: actionsQueueCommit},
		actionsScheduleCheckRun:      {name: "go-checks", headSHA: actionsScheduleCommit},
		actionsStagingCheckRun:       {name: "go-checks", headSHA: actionsStagingCommit},
		actionsQueueStrayCheckRun:    {name: "go-checks", headSHA: actionsOtherCommit},
		actionsScheduleStrayCheckRun: {name: "go-checks", headSHA: actionsOtherCommit},
		actionsStagingStrayCheckRun:  {name: "go-checks", headSHA: actionsOtherCommit},
	} {
		github.checkRuns[id] = run
	}
	for _, commit := range []string{actionsPullHead, actionsQueueCommit, actionsScheduleCommit, actionsStagingCommit, actionsOtherCommit} {
		github.files[commit] = actionsSpecFiles
	}
	for _, commit := range []string{actionsMergeCommit, actionsQueueCommit, actionsScheduleCommit, actionsStagingCommit} {
		github.workflows[commit] = map[string]string{actionsCIWorkflowPath: actionsCIWorkflow, actionsCalledWorkflowPath: actionsCalledWorkflow}
	}
	github.workflows[actionsMergeCommit][actionsTwoJobsPath] = actionsTwoJobsWorkflow
	github.workflows[actionsMergeCommit][actionsSharedPath] = actionsSharedWorkflow
	return &actionsResultsRig{specResultsRig: rig, issuer: issuer, signing: signing, service: service}
}

// actionsClaims is base, a probe's claims, as GitHub mints them for this rig: the audience
// Dispatch takes, the stand-in issuer, and the probe's ten minutes of life around now (nbf five
// minutes before iat, exp five minutes after), with each change applied after, in order.
func (r *actionsResultsRig) actionsClaims(t *testing.T, base string, changes ...func(claims map[string]any)) map[string]any {
	t.Helper()
	var claims map[string]any
	if err := json.Unmarshal([]byte(base), &claims); err != nil {
		t.Fatalf("read the probe's claims: %v", err)
	}
	now := time.Now()
	claims["aud"], claims["iss"] = actionsAudience, r.issuer.URL()
	claims["iat"], claims["nbf"], claims["exp"] = now.Unix(), now.Add(-5*time.Minute).Unix(), now.Add(5*time.Minute).Unix()
	for _, change := range changes {
		change(claims)
	}
	return claims
}

// actionsToken is actionsClaims signed with the stand-in issuer's key, the token a job presents.
func (r *actionsResultsRig) actionsToken(t *testing.T, base string, changes ...func(claims map[string]any)) string {
	t.Helper()
	return r.issuer.Mint(t, r.signing, r.actionsClaims(t, base, changes...))
}

// postBearer writes body to project's results route with token as its bearer.
func (r *actionsResultsRig) postBearer(t *testing.T, project, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, r.handler, http.MethodPost, "/api/v1/projects/"+project+"/results", body, token)
}

// readAt is every stored result of project LEGION at commit, as the route answers a person.
func (r *actionsResultsRig) readAt(t *testing.T, commit string) []model.SpecCheckResult {
	t.Helper()
	_, response := r.getResults(t, actionsProject, commit, "")
	return decodeBody[struct {
		Results []model.SpecCheckResult `json:"results"`
	}](t, response).Results
}

// workflowRefs sets claims' workflow_ref to the repository's ci.yaml and its job_workflow_ref to
// the repository's file job, both at the claims' own ref, as GitHub writes them for a job of job
// in a run of ci.yaml.
func workflowRefs(job string) func(claims map[string]any) {
	return func(claims map[string]any) {
		repository, ref := claims["repository"].(string), claims["ref"].(string)
		claims["workflow_ref"] = repository + "/" + actionsCIWorkflowPath + "@" + ref
		claims["job_workflow_ref"] = repository + "/" + job + "@" + ref
	}
}

// eventRun makes claims those of a run event started on ref at commit, whose job's check run is
// checkRun: its sha, workflow_sha and job_workflow_sha commit, as GitHub names them for a run of
// a branch, and a run of ci.yaml whose job is written in ci.yaml.
func eventRun(event, ref, commit string, checkRun int64) func(claims map[string]any) {
	return func(claims map[string]any) {
		claims["event_name"], claims["ref"] = event, ref
		claims["sha"], claims["workflow_sha"], claims["job_workflow_sha"] = commit, commit, commit
		claims["check_run_id"] = strconv.FormatInt(checkRun, 10)
		claims["base_ref"], claims["head_ref"] = "", ""
		claims["sub"] = "repo:cybermonklabs@351170127/legion@1146927990:ref:" + ref
		workflowRefs(actionsCIWorkflowPath)(claims)
	}
}

// The merge queue's run of #7706, a scheduled run on main, and a run of the merge bot's staging
// push, automation/merge-bot/<staging>/<n>, each of ci.yaml.
var (
	actionsQueueRef   = "refs/heads/gh-readonly-queue/main/pr-7706-" + actionsPullHead
	actionsStagingRef = "refs/heads/automation/merge-bot/0193a2b4-5c6d-7e8f-9a0b-1c2d3e4f5a6b/1"
	queueRun          = eventRun("merge_group", actionsQueueRef, actionsQueueCommit, actionsQueueCheckRun)
	scheduledRun      = eventRun("schedule", "refs/heads/main", actionsScheduleCommit, actionsScheduleCheckRun)
	stagingRun        = eventRun("push", actionsStagingRef, actionsStagingCommit, actionsStagingCheckRun)
)

// actionsPassOf is the body a job writes for check at commit: a pass.
func actionsPassOf(check, commit string) map[string]any {
	return map[string]any{"commit": commit, "check": check, "verdict": "pass", "observed": "ok  \texample.com/m/p\t0.01s"}
}

// TestActionsTokenWritesTheResultOfItsCheckRun: a GitHub Actions token of a pull_request, a
// merge_group and a schedule run of ci.yaml, and of the run of the merge bot's staging push, each
// writes one result, at the head_sha of the token's
// own check run, and the read answers it there. For the pull request's two jobs, with the probe's
// claims, that is the pull request's head and not the merge commit the run tested, the token's
// sha, at which the read answers nothing. One of them is a job of the file ci.yaml calls, whose
// check run `envoy-go / envoy-go (leg 3)` is leg 3 of the matrix job `envoy-go (leg ${{
// matrix.leg }})` that ci.yaml's envoy-go calls: its job is `envoy-go / envoy-go`, its check's
// test.job, read from that file at the token's job_workflow_sha. The row names the run, the
// attempt and the check run of the token, the job's own file, and as recorder the session and the
// principal a results token of that file writes under, and no person.
func TestActionsTokenWritesTheResultOfItsCheckRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, base           string
		changes              []func(map[string]any)
		check, commit        string
		event, ref, workflow string
		runID, checkRun      string
		job, leg             string
	}{
		{
			name: "a pull request's job of ci.yaml", base: actionsProbeOwnClaims, changes: []func(map[string]any){workflowRefs(actionsCIWorkflowPath)},
			check: actionsGoChecksCheck, commit: actionsPullHead, event: "pull_request", ref: "refs/pull/7706/merge", workflow: actionsCIWorkflowPath,
			runID: "47761148249", checkRun: "146435644447", job: "go-checks",
		},
		{
			name: "a pull request's leg of a job of the file ci.yaml calls", base: actionsProbeCalledClaims, changes: []func(map[string]any){workflowRefs(actionsCalledWorkflowPath)},
			check: actionsEnvoyGoCheck, commit: actionsPullHead, event: "pull_request", ref: "refs/pull/7706/merge", workflow: actionsCalledWorkflowPath,
			runID: "47761148249", checkRun: "146435644869", job: "envoy-go / envoy-go", leg: "leg 3",
		},
		{
			name: "a merge queue's run", base: actionsProbeOwnClaims, changes: []func(map[string]any){queueRun},
			check: actionsGoChecksCheck, commit: actionsQueueCommit, event: "merge_group", ref: actionsQueueRef, workflow: actionsCIWorkflowPath,
			runID: "47761148249", checkRun: strconv.Itoa(actionsQueueCheckRun), job: "go-checks",
		},
		{
			name: "a scheduled run", base: actionsProbeOwnClaims, changes: []func(map[string]any){scheduledRun},
			check: actionsGoChecksCheck, commit: actionsScheduleCommit, event: "schedule", ref: "refs/heads/main", workflow: actionsCIWorkflowPath,
			runID: "47761148249", checkRun: strconv.Itoa(actionsScheduleCheckRun), job: "go-checks",
		},
		{
			name: "the merge bot's staging push", base: actionsProbeOwnClaims, changes: []func(map[string]any){stagingRun},
			check: actionsGoChecksCheck, commit: actionsStagingCommit, event: "push", ref: actionsStagingRef, workflow: actionsCIWorkflowPath,
			runID: "47761148249", checkRun: strconv.Itoa(actionsStagingCheckRun), job: "go-checks",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			result := stored201(t, rig.postBearer(t, actionsProject, rig.actionsToken(t, row.base, row.changes...), actionsPassOf(row.check, row.commit)))
			statement := result.Attestation
			if len(statement.Subject) != 1 || statement.Subject[0].Name != "git+https://github.com/"+actionsRepository || statement.Subject[0].Digest["gitCommit"] != row.commit {
				t.Fatalf("the subject is %+v, want %s at the check run's head_sha %s", statement.Subject, actionsRepository, row.commit)
			}
			workflow := actionsRepository + "/" + row.workflow
			predicate := statement.Predicate
			selectors := map[string]string{actionsGoChecksCheck: "example.com/m/p TestP", actionsEnvoyGoCheck: "example.com/m/p TestE"}
			want := model.SpecCheckPredicate{
				Project: actionsProject, Check: row.check, ProcedureDigest: specCheckDigest(t, actionsSpecFiles, row.check),
				Test:    model.SpecCheckTest{Runner: "go", Selector: selectors[row.check], Job: row.job},
				Verdict: "pass", Observed: "ok  \texample.com/m/p\t0.01s", Job: row.job, Leg: row.leg,
				Run: model.SpecCheckRun{
					Repository: actionsRepository, WorkflowRef: workflow + "@" + row.ref, Ref: row.ref, EventName: row.event,
					RunID: row.runID, Attempt: 1, CheckRunID: row.checkRun, RunnerEnvironment: "github-hosted",
				},
				Recorder:   model.SpecCheckRecorder{Session: "ci-results:" + workflow, Principal: "workflow-results:" + workflow},
				RecordedAt: predicate.RecordedAt,
			}
			if predicate != want || predicate.ProcedureDigest == "" || predicate.RecordedAt.IsZero() {
				t.Fatalf("the predicate is\n%+v\nwant\n%+v", predicate, want)
			}
			if stored := rig.stored(t); stored != 1 {
				t.Fatalf("the write left %d results, want one", stored)
			}
			if read := rig.readAt(t, row.commit); len(read) != 1 || read[0].ID != result.ID {
				t.Fatalf("the read at %s answered %+v, want the one row the write answered", row.commit, read)
			}
			if row.event == "pull_request" {
				if read := rig.readAt(t, actionsMergeCommit); len(read) != 0 {
					t.Fatalf("the read at the merge commit %s, the token's sha, answered %+v, want none", actionsMergeCommit, read)
				}
			}
		})
	}
}

// TestActionsTokenWritesOneResultForEachCheckOfARunAttempt: a job's result is one row for each
// check, check run, run and attempt. The job's retry of a write whose answer it lost, the same
// verdict, answers 200 with the stored row and writes nothing, whatever observed it sends, since
// the row already records that run's verdict. A write of another verdict for the same check, check
// run, run and attempt answers 409 RESULT_ALREADY_RECORDED and writes nothing, naming both
// verdicts. Another attempt of the run, a re-run, writes a row of its own.
func TestActionsTokenWritesOneResultForEachCheckOfARunAttempt(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
	first := stored201(t, rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead)))

	retried := actionsPassOf(actionsGoChecksCheck, actionsPullHead)
	retried["observed"] = "ok  \texample.com/m/p\t0.02s"
	again := rig.postBearer(t, actionsProject, token, retried)
	if again.Code != http.StatusOK {
		t.Fatalf("the same verdict again: status=%d body=%s, want 200", again.Code, again.Body.String())
	}
	if stored := decodeBody[model.SpecCheckResult](t, again); stored.ID != first.ID || stored.Attestation.Predicate.Observed != first.Attestation.Predicate.Observed {
		t.Fatalf("the same verdict again answered %+v, want the stored row %+v", stored, first)
	}
	rig.holds(t, 1)

	failed := actionsPassOf(actionsGoChecksCheck, actionsPullHead)
	failed["verdict"] = "fail"
	conflict := rig.postBearer(t, actionsProject, token, failed)
	refusal := decodeBody[refusalAnswer](t, conflict)
	if conflict.Code != http.StatusConflict || refusal.Code != "RESULT_ALREADY_RECORDED" {
		t.Fatalf("another verdict for the same attempt: status=%d body=%s, want 409 RESULT_ALREADY_RECORDED", conflict.Code, conflict.Body.String())
	}
	if !strings.Contains(refusal.Error, `records the verdict "pass"`) || !strings.Contains(refusal.Error, `this write's "fail"`) {
		t.Fatalf("the refusal %q does not name the stored verdict pass and this write's fail", refusal.Error)
	}
	rig.holds(t, 1)

	rerun := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) { claims["run_attempt"] = "2" })
	second := stored201(t, rig.postBearer(t, actionsProject, rerun, failed))
	if second.ID == first.ID || second.Attestation.Predicate.Run.Attempt != 2 || second.Attestation.Predicate.Verdict != "fail" {
		t.Fatalf("attempt 2's write answered %+v, want a row of its own with its fail", second)
	}
	rig.holds(t, 2)
}

// TestActionsTokenReadsTheDefaultBranchOnceAWindow: the route keeps the default branch it read for
// a window (specresults.Reads.DefaultBranch), so two results of a pull request's run written in
// one window read the repository of GitHub once, beside the rig's set of the default repository,
// which reads its ids. Where the window changed between the test's first look at the clock and its
// last, the two writes may have fallen in two windows, and two reads are right too.
func TestActionsTokenReadsTheDefaultBranchOnceAWindow(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	rig.github.mu.Lock()
	before := rig.github.repositoryReads
	rig.github.mu.Unlock()
	window := func() time.Time { return time.Now().Truncate(5 * time.Minute) }
	first := window()
	stored201(t, rig.postBearer(t, actionsProject, rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath)), actionsPassOf(actionsGoChecksCheck, actionsPullHead)))
	stored201(t, rig.postBearer(t, actionsProject, rig.actionsToken(t, actionsProbeCalledClaims, workflowRefs(actionsCalledWorkflowPath)), actionsPassOf(actionsEnvoyGoCheck, actionsPullHead)))
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	if reads := rig.github.repositoryReads - before; reads != 1 && (window().Equal(first) || reads != 2) {
		t.Fatalf("two results read the repository %d times, want 1, or 2 where the window changed during the test", reads)
	}
}

// forgetDefaultRepositoryIDs deletes the recorded GitHub ids of project LEGION's default
// repository, as every project held none after the migration that added them.
func forgetDefaultRepositoryIDs(t *testing.T, rig *actionsResultsRig) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from project_default_repo_ids where project = $1`, actionsProject); err != nil {
		t.Fatal(err)
	}
}

// fillPass runs one pass of Dispatch's fill of the default repositories' GitHub ids on the rig's
// server's dependencies, as RunDefaultRepositoryIDsFill runs at boot.
func fillPass(t *testing.T, rig *actionsResultsRig) {
	t.Helper()
	(&server{deps: rig.deps}).fillDefaultRepositoryIDs(t.Context())
}

// TestTheFillRecordsAProjectsMissingIDsAndAWriteNeverReadsThem: a project that holds no GitHub ids
// of its default repository, as every project did after the migration that added them, has a
// GitHub Actions write answered 503 REPOSITORY_IDS_UNREADABLE with no read of the repository: a
// write never reads GitHub for the ids. The fill's pass reads them through the App and records
// them, and the write again is stored. Once recorded they are not read again: with GitHub's answer
// changed to another repository's ids, as after a re-registration of the name, a token of the
// recorded ids still writes, a further pass writes nothing, and a token of the new ids is refused.
func TestTheFillRecordsAProjectsMissingIDsAndAWriteNeverReadsThem(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	forgetDefaultRepositoryIDs(t, rig)
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
	rig.github.mu.Lock()
	before := rig.github.repositoryReads
	rig.github.mu.Unlock()
	unfilled := rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead))
	if refusal := decodeBody[refusalAnswer](t, unfilled); unfilled.Code != http.StatusServiceUnavailable || refusal.Code != "REPOSITORY_IDS_UNREADABLE" {
		t.Fatalf("a write before the fill got %d %+v, want 503 REPOSITORY_IDS_UNREADABLE", unfilled.Code, refusal)
	}
	rig.github.mu.Lock()
	reads := rig.github.repositoryReads - before
	rig.github.mu.Unlock()
	if reads != 0 {
		t.Fatalf("a write before the fill read the repository of GitHub %d times, want none", reads)
	}
	fillPass(t, rig)
	if repo, id, ownerID, held := recordedRepositoryIDs(t, rig); !held || repo != actionsRepository || id != specGitHubRepositoryID || ownerID != specGitHubOwnerID {
		t.Fatalf("after the fill the project holds %q %d %d (held %t), want %s's ids %d and %d, as the App read them", repo, id, ownerID, held, actionsRepository, specGitHubRepositoryID, specGitHubOwnerID)
	}
	stored201(t, rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead)))
	rig.github.mu.Lock()
	rig.github.repositoryID, rig.github.ownerID = specGitHubRepositoryID+1, specGitHubOwnerID+1
	rig.github.mu.Unlock()
	fillPass(t, rig)
	stored201(t, rig.postBearer(t, actionsProject, rig.actionsToken(t, actionsProbeCalledClaims, workflowRefs(actionsCalledWorkflowPath)), actionsPassOf(actionsEnvoyGoCheck, actionsPullHead)))
	set := func(claim, value string) func(map[string]any) {
		return func(claims map[string]any) { claims[claim] = value }
	}
	newer := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath),
		set("repository_id", strconv.Itoa(specGitHubRepositoryID+1)), set("repository_owner_id", strconv.Itoa(specGitHubOwnerID+1)))
	refused := rig.postBearer(t, actionsProject, newer, actionsPassOf(actionsGoChecksCheck, actionsPullHead))
	if refusal := decodeBody[refusalAnswer](t, refused); refused.Code != http.StatusForbidden || refusal.Code != "REPOSITORY_ID_NOT_THE_PROJECTS" {
		t.Fatalf("a token of the ids GitHub answers now got %d %+v, want 403 REPOSITORY_ID_NOT_THE_PROJECTS", refused.Code, refusal)
	}
	rig.holds(t, 2)
}

// TestActionsTokenIsRefusedByEachCheck: each check of a result written with a GitHub Actions token
// refuses with its own code and writes nothing; each case is a token the route takes, a result it
// writes, but for the one way the case names, so without that check the case is answered
// otherwise. A token of another issuer is no GitHub Actions token: it is sent to the service-token
// verifier, as every JWT-shaped bearer was, which refuses its issuer. The other refusals of the
// verifier are a token minted for another audience and one whose exp has passed. Then the route's
// own, in its order: a run of another event than the four, a push of main and of a branch beside
// the merge bot's staging branches, workflow_dispatch and the
// pull_request_review run 47834167184 with GitHub's own claims; a workflow_ref that is not
// ci.yaml, and a job_workflow_ref at another ref than the run's; a run of another repository than
// the project's default, a run of the default repository's name whose repository_id or
// repository_owner_id is not the one Dispatch recorded when the default was set, as a repository
// another account registers under that name has, and a run of a project whose fill GitHub refused
// the App the read, which records nothing, so the fill reads again; a pull request into another
// branch than the repository's default branch,
// a pull_request token with an empty base_ref, and a pull request whose repository GitHub refuses
// Dispatch for good or does not answer for, so its default branch is not read; a result for
// another commit than the head_sha of the token's check run, the merge commit the pull request's
// run tested; a merge queue's, a scheduled run's and a staging push's check run whose head_sha is
// not the token's
// sha; a check run whose name maps to no job of the file the job ran, refused with JobOf's reason,
// a name two jobs of the file can make and a name whose job name two jobs of the file have; and a
// check whose test.job is not the job JobOf gives.
func TestActionsTokenIsRefusedByEachCheck(t *testing.T) {
	t.Parallel()
	pullRequest := workflowRefs(actionsCIWorkflowPath)
	set := func(claim string, value any) func(map[string]any) {
		return func(claims map[string]any) { claims[claim] = value }
	}
	for _, row := range []struct {
		name, base    string
		changes       []func(map[string]any)
		otherIssuer   bool
		github        func(*specGitHub)
		before        func(*testing.T, *actionsResultsRig)
		check, commit string
		status        int
		code, says    string
	}{
		{name: "a token of another issuer", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest}, otherIssuer: true,
			check: actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusUnauthorized, code: "OIDC_TOKEN_INVALID", says: "(issuer)"},
		{name: "a token for another audience", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest, set("aud", "another-audience")},
			check: actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusUnauthorized, code: "ACTIONS_TOKEN_AUDIENCE"},
		{
			name: "an expired token", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){pullRequest, func(claims map[string]any) {
				issued := time.Now().Add(-time.Hour)
				claims["iat"], claims["nbf"], claims["exp"] = issued.Unix(), issued.Add(-5*time.Minute).Unix(), issued.Add(5*time.Minute).Unix()
			}},
			check: actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusUnauthorized, code: "ACTIONS_TOKEN_EXPIRED",
		},
		{name: "a push run of main", base: actionsProbeOwnClaims, changes: []func(map[string]any){eventRun("push", "refs/heads/main", actionsScheduleCommit, actionsScheduleCheckRun)},
			check: actionsGoChecksCheck, commit: actionsScheduleCommit, status: http.StatusForbidden, code: "RUN_EVENT_REFUSED", says: "the event push at refs/heads/main"},
		{name: "a push run of a branch beside the merge bot's staging branches", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){eventRun("push", "refs/heads/automation/merge-bot-copy/1", actionsStagingCommit, actionsStagingCheckRun)},
			check:   actionsGoChecksCheck, commit: actionsStagingCommit, status: http.StatusForbidden, code: "RUN_EVENT_REFUSED",
			says: "the event push at refs/heads/automation/merge-bot-copy/1"},
		{name: "a workflow_dispatch run", base: actionsProbeOwnClaims, changes: []func(map[string]any){eventRun("workflow_dispatch", "refs/heads/main", actionsScheduleCommit, actionsScheduleCheckRun)},
			check: actionsGoChecksCheck, commit: actionsScheduleCommit, status: http.StatusForbidden, code: "RUN_EVENT_REFUSED", says: "the event workflow_dispatch"},
		{name: "a pull_request_review run, with the claims GitHub minted for one", base: actionsProbeReviewClaims,
			check: actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "RUN_EVENT_REFUSED", says: "the event pull_request_review"},
		{name: "a run that entered through a workflow that is not ci.yaml", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){pullRequest, set("workflow_ref", actionsRepository+"/.github/workflows/nightly.yaml@refs/pull/7706/merge")},
			check:   actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "WORKFLOW_NOT_CI"},
		{name: "a job of a file at another ref than the run's", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){pullRequest, set("job_workflow_ref", actionsRepository+"/"+actionsCIWorkflowPath+"@refs/heads/main")},
			check:   actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "WORKFLOW_NOT_CI"},
		{name: "a run of another repository", base: actionsProbeOwnClaims, changes: []func(map[string]any){set("repository", "cybermonklabs/legion-fork"), pullRequest},
			check: actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "REPOSITORY_NOT_THE_PROJECTS"},
		{name: "a run of the default repository's name whose repository_id is another repository's", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){pullRequest, set("repository_id", "1146927991")},
			check:   actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "REPOSITORY_ID_NOT_THE_PROJECTS",
			says: "this token's run is of the repository 1146927991 owned by 351170127, and the default repository of project LEGION, " + actionsRepository + ", is the repository 1146927990 owned by 351170127"},
		{name: "a run of the default repository's name whose repository_owner_id is another account's", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){pullRequest, set("repository_owner_id", "351170128")},
			check:   actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "REPOSITORY_ID_NOT_THE_PROJECTS",
			says: "this token's run is of the repository 1146927990 owned by 351170128"},
		{name: "a run of a project whose fill GitHub refused the App the read", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest},
			github: func(g *specGitHub) { g.repositoryStatus = http.StatusNotFound },
			before: func(t *testing.T, rig *actionsResultsRig) { forgetDefaultRepositoryIDs(t, rig); fillPass(t, rig) },
			check:  actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusServiceUnavailable, code: "REPOSITORY_IDS_UNREADABLE",
			says: "refuses Dispatch's GitHub App the repository (an App not installed there, or suspended)"},
		{name: "a pull request into another branch than the default branch", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest, set("base_ref", "feature")},
			check: actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "PULL_REQUEST_BASE_NOT_DEFAULT",
			says: `this token's pull request is into the branch "feature", and the default branch of ` + actionsRepository + ` is "main"`},
		{name: "a pull_request token with an empty base_ref", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest, set("base_ref", "")},
			check: actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "PULL_REQUEST_BASE_NOT_DEFAULT",
			says: `this token's pull request is into the branch "", and the default branch of ` + actionsRepository + ` is "main"`},
		{name: "a pull request whose repository GitHub does not show", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest},
			github: func(g *specGitHub) { g.repositoryStatus = http.StatusNotFound },
			check:  actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "DEFAULT_BRANCH_NOT_SHOWN",
			says: "GitHub refuses Dispatch the read of the repository " + actionsRepository},
		{name: "a pull request whose repository GitHub does not answer for", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest},
			github: func(g *specGitHub) { g.repositoryStatus = http.StatusBadGateway },
			check:  actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusServiceUnavailable, code: "DEFAULT_BRANCH_UNREADABLE",
			says: "GitHub did not answer the read of the repository " + actionsRepository},
		{name: "a result for the merge commit the pull request's run tested", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest},
			check: actionsGoChecksCheck, commit: actionsMergeCommit, status: http.StatusForbidden, code: "COMMIT_NOT_THE_CHECK_RUNS"},
		{name: "a pull request from a fork in the project's workflow", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest},
			github: func(g *specGitHub) { g.reportHeadRepositoryID = specGitHubRepositoryID + 1 },
			check:  actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "REPOSITORY_NOT_THE_PROJECTS",
			says: "whose head is in a fork"},
		{name: "a pull request whose head repository GitHub did not identify", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest},
			github: func(g *specGitHub) { g.reportHeadRepositoryOmitted = true },
			check:  actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "REPOSITORY_NOT_THE_PROJECTS"},
		{name: "a pull request whose workflow attempt names another head", base: actionsProbeOwnClaims, changes: []func(map[string]any){pullRequest},
			github: func(g *specGitHub) { g.reportAttemptHead = actionsOtherCommit },
			check:  actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS",
			says: "different pull request heads"},
		{name: "a merge queue's check run of another commit than the token's", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){queueRun, set("check_run_id", strconv.Itoa(actionsQueueStrayCheckRun))},
			check:   actionsGoChecksCheck, commit: actionsOtherCommit, status: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS"},
		{name: "a scheduled run's check run of another commit than the token's", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){scheduledRun, set("check_run_id", strconv.Itoa(actionsScheduleStrayCheckRun))},
			check:   actionsGoChecksCheck, commit: actionsOtherCommit, status: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS"},
		{name: "a staging push's check run of another commit than the token's", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){stagingRun, set("check_run_id", strconv.Itoa(actionsStagingStrayCheckRun))},
			check:   actionsGoChecksCheck, commit: actionsOtherCommit, status: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS"},
		{name: "a check run whose name is no job's", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){pullRequest, set("check_run_id", strconv.Itoa(actionsLintCheckRun))},
			check:   actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusConflict, code: "CHECK_RUN_NO_JOB",
			says: `no job of the workflow file can make a check run named "lint"`},
		{name: "a check run whose name two jobs of the file can make", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){workflowRefs(actionsTwoJobsPath), set("check_run_id", strconv.Itoa(actionsTwoJobsCheckRun))},
			check:   actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusConflict, code: "CHECK_RUN_TWO_JOBS",
			says: `"build (linux)" can be made by 2 jobs of the workflow file`},
		{name: "a check run whose job name two jobs of the file have", base: actionsProbeOwnClaims,
			changes: []func(map[string]any){workflowRefs(actionsSharedPath), set("check_run_id", strconv.Itoa(actionsSharedCheckRun))},
			check:   actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusConflict, code: "CHECK_RUN_JOB_NAME_SHARED",
			says: `which is the job name of 2 jobs of the workflow file`},
		{name: "a check of another job than the check run's", base: actionsProbeCalledClaims, changes: []func(map[string]any){workflowRefs(actionsCalledWorkflowPath)},
			check: actionsGoChecksCheck, commit: actionsPullHead, status: http.StatusConflict, code: "CHECK_NOT_THIS_JOBS", says: `the job "envoy-go / envoy-go"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			if row.github != nil {
				rig.github.mu.Lock()
				row.github(rig.github)
				rig.github.mu.Unlock()
			}
			if row.before != nil {
				row.before(t, rig)
			}
			token := rig.actionsToken(t, row.base, row.changes...)
			if row.otherIssuer {
				other := oidctest.New(t)
				claims := rig.actionsClaims(t, row.base, row.changes...)
				claims["iss"] = other.URL()
				token = other.Mint(t, other.PublishKey(t, "another-issuers-key"), claims)
			}
			refusal := rig.refusedWith(t, rig.postBearer(t, actionsProject, token, actionsPassOf(row.check, row.commit)), row.status, row.code)
			if !strings.Contains(refusal.Error, row.says) {
				t.Fatalf("the refusal %q does not say %q", refusal.Error, row.says)
			}
		})
	}
}

// TestActionsTokenBesideTheRoutesOtherCredentials: on a Dispatch that takes GitHub Actions tokens
// and service-account tokens, a broker's results token writes its run's result, and a verified
// service-account token is refused the route, as every credential but a CI job's is.
func TestActionsTokenBesideTheRoutesOtherCredentials(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	result := stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)))
	if p := result.Attestation.Predicate; p.Job != "go-checks" || p.Run.CheckRunID != strconv.Itoa(specResultsCheckRun) ||
		p.Recorder.Session != "ci-results:"+specResultsRepository+"/"+specResultsWorkflowPath {
		t.Fatalf("the results token's result is %+v, want the job go-checks of its check run %d under its session", p, specResultsCheckRun)
	}
	rig.holds(t, 1)
	service := rig.postBearer(t, actionsProject, rig.service.mint(t, serviceTokenAudience), actionsPassOf(actionsGoChecksCheck, actionsPullHead))
	if refusal := decodeBody[refusalAnswer](t, service); service.Code != http.StatusForbidden || refusal.Code != "RESULTS_SCOPE_REQUIRED" {
		t.Fatalf("a service-account token: status=%d body=%s, want 403 RESULTS_SCOPE_REQUIRED", service.Code, service.Body.String())
	}
	rig.holds(t, 1)
}

// holds fails the test unless spec_check_results holds want rows.
func (r *actionsResultsRig) holds(t *testing.T, want int) {
	t.Helper()
	if stored := r.stored(t); stored != want {
		t.Fatalf("spec_check_results holds %d rows, want %d", stored, want)
	}
}

// TestActionsTokenIsHeldToTheResultsRoute: a GitHub Actions token Dispatch takes is results-only,
// as a broker's results token is: every other route of /api/v1, a read of the results among them,
// and GET /ws/live answer it 403 RESULTS_ONLY_TOKEN before its handler, with one message that names
// the results route and, of the caller-introspection routes, only the public ones, which answer
// the token's caller as they answer anyone. On v2, only ActionsReport routes classify the bearer
// as an Actions token; the service-token verifier refuses it on /api/v2/me.
func TestActionsTokenIsHeldToTheResultsRoute(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
	var message string
	for _, path := range []string{"/api/v1/whoami", "/api/v1/projects/" + actionsProject + "/results?commit=" + actionsPullHead, "/ws/live"} {
		response := agentRequest(t, rig.handler, http.MethodGet, path, nil, token)
		refusal := decodeBody[refusalAnswer](t, response)
		if response.Code != http.StatusForbidden || refusal.Code != "RESULTS_ONLY_TOKEN" {
			t.Errorf("GET %s with a GitHub Actions token: status=%d body=%s, want 403 RESULTS_ONLY_TOKEN", path, response.Code, response.Body.String())
		}
		if message == "" {
			message = refusal.Error
		} else if refusal.Error != message {
			t.Errorf("GET %s refusal message %q differs from GET /api/v1/whoami's %q", path, refusal.Error, message)
		}
	}
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		if route.ResultsScope && !strings.Contains(message, name) {
			t.Errorf("the refusal %q does not name %s, which the token may call", message, name)
		}
		if !route.CallerIntrospection {
			continue
		}
		if route.Auth != authPublic {
			if strings.Contains(message, name) {
				t.Errorf("the refusal %q names %s, a caller-introspection route that reads a credential Dispatch never takes the token as", message, name)
			}
			continue
		}
		if !strings.Contains(message, name) {
			t.Errorf("the refusal %q does not name %s, a public caller-introspection route", message, name)
		}
		if route.Method == http.MethodGet {
			if read := agentRequest(t, rig.handler, http.MethodGet, route.Pattern, nil, token); read.Code != http.StatusOK {
				t.Errorf("%s with a GitHub Actions token: status=%d body=%s, want 200, as the refusal says", name, read.Code, read.Body.String())
			}
		}
	}
	v2 := agentRequest(t, rig.handler, http.MethodGet, "/api/v2/me", nil, token)
	if refusal := decodeBody[refusalAnswer](t, v2); v2.Code != http.StatusUnauthorized || refusal.Code != "OIDC_TOKEN_INVALID" {
		t.Errorf("GET /api/v2/me with a GitHub Actions token: status=%d body=%s, want 401 OIDC_TOKEN_INVALID", v2.Code, v2.Body.String())
	}
	if written := rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead)); written.Code != http.StatusCreated {
		t.Fatalf("the results route with the same token: status=%d body=%s, want 201", written.Code, written.Body.String())
	}
}

// TestActionsTokenRefusalNamesNoRouteThatReadsTheToken: on a route table that also holds the
// caller-introspection routes that read a credential (futureIntrospectionRoutes), the refusal a
// GitHub Actions token gets names the allowed writes but no private caller-introspection route,
// since only v2 ActionsReport routes classify that token. A broker results token reaches them.
func TestActionsTokenRefusalNamesNoRouteThatReadsTheToken(t *testing.T) {
	t.Parallel()
	future := futureIntrospectionRoutes()
	routes := append(readOnlyTable(), future...)
	actions, results := actionsTokenRefusal(routes), resultsOnlyRefusal(routes)
	for _, route := range routes {
		if name := route.Method + " " + route.Pattern; route.ResultsScope && !strings.Contains(actions, name) {
			t.Errorf("the Actions token's refusal %q does not name %s, which the token may call", actions, name)
		}
	}
	for _, route := range future {
		name := route.Method + " " + route.Pattern
		if strings.Contains(actions, name) {
			t.Errorf("the Actions token's refusal %q names %s, which reads a credential Dispatch never takes the token as", actions, name)
		}
		if !strings.Contains(results, name) {
			t.Errorf("the results token's refusal %q does not name %s, which that token may call", results, name)
		}
	}
}

// TestActionsTokenRejectsMalformedClaims: a GitHub Actions token whose issuer, signature, audience
// and expiry Dispatch takes, but one claim of whose run is not in the form GitHub writes it
// (actionsRunOf), is refused 401 ACTIONS_TOKEN_INVALID, naming the claim and never quoting its
// value, and nothing is written. Each row is the token of the pull request's job of ci.yaml that
// TestActionsTokenWritesTheResultOfItsCheckRun writes with, but for one claim: a commit that is not
// a whole Git commit ID (sha, workflow_sha, job_workflow_sha); a run, an attempt or a check run
// that is not a positive decimal number a signed 64-bit integer holds, with no sign and no leading
// zero (run_id, run_attempt, check_run_id); and each claim of the run that must be a non-empty
// string, left out of the token (repository, workflow_ref, job_workflow_ref, ref, event_name,
// runner_environment).
func TestActionsTokenRejectsMalformedClaims(t *testing.T) {
	t.Parallel()
	type malformed struct {
		claim string
		// value is the claim's value in the token; a row with no value leaves the claim out.
		value string
	}
	rows := []malformed{
		{claim: "sha", value: strings.ToUpper(actionsMergeCommit)},
		{claim: "workflow_sha", value: actionsMergeCommit[:39]},
		{claim: "job_workflow_sha", value: actionsMergeCommit + "0"},
		{claim: "run_id", value: "047761148249"},
		{claim: "run_attempt", value: "-1"},
		{claim: "check_run_id", value: "9223372036854775808"},
	}
	for _, claim := range []string{"repository", "workflow_ref", "job_workflow_ref", "ref", "event_name", "runner_environment"} {
		rows = append(rows, malformed{claim: claim})
	}
	rig := newActionsResultsRig(t)
	for _, row := range rows {
		name := "a token whose " + row.claim + " claim is " + row.value
		if row.value == "" {
			name = "a token with no " + row.claim + " claim"
		}
		t.Run(name, func(t *testing.T) {
			token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) {
				if row.value == "" {
					delete(claims, row.claim)
				} else {
					claims[row.claim] = row.value
				}
			})
			refusal := rig.refusedWith(t, rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead)),
				http.StatusUnauthorized, "ACTIONS_TOKEN_INVALID")
			if !strings.Contains(refusal.Error, row.claim) {
				t.Errorf("the refusal %q does not identify the claim %q", refusal.Error, row.claim)
			}
			if row.value != "" && strings.Contains(refusal.Error, row.value) {
				t.Errorf("the refusal %q quotes the claim's value %q", refusal.Error, row.value)
			}
		})
	}
}

// TestActionsTokenRejectsAnUnpublishedSigningKey: a GitHub Actions token whose claims Dispatch
// takes, signed by a key GitHub's issuer does not publish, is refused 401 ACTIONS_TOKEN_INVALID as
// a signature fault, and nothing is written: a key under a key id the issuer publishes no key
// under, and another key under the key id of the key it publishes. The same claims signed with the
// published key then write the result, so the key alone was refused.
func TestActionsTokenRejectsAnUnpublishedSigningKey(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	claims := rig.actionsClaims(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
	body := actionsPassOf(actionsGoChecksCheck, actionsPullHead)
	for _, row := range []struct{ name, kid string }{
		{"a key under a key id the issuer publishes no key under", "a-key-github-never-published"},
		{"another key under the key id of the key the issuer publishes", rig.signing.KeyID()},
	} {
		t.Run(row.name, func(t *testing.T) {
			token := rig.issuer.Mint(t, oidctest.NewKey(t, row.kid), claims)
			refusal := rig.refusedWith(t, rig.postBearer(t, actionsProject, token, body), http.StatusUnauthorized, "ACTIONS_TOKEN_INVALID")
			if want := "(signature)"; !strings.Contains(refusal.Error, want) {
				t.Errorf("the refusal %q does not say %q", refusal.Error, want)
			}
		})
	}
	stored201(t, rig.postBearer(t, actionsProject, rig.issuer.Mint(t, rig.signing, claims), body))
	rig.holds(t, 1)
}

// TestActionsTokenCannotBeVerifiedWhileIssuerUnavailable: while GitHub's issuer does not answer
// the read of its discovery document, or of its key set, Dispatch cannot judge a GitHub Actions
// token, so it answers 503 ACTIONS_ISSUER_UNAVAILABLE and not the 401 of a token it refused, and
// writes nothing. The token is one the route takes from an issuer that answers
// (TestActionsTokenWritesTheResultOfItsCheckRun).
func TestActionsTokenCannotBeVerifiedWhileIssuerUnavailable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		fail func(*oidctest.Issuer)
	}{
		{"its discovery document", func(issuer *oidctest.Issuer) { issuer.FailDiscovery(http.StatusServiceUnavailable) }},
		{"its key set", func(issuer *oidctest.Issuer) { issuer.FailKeys(http.StatusServiceUnavailable) }},
	} {
		t.Run("an issuer that does not answer the read of "+row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			row.fail(rig.issuer)
			token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
			rig.refusedWith(t, rig.postBearer(t, actionsProject, token, actionsPassOf(actionsGoChecksCheck, actionsPullHead)),
				http.StatusServiceUnavailable, "ACTIONS_ISSUER_UNAVAILABLE")
		})
	}
}
