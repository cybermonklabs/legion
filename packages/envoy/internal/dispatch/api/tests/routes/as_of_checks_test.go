//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type pastChecks struct {
	issue, otherIssue, oldList, list string
	handler                          http.Handler
	moments                          []pastMoment
}

type pastMoment struct {
	name   string
	cut    asof.Cut
	checks int
	holds  []string
	not    []string
}

func newPastChecks(t *testing.T) pastChecks {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rig := &testserver.MarksRig{Handler: handler, Database: database}
	rig.Project(t, apitest.MarksProject, apitest.MarksOwnRepo)
	rig.FileIssue(t, apitest.MarksProject, 1)
	issue := apitest.CarryIssue
	owner := "/api/v1/issues/" + issue
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.TwoChecks)
	testserver.HoldRole(t, handler, issue, "tester", apitest.CarrySession)
	rig.WriteHead(t, apitest.MarksOwnRepo, 70, issue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	measure := func(verdict, run string) string {
		t.Helper()
		return apitest.RecordBranchResultAsPerson(t, handler, issue, "alice", apitest.ResultBody("k2", verdict, apitest.FormerA,
			map[string]any{"run": run, "run_branch": "main", "surface": "cli"})).ID
	}

	rig.CarrySourceResult(t, apitest.FormerA, "pass")
	earlier, wrong := measure("fail", "go test ./first"), measure("fail", "go test ./wrong")
	recorded := testserver.SettledResultsCut(t, database, served)

	rig.WriteHead(t, apitest.MarksOwnRepo, 70, issue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	apitest.RequireTaken(t, "carry the pass to the new head", apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/result-carries", map[string]any{
		"actor": map[string]string{"kind": "session", "id": apitest.CarrySession},
		"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
	}), http.StatusCreated)
	apitest.RequireTaken(t, "retract the wrong measurement", apitest.RetractAsPerson(t, handler, wrong, "It ran on the wrong host."), http.StatusCreated)
	carried := testserver.SettledResultsCut(t, database, served)

	later := measure("pass", "go test ./second")
	apitest.SeedExec(t, database, "let the later measurement replace the earlier one", `
		insert into check_result_supersessions (earlier_result_id, later_result_id, reason, recorded_by, earlier_context, later_context)
		values ($1, $2, 'The second measurement repeats the first.', '{"kind":"user","id":"bob"}',
			'{"branch":"main","environment":"one"}', '{"branch":"main","environment":"two"}')`, earlier, later)
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.TwoChecks+"\n"+apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "A third check."))
	replaced := testserver.SettledResultsCut(t, database, served)

	measure("fail", "go test ./afterwards")
	rig.FileIssue(t, apitest.MarksProject, 2)
	return pastChecks{
		issue: issue, otherIssue: apitest.MarksProject + "-2", oldList: owner + "/results", list: "/api/v2/issues/" + issue + "/checks", handler: handler,
		moments: []pastMoment{
			{name: "once the results are recorded", cut: recorded, checks: 2, holds: []string{earlier, wrong}, not: []string{`"carried_from"`, `"retracted"`, later}},
			{name: "once one is carried and one retracted", cut: carried, checks: 2, holds: []string{earlier, wrong, `"carried_from"`, `"retracted"`}, not: []string{later, `"supersession"`}},
			{name: "once one replaced another", cut: replaced, checks: 3, holds: []string{earlier, wrong, later, `"carried_from"`, `"retracted"`, `"supersession"`}, not: []string{"./afterwards"}},
		},
	}
}

