//go:build testhooks

package checks_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const siblingChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
	"A sibling check nobody reworded.\n" +
	":::\n"

const siblingChecksReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check, named by its block id.\n" +
	":::\n\n" +
	":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
	"A sibling check nobody reworded.\n" +
	":::\n"

const siblingChecksRewordedAgain = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check, named by its block id or its reference.\n" +
	":::\n\n" +
	":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
	"A sibling check nobody reworded.\n" +
	":::\n"

// Dispatch reads issue_role_session_holders, so a result the second session of a role records —
// the session the fold drops — stores that role. The fold keeps one session per role, so a reader
// of the fold would store "" for the dropped session.
func TestAResultTakesItsRoleFromTheBySessionSet(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	tok := testserver.ClaimTokenOf(issue, "tester")
	testserver.PublishRoleHolderSessionSet(t, handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "tester", Session: "ses-keyed", Claim: tok, WorksStep: true},
		{Role: "tester", Session: "ses-own"},
	})
	for _, session := range []string{"ses-own", "ses-keyed"} {
		role, err := legionkit.ReadIssueActorRoleForTest(context.Background(), database.Pool, issue, model.Actor{Kind: "session", ID: session})
		if err != nil {
			t.Fatalf("read role for %s: %v", session, err)
		}
		if legionkit.IssueActorRoleRoleForTest(&role) != "tester" {
			t.Fatalf("a result of %s stores role %q, want tester", session, legionkit.IssueActorRoleRoleForTest(&role))
		}
	}
}

func writeKnownBranchLanding(t *testing.T, database *store.Store, number int, from, to, head, merge string) {
	t.Helper()
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", number, head, "", to, merge)
	if _, err := database.Pool.Exec(context.Background(),
		`update pull_request_heads set head_ref = $2 where repo = 'acme/widgets' and number = $1`, number, from); err != nil {
		t.Fatalf("name the branch landing in pull request %d: %v", number, err)
	}
}

func writeBranchAnswer(t *testing.T, database *store.Store, repo, branch, sha string, onBranch bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, $4, now())
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
	`, repo, branch, sha, onBranch); err != nil {
		t.Fatalf("store whether %s@%s is on %s: %v", repo, sha, branch, err)
	}
}

// The pull-request body line carries the reading the role recorded, because that is the record
// a reader of the pull request cannot see anywhere else: the check's own words are on the
// issue, and a pass and a fail would carry them alike. A reading over the budget is cut at a
// word boundary and marked, a short one prints whole, and a result with no reading says so.
// If this test fails because it is brittle, delete it.
func TestThePullRequestLineCarriesTheReading(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESL", "Line", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	long := "The rig drove the command against a local Dispatch and the refusal named the flag it wanted, which is the whole of the case."
	for _, row := range []struct {
		name     string
		observed string
		want     string
	}{
		{
			name:     "a reading over the budget is cut at a word boundary",
			observed: long,
			want:     "The rig drove the command against a local Dispatch and the refusal named the…",
		},
		{
			name:     "a reading under the budget prints whole",
			observed: "Every one of the twenty runs printed its listing.",
			want:     "Every one of the twenty runs printed its listing.",
		},
		{
			name:     "a result with no reading says so",
			observed: "",
			want:     "The role recorded no reading.",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{"surface": "cli"}
			if row.observed != "" {
				body["observed"] = row.observed
			}
			recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, body))
			if recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
			}
			line := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line
			want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. " + row.want
			if line != want {
				t.Fatalf("line = %q, want %q", line, want)
			}
			if strings.Contains(line, "The server records a result against a check") {
				t.Fatalf("the line carries the check's own words: %q", line)
			}
		})
	}
}

func TestAResultFromASessionThatHoldsARoleWithADigitIsRecorded(t *testing.T) {
	t.Parallel()
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESROLE", "Result role", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.TwoChecks)
	const role, session = "qa2", "ses-qa2"
	testserver.HoldRole(t, handler, issue.Key, role, session)
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{
		"actor": map[string]any{"kind": "session", "id": session},
	})
	recorded := apitest.BearerRequest(t, handler, http.MethodPost, owner+"/results", body)
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result naming %s: status=%d body=%s", role, recorded.Code, recorded.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
	var storedRole string
	if err := db.Pool.QueryRow(t.Context(), `select role from check_results where id = $1`, id).Scan(&storedRole); err != nil {
		t.Fatalf("read the stored result role: %v", err)
	}
	if storedRole != role {
		t.Fatalf("stored role = %q, want %q", storedRole, role)
	}

	body["role"] = "Qa"
	assertNamedRoleRefusal(t, apitest.BearerRequest(t, handler, http.MethodPost, owner+"/results", body))
}

// A result is recorded against a check of the issue's own Verification document and against a
// check of an ancestor's; the event goes on the check's issue either way, and the answer carries
// the pull-request body line. An id neither holds is refused, and one two of them share is
// refused until the caller names which document it means.
func TestResultRecordsAgainstAChecksOfTheIssueAndOfAnAncestor(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	parent := apitest.CreateInteractionIssue(t, handler, "RES", "Parent", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", apitest.TwoChecks)
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RES", "title": "Child", "parent": parent.Key, "force": true}, "alice"))

	const run = "go test ./... -run 'Before|After' -count=1"
	const observed = "--- PASS: TestBefore (0.00s)\nok\n"
	const control = "-run 'A|B' with the guard taken out: 2 tests fail"
	own := testserver.RecordResult(t, handler, parent.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{
		"surface": "cli", "run": run, "observed": observed, "negative_control": control,
	}))
	if own.Code != http.StatusCreated {
		t.Fatalf("record a result on the check's own issue: status=%d body=%s", own.Code, own.Body.String())
	}
	recorded := apitest.DecodeBody[apitest.RecordedResult](t, own)
	if recorded.Result.CheckIssueKey != parent.Key || recorded.Result.IssueKey != parent.Key {
		t.Fatalf("result = recorded on %s against %s, want both %s", recorded.Result.IssueKey, recorded.Result.CheckIssueKey, parent.Key)
	}

	fromChild := testserver.RecordResult(t, handler, child.Key, apitest.ResultBody("k1", "fail", apitest.NewHeadCommit, map[string]any{
		"failed": 2, "observed": "-", "negative_control": "-",
	}))
	if fromChild.Code != http.StatusCreated {
		t.Fatalf("record a result against an ancestor's check: status=%d body=%s", fromChild.Code, fromChild.Body.String())
	}
	childResult := apitest.DecodeBody[apitest.RecordedResult](t, fromChild)
	if childResult.Result.IssueKey != child.Key || childResult.Result.CheckIssueKey != parent.Key {
		t.Fatalf("child's result = recorded on %s against %s, want %s against %s",
			childResult.Result.IssueKey, childResult.Result.CheckIssueKey, child.Key, parent.Key)
	}
	event := apitest.LastIssueEventPayload(t, database, parent.Key)
	if event["result_id"] != childResult.Result.ID || event["issue"] != child.Key || event["check_issue"] != parent.Key {
		t.Fatalf("result.recorded payload = %+v, want the child's result on the parent's check", event)
	}
	read := apitest.ReadResults(t, handler, parent.Key)
	if read.VerificationArtifactID == "" || len(read.Checks) != 2 {
		t.Fatalf("the parent's results read = %+v, want its Verification document and two checks", read)
	}
	results := apitest.CheckOf(t, read, "k1").Results
	if len(results) != 2 || results[0].ID != childResult.Result.ID || results[1].ID != recorded.Result.ID {
		t.Fatalf("k1's results = %+v, want the child's newest of two", results)
	}
	if result := results[1]; result.Run != run || result.Observed != observed || result.NegativeControl != control {
		t.Fatalf("the parent's stored evidence = %q, %q, %q; want %q, %q, %q",
			result.Run, result.Observed, result.NegativeControl, run, observed, control)
	}
	if result := results[0]; result.Run != "" || result.Observed != "-" || result.NegativeControl != "-" {
		t.Fatalf("the child's stored evidence = %q, %q, %q; want empty run and literal dashes",
			result.Run, result.Observed, result.NegativeControl)
	}

	unknown := testserver.RecordResult(t, handler, child.Key, apitest.ResultBody("k9", "pass", apitest.HeadCommit, nil))
	if code, _ := testserver.RefusalOf(t, unknown); unknown.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
		t.Fatalf("an unknown check: status=%d body=%s", unknown.Code, unknown.Body.String())
	}

	childVerification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md", apitest.TwoChecks)
	ambiguous := testserver.RecordResult(t, handler, child.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	if code, _ := testserver.RefusalOf(t, ambiguous); ambiguous.Code != http.StatusConflict || code != "CHECK_AMBIGUOUS" {
		t.Fatalf("an ambiguous check: status=%d body=%s", ambiguous.Code, ambiguous.Body.String())
	}
	named := testserver.RecordResult(t, handler, child.Key, apitest.ResultBody(
		"dispatch://"+child.Key+"/artifact/"+childVerification.Artifact.Slug+"#b-k1", "pass", apitest.HeadCommit, nil))
	if named.Code != http.StatusCreated {
		t.Fatalf("record against the named document: status=%d body=%s", named.Code, named.Body.String())
	}
	if against := apitest.DecodeBody[apitest.RecordedResult](t, named).Result.CheckIssueKey; against != child.Key {
		t.Fatalf("the named result was recorded against %s, want the child's own document", against)
	}
}

// The shape the incident had: one check with three results, the first recorded at a commit
// whose first twelve characters are the pull request head's and whose remainder is not, then
// two at the head itself. The read answers a check's results newest first, so a reader that
// takes one result per check — `dispatch results` prints results[0] — takes the last recorded
// rather than the first.
func TestCheckResultsComeBackNewestFirst(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESN", "Newest first", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	near := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key,
		apitest.ResultBody("k1", "fail", apitest.NearHeadCommit, map[string]any{"failed": 1})))
	earlier := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key,
		apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1})))
	last := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key,
		apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))

	results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results
	if len(results) != 3 {
		t.Fatalf("k1's results = %+v, want the three recorded", results)
	}
	for position, want := range []displaymodel.CheckResult{last.Result, earlier.Result, near.Result} {
		if results[position].ID != want.ID {
			t.Fatalf("results[%d] = %s recorded at %s, want %s recorded at %s: the read answers newest first",
				position, results[position].ID, results[position].CreatedAt, want.ID, want.CreatedAt)
		}
	}
	if results[0].Verdict != "pass" {
		t.Fatalf("results[0].verdict = %q, want the last recorded result's pass", results[0].Verdict)
	}
}

func readObject(t *testing.T, handler http.Handler, target string) map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[map[string]any](t, response)
}

func resultsByID(checks []any) map[any]any {
	results := map[any]any{}
	for _, check := range checks {
		for _, result := range check.(map[string]any)["results"].([]any) {
			results[result.(map[string]any)["id"]] = result
		}
	}
	return results
}

func requireV2ReadsTheSameResults(t *testing.T, handler http.Handler, issue, check string) {
	t.Helper()
	v1, v2 := "/api/v1/issues/"+issue+"/results", "/api/v2/issues/"+issue+"/checks"
	whole := resultsByID(readObject(t, handler, v1)["checks"].([]any))
	for _, form := range []url.Values{
		{},
		{"results": {"standing"}},
		{"results": {"standing"}, "comparisons": {"none"}},
		{"results": {"standing"}, "at": {apitest.HeadCommit}},
		{"check": {check}},
		{"check": {check}, "at": {apitest.HeadCommit}},
		{"check": {"no-such-block"}},
	} {
		query := "?" + form.Encode()
		old := readObject(t, handler, v1+query)
		checks := old["checks"].([]any)
		for id, result := range resultsByID(checks) {
			if !form.Has("at") && !reflect.DeepEqual(result, whole[id]) {
				t.Errorf("GET %s%s answers the result %s, want it as the whole read answers it: %s", v1, query, apitest.AsJSON(t, result), apitest.AsJSON(t, whole[id]))
			}
			delete(result.(map[string]any), "currency")
		}
		for _, page := range []struct {
			query string
			want  []any
		}{
			{"", checks},
			{"&limit=1&offset=1", checks[min(1, len(checks)):min(2, len(checks))]},
		} {
			answer := readObject(t, handler, v2+query+page.query)
			items := answer["items"].([]any)
			for _, item := range items {
				if nothing := item.(map[string]any)["compared_nothing"]; nothing == "no_pull_request" || nothing == "no_repository" {
					item.(map[string]any)["compared_nothing"] = "no_pull_request_or_branch"
				}
			}
			if answer["total"] != float64(len(checks)) || !reflect.DeepEqual(items, page.want) {
				t.Errorf("GET %s%s%s answers %v checks %s, want %d in all and those of GET %s%s: %s",
					v2, query, page.query, answer["total"], apitest.AsJSON(t, items), len(checks), v1, query, apitest.AsJSON(t, page.want))
			}
			if answer["issue"] != old["issue"] || answer["verification_artifact_id"] != old["verification_artifact_id"] {
				t.Errorf("GET %s%s%s names %v and %v, want %v and %v", v2, query, page.query,
					answer["issue"], answer["verification_artifact_id"], old["issue"], old["verification_artifact_id"])
			}
		}
	}
}

func TestAReadOfSomeResultsFetchesTheObservedTextOfThoseAlone(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	issue := apitest.CreateInteractionIssue(t, handler, "STANDR", "What a standing read fetches", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	observed := map[string]string{}
	for index := range 5 {
		check, words := "k1", fmt.Sprintf("Run %d failed.", index)
		if index == 4 {
			check = "k2"
		}
		recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(check, "fail", apitest.HeadCommit, map[string]any{"failed": 1, "observed": words}))
		observed[apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID] = words
	}
	for _, row := range []struct {
		target string
		kept   int
	}{
		{"/api/v1/issues/" + issue.Key + "/results?results=standing", 2},
		{"/api/v1/issues/" + issue.Key + "/results?check=k1", 4},
		{"/api/v2/issues/" + issue.Key + "/checks?results=standing", 2},
		{"/api/v2/issues/" + issue.Key + "/checks?check=k2", 1},
	} {
		request := apitest.NewDispatchRequest(t, http.MethodGet, row.target, nil, "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", row.target, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[struct {
			Checks []displaymodel.CheckBlock `json:"checks"`
			Items  []displaymodel.CheckBlock `json:"items"`
		}](t, response)
		var answered []string
		for _, check := range slices.Concat(answer.Checks, answer.Items) {
			for _, result := range check.Results {
				answered = append(answered, result.ID)
				if result.Observed != observed[result.ID] {
					t.Errorf("GET %s answers observed %q for the result %s, want %q", row.target, result.Observed, result.ID, observed[result.ID])
				}
			}
		}
		var fetched []string
		for _, statement := range trace.Take() {
			if !strings.Contains(statement.Sql, "observed") || !strings.Contains(statement.Sql, "from check_results") {
				continue
			}
			ids, named := statement.Args[0].([]string)
			if !named {
				t.Errorf("GET %s fetches the observed text of each result of the document: %s", row.target, statement.Sql)
			}
			fetched = append(fetched, ids...)
		}
		if len(answered) != row.kept || !eachHeadSame(fetched, answered) {
			t.Errorf("GET %s answers the results %v and fetches the observed text of %v, want %d results and the text of each", row.target, answered, fetched, row.kept)
		}
	}
}

func TestTheV2ChecksReadRefusesTheFormsTheV1ReadRefuses(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "STANDQ", "Refused forms", "A spec\n")
	for _, query := range []string{
		"results=all", "results=standing&results=standing", "results=standing&check=k1", "check=", "check=k1&check=k2",
		"comparisons=none", "comparisons=none&check=k1", "comparisons=all&results=standing", "results=standing&comparisons=none&comparisons=none",
	} {
		for _, path := range []string{"/api/v1/issues/" + issue.Key + "/results?", "/api/v2/issues/" + issue.Key + "/checks?"} {
			refused := apitest.DispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice")
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("GET %s%s: status=%d body=%s, want 400 INVALID_QUERY", path, query, refused.Code, refused.Body.String())
			}
		}
	}
}

func TestResultsStandingKeepsEachRulesNewestResult(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "STAND", "Standing results", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	for range 12 {
		testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1, "observed": "One case failed."}))
	}
	testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.HeadCommit, nil))
	path := "/api/v1/issues/" + issue.Key + "/results"
	read := func(query string) (*httptest.ResponseRecorder, apitest.IssueResults) {
		t.Helper()
		res := apitest.DispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice")
		if res.Code != http.StatusOK {
			t.Fatalf("results %s: %d %s", query, res.Code, res.Body)
		}
		return res, apitest.DecodeBody[apitest.IssueResults](t, res)
	}
	full, all := read("")
	small, standing := read("?results=standing")
	first := apitest.CheckOf(t, all, "k1")
	kept := apitest.CheckOf(t, standing, "k1")
	if len(first.Results) != 12 || first.ResultCount != nil {
		t.Fatalf("control: wanted twelve results, got %d", len(first.Results))
	}
	if kept.ResultCount == nil || *kept.ResultCount != 12 || len(kept.Results) != 1 ||
		kept.Results[0].ID != first.Results[0].ID || small.Body.Len() >= full.Body.Len() {
		t.Fatalf("standing returned %d results and %d bytes, default returned %d bytes", len(kept.Results), small.Body.Len(), full.Body.Len())
	}
	_, history := read("?check=k1")
	if len(history.Checks) != 1 || len(apitest.CheckOf(t, history, "k1").Results) != 12 ||
		!slices.EqualFunc(first.Results, apitest.CheckOf(t, history, "k1").Results,
			func(left, right displaymodel.CheckResult) bool { return left.ID == right.ID }) {
		t.Fatalf("check history must return only the requested check and all its results: %+v", history)
	}
	requireV2ReadsTheSameResults(t, handler, issue.Key, "k1")
	t.Logf("result response bytes: full=%d standing=%d", full.Body.Len(), small.Body.Len())
}

func TestResultsStandingKeepsPassStands(t *testing.T) {
	t.Parallel()
	check := displaymodel.CheckBlock{
		PassStands: displaymodel.CheckPassStands{
			Results:  []string{"by-overall"},
			Subjects: []model.PassStandsSubject{{Results: []string{"by-subject"}}},
		},
		Results: []displaymodel.CheckResult{
			{ID: "newest", NotCounted: "wrong_commit"},
			{ID: "newest-counted-retracted", Retracted: &model.CheckResultRetracted{}},
			{ID: "newest-standing", CheckWordsMoved: new(true)},
			{ID: "newest-naming-commit", CommitSHA: apitest.HeadCommit},
			{ID: "newest-at-basis", CommitStands: &model.ResultCommitStands{Answer: model.CommitAtBasis}},
			{ID: "dropped"},
			{ID: "by-overall"},
			{ID: "by-subject"},
		},
	}
	checkkit.KeepStandingResultsForTest(&check)
	var kept []string
	for _, result := range check.Results {
		kept = append(kept, result.ID)
	}
	want := []string{"newest", "newest-counted-retracted", "newest-standing", "newest-naming-commit", "newest-at-basis", "by-overall", "by-subject"}
	if !slices.Equal(kept, want) || check.ResultCount == nil || *check.ResultCount != 8 {
		t.Fatalf("kept %v, want %v and full count of eight", kept, want)
	}
}

func TestResultsStandingPropertyFixture(t *testing.T) {
	var seed uint32 = 0xb917c4
	next := func() uint32 {
		seed = 1664525*seed + 1013904223
		return seed >> 8
	}
	const checks = 3000
	masks := make([]byte, checks)
	for i := range masks {
		check := displaymodel.CheckBlock{}
		for row := range 8 {
			bits := next()
			result := displaymodel.CheckResult{
				CreatedAt: time.Unix(int64(8-row), 0),
				ID:        strconv.Itoa(row),
				Verdict:   "pass",
			}
			if bits&1 != 0 {
				result.Verdict = "fail"
			}
			if bits&2 != 0 {
				result.NotCounted = "other_deploy"
			}
			if bits&4 != 0 {
				result.CheckWordsMoved = new(true)
			}
			if bits&8 != 0 {
				result.Retracted = &model.CheckResultRetracted{}
			}
			if bits&16 != 0 {
				result.CommitSHA = strconv.Itoa(int((bits >> 6) & 3))
			}
			if bits&32 != 0 {
				result.CommitStands = &model.ResultCommitStands{Answer: model.CommitAtBasis}
			}
			check.Results = append(check.Results, result)
		}
		check.PassStands.Results = []string{strconv.Itoa(int(next() & 7))}
		checkkit.KeepStandingResultsForTest(&check)
		for _, result := range check.Results {
			row, err := strconv.Atoi(result.ID)
			if err != nil {
				t.Fatal(err)
			}
			masks[i] |= 1 << row
		}
	}
	t.Logf("standing-fixture: %s", base64.StdEncoding.EncodeToString(masks))
}

// A pass that counts a skipped case contradicts itself.
func TestResultRefusesAPassThatCountsASkippedCase(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESC", "Contradiction", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	refused := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"skipped": 1}))
	code, message := testserver.RefusalOf(t, refused)
	if refused.Code != http.StatusBadRequest || code != "RESULT_CONTRADICTS" || !strings.Contains(message, "1 skipped") {
		t.Fatalf("a pass counting a skipped case: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if accepted := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"skipped": 1})); accepted.Code != http.StatusCreated {
		t.Fatalf("a fail counting a skipped case: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
}

// A closed issue takes a result for an after-merge check — the production check runs only once
// the merge has closed the issue — and refuses a pre-merge one, while a document write on it
// stays refused. A comment is no such write: a closed issue takes one, and this states that the
// result route's exemption is not what lets it through.
func TestClosedIssueTakesAnAfterMergeResultAndStillRefusesADocumentWrite(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESX", "Closed", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.TwoChecks)
	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, owner,
		map[string]any{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close the issue: status=%d body=%s", closed.Code, closed.Body.String())
	}

	after := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil))
	if after.Code != http.StatusCreated {
		t.Fatalf("record an after-merge result on a closed issue: status=%d body=%s", after.Code, after.Body.String())
	}
	before := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.MergeCommit, nil))
	if code, _ := testserver.RefusalOf(t, before); before.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Fatalf("a pre-merge result on a closed issue: status=%d body=%s", before.Code, before.Body.String())
	}
	write := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n"}, "alice")
	if code, _ := testserver.RefusalOf(t, write); write.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Fatalf("a document write on a closed issue: status=%d body=%s", write.Code, write.Body.String())
	}
	comment := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/comments", map[string]any{"body": "A note."}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("a comment on a closed issue: status=%d body=%s, want 201", comment.Code, comment.Body.String())
	}
}

// A pre-merge result stands at the head of an open pull request of its check's issue. A push
// that moves that head leaves the result at another commit with no write of Dispatch's, and a
// result at the new head stands at it. Rewording one check moves its own words and leaves its
// sibling's alone, and restoring the words moves them back.
//
// The two facts are asserted apart at every step, which is what the surface states apart: a
// result of the reworded check still stands at the head Dispatch holds, and what changed is
// its check's words. One word for the two would hide which of them a reader is looking at.
//
// The issue resolves to a repository the App can read, which is what makes "this commit heads
// no pull request I know" another commit rather than an unknown.
func TestBeforeMergeResultFollowsTheHeadAndTheChecksWords(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESH", "acme/widgets", "Heads")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)

	first := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	stands := apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", first.Result.ID,
		"a result at the open head", model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.Kind != model.CheckBasisPullRequest || stands.Basis.Commit != apitest.HeadCommit {
		t.Fatalf("a result at the open head stands at %+v, want the pull request's head %s", stands.Basis, apitest.HeadCommit)
	}

	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.NewHeadCommit, "open", issue.Key)
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", first.Result.ID,
		"a result at the old head", model.CommitOtherCommit, false)
	moved := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)))
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", moved.Result.ID,
		"a result at the new head", model.CommitAtBasis, false)

	apitest.WriteHead(t, database, "acme/widgets", 8, apitest.MergeCommit, "open", "")
	stranger := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.MergeCommit, nil)))
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", stranger.Result.ID,
		"a result at another issue's head", model.CommitOtherCommit, false)

	sibling := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k3", "pass", apitest.NewHeadCommit, nil)))
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k1", moved.Result.ID, "a result of a reworded check", model.CommitAtBasis, true)
	apitest.StandsAt(t, read, "k3", sibling.Result.ID, "the sibling check's result", model.CommitAtBasis, false)
	if check, result := apitest.CheckOf(t, read, "k1"), apitest.ResultRead(t, read, "k1", moved.Result.ID); check.Version == result.CheckVersion {
		t.Fatalf("the reworded check is at version %d and its result recorded version %d, want two versions",
			check.Version, result.CheckVersion)
	}
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", moved.Result.ID,
		"a result of a check whose words were restored", model.CommitAtBasis, false)
}

func TestResultsStandingMayOmitComparisonsWithoutChangingVerdict(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESS", "acme/widgets", "Standing")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key,
		apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	read := func(query string) displaymodel.CheckBlock {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, owner+"/results?results=standing"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", query, response.Code, response.Body)
		}
		return apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "k1")
	}
	with := read("")
	if len(with.ComparedWith) != 1 || len(with.PassStands.Subjects) != 1 || with.PassStands.Answer != "yes" {
		t.Fatalf("control: the pass must stand at the fixture head; got %+v", with)
	}
	without := read("&comparisons=none")
	if len(without.ComparedWith) != 0 || len(without.PassStands.Subjects) != 0 ||
		without.PassStands.Answer != with.PassStands.Answer ||
		len(without.Results) != 1 || without.Results[0].ID != recorded.Result.ID {
		t.Fatalf("summary must omit the lists and keep the same pass and evidence, got %+v", without)
	}
	requireV2ReadsTheSameResults(t, handler, issue.Key, "k1")
}

// One before_merge check covers two pull requests. A tester records its pass at the head of the
// first, and the second has no tester, so its reviewer records the pass at the second's head.
// Each pass counts until a person approves a changed version of the check, and then neither
// counts.
func TestBeforeMergePassStaysCurrentUntilTheCheckChangeIsApproved(t *testing.T) {
	t.Parallel()
	const (
		repo         = "acme/widgets"
		branch       = "legion/work"
		reviewBranch = "legion/work.reviewed"
		checkID      = "receipt"
		firstWords   = "The command exits successfully."
		newWords     = "The command exits successfully and prints a receipt."
	)
	type pass struct {
		role, head string
		pull       int
		result     displaymodel.CheckResult
	}
	passes := []*pass{{role: "tester", head: apitest.HeadCommit, pull: 7}, {role: "reviewer", head: apitest.NearHeadCommit, pull: 8}}
	handler, database := testserver.ResultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESV", repo, "Approve a check change")
	apitest.PublishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		`:::check{#`+checkID+` when="before_merge" branches="`+branch+` `+reviewBranch+`" surface="cli" run="go test ./..." negative_control="Break the command and watch the check fail."}`+
			"\n"+firstWords+"\n:::\n")
	document := verification.Artifact.ID
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
	apitest.ApproveVersion(t, handler, document, "alice", 1)
	for _, p := range passes {
		apitest.WriteHead(t, database, repo, p.pull, p.head, "open", issue.Key)
	}
	apitest.SeedExec(t, database, "put the reviewed pull request on its own branch",
		`update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, repo, passes[1].pull, reviewBranch)

	for _, p := range passes {
		recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(checkID, "pass", p.head, map[string]any{"role": p.role}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record the %s's pass of Verification v1: status=%d body=%s", p.role, recorded.Code, recorded.Body.String())
		}
		p.result = apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result
		if p.result.ID == "" || p.result.Role != p.role || p.result.CheckVersion != 1 || p.result.CheckSHA256 == "" {
			t.Fatalf("recorded result = %+v, want the %s's pass pinned to the check's first version", p.result, p.role)
		}
	}

	assertStanding := func(stage, answer string, moved bool) {
		t.Run(stage, func(t *testing.T) {
			read := apitest.ReadResults(t, handler, issue.Key)
			check := apitest.CheckOf(t, read, checkID)
			stands := check.PassStands
			if stands.Answer != answer || len(stands.Subjects) != len(passes) {
				t.Fatalf("pass_stands = %q with subjects %+v; want %q at the heads of both pull requests", stands.Answer, stands.Subjects, answer)
			}
			for _, p := range passes {
				var counted []string
				if answer == model.PassStandsYes {
					counted = []string{p.result.ID}
				}
				at := slices.IndexFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
					return subject.Basis.PullRequest != nil && *subject.Basis.PullRequest == p.pull
				})
				if at < 0 {
					t.Fatalf("no subject for pull request %d: %+v", p.pull, stands.Subjects)
				}
				subject := stands.Subjects[at]
				if basis := subject.Basis; basis.Kind != model.CheckBasisPullRequest || basis.Commit != p.head || basis.Merged {
					t.Errorf("basis = %+v, want open pull request %d at unchanged head %s", basis, p.pull, p.head)
				}
				if subject.Answer != answer || !slices.Equal(subject.Results, counted) {
					t.Errorf("the head of pull request %d answers %q (%s) from results %v; want %q from the %s's %v",
						p.pull, subject.Answer, subject.Reason, subject.Results, answer, p.role, counted)
				}
				result := apitest.ResultRead(t, read, checkID, p.result.ID)
				if result.CheckVersion != 1 || result.CheckSHA256 != p.result.CheckSHA256 || result.Role != p.role ||
					result.Verdict != "pass" || result.CommitSHA != p.head || result.Retracted != nil ||
					result.CommitStands == nil || result.CommitStands.Answer != model.CommitAtBasis {
					t.Errorf("result = %+v, want the %s's original unretracted v1 pass still at the same head", result, p.role)
				}
				if got := result.CheckWordsMoved; got == nil || *got != moved {
					t.Errorf("the %s's check_words_moved = %t (absent %t), want %t", p.role, got != nil && *got, got == nil, moved)
				}
			}
		})
	}
	assertStanding("approved-v1", model.PassStandsYes, false)

	apitest.ReviseDocument(t, handler, document, firstWords, newWords, 2)
	if markdown := testserver.VersionMarkdown(t, handler, document, 2); !strings.Contains(markdown, newWords) {
		t.Fatalf("Verification v2 = %q, want the changed check %q", markdown, newWords)
	}
	if reviews := apitest.ListReviews(t, handler, document); len(reviews) != 1 || reviews[0].Version != 1 || reviews[0].State != "approved" {
		t.Fatalf("reviews after drafting Verification v2 = %+v, want only the approval of v1", reviews)
	}
	assertStanding("draft-v2", model.PassStandsYes, false)

	apitest.ApproveVersion(t, handler, document, "alice", 2)
	assertStanding("approved-v2", model.PassStandsNo, true)

	for _, p := range passes {
		fresh := apitest.WantStatus(t, "record a fresh pass of the approved check", testserver.RecordResult(t, handler, issue.Key,
			apitest.ResultBody(checkID, "pass", p.head, map[string]any{"role": p.role})), http.StatusCreated)
		result := apitest.DecodeBody[apitest.RecordedResult](t, fresh).Result
		if result.ID == "" || result.ID == p.result.ID || result.CheckVersion != 2 || result.CheckSHA256 == p.result.CheckSHA256 {
			t.Fatalf("fresh result = %+v; want a distinct pass of the changed check at %s", result, p.head)
		}
		p.result = result
	}
	current := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), checkID).PassStands
	for _, p := range passes {
		if !slices.ContainsFunc(current.Subjects, func(subject model.PassStandsSubject) bool {
			return subject.Basis.PullRequest != nil && *subject.Basis.PullRequest == p.pull &&
				subject.Basis.Commit == p.head && subject.Answer == model.PassStandsYes &&
				slices.Equal(subject.Results, []string{p.result.ID})
		}) {
			t.Fatalf("fresh pass %s of pull %d at unchanged head %s does not stand: %+v", p.result.ID, p.pull, p.head, current)
		}
	}
}

func TestVerificationResultsWithAndWithoutAnApprovalRequirement(t *testing.T) {
	t.Parallel()
	const (
		repo       = "acme/widgets"
		check      = "receipt"
		added      = "new-check"
		firstWords = "The command exits successfully."
		liveWords  = "The command exits successfully and prints a receipt."
	)
	for _, test := range []struct {
		name     string
		steps    []string
		approved bool
	}{
		{"no steps", []string{}, false},
		{"only the retired decisions step", []string{"decisions"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database := testserver.ResultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
			issue := testserver.IssueInRepository(t, handler, "RESN", repo, "Checks without an approval gate")
			if _, err := database.Pool.Exec(t.Context(), `update projects set gated_steps = $1 where key = 'RESN'`, test.steps); err != nil {
				t.Fatalf("set the project's gated steps: %v", err)
			}
			owner := "/api/v1/issues/" + issue.Key
			document := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, firstWords)).Artifact.ID
			apitest.ApproveVersion(t, handler, document, "alice", 1)
			apitest.WriteHead(t, database, repo, 7, apitest.HeadCommit, "open", issue.Key)
			initial := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(check, "pass", apitest.HeadCommit, nil))
			if initial.Code != http.StatusCreated {
				t.Fatalf("record the original pass: status=%d body=%s", initial.Code, initial.Body.String())
			}
			original := apitest.DecodeBody[apitest.RecordedResult](t, initial).Result
			draft := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, liveWords)+"\n"+
				apitest.CheckStatesBlock(added, apitest.CiCheckOrdinary, "The receipt identifies the command."))
			if draft.Version.Number != 2 {
				t.Fatalf("draft version = %d, want 2", draft.Version.Number)
			}

			if test.approved {
				read := apitest.ReadResults(t, handler, issue.Key)
				if len(read.Checks) != 1 || read.Checks[0].BlockID != check || read.Checks[0].Version != 1 {
					t.Fatalf("checks with stored gated steps %v = %+v, want only the approved check at v1", test.steps, read.Checks)
				}
				apitest.StandsAt(t, read, check, original.ID, "the approved check while the draft changes it", model.CommitAtBasis, false)
				return
			}

			t.Run("read", func(t *testing.T) {
				read := apitest.ReadResults(t, handler, issue.Key)
				apitest.StandsAt(t, read, check, original.ID, "the pass before the live check changed", model.CommitAtBasis, true)
				if got := apitest.CheckOf(t, read, added).Version; got != 2 {
					t.Errorf("added check version = %d, want 2", got)
				}
			})
			for _, id := range []string{check, added} {
				t.Run("record "+id, func(t *testing.T) {
					response := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(id, "pass", apitest.HeadCommit, nil))
					if response.Code != http.StatusCreated {
						t.Fatalf("record a pass for %s at v2: status=%d body=%s", id, response.Code, response.Body.String())
					}
					got := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
					if got.CheckVersion != 2 || got.CheckSHA256 == "" || got.CheckSHA256 == original.CheckSHA256 {
						t.Errorf("pass for %s = %+v, want a v2 pass with a new digest", id, got)
					}
				})
			}
		})
	}
}

func standingResultsClock(served *api.ServerForTest) *clocktest.Fake {
	stamps := clocktest.New(time.Now().UTC().Truncate(time.Second))
	(*api.ServerResultsClockForTest(served)) = stamps.Now
	return stamps
}

// A result at a commit the repository of the check's issue does not hold is refused, and
// nothing of it is stored. The one answer that proves absence is GitHub's 422 whose message
// begins `No commit found for SHA`, so a commit of the right shape that the repository never
// held — a mistyped head, a commit of a branch nobody pushed — never becomes a row a reader
// takes for the real head.
func TestResultAtACommitTheRepositoryDoesNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHubHolding(t, map[string]bool{"acme/widgets": true},
		map[string]bool{apitest.HeadCommit: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESQ", "acme/widgets", "Unknown commit")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	refused := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.NearHeadCommit, nil))
	code, text := testserver.RefusalOf(t, refused)
	if refused.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("a result at a commit the repository does not hold: status=%d body=%s",
			refused.Code, refused.Body.String())
	}
	if !strings.Contains(text, apitest.NearHeadCommit) || !strings.Contains(text, "acme/widgets") {
		t.Fatalf("the refusal reads %q, want the commit %s and the repository acme/widgets named",
			text, apitest.NearHeadCommit)
	}

	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the refused check holds %+v, want no result", results)
	}
	if events := resultEventsOn(t, database, issue.Key); events != 0 {
		t.Fatalf("the check's issue holds %d result.recorded events, want none", events)
	}
}

func resultEventsOn(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and type = 'result.recorded'
	`, key).Scan(&count); err != nil {
		t.Fatalf("count %s's result.recorded events: %v", key, err)
	}
	return count
}

