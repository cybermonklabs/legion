//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type pastResultsGitHub struct {
	t      *testing.T
	shut   atomic.Bool
	asked  atomic.Int64
	mu     sync.Mutex
	pulls  func(repo, sha string) string
	record *apitest.CiRecordRig
}

func (g *pastResultsGitHub) Serve(mux *http.ServeMux) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		g.asked.Add(1)
		if g.shut.Load() {
			g.t.Errorf("GitHub was asked %s %s while the test held it shut", r.Method, r.URL.Path)
		}
		mux.ServeHTTP(w, r)
	}
}

func newPastResultsRig(t *testing.T) (*testserver.BrokerTokenRig, *pastResultsGitHub) {
	t.Helper()
	pemText := apitest.FixtureAppPEM(t)
	github := &pastResultsGitHub{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		github.mu.Lock()
		answer := github.pulls
		github.mu.Unlock()
		if answer == nil {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, answer(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"behind"}`)
	})
	github.record = apitest.NewCIRecordRig(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.Serve(mux)}),
		CiRecord:      github.record,
	})
	return rig, github
}

// TestADeployAfterTheCutLeavesAResultAsItWas: the result of a check of production, read at a cut,
// keeps its recorded facts and names not_counted as left out, once a later deploy of another commit
// makes the present answer stop counting it.
func TestADeployAfterTheCutLeavesAResultAsItWas(t *testing.T) {
	t.Parallel()
	rig, _ := newPastResultsRig(t)
	issue := testserver.IssueInRepository(t, rig.Handler, "RPST", "acme/widgets", "Deployed again").Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md",
		":::check{#c when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe running program answers.\n:::\n")
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 101, apitest.HeadCommit, issue, "main", apitest.MergeCommit)
	apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.MergeCommit), http.StatusCreated)
	if response := testserver.RecordResult(t, rig.Handler, issue, apitest.ResultBody("c", "pass", apitest.MergeCommit, map[string]any{"role": "tester", "observed": "It answered."})); response.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", response.Code, response.Body.String())
	}
	results := "/api/v1/issues/" + issue + "/results"
	read := func(target string) (displaymodel.CheckResult, []string) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		check := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "c")
		if len(check.Results) != 1 {
			t.Fatalf("GET %s holds %d results of the check, want 1", target, len(check.Results))
		}
		return check.Results[0], strings.Split(response.Header().Get(contracts.DispatchAsOfAbsentHeader), ",")
	}
	was, _ := read(results)
	cut := testserver.SettledResultsCut(t, rig.Database, rig.Served)
	apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.NewHeadCommit), http.StatusCreated)
	now, _ := read(results)
	if was.NotCounted != "" || now.NotCounted == "" {
		t.Fatalf("not_counted is %q before the second deploy and %q after it, want it given only after: the fixture proves nothing", was.NotCounted, now.NotCounted)
	}
	then, leftOut := read(testserver.WithAsOf(t, results, cut))
	if then.NotCounted != "" || !slices.Contains(leftOut, "/checks/*/results/*/not_counted") {
		t.Errorf("at the cut not_counted is %q with %v left out, want it empty and named", then.NotCounted, leftOut)
	}
	if then.ID != was.ID || then.Role != was.Role || then.Verdict != was.Verdict || then.CommitSHA != was.CommitSHA || then.Observed != was.Observed || !then.CreatedAt.Equal(was.CreatedAt) {
		t.Errorf("the result at the cut is %+v, want the facts recorded before it: %+v", then, was)
	}
}

const pastResultsToken = "past-results-cut"

var pastResultsQueries = []string{"", "?check=c2", "?check=c3", "?check=c4", "?results=standing"}

type pastResults struct {
	*testserver.BrokerTokenRig
	github                  *pastResultsGitHub
	caller                  *testserver.BrokerCaller
	cut                     asof.Cut
	issue, target, artifact string
	ids                     map[string][]string
	roles                   map[string]string
	fallback                displaymodel.CheckResult
}

func newPastResults(t *testing.T) pastResults {
	t.Helper()
	rig, github := newPastResultsRig(t)
	handler, database := rig.Handler, rig.Database
	issue := testserver.IssueInRepository(t, handler, "RPST", "acme/widgets", "Results read at a cut").Key
	past := pastResults{
		BrokerTokenRig: rig, github: github, caller: testserver.NewBrokerCaller(t), issue: issue, target: "/api/v1/issues/" + issue + "/results",
		ids: map[string][]string{"c1": nil}, roles: map[string]string{},
	}
	keep := func(check, role string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("record a result of %s by the role %q: status=%d body=%s", check, role, response.Code, response.Body.String())
		}
		id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
		past.ids[check], past.roles[id] = append([]string{id}, past.ids[check]...), role
	}
	plan := func(generation int, steps ...string) {
		t.Helper()
		apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
			"actor": apitest.DaemonSessionOf("RPST"), "generation": generation, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": steps}},
		})
	}
	verification := apitest.CiCheckBlock("c2", `negative_control="Make the fixture fail." ci_check="runme"`) + "\n" + apitest.PastResultsChecks + "\n" + apitest.CiCheckBlock("c1", apitest.CiCheckKept) +
		"\n" + apitest.CiCheckBlock("c3", `negative_control="Make the fixture fail." ci_check="runme-no-role"`) +
		"\n" + apitest.CiCheckBlock("c4", `negative_control="Make the fixture fail." ci_check="runme-acceptance"`)
	past.artifact = apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", verification).Artifact.ID
	keep("k1", "implementer", testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)))
	keep("k2", "implementer", testserver.RecordResult(t, handler, issue, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue)
	github.mu.Lock()
	github.pulls = apitest.OpenPullAt(91, issue)
	github.mu.Unlock()
	apitest.DeliverCIRuns(t, github.record, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, apitest.CiCheckRun, "success")})
	apitest.DeliverCIRuns(t, github.record, "acme/widgets", apitest.NewHeadCommit, []map[string]any{apitest.CompletedRun(82, apitest.CiCheckRun, "success")})
	plan(1, "implementer", "reviewer")
	keep("c2", "reviewer", testserver.RecordResult(t, handler, issue, apitest.ResultBody("c2", "pass", apitest.HeadCommit, map[string]any{"role": "reviewer"})))
	testserver.HoldRole(t, handler, issue, workflowstore.RoleAcceptance, "ses-c4")
	bySession := func(check string) map[string]any {
		return apitest.ResultBody(check, "pass", apitest.HeadCommit, map[string]any{"actor": map[string]any{"kind": "session", "id": "ses-" + check}})
	}
	for _, row := range []struct{ check, role string }{{"c3", ""}, {"c4", workflowstore.RoleAcceptance}} {
		body := bySession(row.check)
		delete(body, "role")
		keep(row.check, row.role, apitest.BearerRequest(t, handler, http.MethodPost, past.target, body))
	}
	recorded, err := checkkit.LoadCheckResultsForTest(t.Context(), database.Pool, past.artifact)
	if err != nil {
		t.Fatalf("load check results before the cut: %v", err)
	}
	for check, refusal := range map[string]string{"c2": "", "c3": checkkit.NotCIResultRoleForTest, "c4": checkkit.NotCIResultRoleForTest} {
		id := past.ids[check][0]
		var absent bool
		var role, repo string
		if err := database.Pool.QueryRow(t.Context(), `
			select ci_absent, role, commit_repo from check_results where id = $1::uuid
		`, id).Scan(&absent, &role, &repo); err != nil || !absent || role != past.roles[id] || repo != "acme/widgets" {
			t.Fatalf("stored absent-job result of %s: ci_absent=%t role=%q repo=%q err=%v, want the role %q", check, absent, role, repo, err, past.roles[id])
		}
		if got := recorded[check]; len(got) != 1 || got[0].ID != id || got[0].NotCounted != refusal {
			t.Fatalf("%s before the cut: %+v, want %s with not_counted %q", check, got, id, refusal)
		}
	}
	past.fallback = recorded["c2"][0]
	keep("c4", "reviewer", testserver.RecordResult(t, handler, issue, apitest.ResultBody("c4", "pass", apitest.HeadCommit, map[string]any{"role": "reviewer"})))
	testserver.HoldRole(t, handler, issue, workflowstore.RoleAcceptance, "ses-c4")
	for range 2 {
		keep("c4", workflowstore.RoleAcceptance, apitest.BearerRequest(t, handler, http.MethodPost, past.target, bySession("c4")))
	}
	const production = `when="after_merge" subject="production" program="dispatch"`
	edited := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		strings.NewReplacer(`ci_check="runme-no-role"`, production, `ci_check="runme-acceptance"`, production).Replace(verification))
	if edited.Artifact.ID != past.artifact {
		t.Fatalf("the edit replaced verification %s with another artifact %s", past.artifact, edited.Artifact.ID)
	}
	past.cut = testserver.SettledResultsCut(t, database, rig.Served)
	plan(2, "implementer", "tester", "reviewer")
	testserver.SettleServed(t, rig.Served)
	testserver.SayCutToken(t, rig, past.caller, pastResultsToken, past.cut)
	github.shut.Store(true)
	return past
}

func (p pastResults) read(t *testing.T, query string) (explicit, byToken apitest.AsOfAnswer) {
	t.Helper()
	explicit = apitest.DocumentRead(t, p.Handler, testserver.WithAsOf(t, p.target+query, p.cut))
	response := p.Serve(p.caller.Presenting(t, http.MethodGet, p.target+query, pastResultsToken, nil))
	byToken = apitest.AsOfAnswer{Status: response.Code, Header: response.Header(), Body: response.Body.Bytes()}
	if explicit.Status != http.StatusOK || byToken.Status != http.StatusOK {
		t.Fatalf("the read %q at the cut answers as_of %d %s and the token %d %s, want 200", query, explicit.Status, explicit.Body, byToken.Status, byToken.Body)
	}
	return explicit, byToken
}

func TestPastTimeResultsWriteNothingAndAskGitHubNothing(t *testing.T) {
	t.Parallel()
	past := newPastResults(t)
	before, beforeRows := apitest.CountStoredRows(t, past.Database), storedRowContents(t, past.Database)
	asked := past.github.asked.Load()

	apitest.DocumentRead(t, past.Handler, testserver.WithAsOf(t, past.target+"?at="+apitest.HeadCommit, past.cut))
	for _, query := range pastResultsQueries {
		past.read(t, query)
	}
	if paged := apitest.DocumentRead(t, past.Handler, testserver.WithAsOf(t, "/api/v2/issues/"+past.issue+"/checks", past.cut)); paged.Status != http.StatusOK {
		t.Fatalf("the /api/v2 checks at the cut: status=%d body=%s, want 200", paged.Status, paged.Body)
	}
	if rows := storedRowContents(t, past.Database); rows != beforeRows {
		t.Errorf("the reads at the cut changed the stored rows of pull_request_heads, branch_commits or events:\nbefore:\n%s\nafter:\n%s", beforeRows, rows)
	}
	if stored := apitest.CountStoredRows(t, past.Database); stored != before {
		t.Errorf("the reads at the cut moved the stored rows from %+v to %+v, want none moved", before, stored)
	}
	if more := past.github.asked.Load() - asked; more != 0 {
		t.Errorf("the reads at the cut asked GitHub %d times, want none", more)
	}

	past.github.shut.Store(false)
	apitest.ReadResults(t, past.Handler, past.issue)
	stored := apitest.CountStoredRows(t, past.Database)
	if past.github.asked.Load() == asked || stored.Heads <= before.Heads || stored.Branches <= before.Branches || stored.Events <= before.Events {
		t.Errorf("the present read asked GitHub %d times and moved the stored rows from %+v to %+v, want GitHub asked and a head, a branch answer and an event stored",
			past.github.asked.Load()-asked, before, stored)
	}
}

func TestPastTimeResultsLeaveOutWhatOnlyThePresentKnows(t *testing.T) {
	t.Parallel()
	past := newPastResults(t)

	pinned := apitest.DocumentRead(t, past.Handler, testserver.WithAsOf(t, past.target+"?at="+apitest.HeadCommit, past.cut))
	var refusal apitest.RefusalAnswer
	_ = json.Unmarshal(pinned.Body, &refusal)
	if pinned.Status != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, "at:") {
		t.Errorf("a read at the cut that names a commit: status=%d body=%s, want 400 %s naming at", pinned.Status, pinned.Body, contracts.DispatchAsOfNotServed)
	}

	checks, named := testserver.ReadChecksAtTheCut(t, past.Handler, past.target, past.cut)
	const absent = "/checks/*/ci,/checks/*/ci_unread,/checks/*/compared_nothing,/checks/*/compared_with,/checks/*/pass_stands,/checks/*/repo," +
		"/checks/*/results/*/check_words_moved,/checks/*/results/*/commit_stands,/checks/*/results/*/currency,/checks/*/results/*/not_counted," +
		"/checks/*/sha256,/checks/*/version"
	if named != absent {
		t.Errorf("the read at the cut names %s %q, want %q", contracts.DispatchAsOfAbsentHeader, named, absent)
	}
	if len(checks) != 6 {
		t.Fatalf("the read at the cut holds %d checks, want k1, k2, c1, c2, c3 and c4: %+v", len(checks), checks)
	}
	for id, check := range checks {
		for _, member := range []string{"compared_with", "compared_nothing", "pass_stands", "ci", "ci_unread", "version", "sha256", "repo"} {
			if value, given := check.Members[member]; given {
				t.Errorf("check %s gives %s %v at the cut, want it left out", id, member, value)
			}
		}
		for _, result := range check.Results {
			for _, member := range []string{"commit_stands", "currency", "check_words_moved"} {
				if value, given := result[member]; given {
					t.Errorf("a result of check %s gives %s %v at the cut, want it left out", id, member, value)
				}
			}
		}
	}

	excluded, _ := past.read(t, "?exclude=results")
	if left := apitest.AbsentPointers(excluded.Header.Get(contracts.DispatchAsOfAbsentHeader)); !slices.Contains(left, "/checks/*/pass_stands") ||
		slices.ContainsFunc(left, func(pointer string) bool { return strings.HasPrefix(pointer, "/checks/*/results/") }) {
		t.Errorf("the read at the cut without results names %v absent, want members of the checks and of no result", left)
	}

	old, _ := past.read(t, "")
	whole := apitest.DecodeAnswer[struct{ Checks []any }](t, old.Body).Checks
	pageAt := func(limit, offset int) apitest.AsOfAnswer {
		target := "/api/v2/issues/" + past.issue + "/checks?limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(offset)
		return apitest.DocumentRead(t, past.Handler, testserver.WithAsOf(t, target, past.cut))
	}
	for _, page := range []struct{ limit, offset int }{{50, 0}, {2, 0}, {2, 1}, {1, 5}} {
		answer := pageAt(page.limit, page.offset)
		body := apitest.DecodeAnswer[struct {
			Items []any
			Total int
		}](t, answer.Body)
		want := whole[page.offset:min(page.offset+page.limit, len(whole))]
		if answer.Status != http.StatusOK || body.Total != len(whole) || !reflect.DeepEqual(body.Items, want) {
			t.Errorf("the /api/v2 checks from %d, %d a page, at the cut: status=%d total=%d items=%v, want %d in all and %v",
				page.offset, page.limit, answer.Status, body.Total, body.Items, len(whole), want)
		}
		named := apitest.AbsentPointers(answer.Header.Get(contracts.DispatchAsOfAbsentHeader))
		if !slices.Contains(named, "/items/*/pass_stands") || slices.ContainsFunc(named, func(pointer string) bool {
			return !slices.Contains(v2Pointers(strings.Split(absent, ","), "checks"), pointer)
		}) {
			t.Errorf("the /api/v2 checks from %d, %d a page, at the cut name %v absent, want members of the /api/v1 list", page.offset, page.limit, named)
		}
	}
}

func TestTheV2ChecksAtACutTakeEachFormThatNarrowsThem(t *testing.T) {
	t.Parallel()
	past := newPastResults(t)
	for _, form := range []struct{ name, query string }{
		{"results=standing", "?results=standing"},
		{"comparisons=none", "?results=standing&comparisons=none"},
		{"check of one block", "?check=c4"},
		{"check of no block", "?check=no-such-block"},
	} {
		t.Run(form.name, func(t *testing.T) {
			v1, _ := past.read(t, form.query)
			old := apitest.DecodeAnswer[struct{ Checks []any }](t, v1.Body).Checks
			target := "/api/v2/issues/" + past.issue + "/checks" + form.query
			response := past.Serve(past.caller.Presenting(t, http.MethodGet, target, pastResultsToken, nil))
			for name, answer := range map[string]apitest.AsOfAnswer{
				"as_of":   apitest.DocumentRead(t, past.Handler, testserver.WithAsOf(t, target, past.cut)),
				"a token": {Status: response.Code, Header: response.Header(), Body: response.Body.Bytes()},
			} {
				body := apitest.DecodeAnswer[struct {
					Items []any
					Total int
				}](t, answer.Body)
				if answer.Status != http.StatusOK || body.Total != len(old) || len(body.Items) != len(old) || len(old) > 0 && !reflect.DeepEqual(body.Items, old) {
					t.Errorf("GET %s at the cut by %s: status=%d body=%s, want the checks of /api/v1, %s", target, name, answer.Status, answer.Body, v1.Body)
				}
				left := apitest.AbsentPointers(answer.Header.Get(contracts.DispatchAsOfAbsentHeader))
				if want := v2Pointers(apitest.AbsentPointers(v1.Header.Get(contracts.DispatchAsOfAbsentHeader)), "checks"); !slices.Equal(left, want) {
					t.Errorf("GET %s at the cut by %s leaves out %v, want what /api/v1 leaves out, %v", target, name, left, want)
				}
			}
			paged := apitest.DecodeAnswer[struct{ Items []any }](t,
				apitest.DocumentRead(t, past.Handler, testserver.WithAsOf(t, target+"&limit=1&offset=1", past.cut)).Body).Items
			if want := old[min(1, len(old)):min(2, len(old))]; len(paged) != len(want) || len(want) > 0 && !reflect.DeepEqual(paged, want) {
				t.Errorf("GET %s at the cut, one a page from the second: %v, want %v", target, paged, want)
			}
			refused := apitest.DocumentRead(t, past.Handler, testserver.WithAsOf(t, target+"&at="+apitest.HeadCommit, past.cut))
			if refusal := apitest.DecodeAnswer[apitest.RefusalAnswer](t, refused.Body); refused.Status != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed {
				t.Errorf("GET %s at the cut with at: status=%d body=%s, want 400 %s", target, refused.Status, refused.Body, contracts.DispatchAsOfNotServed)
			}
		})
	}
}

// A result of a check whose CI job did not run never counts where its session held no role or the
// acceptance role. That refusal rests on the stored role alone, so a read at a cut gives it, whole
// and in each projection, after an edit turned the check into one of the running program. Whether a
// reviewer's result counts rests on the present, so the read names not_counted as left out there.
func TestPastTimeResultsKeepEachResultWithItsRoleAndRefusal(t *testing.T) {
	t.Parallel()
	past := newPastResults(t)
	for _, query := range pastResultsQueries {
		response, byToken := past.read(t, query)
		if difference := cutTokenAnswerDifference(response, byToken); difference != "" {
			t.Errorf("%q: the broker-token results read differs from the explicit cut: %s", query, difference)
		}
		want := maps.Clone(past.ids)
		if block, filtered := strings.CutPrefix(query, "?check="); filtered {
			want = map[string][]string{block: past.ids[block]}
		} else if query == "?results=standing" {
			want["c4"] = []string{past.ids["c4"][0], past.ids["c4"][2]}
		}
		var answer struct {
			Checks []struct {
				BlockID     string           `json:"block_id"`
				When        string           `json:"when"`
				Subject     string           `json:"subject"`
				Program     string           `json:"program"`
				CICheck     string           `json:"ci_check"`
				ResultCount *int             `json:"result_count"`
				Results     []map[string]any `json:"results"`
			} `json:"checks"`
		}
		if err := json.Unmarshal(response.Body, &answer); err != nil || len(answer.Checks) != len(want) {
			t.Fatalf("%q: response holds %d checks (%v), want %d: %s", query, len(answer.Checks), err, len(want), response.Body)
		}
		for _, check := range answer.Checks {
			wantIDs, held := want[check.BlockID]
			if !held {
				t.Fatalf("%q: unexpected or repeated check %s: %s", query, check.BlockID, response.Body)
			}
			delete(want, check.BlockID)
			production := check.BlockID == "c3" || check.BlockID == "c4"
			if production && (check.When != "after_merge" || check.Subject != "production" || check.Program != "dispatch" || check.CICheck != "") {
				t.Errorf("%q: edited check %s is not a live production check at the cut: %+v", query, check.BlockID, check)
			}
			var ids []string
			for _, result := range check.Results {
				id, _ := result["id"].(string)
				ids = append(ids, id)
				role, known := past.roles[id]
				if !known || result["role"] != role {
					t.Errorf("%q: result %s role %v (known=%t), want %q", query, id, result["role"], known, role)
				}
				refusal, given := result["not_counted"]
				if production && role != "reviewer" && refusal != checkkit.NotCIResultRoleForTest {
					t.Errorf("%q: stored-role result %s lost its refusal: %v", query, id, result)
				}
				if role == "reviewer" && given {
					t.Errorf("%q: reviewer result %s gives not_counted %v, want the member omitted", query, id, refusal)
				}
			}
			if !slices.Equal(ids, wantIDs) {
				t.Errorf("%q: check %s result IDs %v, want %v", query, check.BlockID, ids, wantIDs)
			}
			if query == "?results=standing" && check.BlockID == "c4" && (check.ResultCount == nil || *check.ResultCount != 4) {
				t.Errorf("standing must report the four mixed-role results before compaction: %+v", check)
			}
		}
		omitted := strings.Split(response.Header.Get(contracts.DispatchAsOfAbsentHeader), ",")
		if got, want := slices.Contains(omitted, "/checks/*/results/*/not_counted"), query != "?check=c3"; got != want {
			t.Errorf("%q: not_counted omission pointer present=%t, want %t: %v", query, got, want, omitted)
		}
	}
}

func TestWhatChangesAfterTheCutLeavesItsResultsAsTheyWere(t *testing.T) {
	t.Parallel()
	past := newPastResults(t)
	before, _ := past.read(t, "")

	past.github.shut.Store(false)
	present := apitest.CheckOf(t, apitest.ReadResults(t, past.Handler, past.issue), "c2").Results
	if len(present) != 1 || present[0].ID != past.fallback.ID || present[0].NotCounted != checkkit.ReviewerHasTesterForTest {
		t.Errorf("present read of c2 after generation-2 tester plan: %+v, want %s with not_counted %q", present, past.fallback.ID, checkkit.ReviewerHasTesterForTest)
	}
	past.github.shut.Store(true)
	check := displaymodel.CheckBlock{ArtifactID: past.artifact, BlockID: "c2", Version: past.fallback.CheckVersion, SHA256: past.fallback.CheckSHA256}
	if err := checkkit.MarkCISupersessionForTest(t.Context(), past.Database.Pool, &check, "acme/widgets", apitest.HeadCommit,
		*checkkit.NewCiSupersedingRunForTest(checkkit.CiSupersedingRunFieldsForTest{Id: 83, Outcome: checkkit.CiSupersededFailureForTest})); err != nil {
		t.Fatalf("mark the recorded fallback superseded after the cut: %v", err)
	}
	var superseded int16
	var supersedingRun int64
	if err := past.Database.Pool.QueryRow(t.Context(), `
		select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid
	`, past.fallback.ID).Scan(&superseded, &supersedingRun); err != nil || superseded != int16(checkkit.CiSupersededFailureForTest) || supersedingRun != 83 {
		t.Fatalf("stored supersession: outcome=%d run=%d err=%v, want failure from run 83", superseded, supersedingRun, err)
	}

	explicit, byToken := past.read(t, "")
	if string(explicit.Body) != string(before.Body) ||
		explicit.Header.Get(contracts.DispatchAsOfAbsentHeader) != before.Header.Get(contracts.DispatchAsOfAbsentHeader) {
		t.Errorf("the present read and the supersession changed the cut answer: %s, want %s", explicit.Body, before.Body)
	}
	if difference := cutTokenAnswerDifference(before, byToken); difference != "" {
		t.Errorf("the present read and the supersession changed the broker-token cut answer: %s", difference)
	}
}

// A result of a check whose CI job did not run counts by the step its session worked, which the
// issue's plan and role holders give. Both change after the cut: another session takes the role, so
// the present read says why the result does not count today. The read at the cut gives the result as
// it was recorded and names not_counted as left out.
func TestAPastTimeResultGivesNoReasonOfTodaysPlanAndHolders(t *testing.T) {
	t.Parallel()
	rig, github := newPastResultsRig(t)
	handler, database := rig.Handler, rig.Database
	const role, session = "checker", "ses-checker"
	issue := testserver.IssueInRepository(t, handler, "RPSC", "acme/widgets", "A role changes hands").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		apitest.CiCheckBlock("c", `negative_control="Make the fixture fail." ci_check="runme"`))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue)
	github.mu.Lock()
	github.pulls = apitest.OpenPullAt(91, issue)
	github.mu.Unlock()
	apitest.DeliverCIRuns(t, github.record, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, apitest.CiCheckRun, "success")})
	daemon, agent := apitest.DaemonSessionOf("RPSC"), testserver.ClaimTokenOf(issue, role)
	plan := func(generation int, steps ...string) {
		apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
			"actor": daemon, "generation": generation, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": steps}},
		})
	}
	plan(1, "implementer", role, "reviewer")
	apitest.PutStepOK(t, handler, issue, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "task": "default", "step": 2, "kind": "step",
		"role": role, "type": "testing", "agent": agent, "started_at": apitest.StepStart,
	})
	testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{{Role: role, Session: session, Claim: agent, WorksStep: true}})
	body := apitest.ResultBody("c", "pass", apitest.HeadCommit, map[string]any{"actor": map[string]string{"kind": "session", "id": session}})
	delete(body, "role")
	recorded := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the checker's result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
	read := func(when, target, refusal string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the read %s: status=%d body=%s", when, response.Code, response.Body.String())
		}
		held := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "c").Results
		if len(held) != 1 || held[0].ID != id || held[0].Role != role || held[0].Verdict != "pass" || held[0].NotCounted != refusal {
			t.Errorf("the read %s gives %+v, want the checker's pass %s with not_counted %q", when, held, id, refusal)
		}
		return response
	}
	target := "/api/v1/issues/" + issue + "/results"
	read("before the change", target, "")
	cut := testserver.SettledResultsCut(t, database, rig.Served)
	testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{{Role: role, Session: "ses-other", Claim: agent, WorksStep: true}})
	read("once another session holds the role", target, checkkit.NotCIResultRoleForTest)
	plan(2, "implementer", "tester", "reviewer")
	read("once the plan changed too", target, checkkit.NotCIResultRoleForTest)
	response := read("at the cut", testserver.WithAsOf(t, target, cut), "")
	if absent := strings.Split(response.Header().Get(contracts.DispatchAsOfAbsentHeader), ","); !slices.Contains(absent, "/checks/*/results/*/not_counted") {
		t.Errorf("the read at the cut leaves out %v, want not_counted named", absent)
	}
}

// Which result of a check stands can rest on what is current: the issue's plan, for a check whose CI
// job did not run, the deploy, for a check of the running program, or the head a check before the
// merge must pass at. In each row the older result stands and a newer one hides it from a reader who
// takes the newest, so the present's standing read keeps both. A read at a cut reads none of the
// three, so it keeps both too, and where one of them gives the present its reason not to count a
// result, it names not_counted as left out.
func TestAStandingReadAtACutKeepsEachVerdictThatMayStand(t *testing.T) {
	t.Parallel()
	rig, github := newPastResultsRig(t)
	handler, database := rig.Handler, rig.Database
	type recording struct{ role, verdict, commit string }
	keepsBoth := func(t *testing.T, issue, refusal string, older, newer recording) {
		t.Helper()
		var want []string
		for _, result := range []recording{older, newer} {
			response := testserver.RecordResult(t, handler, issue, apitest.ResultBody("c", result.verdict, result.commit, map[string]any{"role": result.role}))
			if response.Code != http.StatusCreated {
				t.Fatalf("record the %s's result at %s: status=%d body=%s", result.role, result.commit, response.Code, response.Body.String())
			}
			want = append([]string{apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID}, want...)
		}
		standing := func(when, target string) (check displaymodel.CheckBlock, leftOut []string) {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("the standing read %s: status=%d body=%s", when, response.Code, response.Body.String())
			}
			leftOut = strings.Split(response.Header().Get(contracts.DispatchAsOfAbsentHeader), ",")
			check = apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "c")
			var held []string
			for _, result := range check.Results {
				held = append(held, result.ID)
			}
			if !slices.Equal(held, want) {
				t.Fatalf("the standing read %s holds the results %v, want the newer and the older, %v", when, held, want)
			}
			return check, leftOut
		}
		target := "/api/v1/issues/" + issue + "/results?results=standing"
		present, _ := standing("of the present", target)
		if present.Results[0].NotCounted != refusal || present.Results[1].NotCounted != "" {
			t.Fatalf("the present counts the newer result as %q and the older as %q, want %q and a result that counts",
				present.Results[0].NotCounted, present.Results[1].NotCounted, refusal)
		}
		then, leftOut := standing("at the cut", testserver.WithAsOf(t, target, testserver.SettledResultsCut(t, database, rig.Served)))
		if then.Results[0].NotCounted != "" || then.Results[1].NotCounted != "" {
			t.Errorf("the read at the cut counts the newer result as %q and the older as %q, want no reason of the present",
				then.Results[0].NotCounted, then.Results[1].NotCounted)
		}
		if refusal != "" && !slices.Contains(leftOut, "/checks/*/results/*/not_counted") {
			t.Errorf("the read at the cut leaves out %v, want not_counted named", leftOut)
		}
	}

	t.Run("a check whose CI job did not run", func(t *testing.T) {
		issue := testserver.IssueInRepository(t, handler, "RPSV", "acme/widgets", "The plan has a tester").Key
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
			apitest.CiCheckBlock("c", `negative_control="Make the fixture fail." ci_check="runme"`))
		apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue)
		github.mu.Lock()
		github.pulls = apitest.OpenPullAt(91, issue)
		github.mu.Unlock()
		apitest.DeliverCIRuns(t, github.record, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, apitest.CiCheckRun, "success")})
		apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
			"actor": apitest.DaemonSessionOf("RPSV"), "generation": 1, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester", "reviewer"}}},
		})
		keepsBoth(t, issue, checkkit.ReviewerHasTesterForTest, recording{"tester", "pass", apitest.HeadCommit}, recording{"reviewer", "pass", apitest.HeadCommit})
	})
	t.Run("a check of the running program", func(t *testing.T) {
		issue := testserver.IssueInRepository(t, handler, "RPSL", "acme/widgets", "The program is deployed").Key
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
			":::check{#c when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe running program answers.\n:::\n")
		apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 101, apitest.HeadCommit, issue, "main", apitest.MergeCommit)
		apitest.PostDeploy(t, handler, apitest.DeployBody("renderer", apitest.MergeCommit), http.StatusCreated)
		keepsBoth(t, issue, "it names a commit that the current deploy of the program this check reads does not run",
			recording{"tester", "pass", apitest.MergeCommit}, recording{"tester", "pass", apitest.NewHeadCommit})
	})
	t.Run("a check before the merge", func(t *testing.T) {
		issue := testserver.IssueInRepository(t, handler, "RPSH", "acme/widgets", "The pull request has a head").Key
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
			":::check{#c surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\nThe server records a result against a check.\n:::\n")
		apitest.WriteHead(t, database, "acme/widgets", 8, apitest.NewHeadCommit, "open", issue)
		github.mu.Lock()
		github.pulls = nil
		github.mu.Unlock()
		keepsBoth(t, issue, "", recording{"tester", "pass", apitest.NewHeadCommit}, recording{"tester", "fail", apitest.MergeCommit})
	})
}

func TestARespelledChecksWordsAreLeftOutAtACut(t *testing.T) {
	t.Parallel()
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RSPC", "acme/widgets", "Respelled at a cut")
	owner := "/api/v1/issues/" + issue.Key
	uploaded := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.RespelledCheck)
	apitest.WriteHead(t, database, "acme/widgets", 65, apitest.HeadCommit, "open", issue.Key)
	apitest.RespellVerification(t, database, uploaded.Artifact.ID, uploaded.Version.Number)
	record := func(what string) displaymodel.CheckResult {
		t.Helper()
		recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a pass of k1 %s: status=%d body=%s", what, recorded.Code, recorded.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result
	}
	earlier := record("against the other renderer's spelling")
	apitest.UploadDocument(t, handler, owner, "verification.md",
		strings.Replace(apitest.RespelledCheck, "A sibling check nobody reworded.", "A sibling check, reworded.", 1))
	later := record("against this build's spelling")
	if earlier.CheckVersion != uploaded.Version.Number || later.CheckVersion != uploaded.Version.Number ||
		earlier.CheckSHA256 != refs.BlockTextSum(apitest.RespelledCheckBlock) || later.CheckSHA256 == earlier.CheckSHA256 {
		t.Fatalf("the passes recorded version %d digest %s and version %d digest %s, want version %d for both, the first under the digest of %q and the second under another",
			earlier.CheckVersion, earlier.CheckSHA256, later.CheckVersion, later.CheckSHA256, uploaded.Version.Number, apitest.RespelledCheckBlock)
	}

	results := owner + "/results"
	wordsMoved := func(t *testing.T, read apitest.IssueResults) map[string]string {
		t.Helper()
		moved := map[string]string{}
		for _, result := range apitest.CheckOf(t, read, "k1").Results {
			moved[result.ID] = "absent"
			if result.CheckWordsMoved != nil {
				moved[result.ID] = strconv.FormatBool(*result.CheckWordsMoved)
			}
		}
		return moved
	}
	both := func(moved string) map[string]string {
		return map[string]string{earlier.ID: moved, later.ID: moved}
	}
	takeCut := func() asof.Cut { return testserver.SettledResultsCut(t, database, served) }
	requireLeftOut := func(t *testing.T, when string, cut asof.Cut) {
		t.Helper()
		checks, absent := testserver.ReadChecksAtTheCut(t, handler, results, cut)
		k1 := checks["k1"]
		passes := map[string]bool{}
		for _, result := range k1.Results {
			id, _ := result["id"].(string)
			passes[id] = true
		}
		if !maps.Equal(passes, map[string]bool{earlier.ID: true, later.ID: true}) {
			t.Fatalf("%s, the read at the cut holds no check k1 with both passes: %v", when, checks)
		}
		requireTheDigestLeftOut(t, when, k1, absent)
	}

	if then := wordsMoved(t, apitest.ReadResults(t, handler, issue.Key)); !maps.Equal(then, both("false")) {
		t.Fatalf("the present read after the respelling answers check_words_moved %v, want false for both passes", then)
	}
	respelled := takeCut()
	requireLeftOut(t, "at a cut after the respelling", respelled)

	apitest.UploadDocument(t, handler, owner, "verification.md",
		strings.Replace(apitest.RespelledCheck, apitest.RespelledCheckParagraph, "The server records a result against a check, reworded.", 1))
	if now := wordsMoved(t, apitest.ReadResults(t, handler, issue.Key)); !maps.Equal(now, both("true")) {
		t.Fatalf("the present read after the rewording answers check_words_moved %v, want true for both passes", now)
	}
	reworded := takeCut()
	requireLeftOut(t, "at a cut after the rewording", reworded)
	requireLeftOut(t, "at the cut after the respelling, read after the rewording", respelled)
}

func TestAChecksDigestThatAReindexChangedInPlaceIsLeftOutAtACut(t *testing.T) {
	t.Parallel()
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RIDX", "acme/widgets", "Re-indexed in place")
	owner := "/api/v1/issues/" + issue.Key
	uploaded := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.RespelledCheck)
	document, number := uploaded.Artifact.ID, uploaded.Version.Number
	apitest.WriteHead(t, database, "acme/widgets", 65, apitest.HeadCommit, "open", issue.Key)
	apitest.RespellVerification(t, database, document, number)
	recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a pass of k1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	pass := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result
	then := apitest.ReadResults(t, handler, issue.Key)
	k1, k3 := apitest.CheckOf(t, then, "k1"), apitest.CheckOf(t, then, "k3")
	if k1.Version != number || k1.SHA256 != refs.BlockTextSum(apitest.RespelledCheckBlock) || pass.CheckSHA256 != k1.SHA256 {
		t.Fatalf("before the cut check k1 reads version %d and sha256 %s and its pass sha256 %s, want version %d and the digest of %q",
			k1.Version, k1.SHA256, pass.CheckSHA256, number, apitest.RespelledCheckBlock)
	}
	cut := testserver.SettledResultsCut(t, database, served)

	requireLeftOut := func(t *testing.T, when string) {
		t.Helper()
		checks, absent := testserver.ReadChecksAtTheCut(t, handler, owner+"/results", cut)
		if _, held := checks["k3"]; !held || len(checks["k1"].Results) != 1 {
			t.Fatalf("%s, the read at the cut holds no check k3, or no check k1 with the one pass recorded before the cut: %v", when, checks)
		}
		requireTheDigestLeftOut(t, when, checks["k1"], absent)
		requireTheDigestLeftOut(t, when, checks["k3"], absent)
	}

	requireLeftOut(t, "before the re-index")

	if _, err := database.Pool.Exec(t.Context(), `update document_block_versions set version = null where artifact_id = $1`, document); err != nil {
		t.Fatalf("owe the document its block index: %v", err)
	}
	requireLeftOut(t, "while the document is owed its block index")

	testserver.ReconcileBlockIndexPass(t, (*api.ServerDepsForTest(served)))
	apitest.RequireIndexedAt(t, database, document, number)
	if latest := apitest.LatestVersion(t, database, document).Number; latest != number {
		t.Fatalf("the re-index wrote version %d, want none past version %d", latest, number)
	}
	var kept string
	if err := database.Pool.QueryRow(t.Context(), `
		select text from document_block_texts where artifact_id = $1 and block_id = 'k1' and version = $2
	`, document, number).Scan(&kept); err != nil || kept != apitest.RespelledCheckBlock {
		t.Fatalf("after the re-index the text recorded of check k1 at version %d is %q (%v), want the other renderer's %q kept",
			number, kept, err, apitest.RespelledCheckBlock)
	}
	reindexed := apitest.ReadResults(t, handler, issue.Key)
	if now := apitest.CheckOf(t, reindexed, "k1"); now.Version != number || now.SHA256 == k1.SHA256 {
		t.Fatalf("after the re-index the present read gives check k1 version %d and sha256 %s, want version %d under a sha256 other than %s",
			now.Version, now.SHA256, number, k1.SHA256)
	}
	if now := apitest.CheckOf(t, reindexed, "k3"); now.SHA256 != k3.SHA256 {
		t.Fatalf("after the re-index the present read gives check k3 sha256 %s, want %s, which the re-index left alone", now.SHA256, k3.SHA256)
	}

	requireLeftOut(t, "after the re-index")

	later := apitest.UploadDocument(t, handler, owner, "verification.md",
		strings.Replace(apitest.RespelledCheck, "A sibling check nobody reworded.", "A sibling check, reworded.", 1))
	apitest.RequireIndexedAt(t, database, document, later.Version.Number)
	if now := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1"); now.Version != number || now.SHA256 == k1.SHA256 {
		t.Fatalf("after the later version the present read gives check k1 version %d and sha256 %s, want version %d under a sha256 other than %s",
			now.Version, now.SHA256, number, k1.SHA256)
	}
	requireLeftOut(t, "once the block index holds a later version")
}

const indexedAfterTheCutBlockBound = 20

func TestAVersionFirstIndexedAfterTheCutGivesNoCheckDigestAtTheCut(t *testing.T) {
	t.Parallel()
	options := testserver.ResultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.DeferBlockIndexBlocks = indexedAfterTheCutBlockBound
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "RLTX", "acme/widgets", "Indexed after the cut")
	owner := "/api/v1/issues/" + issue.Key
	document := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.PastResultsChecks).Artifact.ID
	apitest.WriteHead(t, database, "acme/widgets", 65, apitest.HeadCommit, "open", issue.Key)
	recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a pass of k1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	pass := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result

	reworded := strings.Replace(apitest.PastResultsChecks, "The server records a result against a check.",
		"The server records a result against a check, reworded.", 1)
	number := apitest.UploadDocument(t, handler, owner, "verification.md",
		reworded+"\n"+strings.Repeat("- x\n", indexedAfterTheCutBlockBound)).Version.Number
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("the write of version %d indexed its blocks at version %d, want them owed to the reconciliation", number, *indexed)
	}
	cut := testserver.SettledResultsCut(t, database, served)

	requireLeftOut := func(t *testing.T, when string) {
		t.Helper()
		checks, absent := testserver.ReadChecksAtTheCut(t, handler, owner+"/results", cut)
		if _, held := checks["k2"]; !held || len(checks["k1"].Results) != 1 {
			t.Fatalf("%s, the read at the cut holds no check k2, or no check k1 with the one pass recorded before the cut: %v", when, checks)
		}
		for _, id := range []string{"k1", "k2"} {
			requireTheDigestLeftOut(t, when, checks[id], absent)
		}
	}
	requireLeftOut(t, fmt.Sprintf("while version %d is owed its block index", number))

	testserver.ReconcileBlockIndexPass(t, (*api.ServerDepsForTest(served)))
	apitest.RequireIndexedAt(t, database, document, number)
	if now := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1"); now.Version != number || now.SHA256 == pass.CheckSHA256 {
		t.Fatalf("after the reconciliation the present read gives check k1 version %d and sha256 %s, want version %d under a sha256 other than its pass's %s",
			now.Version, now.SHA256, number, pass.CheckSHA256)
	}
	requireLeftOut(t, fmt.Sprintf("after the reconciliation indexed version %d", number))
}

func TestPastTimeResultsUseVerificationApprovedAtTheCut(t *testing.T) {
	t.Parallel()
	const (
		project = "RAPV"
		v1Words = "The command exits successfully."
		v2Words = "The command exits successfully and prints a receipt."
		added   = "The receipt identifies the command."
	)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, project, "Results at the approval cut", "A spec\n")
	apitest.PublishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + issue.Key
	document := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, v1Words)).Artifact.ID
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
	apitest.ApproveVersion(t, handler, document, "alice", 1)
	record := func(verdict, commit string) string {
		t.Helper()
		response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", verdict, commit, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s for k1: status=%d body=%s", verdict, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	}
	pass := record("pass", apitest.HeadCommit)
	firstApproval := testserver.SettledResultsCut(t, database, served)

	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, v2Words)+"\n"+
		apitest.CheckStatesBlock("k2", apitest.CiCheckOrdinary, added))
	draft := testserver.SettledResultsCut(t, database, served)
	apitest.ApproveVersion(t, handler, document, "alice", 2)
	fail := record("fail", apitest.NewHeadCommit)
	secondApproval := testserver.SettledResultsCut(t, database, served)

	apitest.PublishGatedSteps(t, handler, project, []string{})
	for _, stage := range []struct {
		name      string
		cut       asof.Cut
		checks    map[string]string
		resultIDs map[string]bool
	}{
		{"before drafting v2", firstApproval, map[string]string{"k1": v1Words}, map[string]bool{pass: true}},
		{"after drafting v2 before approving it", draft, map[string]string{"k1": v1Words}, map[string]bool{pass: true}},
		{"after approving v2", secondApproval, map[string]string{"k1": v2Words, "k2": added}, map[string]bool{pass: true, fail: true}},
	} {
		t.Run(stage.name, func(t *testing.T) {
			checks, absent := testserver.ReadChecksAtTheCut(t, handler, owner+"/results", stage.cut)
			words := make(map[string]string, len(checks))
			for id, check := range checks {
				words[id], _ = check.Members["text"].(string)
				requireTheDigestLeftOut(t, stage.name, check, absent)
			}
			if !maps.Equal(words, stage.checks) {
				t.Errorf("checks at the cut = %v, want %v", words, stage.checks)
			}
			k1 := checks["k1"]
			resultIDs := make(map[string]bool, len(k1.Results))
			for _, result := range k1.Results {
				id, _ := result["id"].(string)
				resultIDs[id] = true
			}
			if len(k1.Results) != len(stage.resultIDs) || !maps.Equal(resultIDs, stage.resultIDs) {
				t.Errorf("k1 results at the cut = %v, want IDs %v", resultIDs, stage.resultIDs)
			}
		})
	}
}

func requireTheDigestLeftOut(t *testing.T, when string, check apitest.CheckReadAtTheCut, absent string) {
	t.Helper()
	if check.Place == "" {
		t.Errorf("%s, the read at the cut holds no such check", when)
		return
	}
	id := check.Members["block_id"]
	if version, given := check.Members["version"]; given {
		t.Errorf("%s, check %v reads version %v at the cut, want it left out", when, id, version)
	}
	if sha256, given := check.Members["sha256"]; given {
		t.Errorf("%s, check %v reads sha256 %v at the cut, want it left out", when, id, sha256)
	}
	places := []string{check.Place + "/version", check.Place + "/sha256"}
	for number, result := range check.Results {
		if moved, given := result["check_words_moved"]; given {
			t.Errorf("%s, result %d of check %v reads check_words_moved %v at the cut, want it left out with the version and the digest it compares",
				when, number, id, moved)
		}
		places = append(places, check.Place+"/results/"+strconv.Itoa(number)+"/check_words_moved")
	}
	named := apitest.AbsentPointers(absent)
	for _, place := range places {
		if !apitest.NamedAbsent(named, place) {
			t.Errorf("%s, %s %q does not name %s", when, contracts.DispatchAsOfAbsentHeader, absent, place)
		}
	}
}

func storedRowContents(t *testing.T, database *store.Store) string {
	t.Helper()
	var contents string
	if err := database.Pool.QueryRow(t.Context(), `select concat_ws(E'\n--\n',
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from pull_request_heads r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from branch_commits r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from events r))`).Scan(&contents); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return contents
}
