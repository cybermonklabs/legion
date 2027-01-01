//go:build testhooks

// A check whose ci_repo names a parent repository reads, at the parent's pull request whose head is
// a fork's commit, the parent's CI record. Where that record proves the check's job absent, the
// tester's pass is a CI-absent fallback: Dispatch writes it after it verifies the absence in the
// parent's record, the readers count it until a counted run of the job in the parent supersedes it,
// and one written before the roll under the parent's repository keeps its key and standing.
package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// parentAbsenceChecks holds pa, a check CI proves whose ci_repo names the parent, and ro, a check CI
// does not prove whose ci_repo names the parent: the control, whose recorded pass names the fork.
var parentAbsenceChecks = apitest.CheckStatesBlock("pa", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixParent+`"`, "The parent runs the unit job.") + "\n" +
	apitest.CheckStatesBlock("ro", apitest.CiCheckOrdinary+` ci_repo="`+matrixParent+`"`, "The tester reads the parent's change.")

// parentAbsenceModes is the two CI servings a fallback is verified and read in: Dispatch's own CI
// record (event) and, before the serving switch, the listener's (listener).
var parentAbsenceModes = []struct {
	name     string
	listener bool
}{{"event", false}, {"listener", true}}

// parentAbsenceRecords is the listener's CI record: one state of a repository's pull request at a
// commit, by its key; a read of any other key holds nothing. beforeRead, where set, runs before each
// read.
type parentAbsenceRecords struct {
	mu         sync.Mutex
	states     map[string]cirecord.State
	beforeRead func(context.Context)
}

func parentAbsenceKey(owner, repo, number, sha string) string {
	return strings.ToLower(owner+"/"+repo) + "#" + number + "@" + sha
}

func (r *parentAbsenceRecords) Head(ctx context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	r.mu.Lock()
	hook := r.beforeRead
	r.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state, held := r.states[parentAbsenceKey(owner, repo, number, sha)]
	return state, held, nil
}

func (r *parentAbsenceRecords) armBeforeRead(hook func(context.Context)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.beforeRead = hook
}

func (r *parentAbsenceRecords) set(state cirecord.State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states == nil {
		r.states = map[string]cirecord.State{}
	}
	r.states[parentAbsenceKey(state.Owner, state.Repo, state.Number, state.SHA)] = state
}

// parentAbsenceRun is a completed run of name in suite 100 with conclusion; the caller gives its id.
func parentAbsenceRun(name, conclusion string) cirecord.Check {
	return cirecord.Check{Name: name, AppID: contracts.GithubActionsAppID, SuiteID: "100", Status: "completed",
		Conclusion: conclusion, StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt}
}

// parentAbsenceJob is checkStatesJob's completed run in suite 100: the fork's success, run 902, or
// the parent's failure, run 912.
func parentAbsenceJob(conclusion string) cirecord.Check {
	job := parentAbsenceRun(apitest.CheckStatesJob, conclusion)
	job.CheckRunID = 902
	if conclusion == "failure" {
		job.CheckRunID = 912
	}
	return job
}

// parentAbsenceState is the listener's settled record of repo's pull request #70 at eachHeadH1, each
// of whose runs completed in suite 100, a pull_request workflow: lint's success, run 911, and each of
// jobs.
func parentAbsenceState(repo string, jobs ...cirecord.Check) cirecord.State {
	owner, name, _ := strings.Cut(repo, "/")
	lint := parentAbsenceRun("lint", "success")
	lint.CheckRunID = 911
	state := cirecord.State{Owner: owner, Repo: name, Number: "70", SHA: apitest.EachHeadH1, RunsWhole: true,
		Checks: map[string]cirecord.Check{"lint": lint}, SuiteFacts: apitest.BridgeSuiteFacts()}
	for _, job := range jobs {
		state.Checks[job.Name] = job
	}
	state.SettledHash = state.Hash()
	return state
}