// A result at a commit the repository does hold is stored, as every result was before the
// commit was asked about at all: the row stands under its check and the event is on the
// check's issue.
func TestResultAtACommitTheRepositoryHoldsIsStored(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHubHolding(t, map[string]bool{"acme/widgets": true},
		map[string]bool{apitest.HeadCommit: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESY", "acme/widgets", "Held commit")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("a result at a commit the repository holds: status=%d body=%s",
			recorded.Code, recorded.Body.String())
	}
	stored := apitest.DecodeBody[apitest.RecordedResult](t, recorded)
	if stored.Result.CommitSHA != apitest.HeadCommit {
		t.Fatalf("the stored result is at %s, want %s", stored.Result.CommitSHA, apitest.HeadCommit)
	}
	results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results
	if len(results) != 1 || results[0].ID != stored.Result.ID {
		t.Fatalf("k1's results = %+v, want the one result %s", results, stored.Result.ID)
	}
	if events := resultEventsOn(t, database, issue.Key); events != 1 {
		t.Fatalf("the check's issue holds %d result.recorded events, want one", events)
	}
}

// A check whose issue resolves to a repository the App is not installed on refuses nothing:
// the installation lookup answers 404, so no token is minted and the commit is never asked
// about, which says only that Dispatch cannot tell whether the commit is held. The result is
// stored although the fixture's GitHub holds no such commit anywhere, and the check compares
// with nothing for that reason, since nothing can teach Dispatch that repository's heads
// either.
func TestResultAtAnUnreadableRepositoryIsStoredAndComparesWithNothing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHubHolding(t, map[string]bool{"acme/widgets": true},
		map[string]bool{apitest.HeadCommit: true}, func(string, string) string { return "diverged" })
	hidden := testserver.IssueInRepository(t, handler, "RESZ", "acme/hidden", "Unreadable")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+hidden.Key, "verification.md", apitest.TwoChecks)

	recorded := testserver.RecordResult(t, handler, hidden.Key, apitest.ResultBody("k1", "pass", apitest.NearHeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("a result of a repository the App cannot read: status=%d body=%s",
			recorded.Code, recorded.Body.String())
	}
	stored := apitest.DecodeBody[apitest.RecordedResult](t, recorded)
	read := apitest.ReadResults(t, handler, hidden.Key)
	apitest.ComparedNothing(t, read, "k1", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
	stands := apitest.StandsAt(t, read, "k1", stored.Result.ID,
		"a result of a repository the App cannot read", model.CommitUnknown, false)
	if stands.Reason != model.ReasonRepositoryUnreadable {
		t.Fatalf("a result of a repository the App cannot read is unknown for %q, want %q",
			stands.Reason, model.ReasonRepositoryUnreadable)
	}
	if events := resultEventsOn(t, database, hidden.Key); events != 1 {
		t.Fatalf("the check's issue holds %d result.recorded events, want one", events)
	}
}

// An issue whose work spans two repositories links the pull request of the second one, and a
// result at that pull request's head names a commit of a repository the issue does not resolve
// to. Such a commit is taken when the issue's external links name an open or merged pull request
// of the repository that holds it, and refused as before when they do not. The issue's own
// repository is asked first, and its links are read only when GitHub does not say that
// repository holds the commit: when GitHub proves it does not, and when the read of it fails.
// The read-through after the write reads the repository that holds the commit, so the linked
// repository's pull request is learned from that repository.
//
// Each row links the issue to its own set of pull requests and records one result. The rows
// run in order on one issue, each in a subtest of its own, so a row that fails does not stop
// the rows after it.
func TestResultAtACommitOfARepositoryTheIssueLinksAPullRequestIn(t *testing.T) {
	t.Parallel()
	const linkedCommit = "7777777777777777777777777777777777777777"
	const (
		openPull   = "https://github.com/acme/tools/pull/7"
		mergedPull = "https://github.com/acme/tools/pull/9"
		closedPull = "https://github.com/acme/tools/pull/8"
	)
	linked := &apitest.LinkedGitHub{
		Held: map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
		Pulls: map[string]string{
			"acme/tools#7": "open", "acme/tools#8": "closed", "acme/tools#9": "merged", "acme/sealed#5": "open",
		},
		Heads:       map[string]int{"acme/tools@" + linkedCommit: 7},
		Uninstalled: []string{"acme/elsewhere"},
		Sealed:      []string{"acme/sealed"},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELK", "acme/widgets", "Work in two repositories")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	for _, row := range []struct {
		name        string
		links       []string
		commit      string
		refused     bool
		readThrough string
		stateReads  int
	}{
		{
			name:   "a commit only a repository the issue does not link holds is refused",
			commit: linkedCommit, refused: true,
		},
		{
			name:  "the same commit is taken once the issue links an open pull request of its repository",
			links: []string{openPull}, commit: linkedCommit,
			readThrough: "acme/tools", stateReads: 1,
		},
		{
			name:  "a merged pull request of that repository counts as an open one does",
			links: []string{mergedPull}, commit: linkedCommit,
			readThrough: "acme/tools", stateReads: 1,
		},
		{
			name:  "the repository of a pull request that closed without a merge does not count",
			links: []string{closedPull}, commit: linkedCommit, refused: true,
			stateReads: 1,
		},
		{
			name:  "a commit of the issue's own repository is taken as before, with no link read",
			links: []string{openPull}, commit: apitest.HeadCommit,
			readThrough: "acme/widgets",
		},
		{
			name:  "a commit neither repository holds is refused, naming both",
			links: []string{openPull}, commit: apitest.NearHeadCommit, refused: true,
			stateReads: 1,
		},
		{
			name:  "a link to a pull request GitHub answers 404 for lets no unheld commit through",
			links: []string{"https://github.com/acme/tools/pull/404"}, commit: apitest.NearHeadCommit, refused: true,
			stateReads: 1,
		},
		{
			name:  "a link to a pull request of a repository the App is not installed on lets no unheld commit through",
			links: []string{"https://github.com/acme/elsewhere/pull/3"}, commit: apitest.NearHeadCommit, refused: true,
		},
		{
			name:  "a link to a pull request of a repository whose commits the App cannot read lets no unheld commit through",
			links: []string{"https://github.com/acme/sealed/pull/5"}, commit: apitest.NearHeadCommit, refused: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			apitest.LinkPullRequests(t, handler, issue.Key, row.links...)
			eventsBefore := resultEventsOn(t, database, issue.Key)
			toolsReadsBefore, toolsAsksBefore := linked.Counts("acme/tools")
			_, widgetsAsksBefore := linked.Counts("acme/widgets")

			recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", row.commit, nil))

			toolsReads, toolsAsks := linked.Counts("acme/tools")
			_, widgetsAsks := linked.Counts("acme/widgets")
			stored := resultEventsOn(t, database, issue.Key) - eventsBefore
			if row.refused {
				code, _ := testserver.RefusalOf(t, recorded)
				if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
					t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
				}
				if stored != 0 {
					t.Errorf("the refused result appended %d result.recorded events, want none", stored)
				}
			} else {
				if recorded.Code != http.StatusCreated {
					t.Fatalf("status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
				}
				if stored != 1 {
					t.Errorf("the stored result appended %d result.recorded events, want one", stored)
				}
			}
			if got := toolsReads - toolsReadsBefore; got != row.stateReads {
				t.Errorf("the record read the state of %d linked pull requests, want %d", got, row.stateReads)
			}
			asked := map[string]int{"acme/tools": toolsAsks - toolsAsksBefore, "acme/widgets": widgetsAsks - widgetsAsksBefore}
			for repo, asks := range asked {
				want := 0
				if repo == row.readThrough {
					want = 1
				}
				if asks != want {
					t.Errorf("the read-through asked %s %d times, want %d", repo, asks, want)
				}
			}
		})
	}

	var heads int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pull_request_heads where repo = 'acme/tools' and number = 7 and head_sha = $1
	`, linkedCommit).Scan(&heads); err != nil {
		t.Fatalf("read the pull request the read-through stored: %v", err)
	}
	if heads != 1 {
		t.Fatalf("pull_request_heads holds %d rows of acme/tools#7 at %s, want the one the read-through learned", heads, linkedCommit)
	}
}

// A pull request the issue links, open or merged, in a repository the issue does not resolve to
// is one of the heads its `before_merge` checks compare their results with, as a pull request
// attributed to the issue is (delivery.Attributor.HeadsAttributedTo). The link is matched to the stored
// row by the row's repository and number, so the head the row holds is the head the read uses,
// however a push moved it. A result at that head stands at it; a push that moves the head
// leaves that result at another commit, as it does in the issue's own repository; and a result
// at the new head stands at the new head. A linked pull request that closed without a merge is
// no head. A link to a pull request of the issue's own repository adds nothing, since the
// attribution alone decides which pull requests of that repository are the issue's.
func TestAResultAtTheHeadOfALinkedPullRequestFollowsThatHead(t *testing.T) {
	t.Parallel()
	const (
		linkedCommit = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a"
		movedCommit  = "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
		closedCommit = "7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c"
		ownCommit    = "7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d"
	)
	linked := &apitest.LinkedGitHub{
		Held: map[string][]string{
			"acme/widgets": {ownCommit},
			"acme/tools":   {linkedCommit, movedCommit, closedCommit},
		},
		Pulls: map[string]string{"acme/tools#7": "open", "acme/tools#8": "closed"},
		Heads: map[string]int{"acme/tools@" + linkedCommit: 7},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELH", "acme/widgets", "Heads in two repositories")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue.Key,
		"https://github.com/acme/tools/pull/7",
		"https://github.com/acme/tools/pull/8",
		"https://github.com/acme/widgets/pull/9")
	apitest.WriteHead(t, database, "acme/tools", 8, closedCommit, "closed", "")
	apitest.WriteHead(t, database, "acme/widgets", 9, ownCommit, "open", "")

	first := testserver.RecordStored(t, handler, issue.Key, "k1", linkedCommit)
	stands := apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", first.ID,
		"a result at the head of the linked open pull request", model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Kind != model.CheckBasisPullRequest || basis.Repo != "acme/tools" ||
		basis.Commit != linkedCommit || basis.PullRequest == nil || *basis.PullRequest != 7 {
		t.Fatalf("a result at the head of the linked open pull request stands at %+v, want acme/tools#7 at %s", basis, linkedCommit)
	}

	apitest.WriteHead(t, database, "acme/tools", 7, movedCommit, "open", "")
	linked.Mu.Lock()
	delete(linked.Heads, "acme/tools@"+linkedCommit)
	linked.Heads["acme/tools@"+movedCommit] = 7
	linked.Mu.Unlock()
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", first.ID,
		"a result at the linked pull request's old head", model.CommitOtherCommit, false)
	moved := testserver.RecordStored(t, handler, issue.Key, "k1", movedCommit)
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", moved.ID,
		"a result at the linked pull request's new head", model.CommitAtBasis, false)

	closed := testserver.RecordStored(t, handler, issue.Key, "k1", closedCommit)
	own := testserver.RecordStored(t, handler, issue.Key, "k1", ownCommit)
	read := apitest.ReadResults(t, handler, issue.Key)
	for _, basis := range apitest.CheckOf(t, read, "k1").ComparedWith {
		if basis.Commit == closedCommit || basis.Commit == ownCommit {
			t.Fatalf("k1 compares with %+v, want neither %s nor %s", apitest.CheckOf(t, read, "k1").ComparedWith, closedCommit, ownCommit)
		}
	}
	apitest.StandsAt(t, read, "k1", closed.ID,
		"a result at the head of the linked pull request that closed without a merge", model.CommitOtherCommit, false)
	apitest.StandsAt(t, read, "k1", own.ID,
		"a result at the head of a linked pull request of the issue's own repository", model.CommitOtherCommit, false)
}

// A branch check's result at the merge commit of a pull request its issue links in a second
// repository is compared with the branches of that repository, which holds the commit, and not
// with those of the repository the issue resolves to: asked there, GitHub answers the compare
// read 404 for a commit that repository does not hold, and the result would read unknown for
// good. The record stores the repository it found the commit in beside the result, and only
// for such a result: a result at a commit of the issue's own repository stores none and is
// compared there only where Dispatch holds an own merge of the work.
//
// A result can be current on a linked base before a landing satisfies the check.
func TestABranchChecksResultAtALinkedPullRequestsMergeCommitIsComparedInThatRepository(t *testing.T) {
	t.Parallel()
	const (
		toolsMerge       = "8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a"
		integrationMerge = "8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b"
		ownMerge         = "8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c"
	)
	linked := &apitest.LinkedGitHub{
		Held: map[string][]string{
			"acme/widgets": {ownMerge},
			"acme/tools":   {toolsMerge, integrationMerge},
		},
		Pulls: map[string]string{"acme/tools#9": "merged", "acme/tools#10": "merged"},
		Merged: map[string]apitest.LinkedMerge{
			"acme/tools#9": {Title: "The work", HeadRef: "work", HeadSHA: apitest.HeadCommit, Base: "main",
				MergeCommit: toolsMerge, MergedAt: "2026-11-20T12:00:00Z"},
			"acme/tools#10": {Title: "The integration work", HeadRef: "integration", HeadSHA: apitest.NewHeadCommit, Base: "integration/x",
				MergeCommit: integrationMerge, MergedAt: "2026-11-21T12:00:00Z"},
		},
		Branches: map[string][]string{
			"acme/widgets:main":        {ownMerge},
			"acme/tools:main":          {toolsMerge},
			"acme/tools:integration/x": {integrationMerge},
		},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	trunk := testserver.IssueInRepository(t, handler, "RELB", "acme/widgets", "Merged into the second repository's trunk").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+trunk, "verification.md", apitest.AfterMergeAndDefaultChecks)
	integration := apitest.IssueOfProject(t, handler, "RELB", "Merged into the second repository's integration branch",
		apitest.AfterMergeAndDefaultChecks)
	apitest.LinkPullRequests(t, handler, trunk, "https://github.com/acme/tools/pull/9")
	apitest.WriteHeadOnBase(t, database, "acme/tools", 9, apitest.HeadCommit, "merged", "", "main")
	apitest.WriteHeadOnBase(t, database, "acme/tools", 10, apitest.NewHeadCommit, "merged", "", "integration/x")

	linkedAfter := testserver.RecordStored(t, handler, trunk, "k4", toolsMerge)
	linkedDefault := testserver.RecordStored(t, handler, trunk, "k5", toolsMerge)
	own := testserver.RecordStored(t, handler, trunk, "k4", ownMerge)
	if repo := apitest.StoredCommitRepo(t, database, linkedAfter); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the result at the linked merge commit stored commit_repo %v, want acme/tools", repo)
	}
	if repo := apitest.StoredCommitRepo(t, database, own); repo != nil {
		t.Fatalf("the result at a commit of the issue's own repository stored commit_repo %q, want none", *repo)
	}

	toolsBefore, widgetsBefore := linked.CompareReads("acme/tools"), linked.CompareReads("acme/widgets")
	read := apitest.ReadResults(t, handler, trunk)
	stands := apitest.StandsAt(t, read, "k4", linkedAfter.ID,
		"an after_merge result at the merge commit of the linked pull request", model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Kind != model.CheckBasisBranch || basis.Branch != "main" ||
		basis.Repo != "acme/tools" {
		t.Fatalf("the after_merge result at the linked merge commit stands at %+v, want the branch main of acme/tools", basis)
	}
	apitest.StandsAt(t, read, "k5", linkedDefault.ID,
		"a default_branch result at the merge commit of the linked pull request", model.CommitAtBasis, false)
	ownStands := apitest.StandsAt(t, read, "k4", own.ID,
		"an after_merge result at a commit of the issue's own trunk with no own merge", model.CommitOtherCommit, false)
	if ownStands.Basis != nil {
		t.Fatalf("the own result stands at %+v, want no basis without an own merge", ownStands)
	}
	if compared := apitest.CheckOf(t, read, "k4").ComparedWith; len(compared) != 2 || compared[0].Branch != "main" ||
		compared[0].Repo != "" || compared[0].MergeCommit != "" || compared[1].Repo != "acme/tools" ||
		compared[1].Branch != "main" || compared[1].MergeCommit != toolsMerge {
		t.Fatalf("the after_merge check compared with %+v, want own main without a merge and linked main at its merge", compared)
	}
	if stood := apitest.CheckOf(t, read, "k5").PassStands; stood.Answer != model.PassStandsYes {
		t.Fatalf("the default_branch check answers pass_stands %+v, want yes", stood)
	}
	if got := linked.CompareReads("acme/tools") - toolsBefore; got != 0 {
		t.Errorf("the refreshed merge already seeded its branch, but the read asked GitHub %d times", got)
	}
	if got := linked.CompareReads("acme/widgets") - widgetsBefore; got != 0 {
		t.Errorf("the read made %d compare reads of acme/widgets, want 0", got)
	}

	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merged_at = $1::text::timestamptz
		where repo = 'acme/tools' and number = 10`, linked.Merged["acme/tools#10"].MergedAt); err != nil {
		t.Fatal(err)
	}
	apitest.LinkPullRequests(t, handler, trunk, "https://github.com/acme/tools/pull/9", "https://github.com/acme/tools/pull/10")
	withSide := apitest.ReadResults(t, handler, trunk)
	apitest.StandsAt(t, withSide, "k4", linkedAfter.ID, "a later linked merge into a side branch", model.CommitAtBasis, false)
	if got := apitest.CheckOf(t, withSide, "k4").ComparedWith; len(got) != 2 || got[1].Repo != "acme/tools" ||
		got[1].Branch != "main" || got[1].MergeCommit != toolsMerge {
		t.Fatalf("after the linked side merge, compared with %+v, want linked main at %s", got, toolsMerge)
	}
	apitest.LinkPullRequests(t, handler, trunk, "https://github.com/acme/tools/pull/9")
	apitest.LinkPullRequests(t, handler, integration, "https://github.com/acme/tools/pull/10")

	onIntegration := testserver.RecordStored(t, handler, integration, "k4", integrationMerge)
	offTrunk := testserver.RecordStored(t, handler, integration, "k5", integrationMerge)
	read = apitest.ReadResults(t, handler, integration)
	apitest.ComparedNothing(t, read, "k4", model.ReasonNotMerged, model.PassStandsNo)
	linkedBase := apitest.StandsAt(t, read, "k4", onIntegration.ID, "a result at a side-only linked merge", model.CommitAtBasis, false)
	if linkedBase.Basis == nil || linkedBase.Basis.Repo != "acme/tools" || linkedBase.Basis.Branch != "integration/x" {
		t.Errorf("the linked result lost its repository or base: %+v", linkedBase)
	}
	apitest.StandsAt(t, read, "k5", offTrunk.ID,
		"a default_branch result at a commit only the linked integration branch carries", model.CommitOtherCommit, false)
}

