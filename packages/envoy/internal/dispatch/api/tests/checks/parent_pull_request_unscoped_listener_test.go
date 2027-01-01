//go:build testhooks

// Before the CI serving switch, a check CI proves that names no ci_repo reads, at the head of an
// installed parent's pull request whose head is a fork's commit, the listener's record of the
// parent's pull request, as main read it: main named that head by the parent (its row's read_via
// is null) and read the parent's record there. A CI-absent pass of the check is verified in, counts
// under and is superseded by that record, and one main's writer stored under the parent keeps its
// standing.
//
// The file uses only main's test surface, so it compiles and passes on main (ef9cbf33) alone. A row
// of this branch also holds its head's repository (pull_request_heads.head_repo, which main lacks);
// the file sets it where the column exists, so the row is main's installed-parent shape on main and
// this branch's on the branch. Main publishes a check's state under the subject it names, the
// parent, and this branch under the fork, so the file reads the published state under either key,
// and it reads the route's answer at the one subject at the head, whichever repository names it.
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	unscopedListenerFork   = "acme/widgets"
	unscopedListenerParent = "acme-upstream/widgets"
)

// unscopedListenerChecks holds un and uo, two checks CI proves that name no ci_repo: un holds the
// tester's pass under test, and uo the CI-absent pass main's writer stored under the parent.
var unscopedListenerChecks = apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs.") + "\n" +
	apitest.CheckStatesBlock("uo", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs again.")

var (
	unscopedListenerCIPass   = stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}}
	unscopedListenerCIFail   = stateAt{state: "no", reason: "fail", ciCase: apiMoveDelivery.CiCaseFailureForTest}
	unscopedListenerFallback = stateAt{state: "yes", roles: []string{"tester"}}
)

func unscopedListenerLine(state stateAt) string {
	return fmt.Sprintf("%s/%s ci_case %q roles %v", state.state, state.reason, state.ciCase, slices.Sorted(slices.Values(state.roles)))
}

// unscopedListenerRecords is the listener's CI record of each repository's pull request #70 at
// eachHeadH1, and the check runs GitHub lists for that repository at the head, which hold the same
// runs: main's results route lists them at GitHub beside the record's suites.
type unscopedListenerRecords struct {
	mu     sync.Mutex
	states map[string]cirecord.State
	runs   map[string][]map[string]any
}

func (r *unscopedListenerRecords) Head(_ context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, held := r.states[strings.ToLower(owner+"/"+repo)+"#"+number+"@"+sha]
	return state, held, nil
}

// unscopedListenerJob is checkStatesJob's run in repo's record with conclusion, completed in suite
// 100: the fork's is run 902, the parent's success run 901 and the parent's failure run 912.
func unscopedListenerJob(repo, conclusion string) cirecord.Check {
	job := cirecord.Check{Name: apitest.CheckStatesJob, AppID: contracts.GithubActionsAppID, SuiteID: "100", Status: "completed",
		Conclusion: conclusion, StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt}
	switch {
	case repo == unscopedListenerFork:
		job.CheckRunID = 902
	case conclusion == "failure":
		job.CheckRunID = 912
	default:
		job.CheckRunID = 901
	}
	return job
}

// set holds, as the listener's settled record of repo's pull request #70 at eachHeadH1, lint's
// success (run 911, the run that shows a pull_request workflow ran there) and each of jobs, every run
// completed in suite 100 of a pull_request workflow; GitHub lists the same runs of the jobs there.
func (r *unscopedListenerRecords) set(repo string, jobs ...cirecord.Check) {
	owner, name, _ := strings.Cut(repo, "/")
	lint := unscopedListenerJob(repo, "success")
	lint.Name, lint.CheckRunID = "lint", 911
	state := cirecord.State{Owner: owner, Repo: name, Number: "70", SHA: apitest.EachHeadH1, RunsWhole: true,
		Checks: map[string]cirecord.Check{"lint": lint}, SuiteFacts: apitest.BridgeSuiteFacts()}
	runs := []map[string]any{}
	for _, job := range jobs {
		state.Checks[job.Name] = job
		runs = append(runs, apitest.WithFields(apitest.CompletedRun(int64(job.CheckRunID), job.Name, job.Conclusion), map[string]any{
			"check_suite": map[string]any{"id": 100}, "started_at": apitest.CiRunStartedAt,
		}))
	}
	state.SettledHash = state.Hash()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states == nil {
		r.states, r.runs = map[string]cirecord.State{}, map[string][]map[string]any{}
	}
	r.states[strings.ToLower(repo)+"#70@"+apitest.EachHeadH1] = state
	r.runs[strings.ToLower(repo)] = runs
}

