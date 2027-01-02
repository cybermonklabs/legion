//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

const resultsListChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" + branchNewestChecks

// standingMembers are what a row of the list at the present has only with include=standing.
var standingMembers = []string{"commit_stands", "check_words_moved", "not_counted", "check_removed"}

// listMembers are what a row of the list says and a result at an older address does not.
var listMembers = []string{"superseded_by", "check_removed"}

type resultsList struct {
	Items []map[string]any `json:"items"`
	Total int              `json:"total"`
	Next  *string          `json:"next"`
}

func (l resultsList) ids() []string {
	ids := make([]string, len(l.Items))
	for index, item := range l.Items {
		ids[index], _ = item["id"].(string)
	}
	return ids
}

func (l resultsList) row(t *testing.T, id string) map[string]any {
	t.Helper()
	index := slices.Index(l.ids(), id)
	if index < 0 {
		t.Fatalf("the list %v has no result %s", l.ids(), id)
	}
	return l.Items[index]
}

func resultsListPath(issue string, parameters ...string) string {
	query := url.Values{"issue": {issue}}
	for index := 0; index < len(parameters); index += 2 {
		query.Add(parameters[index], parameters[index+1])
	}
	return "/api/v2/results?" + query.Encode()
}

func readResultsList(t *testing.T, response *httptest.ResponseRecorder) resultsList {
	t.Helper()
	return apitest.DecodeBody[resultsList](t, apitest.WantStatus(t, "list the results", response, http.StatusOK))
}

// holdResultsListToTheDocument holds an answer of the list to its schema in the API's description.
func holdResultsListToTheDocument(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	testserver.NewTourContract(t).Hold(t, core.ApiRouteForTest{Method: http.MethodGet, Pattern: "/api/v2/results"}, response)
}

func listResults(t *testing.T, handler http.Handler, issue string, parameters ...string) resultsList {
	t.Helper()
	return readResultsList(t, apitest.DispatchRequest(t, handler, http.MethodGet, resultsListPath(issue, parameters...), nil, "alice"))
}

// resultsOfChecks are the results that the issue's older address answers, by id.
func resultsOfChecks(t *testing.T, response *httptest.ResponseRecorder) map[string]map[string]any {
	t.Helper()
	apitest.RequireTaken(t, "read the results under their checks", response, http.StatusOK)
	results := map[string]map[string]any{}
	for _, check := range apitest.DecodeBody[struct {
		Items []struct {
			Results []map[string]any `json:"results"`
		} `json:"items"`
	}](t, response).Items {
		for _, result := range check.Results {
			results[result["id"].(string)] = result
		}
	}
	return results
}

func readResultsOfChecks(t *testing.T, handler http.Handler, issue, parameters string) map[string]map[string]any {
	t.Helper()
	return resultsOfChecks(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/checks?limit=200"+parameters, nil, "alice"))
}

func without(row map[string]any, members ...string) map[string]any {
	left := maps.Clone(row)
	for _, member := range members {
		delete(left, member)
	}
	return left
}

// requireSameResults holds each row of the list to the result that the older address answers, field by
// field.
func requireSameResults(t *testing.T, what string, listed resultsList, before map[string]map[string]any, leftOut ...string) {
	t.Helper()
	for _, row := range listed.Items {
		id, _ := row["id"].(string)
		if got, want := without(row, listMembers...), without(before[id], leftOut...); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: result %s reads\n\t%v\nwant what the address under the issue answers\n\t%v", what, id, got, want)
		}
	}
}

type resultsListRig struct {
	branchNewestRig
	passAtC, failAtC, atX, atY, atW, atHead, elsewhere, retracted string
}

// every are the rig's results, newest first.
func (r resultsListRig) every() []string {
	return []string{r.retracted, r.elsewhere, r.atHead, r.atW, r.atY, r.atX, r.failAtC, r.passAtC}
}