// An after-merge check waits for this work's merge, even when the repository's default branch
// carries one result commit already. With no merge, it asks no branch-commit question.
func TestAfterMergeResultWithNoPullRequestWaitsForAMerge(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	handler, _ := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		calls.Add(1)
		if base == "main" && head == apitest.MergeCommit {
			return "behind"
		}
		return "diverged"
	})
	issue := testserver.IssueInRepository(t, handler, "RESM", "acme/widgets", "Merged results")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	onTrunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
	offTrunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.StrayCommit, nil)))
	before := calls.Load()
	if before != 0 {
		t.Fatalf("recording a result made %d compare calls, want none", before)
	}
	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.ComparedNothing(t, read, "k2", model.ReasonNotMerged, model.PassStandsNo)
	apitest.StandsAt(t, read, "k2", onTrunk.Result.ID, "a trunk result before this work merged", model.CommitOtherCommit, false)
	apitest.StandsAt(t, read, "k2", offTrunk.Result.ID, "an unmerged-branch result before this work merged", model.CommitOtherCommit, false)
	if spent := calls.Load() - before; spent != 0 {
		t.Fatalf("an issue without a merge asked %d branch questions, want none", spent)
	}
	apitest.ReadResults(t, handler, issue.Key)
	if spent := calls.Load() - before; spent != 0 {
		t.Fatalf("a second read without a merge asked %d branch questions, want none", spent)
	}
}

func TestAfterMergeResultWaitsForADefaultBranchMerge(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		calls.Add(1)
		if base == "integration/x" && head == apitest.IntegrationCommit {
			return "behind"
		}
		return "diverged"
	})
	issue := testserver.IssueInRepository(t, handler, "RESM", "acme/widgets", "Merged into an integration branch")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.AfterMergeAndDefaultChecks)
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 41, apitest.HeadCommit, issue.Key, "integration/x", apitest.IntegrationCommit)

	onBase := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k4", "pass", apitest.IntegrationCommit, nil)))
	offBase := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k4", "pass", apitest.StrayCommit, nil)))
	trunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k5", "pass", apitest.IntegrationCommit, nil)))

	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.ComparedNothing(t, read, "k4", model.ReasonNotMerged, model.PassStandsNo)
	apitest.StandsAt(t, read, "k4", onBase.Result.ID, "a result on the side branch", model.CommitAtBasis, false)
	apitest.StandsAt(t, read, "k4", offBase.Result.ID, "a result on neither branch", model.CommitOtherCommit, false)
	if compared := apitest.CheckOf(t, read, "k5").ComparedWith; len(compared) != 1 || compared[0].Branch != "main" {
		t.Fatalf("the default-branch check compared with %+v, want main alone", compared)
	}
	apitest.StandsAt(t, read, "k5", trunk.Result.ID,
		"a default-branch result at a commit only the integration branch holds", model.CommitOtherCommit, false)
	if stood := apitest.CheckOf(t, read, "k5").PassStands; stood.Answer != model.PassStandsNo {
		t.Fatalf("the default-branch check answers pass_stands %+v, want no", stood)
	}
	before := calls.Load()
	apitest.ReadResults(t, handler, issue.Key)
	if spent := calls.Load(); before != 2 || spent != before {
		t.Fatalf("reading the unrelated commit made %d then %d compare calls, want each branch read once", before, spent-before)
	}
}

// A default_branch check can follow work from an integration branch to its default-branch landing.
func TestDefaultBranchResultStaysOnTheTrunkForAnIssueMergedElsewhere(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		switch {
		case base == "integration/x" && head == apitest.IntegrationCommit:
			return "behind"
		case base == "main" && head == apitest.MergeCommit:
			return "behind"
		}
		return "diverged"
	})
	issue := testserver.IssueInRepository(t, handler, "RESJ", "acme/widgets", "Trunk check of an integration-branch issue")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.AfterMergeAndDefaultChecks)
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 42, apitest.HeadCommit, issue.Key, "integration/x", apitest.IntegrationCommit)
	writeKnownBranchLanding(t, database, 142, "integration/x", "main", apitest.IntegrationCommit, apitest.MergeCommit)

	onIntegration := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k5", "pass", apitest.IntegrationCommit, nil)))
	onTrunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k5", "pass", apitest.MergeCommit, nil)))

	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k5", onIntegration.Result.ID,
		"a default-branch result at a commit only the branch the issue merged into holds",
		model.CommitOtherCommit, false)
	apitest.StandsAt(t, read, "k5", onTrunk.Result.ID,
		"a default-branch result at a commit the default branch holds", model.CommitAtBasis, false)
}

// An open issue does not borrow its neighbour's merge. Its after-merge check compares with
// nothing even where main carries one of its result commits.
func TestAfterMergeResultDoesNotBorrowANeighboursMerge(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		switch {
		case base == "main" && head == apitest.MergeCommit:
			return "behind"
		case base == "integration/x" && head == apitest.IntegrationCommit:
			return "behind"
		}
		return "diverged"
	})
	neighbour := testserver.IssueInRepository(t, handler, "RESP", "acme/widgets", "Merged into an integration branch")
	issue := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESP", "title": "Still open", "spec": "A spec\n"}, "alice"))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.WriteHeadOnBase(t, database, "acme/widgets", 43, apitest.NewHeadCommit, "merged", neighbour.Key, "integration/x")
	apitest.WriteHead(t, database, "acme/widgets", 44, apitest.HeadCommit, "open", issue.Key)

	onTrunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
	onNeighboursBranch := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.IntegrationCommit, nil)))

	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k2", onTrunk.Result.ID,
		"an after-merge result of an issue Dispatch holds no merge of, at a default-branch commit",
		model.CommitOtherCommit, false)
	apitest.StandsAt(t, read, "k2", onNeighboursBranch.Result.ID,
		"an after-merge result of an issue Dispatch holds no merge of, at a commit only another issue's integration branch holds",
		model.CommitOtherCommit, false)
	apitest.ComparedNothing(t, read, "k2", model.ReasonNotMerged, model.PassStandsNo)
}

// A merged row with no base branch leaves its merge requirement unknown. The actual default
// branch is still named; a result on it is unknown, while a result off it is at another commit.
func TestAfterMergeResultWaitsWhenTheMergedRowNamesNoBaseBranch(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHubWithDefaultBranch(t, map[string]bool{"acme/widgets": true}, nil, "trunk",
		func(base, head string) string {
			if base == "trunk" && head == apitest.MergeCommit {
				return "behind"
			}
			return "diverged"
		})
	issue := testserver.IssueInRepository(t, handler, "RESV", "acme/widgets", "Merged before the base branch was carried")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.WriteHeadOnBase(t, database, "acme/widgets", 45, apitest.HeadCommit, "merged", issue.Key, "")

	onTrunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
	offTrunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.StrayCommit, nil)))

	read := apitest.ReadResults(t, handler, issue.Key)
	if compared := apitest.CheckOf(t, read, "k2").ComparedWith; len(compared) != 1 || compared[0].Branch != "trunk" {
		t.Fatalf("the after-merge check compared with %+v, want the resolved default branch trunk", compared)
	}
	apitest.StandsAt(t, read, "k2", onTrunk.Result.ID,
		"an after-merge result of an issue whose merged row names no base branch, at a commit the default branch carries",
		model.CommitUnknown, false)
	apitest.StandsAt(t, read, "k2", offTrunk.Result.ID,
		"an after-merge result of an issue whose merged row names no base branch, at a commit no branch carries",
		model.CommitOtherCommit, false)
}

// Where the App cannot read the check's issue's repository, the check compares with nothing
// for that reason and its results are unknown. An issue that resolves to no repository at all
// is the other kind of nothing: there is no pull request and no branch, so its results stand
// at another commit and no pass of them stands.
func TestAfterMergeResultIsUnknownWhenTheAppCannotReadTheRepository(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{}, func(string, string) string { return "behind" })
	apitest.CreateTestProject(t, handler, "RESU")
	testserver.SetDefaultRepository(t, handler, "RESU", "acme/hidden")
	issue := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESU", "title": "Unreadable", "spec": "A spec\n"}, "alice"))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.WriteHeadOnBase(t, database, "acme/hidden", 70, apitest.HeadCommit, "merged", issue.Key, "")

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.ComparedNothing(t, read, "k2", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
	stands := apitest.StandsAt(t, read, "k2", recorded.Result.ID,
		"a result of a repository the App cannot read", model.CommitUnknown, false)
	if stands.Reason != model.ReasonRepositoryUnreadable {
		t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonRepositoryUnreadable)
	}

	loose := apitest.CreateInteractionIssue(t, handler, "RESN", "No repository", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+loose.Key, "verification.md", apitest.TwoChecks)
	none := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, loose.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
	looseRead := apitest.ReadResults(t, handler, loose.Key)
	apitest.ComparedNothing(t, looseRead, "k2", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
	apitest.StandsAt(t, looseRead, "k2", none.Result.ID,
		"a result of an issue with no repository", model.CommitOtherCommit, false)
}

// If this test fails because it is brittle, delete it.
func TestAfterMergeResultUsesTheGitHubDefaultBranch(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	handler, database := testserver.ResultsGitHubWithDefaultBranch(t, map[string]bool{"acme/widgets": true}, nil, "trunk",
		func(base, head string) string {
			calls.Add(1)
			if base == "trunk" && head == apitest.MergeCommit || base == "main" && head == apitest.IntegrationCommit {
				return "behind"
			}
			return "diverged"
		})
	issue := testserver.IssueInRepository(t, handler, "RESB", "acme/widgets", "Work in a repository whose default branch is trunk")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.AfterMergeAndDefaultChecks)
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 46, apitest.HeadCommit, issue.Key, "trunk", apitest.MergeCommit)
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 146, apitest.NewHeadCommit, issue.Key, "main", apitest.IntegrationCommit)

	onBase := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k4", "pass", apitest.IntegrationCommit, nil)))
	onTrunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k4", "pass", apitest.MergeCommit, nil)))
	onNeither := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k4", "pass", apitest.StrayCommit, nil)))
	trunkCheck := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k5", "pass", apitest.IntegrationCommit, nil)))

	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k4", onBase.Result.ID, "a result at the newer main merge", model.CommitOtherCommit, false)
	onTrunkStands := apitest.StandsAt(t, read, "k4", onTrunk.Result.ID,
		"an after-merge result at a commit on the repository's default branch", model.CommitAtBasis, false)
	if onTrunkStands.Basis == nil || onTrunkStands.Basis.Branch != "trunk" || onTrunkStands.Basis.MergeCommit != apitest.MergeCommit {
		t.Fatalf("that result stands at %+v, want trunk at %s", onTrunkStands.Basis, apitest.MergeCommit)
	}
	apitest.StandsAt(t, read, "k4", onNeither.Result.ID,
		"an after-merge result at a commit on neither branch", model.CommitOtherCommit, false)
	apitest.StandsAt(t, read, "k5", trunkCheck.Result.ID,
		"a default-branch result at a commit only the integration branch holds", model.CommitOtherCommit, false)
	before := calls.Load()
	apitest.ReadResults(t, handler, issue.Key)
	if spent := calls.Load() - before; spent != 0 {
		t.Fatalf("a second read made %d compare calls, want none (every answer is stored)", spent)
	}
}

// Both ancestry and branch membership are needed, but a merge commit already contains itself.
func TestAfterMergeResultOfAnIssueMergedIntoTheTrunkSpendsOneCompareReadACommit(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true}, func(base, head string) string {
		calls.Add(1)
		if base == "main" && head == apitest.MergeCommit {
			return "behind"
		}
		return "diverged"
	})
	issue := testserver.IssueInRepository(t, handler, "RESO", "acme/widgets", "Merged into the trunk")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 47, apitest.HeadCommit, issue.Key, "main", apitest.MergeCommit)

	landed := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
	stray := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.StrayCommit, nil)))

	before := calls.Load()
	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k2", landed.Result.ID,
		"an after-merge result of an issue merged into the trunk, at a commit the trunk carries",
		model.CommitAtBasis, false)
	apitest.StandsAt(t, read, "k2", stray.Result.ID,
		"an after-merge result of an issue merged into the trunk, at a commit no branch carries",
		model.CommitOtherCommit, false)
	if spent := calls.Load() - before; spent != 2 {
		t.Fatalf("one read of two result commits made %d compare calls, want one for each commit", spent)
	}
}

func TestDefaultBranchResultUsesTheLandingOfADeletedSideBranch(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHubWithDeletedBranch(t, map[string]bool{"acme/widgets": true}, nil,
		"main", "integration/x", func(base, head string) string {
			if base == "main" && head == apitest.MergeCommit {
				return "behind"
			}
			return "diverged"
		})
	issue := testserver.IssueInRepository(t, handler, "RESD2", "acme/widgets", "Merged into a branch since deleted")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.AfterMergeAndDefaultChecks)
	apitest.RecordMerge(t, database, "acme/widgets", 48, issue.Key, "integration/x")
	writeKnownBranchLanding(t, database, 148, "integration/x", "main", apitest.BaseMergeCommit, apitest.MergeCommit)

	onTrunk := testserver.RecordStored(t, handler, issue.Key, "k5", apitest.MergeCommit)
	merge := testserver.RecordStored(t, handler, issue.Key, "k5", apitest.BaseMergeCommit)
	onNeither := testserver.RecordStored(t, handler, issue.Key, "k5", apitest.StrayCommit)

	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k5", onTrunk.ID, "a result at the default-branch landing", model.CommitAtBasis, false)
	apitest.StandsAt(t, read, "k5", merge.ID, "a result at the deleted branch's merge", model.CommitOtherCommit, false)
	apitest.StandsAt(t, read, "k5", onNeither.ID, "a result at a commit neither branch carried", model.CommitOtherCommit, false)
}

