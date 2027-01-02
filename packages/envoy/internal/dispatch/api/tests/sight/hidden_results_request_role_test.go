//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const supersedeRoute = "PUT /api/v2/results/{id}/supersession"

func (results *hiddenResults) onRequests(t *testing.T, names ...string) http.Handler {
	t.Helper()
	return testserver.RoutesOnRequests(t, results.Rig.Database, results.Rig.Served, names...)
}

func (results *hiddenResults) hides(t *testing.T, what string, answer *httptest.ResponseRecorder, ids ...string) {
	t.Helper()
	for _, name := range append([]string{results.child, hiddenResultRun}, ids...) {
		if strings.Contains(answer.Body.String(), name) {
			t.Errorf("%s names %s, which the caller may not see: %s", what, name, answer.Body)
		}
	}
}

func TestAHiddenExplanationOfAResultRefusesAnotherOnARequestPool(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	results := newHiddenResults(t, options)
	github.Carry("main", apitest.FormerA)
	testserver.SetDefaultRepository(t, results.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	hidden := results.record(t, results.child, "both", shownResultRun)
	earlier := results.record(t, results.parent, "both", shownResultRun)
	later := results.record(t, results.parent, "both", shownResultRun)
	apitest.SeedSupersession(t, results.Rig.Database, later.ID, hidden.ID)
	handler := results.onRequests(t, supersedeRoute)
	for _, reviewer := range []string{apitest.SightControl, apitest.SightOutsider} {
		answer := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/results/"+later.ID+"/supersession",
			apitest.SupersessionBody(earlier.ID, "The second run repeats the check on a repaired gateway."), reviewer)
		if code := apitest.ResponseCode(t, answer); answer.Code != http.StatusConflict || code != "RESULT_SUPERSESSION_CONFLICT" {
			t.Errorf("%s explains a result that a hidden one explains: %d %s, want 409 RESULT_SUPERSESSION_CONFLICT", reviewer, answer.Code, answer.Body)
		}
		results.hides(t, reviewer+"'s refusal", answer, hidden.ID)
	}
	if kept := apitest.CountRows(t, results.Rig.Database, `select count(*) from check_result_supersessions
		where later_result_id = '`+later.ID+`' and earlier_result_id = '`+hidden.ID+`' and reason = 'The gateway was repaired.'`); kept != 1 {
		t.Errorf("the first explanation stands in %d rows, want its one, unchanged", kept)
	}
}

func TestTheRepeatOfASupersessionOnARequestPoolRefusesALostResult(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	results := newHiddenResults(t, options)
	github.Carry("main", apitest.FormerA)
	testserver.SetDefaultRepository(t, results.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	hidden := results.record(t, results.child, "both", shownResultRun)
	results.HiddenNoLonger(t)
	later := results.record(t, results.parent, "both", shownResultRun)
	key := uuid.NewString()
	explain := func(handler http.Handler, earlier, key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/results/"+later.ID+"/supersession",
			apitest.SupersessionBody(earlier, "The second run repeats the check on a repaired gateway."), apitest.SightOutsider, key)
	}
	apitest.RequireTaken(t, "explain the later result", explain(results.Rig.Handler, hidden.ID, key), http.StatusOK)
	apitest.SeedExec(t, results.Rig.Database, "make HIDDEN private again", `update projects set visibility = 'private' where key = $1`, apitest.SightHidden)
	handler := results.onRequests(t, supersedeRoute)
	repeat, missing := explain(handler, hidden.ID, key), explain(handler, uuid.NewString(), uuid.NewString())
	apitest.RequireRefusal(t, "the outsider names a result that nobody has", missing, "RESULT_SUPERSESSION_INPUT", "")
	if repeat.Code != missing.Code || repeat.Body.String() != missing.Body.String() {
		t.Errorf("the outsider repeats: %d %s, want the answer to a result that nobody has: %d %s", repeat.Code, repeat.Body, missing.Code, missing.Body)
	}
}

func TestAHiddenFailRefusesACarryOnARequestPool(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			ranges := apitest.NewCarryRanges(t)
			results := newHiddenResults(t, testserver.CarryServerOptions(t, ranges, nil))
			results.record(t, results.parent, "both", shownResultRun)
			failed := results.recordAt(t, results.child, "both", hiddenResultRun, apitest.FormerA, "fail")
			apitest.WriteHeadOf(t, results.Rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
			ranges.Confirm(t, results.Rig.Database, hiddenResultsRepo, 7, apitest.FormerA, apitest.FormerB)
			route := "POST /api/" + version + "/issues/{key}/result-carries"
			handler := results.onRequests(t, route, route+"/dry-run")
			carry := func(reader, path string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+results.parent+"/result-carries"+path,
					map[string]any{"check": "both", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "The push changes a comment alone."}, reader)
			}
			stored := func() int64 {
				return apitest.CountRows(t, results.Rig.Database, `select count(*) from check_results where carried_from is not null`)
			}
			for _, path := range []string{"/dry-run", ""} {
				member, outsider := carry(apitest.SightControl, path), carry(apitest.SightOutsider, path)
				if member.Code != http.StatusConflict || !strings.Contains(member.Body.String(), "pass_and_fail") {
					t.Fatalf("a member of HIDDEN carries a pass beside a fail (%q): %d %s, want 409 for a pass and a fail", path, member.Code, member.Body)
				}
				if outsider.Code != member.Code || outsider.Body.String() != member.Body.String() {
					t.Errorf("an outsider carries the same pass (%q): %d %s, want the member's answer %d %s", path, outsider.Code, outsider.Body, member.Code, member.Body)
				}
				results.hides(t, "the outsider's refusal", outsider, failed.ID)
			}
			if carried := stored(); carried != 0 {
				t.Errorf("the refused carries stored %d results, want none", carried)
			}
			apitest.RequireTaken(t, "retract the hidden fail", apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPost,
				"/api/v1/results/"+failed.ID+"/retract", map[string]any{"reason": "It ran on the wrong host."}, apitest.SightControl), http.StatusCreated)
			apitest.RequireTaken(t, "carry the pass once no fail stands", carry(apitest.SightOutsider, "/dry-run"), http.StatusOK)
		})
	}
}