func (r *unscopedListenerRecords) listed(repo string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs[strings.ToLower(repo)]
}

// unscopedListenerGitHub is GitHub as the results route reads it before the switch: the App is
// installed on every repository, each pull request is the one the rig's database holds, and a
// commit lists records' runs of its repository in one page.
func unscopedListenerGitHub(rig *testserver.CheckStatesRig, records *unscopedListenerRecords) *http.ServeMux {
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
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"diverged"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		listed := records.listed(r.PathValue("owner") + "/" + r.PathValue("repo"))
		if page := r.URL.Query().Get("page"); page != "" && page != "1" || r.PathValue("sha") != apitest.EachHeadH1 {
			listed = nil
		}
		body, _ := json.Marshal(map[string]any{"total_count": len(listed), "check_runs": listed})
		_, _ = w.Write(body)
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

// unscopedListenerRig is an issue of the fork, read before the CI serving switch: the settler and
// the results route (route, which also writes results) read records as the listener's CI record.
type unscopedListenerRig struct {
	*testserver.CheckStatesRig
	records *unscopedListenerRecords
	route   http.Handler
}

func newUnscopedListenerRig(t *testing.T) *unscopedListenerRig {
	t.Helper()
	records := &unscopedListenerRecords{}
	rig := testserver.NewCheckStatesRigOf(t, unscopedListenerChecks, apitest.CheckStatesRigOptions{}, apitest.SettlerServerOptions{CiRecords: records}, nil)
	github := githubtest.NewCounter(t, githubtest.Spec{Handle: unscopedListenerGitHub(rig, records).ServeHTTP})
	options := testserver.TestServerOptions{Store: rig.Database}
	options.App = &auth.AppConfig{ClientID: "Iv1.route", PEM: apitest.FixtureAppPEM(t)}
	options.GithubAPIBase = github.URL()
	options.StagedCI, options.CiRecords = true, records
	route, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	return &unscopedListenerRig{CheckStatesRig: rig, records: records, route: route}
}

// seedParentHead puts the parent's pull request #70 open at eachHeadH1, the fork's commit, in the
// issue of the fork: attributed to it (its issue_key) or linked from it (an external link of the
// issue). readVia is the row's read_via: "" for a parent the App is installed on, as main kept it,
// whose head_repo names the fork where the column exists; or the fork, for a parent the App is not
// installed on, which main named by the fork, with no head_repo.
func (r *unscopedListenerRig) seedParentHead(t *testing.T, attributed bool, readVia string) {
	t.Helper()
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, unscopedListenerFork)
	issue := ""
	if attributed {
		issue = r.Issue
	} else {
		r.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			r.Issue, "https://github.com/"+unscopedListenerParent+"/pull/70")
	}
	apitest.WriteHead(t, r.Database, unscopedListenerParent, 70, apitest.EachHeadH1, "open", issue)
	if readVia != "" {
		r.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, readVia, unscopedListenerParent)
		return
	}
	var headRepo bool
	if err := r.Database.Pool.QueryRow(t.Context(), `select exists (select from information_schema.columns
		where table_schema = current_schema() and table_name = 'pull_request_heads' and column_name = 'head_repo')`).Scan(&headRepo); err != nil {
		t.Fatalf("ask whether pull_request_heads holds head_repo: %v", err)
	}
	if headRepo {
		r.Exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`,
			unscopedListenerFork, unscopedListenerParent)
	}
}

func (r *unscopedListenerRig) settle(t *testing.T) {
	t.Helper()
	r.Owe(t, r.Issue)
	testserver.SettleOwed(t, r.CheckStatesRig)
}

// routeAnswers is each check's answer at the one subject of the results route at eachHeadH1, as
// unscopedListenerLine writes it.
func (r *unscopedListenerRig) routeAnswers(t *testing.T) map[string]string {
	t.Helper()
	response := apitest.DispatchRequest(t, r.route, http.MethodGet, "/api/v1/issues/"+r.Issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.Issue, response.Code, response.Body.String())
	}
	var read parentEachHeadAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.Issue, err)
	}
	answers := map[string]string{}
	for _, check := range read.Checks {
		var at []parentEachHeadSubject
		for _, subject := range check.PassStands.Subjects {
			if subject.Basis.Commit == apitest.EachHeadH1 {
				at = append(at, subject)
			}
		}
		if len(at) != 1 {
			answers[check.BlockID] = fmt.Sprintf("%d subjects at the head", len(at))
			continue
		}
		state := stateAt{state: at[0].Answer, reason: at[0].Reason, roles: at[0].Roles}
		if len(at[0].CI) > 0 && string(at[0].CI) != "null" {
			var ci struct {
				Case string `json:"case"`
			}
			_ = json.Unmarshal(at[0].CI, &ci)
			state.ciCase = ci.Case
		}
		answers[check.BlockID] = unscopedListenerLine(state)
	}
	return answers
}

// published is the state the settler published for check at eachHeadH1, under the fork or the
// parent, or "none".
func (r *unscopedListenerRig) published(t *testing.T, check string) string {
	t.Helper()
	for _, repo := range []string{unscopedListenerFork, unscopedListenerParent} {
		if row, held := apitest.PublishedRow(t, r.Database, r.Issue, repo, apitest.EachHeadH1, check); held {
			return unscopedListenerLine(stateAt{row.State, row.Reason, row.CiCase, row.Roles})
		}
	}
	return "none"
}

// wantChecks settles r's issue and reads it at the results route and in the published state: each
// check of want must answer its want at both.
func (r *unscopedListenerRig) wantChecks(t *testing.T, when string, want map[string]stateAt) {
	t.Helper()
	r.settle(t)
	route := r.routeAnswers(t)
	for check, state := range want {
		line := unscopedListenerLine(state)
		if route[check] != line {
			t.Errorf("%s: the results route answers %s %q, want %q", when, check, route[check], line)
		}
		if got := r.published(t, check); got != line {
			t.Errorf("%s: the settler publishes %s %q, want %q", when, check, got, line)
		}
	}
}

// storedAbsence stores the tester's CI-absent pass of check at eachHeadH1 with commit_repo repo, as
// main's results writer stored one; it returns the result's id.
func (r *unscopedListenerRig) storedAbsence(t *testing.T, check, repo string) string {
	t.Helper()
	var id string
	if err := r.Database.Pool.QueryRow(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor, commit_repo, ci_absent)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'pass', 0,
			'{"kind":"user","id":"alice"}'::jsonb, $5, true
		from document_blocks where artifact_id = $3::uuid and block_id = $4
		returning id::text`,
		r.Issue, apitest.EachHeadH1, r.Verification, check, repo).Scan(&id); err != nil {
		t.Fatalf("store the tester's CI-absent pass of %s in %s: %v", check, repo, err)
	}
	return id
}