// parentAbsenceRig is the parent matrix's rig for an issue in the fork that links the installed
// parent's pull request #70, whose head is the fork's commit eachHeadH1. The parent's CI record at
// the head is complete and holds no run of checkStatesJob, and the fork's holds its success, run
// 902. records is the listener's record in the listener mode, and nil in the event mode, where the
// results route, the settler and the gate read Dispatch's own record.
type parentAbsenceRig struct {
	*parentMatrixRig
	records *parentAbsenceRecords
}

func newParentAbsenceRig(t *testing.T, listener bool) *parentAbsenceRig {
	t.Helper()
	return newParentAbsenceRigOf(t, listener, parentAbsenceChecks, true, true)
}

// newParentAbsenceRigOf is the rig of checks, whose parent's CI record at the head holds lint's
// success where parentFact is true and nothing where it is false, and whose fork's record holds
// checkStatesJob's success, run 902, where forkSuccess is true, and else lint's success alone, which
// proves the job absent there.
func newParentAbsenceRigOf(t *testing.T, listener bool, checks string, parentFact, forkSuccess bool) *parentAbsenceRig {
	t.Helper()
	if !listener {
		r := &parentAbsenceRig{parentMatrixRig: newParentMatrixRig(t, checks)}
		r.seedParentHead(t, matrixShapes[0], matrixHolders[1])
		if parentFact {
			r.Ci.Webhook(matrixParent, apitest.EachHeadH1, "lint", 911, "completed", "success", apitest.CiRunCompletedAt)
		}
		if forkSuccess {
			r.Ci.Webhook(matrixFork, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
		} else {
			r.Ci.Webhook(matrixFork, apitest.EachHeadH1, "lint", 921, "completed", "success", apitest.CiRunCompletedAt)
		}
		return r
	}
	r := newParentAbsenceListenerRig(t, checks, true)
	r.seedParentHead(t, matrixShapes[0], matrixHolders[1])
	if parentFact {
		r.records.set(parentAbsenceState(matrixParent))
	}
	if forkSuccess {
		r.records.set(parentAbsenceState(matrixFork, parentAbsenceJob("success")))
	} else {
		r.records.set(parentAbsenceState(matrixFork))
	}
	return r
}

func newParentAbsenceListenerRig(t *testing.T, checks string, parentInstalled bool) *parentAbsenceRig {
	t.Helper()
	records := &parentAbsenceRecords{}
	rig := testserver.NewCheckStatesRigOf(t, checks, apitest.CheckStatesRigOptions{}, apitest.SettlerServerOptions{CiRecords: records}, nil)
	mux := parentAbsenceGitHub(rig)
	if !parentInstalled {
		mux.HandleFunc("GET /repos/"+matrixParent+"/installation", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
	}
	github := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	options := testserver.TestServerOptions{Store: rig.Database}
	options.App = &auth.AppConfig{ClientID: "Iv1.route", PEM: apitest.FixtureAppPEM(t)}
	options.GithubAPIBase = github.URL()
	options.StagedCI, options.CiRecords = true, records
	route, _, deps, served := testserver.NewRegisteredTestServer(t, options)
	return &parentAbsenceRig{
		parentMatrixRig: &parentMatrixRig{CheckStatesRig: rig, route: route, served: served, gate: apiMoveDelivery.NewGateReader(deps, nil)},
		records:         records,
	}
}

// parentAbsenceGitHub is GitHub as the results route's server reads it in the listener mode: the App
// is installed on every repository, each pull request is the one the rig's database holds, and each
// commit lists no check run.
func parentAbsenceGitHub(rig *testserver.CheckStatesRig) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"diverged"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		number, _ := strconv.Atoi(r.PathValue("number"))
		var state, head string
		err := rig.Database.Pool.QueryRow(r.Context(),
			`select state, head_sha from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`, repo, number).Scan(&state, &head)
		if errors.Is(err, pgx.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		payload := map[string]any{"number": number, "state": "open", "merged": state == "merged", "head": map[string]any{"sha": head, "ref": "legion/work"},
			"base": map[string]any{"ref": "main"}}
		if state != "open" {
			payload["state"] = "closed"
		}
		body, _ := json.Marshal(payload)
		_, _ = w.Write(body)
	})
	return mux
}