// A stored merge's branch yes survives loss of GitHub access. It places that merge commit, but
// cannot place a newer result with no stored answer, so the check's newest decision is unknown.
func TestAfterMergeResultStandsAtAStoredBranchAnswerWhileTheAppCannotReadTheRepository(t *testing.T) {
	t.Parallel()
	repos := map[string]bool{"acme/widgets": true}
	handler, database, served := testserver.ResultsGitHubServed(t, repos, nil, "main",
		func(base, head string) (int, string) {
			if !repos["acme/widgets"] {
				return http.StatusNotFound, ""
			}
			if base == "main" && head == apitest.MergeCommit {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	stamps := standingResultsClock(served)
	issue := testserver.IssueInRepository(t, handler, "RESD3", "acme/widgets", "Merged, then the App lost the repository")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.RecordMerge(t, database, "acme/widgets", 51, issue.Key, "main")

	merge := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.BaseMergeCommit, nil)))
	stray := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.StrayCommit, nil)))

	ctx := context.Background()
	resolved := stamps.Now()
	api.ServerBranchesForTest(served).DefaultBranchOf(ctx, api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), "acme/widgets", resolved)
	delete(repos, "acme/widgets")
	branch, access := api.ServerBranchesForTest(served).DefaultBranchOf(ctx, api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), "acme/widgets", resolved.Add(delivery.BranchCommitStaleAfter))
	if branch != "main" || access != delivery.RepositoryUnseen {
		t.Fatalf("the default branch after the App lost the repository = %q, read=%v; want main and %v",
			branch, access, delivery.RepositoryUnseen)
	}
	stamps.Set(resolved.Add(delivery.BranchCommitStaleAfter))

	read := apitest.ReadResults(t, handler, issue.Key)
	stands := apitest.StandsAt(t, read, "k2", merge.Result.ID,
		"an after-merge result at the merge commit of a repository the App can no longer read",
		model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.Branch != "main" {
		t.Fatalf("the merge commit stands at %+v, want the default branch main", stands.Basis)
	}
	if compared := apitest.CheckOf(t, read, "k2").ComparedWith; len(compared) != 1 ||
		compared[0].Branch != "main" || compared[0].MergeCommit != apitest.BaseMergeCommit {
		t.Fatalf("the unreadable repository compared with %+v, want its known default-branch merge alone", compared)
	}
	if stood := apitest.CheckOf(t, read, "k2").PassStands; stood.Answer != model.PassStandsUnknown || stood.Reason != "not_placed" {
		t.Fatalf("the check answers pass_stands %+v, want unknown: its newer result could not be placed", stood)
	}
	unplaced := apitest.StandsAt(t, read, "k2", stray.Result.ID,
		"an after-merge result at a commit nothing is stored for, the App having lost the repository",
		model.CommitUnknown, false)
	if unplaced.Reason != model.ReasonRepositoryUnreadable {
		t.Fatalf("that result is unknown for %q, want %q", unplaced.Reason, model.ReasonRepositoryUnreadable)
	}
}

// A stored branch yes cannot tell Dispatch which branch is the default.
// If this test fails because it is brittle, delete it.
func TestAfterMergeResultIsUnknownWithNoDefaultBranchNamed(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESD4", "acme/hidden", "Merged, the repository never read")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.RecordMerge(t, database, "acme/hidden", 52, issue.Key, "integration/x")

	merge := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.BaseMergeCommit, nil)))
	stray := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.StrayCommit, nil)))

	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, handler, issue.Key), testserver.ReadChecksV2(t, handler, issue.Key)} {
		apitest.ComparedNothing(t, read, "k2", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
		for _, result := range []apitest.RecordedResult{merge, stray} {
			unplaced := apitest.StandsAt(t, read, "k2", result.Result.ID, "no default branch named", model.CommitUnknown, false)
			if unplaced.Reason != model.ReasonRepositoryUnreadable {
				t.Fatalf("that result is unknown for %q, want %q", unplaced.Reason, model.ReasonRepositoryUnreadable)
			}
		}
	}
}

// A deployment that holds no GitHub reader at all, neither an App key nor a broker-backed reader,
// made no read of the repository, so its after-merge results are unknown for that reason, and not
// as a repository a reader cannot see (TestAfterMergeResultIsUnknownWithNoDefaultBranchNamed). A
// check of the live deploy answers the same, and not that nothing is deployed. Each check's
// pass_stands stays unknown for read_failed, as it is for a repository a reader cannot see.
func TestAfterMergeResultIsUnknownWithNoGitHubReader(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	if deps.ResultsGitHubForAPI() != nil {
		t.Fatalf("the fixture holds a GitHub reader, want the deployment that holds none")
	}
	issue := testserver.IssueInRepository(t, handler, "RESD5", "acme/widgets", "Merged, no App key")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks+"\n"+testserver.LiveDeployCheck(""))
	apitest.RecordMerge(t, database, "acme/widgets", 53, issue.Key, "integration/x")
	writeBranchAnswer(t, database, "acme/widgets", "integration/x", apitest.StrayCommit, false)

	merge := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.BaseMergeCommit, nil)))
	stray := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.StrayCommit, nil)))
	read := apitest.ReadResults(t, handler, issue.Key)
	for _, check := range []string{"k2", "live"} {
		apitest.ComparedNothing(t, read, check, model.ReasonNoGitHubReader, model.PassStandsUnknown)
		if stood := apitest.CheckOf(t, read, check).PassStands; stood.Reason != model.PassStandsReasonReadFailed {
			t.Errorf("check %s answers pass_stands %+v, want unknown for %s", check, stood, model.PassStandsReasonReadFailed)
		}
	}
	for _, result := range []apitest.RecordedResult{merge, stray} {
		unplaced := apitest.StandsAt(t, read, "k2", result.Result.ID, "no GitHub reader", model.CommitUnknown, false)
		if unplaced.Reason != model.ReasonNoGitHubReader {
			t.Fatalf("that result is unknown for %q, want %q", unplaced.Reason, model.ReasonNoGitHubReader)
		}
	}
}

// With no GitHub reader at all, a before_merge check of an issue that holds no pull request, and a
// default_branch check, compare with nothing because Dispatch holds no reader, and each result's
// commit is unknown for that reason, on the v1 results read and the v2 checks read alike. The
// before_merge check's pass_stands is unknown with no reason, and the default_branch check's
// unknown for read_failed, as each is for a repository a reader cannot see.
func TestBeforeMergeAndDefaultBranchResultsAreUnknownWithNoGitHubReader(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	if deps.ResultsGitHubForAPI() != nil {
		t.Fatalf("the fixture holds a GitHub reader, want the deployment that holds none")
	}
	issue := testserver.IssueInRepository(t, handler, "RESD6", "acme/widgets", "No pull request, no GitHub reader")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks+"\n"+apitest.ParityDefaultBranchCheck)
	before := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	trunk := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("d1", "pass", apitest.MergeCommit, nil)))
	for _, read := range []struct {
		route   string
		results apitest.IssueResults
	}{
		{"GET /api/v1/issues/{key}/results", apitest.ReadResults(t, handler, issue.Key)},
		{"GET /api/v2/issues/{key}/checks", testserver.ReadChecksV2(t, handler, issue.Key)},
	} {
		for _, check := range []struct {
			block      string
			result     apitest.RecordedResult
			passReason string
		}{{"k1", before, ""}, {"d1", trunk, model.PassStandsReasonReadFailed}} {
			apitest.ComparedNothing(t, read.results, check.block, model.ReasonNoGitHubReader, model.PassStandsUnknown)
			if stood := apitest.CheckOf(t, read.results, check.block).PassStands; stood.Reason != check.passReason {
				t.Errorf("%s: check %s answers pass_stands %+v, want unknown for %q", read.route, check.block, stood, check.passReason)
			}
			stands := apitest.StandsAt(t, read.results, check.block, check.result.Result.ID,
				read.route+": a result with no GitHub reader", model.CommitUnknown, false)
			if stands.Reason != model.ReasonNoGitHubReader {
				t.Errorf("%s: the %s result is unknown for %q, want %q", read.route, check.block, stands.Reason, model.ReasonNoGitHubReader)
			}
		}
	}
}

// A failed compare against the default branch must not be cached as a negative result.
func TestAfterMergeResultIsUnknownWhenTheDefaultBranchCompareFails(t *testing.T) {
	t.Parallel()
	var compares atomic.Int64
	handler, database := testserver.ResultsGitHubAnswering(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(_, _ string) (int, string) {
			compares.Add(1)
			return http.StatusInternalServerError, ""
		})
	issue := testserver.IssueInRepository(t, handler, "RESG", "acme/widgets", "A default-branch compare that GitHub failed")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 49, apitest.HeadCommit, issue.Key, "main", apitest.MergeCommit)

	stray := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.StrayCommit, nil)))

	before := compares.Load()
	read := apitest.ReadResults(t, handler, issue.Key)
	stands := apitest.StandsAt(t, read, "k2", stray.Result.ID,
		"an after-merge result whose default-branch compare failed", model.CommitUnknown, false)
	if stands.Reason != model.ReasonReadFailed {
		t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
	}
	if stood := apitest.CheckOf(t, read, "k2").PassStands; stood.Answer != model.PassStandsUnknown {
		t.Fatalf("the check answers pass_stands %+v, want unknown", stood)
	}
	if spent := compares.Load() - before; spent != 1 {
		t.Fatalf("the first read made %d compare calls, want one", spent)
	}

	before = compares.Load()
	read = apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k2", stray.Result.ID, "the same result read again", model.CommitUnknown, false)
	if spent := compares.Load() - before; spent != 1 {
		t.Fatalf("the second read made %d compare calls, want one: a failed compare is not cached", spent)
	}
}

// A `before_merge` check whose issue resolves to no repository has nothing to compare with, and
// that is a fact about the work: no pass of it stands, and it is no unknown. A repository the App
// reads is the contrast: with no head stored the check compares with nothing too, and a head makes
// that commit a basis. A repository Dispatch cannot see is the third case, whose results are
// unknown (TestResultAtAnUnreadableRepositoryIsStoredAndComparesWithNothing).
//
// The two issues are read beside each other on one server, each in a project of its own and
// each in a repository no other reads: none, and acme/widgets.
func TestBeforeMergeResultIsUnknownWhenDispatchCannotSeeTheRepository(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })

	t.Run("an issue that resolves to no repository", func(t *testing.T) {
		t.Parallel()
		loose := apitest.CreateInteractionIssue(t, handler, "RESL", "No repository", "A spec\n")
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+loose.Key, "verification.md", apitest.TwoChecks)
		none := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, loose.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
		looseRead := apitest.ReadResults(t, handler, loose.Key)
		apitest.ComparedNothing(t, looseRead, "k1", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
		apitest.StandsAt(t, looseRead, "k1", none.Result.ID,
			"a pre-merge result of an issue with no repository", model.CommitOtherCommit, false)
	})

	t.Run("the contrast, a repository the App reads", func(t *testing.T) {
		t.Parallel()
		seen := testserver.IssueInRepository(t, handler, "RESV", "acme/widgets", "Readable")
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+seen.Key, "verification.md", apitest.TwoChecks)
		adrift := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, seen.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
		adriftRead := apitest.ReadResults(t, handler, seen.Key)
		apitest.ComparedNothing(t, adriftRead, "k1", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
		apitest.StandsAt(t, adriftRead, "k1", adrift.Result.ID,
			"a pre-merge result heading no pull request of a readable repository", model.CommitOtherCommit, false)
		apitest.WriteHead(t, database, "acme/widgets", 31, apitest.NewHeadCommit, "open", seen.Key)
		atHead := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, seen.Key, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)))
		apitest.StandsAt(t, apitest.ReadResults(t, handler, seen.Key), "k1", atHead.Result.ID,
			"a pre-merge result at the open head", model.CommitAtBasis, false)
	})
}

// The same unknown, with a second repository in play: Dispatch reads one of the two, and the
// commit a result of the unreadable repository's issue names is the head of an open pull
// request of the readable one, attributed to the readable repository's own issue. That head
// says nothing about the unreadable repository — Dispatch sees none of its pull requests, so
// it cannot know what that commit is there — so that result stays unknown and is never placed
// at another commit, while the readable issue's own result at the same commit stands at its
// head.
func TestBeforeMergeResultStaysUnknownAtAnotherRepositorysHead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	seen := testserver.IssueInRepository(t, handler, "RESY", "acme/widgets", "Readable")
	hidden := testserver.IssueInRepository(t, handler, "RESZ", "acme/hidden", "Unreadable")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+seen.Key, "verification.md", apitest.TwoChecks)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+hidden.Key, "verification.md", apitest.TwoChecks)

	apitest.WriteHead(t, database, "acme/widgets", 41, apitest.HeadCommit, "open", seen.Key)

	elsewhere := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, hidden.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	apitest.StandsAt(t, apitest.ReadResults(t, handler, hidden.Key), "k1", elsewhere.Result.ID,
		"a pre-merge result of acme/hidden's issue at acme/widgets' head, which Dispatch cannot see at all",
		model.CommitUnknown, false)
	atHead := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, seen.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	apitest.StandsAt(t, apitest.ReadResults(t, handler, seen.Key), "k1", atHead.Result.ID,
		"acme/widgets' own result at that head", model.CommitAtBasis, false)
}

// Recording a result at a commit that is the head of no pull request Dispatch has an event
// for reads GitHub through the App and stores every pull request it names, so the result
// stands at that head without a webhook ever arriving.
func TestRecordingAResultReadsThroughToAPullRequestDispatchHasNoEventFor(t *testing.T) {
	t.Parallel()
	pemText := apitest.FixtureAppPEM(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":"acme/widgets","default_branch":"main"}`, apitest.TestRepositoryIDOf("acme/widgets"))
	})
	var issueKey string
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, apitest.OpenPullAt(12, issueKey)("acme/widgets", apitest.HeadCommit))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	upstream := httptest.NewServer(mux)
	testcleanup.Add(t, upstream.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: upstream.URL,
	})
	apitest.CreateTestProject(t, handler, "REST")
	testserver.SetDefaultRepository(t, handler, "REST", "acme/widgets")
	issue := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "REST", "title": "Read through", "spec": "A spec\n"}, "alice"))
	issueKey = issue.Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	var storedIssue *string
	var state string
	if err := database.Pool.QueryRow(context.Background(), `
		select issue_key, state from pull_request_heads where repo = 'acme/widgets' and number = 12
	`).Scan(&storedIssue, &state); err != nil {
		t.Fatalf("read the pull request the read-through stored: %v", err)
	}
	if storedIssue == nil || *storedIssue != issue.Key || state != "open" {
		t.Fatalf("the read-through stored issue=%v state=%q, want %s open", storedIssue, state, issue.Key)
	}
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"a result at a head the read-through learned", model.CommitAtBasis, false)
}

// The same case at the surface a reviewer reads: a pull request of acme/gadgets whose title
// names acme/widgets' issue before its own. The attribution takes the first held candidate of
// the first source that names an issue (delivery's attributionCandidates and attributionHeld), and
// both keys are in the title, one source, so the head the read-through learns is attributed to
// the check's own issue and the result stands at it, although the title names another
// repository's issue first. Judged through the route, which is where a reviewer's approval
// condition is actually read.
func TestAResultAtTheHeadOfAPullRequestTitledAfterAnotherRepositorysIssueStandsAtIt(t *testing.T) {
	t.Parallel()
	pemText := apitest.FixtureAppPEM(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	var title string
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		repoID, pullID := apitest.TestPullIDs(repo, 33)
		fmt.Fprintf(w, `[{"id":%d,"number":33,"title":%q,"body":"","html_url":"https://github.com/%s/pull/33",
			"state":"open","merged":false,"updated_at":"2026-01-02T00:00:00Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, title, repo, apitest.HeadCommit, repoID, repo, repoID, repo)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	upstream := httptest.NewServer(mux)
	testcleanup.Add(t, upstream.Close)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: upstream.URL,
	})

	elsewhere := testserver.IssueInRepository(t, handler, "RESW", "acme/widgets", "Another repository's issue")
	own := testserver.IssueInRepository(t, handler, "RESG", "acme/gadgets", "This repository's issue")
	title = elsewhere.Key + ": the other repository's issue, and " + own.Key + " (this one)"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+own.Key, "verification.md", apitest.TwoChecks)

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, own.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	apitest.StandsAt(t, apitest.ReadResults(t, handler, own.Key), "k1", recorded.Result.ID,
		"a result at the head of "+own.Key+"'s own pull request, whose title names "+elsewhere.Key+" first",
		model.CommitAtBasis, false)
}

// The answer to a record carries the moment the row was written, not the zero time: created_at
// is a declared field of the contract, and a reader takes it for when the run happened.
func TestRecordedResultAnswersTheTimeItWasStored(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESA", "Stored at", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	if recorded.Result.CreatedAt.IsZero() {
		t.Fatalf("the record's answer carries created_at %s, want the moment the row was written", recorded.Result.CreatedAt)
	}
	var stored time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select created_at from check_results where id = $1::uuid`, recorded.Result.ID).Scan(&stored); err != nil {
		t.Fatalf("read the stored result: %v", err)
	}
	if !recorded.Result.CreatedAt.Equal(stored) {
		t.Fatalf("the record's answer carries created_at %s, want the row's %s", recorded.Result.CreatedAt, stored)
	}
	if read := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results; len(read) != 1 || !read[0].CreatedAt.Equal(stored) {
		t.Fatalf("the results read carries %+v, want the one result at %s", read, stored)
	}
}

// R4: a child's pull request is never one of the heads a root check is compared with. A child
// proving its parent's check records the result on the child, and the head of the child's own
// pull request answers for nothing on the parent's tab. What stands there is the parent's own
// result at a head of the parent's own pull request.
func TestChildsResultAgainstAnAncestorsCheckStandsAtNoBasisAtTheChildsHead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	parent := testserver.IssueInRepository(t, handler, "RESX", "acme/widgets", "Parent")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESX", "title": "Child", "parent": parent.Key, "force": true}, "alice"))
	apitest.WriteHead(t, database, "acme/widgets", 21, apitest.HeadCommit, "open", child.Key)
	apitest.WriteHead(t, database, "acme/widgets", 22, apitest.NewHeadCommit, "open", parent.Key)

	fromChild := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, child.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	fromParent := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, parent.Key, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)))

	read := apitest.ReadResults(t, handler, parent.Key)
	if compared := apitest.CheckOf(t, read, "k1").ComparedWith; len(compared) != 1 || compared[0].Commit != apitest.NewHeadCommit {
		t.Fatalf("the parent's check compared with %+v, want the parent's own head %s alone", compared, apitest.NewHeadCommit)
	}
	apitest.StandsAt(t, read, "k1", fromChild.Result.ID,
		"the child's result at the child's own head", model.CommitOtherCommit, false)
	apitest.StandsAt(t, read, "k1", fromParent.Result.ID,
		"the parent's own result at the parent's own head", model.CommitAtBasis, false)
}

// The same rule where the child has a repository of its own. The read-through asks GitHub
// about the repository the check's issue resolves to and no other, so the child's own pull
// request is never learned, and the child's result stands at no head on the parent's tab
// although GitHub would name a pull request for that commit in the child's repository.
func TestChildsResultInItsOwnRepositoryStandsAtNoBasisOnTheParentsTab(t *testing.T) {
	t.Parallel()
	pemText := apitest.FixtureAppPEM(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	var childKey string
	var askedParent, askedChild atomic.Bool
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("repo") != "gadgets" {
			askedParent.Store(true)
			fmt.Fprint(w, `[]`)
			return
		}
		askedChild.Store(true)
		fmt.Fprintf(w, `[{"number":31,"title":%q,"body":"","html_url":"https://github.com/acme/gadgets/pull/31",
			"state":"open","merged":false,"updated_at":"2026-01-01T00:00:00Z",
			"head":{"ref":"legion/child","sha":%q},"base":{"ref":"main","repo":{"full_name":"acme/gadgets"}}}]`, childKey+" work", apitest.HeadCommit)
	})
	upstream := httptest.NewServer(mux)
	testcleanup.Add(t, upstream.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: upstream.URL,
	})
	apitest.CreateTestProject(t, handler, "RESR")
	testserver.SetDefaultRepository(t, handler, "RESR", "acme/widgets")
	parent := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESR", "title": "Parent", "spec": "A spec\n"}, "alice"))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESR", "title": "Child", "parent": parent.Key, "force": true}, "alice"))
	childKey = child.Key
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
		map[string]any{"repo": "acme/gadgets"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("give the child its own repository: status=%d body=%s", response.Code, response.Body.String())
	}

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, child.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))

	if !askedParent.Load() {
		t.Fatalf("the read-through never asked the repository the check's issue resolves to")
	}
	if askedChild.Load() {
		t.Fatalf("the read-through asked the recording issue's own repository, which R4 rules out")
	}
	var stored int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pull_request_heads where repo = 'acme/gadgets'
	`).Scan(&stored); err != nil {
		t.Fatalf("count the pull requests stored for the child's repository: %v", err)
	}
	if stored != 0 {
		t.Fatalf("the read-through stored %d pull requests of the child's repository, want none", stored)
	}
	apitest.StandsAt(t, apitest.ReadResults(t, handler, parent.Key), "k1", recorded.Result.ID,
		"the child's result at its own repository's head", model.CommitOtherCommit, false)
}

func behindPullAt(number int, issueKey, head, baseRepo string) func(repo, sha string) string {
	return func(repo, _ string) string {
		base := baseRepo
		if base == "" {
			base = repo
		}
		repositoryID, pullID := apitest.TestPullIDs(base, number)
		return fmt.Sprintf(`[{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, number, issueKey+" the work", base, number, head, repositoryID, base, repositoryID, base)
	}
}