// newResultsListRig holds results at several commits of three checks: a pass that a later fail
// replaced, one that was taken back, one that GitHub cannot place, and one of a commit that is on no
// branch and no pull request.
func newResultsListRig(t *testing.T) resultsListRig {
	t.Helper()
	rig := resultsListRig{branchNewestRig: newBranchNewestRigOf(t, resultsListChecks, branchNewestC)}
	record := func(check, verdict, commit string) string {
		t.Helper()
		fields := map[string]any{"run_branch": "main", "observed": "The run of `" + check + "` ended."}
		if verdict == "fail" {
			fields["failed"] = 1
		}
		return apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob", apitest.ResultBody(check, verdict, commit, fields)).ID
	}
	rig.passAtC = record("c9", "pass", branchNewestC)
	rig.failAtC = record("c9", "fail", branchNewestC)
	annotateTestResult(t, rig.rig.Handler, rig.failAtC, rig.passAtC)
	rig.atX = record("c9", "pass", branchNewestX)
	rig.atY = record("d9", "fail", branchNewestY)
	rig.atW = record("c9", "pass", branchNewestW)
	rig.atHead = record("k1", "pass", branchNewestH)
	rig.elsewhere = record("k1", "pass", apitest.HeadCommit)
	rig.retracted = record("c9", "pass", branchNewestZ)
	retractListed(t, rig.rig.Handler, rig.retracted)
	return rig
}

func retractListed(t *testing.T, handler http.Handler, id string) {
	t.Helper()
	apitest.WantStatus(t, "take back "+id, apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/results/"+id+"/state",
		map[string]any{"state": "retracted", "reason": "The run read the wrong input."}, "alice"), http.StatusOK)
}

func TestTheResultsListAnswersEachStoredResultOnceNewestFirst(t *testing.T) {
	t.Parallel()
	rig := newResultsListRig(t)
	plain := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, resultsListPath(rig.issue), nil, "alice")
	holdResultsListToTheDocument(t, plain)
	listed := readResultsList(t, plain)
	if want := rig.every(); !slices.Equal(listed.ids(), want) || listed.Total != len(want) {
		t.Fatalf("the list answers %v of %d, want %v, newest first", listed.ids(), listed.Total, want)
	}
	requireSameResults(t, "the plain list", listed, readResultsOfChecks(t, rig.rig.Handler, rig.issue, ""), standingMembers...)

	replaced, later, retracted := listed.row(t, rig.passAtC), listed.row(t, rig.failAtC), listed.row(t, rig.retracted)
	if replaced["superseded_by"] != rig.failAtC || later["superseded_by"] != nil || retracted["superseded_by"] != nil {
		t.Errorf("superseded_by reads %v, %v and %v, want %s on the replaced result alone",
			replaced["superseded_by"], later["superseded_by"], retracted["superseded_by"], rig.failAtC)
	}
	if supersession, _ := later["supersession"].(map[string]any); supersession["supersedes"] != rig.passAtC || retracted["retracted"] == nil {
		t.Errorf("the later result says it replaced %v and the one taken back says %v, want %s and its retraction", supersession, retracted["retracted"], rig.passAtC)
	}
	if actor, _ := replaced["actor"].(map[string]any); actor["id"] != "bob" {
		t.Errorf("the result was recorded by %v, want bob", replaced["actor"])
	}

	for _, page := range []struct {
		parameters []string
		ids        []string
		total      int
	}{
		{[]string{"limit", "0"}, []string{}, 8},
		{[]string{"limit", "3"}, rig.every()[:3], 8},
		{[]string{"limit", "1", "check", "c9"}, []string{rig.retracted}, 5},
		{[]string{"limit", "0", "check", "c9"}, []string{}, 5},
		{[]string{"check", "k1"}, []string{rig.elsewhere, rig.atHead}, 2},
		{[]string{"commit", branchNewestC}, []string{rig.failAtC, rig.passAtC}, 2},
		{[]string{"commit", branchNewestC, "check", "k1"}, []string{}, 0},
		{[]string{"check", "no-such-check"}, []string{}, 0},
	} {
		if got := listResults(t, rig.rig.Handler, rig.issue, page.parameters...); !slices.Equal(got.ids(), page.ids) || got.Total != page.total {
			t.Errorf("%v answers %v of %d, want %v of %d", page.parameters, got.ids(), got.Total, page.ids, page.total)
		}
	}
}