func (r *unscopedListenerRig) recordFallback(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return testserver.RecordResult(t, r.route, r.Issue, apitest.ResultBody("un", "pass", apitest.EachHeadH1, map[string]any{"role": "tester"}))
}

var unscopedListenerHolders = []struct {
	name       string
	attributed bool
}{{"attributed", true}, {"linked", false}}

// TestAnUnscopedCheckReadsTheInstalledParentsListenerRecordAtItsPullRequestsHead: before the CI
// serving switch, un, a check with no ci_repo, reads at the head of the installed parent's pull
// request, whose head is the fork's commit, the listener's record of the parent's pull request, as
// main read it, whether the issue holds the pull request attributed or linked: the results route
// and the published state answer the parent's verdict where the parent's record and the fork's
// disagree, either way round.
//
// Control: at an uninstalled parent's pull request (read_via the fork), of which the listener holds
// no record under the parent, un reads the fork's record and answers the fork's failure, as main
// read it.
//
// Mutants: the results route asks no parent's listener record for a fact (M-RouteListenerFactUnread);
// the settler does not (M-SettlerListenerFactUnread).
func TestAnUnscopedCheckReadsTheInstalledParentsListenerRecordAtItsPullRequestsHead(t *testing.T) {
	t.Parallel()
	verdict := map[string]stateAt{"success": unscopedListenerCIPass, "failure": unscopedListenerCIFail}
	for _, holder := range unscopedListenerHolders {
		for _, row := range []struct{ fork, parent string }{{"failure", "success"}, {"success", "failure"}} {
			t.Run(holder.name+", the parent's record "+row.parent, func(t *testing.T) {
				t.Parallel()
				r := newUnscopedListenerRig(t)
				r.seedParentHead(t, holder.attributed, "")
				r.records.set(unscopedListenerFork, unscopedListenerJob(unscopedListenerFork, row.fork))
				r.records.set(unscopedListenerParent, unscopedListenerJob(unscopedListenerParent, row.parent))
				r.wantChecks(t, "the parent's record "+row.parent+", the fork's "+row.fork, map[string]stateAt{"un": verdict[row.parent]})
			})
		}
	}
	t.Run("control, an uninstalled parent", func(t *testing.T) {
		t.Parallel()
		r := newUnscopedListenerRig(t)
		r.seedParentHead(t, true, unscopedListenerFork)
		r.records.set(unscopedListenerFork, unscopedListenerJob(unscopedListenerFork, "failure"))
		r.wantChecks(t, "the fork's record failure, no record of the parent", map[string]stateAt{"un": unscopedListenerCIFail})
	})
}