func heardPullRequestEvent(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into applied_deliveries (delivery_id, effect) values ($1, 'pull_request_head')
	`, fmt.Sprintf("heard-%s-%d", t.Name(), time.Now().UnixNano())); err != nil {
		t.Fatalf("record a pull_request delivery the intake applied: %v", err)
	}
}

// INFRA-1240 at the surface a reviewer reads. A `before_merge` result is recorded at a commit
// no pull request carries yet: GitHub names none, so the record's own read-through stores no
// head row, the check compares with nothing and the result stands at another commit. The pull
// request is opened at that head a moment later and nothing tells Dispatch — this Dispatch has
// applied no GitHub `pull_request` delivery within the last day, so it takes no event to arrive
// (delivery.PullRequestEventsArrive), the reconcile's head pass only re-reads rows that already
// exist, and the record's read-through has run once and will not run again — so the read of the
// results asks GitHub itself, and the result stands at that head.
func TestAResultStandsAtItsCommitOnceAPullRequestOpensThere(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESO", "acme/widgets", "Opened after the record")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	var heads int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from pull_request_heads where repo = 'acme/widgets'`).Scan(&heads); err != nil {
		t.Fatalf("count the stored pull request heads: %v", err)
	}
	if heads != 0 {
		t.Fatalf("recording at a commit GitHub names no pull request for stored %d head rows, want none", heads)
	}
	first := apitest.ReadResults(t, handler, issue.Key)
	apitest.ComparedNothing(t, first, "k1", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
	apitest.StandsAt(t, first, "k1", recorded.Result.ID,
		"a result at a commit no pull request carries", model.CommitOtherCommit, false)

	fake.Answers(apitest.OpenPullAt(91, issue.Key))
	testserver.ForgetCommitPullReads(t, served)

	read := apitest.ReadResults(t, handler, issue.Key)
	stands := apitest.StandsAt(t, read, "k1", recorded.Result.ID,
		"a result at the head of a pull request opened after it was recorded, which the read of the results learned from GitHub",
		model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.PullRequest == nil || *stands.Basis.PullRequest != 91 ||
		stands.Basis.LearnedAt == nil {
		t.Fatalf("the result stands at %+v, want pull request 91 with the time Dispatch learned its head", stands.Basis)
	}
	if stood := apitest.CheckOf(t, read, "k1").PassStands; stood.Answer != model.PassStandsYes {
		t.Fatalf("the check answers pass_stands %+v, want yes", stood)
	}
}

// The bound on that read. Two reads in a row, while GitHub still names no pull request for the
// commit, spend one read-through between them: the Verification tab refetches an issue's results
// on every result.recorded, and a tab left open would otherwise spend a GitHub call per result
// per refetch for ever, since nothing about such a commit is ever stored
// (delivery.CommitPullReadStaleAfter).
// If this test fails because it is brittle, delete it.
func TestTwoResultReadsSpendOneReadThroughOfACommit(t *testing.T) {
	t.Parallel()
	handler, _, _, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESC", "acme/widgets", "Bounded")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	spent := fake.Asks("acme/widgets")

	for _, read := range []string{"first", "second"} {
		apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", recorded.Result.ID,
			"the "+read+" read of a result at a commit no pull request carries", model.CommitOtherCommit, false)
	}
	if asked := fake.Asks("acme/widgets") - spent; asked != 1 {
		t.Fatalf("two reads in a row asked GitHub for the commit's pull requests %d times, want 1", asked)
	}
}

// What the read never spends a GitHub call on. A repository Dispatch cannot see is the
// unknown answer whatever GitHub would say about the commit, so it is not read through at
// all, and a commit that already heads a pull request attributed to the check's own issue is
// answered from that row, so neither the record nor the read asks GitHub anything.
func TestAResultsReadReadsThroughNeitherAnUnseenRepositoryNorAKnownHead(t *testing.T) {
	t.Parallel()
	handler, database, _, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	hidden := testserver.IssueInRepository(t, handler, "RESJ", "acme/hidden", "Unreadable")
	seen := testserver.IssueInRepository(t, handler, "RESK", "acme/widgets", "Readable")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+hidden.Key, "verification.md", apitest.TwoChecks)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+seen.Key, "verification.md", apitest.TwoChecks)
	fake.Answers(apitest.OpenPullAt(92, hidden.Key))

	unreadable := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, hidden.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	apitest.StandsAt(t, apitest.ReadResults(t, handler, hidden.Key), "k1", unreadable.Result.ID,
		"a result of a repository Dispatch cannot see", model.CommitUnknown, false)
	if asked := fake.Asks("acme/hidden"); asked != 0 {
		t.Fatalf("acme/hidden's pull requests were asked for %d times, want none: Dispatch sees none of that repository", asked)
	}

	apitest.WriteHead(t, database, "acme/widgets", 71, apitest.NewHeadCommit, "open", seen.Key)
	known := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, seen.Key, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)))
	apitest.StandsAt(t, apitest.ReadResults(t, handler, seen.Key), "k1", known.Result.ID,
		"a result at a head Dispatch already holds", model.CommitAtBasis, false)
	if asked := fake.Asks("acme/widgets"); asked != 0 {
		t.Fatalf("acme/widgets' pull requests were asked for %d times, want none: the stored head row answers", asked)
	}
}

// What a superseded result costs: one GitHub call, once, and not again while the answer stands.
// A check with two results — the newer at the head of a pull request Dispatch holds, the earlier
// at a commit it holds none for — is the state a push past a recorded head leaves behind. The
// superseded commit heads no row Dispatch keeps, so the first read asks GitHub about it, and
// GitHub answers by naming the pull request at the head it has now: an answer about that commit
// that stands until something opens a pull request at it. So the pair is held off for
// delivery.CommitPullSettledFor and no read inside that span asks again
// (delivery.CommitPullReads.Settle, checkkit's ComparisonReader.readThroughHead); without that, a
// tab left open would spend the call again every delivery.CommitPullReadStaleAfter for as long
// as the result is read.
// If this test fails because it is brittle, delete it.
func TestASupersededResultsCommitIsAskedOfGitHubOnceAndNotAgainWithinTheSpan(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	stamps := standingResultsClock(served)
	issue := testserver.IssueInRepository(t, handler, "RESP", "acme/widgets", "Pushed past")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	superseded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	apitest.WriteHead(t, database, "acme/widgets", 97, apitest.NewHeadCommit, "open", issue.Key)
	newest := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)))

	fake.Answers(behindPullAt(97, issue.Key, apitest.NewHeadCommit, ""))
	testserver.ForgetCommitPullReads(t, served)

	for _, read := range []struct {
		name  string
		asked int
	}{{"first", 1}, {"second", 0}} {
		spent := fake.Asks("acme/widgets")
		answered := apitest.ReadResults(t, handler, issue.Key)
		apitest.StandsAt(t, answered, "k1", superseded.Result.ID,
			"the "+read.name+" read of the result a later push left behind", model.CommitOtherCommit, false)
		apitest.StandsAt(t, answered, "k1", newest.Result.ID,
			"the "+read.name+" read of the newest result, at the head Dispatch holds",
			model.CommitAtBasis, false)
		if asked := fake.Asks("acme/widgets") - spent; asked != read.asked {
			t.Fatalf("the %s read asked GitHub for the superseded commit's pull requests %d times, want %d",
				read.name, asked, read.asked)
		}
	}
	if api.ServerCommitPullsForTest(served).Claim("acme/widgets", apitest.HeadCommit, stamps.Now().Add(delivery.CommitPullSettledFor-time.Nanosecond)) {
		t.Fatal("a claim of the superseded commit inside the settled span was granted, want it refused")
	}
}

// The settling is believed for a span and no longer. GitHub has answered about the commit —
// naming a pull request whose head is another commit — and a pull request opened later can
// still have its head at that commit, which no event tells Dispatch about. So the answer is
// held for delivery.CommitPullSettledFor and then asked again, and a settling kept for the
// life of the process would leave such a result standing at no basis for ever
// (dispatch://INFRA-1240, the round-3 review of pull request #2798).
//
// Four steps: the first read settles the pair, the second pull request opens at the commit, a
// read inside the span places the commit elsewhere and asks GitHub nothing, which is what
// bounds the cost, and a read past the span asks once and stands the result at its head.
func TestAPullRequestOpenedAtASettledCommitIsSeenOnceTheSpanEnds(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	stamps := standingResultsClock(served)
	issue := testserver.IssueInRepository(t, handler, "RESS", "acme/widgets", "Opened at a settled commit")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	pull := func(repo string, number int, branch, sha, title string) string {
		repositoryID, pullID := apitest.TestPullIDs(repo, number)
		return fmt.Sprintf(`{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":%q,"sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}`,
			pullID, number, title, repo, number, branch, sha, repositoryID, repo, repositoryID, repo)
	}
	pushedPast := func(repo string) string {
		return pull(repo, 97, "legion/x", apitest.NewHeadCommit, issue.Key+" the work")
	}

	fake.Answers(func(repo, _ string) string { return "[" + pushedPast(repo) + "]" })
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"the read that settles the commit", model.CommitOtherCommit, false)

	fake.Answers(func(repo, sha string) string {
		return "[" + pushedPast(repo) + "," + pull(repo, 98, "legion/y", sha, issue.Key+" the rest") + "]"
	})

	spent := fake.Asks("acme/widgets")
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"the read inside the span, where no call is spent and the stored answer stands",
		model.CommitOtherCommit, false)
	if asked := fake.Asks("acme/widgets") - spent; asked != 0 {
		t.Fatalf("the read inside the span asked GitHub %d times, want none", asked)
	}

	stamps.Advance(delivery.CommitPullSettledFor)
	spent = fake.Asks("acme/widgets")
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"the read past the settled span, where a pull request has opened at the commit",
		model.CommitAtBasis, false)
	if asked := fake.Asks("acme/widgets") - spent; asked != 1 {
		t.Fatalf("the read past the settled span asked GitHub %d times, want 1", asked)
	}
}

// What a child's result on its parent's tab costs: nothing. Its commit heads the child's own
// pull request, attributed to the child, so Dispatch has been told that commit's pull request
// and asking GitHub again teaches it nothing. The result stands at no basis of the parent's
// check by the rule itself, whatever GitHub answers (R4, checkkit's
// ComparisonReader.readThroughHead).
func TestAChildsResultOnTheParentsTabAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	parent := testserver.IssueInRepository(t, handler, "RESN", "acme/widgets", "Parent")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESN", "title": "Child", "parent": parent.Key, "force": true}, "alice"))
	apitest.WriteHead(t, database, "acme/widgets", 98, apitest.HeadCommit, "open", child.Key)

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, child.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	fake.Answers(apitest.OpenPullAt(98, child.Key))
	testserver.ForgetCommitPullReads(t, served)
	spent := fake.Asks("acme/widgets")

	apitest.StandsAt(t, apitest.ReadResults(t, handler, parent.Key), "k1", recorded.Result.ID,
		"the child's result at the child's own head", model.CommitOtherCommit, false)
	if asked := fake.Asks("acme/widgets") - spent; asked != 0 {
		t.Fatalf("the read asked GitHub for the child's commit's pull requests %d times, want none", asked)
	}
}

// Eligibility is the (issue, commit) pair's, and never one result's. A check holds a result at
// the head of a pull request nothing told Dispatch of and a later result at a commit no pull
// request carries, and a sibling check holds one result, at that same head. Every check of
// the issue is compared with one list of heads (api/core/checkkit/results_head_bases.go, headBases), so a read
// the eligibility test skipped for one result must not stand as the answer for the rest: both
// results at the head stand at it, whichever check recorded them and whenever.
func TestEveryResultOfAnIssueAtAPullRequestsHeadStandsAtIt(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESZ", "acme/widgets", "Two checks at one head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)

	atHead := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	sibling := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k3", "pass", apitest.HeadCommit, nil)))
	apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "fail", apitest.NewHeadCommit, nil)))

	open := apitest.OpenPullAt(91, issue.Key)
	fake.Answers(func(repo, sha string) string {
		if sha == apitest.HeadCommit {
			return open(repo, sha)
		}
		return `[]`
	})
	testserver.ForgetCommitPullReads(t, served)

	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k3", sibling.Result.ID,
		"the sibling check's only result, at the pull request's head", model.CommitAtBasis, false)
	apitest.StandsAt(t, read, "k1", atHead.Result.ID,
		"the earlier result of the check that has a later one elsewhere", model.CommitAtBasis, false)
}

// The same, where the later result is a child's. A child records against a check of its parent
// at the head of the child's own pull request, which Dispatch holds. The parent's own results
// sit at the parent's head, which it holds nothing for. The child's commit is eligible for no
// read — Dispatch keeps that row and asking GitHub teaches nothing — and the parent's commit
// is eligible for one, so the parent's results stand at the parent's head and the child's
// commit costs no call.
func TestAParentsResultsStandAtItsHeadThoughAChildRecordedOnTheSameCheck(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	parent := testserver.IssueInRepository(t, handler, "RESY", "acme/widgets", "Parent")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md", siblingChecks)
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESY", "title": "Child", "parent": parent.Key, "force": true}, "alice"))

	atHead := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, parent.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	sibling := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, parent.Key, apitest.ResultBody("k3", "pass", apitest.HeadCommit, nil)))
	apitest.WriteHead(t, database, "acme/widgets", 98, apitest.NewHeadCommit, "open", child.Key)
	apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, child.Key, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil)))

	open := apitest.OpenPullAt(91, parent.Key)
	fake.Answers(func(repo, sha string) string {
		if sha == apitest.HeadCommit {
			return open(repo, sha)
		}
		return `[]`
	})
	testserver.ForgetCommitPullReads(t, served)
	spent := fake.Asks("acme/widgets")

	read := apitest.ReadResults(t, handler, parent.Key)
	apitest.StandsAt(t, read, "k3", sibling.Result.ID,
		"the sibling check's only result, at the parent's head", model.CommitAtBasis, false)
	apitest.StandsAt(t, read, "k1", atHead.Result.ID,
		"the parent's result at the parent's head, beside the child's", model.CommitAtBasis, false)
	if asked := fake.Asks("acme/widgets") - spent; asked != 1 {
		t.Errorf("the read asked GitHub %d times, want 1: the parent's head alone, since Dispatch keeps the child's row", asked)
	}
}

// A closed pull request at the commit holds no read off. Dispatch holds a row for a pull
// request closed without merging at the result's commit, and a new pull request is then
// opened from the same head while no event reaches Dispatch. The closed row is no basis and
// no pass of Dispatch's ever reads it again (delivery.StalePullRequestHeads), so counting
// it as a pull request Dispatch holds would leave the result standing at no basis for good.
// The read asks GitHub and the result stands at the new head.
func TestAClosedPullRequestsHeadDoesNotHoldOffTheReadThrough(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESW", "acme/widgets", "Opened again from the same head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	apitest.WriteHead(t, database, "acme/widgets", 90, apitest.HeadCommit, "closed", issue.Key)

	recorded := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"a result at the head of a closed pull request", model.CommitOtherCommit, false)

	fake.Answers(apitest.OpenPullAt(91, issue.Key))
	testserver.ForgetCommitPullReads(t, served)

	apitest.StandsAt(t, apitest.ReadResults(t, handler, issue.Key), "k1", recorded.Result.ID,
		"a result at the head of a pull request opened after a closed one", model.CommitAtBasis, false)
}

// ?at=<commit> replaces what every check of the issue is compared with by the one commit the
// reader named, whatever each check's `when`, and makes no read of GitHub for it: the reader
// asked what the results say about one commit, and nothing about that question turns on what
// GitHub holds now. A value that is not a commit of 40 lowercase hex characters is refused.
func TestResultsReadAtACommitComparesEveryCheckWithThatCommit(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESAT", "acme/widgets", "Read at a commit")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	apitest.WriteHead(t, database, "acme/widgets", 62, apitest.HeadCommit, "open", issue.Key)

	atHead := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	merged := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))

	fake.Answers(apitest.OpenPullAt(93, issue.Key))
	testserver.ForgetCommitPullReads(t, served)
	spent := fake.Asks("acme/widgets")

	read := readResultsAt(t, handler, issue.Key, apitest.MergeCommit)
	for _, blockID := range []string{"k1", "k2"} {
		compared := apitest.CheckOf(t, read, blockID).ComparedWith
		if len(compared) != 1 || compared[0].Kind != model.CheckBasisNamed || compared[0].Commit != apitest.MergeCommit {
			t.Fatalf("check %s compared with %+v, want the one commit %s the reader named", blockID, compared, apitest.MergeCommit)
		}
	}
	apitest.StandsAt(t, read, "k1", atHead.Result.ID,
		"the pre-merge result, at its pull request's head and not at the commit the reader named",
		model.CommitOtherCommit, false)
	apitest.StandsAt(t, read, "k2", merged.Result.ID,
		"the after-merge result, at the commit the reader named", model.CommitAtBasis, false)
	if stood := apitest.CheckOf(t, read, "k1").PassStands; stood.Answer != model.PassStandsNo {
		t.Fatalf("the pre-merge check answers pass_stands %+v at that commit, want no", stood)
	}
	if stood := apitest.CheckOf(t, read, "k2").PassStands; stood.Answer != model.PassStandsYes {
		t.Fatalf("the after-merge check answers pass_stands %+v at that commit, want yes", stood)
	}
	if asked := fake.Asks("acme/widgets") - spent; asked != 0 {
		t.Fatalf("the read at one commit asked GitHub %d times, want none", asked)
	}

	for _, at := range []string{"nope", strings.ToUpper(apitest.NearHeadCommit), apitest.HeadCommit[:39]} {
		refused := apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v1/issues/"+issue.Key+"/results?at="+at, nil, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
			t.Fatalf("a read at %q: status=%d body=%s", at, refused.Code, refused.Body.String())
		}
	}
}

func readResultsAt(t *testing.T, handler http.Handler, issue, at string) apitest.IssueResults {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues/"+issue+"/results?at="+at, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s at %s: status=%d body=%s", issue, at, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.IssueResults](t, response)
}

// The four ways a check comes to compare with nothing, and the two answers they part into. An
// issue that resolves to no repository and a `before_merge` check whose issue holds no pull
// request have no pull request and no branch to compare with, which is a fact about the work:
// no pass of either stands (TestBeforeMergeResultIsUnknownWhenDispatchCannotSeeTheRepository). A
// repository the App cannot read is the other answer, and leaves the gate's question unanswered
// rather than answered no (TestAfterMergeResultIsUnknownWhenTheAppCannotReadTheRepository). The
// fourth, held here, is an issue that merged into a branch and resolves to no repository now.
//
// The two were one answer before dispatch://INFRA-1522, and a reviewer could not tell a check
// nothing proves from one Dispatch could not read.
func TestACheckComparingWithNothingNamesWhichKindOfNothing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })

	t.Run("4 an issue that merged into a branch and resolves to no repository now", func(t *testing.T) {
		t.Parallel()
		adopted := testserver.IssueInRepository(t, handler, "NON4", "acme/widgets", "Default cleared after the merge")
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+adopted.Key, "verification.md", apitest.TwoChecks)
		apitest.RecordMerge(t, database, "acme/widgets", 41, adopted.Key, "integration/x")
		orphaned := apitest.DecodeBody[apitest.RecordedResult](t,
			testserver.RecordResult(t, handler, adopted.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
		testserver.SetDefaultRepository(t, handler, "NON4", nil)
		adoptedRead := apitest.ReadResults(t, handler, adopted.Key)
		apitest.ComparedNothing(t, adoptedRead, "k2", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
		apitest.StandsAt(t, adoptedRead, "k2", orphaned.Result.ID,
			"an after-merge result of an issue whose project's default was cleared after its merge",
			model.CommitOtherCommit, false)
	})
}

// A resolve of the check's issue's repository that did not answer is a read of Dispatch's own
// that said nothing, and never a verdict about the work. A parent chain that loops is how
// that resolve fails on demand: refs.IssueRepository refuses a chain it cannot finish rather
// than answer with the project's default repository (refs.IssueRepoTerms), so every read of the
// repository below it says it could not tell.
//
// This pins the deep review's finding on #3530: repositoryOf answered nil for two worlds —
// an issue that resolves to no repository, and a resolve that failed — and each reader of
// that nil took the first. The three rows here are the three readers. branchBases sent an
// `after_merge` check to `no_pull_request_or_branch`; headBases, through nothingReason, sent
// a `before_merge` check of an issue holding no pull request to the same word; and the
// `before_merge` arm of commitStands read a commit at none of the heads it does hold as
// `other_commit`. All three then answered `pass_stands` no, which is a reviewer's approval
// refused over a database hiccup, against the rule the three reasons are kept apart for
// (model.ReasonReadFailed, "a read Dispatch makes did not answer"): a database hiccup must not
// make a reviewer refuse an approval.
//
// The other two states keep the answers they had. An issue that resolves to no repository is
// "an issue that resolves to no repository" of
// TestBeforeMergeResultIsUnknownWhenDispatchCannotSeeTheRepository and case 4 of
// TestACheckComparingWithNothingNamesWhichKindOfNothing, which go on reading
// `no_pull_request_or_branch` and `pass_stands` no; a repository that resolves is every other
// test of this file, TestPassStandsNamesTheRolesWhosePassesStand among them.
func TestAResolveThatDidNotAnswerIsUnknownAndNotAVerdict(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })

	merged := testserver.IssueInRepository(t, handler, "NONR", "acme/widgets", "Merged, then looped")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "NONR", "title": "No pull request, then looped", "spec": "A spec\n"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the second issue of NONR: status=%d body=%s", created.Code, created.Body.String())
	}
	unheld := apitest.DecodeBody[model.Issue](t, created)
	for _, issue := range []string{merged.Key, unheld.Key} {
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	}
	apitest.RecordMerge(t, database, "acme/widgets", 42, merged.Key, "main")
	atMerge := apitest.DecodeBody[apitest.RecordedResult](t,
		testserver.RecordResult(t, handler, merged.Key, apitest.ResultBody("k2", "pass", apitest.MergeCommit, nil)))
	beforeMerge := apitest.DecodeBody[apitest.RecordedResult](t,
		testserver.RecordResult(t, handler, merged.Key, apitest.ResultBody("k1", "pass", apitest.MergeCommit, nil)))
	atNoHead := apitest.DecodeBody[apitest.RecordedResult](t,
		testserver.RecordResult(t, handler, unheld.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))

	for _, link := range [][2]string{{merged.Key, unheld.Key}, {unheld.Key, merged.Key}} {
		if _, err := database.Pool.Exec(context.Background(),
			`update issues set parent_key = $1 where key = $2`, link[1], link[0]); err != nil {
			t.Fatalf("loop the parent chain of %s: %v", link[0], err)
		}
	}

	looped := apitest.ReadResults(t, handler, merged.Key)
	noHead := apitest.ReadResults(t, handler, unheld.Key)

	t.Run("the after-merge check of a merged issue compares with nothing it could name", func(t *testing.T) {
		apitest.ComparedNothing(t, looped, "k2", model.ReasonReadFailed, model.PassStandsUnknown)
		stands := apitest.StandsAt(t, looped, "k2", atMerge.Result.ID,
			"an after-merge result whose issue's repository could not be resolved",
			model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
	})

	t.Run("the pre-merge result at none of the heads held is unknown and not another commit", func(t *testing.T) {
		compared := apitest.CheckOf(t, looped, "k1").ComparedWith
		if len(compared) != 1 || compared[0].Kind != model.CheckBasisPullRequest || compared[0].Commit != apitest.HeadCommit {
			t.Fatalf("the pre-merge check compared with %+v, want the one head %s Dispatch holds for it",
				compared, apitest.HeadCommit)
		}
		stands := apitest.StandsAt(t, looped, "k1", beforeMerge.Result.ID,
			"a pre-merge result at no held head whose issue's repository could not be resolved",
			model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
		if stood := apitest.CheckOf(t, looped, "k1").PassStands; stood.Answer != model.PassStandsUnknown {
			t.Fatalf("the pre-merge check answers pass_stands %+v, want unknown: a resolve that did "+
				"not answer is no reason to refuse an approval", stood)
		}
	})

	t.Run("the pre-merge check of an issue holding no pull request compares with nothing it could name", func(t *testing.T) {
		apitest.ComparedNothing(t, noHead, "k1", model.ReasonReadFailed, model.PassStandsUnknown)
		stands := apitest.StandsAt(t, noHead, "k1", atNoHead.Result.ID,
			"a pre-merge result of an issue holding no pull request whose repository could not be resolved",
			model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Fatalf("that result is unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
		}
	})
}

// The gate's question over several results of one check. A fail at a commit no basis names
// stands for nothing, a pass there does not stand either, and the two passes at the head do, so
// the check answers yes and names both roles. (A pass and a fail at the head itself would read not
// known, R4.) Rewording the check takes every one of them away: a pass whose check's words moved
// is no pass that stands (R5), although each result stands at the head exactly as it did, which is
// the separation the two fields keep.
func TestPassStandsNamesTheRolesWhosePassesStand(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESPS", "acme/widgets", "Several results")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
	apitest.WriteHead(t, database, "acme/widgets", 63, apitest.HeadCommit, "open", issue.Key)

	testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "fail", apitest.NewHeadCommit, map[string]any{"failed": 1}))
	testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil))
	byImplementer := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key,
		apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	testserver.RecordResultAsRole(t, handler, issue.Key, "reviewer", apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k3", "fail", apitest.HeadCommit, map[string]any{"failed": 1}))

	read := apitest.ReadResults(t, handler, issue.Key)
	stood := apitest.CheckOf(t, read, "k1").PassStands
	roles := slices.Sorted(slices.Values(stood.Roles))
	if stood.Answer != model.PassStandsYes || !slices.Equal(roles, []string{"implementer", "reviewer"}) {
		t.Fatalf("the check answers pass_stands %+v, want yes from the implementer and the reviewer", stood)
	}
	if sibling := apitest.CheckOf(t, read, "k3").PassStands; sibling.Answer != model.PassStandsNo || len(sibling.Roles) != 0 {
		t.Fatalf("the sibling check, holding one fail, answers pass_stands %+v, want no and no roles", sibling)
	}

	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	reworded := apitest.ReadResults(t, handler, issue.Key)
	if stood := apitest.CheckOf(t, reworded, "k1").PassStands; stood.Answer != model.PassStandsNo {
		t.Fatalf("the reworded check answers pass_stands %+v, want no: a pass whose words moved does not stand", stood)
	}
	apitest.StandsAt(t, reworded, "k1", byImplementer.Result.ID,
		"the implementer's pass at the head, under words that moved since", model.CommitAtBasis, true)
}