func TestTheResultsListHoldsFiftyRowsWithoutALimitAndCountsThemAll(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "TEST", "acme/widgets", "An issue with many results").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", siblingChecks)
	first := testserver.RecordStored(t, handler, issue, "k1", apitest.HeadCommit).ID
	apitest.SeedExec(t, database, "store 52 more results of the check", `
		insert into check_results
		select (jsonb_populate_record(r, jsonb_build_object('id', gen_random_uuid(), 'event_seq', null,
			'recorded_at', now() + make_interval(secs => n)))).*
		from check_results r, generate_series(1, 52) n where r.id = $1`, first)
	for _, filter := range [][]string{nil, {"check", "k1"}, {"commit", apitest.HeadCommit}} {
		if got := listResults(t, handler, issue, filter...); len(got.Items) != 50 || got.Total != 53 || got.Next == nil || slices.Contains(got.ids(), first) {
			t.Errorf("%v: the list answers %d rows of %d and the next page %v, want the newest 50 of 53 and a next page", filter, len(got.Items), got.Total, got.Next)
		}
	}
	if all := listResults(t, handler, issue, "limit", "200"); len(all.Items) != 53 || all.ids()[52] != first || all.Next != nil {
		t.Errorf("limit=200 answers %d rows and the next page %v, want all 53 and no next page", len(all.Items), all.Next)
	}
}

func TestTheResultsListIsReadWholeByItsNextPages(t *testing.T) {
	t.Parallel()
	rig := newResultsListRig(t)
	walk := func() (ids []string) {
		t.Helper()
		target := resultsListPath(rig.issue, "limit", "3")
		for range 3 {
			page := readResultsList(t, apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, target, nil, "alice"))
			ids = append(ids, page.ids()...)
			if page.Total != len(rig.every()) {
				t.Errorf("%s counts %d results, want %d", target, page.Total, len(rig.every()))
			}
			if page.Next == nil {
				return ids
			}
			target = *page.Next
		}
		t.Errorf("after three pages of three rows the list still names a next page, %s", target)
		return ids
	}
	if got := walk(); !slices.Equal(got, rig.every()) {
		t.Errorf("the pages hold %v, want %v", got, rig.every())
	}
	apitest.SeedExec(t, rig.rig.Database, "give every result one time", `update check_results set recorded_at = '2026-12-01T09:00:00Z'`)
	byID := slices.Sorted(slices.Values(rig.every()))
	slices.Reverse(byID)
	if got := walk(); !slices.Equal(got, byID) {
		t.Errorf("the pages of results of one time hold %v, want them by id from the last, %v", got, byID)
	}
	apitest.SeedExec(t, rig.rig.Database, "take the time of storing from every result", `update check_results set recorded_at = null, created_at = '2026-12-01T09:00:00Z'`)
	if got := walk(); !slices.Equal(got, byID) {
		t.Errorf("the pages of results with no time of storing hold %v, want them by id from the last, %v", got, byID)
	}
}

func TestAResultThatReplacedAnotherAndWasTakenBackReplacesNothing(t *testing.T) {
	t.Parallel()
	rig := newResultsListRig(t)
	retractListed(t, rig.rig.Handler, rig.failAtC)
	listed := listResults(t, rig.rig.Handler, rig.issue, "commit", branchNewestC)
	if got := listed.row(t, rig.passAtC)["superseded_by"]; got != nil {
		t.Errorf("the earlier result says that %v replaced it, and that one was taken back", got)
	}
	if listed.row(t, rig.failAtC)["supersession"] == nil {
		t.Error("the result that was taken back does not say which one it replaced")
	}
}