// failParent adds a counted run of checkStatesJob to the parent's CI record at the head, its failure,
// run 912.
func (r *parentAbsenceRig) failParent() {
	if r.records == nil {
		r.Ci.Webhook(matrixParent, apitest.EachHeadH1, apitest.CheckStatesJob, 912, "completed", "failure", apitest.CiRunCompletedAt)
		return
	}
	r.records.set(parentAbsenceState(matrixParent, parentAbsenceJob("failure")))
}

// recordFallback is the tester's pass of pa at the head, written through the results route.
func (r *parentAbsenceRig) recordFallback(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return r.recordFallbackOf(t, "pa")
}

// recordFallbackOf is the tester's pass of check at the head, written through the results route.
func (r *parentAbsenceRig) recordFallbackOf(t *testing.T, check string) *httptest.ResponseRecorder {
	t.Helper()
	return testserver.RecordResult(t, r.route, r.Issue, apitest.ResultBody(check, "pass", apitest.EachHeadH1, map[string]any{"role": "tester"}))
}

var (
	parentAbsenceCounted = matrixAnswers{route: "subject " + stateLine(routeYes), settler: "state " + stateLine(routeYes), gate: "not failing"}
	parentAbsenceFailed  = matrixAnswers{route: "subject " + stateLine(parentCIFail), settler: "state " + stateLine(parentCIFail), gate: "failing"}
	parentAbsenceControl = matrixAnswers{route: "subject " + stateLine(routeNoResult), settler: "state " + stateLine(routeNoResult), gate: "failing"}
)

// wantParentAbsence settles r's issue and reads it at every reader: pa must answer pa, and ro, the
// control, no result, since a recorded pass that names the fork stands nowhere under a parent's
// ci_repo.
func wantParentAbsence(t *testing.T, r *parentAbsenceRig, when string, pa matrixAnswers) {
	t.Helper()
	r.settle(t)
	got := r.readAll(t)
	if got["pa"] != pa {
		t.Errorf("%s: pa reads %+v, want %+v", when, got["pa"], pa)
	}
	if got["ro"] != parentAbsenceControl {
		t.Errorf("control, %s: ro reads %+v, want %+v", when, got["ro"], parentAbsenceControl)
	}
}

// wantParentAbsenceSuperseded requires the parent's run 912 to have superseded result id as a failure.
func wantParentAbsenceSuperseded(t *testing.T, r *parentAbsenceRig, id string) {
	t.Helper()
	var superseded int16
	var run int64
	if err := r.Database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid`, id).
		Scan(&superseded, &run); err != nil {
		t.Fatalf("read the CI authority of result %s: %v", id, err)
	}
	if superseded != int16(checkkit.CiSupersededFailureForTest) || run != 912 {
		t.Errorf("result %s is superseded %d by run %d, want %d by the parent's run 912", id, superseded, run, checkkit.CiSupersededFailureForTest)
	}
}

// storedParentAbsence stores the tester's CI-absent pass of check at commit with commit_repo repo, as
// the results writer stored one before the roll; it returns the result's id.
func storedParentAbsence(t *testing.T, rig *testserver.CheckStatesRig, check, commit, repo string) string {
	t.Helper()
	var id string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor, commit_repo, ci_absent)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'pass', 0,
			'{"kind":"user","id":"alice"}'::jsonb, $5, true
		from document_blocks where artifact_id = $3::uuid and block_id = $4
		returning id::text`,
		rig.Issue, commit, rig.Verification, check, repo).Scan(&id); err != nil {
		t.Fatalf("store the tester's CI-absent pass of %s at %s in %s: %v", check, commit, repo, err)
	}
	return id
}