// A retracted result counts as no evidence. The read carries the retraction with its reason
// and its actor, the result itself is unchanged and still stands at the head, and the pass it
// recorded no longer stands.
func TestARetractedPassDoesNotStand(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESRT", "acme/widgets", "Retracted")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	apitest.WriteHead(t, database, "acme/widgets", 64, apitest.HeadCommit, "open", issue.Key)

	pass := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	if stood := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").PassStands; stood.Answer != model.PassStandsYes {
		t.Fatalf("the check answers pass_stands %+v before the retraction, want yes", stood)
	}

	reason := "The run was against the wrong branch."
	if retracted := apitest.RetractAsPerson(t, handler, pass.Result.ID, reason); retracted.Code != http.StatusCreated {
		t.Fatalf("retract the pass: status=%d body=%s", retracted.Code, retracted.Body.String())
	}

	read := apitest.ReadResults(t, handler, issue.Key)
	result := apitest.ResultRead(t, read, "k1", pass.Result.ID)
	if result.Retracted == nil || result.Retracted.Reason != reason || result.Retracted.Actor.ID == "" ||
		result.Retracted.CreatedAt.IsZero() {
		t.Fatalf("the retracted result carries %+v, want the reason, the actor and the time", result.Retracted)
	}
	apitest.StandsAt(t, read, "k1", pass.Result.ID, "a retracted pass", model.CommitAtBasis, false)
	if stood := apitest.CheckOf(t, read, "k1").PassStands; stood.Answer != model.PassStandsNo {
		t.Fatalf("the check answers pass_stands %+v after the retraction, want no", stood)
	}
}

// A pass recorded against a check whose version another renderer version stored keeps its
// words when the next version, which rewords another check, writes the check in this build's
// spelling: the check's digest moves, but its words did not, and the block index keeps its
// changed version (refs.BlockIndexing.KeepRespelled), so the pass reads check_words_moved false
// and stands. A version that rewords the check itself moves its words, and the pass no longer
// stands.
func TestAPassKeepsItsChecksWordsAcrossAnotherRenderersSpelling(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{"acme/widgets": true},
		func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESRS", "acme/widgets", "Respelled")
	owner := "/api/v1/issues/" + issue.Key
	uploaded := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.RespelledCheck)
	apitest.WriteHead(t, database, "acme/widgets", 65, apitest.HeadCommit, "open", issue.Key)
	apitest.RespellVerification(t, database, uploaded.Artifact.ID, uploaded.Version.Number)

	pass := apitest.DecodeBody[apitest.RecordedResult](t, testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
	if pass.Result.CheckVersion != uploaded.Version.Number || pass.Result.CheckSHA256 != refs.BlockTextSum(apitest.RespelledCheckBlock) {
		t.Fatalf("the pass recorded check version %d and digest %s, want version %d and the digest of %q",
			pass.Result.CheckVersion, pass.Result.CheckSHA256, uploaded.Version.Number, apitest.RespelledCheckBlock)
	}

	apitest.UploadDocument(t, handler, owner, "verification.md",
		strings.Replace(apitest.RespelledCheck, "A sibling check nobody reworded.", "A sibling check, reworded.", 1))
	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, read, "k1", pass.Result.ID,
		"a pass recorded against the check as another renderer version spelled it", model.CommitAtBasis, false)
	check := apitest.CheckOf(t, read, "k1")
	if check.PassStands.Answer != model.PassStandsYes {
		t.Errorf("the check answers pass_stands %+v after another check was reworded, want yes", check.PassStands)
	}
	if check.Version != pass.Result.CheckVersion || check.SHA256 == pass.Result.CheckSHA256 {
		t.Errorf("the check is at version %d with digest %s, want the pass's version %d under a digest other than the pass's",
			check.Version, check.SHA256, pass.Result.CheckVersion)
	}

	apitest.UploadDocument(t, handler, owner, "verification.md",
		strings.Replace(apitest.RespelledCheck, apitest.RespelledCheckParagraph, "The server records a result against a check, reworded.", 1))
	reworded := apitest.ReadResults(t, handler, issue.Key)
	apitest.StandsAt(t, reworded, "k1", pass.Result.ID, "a pass recorded before the check was reworded", model.CommitAtBasis, true)
	if stood := apitest.CheckOf(t, reworded, "k1").PassStands; stood.Answer != model.PassStandsNo {
		t.Errorf("the reworded check answers pass_stands %+v, want no: a pass whose words moved does not stand", stood)
	}
}

// A CI-named check takes no agent result without evidence of absence. Unknown pull request
// evidence refuses every role before checking ordinary commit placement.
func TestResultAgainstACheckWithUnconfirmedCIIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHubHolding(t, map[string]bool{"acme/widgets": true},
		map[string]bool{apitest.HeadCommit: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESCI", "acme/widgets", "Proved by CI")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+apitest.TwoChecks)

	for _, role := range []string{"tester", "implementer"} {
		refused := testserver.RecordResultAsRole(t, handler, issue.Key, role, apitest.ResultBody("c1", "pass", apitest.NearHeadCommit, nil))
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
			t.Fatalf("the %s's result against c1: status=%d body=%s, want 409 CHECK_PROVED_BY_CI", role, refused.Code, refused.Body.String())
		}
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1").Results; len(results) != 0 {
		t.Fatalf("c1 holds %+v, want no result", results)
	}
	if events := resultEventsOn(t, database, issue.Key); events != 0 {
		t.Fatalf("the issue holds %d result.recorded events, want none", events)
	}

	if recorded := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("the same call against an ordinary check: status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
	}
}

// A result and a ci_check written against one block at once can both commit, and the block then
// holds a recorded result, so it is no check CI proves. Crafted here as a browser's write that
// gives a ci_check to a check already holding a result, before any settlement: the results read
// shows it as an ordinary check carrying its ci_check and its recorded result, and it takes a
// further result. Its sibling, given the same ci_check and holding no result, needs proof that its named CI job is absent. The next
// settlement takes the inert ci_check off the block holding results, with one block.invalid
// naming the fourth rule, and keeps its sibling's.
func TestResultAgainstACICheckHoldingAResultIsRecorded(t *testing.T) {
	t.Parallel()
	documents, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RESCR", "Raced", "A spec\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("c2", apitest.CiCheckOrdinary))
	first := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c1", "pass", apitest.HeadCommit, nil))
	if first.Code != http.StatusCreated {
		t.Fatalf("record a result against c1: status=%d body=%s", first.Code, first.Body.String())
	}
	apitest.WriteBrowserDocument(t, documents, verification.Artifact.ID, apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+apitest.CiCheckBlock("c2", apitest.CiCheckKept))

	held := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if held.CICheck != apitest.CiCheckRun || len(held.Results) != 1 || held.Results[0].ID != apitest.DecodeBody[apitest.RecordedResult](t, first).Result.ID {
		t.Fatalf("c1 reads %+v, want its ci_check and the result recorded against it", held)
	}
	if again := testserver.RecordResultAsRole(t, handler, issue.Key, "tester", apitest.ResultBody("c1", "fail", apitest.NewHeadCommit, map[string]any{"failed": 1})); again.Code != http.StatusCreated {
		t.Fatalf("a further result against c1: status=%d body=%s, want 201", again.Code, again.Body.String())
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1").Results; len(results) != 2 {
		t.Fatalf("c1 holds %+v, want both results", results)
	}

	refused := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("c2", "pass", apitest.HeadCommit, nil))
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
		t.Fatalf("a result against c2: status=%d body=%s, want 409 CHECK_PROVED_BY_CI", refused.Code, refused.Body.String())
	}

	if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
	settled := apitest.ReadResults(t, handler, issue.Key)
	if c1 := apitest.CheckOf(t, settled, "c1"); c1.CICheck != "" || len(c1.Results) != 2 {
		t.Fatalf("c1 once settled reads %+v, want it without its ci_check and holding both results", c1)
	}
	if c2 := apitest.CheckOf(t, settled, "c2"); c2.CICheck != apitest.CiCheckRun {
		t.Fatalf("c2 once settled reads %+v, want its ci_check %q kept", c2, apitest.CiCheckRun)
	}
	want := []ciCheckRefusalEvent{{BlockID: "c1", Reason: ciCheckRecordedRule, BlockType: "check"}}
	if got := ciCheckRefusalEvents(t, handler, issue.Key); !slices.Equal(got, want) {
		t.Fatalf("block.invalid events = %+v, want %+v", got, want)
	}
}

func checkRunsRoute(serve http.HandlerFunc) apitest.GitHubRoute {
	return apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: serve}
}

func resultsGitHubCheckRuns(t *testing.T) (http.Handler, *store.Store, *apitest.CheckRunsFake) {
	t.Helper()
	handler, database, fake, _ := resultsGitHubCheckRunsServed(t)
	return handler, database, fake
}

func resultsGitHubCheckRunsServed(t *testing.T) (http.Handler, *store.Store, *apitest.CheckRunsFake, *api.ServerForTest) {
	t.Helper()
	fake := apitest.NewCheckRunsFake()
	fake.Record = apitest.NewListenerCIRig(t)
	options := testserver.ResultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRunsRoute(fake.Serve))
	options.StagedCI, options.CiRecords = true, fake.Record.Reader
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	return handler, database, fake, served
}

func assertUnread(t *testing.T, check displaymodel.CheckBlock, words ...string) {
	t.Helper()
	apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStateUnread, "github_unreadable",
		apitest.CiUnconcludedLineOf(check.BlockID, apitest.CiCheckRun, "github_unreadable"))
	for _, word := range words {
		if !strings.Contains(check.CI.Detail, word) {
			t.Fatalf("c1's detail %q does not carry %q", check.CI.Detail, word)
		}
	}
	if strings.Contains(check.CI.Detail, "ghs_") {
		t.Fatalf("c1's detail %q carries a token", check.CI.Detail)
	}
	if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsUnknown {
		t.Fatalf("c1 holds %+v and pass_stands %+v, want no result and pass_stands unknown", check.Results, check.PassStands)
	}
}

// A read Dispatch could not make is no verdict: GitHub's 500, a read held past the deadline and
// a deployment holding no App key each leave the check with no result and a detail saying what
// GitHub answered, never a pass and never a fail. The held read is cut at the deadline: the fake
// answers a held read nothing until its caller gives up, and once the read has reached GitHub the
// test ends the bound its context carries (holdCIReadBounds), as ciReadDeadline would, so that
// bound is what ends it, and the detail names that deadline. The GitHub client's own bound on a
// call (githubapp.RequestTimeout) is left as production sets it.
func TestCIResultIsUnreadWhenGitHubCannotBeRead(t *testing.T) {
	t.Parallel()
	handler, database, fake, served := resultsGitHubCheckRunsServed(t)
	issue := testserver.IssueInRepository(t, handler, "RESCU", "acme/widgets", "Unread")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	fake.Set(apitest.HeadCommit, apitest.CompletedRun(21, apitest.CiCheckRun, "success"))

	fake.FailWith(http.StatusInternalServerError)
	assertUnread(t, apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1"),
		"status 500", "Server Error at the check runs of "+apitest.HeadCommit)

	fake.FailWith(0)
	bounds := testserver.HoldCIReadBounds(t, served)
	held := fake.HoldEveryRead(t)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
	}()
	testwait.Receive(t, "the read to reach GitHub", held.Entered)
	bounds.Expire(t)
	testwait.Receive(t, "the held read to see its context end", held.Cancelled)
	response := testwait.Receive(t, "the results read to answer", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	assertUnread(t, apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "c1"), "no answer within "+checkkit.CiReadDeadlineForTest.String())

	keyless, keylessDatabase, deps := testserver.NewTestServer(t, testserver.TestServerOptions{StagedCI: true})
	if deps.GitHub != nil {
		t.Fatalf("the fixture holds a GitHub client, want the deployment that holds no App key")
	}
	other := testserver.IssueInRepository(t, keyless, "RESCK", "acme/widgets", "No App key")
	apitest.UploadDocument(t, keyless, "/api/v1/issues/"+other.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, keylessDatabase, "acme/widgets", 7, apitest.HeadCommit, "open", other.Key)
	assertUnread(t, apitest.CheckOf(t, apitest.ReadResults(t, keyless, other.Key), "c1"), "no private key")
}

// GitHub's refusal of a read carries its body in the error as githubapp.ShownBody shows it, the
// start of a page of check runs that may take 16 MiB and its size, and none of it reaches the
// detail: the detail names the status and the `message` of a JSON body, read from the whole body,
// names the status alone for a body that is not JSON, and is cut to 2,000 runes where the message
// itself is longer.
func TestCIResultDetailNamesTheStatusAndMessageOfALargeRefusal(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := testserver.IssueInRepository(t, handler, "RESCB", "acme/widgets", "Large refusal")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	padding := strings.Repeat("x", 1<<20)
	for _, test := range []struct {
		name    string
		status  int
		body    string
		words   []string
		cut     bool
		leftOut string
	}{
		{
			name:   "a JSON body padded past a megabyte",
			status: http.StatusBadGateway,
			body:   `{"message":"Bad gateway at the check runs","documentation_url":"https://docs.github.com/rest","padding":"` + padding + `"}`,
			words:  []string{"status 502: Bad gateway at the check runs."}, leftOut: "xxxxxxxx",
		},
		{
			name:   "a megabyte that is not JSON",
			status: http.StatusServiceUnavailable,
			body:   "<html>" + padding + "</html>",
			words:  []string{"status 503."}, leftOut: "<html>",
		},
		{
			name:   "a message longer than the bound",
			status: http.StatusInternalServerError,
			body:   `{"message":"` + padding + `"}`,
			words:  []string{"status 500: xxxxxxxx"}, cut: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake.FailWithBody(test.status, test.body)
			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
			assertUnread(t, check, test.words...)
			runes := len([]rune(check.CI.Detail))
			if runes > 2000 || (test.cut && runes != 2000) {
				t.Fatalf("c1's detail is %d runes, want at most 2000 (exactly 2000 when cut)", runes)
			}
			if test.leftOut != "" && strings.Contains(check.CI.Detail, test.leftOut) {
				t.Fatalf("c1's detail %q carries GitHub's body", check.CI.Detail)
			}
		})
	}
}