// Each read stands on a rig of its own order: the list is asked first, so nothing that the older
// address stored helps it.
func TestTheResultsListGivesTheStandingThatTheIssuesAddressGives(t *testing.T) {
	t.Parallel()
	requireStanding := func(t *testing.T, handler http.Handler, issue string, verdicts int, pages ...[]string) {
		t.Helper()
		var listed []resultsList
		for _, page := range pages {
			listed = append(listed, listResults(t, handler, issue, append([]string{"include", "standing"}, page...)...))
		}
		before, answers := readResultsOfChecks(t, handler, issue, ""), map[string]bool{}
		for index, page := range pages {
			if len(listed[index].Items) == 0 {
				t.Errorf("%v answers no result", page)
			}
			requireSameResults(t, fmt.Sprintf("the page %v", page), listed[index], before)
			for _, row := range listed[index].Items {
				stands, _ := json.Marshal(row["commit_stands"])
				answers[string(stands)] = true
				if row["check_removed"] != false {
					t.Errorf("%v: result %v says check_removed %v, and its check stands in the document", page, row["id"], row["check_removed"])
				}
			}
		}
		if len(answers) < verdicts {
			t.Errorf("the pages hold %d different verdicts, want at least %d: %v", len(answers), verdicts, slices.Sorted(maps.Keys(answers)))
		}
	}
	t.Run("replaced, taken back and at several commits", func(t *testing.T) {
		t.Parallel()
		rig := newResultsListRig(t)
		requireStanding(t, rig.rig.Handler, rig.issue, 4,
			[]string{"limit", "1", "check", "d9"}, []string{"limit", "2", "check", "k1"}, []string{"commit", branchNewestC},
			[]string{"limit", "2", "check", "c9"}, []string{"check", "c9"}, []string{"limit", "3"}, nil)
		holdResultsListToTheDocument(t, apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet,
			resultsListPath(rig.issue, "include", "standing"), nil, "alice"))
	})
	t.Run("at a commit that the request names", func(t *testing.T) {
		t.Parallel()
		rig := newResultsListRig(t)
		for _, at := range []string{branchNewestC, branchNewestH, apitest.HeadCommit} {
			listed := listResults(t, rig.rig.Handler, rig.issue, "include", "standing", "at", at)
			requireSameResults(t, "the list at "+at, listed, readResultsOfChecks(t, rig.rig.Handler, rig.issue, "&at="+at))
			for _, row := range listed.Items {
				want := "other_commit"
				if row["commit_sha"] == at {
					want = "at_basis"
				}
				if stands, _ := row["commit_stands"].(map[string]any); stands["answer"] != want {
					t.Errorf("at %s the result of %v stands %v, want %s", at, row["commit_sha"], row["commit_stands"], want)
				}
			}
			one := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read one result at "+at, apitest.DispatchRequest(t, rig.rig.Handler,
				http.MethodGet, "/api/v2/results/"+rig.atHead+"?include=standing&at="+at, nil, "alice"), http.StatusOK))
			if want := listed.row(t, rig.atHead); !reflect.DeepEqual(one, want) {
				t.Errorf("at %s one result answers\n\t%v\nwant its row of the list\n\t%v", at, one, want)
			}
		}
	})
	t.Run("carried to a later head", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCarryRig(t, apitest.TwoChecks)
		rig.CarrySourceResult(t, apitest.FormerA, "pass")
		rig.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
		carried := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "carry the pass",
			apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+apitest.CarryIssue+"/result-carries", carryBody(apitest.FormerA, apitest.FormerB)),
			http.StatusCreated)).Result.ID
		requireStanding(t, rig.Handler, apitest.CarryIssue, 2, []string{"limit", "1"}, nil)
		if got := listResults(t, rig.Handler, apitest.CarryIssue).row(t, carried)["carried_from"]; got != apitest.FormerA {
			t.Errorf("the carried result says it comes from %v, want %s", got, apitest.FormerA)
		}
	})
	t.Run("under words that changed since", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
		issue := testserver.IssueInRepository(t, handler, "TEST", "acme/widgets", "Checks whose words change").Key
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", siblingChecks)
		apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue)
		for _, check := range []string{"k1", "k3"} {
			testserver.RecordStored(t, handler, issue, check, apitest.HeadCommit)
		}
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", siblingChecksReworded)
		requireStanding(t, handler, issue, 1, []string{"check", "k1"}, []string{"check", "k3"})
		if moved := listResults(t, handler, issue, "include", "standing", "check", "k1").Items[0]["check_words_moved"]; moved != true {
			t.Errorf("the result of the reworded check says check_words_moved %v, want true", moved)
		}
	})
}