func TestAnAttemptCountsTheHiddenAttemptsOfItsRequestOnARequestPool(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	attempt := apitest.ResultBody("dispatch://"+results.parent+"/artifact/verification-md#b-both", "fail", apitest.FormerA, map[string]any{"request_id": "step/run-1", "ran": false})
	apitest.RequireTaken(t, "record the first attempt on the hidden issue", apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPost,
		"/api/v1/issues/"+results.child+"/results", attempt, apitest.SightControl), http.StatusCreated)
	answer := apitest.DispatchRequest(t, results.onRequests(t, "POST /api/v1/issues/{key}/results"), http.MethodPost,
		"/api/v1/issues/"+results.parent+"/results", attempt, apitest.SightOutsider)
	apitest.RequireTaken(t, "record another attempt as an outsider", answer, http.StatusCreated)
	if id, want := apitest.DecodeBody[apitest.RecordedResult](t, answer).Result.AttemptID, "step/run-1/"+results.parent+"/both/2"; id != want {
		t.Errorf("the attempt after a hidden one is %q, want %q", id, want)
	}
}

func TestAReadOfChecksOnARequestPoolAnswersAsOnTheSystemPool(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	for _, check := range []string{"both", "conflict"} {
		results.record(t, results.parent, check, shownResultRun)
	}
	failed := results.recordAt(t, results.child, "both", hiddenResultRun, apitest.FormerA, "fail")
	retracted := results.recordAt(t, results.child, "conflict", hiddenResultRun, apitest.FormerA, "fail")
	apitest.RequireTaken(t, "retract one hidden fail", apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPost,
		"/api/v1/results/"+retracted.ID+"/retract", map[string]any{"reason": "It ran on the wrong host."}, apitest.SightControl), http.StatusCreated)
	handler := results.onRequests(t, "GET /api/v1/issues/{key}/results", "GET /api/v2/issues/{key}/checks", "GET /api/v2/issues/{key}/close")
	for _, path := range []string{
		"/api/v1/issues/" + results.parent + "/results", "/api/v1/issues/" + results.parent + "/results?results=standing",
		"/api/v2/issues/" + results.parent + "/checks",
	} {
		for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
			want := apitest.DispatchRequest(t, results.Rig.Handler, http.MethodGet, path, nil, reader)
			apitest.RequireTaken(t, reader+" reads "+path, want, http.StatusOK)
			got := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, reader)
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("GET %s as %s on the request pool: %d %s, want the system pool's %d %s", path, reader, got.Code, got.Body, want.Code, want.Body)
			}
			if reader == apitest.SightOutsider {
				results.hides(t, "the outsider's GET "+path, got, failed.ID, retracted.ID)
			}
		}
	}
	for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+results.parent+"/close", nil, reader)
		apitest.RequireTaken(t, reader+" reads what holds the close", answer, http.StatusOK)
		held := apitest.DecodeBody[struct {
			Blockers []struct {
				Rule string   `json:"rule"`
				Keys []string `json:"keys"`
			} `json:"blockers"`
		}](t, answer)
		var checks []string
		for _, blocker := range held.Blockers {
			if strings.HasPrefix(blocker.Rule, "CLOSE_CHECK_") {
				checks = append(checks, blocker.Keys...)
			}
		}
		if want := []string{"both", "hidden", "role", "trunk", "hidden-trunk"}; !slices.Equal(checks, want) {
			t.Errorf("the checks %v hold the close as %s reads it, want %v: a hidden fail stands beside the pass of the first", checks, reader, want)
		}
	}
	seen, _ := results.checks(t, "/api/v2/issues/"+results.parent+"/checks", apitest.SightOutsider)
	if both, conflict := seen["both"].PassStands.Answer, seen["conflict"].PassStands.Answer; both != model.PassStandsUnknown || conflict != model.PassStandsYes {
		t.Errorf("beside a hidden fail the pass stands %q, and beside a retracted one %q, want unknown and yes", both, conflict)
	}
}