// A rate limit carries GitHub's whole body in its error too, and none of it reaches the detail:
// GitHub's 429, which needs no header to be a limit, is named by its status and the `message`
// of its JSON body alone. The error's text ends with the body as githubapp.ShownBody shows it, and
// that is what gives way to the message (githubapp.ErrorText), so a body padded far past ShownBody's
// 512 characters is named by its message alone too, with none of its padding. Each case has a
// server and a database of its own, so no limit one case's 429 leaves recorded holds a read of
// the other.
func TestCIResultDetailNamesTheStatusAndMessageOfARateLimit(t *testing.T) {
	t.Parallel()
	const fields = `{"message":"API rate limit exceeded for installation ID 1.","documentation_url":"https://docs.github.com/rest/rate-limit"`
	padding := strings.Repeat("x", 1<<16)
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "a JSON body", body: fields + `}`},
		{name: "a JSON body padded past the bound", body: fields + `,"padding":"` + padding + `"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler, database, fake := resultsGitHubCheckRuns(t)
			issue := testserver.IssueInRepository(t, handler, "RESCR", "acme/widgets", "Rate limit")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
			apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
			fake.FailWithBody(http.StatusTooManyRequests, test.body)

			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
			assertUnread(t, check, "(status 429)", "(status 429), next request in 1m0s: API rate limit exceeded for installation ID 1.")
			if strings.Contains(check.CI.Detail, "documentation_url") || strings.Contains(check.CI.Detail, "{") ||
				strings.Contains(check.CI.Detail, "xxxxxxxx") {
				t.Fatalf("c1's detail %q carries GitHub's body", check.CI.Detail)
			}
		})
	}
}

func assertDerived(t *testing.T, check displaymodel.CheckBlock, id int64, run, conclusion, verdict, sha string) displaymodel.CheckResult {
	t.Helper()
	if len(check.Results) != 1 {
		t.Fatalf("check %s holds %+v, want the one result derived from run %d", check.BlockID, check.Results, id)
	}
	result := check.Results[0]
	completedAt, _ := time.Parse(time.RFC3339, apitest.CiRunCompletedAt)
	want := model.Actor{Kind: "github_app", ID: "github-actions"}
	if result.ID != fmt.Sprintf("ci-run:%d", id) || result.Role != "ci" || result.Actor.Kind != want.Kind ||
		result.Actor.ID != want.ID || result.Session != "" || result.Run != run || result.Verdict != verdict ||
		result.CommitSHA != sha || !result.CreatedAt.Equal(completedAt) ||
		result.NegativeControl != check.NegativeControl || result.Surface != check.Surface ||
		result.CheckBlockID != check.BlockID || result.CheckArtifactID != check.ArtifactID ||
		result.CheckIssueKey != check.IssueKey || result.CheckSHA256 != check.SHA256 ||
		result.Failed != 0 || result.Skipped != 0 || result.Excluded != 0 || result.EventSeq != nil ||
		result.Screenshots == nil || len(result.Screenshots) != 0 {
		t.Fatalf("check %s's derived result = %+v, want run %d's %s at %s by %+v, completed %s, carrying the check's own fields",
			check.BlockID, result, id, verdict, sha, want, apitest.CiRunCompletedAt)
	}
	if observed := "conclusion: " + conclusion + "\n" + apitest.CiRunURL(id); result.Observed != observed {
		t.Fatalf("check %s's derived result observed %q, want %q", check.BlockID, result.Observed, observed)
	}
	if result.CommitStands == nil || result.CommitStands.Answer != model.CommitAtBasis ||
		result.CheckWordsMoved == nil || *result.CheckWordsMoved {
		t.Fatalf("check %s's derived result stands %+v with words moved %v, want at the head it was read at, words unmoved",
			check.BlockID, result.CommitStands, result.CheckWordsMoved)
	}
	return result
}

// A check CI proves is answered by the run its ci_check names at the issue's open head, for every
// case R3 names: success is a pass with its one derived result; neutral, skipped, cancelled, a
// run not completed and a head carrying no run of that name are no result, each naming its case;
// timed_out and a conclusion the list does not name are a fail. The named run beside 100 runs of
// other names, two pages of GitHub's listing, is read from Dispatch's CI record, which holds all
// 101 of them. GitHub is asked for no CI at any head.
func TestCIResultReadsEachOutcomeOfTheNamedRun(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := testserver.ResultsGitHubCI(t)
	testserver.IssueInRepository(t, handler, "RESCO", "acme/widgets", "Outcomes")
	others := make([]map[string]any, 100)
	for index := range others {
		others[index] = apitest.CompletedRun(int64(1000+index), fmt.Sprintf("other-%d", index), "success")
	}
	for index, test := range []struct {
		name   string
		runs   []map[string]any
		state  string
		ciCase string
		run    int64
	}{
		{"success", []map[string]any{apitest.CompletedRun(11, apitest.CiCheckRun, "success")}, model.CIStatePass, "success", 11},
		{"neutral", []map[string]any{apitest.CompletedRun(12, apitest.CiCheckRun, "neutral")}, model.CIStateNoResult, "neutral", 0},
		{"skipped", []map[string]any{apitest.CompletedRun(13, apitest.CiCheckRun, "skipped")}, model.CIStateNoResult, "skipped", 0},
		{"cancelled", []map[string]any{apitest.CompletedRun(14, apitest.CiCheckRun, "cancelled")}, model.CIStateNoResult, "cancelled", 0},
		{"in progress", []map[string]any{apitest.PendingRun(15, apitest.CiCheckRun, "in_progress")}, model.CIStateNoResult, "not_completed", 0},
		{"absent", []map[string]any{apitest.CompletedRun(16, "lint", "success")}, model.CIStateNoResult, "absent", 0},
		{"beside 100 runs of other names", append(slices.Clone(others), apitest.CompletedRun(17, apitest.CiCheckRun, "success")), model.CIStatePass, "success", 17},
		{"timed out", []map[string]any{apitest.CompletedRun(18, apitest.CiCheckRun, "timed_out")}, model.CIStateFail, "timed_out", 18},
		{"an unnamed conclusion", []map[string]any{apitest.CompletedRun(19, apitest.CiCheckRun, "frobnicated")}, model.CIStateFail, "frobnicated", 19},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			key := apitest.IssueOfProject(t, handler, "RESCO", test.name, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
			head := fmt.Sprintf("%040x", index+1)
			apitest.WriteHead(t, database, "acme/widgets", 100+index, head, "open", key)
			apitest.DeliverCIRuns(t, rig, "acme/widgets", head, test.runs)

			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1")
			if test.run == 0 {
				apitest.AssertCI(t, check, apitest.CiCheckRun, test.state, test.ciCase, apitest.CiUnconcludedLineOf("c1", apitest.CiCheckRun, test.ciCase))
				if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
					t.Fatalf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
				}
			} else {
				apitest.AssertCI(t, check, apitest.CiCheckRun, test.state, test.ciCase, apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, test.state, head))
				assertDerived(t, check, test.run, apitest.CiCheckRun, test.ciCase, test.state, head)
				wantStands := displaymodel.CheckPassStands{Answer: model.PassStandsNo}
				if test.state == model.CIStatePass {
					wantStands = displaymodel.CheckPassStands{Answer: model.PassStandsYes, Roles: []string{"ci"}}
				}
				if check.PassStands.Answer != wantStands.Answer || !slices.Equal(check.PassStands.Roles, wantStands.Roles) {
					t.Fatalf("c1 pass_stands = %+v, want %+v", check.PassStands, wantStands)
				}
			}
			apitest.RequireNoCIReadOfGitHub(t, github, "the read of "+test.name)
		})
	}
}

// A deployment holding no App key reads a check CI proves from Dispatch's CI record as every
// deployment does, since no read of CI needs GitHub: the record's success at the issue's open head
// is a pass with its one derived result. A read that needed a GitHub client to decide a check, and
// so answered it unread where Dispatch holds none (Deps.GitHub nil), fails here.
func TestCIResultOfADeploymentWithNoAppKeyIsReadFromTheRecord(t *testing.T) {
	t.Parallel()
	rig := apitest.NewCIRecordRig(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{CiRecord: rig})
	if deps.GitHub != nil {
		t.Fatalf("the fixture holds a GitHub client, want the deployment that holds no App key")
	}
	issue := testserver.IssueInRepository(t, handler, "RESCK", "acme/widgets", "No App key")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(21, apitest.CiCheckRun, "success")})

	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStatePass, "success", apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, "pass", apitest.HeadCommit))
	assertDerived(t, check, 21, apitest.CiCheckRun, "success", "pass", apitest.HeadCommit)
}

// A head carries every attempt of a run, each here in a suite of its own of the pull request's
// workflow, and the suite of the run of the highest id decides: a failure retried to a success is
// a pass, and a success retried to a failure is a fail. The record keeps each attempt delivered, so
// after the second delivery it holds 31 to 34 at the head, and 34's failure decides, though the
// second delivery sends it before the success of 33.
func TestCIResultIsTheRunOfTheHighestID(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCH", "acme/widgets", "Retried")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)

	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(31, apitest.CiCheckRun, "failure"), apitest.CompletedRun(32, apitest.CiCheckRun, "success")})
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStatePass, "success", apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, "pass", apitest.HeadCommit))
	assertDerived(t, check, 32, apitest.CiCheckRun, "success", "pass", apitest.HeadCommit)

	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(34, apitest.CiCheckRun, "failure"), apitest.CompletedRun(33, apitest.CiCheckRun, "success")})
	check = apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStateFail, "failure", apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, "fail", apitest.HeadCommit))
	assertDerived(t, check, 34, apitest.CiCheckRun, "failure", "fail", apitest.HeadCommit)
	if want := apitest.CiRunURL(34); check.CI.URL != want {
		t.Fatalf("the CI job page at pull request #7's head is %q, want %q", check.CI.URL, want)
	}
}

// A ci_check name written with spaces around it is either refused at the write or answered by
// the run it names without them, never stored as a name no run carries: the spaces cannot be
// seen in the editor, and docs.CarriesCICheck already trims the value, so the write path and the
// read must agree on which run the block names (dispatch://INFRA-3204, tester round 1).
// If this test fails because it is brittle, delete it.
func TestACICheckNamePaddedWithSpacesIsRefusedOrReadAsTheRunItNames(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	keys := []string{testserver.IssueInRepository(t, handler, "RESCP", "acme/widgets", "Padded 0").Key}
	for index, padded := range []string{" " + apitest.CiCheckRun, apitest.CiCheckRun + " ", "\t" + apitest.CiCheckRun + " "} {
		if index > 0 {
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "RESCP", "title": fmt.Sprintf("Padded %d", index), "spec": "A spec\n"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create issue %d: status=%d body=%s", index, created.Code, created.Body.String())
			}
			keys = append(keys, apitest.DecodeBody[model.Issue](t, created).Key)
		}
		issue := model.Issue{Key: keys[index]}
		attributes := `negative_control="` + apitest.CiCheckNegativeControl + `" ci_check="` + padded + `"`
		written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "verification.md", "content": apitest.CiCheckBlock("c1", attributes),
		}, "alice")
		if written.Code == http.StatusBadRequest && strings.Contains(written.Body.String(), "INVALID_CI_CHECK") {
			continue
		}
		if written.Code != http.StatusCreated {
			t.Fatalf("ci_check %q: write status=%d body=%s, want 201 or 400 INVALID_CI_CHECK", padded, written.Code, written.Body.String())
		}
		head := fmt.Sprintf("%040x", 0xa0d0+index)
		apitest.WriteHead(t, database, "acme/widgets", 500+index, head, "open", issue.Key)
		apitest.DeliverCIRuns(t, rig, "acme/widgets", head, []map[string]any{apitest.CompletedRun(int64(600+index), apitest.CiCheckRun, "success")})
		check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
		if check.CI == nil || check.CI.State != model.CIStatePass || len(check.Results) != 1 {
			t.Fatalf("ci_check %q was stored and reads %+v with results %+v, want the pass of run %q at %s",
				padded, check.CI, check.Results, apitest.CiCheckRun, head)
		}
	}
}

// A ci_check with spaces around it names the run without them: the read takes that run from
// Dispatch's CI record, and its success is a pass with its one derived result, naming the run
// unpadded in ci.run, the line and the result, while the block's own ci_check is served as written.
// A ci_check of only spaces names no run: the check is an ordinary one, with no ci member and no
// result, though the record holds a pass of the run at its head. GitHub is asked for no CI.
func TestCIResultReadsAPaddedCICheckAsTheRunItNames(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := testserver.ResultsGitHubCI(t)
	testserver.IssueInRepository(t, handler, "RESCT", "acme/widgets", "Trimmed")

	padded := apitest.IssueOfProject(t, handler, "RESCT", "Padded",
		apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check=" `+apitest.CiCheckRun+`"`))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", padded)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(61, apitest.CiCheckRun, "success")})
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, padded), "c1")
	if check.CICheck != " "+apitest.CiCheckRun {
		t.Fatalf("c1 ci_check = %q, want %q as written", check.CICheck, " "+apitest.CiCheckRun)
	}
	apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStatePass, "success", apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, "pass", apitest.HeadCommit))
	assertDerived(t, check, 61, apitest.CiCheckRun, "success", "pass", apitest.HeadCommit)

	blank := apitest.IssueOfProject(t, handler, "RESCT", "Blank",
		apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="   "`))
	apitest.WriteHead(t, database, "acme/widgets", 8, apitest.NewHeadCommit, "open", blank)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.NewHeadCommit, []map[string]any{apitest.CompletedRun(62, apitest.CiCheckRun, "success")})
	check = apitest.CheckOf(t, apitest.ReadResults(t, handler, blank), "c1")
	if check.CICheck != "   " || check.CI != nil || len(check.Results) != 0 {
		t.Fatalf("c1 with a blank ci_check reads ci_check %q, ci %+v and results %+v, want it as written and an ordinary check with none",
			check.CICheck, check.CI, check.Results)
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the reads of a padded and a blank ci_check")
}

// The open pull request's head is read over an older merged one's, and once the open one merges
// the merged pull request of the highest number is read: the answer keeps speaking after the
// merge, current at that merged head. The older merged head is never read: the record's failure
// there derives no result. GitHub is asked for no CI.
func TestCIResultIsReadAtTheOpenHeadOverAnOlderMergedOne(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCM", "acme/widgets", "Open over merged")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 3, apitest.HeadCommit, "merged", issue.Key)
	apitest.WriteHead(t, database, "acme/widgets", 5, apitest.NewHeadCommit, "open", issue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(41, apitest.CiCheckRun, "failure")})
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.NewHeadCommit, []map[string]any{apitest.CompletedRun(42, apitest.CiCheckRun, "success")})

	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	assertDerived(t, check, 42, apitest.CiCheckRun, "success", "pass", apitest.NewHeadCommit)

	apitest.WriteHead(t, database, "acme/widgets", 5, apitest.NewHeadCommit, "merged", issue.Key)
	check = apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	result := assertDerived(t, check, 42, apitest.CiCheckRun, "success", "pass", apitest.NewHeadCommit)
	if basis := result.CommitStands.Basis; basis == nil || basis.PullRequest == nil || *basis.PullRequest != 5 {
		t.Fatalf("the derived result at the merged head stands at %+v, want #5's head", basis)
	}
	if check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("c1 pass_stands = %+v at the merged head, want yes", check.PassStands)
	}
	if slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool { return result.ID == "ci-run:41" }) {
		t.Fatalf("c1 holds %+v, want no result of run 41 at the older merged head, which is never read", check.Results)
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the reads of the open and the merged head")
}

// One answer reads Dispatch's CI record of one head once, however many checks CI proves at it, and
// decides each from that read: a pass, a fail and a name the head carries no run of. An issue
// holding no check CI proves reads no record and has no ci member. GitHub is asked for no CI.
// Mutants: the record read once for each check rather than once for each head (three reads; fails);
// an issue's record read whatever its checks (a read for the ordinary issue; fails).
func TestCIResultReadsOneHeadOnceAndAnIssueWithoutOneNotAtAll(t *testing.T) {
	t.Parallel()
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Store, options.CiRecord = storetest.Open(t), apitest.NewCIRecordRig(t)
	reads := &apitest.CountingCIReader{Reader: cievents.StoreReader{Queryer: options.Store.Pool}}
	options.CiEvidence = reads
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESC3", "acme/widgets", "Three checks")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
			apitest.CiCheckBlock("c2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="lint"`)+"\n"+
			apitest.CiCheckBlock("c3", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="build"`))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	apitest.DeliverCIRuns(t, options.CiRecord, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(51, apitest.CiCheckRun, "success"), apitest.CompletedRun(52, "lint", "failure")})

	read := apitest.ReadResults(t, handler, issue.Key)
	assertDerived(t, apitest.CheckOf(t, read, "c1"), 51, apitest.CiCheckRun, "success", "pass", apitest.HeadCommit)
	assertDerived(t, apitest.CheckOf(t, read, "c2"), 52, "lint", "failure", "fail", apitest.HeadCommit)
	apitest.AssertCI(t, apitest.CheckOf(t, read, "c3"), "build", model.CIStateNoResult, "absent", apitest.CiUnconcludedLineOf("c3", "build", "absent"))
	if got := reads.Reads.Load(); got != 1 {
		t.Fatalf("one answer read the head's CI record %d times, want once for three checks", got)
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the read of three checks at one head")

	ordinary := apitest.IssueOfProject(t, handler, "RESC3", "No check CI proves", apitest.TwoChecks)
	apitest.WriteHead(t, database, "acme/widgets", 8, apitest.NewHeadCommit, "open", ordinary)
	if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, ordinary), "k1"); check.CI != nil {
		t.Fatalf("an ordinary check carries ci %+v, want none", check.CI)
	}
	if got := reads.Reads.Load(); got != 1 {
		t.Fatalf("an issue holding no check CI proves read the CI record %d times, want none", got-1)
	}
	apitest.RequireNoCIReadOfGitHub(t, github, "the read of an issue holding no check CI proves")
}

// The run's output title and summary are carried together cut to 2,000 runes, counted as runes
// and not bytes, between the conclusion and the run's URL, and the answer is not refused.
func TestCIResultCutsTheRunsOutputToTwoThousandRunes(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCL", "acme/widgets", "Long summary")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	run := apitest.CompletedRun(61, apitest.CiCheckRun, "success")
	summary := strings.Repeat("é", 2500)
	run["output"] = map[string]any{"title": "Tests", "summary": summary}
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{run})

	result := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1").Results
	if len(result) != 1 {
		t.Fatalf("c1 holds %+v, want its derived result", result)
	}
	output := string([]rune("Tests\n" + summary)[:2000])
	if want := "conclusion: success\n" + output + "\n" + apitest.CiRunURL(61); result[0].Observed != want {
		t.Fatalf("observed %d runes, want the conclusion, the output cut to 2,000 runes and the URL (%d runes)",
			len([]rune(result[0].Observed)), len([]rune(want)))
	}
}

// An issue Dispatch holds no open or merged pull request head of has no derived result: the check
// reads no_head, though Dispatch's CI record holds a pass of its run at a commit, and GitHub is
// asked for no CI. So does an issue whose one pull request closed without merging at that commit,
// whose head is no head.
func TestCIResultIsNoHeadForAnIssueWithNoPullRequest(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCN", "acme/widgets", "No pull request")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(81, apitest.CiCheckRun, "success")})
	assertNoHead := func(what string) {
		t.Helper()
		check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
		apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStateNoResult, "no_head", apitest.CiUnconcludedLineOf("c1", apitest.CiCheckRun, "no_head"))
		if len(check.Results) != 0 || check.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("%s: c1 holds %+v and pass_stands %+v, want no result and no pass", what, check.Results, check.PassStands)
		}
		apitest.RequireNoCIReadOfGitHub(t, github, what)
	}

	assertNoHead("an issue with no pull request row")
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "closed", issue.Key)
	assertNoHead("an issue whose pull request closed unmerged")
}

// The derived result is judged as a recorded result is: current at the head it was read at, and
// at another commit for a reader who names the head GitHub moved to while Dispatch still holds
// the old one. Once Dispatch holds the new head, the run at that head decides, and a head whose
// record holds no run of that name yet, only a run of another name, holds no result.
func TestCIResultIsCurrentAtTheHeadAndOlderOnceTheHeadMoves(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCC", "acme/widgets", "Currency")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(71, apitest.CiCheckRun, "success")})

	read := apitest.ReadResults(t, handler, issue.Key)
	stands := apitest.StandsAt(t, read, "c1", "ci-run:71", "the derived result at the head", model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.Commit != apitest.HeadCommit {
		t.Fatalf("the derived result stands at %+v, want the head %s", stands.Basis, apitest.HeadCommit)
	}
	if passed := apitest.CheckOf(t, read, "c1").PassStands; passed.Answer != model.PassStandsYes || !slices.Equal(passed.Roles, []string{"ci"}) {
		t.Fatalf("c1 pass_stands = %+v, want yes from ci", passed)
	}

	moved := readResultsAt(t, handler, issue.Key, apitest.NewHeadCommit)
	apitest.StandsAt(t, moved, "c1", "ci-run:71", "the derived result read at the head GitHub moved to", model.CommitOtherCommit, false)
	if passed := apitest.CheckOf(t, moved, "c1").PassStands; passed.Answer != model.PassStandsNo {
		t.Fatalf("c1 pass_stands = %+v at the moved head, want no", passed)
	}

	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.NewHeadCommit, []map[string]any{apitest.CompletedRun(72, "lint", "success")})
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.NewHeadCommit, "open", issue.Key)
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStateNoResult, "absent", apitest.CiUnconcludedLineOf("c1", apitest.CiCheckRun, "absent"))
	if len(check.Results) != 0 {
		t.Fatalf("c1 holds %+v at a head no run has reached, want no result", check.Results)
	}
}

func TestAReadOnlyResultsReadStoresNothingAndAnswersAsAWriter(t *testing.T) {
	t.Parallel()
	t.Run("a before_merge result at the head of a pull request no row holds", func(t *testing.T) {
		t.Parallel()
		fixture := readOnlyResultsRig(t)
		rig, github := fixture.rig, fixture.github
		issue := testserver.IssueInRepository(t, rig.Handler, "RORP", "acme/widgets", "Opened after the record")
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
		recorded := apitest.DecodeBody[results.CheckResultRecordedForTest](t, testserver.RecordResult(t, rig.Handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)))
		github.answersPulls(apitest.OpenPullAt(91, issue.Key))

		readOnly, writer := readOnlyThenWriter(t, fixture, issue.Key, readOnlyDrive{
			pullAsks: 1,
			stored:   apitest.StoredRows{Heads: 1, Events: 1},
		})
		for _, answered := range []struct {
			who  string
			read apitest.IssueResults
		}{{"the read-only read", readOnly.read}, {"the writer's read", writer.read}} {
			stands := apitest.StandsAt(t, answered.read, "k1", recorded.Result.ID,
				answered.who+" of a result at the head of a pull request no row held", model.CommitAtBasis, false)
			if stands.Basis == nil || stands.Basis.PullRequest == nil || *stands.Basis.PullRequest != 91 {
				t.Fatalf("%s stands the result at %+v, want pull request 91", answered.who, stands.Basis)
			}
		}
	})

	t.Run("after_merge and default_branch results beside a merge the read learns", func(t *testing.T) {
		t.Parallel()
		fixture := readOnlyResultsRig(t)
		rig, github := fixture.rig, fixture.github
		issue := testserver.IssueInRepository(t, rig.Handler, "RORB", "acme/widgets", "Merged into an integration branch")
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue.Key, "verification.md",
			":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n\n"+
				apitest.AfterMergeAndDefaultChecks)
		record := func(check, commit string) string {
			return apitest.DecodeBody[results.CheckResultRecordedForTest](t, testserver.RecordResult(t, rig.Handler, issue.Key, apitest.ResultBody(check, "pass", commit, nil))).Result.ID
		}
		atHead := record("k1", apitest.HeadCommit)
		atMerge := record("k4", apitest.BaseMergeCommit)
		onIntegration := record("k4", apitest.IntegrationCommit)
		onDefault := record("k4", apitest.MergeCommit)
		onTrunk := record("k5", apitest.MergeCommit)
		landingMerge := strings.Repeat("f1", 20)
		landingAt := time.Date(2026, time.November, 6, 7, 15, 8, 0, time.UTC)
		if err := delivery.UpsertPullRequestHead(context.Background(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: "acme/widgets", Number: 51, HeadSHA: apitest.BaseMergeCommit,
			HeadRef: "integration/x", BaseRef: "main", State: "merged",
			MergeCommitSHA: landingMerge, MergedAt: &landingAt, EventAt: &landingAt,
		})); err != nil {
			t.Fatalf("store the integration branch's landing on main: %v", err)
		}
		if _, err := rig.Database.Pool.Exec(context.Background(), `
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
			values ('acme/widgets', $1, $2, true, $3)
		`, apitest.MergeCommit, landingMerge, landingAt); err != nil {
			t.Fatalf("store the fixture's commit-history facts: %v", err)
		}
		github.answersPulls(func(repo, sha string) string {
			if sha != apitest.HeadCommit {
				return `[]`
			}
			repoID, pullID := apitest.TestPullIDs(repo, 50)
			return fmt.Sprintf(`[{"id":%d,"number":50,"title":%q,"body":"","html_url":"https://github.com/%s/pull/50",
				"state":"closed","merged_at":"2026-11-05T07:15:08Z","merge_commit_sha":%q,
				"updated_at":"2026-11-05T07:15:08Z",
				"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"integration/x","repo":{"id":%d,"full_name":%q}}}]`,
				pullID, issue.Key+" the work", repo, apitest.BaseMergeCommit, apitest.HeadCommit, repoID, repo, repoID, repo)
		})
		github.answersCompare(func(base, head string) string {
			if base == "main" && head == apitest.MergeCommit {
				return "behind"
			}
			return "diverged"
		})

		readOnly, writer := readOnlyThenWriter(t, fixture, issue.Key, readOnlyDrive{
			pullAsks:    1,
			compareAsks: 4,
			stored:      apitest.StoredRows{Heads: 1, Branches: 5, Events: 2},
		})
		var finalized model.PullRequestFinalizedEventPayload
		if err := rig.Database.Pool.QueryRow(t.Context(), `select payload from events
			where issue_key = $1 and type = 'pull_request.finalized'`, issue.Key).Scan(&finalized); err != nil {
			t.Fatalf("read the finalized event from the writer's results read: %v", err)
		}
		wantFinalized := model.PullRequestFinalizedEventPayload{Repository: "acme/widgets", Number: 50,
			Head: apitest.HeadCommit, Merge: apitest.BaseMergeCommit, State: "merged", Base: "integration/x"}
		if finalized != wantFinalized {
			t.Fatalf("the writer's results read appended %+v, want %+v", finalized, wantFinalized)
		}
		for _, answered := range []struct {
			who  string
			read apitest.IssueResults
		}{{"the read-only read", readOnly.read}, {"the writer's read", writer.read}} {
			compared := apitest.CheckOf(t, answered.read, "k4").ComparedWith
			if len(compared) != 1 || compared[0].Branch != "main" || compared[0].MergeCommit != landingMerge {
				t.Fatalf("%s compares after_merge with %+v, want main at %s", answered.who, compared, landingMerge)
			}
			stands := apitest.StandsAt(t, answered.read, "k1", atHead, answered.who+" of the merged head", model.CommitAtBasis, false)
			if stands.Basis == nil || stands.Basis.PullRequest == nil || *stands.Basis.PullRequest != 50 {
				t.Fatalf("%s stands the merged head at %+v, want pull request 50", answered.who, stands.Basis)
			}
			apitest.StandsAt(t, answered.read, "k4", atMerge, answered.who+" at the recorded merge before the squash", model.CommitAtBasis, false)
			apitest.StandsAt(t, answered.read, "k4", onIntegration, answered.who+" on the side branch", model.CommitOtherCommit, false)
			after := apitest.StandsAt(t, answered.read, "k4", onDefault, answered.who+" at a commit of main", model.CommitAtBasis, false)
			if after.Basis == nil || after.Basis.Branch != "main" || after.Basis.MergeCommit != landingMerge {
				t.Fatalf("%s stands the after_merge result at %+v, want main at %s", answered.who, after.Basis, landingMerge)
			}
			placed := apitest.StandsAt(t, answered.read, "k5", onTrunk, answered.who+" at a commit of main", model.CommitAtBasis, false)
			if placed.Basis == nil || placed.Basis.Branch != "main" {
				t.Fatalf("%s stands the result at %+v, want branch main", answered.who, placed.Basis)
			}
		}
	})
}