// A result of a check of the branch takes its verdict from the results of other checks too: they name
// the commits whose pull requests Dispatch asks for.
func TestTheResultsListLeavesTheCurrencyToTheFirstVersion(t *testing.T) {
	t.Parallel()
	rig := newResultsListRig(t)
	holds := func(path string) bool {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, path, nil, "alice")
		return strings.Contains(apitest.WantStatus(t, path, answer, http.StatusOK).Body.String(), `"currency"`)
	}
	if first := "/api/v1/issues/" + rig.issue + "/results"; !holds(first) {
		t.Errorf("%s answers no currency, want it for the clients that still read it", first)
	}
	one := "/api/v2/results/" + rig.every()[0]
	for _, path := range []string{
		resultsListPath(rig.issue), resultsListPath(rig.issue, "include", "standing"), resultsListPath(rig.issue, "include", "standing", "at", branchNewestC),
		one, one + "?include=standing", one + "?include=standing&at=" + branchNewestC,
	} {
		if holds(path) {
			t.Errorf("%s answers a currency, want commit_stands and check_words_moved alone", path)
		}
	}
}

func TestTheStandingOfOneCheckCountsAReadThatFailedForAnother(t *testing.T) {
	t.Parallel()
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, apitest.FixtureAppPEM(t), "FDS", parityBeforeMergeCheck+"\n"+parityAfterMergeCheck)
		rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		const branchPass = "the branch check's pass before the missed merge"
		rig.Record(t, branchPass, "m1", "pass", secondUnheadedCommit)
		rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "diverged" })
		rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
		settleAndQuiesce(t, rig.stack.rig, rig.stack.documentClock)
		read := func(path string) *httptest.ResponseRecorder {
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer <- rig.stack.rig.Serve(rig.caller.Presenting(t, http.MethodGet, path, caller.token, nil))
			}()
			return testwait.Receive(t, "GET "+path, answer)
		}
		listed := readResultsList(t, read(resultsListPath(rig.issue, "include", "standing", "check", "m1")))
		stands, _ := listed.row(t, rig.ids[branchPass])["commit_stands"].(map[string]any)
		if stands["answer"] != "unknown" || stands["reason"] != "read_failed" {
			t.Errorf("the result stands as %v, want unknown for read_failed", stands)
		}
		requireSameResults(t, "the list of one check", listed, resultsOfChecks(t, read("/api/v2/issues/"+rig.issue+"/checks")))
	})
}

func TestTheResultsListComparesOnlyTheResultsOfItsPage(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	for _, commit := range []string{branchNewestX, branchNewestY, branchNewestZ} {
		rig.Record(t, "c9", "tester", "pass", commit)
	}
	asked := func() map[string]int {
		counts := map[string]int{}
		for _, commit := range []string{branchNewestX, branchNewestY, branchNewestZ} {
			counts[commit[:2]] = rig.rig.Github.ComparesOf("main", commit) + rig.rig.Github.ComparesOf(branchNewestC, commit)
		}
		return counts
	}
	if listResults(t, rig.rig.Handler, rig.issue); !maps.Equal(asked(), map[string]int{"7a": 0, "7b": 0, "7c": 0}) {
		t.Errorf("the plain list asked GitHub for %v, want nothing", asked())
	}
	listResults(t, rig.rig.Handler, rig.issue, "include", "standing", "limit", "1")
	if got := asked(); got["7a"] != 0 || got["7b"] != 0 || got["7c"] == 0 {
		t.Errorf("a page that holds the newest result alone asked GitHub for %v, want only its commit, 7c", got)
	}
}