// TestAnUnscopedChecksFallbackIsVerifiedInAndSupersededByTheInstalledParentsListenerRecord: before
// the CI serving switch, at the head of the installed parent's pull request whose head is the
// fork's commit, the listener's record of the parent's pull request proves the job of un and uo,
// two checks with no ci_repo, absent, while the fork's holds the job's success:
//
//   - uo's CI-absent pass main's writer stored under the parent counts at the results route and in
//     the published state, as main counted it;
//   - the tester's pass of un is written CI-absent (commit_repo the parent on main, the fork on this
//     branch) once Dispatch verifies the absence in the parent's record, and counts alike;
//   - a counted failure of the job in the parent's record (run 912) then supersedes both: each
//     reader answers the failure, each result is marked superseded by run 912, and a new pass is
//     refused.
//
// Whether the issue holds the pull request attributed or linked.
//
// Mutants: the results writer asks no parent's listener record for a fact (M-WriterListenerFactUnread);
// the results route does not (M-RouteListenerFactUnread); the settler does not
// (M-SettlerListenerFactUnread).
func TestAnUnscopedChecksFallbackIsVerifiedInAndSupersededByTheInstalledParentsListenerRecord(t *testing.T) {
	t.Parallel()
	for _, holder := range unscopedListenerHolders {
		t.Run(holder.name, func(t *testing.T) {
			t.Parallel()
			r := newUnscopedListenerRig(t)
			r.seedParentHead(t, holder.attributed, "")
			r.records.set(unscopedListenerFork, unscopedListenerJob(unscopedListenerFork, "success"))
			r.records.set(unscopedListenerParent)
			preRoll := r.storedAbsence(t, "uo", unscopedListenerParent)
			r.wantChecks(t, "before the tester's pass, while the parent's record proves the job absent",
				map[string]stateAt{"uo": unscopedListenerFallback})

			response := r.recordFallback(t)
			if response.Code != http.StatusCreated {
				t.Fatalf("the tester's pass of un where the parent's record proves the job absent: status=%d body=%s, want 201",
					response.Code, response.Body.String())
			}
			id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
			var repo *string
			var absent bool
			if err := r.Database.Pool.QueryRow(t.Context(), `select commit_repo, ci_absent from check_results where id = $1::uuid`, id).
				Scan(&repo, &absent); err != nil {
				t.Fatalf("read result %s: %v", id, err)
			}
			if repo == nil || !strings.EqualFold(*repo, unscopedListenerFork) && !strings.EqualFold(*repo, unscopedListenerParent) || !absent {
				t.Errorf("result %s is stored with commit_repo %v and ci_absent %t, want the fork or the parent and true", id, repo, absent)
			}
			r.wantChecks(t, "after the tester's pass, while the parent's record proves the job absent",
				map[string]stateAt{"un": unscopedListenerFallback, "uo": unscopedListenerFallback})

			r.records.set(unscopedListenerParent, unscopedListenerJob(unscopedListenerParent, "failure"))
			r.wantChecks(t, "after the parent's counted failure",
				map[string]stateAt{"un": unscopedListenerCIFail, "uo": unscopedListenerCIFail})
			for _, result := range []string{id, preRoll} {
				var superseded int16
				var run int64
				if err := r.Database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid`, result).
					Scan(&superseded, &run); err != nil {
					t.Fatalf("read the CI authority of result %s: %v", result, err)
				}
				if superseded != int16(checkkit.CiSupersededFailureForTest) || run != 912 {
					t.Errorf("result %s is superseded %d by run %d, want %d by the parent's run 912", result, superseded, run, checkkit.CiSupersededFailureForTest)
				}
			}
			response = r.recordFallback(t)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
				t.Errorf("a new pass after the parent's counted failure: status=%d body=%s, want 409 CHECK_PROVED_BY_CI",
					response.Code, response.Body.String())
			}
		})
	}
}