type readOnlyResultsGitHub struct {
	mu          sync.Mutex
	pulls       func(repo, sha string) string
	compare     func(base, head string) string
	pullAsks    int
	compareAsks int
}

func (g *readOnlyResultsGitHub) answersPulls(body func(repo, sha string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = body
}

func (g *readOnlyResultsGitHub) answersCompare(status func(base, head string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.compare = status
}

func (g *readOnlyResultsGitHub) Asks() (pulls, compares int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pullAsks, g.compareAsks
}

type readOnlyResultsFixture struct {
	rig       *testserver.BrokerTokenRig
	github    *readOnlyResultsGitHub
	stamps    *clocktest.Fake
	documents *clocktest.Fake
}

func readOnlyResultsRig(t *testing.T) readOnlyResultsFixture {
	t.Helper()
	pemText := apitest.FixtureAppPEM(t)
	github := &readOnlyResultsGitHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner")+"/"+r.PathValue("repo") != "acme/widgets" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(r.PathValue("owner")+"/"+r.PathValue("repo")), r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		github.mu.Lock()
		github.pullAsks++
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
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		github.mu.Lock()
		github.compareAsks++
		status := github.compare
		github.mu.Unlock()
		answer := "diverged"
		if status != nil {
			answer = status(base, head)
		}
		fmt.Fprintf(w, `{"status":%q}`, answer)
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	documents := clocktest.New(time.Now())
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: upstream,
		DocumentClock: documents,
	})
	return readOnlyResultsFixture{rig: rig, github: github, stamps: standingResultsClock(rig.Served), documents: documents}
}

type readOnlyDrive struct {
	pullAsks, compareAsks int
	stored                apitest.StoredRows
}

type timedResultsRead struct {
	body string
	read apitest.IssueResults
	at   time.Time
}

func readResultsTimed(t *testing.T, what string, at time.Time, serve func() *httptest.ResponseRecorder) timedResultsRead {
	t.Helper()
	response := serve()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	typed := apitest.DecodeBody[checkkit.IssueCheckResultsForTest](t, response)
	return timedResultsRead{
		body: response.Body.String(),
		read: apitest.IssueResults{Issue: typed.Issue, VerificationArtifactID: typed.VerificationArtifactID, Checks: typed.Checks},
		at:   at,
	}
}

func readOnlyThenWriter(t *testing.T, fixture readOnlyResultsFixture, issueKey string, drive readOnlyDrive) (readOnly, writer timedResultsRead) {
	t.Helper()
	rig, github, stamps := fixture.rig, fixture.github, fixture.stamps
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-that-only-reads"
	rig.Broker.Says(token, apitest.ReadOnlyToken(caller.Jkt))
	path := "/api/v1/issues/" + issueKey + "/results"
	settleAndQuiesce(t, rig, fixture.documents)
	before := apitest.CountStoredRows(t, rig.Database)
	drives := []struct {
		what  string
		serve func() *httptest.ResponseRecorder
		drive readOnlyDrive
	}{
		{"the first read-only read", func() *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
		}, readOnlyDrive{pullAsks: drive.pullAsks, compareAsks: drive.compareAsks}},
		{"the second read-only read", func() *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
		}, readOnlyDrive{pullAsks: drive.pullAsks, compareAsks: drive.compareAsks}},
		{"the writer's read", func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
		}, drive},
	}
	reads := make([]timedResultsRead, 0, len(drives))
	for _, step := range drives {
		pulls, compares := github.Asks()
		stamps.Advance(time.Second)
		reads = append(reads, readResultsTimed(t, step.what, stamps.Now(), step.serve))
		pullsAfter, comparesAfter := github.Asks()
		if pullsAfter-pulls != step.drive.pullAsks || comparesAfter-compares != step.drive.compareAsks {
			t.Fatalf("%s asked GitHub for a commit's pull requests %d times and made %d compare reads, want %d and %d",
				step.what, pullsAfter-pulls, comparesAfter-compares, step.drive.pullAsks, step.drive.compareAsks)
		}
		after := apitest.CountStoredRows(t, rig.Database)
		stored := apitest.StoredRows{Heads: after.Heads - before.Heads, Branches: after.Branches - before.Branches, Events: after.Events - before.Events}
		if stored != step.drive.stored {
			t.Fatalf("%s left %d more pull request heads, %d more branch answers and %d more events, want %d, %d and %d",
				step.what, stored.Heads, stored.Branches, stored.Events,
				step.drive.stored.Heads, step.drive.stored.Branches, step.drive.stored.Events)
		}
	}
	first := answerButReadTimes(t, "the first read-only read", reads[0])
	if second := answerButReadTimes(t, "the second read-only read", reads[1]); second != first {
		t.Fatalf("the second read-only read answered\n%s\nwant the first's answer on the same state\n%s", second, first)
	}
	if writer := answerButReadTimes(t, "the writer's read", reads[2]); writer != first {
		t.Fatalf("the read-only read answered\n%s\nwant the writer's answer on the same state\n%s", first, writer)
	}
	return reads[0], reads[2]
}

func answerButReadTimes(t *testing.T, who string, answered timedResultsRead) string {
	t.Helper()
	var read checkkit.IssueCheckResultsForTest
	if err := json.Unmarshal([]byte(answered.body), &read); err != nil {
		t.Fatalf("decode %s: %v", who, err)
	}
	clearReadTime := func(basis *model.CheckBasis) {
		if basis == nil || basis.LearnedAt == nil || basis.LearnedAt.Kind != model.BasisLearnedReadAt {
			return
		}
		if at := basis.LearnedAt.At; !at.Equal(answered.at) {
			t.Fatalf("%s learned the head %s at %s, want the read's own moment, %s", who, basis.Commit, at, answered.at)
		}
		basis.LearnedAt.At = time.Time{}
	}
	for index := range read.Checks {
		check := &read.Checks[index]
		for basis := range check.ComparedWith {
			clearReadTime(&check.ComparedWith[basis])
		}
		for subject := range check.PassStands.Subjects {
			clearReadTime(&check.PassStands.Subjects[subject].Basis)
		}
		for result := range check.Results {
			if stands := check.Results[result].CommitStands; stands != nil {
				clearReadTime(stands.Basis)
			}
		}
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode %s: %v", who, err)
	}
	return string(encoded)
}

// A linked pull request Dispatch cannot read counts as no link, as one GitHub answers 404 for
// does: GitHub refuses the App's token acme/tools' pull requests with the 403 that is no rate
// limit, which no retry changes until someone gives the App the repository. So a commit only
// acme/tools holds is refused RESULT_COMMIT_UNKNOWN, naming the issue's own repository alone as
// one that holds no such commit, since the record never asked acme/tools about its commits, and
// nothing is stored. The refusal names acme/tools#7 as a linked pull request Dispatch could not
// read, with its reason, and says to grant the App acme/tools or link a readable pull request:
// the issue already links one, so telling the caller only to link one would leave it nothing to
// do. Read as a read that did not answer, the result would be stored under acme/tools, at a
// commit no readable repository was shown to hold, or refused for a retry no retry can answer.
func TestALinkedPullRequestDispatchCannotReadCountsAsNoLink(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	linked := &apitest.LinkedGitHub{
		Held:     map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
		Pulls:    map[string]string{"acme/tools#7": "open"},
		Refusing: []string{"acme/tools"},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELU", "acme/widgets", "A linked repository the App cannot read").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", linkedCommit, nil))

	code, _ := testserver.RefusalOf(t, recorded)
	if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
	if rows := apitest.ResultRowsOn(t, database, issue); rows != 0 {
		t.Errorf("the refused result left %d check_results rows, want none", rows)
	}
	if reads, _ := linked.Counts("acme/tools"); reads != 1 {
		t.Errorf("the record read the state of acme/tools' linked pull request %d times, want once", reads)
	}
}

// A read of a linked pull request that did not answer leaves the record to be made again: a
// rate limit, which GitHub tells from a refusal by its headers, and a 500 are reads that a later
// one may answer, and the linked repository may hold the commit. So the record is refused 502
// GITHUB_UNREADABLE, naming that repository and the commit and telling the caller to record the
// result again, in none of GitHub's words; a rate limit names GitHub's wait, in the sentence and
// in Retry-After. Nothing is stored. Stored, the result would sit under a repository no read
// showed to hold its commit. The installation token mint is such a read too, and a 403 on it —
// GitHub's answer for a suspended installation — is refused the same way, the sentence naming
// the mint as the read that failed. An error that carries GitHub's body, as the mint's does,
// never brings that body, which may be half a megabyte that is not JSON, to the refusal: the
// sentence is the same whatever GitHub wrote.
func TestALinkedReadThatDidNotAnswerRefusesTheRecordForNow(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	for _, row := range []struct {
		name       string
		unanswered func(*apitest.LinkedGitHub)
		lacks      []string
		retryAfter string
	}{
		{
			name:       "a rate-limited read",
			unanswered: func(linked *apitest.LinkedGitHub) { linked.RateLimited = []string{"acme/tools"} },
			lacks:      []string{"API rate limit exceeded", "installation ID 77"},
			retryAfter: "60",
		},
		{
			name:       "a read GitHub answered 500",
			unanswered: func(linked *apitest.LinkedGitHub) { linked.Erroring = []string{"acme/tools"} },
			lacks:      []string{"status 500", "Server Error"},
		},
		{
			name: "a read whose error carries half a megabyte that is not JSON, opening with three-byte characters",
			unanswered: func(linked *apitest.LinkedGitHub) {
				linked.Unminted = []string{"acme/tools"}
				linked.MintStatus, linked.MintBody = http.StatusBadGateway, "<html>"+strings.Repeat("€", 280)+strings.Repeat("x", 1<<19)+"</html>"
			},
			lacks: []string{"status 502", "<html>", "€€€€", "xxxx"},
		},
		{
			name: "an installation token mint GitHub refused 403",
			unanswered: func(linked *apitest.LinkedGitHub) {
				linked.Unminted = []string{"acme/tools"}
				linked.MintStatus, linked.MintBody = http.StatusForbidden, `{"message":"This installation has been suspended"}`
			},
			lacks: []string{"status 403", "suspended"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			linked := &apitest.LinkedGitHub{
				Held:  map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
				Pulls: map[string]string{"acme/tools#7": "open"},
			}
			row.unanswered(linked)
			handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
			issue := testserver.IssueInRepository(t, handler, "RELL", "acme/widgets", "A linked read that did not answer").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
			eventsBefore := resultEventsOn(t, database, issue)

			recorded := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", linkedCommit, nil))

			code, text := testserver.RefusalOf(t, recorded)
			if recorded.Code != http.StatusBadGateway || code != "GITHUB_UNREADABLE" {
				t.Fatalf("status=%d body=%s, want 502 GITHUB_UNREADABLE", recorded.Code, recorded.Body.String())
			}
			if got := recorded.Header().Get("Retry-After"); got != row.retryAfter {
				t.Errorf("the refusal carries Retry-After %q, want %q", got, row.retryAfter)
			}
			for _, banned := range row.lacks {
				if strings.Contains(text, banned) {
					t.Errorf("the refusal reads %q, want none of GitHub's words %q", text, banned)
				}
			}
			if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
				t.Errorf("the refused result appended %d result.recorded events, want none", stored)
			}
			if rows := apitest.ResultRowsOn(t, database, issue); rows != 0 {
				t.Errorf("the refused result left %d check_results rows, want none", rows)
			}
		})
	}
}

// A read of the issue's own repository that did not answer, beside a read of a linked pull
// request that did not answer, refuses the record for now, as the linked read alone does where
// GitHub proved the issue's own repository does not hold the commit
// (TestALinkedReadThatDidNotAnswerRefusesTheRecordForNow): neither read showed any repository to
// hold the commit, and acme/tools may hold it. So the record is 502 GITHUB_UNREADABLE naming
// acme/tools and the commit, and telling the caller to record the result
// again, and nothing is stored. Stored under acme/widgets, as a record whose every linked read
// answered is, the result would sit at a commit no read showed any repository to hold.
func TestAnUnreadOwnRepositoryBesideALinkedReadThatDidNotAnswerRefusesTheRecordForNow(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	linked := &apitest.LinkedGitHub{
		Held:     map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
		Pulls:    map[string]string{"acme/tools#7": "open"},
		Failing:  []string{"acme/widgets"},
		Erroring: []string{"acme/tools"},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELW", "acme/widgets", "Two reads that did not answer").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", linkedCommit, nil))

	code, _ := testserver.RefusalOf(t, recorded)
	if recorded.Code != http.StatusBadGateway || code != "GITHUB_UNREADABLE" {
		t.Fatalf("status=%d body=%s, want 502 GITHUB_UNREADABLE", recorded.Code, recorded.Body.String())
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
	if rows := apitest.ResultRowsOn(t, database, issue); rows != 0 {
		t.Errorf("the refused result left %d check_results rows, want none", rows)
	}
}

// A failed read of Dispatch's own list of the issue's links refuses the record, whatever GitHub
// said of the issue's own repository: a linked repository may hold the commit and the record
// cannot tell, so stored, the result would sit at a commit no read showed any repository to
// hold, in the first row one GitHub proved acme/widgets does not hold. The record answers 500
// INTERNAL and stores nothing, and the caller records the result again. The table of the links
// is renamed out of the read's reach once the issue links acme/tools#7, so the record's read of
// them fails as a read of a row the database cannot read does, and no linked pull request is
// read from GitHub. Where GitHub answers for acme/widgets, a result at a commit it holds is still
// stored, since the links are read only where GitHub does not say the issue's own repository
// holds the commit: so nothing the record reads before the links fails on the renamed table.
func TestAFailedReadOfTheLinkedRepositoriesRefusesTheRecord(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	for _, row := range []struct {
		name            string
		failing         []string
		ownCommitStored bool
	}{
		{name: "GitHub proved the issue's own repository does not hold the commit", ownCommitStored: true},
		{name: "GitHub's read of the issue's own repository did not answer", failing: []string{"acme/widgets"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			linked := &apitest.LinkedGitHub{
				Held:    map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
				Pulls:   map[string]string{"acme/tools#7": "open"},
				Failing: row.failing,
			}
			handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
			issue := testserver.IssueInRepository(t, handler, "RELD", "acme/widgets", "A failed read of the links").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
			if _, err := database.Pool.Exec(context.Background(),
				`alter table issue_external_links rename to issue_external_links_unreadable`); err != nil {
				t.Fatalf("make the issue's links unreadable: %v", err)
			}
			eventsBefore := resultEventsOn(t, database, issue)
			stateReadsBefore, _ := linked.Counts("acme/tools")

			recorded := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", linkedCommit, nil))

			if code, _ := testserver.RefusalOf(t, recorded); recorded.Code != http.StatusInternalServerError || code != "INTERNAL" {
				t.Fatalf("status=%d body=%s, want 500 INTERNAL", recorded.Code, recorded.Body.String())
			}
			if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
				t.Errorf("the refused result appended %d result.recorded events, want none", stored)
			}
			if rows := apitest.ResultRowsOn(t, database, issue); rows != 0 {
				t.Errorf("the refused result left %d check_results rows, want none", rows)
			}
			if stateReads, _ := linked.Counts("acme/tools"); stateReads != stateReadsBefore {
				t.Errorf("the record read the state of acme/tools' linked pull request %d times, want never",
					stateReads-stateReadsBefore)
			}
			if !row.ownCommitStored {
				return
			}
			if atOwn := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)); atOwn.Code != http.StatusCreated {
				t.Fatalf("a result at a commit acme/widgets holds, with the links unreadable: status=%d body=%s, want 201",
					atOwn.Code, atOwn.Body.String())
			}
		})
	}
}

// A linked result's other_commit and unknown answers name the linked repository that decided
// them (commit_stands.repo), so a reader names acme/tools and not the issue's own repository,
// which has nothing to say about that commit; an answer about the issue's own repository names
// none. The `before_merge` result at a commit acme/tools holds that heads no pull request is at
// another commit of acme/tools while the App reads acme/tools, and unknown, since the App cannot
// read it, where GitHub hides acme/tools from it. The `after_merge` result at a commit of
// acme/tools its main does not carry walks acme/tools' main and is at another commit of it.
func TestALinkedResultsAnswerNamesItsRepository(t *testing.T) {
	t.Parallel()
	const (
		oldCommit = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"
		offBranch = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
		ownCommit = "9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c"
	)
	t.Run("the App reads the linked repository", func(t *testing.T) {
		t.Parallel()
		linked := &apitest.LinkedGitHub{
			Held: map[string][]string{
				"acme/widgets": {ownCommit},
				"acme/tools":   {oldCommit, offBranch, apitest.HeadCommit},
			},
			Pulls: map[string]string{"acme/tools#7": "merged"},
			Merged: map[string]apitest.LinkedMerge{"acme/tools#7": {Title: "The linked work", HeadRef: "work", HeadSHA: apitest.HeadCommit,
				Base: "main", MergeCommit: apitest.HeadCommit, MergedAt: "2026-11-20T12:00:00Z"}},
			Heads: map[string]int{},
		}
		handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
		issue := testserver.IssueInRepository(t, handler, "RELS", "acme/widgets", "Answers that name the linked repository").Key
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
		apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
		apitest.WriteKnownMergeOnBase(t, database, "acme/tools", 7, apitest.HeadCommit, "", "main", apitest.HeadCommit)

		atOld := testserver.RecordStored(t, handler, issue, "k1", oldCommit)
		own := testserver.RecordStored(t, handler, issue, "k1", ownCommit)
		afterMerge := testserver.RecordStored(t, handler, issue, "k2", offBranch)

		read := apitest.ReadResults(t, handler, issue)
		for _, answer := range []struct {
			check, id, what, stands, repo string
		}{
			{"k1", atOld.ID, "a before_merge result at a commit of acme/tools that heads no pull request", model.CommitOtherCommit, "acme/tools"},
			{"k1", own.ID, "a before_merge result at a commit of the issue's own repository that heads no pull request", model.CommitOtherCommit, ""},
			{"k2", afterMerge.ID, "an after_merge result at a commit of acme/tools its main does not carry", model.CommitOtherCommit, "acme/tools"},
		} {
			if stands := apitest.StandsAt(t, read, answer.check, answer.id, answer.what, answer.stands, false); stands.Repo != answer.repo {
				t.Errorf("%s stands %+v naming the repository %q, want %q", answer.what, stands, stands.Repo, answer.repo)
			}
		}
	})
	t.Run("GitHub hides the linked repository from the App", func(t *testing.T) {
		t.Parallel()
		linked := &apitest.LinkedGitHub{
			Held:   map[string][]string{"acme/tools": {oldCommit, apitest.HeadCommit}},
			Pulls:  map[string]string{"acme/tools#7": "open"},
			Heads:  map[string]int{},
			Hidden: []string{"acme/tools"},
		}
		handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
		issue := testserver.IssueInRepository(t, handler, "RELH", "acme/widgets", "An unknown answer that names the linked repository").Key
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
		apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
		apitest.WriteHead(t, database, "acme/tools", 7, apitest.HeadCommit, "open", "")

		atOld := testserver.RecordStored(t, handler, issue, "k1", oldCommit)

		stands := apitest.StandsAt(t, apitest.ReadResults(t, handler, issue), "k1", atOld.ID,
			"a before_merge result at a commit of a linked repository the App cannot read", model.CommitUnknown, false)
		if stands.Reason != model.ReasonRepositoryUnreadable || stands.Repo != "acme/tools" {
			t.Fatalf("that result stands %+v, want unknown for the reason %q naming acme/tools", stands, model.ReasonRepositoryUnreadable)
		}
	})
}

// A pull request row an earlier release stored under a name no repository GitHub could hold —
// `acme/..`, the name a repository rename stored before the routes held names to GitHub's rule
// gave its rows — is read for a check CI proves without any GitHub path built from that name: its
// halves would go into the paths as they are, and `..` asks about a path above the repository's,
// so the read splits the name with refs.SplitGitHubRepo first.
func TestACIReadOfAStoredHeadRowSendsGitHubNoNameItDoesNotAllow(t *testing.T) {
	t.Parallel()
	pemText := apitest.FixtureAppPEM(t)
	var mu sync.Mutex
	var above []string
	upstream := githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			if strings.Contains(r.URL.Path, "/../") || strings.HasSuffix(r.URL.Path, "/..") {
				mu.Lock()
				above = append(above, r.Method+" "+r.URL.Path)
				mu.Unlock()
			}
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
			case strings.HasSuffix(r.URL.Path, "/installation"):
				_, _ = fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
			case strings.HasSuffix(r.URL.Path, "/check-runs"):
				_, _ = fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
			case r.URL.Path == "/repos/acme/widgets":
				_, _ = fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main"}`)
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
			}
		},
	})
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: upstream,
		StagedCI:      true,
	})
	issue := testserver.IssueInRepository(t, handler, "RESCB", "acme/widgets", "A stored head row GitHub does not allow")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, database, "acme/..", 7, apitest.HeadCommit, "open", issue.Key)

	apitest.ReadResults(t, handler, issue.Key)

	mu.Lock()
	defer mu.Unlock()
	if len(above) != 0 {
		t.Fatalf("the results read sent GitHub %d requests whose path climbs above a repository: %v", len(above), above)
	}
}

func servedCheckMembers(t *testing.T, handler http.Handler, issue string) map[string]map[string]json.RawMessage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Checks []map[string]json.RawMessage `json:"checks"`
	}](t, response)
	checks := map[string]map[string]json.RawMessage{}
	for _, check := range read.Checks {
		var id string
		if err := json.Unmarshal(check["block_id"], &id); err != nil {
			t.Fatalf("read a check's block id from %s: %v", response.Body.String(), err)
		}
		checks[id] = check
	}
	return checks
}

func requireCheckMember(t *testing.T, checks map[string]map[string]json.RawMessage, blockID, name, want string) {
	t.Helper()
	check, ok := checks[blockID]
	if !ok {
		t.Fatalf("the results read serves no check %s", blockID)
	}
	held, present := check[name]
	switch {
	case want == "" && present:
		t.Errorf("check %s serves %s = %s, want the key left out", blockID, name, held)
	case want != "" && string(held) != want:
		t.Errorf("check %s serves %s = %s (present %t), want %s", blockID, name, held, present, want)
	}
}