func TestTheResultsListHoldsTheResultsOfACheckThatTheDocumentDropped(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "TEST", "acme/widgets", "A check that is taken out").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", siblingChecks)
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue)
	kept := testserver.RecordStored(t, handler, issue, "k1", apitest.HeadCommit).ID
	dropped := testserver.RecordStored(t, handler, issue, "k3", apitest.HeadCommit).ID
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)

	before := readResultsOfChecks(t, handler, issue, "")
	if len(before) != 1 || before[kept] == nil {
		t.Fatalf("the address under the issue answers %v, want the result of the check that is left, %s", before, kept)
	}
	if plain := listResults(t, handler, issue); !slices.Equal(plain.ids(), []string{dropped, kept}) || plain.Total != 2 || plain.Items[0]["check_removed"] != nil {
		t.Errorf("the plain list answers %v of %d, want both results and nothing of the document", plain.Items, plain.Total)
	}
	standing := listResults(t, handler, issue, "include", "standing")
	row := standing.row(t, dropped)
	if row["check_removed"] != true || row["commit_stands"] != nil || row["check_words_moved"] != nil || row["not_counted"] != nil {
		t.Errorf("the result of the dropped check reads %v, want check_removed and no verdict", row)
	}
	if row := standing.row(t, kept); row["check_removed"] != false || row["commit_stands"] == nil {
		t.Errorf("the result of the check that is left reads %v, want its verdict", row)
	}
}

func TestTheResultsListAnswersAPastTime(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRigOf(t, resultsListChecks, branchNewestC)
	first := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
		apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"})).ID
	second := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
		apitest.ResultBody("k1", "pass", branchNewestH, nil)).ID
	apitest.SeedExec(t, rig.rig.Database, "say that the second result's job did not run", `update check_results set ci_absent = true where id = $1::uuid`, second)
	cut := testserver.SettledResultsCut(t, rig.rig.Database, rig.rig.Served)
	third := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
		apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"run_branch": "main", "failed": 1})).ID
	annotateTestResult(t, rig.rig.Handler, third, first)
	retractListed(t, rig.rig.Handler, second)

	older := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet,
		testserver.WithAsOf(t, "/api/v1/issues/"+rig.issue+"/results", cut), nil, "alice")
	before := map[string]map[string]any{}
	for _, check := range apitest.DecodeBody[struct {
		Checks []struct {
			Results []map[string]any `json:"results"`
		} `json:"checks"`
	}](t, apitest.WantStatus(t, "read the results at the cut", older, http.StatusOK)).Checks {
		for _, result := range check.Results {
			before[result["id"].(string)] = result
		}
	}
	response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, testserver.WithAsOf(t, resultsListPath(rig.issue), cut), nil, "alice")
	holdResultsListToTheDocument(t, response)
	listed := readResultsList(t, response)
	if !slices.Equal(listed.ids(), []string{second, first}) || listed.Total != 2 {
		t.Errorf("the list at the cut answers %v of %d, want the two results recorded by then", listed.ids(), listed.Total)
	}
	requireSameResults(t, "the list at the cut", listed, before)
	row := listed.row(t, second)
	if row["not_counted"] == nil || listed.row(t, first)["not_counted"] != nil {
		t.Errorf("the list at the cut answers %v, want not_counted on %s alone, whose job did not run and which no role recorded", listed.Items, second)
	}
	one := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, testserver.WithAsOf(t, "/api/v2/results/"+second, cut), nil, "alice")
	if got := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read one result at the cut", one, http.StatusOK)); !reflect.DeepEqual(got, row) {
		t.Errorf("the result alone reads at the cut as\n\t%v\nwant its row of the list\n\t%v", got, row)
	}
	if named, absent := response.Header().Get(contracts.DispatchAsOfHeader), response.Header().Get(contracts.DispatchAsOfAbsentHeader); named != cut.String() || absent != "" {
		t.Errorf("the list answers the time %q and leaves out %q, want %s and nothing", named, absent, cut)
	}
	for _, row := range listed.Items {
		if row["retracted"] != nil || row["superseded_by"] != nil {
			t.Errorf("result %v says at the cut what was written later: %v", row["id"], row)
		}
	}
	newest := readResultsList(t, apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet,
		testserver.WithAsOf(t, resultsListPath(rig.issue, "limit", "1"), cut), nil, "alice"))
	if !slices.Equal(newest.ids(), []string{second}) || newest.Next == nil {
		t.Fatalf("a page of one row at the cut holds %v and the next page %v, want %s and a next page", newest.ids(), newest.Next, second)
	}
	if oldest := readResultsList(t, apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, *newest.Next, nil, "alice")); !slices.Equal(oldest.ids(), []string{first}) || oldest.Next != nil {
		t.Errorf("the page after it holds %v and the next page %v, want %s and no next page", oldest.ids(), oldest.Next, first)
	}
	standing := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet,
		testserver.WithAsOf(t, resultsListPath(rig.issue, "include", "standing"), cut), nil, "alice")
	if standing.Code != http.StatusBadRequest || apitest.ResponseCode(t, standing) != contracts.DispatchAsOfNotServed || !strings.Contains(standing.Body.String(), "include=standing: ") {
		t.Errorf("the standing at the cut answers %d %s, want 400 %s naming include=standing", standing.Code, standing.Body, contracts.DispatchAsOfNotServed)
	}
}