// TestAParentScopedFallbackAtAnInstalledParentsHeadIsVerifiedInAndSupersededByTheParentsRecord: the
// tester's pass of pa at the head of the installed parent's pull request the issue links is written,
// as main wrote it, once Dispatch verifies the job's absence in the parent's CI record, the record pa
// reads there, though the fork's record holds a success of the job. It is stored CI-absent under the
// head's commit repository, the fork, which names the head at every reader, and the results route,
// the check states settler and the merge gate each count it. A counted failure of the job in the
// parent's record then supersedes it: each reader answers that failure, the result is marked
// superseded by the parent's run, and a new pass is refused. In both CI servings.
//
// Control: ro, whose recorded pass names the fork, stands at no reader (review round 1, finding 4).
//
// Mutants: the writer reads the fork's subject alone (M-WriterSkipsTheParentsRecord), or verifies
// the absence in the fork's record (M-AbsenceInTheForksRecord); a parent's ci_repo keeps the fallback
// from standing at the results route (M-RouteScopeRefusesFallback), at the gate
// (M-GateScopeRefusesFallback) or at the settler (M-SettlerScopeRefusesFallback); the results route
// reads the fork's listener record for the fallback (M-RouteBridgeReadsTheForksRecord).
func TestAParentScopedFallbackAtAnInstalledParentsHeadIsVerifiedInAndSupersededByTheParentsRecord(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r := newParentAbsenceRig(t, mode.listener)
			response := r.recordFallback(t)
			if response.Code != http.StatusCreated {
				t.Fatalf("the tester's pass where the parent's record proves the job absent: status=%d body=%s, want 201",
					response.Code, response.Body.String())
			}
			id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
			var repo *string
			var absent bool
			if err := r.Database.Pool.QueryRow(t.Context(), `select commit_repo, ci_absent from check_results where id = $1::uuid`, id).
				Scan(&repo, &absent); err != nil {
				t.Fatalf("read result %s: %v", id, err)
			}
			if repo == nil || *repo != matrixFork || !absent {
				t.Errorf("result %s is stored with commit_repo %v and ci_absent %t, want %q and true", id, repo, absent, matrixFork)
			}
			storedResult(t, r.CheckStatesRig, "ro", "tester", "pass", apitest.EachHeadH1, matrixFork)
			wantParentAbsence(t, r, "while the parent's record holds no run of the job", parentAbsenceCounted)

			r.failParent()
			wantParentAbsence(t, r, "after the parent's counted failure", parentAbsenceFailed)
			wantParentAbsenceSuperseded(t, r, id)
			response = r.recordFallback(t)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
				t.Errorf("a new pass after the parent's counted failure: status=%d body=%s, want 409 CHECK_PROVED_BY_CI",
					response.Code, response.Body.String())
			}
		})
	}
}

// TestAParentScopedFallbackRecordedAsTheParentsBeforeTheRollKeepsItsKeyAndStanding: main named the
// head of an installed parent's pull request the issue links by the parent, so it stored the tester's
// CI-absent pass of pa there with commit_repo the parent. That result keeps its standing at the head,
// now named by the fork: the results route, the settler and the gate each count it while the
// parent's record proves the job absent. A counted failure of the job in the parent's record
// supersedes it under the parent's key, as main marked it, so each reader answers the failure; and,
// in the listener's serving, where the record then loses the run, the writer still refuses a new
// pass, since the parent's run already superseded one at the head.
//
// Control: ro, whose recorded pass names the fork, stands at no reader (review round 1, finding 4).
//
// Mutants: the reader does not carry the result's key to the fork (M-PreRollKeyNotCarried), or marks
// and reads supersession under the fork's key alone (M-SupersessionUnderTheForkAlone); a parent's
// ci_repo keeps the fallback from standing (M-RouteScopeRefusesFallback,
// M-SettlerScopeRefusesFallback).
func TestAParentScopedFallbackRecordedAsTheParentsBeforeTheRollKeepsItsKeyAndStanding(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r := newParentAbsenceRig(t, mode.listener)
			id := storedParentAbsence(t, r.CheckStatesRig, "pa", apitest.EachHeadH1, matrixParent)
			storedResult(t, r.CheckStatesRig, "ro", "tester", "pass", apitest.EachHeadH1, matrixFork)
			wantParentAbsence(t, r, "while the parent's record holds no run of the job", parentAbsenceCounted)

			r.failParent()
			wantParentAbsence(t, r, "after the parent's counted failure", parentAbsenceFailed)
			wantParentAbsenceSuperseded(t, r, id)
			if r.records == nil {
				return
			}
			r.records.set(parentAbsenceState(matrixParent))
			response := r.recordFallback(t)
			if code, detail := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" ||
				!strings.Contains(detail, "already observed a counted CI run") {
				t.Errorf("a new pass once the parent's run superseded the result: status=%d body=%s, want 409 CHECK_PROVED_BY_CI for the counted run",
					response.Code, response.Body.String())
			}
		})
	}
}