func (p pastChecks) read(t *testing.T, target string, cut asof.Cut) (map[string]any, []string, *httptest.ResponseRecorder) {
	t.Helper()
	response := apitest.DispatchRequest(t, p.handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
	apitest.RequireTaken(t, "GET "+target+" at "+cut.String(), response, http.StatusOK)
	if at := response.Header().Get(contracts.DispatchAsOfHeader); at != cut.String() {
		t.Fatalf("GET %s answers %s %q, want %s", target, contracts.DispatchAsOfHeader, at, cut)
	}
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	absent := apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
	slices.Sort(absent)
	return answer, absent, response
}

func elements(answer map[string]any, member string) []any {
	list, _ := answer[member].([]any)
	return list
}

// TestTheChecksAtAPastTimeAreWhatTheReadOfTheResultsGives reads the checks of one issue at three past
// times at /api/v2/issues/{key}/checks and at /api/v1/issues/{key}/results, whole and in each form, and
// holds the two to the same checks, member by member, and to the same members left out.
func TestTheChecksAtAPastTimeAreWhatTheReadOfTheResultsGives(t *testing.T) {
	t.Parallel()
	past := newPastChecks(t)
	for _, moment := range past.moments {
		for _, form := range []string{"", "?results=standing", "?results=standing&comparisons=none", "?check=k1", "?check=k2", "?check=none-such"} {
			want, wantAbsent, old := past.read(t, past.oldList+form, moment.cut)
			got, absent, _ := past.read(t, past.list+form, moment.cut)
			if form == "" {
				if checks := len(elements(want, "checks")); checks != moment.checks {
					t.Fatalf("%s the old read gives %d checks, want %d: %s", moment.name, checks, moment.checks, old.Body)
				}
				for _, words := range moment.holds {
					if !strings.Contains(old.Body.String(), words) {
						t.Fatalf("%s the old read does not hold %s: %s", moment.name, words, old.Body)
					}
				}
				for _, words := range moment.not {
					if strings.Contains(old.Body.String(), words) {
						t.Fatalf("%s the old read holds %s of a later time: %s", moment.name, words, old.Body)
					}
				}
			}
			items, checks := elements(got, "items"), elements(want, "checks")
			if len(items) != len(checks) {
				t.Errorf("%s GET %s%s gives %d checks, want the %d of the old read", moment.name, past.list, form, len(items), len(checks))
				continue
			}
			for index := range checks {
				item, check := items[index].(map[string]any), checks[index].(map[string]any)
				for _, member := range slices.Sorted(keysOfEither(item, check)) {
					if !reflect.DeepEqual(item[member], check[member]) {
						t.Errorf("%s GET %s%s gives %v as %s of check %v, want %v", moment.name, past.list, form, item[member], member, check["block_id"], check[member])
					}
				}
			}
			if total := got["total"]; total != float64(len(checks)) || got["issue"] != want["issue"] || got["verification_artifact_id"] != want["verification_artifact_id"] {
				t.Errorf("%s GET %s%s counts %v checks of %v in %v, want %d of %v in %v", moment.name, past.list, form,
					total, got["issue"], got["verification_artifact_id"], len(checks), want["issue"], want["verification_artifact_id"])
			}
			for index, pointer := range wantAbsent {
				wantAbsent[index] = strings.Replace(pointer, "/checks/", "/items/", 1)
			}
			if !slices.Equal(absent, wantAbsent) || (len(absent) == 0) != (len(checks) == 0) {
				t.Errorf("%s GET %s%s leaves out %v, want %v", moment.name, past.list, form, absent, wantAbsent)
			}
		}
	}
}

func keysOfEither(one, other map[string]any) func(func(string) bool) {
	return func(yield func(string) bool) {
		for key := range one {
			if !yield(key) {
				return
			}
		}
		for key := range other {
			if _, both := one[key]; !both && !yield(key) {
				return
			}
		}
	}
}

// TestAPageOfTheChecksAtAPastTimeCountsTheChecksOfThatTime reads the checks one to a page at a past time:
// each page counts the checks of that time, and names as left out only members of the check that it gives.
func TestAPageOfTheChecksAtAPastTimeCountsTheChecksOfThatTime(t *testing.T) {
	t.Parallel()
	past := newPastChecks(t)
	for _, moment := range past.moments {
		whole, _, _ := past.read(t, past.list, moment.cut)
		for offset, check := range elements(whole, "items") {
			page, absent, _ := past.read(t, past.list+"?limit=1&offset="+strconv.Itoa(offset), moment.cut)
			if items := elements(page, "items"); len(items) != 1 || !reflect.DeepEqual(items[0], check) || page["total"] != float64(moment.checks) {
				t.Errorf("%s the page at %d gives %v of %v checks, want %v of %d", moment.name, offset, items, page["total"], check, moment.checks)
			}
			if len(absent) == 0 || !apitest.NamedAbsent(absent, "/items/0/sha256") {
				t.Errorf("%s the page at %d leaves out %v, want the digest of its check named", moment.name, offset, absent)
			}
			if proved := check.(map[string]any)["block_id"] == "k3"; apitest.NamedAbsent(absent, "/items/0/ci") != proved {
				t.Errorf("%s the page at %d leaves out %v, want what CI says named only for the check that CI proves", moment.name, offset, absent)
			}
			for _, pointer := range absent {
				if !strings.HasPrefix(pointer, "/items/0/") && !strings.HasPrefix(pointer, "/items/*/") {
					t.Errorf("%s the page at %d names %s, a member of no check that it gives", moment.name, offset, pointer)
				}
			}
		}
		beyond, absent, _ := past.read(t, past.list+"?limit=1&offset=9", moment.cut)
		if items := elements(beyond, "items"); len(items) != 0 || beyond["total"] != float64(moment.checks) || len(absent) != 0 {
			t.Errorf("%s the page past the last check gives %v of %v checks and leaves out %v, want none of %d and nothing", moment.name, items, beyond["total"], absent, moment.checks)
		}
	}
}

// TestTheChecksAtAPastTimeCompareWithNoNamedCommit asks for a commit beside a past time, and for an issue
// made after that time.
func TestTheChecksAtAPastTimeCompareWithNoNamedCommit(t *testing.T) {
	t.Parallel()
	past := newPastChecks(t)
	cut := past.moments[2].cut
	read := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, past.handler, http.MethodGet, target, nil, "alice")
	}
	for _, list := range []string{past.oldList, past.list} {
		apitest.RequireRefused(t, read(testserver.WithAsOf(t, list+"?at="+apitest.FormerA, cut)), http.StatusBadRequest, "AS_OF_NOT_SERVED")
		apitest.RequireRefused(t, read(list+"?as_of=yesterday"), http.StatusBadRequest, "INVALID_AS_OF")
	}
	later := "/api/v2/issues/" + past.otherIssue + "/checks"
	apitest.RequireTaken(t, "read the later issue at the present", read(later), http.StatusOK)
	apitest.RequireRefused(t, read(testserver.WithAsOf(t, later, cut)), http.StatusNotFound, "ISSUE_NOT_FOUND")
}