func TestTheResultsListRefusesWhatItCannotAnswer(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An issue with no Verification", "spec").Key
	if empty := listResults(t, handler, issue, "include", "standing"); len(empty.Items) != 0 || empty.Total != 0 || empty.Items == nil {
		t.Errorf("an issue with no Verification document answers %+v, want an empty list", empty)
	}
	for _, refused := range []struct {
		name, query, code string
		status            int
		says              string
	}{
		{"no key at all", "", "INVALID_INPUT", http.StatusBadRequest, "issue"},
		{"a commit without its issue", "commit=" + apitest.HeadCommit, "INVALID_INPUT", http.StatusBadRequest, "issue"},
		{"a project", "project=TEST", "QUERY_KEY_UNKNOWN", http.StatusBadRequest, "issue"},
		{"a project at a past time", "project=TEST&as_of=2026-12-01T00:00:00Z", "QUERY_KEY_UNKNOWN", http.StatusBadRequest, "issue"},
		{"a kind of check", "issue=" + issue + "&kind=check", "QUERY_KEY_UNKNOWN", http.StatusBadRequest, "kind"},
		{"a token of no list", "issue=" + issue + "&page_token=bad", "PAGE_TOKEN_INVALID", http.StatusBadRequest, "page_token"},
		{"a page past the largest", "issue=" + issue + "&limit=201", "INVALID_INPUT", http.StatusBadRequest, "limit"},
		{"an offset", "issue=" + issue + "&offset=1", "QUERY_KEY_UNKNOWN", http.StatusBadRequest, "offset"},
		{"an order", "issue=" + issue + "&sort=created_at", "QUERY_KEY_UNKNOWN", http.StatusBadRequest, "sort"},
		{"an include of another name", "issue=" + issue + "&include=checks", "INVALID_INPUT", http.StatusBadRequest, "include"},
		{"a blank check", "issue=" + issue + "&check=", "INVALID_INPUT", http.StatusBadRequest, "check"},
		{"a blank commit", "issue=" + issue + "&commit=", "INVALID_INPUT", http.StatusBadRequest, "commit"},
		{"a short commit", "issue=" + issue + "&commit=1111111", "INVALID_INPUT", http.StatusBadRequest, "commit"},
		{"a commit to compare with and no standing", "issue=" + issue + "&at=" + apitest.HeadCommit, "INVALID_INPUT", http.StatusBadRequest, "include=standing"},
		{"a short commit to compare with", "issue=" + issue + "&include=standing&at=1111111", "INVALID_INPUT", http.StatusBadRequest, "at must be"},
		{"two issues", "issue=" + issue + "&issue=TEST-2", "INVALID_INPUT", http.StatusBadRequest, "issue"},
		{"an issue that does not exist", "issue=TEST-999", "ISSUE_NOT_FOUND", http.StatusNotFound, "no issue TEST-999"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/results?"+refused.query, nil, "alice")
		if response.Code != refused.status || apitest.ResponseCode(t, response) != refused.code || !strings.Contains(response.Body.String(), refused.says) {
			t.Errorf("%s: status=%d body=%s, want %d %s naming %q", refused.name, response.Code, response.Body, refused.status, refused.code, refused.says)
		}
	}
}

// storedPlanFaults are two ways in which the plan $1 cannot be read, each with the refusal that says so.
var storedPlanFaults = []struct {
	name, statement string
	status          int
	code            string
}{
	{"a plan whose block points at nothing it may", `update artifact_versions set markdown = E':::plan_task{#default serves="bad"}\nReview the check.\n:::\n' where artifact_id = $1::uuid`, http.StatusConflict, "DOC_SCHEMA"},
	{"a version of the plan that is missing", `update workflow_nodes set attributes = jsonb_set(attributes, '{version}', '9') where kind = 'plan' and attributes->>'artifact_id' = $1`, http.StatusNotFound, "VERSION_NOT_FOUND"},
}

// writeReviewPlan gives the issue a plan whose one task is reviewed, and answers the id of its document.
func writeReviewPlan(t *testing.T, handler http.Handler, project, issue, login string) string {
	t.Helper()
	plan := apitest.DecodeBody[apitest.UploadedArtifact](t, apitest.WantStatus(t, "write the plan of "+issue,
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{
			"name": "plan.md", "content": ":::plan_task{#default steps=\"implementer reviewer acceptance:owner\"}\nReview the check.\n:::\n",
		}, login), http.StatusCreated)).Artifact.ID
	apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf(project), "generation": 1, "source": "owner", "artifact_id": plan, "version": 1,
		"tasks": []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}},
	})
	return plan
}