func newSharedParentAbsenceRig(t *testing.T, listener bool, checks string) *parentAbsenceRig {
	t.Helper()
	r := newParentAbsenceRigOf(t, listener, checks, true, true)
	apitest.WriteHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, "open", "")
	r.Exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = 4243
		where repo = $2 and number = 71`, matrixThird, matrixParent)
	r.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		r.Issue, "https://github.com/"+matrixParent+"/pull/71")
	if r.records != nil {
		r.records.set(siblingListenerRecord(matrixParent))
	}
	return r
}

func wantSharedParentAbsence(t *testing.T, r *parentAbsenceRig, id string) {
	t.Helper()
	wantResults := []string{id}
	stands := apitest.CheckOf(t, apitest.ReadResults(t, r.route, r.Issue), "pa").PassStands
	if stands.Answer != model.PassStandsYes || len(stands.Subjects) != 2 {
		t.Errorf("unnamed results answer %q with %d subjects, want yes at both parent pull requests: %+v",
			stands.Answer, len(stands.Subjects), stands.Subjects)
	}

	r.Owe(t, r.Issue)
	events := apitest.EventsOfCheck(testserver.SettleOwed(t, r.CheckStatesRig), "pa", apitest.EachHeadH1)
	for _, pull := range []struct {
		fork   string
		number int
	}{{matrixFork, 70}, {matrixThird, 71}} {
		if !slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
			basis := subject.Basis
			return basis.Repo == matrixParent && basis.Commit == apitest.EachHeadH1 &&
				basis.PullRequest != nil && *basis.PullRequest == pull.number &&
				subject.Answer == model.PassStandsYes && slices.Equal(subject.Results, wantResults)
		}) {
			t.Errorf("unnamed results at %s#%d: want yes on result %s, got subjects %+v",
				matrixParent, pull.number, id, stands.Subjects)
		}
		row, held := apitest.PublishedRow(t, r.Database, r.Issue, pull.fork, apitest.EachHeadH1, "pa")
		if !held || row.State != model.PassStandsYes {
			t.Errorf("settled state at %s@%s is %+v (held %t), want yes", pull.fork, apitest.EachHeadH1, row, held)
		}
		at := eventsAt(events, pull.fork, apitest.EachHeadH1)
		if len(at) != 1 {
			t.Errorf("settler published %d events at %s@%s for pa, want one yes on result %s",
				len(at), pull.fork, apitest.EachHeadH1, id)
		} else if event := at[0]; event.State() != model.PassStandsYes || !slices.Equal(event.Payload.Results, wantResults) ||
			!slices.Equal(event.Payload.PullRequests, []int{pull.number}) {
			t.Errorf("settler published %s, want yes on result %s at %s#%d", event.Raw, id, matrixParent, pull.number)
		}
	}

	named := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pa").PassStands
	if named.Answer != model.PassStandsYes || named.Commit != apitest.EachHeadH1 || !slices.Equal(named.Results, wantResults) {
		t.Errorf("results naming commit %s answer %q at %s on results %v, want yes at that commit on result %s",
			apitest.EachHeadH1, named.Answer, named.Commit, named.Results, id)
	}

	var sha, repo, role, verdict string
	var absent bool
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select commit_sha, coalesce(commit_repo, ''), role, verdict, ci_absent
		from check_results where id = $1::uuid and issue_key = $2 and check_block_id = 'pa'`, id, r.Issue).
		Scan(&sha, &repo, &role, &verdict, &absent); err != nil {
		t.Fatalf("read the stored result %s for pa on %s: %v", id, r.Issue, err)
	}
	if sha != apitest.EachHeadH1 || repo != matrixParent || role != "tester" || verdict != "pass" || !absent {
		t.Errorf("result %s stored %s %s at %s@%s with ci_absent=%t, want tester pass at %s@%s with ci_absent=true",
			id, role, verdict, repo, sha, absent, matrixParent, apitest.EachHeadH1)
	}
}

