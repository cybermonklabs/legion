//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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

func (g *pastResultsGitHub) Serve(mux http.Handler) http.HandlerFunc {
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
	mux, heads := http.NewServeMux(), &apitest.PullHeads{}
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
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, heads.CommitList(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("number")))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"behind"}`)
	})
	github.record = apitest.NewCIRecordRig(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.Serve(heads.Recording(mux))}),
		CiRecord:      github.record,
	})
	return rig, github
}

func TestPastTimeResultsWriteNothingAndAskGitHubNothing(t *testing.T) {
	t.Parallel()
	rig, github := newPastResultsRig(t)
	handler, database, served := rig.Handler, rig.Database, rig.Served
	issue := testserver.IssueInRepository(t, handler, "RPST", "acme/widgets", "Results read at a cut")
	verification := apitest.CiCheckBlock("c2", `negative_control="Make the fixture fail." ci_check="runme"`) + "\n" + apitest.PastResultsChecks + "\n" + apitest.CiCheckBlock("c1", apitest.CiCheckKept) +
		"\n" + apitest.CiCheckBlock("c3", `negative_control="Make the fixture fail." ci_check="runme-no-role"`) +
		"\n" + apitest.CiCheckBlock("c4", `negative_control="Make the fixture fail." ci_check="runme-acceptance"`)
	uploaded := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	apitest.SeedAfterMergeMain(t, database, "acme/widgets", apitest.MergeCommit)
	ordinaryIDs := map[string]string{}
	for _, result := range []struct{ check, commit string }{{"k1", apitest.NewHeadCommit}, {"k2", apitest.MergeCommit}} {
		recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(result.check, "pass", result.commit, nil))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result of %s: status=%d body=%s", result.check, recorded.Code, recorded.Body.String())
		}
		ordinaryIDs[result.check] = apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
	}
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 91, apitest.NewHeadCommit, issue.Key, "main", apitest.BaseMergeCommit)
	apitest.DeliverCIRuns(t, github.record, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, apitest.CiCheckRun, "success")})
	apitest.DeliverCIRuns(t, github.record, "acme/widgets", apitest.NewHeadCommit, []map[string]any{apitest.CompletedRun(82, apitest.CiCheckRun, "success")})
	apitest.PutPlanRecordOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf("RPST"), "generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer"}}},
	})
	fallbackResp := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c2", "pass", apitest.HeadCommit, map[string]any{"role": "reviewer"}))
	if fallbackResp.Code != http.StatusCreated {
		t.Fatalf("record an absent-job reviewer result of c2: status=%d body=%s", fallbackResp.Code, fallbackResp.Body.String())
	}
	fallbackID := apitest.DecodeBody[apitest.RecordedResult](t, fallbackResp).Result.ID
	var storedAbsent bool
	var storedRole, storedRepo string
	if err := database.Pool.QueryRow(t.Context(), `
		select ci_absent, role, commit_repo from check_results where id = $1::uuid
	`, fallbackID).Scan(&storedAbsent, &storedRole, &storedRepo); err != nil || !storedAbsent || storedRole != "reviewer" || storedRepo != "acme/widgets" {
		t.Fatalf("stored absent-job result: ci_absent=%t role=%q repo=%q err=%v", storedAbsent, storedRole, storedRepo, err)
	}
	type resultOnlyRole struct{ id, role string }
	resultOnly := map[string]resultOnlyRole{}
	for _, row := range []struct{ check, role string }{{"c3", ""}, {"c4", workflowstore.RoleAcceptance}} {
		session := "ses-" + row.check
		if row.role != "" {
			testserver.HoldRole(t, handler, issue.Key, row.role, session)
		}
		body := apitest.ResultBody(row.check, "pass", apitest.HeadCommit, map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
		delete(body, "role")
		recorded := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", body)
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record the absent-job result of %s held by %q: status=%d body=%s", row.check, row.role, recorded.Code, recorded.Body.String())
		}
		id := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
		if err := database.Pool.QueryRow(t.Context(), `
			select ci_absent, role, commit_repo from check_results where id = $1::uuid
		`, id).Scan(&storedAbsent, &storedRole, &storedRepo); err != nil || !storedAbsent || storedRole != row.role || storedRepo != "acme/widgets" {
			t.Fatalf("stored absent-job result of %s: ci_absent=%t role=%q repo=%q err=%v, want the stored role %q",
				row.check, storedAbsent, storedRole, storedRepo, err, row.role)
		}
		resultOnly[row.check] = resultOnlyRole{id: id, role: row.role}
	}
	beforeCutLoaded, err := core.LoadCheckResultsForTest(t.Context(), database.Pool, uploaded.Artifact.ID)
	if err != nil {
		t.Fatalf("load check results before the cut: %v", err)
	}
	if got := beforeCutLoaded["c2"]; len(got) != 1 || got[0].ID != fallbackID || got[0].NotCounted != "" {
		t.Fatalf("c2 before the cut: %+v, want one counted reviewer fallback %s", got, fallbackID)
	}
	for check, wanted := range resultOnly {
		if got := beforeCutLoaded[check]; len(got) != 1 || got[0].ID != wanted.id || got[0].NotCounted != core.NotCIResultRoleForTest {
			t.Fatalf("%s before the cut: %+v, want %s refused by its stored role %q", check, got, wanted.id, core.NotCIResultRoleForTest)
		}
	}
	c4Reviewer := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c4", "pass", apitest.HeadCommit, map[string]any{"role": "reviewer"}))
	if c4Reviewer.Code != http.StatusCreated {
		t.Fatalf("record the mixed-role reviewer result: status=%d body=%s", c4Reviewer.Code, c4Reviewer.Body.String())
	}
	c4ReviewerID := apitest.DecodeBody[apitest.RecordedResult](t, c4Reviewer).Result.ID
	c4IDs := []string{resultOnly["c4"].id, c4ReviewerID}
	testserver.HoldRole(t, handler, issue.Key, workflowstore.RoleAcceptance, "ses-c4")
	for range 2 {
		recorded := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results",
			apitest.ResultBody("c4", "pass", apitest.HeadCommit, map[string]any{"actor": map[string]any{"kind": "session", "id": "ses-c4"}}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a newer acceptance result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		resultOnly["c4"] = resultOnlyRole{id: apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID, role: workflowstore.RoleAcceptance}
		c4IDs = append(c4IDs, resultOnly["c4"].id)
	}
	slices.Reverse(c4IDs)
	edited := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		strings.NewReplacer(`ci_check="runme-no-role"`, `when="after_merge" subject="production" program="dispatch"`,
			`ci_check="runme-acceptance"`, `when="after_merge" subject="production" program="dispatch"`).Replace(verification))
	if edited.Artifact.ID != uploaded.Artifact.ID {
		t.Fatalf("the edit replaced verification %s with another artifact %s", uploaded.Artifact.ID, edited.Artifact.ID)
	}
	cut := testserver.SettledResultsCut(t, database, served)
	apitest.PutPlanRecordOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf("RPST"), "generation": 2, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester", "reviewer"}}},
	})
	testserver.SettleServed(t, served)
	caller := testserver.NewBrokerCaller(t)
	const token = "past-results-cut"
	testserver.SayCutToken(t, rig, caller, token, cut)
	results := "/api/v1/issues/" + issue.Key + "/results"
	read := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if _, found, err := delivery.StoredCommitHolds(t.Context(), database.Pool, "acme/widgets", apitest.MergeCommit, apitest.BaseMergeCommit); found || err != nil {
		t.Fatalf("setup: the fixed-commit comparison must be missing (found %t, err %v)", found, err)
	}
	before := apitest.CountStoredRows(t, database)
	beforeRows := storedRowContents(t, database)
	github.shut.Store(true)
	asked := github.asked.Load()

	pinned := read(testserver.WithAsOf(t, results+"?at="+apitest.HeadCommit, cut))
	var refusal apitest.RefusalAnswer
	_ = json.Unmarshal(pinned.Body.Bytes(), &refusal)
	if pinned.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, "at:") {
		t.Errorf("a read at the cut that names a commit: status=%d body=%s, want 400 %s naming at", pinned.Code, pinned.Body.String(), contracts.DispatchAsOfNotServed)
	}

	response := read(testserver.WithAsOf(t, results, cut))
	if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the read at the cut: status=%d %s=%q body=%s", response.Code, contracts.DispatchAsOfHeader,
			response.Header().Get(contracts.DispatchAsOfHeader), response.Body.String())
	}
	const absent = "/checks/*/ci,/checks/*/ci_unread,/checks/*/compared_nothing,/checks/*/compared_with,/checks/*/pass_stands,/checks/*/repo," +
		"/checks/*/results/*/check_words_moved,/checks/*/results/*/commit_stands,/checks/*/results/*/currency,/checks/*/results/*/not_counted," +
		"/checks/*/sha256,/checks/*/version"
	if named := response.Header().Get(contracts.DispatchAsOfAbsentHeader); named != absent {
		t.Errorf("the read at the cut names %s %q, want %q", contracts.DispatchAsOfAbsentHeader, named, absent)
	}
	var answer struct {
		Checks []map[string]any `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the read at the cut: %v", err)
	}
	if len(answer.Checks) != 6 {
		t.Fatalf("the read at the cut holds %d checks, want k1, k2, c1, c2, c3 and c4: %s", len(answer.Checks), response.Body.String())
	}
	for _, check := range answer.Checks {
		for _, member := range []string{"compared_with", "compared_nothing", "pass_stands", "ci", "ci_unread", "version", "sha256", "repo"} {
			if value, given := check[member]; given {
				t.Errorf("check %v gives %s %v at the cut, want it left out", check["block_id"], member, value)
			}
		}
		held, _ := check["results"].([]any)
		want := map[string]int{"c1": 0, "c4": 4}
		expected, special := want[fmt.Sprint(check["block_id"])]
		if !special {
			expected = 1
		}
		if len(held) != expected {
			t.Errorf("check %v holds the results %v at the cut, want %d: the read at the cut derives no result from CI's run", check["block_id"], held, expected)
		}
		for _, element := range held {
			result, _ := element.(map[string]any)
			for _, member := range []string{"commit_stands", "currency", "check_words_moved"} {
				if value, given := result[member]; given {
					t.Errorf("a result of check %v gives %s %v at the cut, want it left out", check["block_id"], member, value)
				}
			}
			if check["block_id"] == "c2" {
				if result["id"] != fallbackID || result["role"] != "reviewer" {
					t.Errorf("c2 result at the cut = %v, want id %s role reviewer", result, fallbackID)
				}
				if value, given := result["not_counted"]; given {
					t.Errorf("absent-job result of check c2 gives not_counted %v at the cut, want it left out (post-cut plan must not qualify past-time results)", value)
				}
			}
			if wanted, held := resultOnly[fmt.Sprint(check["block_id"])]; held && result["role"] != "reviewer" {
				if (check["block_id"] != "c4" && result["id"] != wanted.id) || result["role"] != wanted.role {
					t.Errorf("%v result at the cut = %v, want id %s role %q", check["block_id"], result, wanted.id, wanted.role)
				}
				if value, given := result["not_counted"]; !given || value != core.NotCIResultRoleForTest {
					t.Errorf("absent-job result of check %v gives not_counted %v (present=%t), want stored-role refusal %q", check["block_id"], value, given, core.NotCIResultRoleForTest)
				}
			}
		}
	}
	explicit := apitest.AsOfAnswer{Status: response.Code, Header: response.Header().Clone(), Body: response.Body.Bytes()}
	tokenResponse := rig.Serve(caller.Presenting(t, http.MethodGet, results, token, nil))
	if difference := cutTokenAnswerDifference(explicit, apitest.AsOfAnswer{
		Status: tokenResponse.Code, Header: tokenResponse.Header(), Body: tokenResponse.Body.Bytes(),
	}); difference != "" {
		t.Errorf("the broker-token results read differs from the explicit cut: %s", difference)
	}
	expectedResults := map[string][]string{
		"k1": {ordinaryIDs["k1"]}, "k2": {ordinaryIDs["k2"]}, "c1": {},
		"c2": {fallbackID}, "c3": {resultOnly["c3"].id}, "c4": c4IDs,
	}
	expectedRoles := map[string]string{
		ordinaryIDs["k1"]: "implementer", ordinaryIDs["k2"]: "implementer",
		fallbackID: "reviewer", resultOnly["c3"].id: "",
	}
	for _, id := range c4IDs {
		expectedRoles[id] = workflowstore.RoleAcceptance
	}
	expectedRoles[c4ReviewerID] = "reviewer"
	for _, query := range []string{"?check=c2", "?check=c3", "?check=c4", "?results=standing"} {
		target := results + query
		projected := read(testserver.WithAsOf(t, target, cut))
		if projected.Code != http.StatusOK {
			t.Fatalf("the projected cut read %s: status=%d body=%s", query, projected.Code, projected.Body.String())
		}
		expected := maps.Clone(expectedResults)
		if block, filtered := strings.CutPrefix(query, "?check="); filtered {
			expected = map[string][]string{block: expectedResults[block]}
		} else {
			expected["c4"] = []string{resultOnly["c4"].id, c4ReviewerID}
		}
		answer := apitest.DecodeBody[struct {
			Checks []struct {
				BlockID     string           `json:"block_id"`
				When        string           `json:"when"`
				Subject     string           `json:"subject"`
				Program     string           `json:"program"`
				CICheck     string           `json:"ci_check"`
				ResultCount *int             `json:"result_count"`
				Results     []map[string]any `json:"results"`
			} `json:"checks"`
		}](t, projected)
		if len(answer.Checks) != len(expected) {
			t.Fatalf("%s: response holds %d checks, want %d: %s", query, len(answer.Checks), len(expected), projected.Body.String())
		}
		seen := map[string]bool{}
		for _, check := range answer.Checks {
			wantIDs, held := expected[check.BlockID]
			if !held || seen[check.BlockID] {
				t.Fatalf("%s: unexpected or repeated check %s: %s", query, check.BlockID, projected.Body.String())
			}
			seen[check.BlockID] = true
			if check.BlockID == "c3" || check.BlockID == "c4" {
				if check.When != "after_merge" || check.Subject != "production" || check.Program != "dispatch" || check.CICheck != "" {
					t.Errorf("%s: edited check %s is not a live production check at the cut: %+v", query, check.BlockID, check)
				}
			}
			var gotIDs []string
			for _, result := range check.Results {
				id, _ := result["id"].(string)
				gotIDs = append(gotIDs, id)
				wantRole, known := expectedRoles[id]
				if !known || result["role"] != wantRole {
					t.Errorf("%s: result %s role %v (known=%t), want %q", query, id, result["role"], known, wantRole)
				}
				refusal, present := result["not_counted"]
				if _, roleOnly := resultOnly[check.BlockID]; roleOnly && wantRole != "reviewer" {
					if !present || refusal != core.NotCIResultRoleForTest {
						t.Errorf("%s: stored-role result %s lost its refusal: %v", query, id, result)
					}
				} else if wantRole == "reviewer" && present {
					t.Errorf("%s: reviewer result %s gives not_counted %v, want the member omitted", query, id, refusal)
				}
			}
			if !slices.Equal(gotIDs, wantIDs) {
				t.Errorf("%s: check %s result IDs %v, want %v", query, check.BlockID, gotIDs, wantIDs)
			}
			if query == "?results=standing" && check.BlockID == "c4" && (check.ResultCount == nil || *check.ResultCount != 4) {
				t.Errorf("standing must report the four mixed-role results before compaction: %+v", check)
			}
		}
		omitted := strings.Split(projected.Header().Get(contracts.DispatchAsOfAbsentHeader), ",")
		if got, want := slices.Contains(omitted, "/checks/*/results/*/not_counted"), query != "?check=c3"; got != want {
			t.Errorf("%s: not_counted omission pointer present=%t, want %t: %v", query, got, want, omitted)
		}
		projectedToken := rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
		if difference := cutTokenAnswerDifference(apitest.AsOfAnswer{
			Status: projected.Code, Header: projected.Header(), Body: projected.Body.Bytes(),
		}, apitest.AsOfAnswer{
			Status: projectedToken.Code, Header: projectedToken.Header(), Body: projectedToken.Body.Bytes(),
		}); difference != "" {
			t.Errorf("%s: broker-token projected cut differs: %s", query, difference)
		}
	}
	if rows := storedRowContents(t, database); rows != beforeRows {
		t.Errorf("the read at the cut changed stored facts or events:\nbefore:\n%s\nafter:\n%s", beforeRows, rows)
	}
	if stored := apitest.CountStoredRows(t, database); stored != before {
		t.Errorf("the read at the cut moved the stored rows from %+v to %+v, want none moved", before, stored)
	}
	if more := github.asked.Load() - asked; more != 0 {
		t.Errorf("the read at the cut asked GitHub %d times, want none", more)
	}

	github.shut.Store(false)
	present := read(results)
	if present.Code != http.StatusOK {
		t.Fatalf("the present read: status=%d body=%s", present.Code, present.Body.String())
	}
	presentC2 := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, present), "c2")
	if len(presentC2.Results) != 1 || presentC2.Results[0].ID != fallbackID || presentC2.Results[0].NotCounted != core.ReviewerHasTesterForTest {
		t.Errorf("present read of c2 after generation-2 tester plan: %+v, want %s with not_counted %q", presentC2.Results, fallbackID, core.ReviewerHasTesterForTest)
	}
	hold, found, holdErr := delivery.StoredCommitHolds(t.Context(), database.Pool, "acme/widgets", apitest.MergeCommit, apitest.BaseMergeCommit)
	if holdErr != nil || !found || hold != delivery.Holds || github.asked.Load() == asked {
		t.Errorf("the present read asked GitHub %d times and stored the comparison as %v (found %t, err %v); want a GitHub call and a stored yes",
			github.asked.Load()-asked, hold, found, holdErr)
	}
	github.shut.Store(true)
	fallback := beforeCutLoaded["c2"][0]
	fallbackCheck := displaymodel.CheckBlock{ArtifactID: uploaded.Artifact.ID, BlockID: "c2", Version: fallback.CheckVersion, SHA256: fallback.CheckSHA256}
	if err := core.MarkCISupersessionForTest(t.Context(), database.Pool, &fallbackCheck, "acme/widgets", apitest.HeadCommit,
		*core.NewCiSupersedingRunForTest(core.CiSupersedingRunFieldsForTest{Id: 83, Outcome: core.CiSupersededFailureForTest})); err != nil {
		t.Fatalf("mark the recorded fallback superseded after the cut: %v", err)
	}
	var superseded int16
	var supersedingRun int64
	if err := database.Pool.QueryRow(t.Context(), `
		select ci_superseded, ci_superseding_run_id from check_results where id = $1::uuid
	`, fallbackID).Scan(&superseded, &supersedingRun); err != nil || superseded != int16(core.CiSupersededFailureForTest) || supersedingRun != 83 {
		t.Fatalf("stored supersession: outcome=%d run=%d err=%v, want failure from run 83", superseded, supersedingRun, err)
	}
	afterSupersession := read(testserver.WithAsOf(t, results, cut))
	if afterSupersession.Code != http.StatusOK || afterSupersession.Body.String() != response.Body.String() ||
		afterSupersession.Header().Get(contracts.DispatchAsOfAbsentHeader) != response.Header().Get(contracts.DispatchAsOfAbsentHeader) {
		t.Errorf("post-cut supersession changed the cut answer: status=%d body=%s, want status=%d body=%s",
			afterSupersession.Code, afterSupersession.Body.String(), response.Code, response.Body.String())
	}
	tokenAfterSupersession := rig.Serve(caller.Presenting(t, http.MethodGet, results, token, nil))
	if difference := cutTokenAnswerDifference(explicit, apitest.AsOfAnswer{
		Status: tokenAfterSupersession.Code, Header: tokenAfterSupersession.Header(), Body: tokenAfterSupersession.Body.Bytes(),
	}); difference != "" {
		t.Errorf("post-cut supersession changed the broker-token cut answer: %s", difference)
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
	testserver.PublishRoleHolderSessionSet(t, handler, issue, []core.IssueRoleHolderSetEntryForTest{{Role: role, Session: session, Claim: agent, WorksStep: true}})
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
	testserver.PublishRoleHolderSessionSet(t, handler, issue, []core.IssueRoleHolderSetEntryForTest{{Role: role, Session: "ses-other", Claim: agent, WorksStep: true}})
	read("once another session holds the role", target, core.NotCIResultRoleForTest)
	plan(2, "implementer", "tester", "reviewer")
	read("once the plan changed too", target, core.NotCIResultRoleForTest)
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
		keepsBoth(t, issue, core.ReviewerHasTesterForTest, recording{"tester", "pass", apitest.HeadCommit}, recording{"reviewer", "pass", apitest.HeadCommit})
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
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from branch_tips r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from branch_commit_reads r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from repository_default_branches r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from repository_default_branch_outcomes r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from commit_pull_coverage r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from commit_holds r),
		(select coalesce(string_agg(r::text, E'\n' order by r::text), '') from events r))`).Scan(&contents); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return contents
}