// The verdict of a reviewer's result of an absent job depends on the plan of the issue that recorded
// it. The refusal says what is wrong with the plan, and names neither the plan nor a word of it.
func TestTheStandingIsRefusedWhereAStoredPlanCannotBeRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "TEST", "acme/widgets", "A check that the reviewer runs").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue)
	plan := writeReviewPlan(t, handler, "TEST", issue, "alice")
	result := testserver.RecordStored(t, handler, issue, "k1", apitest.HeadCommit).ID
	apitest.SeedExec(t, database, "the reviewer's result of an absent job", `update check_results set ci_absent = true, role = 'reviewer'`)
	if row := listResults(t, handler, issue, "include", "standing").row(t, result); row["commit_stands"] == nil {
		t.Fatalf("with a plan that can be read the result reads %v, want its verdict", row)
	}
	for _, fault := range storedPlanFaults {
		apitest.SeedExec(t, database, fault.name, fault.statement, plan)
		if refusal := apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, resultsListPath(issue, "include", "standing"), nil, "alice"),
			fault.status, fault.code); strings.Contains(refusal.Error, plan) || strings.Contains(refusal.Error, "Review the check.") {
			t.Errorf("%s: the answer names the plan: %s", fault.name, refusal.Error)
		}
		if plain := listResults(t, handler, issue); !slices.Equal(plain.ids(), []string{result}) {
			t.Errorf("%s: the plain list answers %v, want %s", fault.name, plain.ids(), result)
		}
	}
}