func TestParentScopedFallbackStoredUnderTheParentStandsAtBothForksSharedCommit(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r := newSharedParentAbsenceRig(t, mode.listener, parentAbsenceChecks)
			id := storedParentAbsence(t, r.CheckStatesRig, "pa", apitest.EachHeadH1, matrixParent)
			wantSharedParentAbsence(t, r, id)
		})
	}
}

func TestParentScopedFallbackAtTwoForksSharedCommitIsRecordedUnderTheParent(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r := newSharedParentAbsenceRig(t, mode.listener, parentAbsenceChecks)

			response := r.recordFallback(t)
			if response.Code != http.StatusCreated {
				t.Fatalf("record the parent-scoped tester pass at the two forks' shared commit: status=%d body=%s, want 201",
					response.Code, response.Body.String())
			}
			id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
			wantSharedParentAbsence(t, r, id)
		})
	}
}

func TestMixedCaseParentScopedFallbackUsesCanonicalKeyAtTwoForksSharedCommit(t *testing.T) {
	t.Parallel()
	const spelledParent = "Acme-Upstream/Widgets"
	checks := apitest.CheckStatesBlock("pa", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+spelledParent+`"`, "The parent runs the unit job.")
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r := newSharedParentAbsenceRig(t, mode.listener, checks)
			r.Exec(t, `update pull_request_heads set repo = $1 where repo = $2 and number in (70, 71)`, spelledParent, matrixParent)

			response := r.recordFallback(t)
			if response.Code != http.StatusCreated {
				t.Fatalf("POST results for the parent-scoped pass: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
			id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
			requireAbsenceResultAt(t, r, id, matrixParent)
			named := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pa").PassStands
			if named.Answer != "yes" || !slices.Equal(named.Results, []string{id}) {
				t.Errorf("before the counted run, the named read answers %+v, want yes on fallback %s", named, id)
			}

			r.failParent()
			r.settle(t)
			wantParentAbsenceSuperseded(t, r, id)
			failed := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pa")
			if failed.PassStands.Answer != "no" || slices.Contains(failed.PassStands.Results, id) ||
				failed.CI == nil || failed.CI.State != model.CIStateFail || failed.CI.Result != "ci-run:912" {
				t.Errorf("with the counted run, the named read answers %+v with CI %+v, want no on failed run 912", failed.PassStands, failed.CI)
			}

			if r.records != nil {
				r.records.set(parentAbsenceState(matrixParent))
			} else {
				r.Exec(t, `with removed_run as (
					delete from ci_check_runs where check_run_id = 912
				), removed_workflow as (
					delete from ci_workflow_runs where check_suite_id = 912
				)
				delete from ci_check_suites where check_suite_id = 912`)
			}
			r.settle(t)
			for _, fork := range []string{matrixFork, matrixThird} {
				row, held := apitest.PublishedRow(t, r.Database, r.Issue, fork, apitest.EachHeadH1, "pa")
				if !held || row.State == "yes" {
					t.Errorf("after removing run 912, the settler publishes %+v at %s (held %t), want the fallback to stay superseded", row, fork, held)
				}
			}
			named = apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pa").PassStands
			if named.Answer == "yes" || slices.Contains(named.Results, id) {
				t.Errorf("after removing run 912, the named read answers %+v, want fallback %s to stay superseded", named, id)
			}
			response = r.recordFallback(t)
			if code, detail := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" ||
				!strings.Contains(detail, "already observed a counted CI run") {
				t.Errorf("POST results after removing run 912: status=%d body=%s, want 409 CHECK_PROVED_BY_CI for the counted run",
					response.Code, response.Body.String())
			}
		})
	}
}

func TestForkScopedFallbackStandsAtTheFormerHeadsOfAnUninstalledParent(t *testing.T) {
	t.Parallel()
	const check = "unit"
	const head = apitest.EachHeadH1
	checks := apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixFork+`"`, "The fork runs the unit job.")
	r := newParentAbsenceListenerRig(t, checks, false)
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
	movedAt := time.Now().Add(time.Hour)
	for _, number := range []int{70, 71} {
		apitest.WriteHead(t, r.Database, matrixParent, number, head, "open", r.Issue)
		pushHead(t, r.Database, matrixParent, number, head, eachHeadH2, r.Issue, movedAt)
	}
	r.Exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242, read_via = $1
		where repo = $2 and number in (70, 71)`, matrixFork, matrixParent)
	var former int
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select count(*) from pull_request_former_heads f join pull_request_heads h using (repo, number)
		where f.repo = $1 and f.number in (70, 71) and f.head_sha = $2
			and h.head_sha = $3 and h.read_via = $4 and h.state = 'open'`,
		matrixParent, head, eachHeadH2, matrixFork).Scan(&former); err != nil || former != 2 {
		t.Fatalf("fixture: %d open parent pull requests read through the fork moved from %s to %s, want 2 (err=%v)",
			former, head, eachHeadH2, err)
	}
	r.records.set(parentAbsenceState(matrixFork))
	r.records.set(siblingListenerRecord(matrixFork))

	response := r.recordFallbackOf(t, check)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST results at %s after both parent pull requests moved: status=%d body=%s, want 201", head, response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	requireAbsenceResultAt(t, r, id, matrixFork)
	r.Owe(t, r.Issue)
	events := eventsAt(apitest.EventsOfCheck(testserver.SettleOwed(t, r.CheckStatesRig), check, head), matrixFork, head)
	if len(events) != 1 || events[0].State() != "yes" || !slices.Equal(events[0].Payload.Results, []string{id}) ||
		!slices.Equal(events[0].Payload.PullRequests, []int{70, 71}) {
		t.Errorf("the settler publishes %+v at %s, want one yes on fallback %s for pull requests 70 and 71", events, head, id)
	}
	named := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, head), check)
	if named.PassStands.Answer != "yes" || named.PassStands.Commit != head || !slices.Equal(named.PassStands.Results, []string{id}) {
		t.Errorf("GET results?at=%s answers %+v with CI %+v, want yes on fallback %s verified by the former pull requests",
			head, named.PassStands, named.CI, id)
	}

	r.records.set(siblingListenerRecord(matrixFork, parentAbsenceJob("failure")))
	failed := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, head), check)
	if failed.PassStands.Answer != "no" || slices.Contains(failed.PassStands.Results, id) ||
		failed.CI == nil || failed.CI.State != model.CIStateFail || failed.CI.Result != "ci-run:912" {
		t.Errorf("GET results?at=%s after former #71 fails answers %+v with CI %+v, want no on failed run 912",
			head, failed.PassStands, failed.CI)
	}
}

func requireAbsenceResultAt(t *testing.T, r *parentAbsenceRig, id, wantRepo string) {
	t.Helper()
	var repo, head string
	var absent bool
	if err := r.Database.Pool.QueryRow(t.Context(), `select coalesce(commit_repo, ''), commit_sha, ci_absent from check_results where id = $1::uuid`, id).
		Scan(&repo, &head, &absent); err != nil {
		t.Fatalf("read fallback %s: %v", id, err)
	}
	if repo != wantRepo || head != apitest.EachHeadH1 || !absent {
		t.Fatalf("fallback %s stored at %q@%s with ci_absent=%t, want %q@%s with ci_absent=true",
			id, repo, head, absent, wantRepo, apitest.EachHeadH1)
	}
}
