//go:build testhooks

package sight_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	hiddenResultsRepo = "acme/widgets"
	hiddenResultRun   = "bash hidden-child-run.sh"
	shownResultRun    = "bash shown-parent-run.sh"
)

type hiddenResults struct {
	*routedrives.SightFixture
	parent, child string
	agent         *testserver.BrokerCaller
}

func newHiddenResults(t *testing.T, options testserver.TestServerOptions) *hiddenResults {
	t.Helper()
	results := &hiddenResults{agent: testserver.NewBrokerCaller(t)}
	options.TestHooks = true
	rig := testserver.NewBrokerTokenRigOn(t, options)
	results.SightFixture = routedrives.SightFixtureOn(t, rig, func(*routedrives.SightFixture) {
		file := func(project, title, parent string) string {
			body := map[string]any{"project": project, "title": title, "spec": "The spec of " + title + ".\n", "force": true}
			if parent != "" {
				body["parent"] = parent
			}
			return apitest.CreatedIssue(t, title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
		}
		results.parent = file(apitest.SightSeen, "Holds the checks", "")
		results.child = file(apitest.SightHidden, "Runs the checks", results.parent)
		results.upload(t, rig.Handler)
	})
	apitest.WriteHeadOf(t, rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PrEventOf("opened", apitest.FormerA, 0))
	return results
}

func (results *hiddenResults) upload(t *testing.T, handler http.Handler, more ...string) {
	t.Helper()
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+results.parent, "verification.md",
		apitest.CheckStatesBlock("both", "", "Both issues run this one.")+apitest.CheckStatesBlock("hidden", "", "The child alone runs this one.")+
			apitest.CheckStatesBlock("role", "", "The child's tester runs this one.")+
			apitest.CheckStatesBlock("conflict", "", "The parent passes this one and the child fails it.")+
			apitest.CheckStatesBlock("trunk", `when="default_branch"`, "Both issues run this one on the trunk.")+
			apitest.CheckStatesBlock("hidden-trunk", `when="default_branch"`, "The child alone runs this one on the trunk.")+strings.Join(more, ""))
}

func (results *hiddenResults) record(t *testing.T, issue, check, run string) displaymodel.CheckResult {
	t.Helper()
	return results.recordAt(t, issue, check, run, apitest.FormerA, "pass")
}

func (results *hiddenResults) recordAt(t *testing.T, issue, check, run, commit, verdict string) displaymodel.CheckResult {
	t.Helper()
	return apitest.RecordBranchResultAsPerson(t, results.Rig.Handler, issue, "alice", apitest.ResultBody(
		"dispatch://"+results.parent+"/artifact/verification-md#b-"+check, verdict, commit, map[string]any{"run": run, "run_branch": "main", "surface": "cli"}))
}

const agentNamingSeen = "a member's agent whose token names SEEN alone"

func (results *hiddenResults) asAgent(t *testing.T, method, path string, body any, person, project string) *httptest.ResponseRecorder {
	t.Helper()
	token := "the agent of " + person + " in " + project
	answer := apitest.LiveNamedToken(results.agent.Jkt)
	answer.Person, answer.Projects = person, []string{project}
	results.Rig.Broker.Says(token, answer)
	return results.Rig.Serve(results.agent.Presenting(t, method, path, token, body))
}

func (results *hiddenResults) checks(t *testing.T, path, reader string) (map[string]displaymodel.CheckBlock, string) {
	t.Helper()
	var response *httptest.ResponseRecorder
	if reader == agentNamingSeen {
		response = results.asAgent(t, http.MethodGet, path, nil, apitest.SightControl, apitest.SightSeen)
	} else {
		response = apitest.DispatchRequest(t, results.Rig.Handler, http.MethodGet, path, nil, reader)
	}
	apitest.RequireTaken(t, "read "+path+" as "+reader, response, http.StatusOK)
	body := apitest.DecodeBody[struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
		Items  []displaymodel.CheckBlock `json:"items"`
	}](t, response)
	checks := map[string]displaymodel.CheckBlock{}
	for _, check := range append(body.Checks, body.Items...) {
		checks[check.BlockID] = check
	}
	return checks, response.Body.String()
}

func resultIDs(check displaymodel.CheckBlock) []string {
	ids := []string{}
	for _, result := range check.Results {
		ids = append(ids, result.ID)
	}
	return ids
}

func TestTheResultsOfAHiddenIssueAreReadByItsReadersAlone(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	shown := results.record(t, results.parent, "both", shownResultRun)
	hidden := results.record(t, results.child, "both", hiddenResultRun)
	alone := results.record(t, results.child, "hidden", hiddenResultRun)
	apitest.SeedSupersession(t, results.Rig.Database, shown.ID, hidden.ID)
	past := "as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	list := "/api/v1/issues/" + results.parent + "/results"
	for _, read := range []struct {
		path                 string
		standingOnly, atPast bool
	}{
		{path: list},
		{path: list + "?results=standing", standingOnly: true},
		{path: list + "?" + past, atPast: true},
		{path: list + "?results=standing&" + past, standingOnly: true, atPast: true},
		{path: list + "?check=both&at=" + apitest.FormerA},
		{path: "/api/v2/issues/" + results.parent + "/checks"},
	} {
		path := read.path
		every, _ := results.checks(t, path, apitest.SightControl)
		if both := resultIDs(every["both"]); !slices.Contains(both, hidden.ID) || !read.standingOnly && !slices.Contains(both, shown.ID) {
			t.Fatalf("GET %s answers a member of HIDDEN the results %v, want %s, and %s where every result is asked for", path, both, hidden.ID, shown.ID)
		}
		if only, asked := every["hidden"]; asked && !slices.Contains(resultIDs(only), alone.ID) {
			t.Fatalf("GET %s answers a member of HIDDEN the results %v of the child's own check, want %s", path, resultIDs(only), alone.ID)
		}
		for _, reader := range []string{apitest.SightOutsider, agentNamingSeen} {
			seen, body := results.checks(t, path, reader)
			for _, kept := range []string{results.child, hidden.ID, alone.ID, hiddenResultRun} {
				if strings.Contains(body, kept) {
					t.Errorf("GET %s names %s of HIDDEN to %s: %.1500s", path, kept, reader, body)
				}
			}
			if ids := resultIDs(seen["both"]); !slices.Equal(ids, []string{shown.ID}) {
				t.Errorf("GET %s answers %s the results %v, want %s alone", path, reader, ids, shown.ID)
			}
			for _, block := range []string{"both", "hidden"} {
				check, asked := seen[block]
				if !asked || read.atPast {
					continue
				}
				whole, evidence := every[block], []string{}
				if block == "both" {
					evidence = []string{shown.ID}
				}
				named := []string{}
				for _, subject := range append(check.PassStands.Subjects, model.PassStandsSubject{NoRole: check.PassStands.NoRole, Results: check.PassStands.Results}) {
					named = append(named, subject.Results...)
					if subject.NoRole != (block == "both") {
						t.Errorf("GET %s answers %s that a person's pass stands for %s: %t, want it from the results shown alone: %+v", path, reader, block, subject.NoRole, check.PassStands)
					}
				}
				if slices.Sort(named); !slices.Equal(slices.Compact(named), evidence) || (check.PassStands.Commit != "") != (len(check.PassStands.Results) != 0) {
					t.Errorf("GET %s answers %s the evidence %v of %s, want %v and a commit beside a named result alone: %+v", path, reader, named, block, evidence, check.PassStands)
				}
				if check.PassStands.Answer != whole.PassStands.Answer || check.PassStands.Answer != model.PassStandsYes {
					t.Errorf("GET %s answers %s that %s stands %q, a member %q, want yes for both", path, reader, block, check.PassStands.Answer, whole.PassStands.Answer)
				}
				if check.ResultCount != nil && *check.ResultCount != len(check.Results) {
					t.Errorf("GET %s counts %d results of %s to %s and shows %d", path, *check.ResultCount, block, reader, len(check.Results))
				}
			}
		}
	}
}

// TestTheChecksAtAPastTimeFollowTheIssue reads the checks of an issue at a past time at
// /api/v2/issues/{key}/checks as each of three callers, and holds each answer, with the members it names as
// left out, to what /api/v1/issues/{key}/results gives the same caller at that time.
func TestTheChecksAtAPastTimeFollowTheIssue(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	shown := results.record(t, results.parent, "both", shownResultRun)
	hidden := results.record(t, results.child, "both", hiddenResultRun)
	alone := results.record(t, results.child, "hidden", hiddenResultRun)
	apitest.SeedSupersession(t, results.Rig.Database, shown.ID, hidden.ID)
	past := "as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	read := func(path, reader string) *httptest.ResponseRecorder {
		t.Helper()
		if reader == agentNamingSeen {
			return results.asAgent(t, http.MethodGet, path, nil, apitest.SightControl, apitest.SightSeen)
		}
		return apitest.DispatchRequest(t, results.Rig.Handler, http.MethodGet, path, nil, reader)
	}
	for _, query := range []string{"?" + past, "?results=standing&" + past, "?check=both&" + past} {
		path := "/api/v2/issues/" + results.parent + "/checks" + query
		for _, reader := range []string{apitest.SightControl, apitest.SightOutsider, agentNamingSeen} {
			got, want := read(path, reader), read("/api/v1/issues/"+results.parent+"/results"+query, reader)
			apitest.RequireTaken(t, "GET "+path+" as "+reader, got, http.StatusOK)
			apitest.RequireTaken(t, "GET the results"+query+" as "+reader, want, http.StatusOK)
			items := apitest.DecodeBody[struct{ Items []any }](t, got).Items
			if checks := apitest.DecodeBody[struct{ Checks []any }](t, want).Checks; len(items) == 0 || !reflect.DeepEqual(items, checks) {
				t.Errorf("GET %s answers %s the checks %v, want %v", path, reader, items, checks)
			}
			absent := got.Header().Get(contracts.DispatchAsOfAbsentHeader)
			if named := strings.ReplaceAll(want.Header().Get(contracts.DispatchAsOfAbsentHeader), "/checks/", "/items/"); absent == "" || absent != named {
				t.Errorf("GET %s names %q as left out to %s, want %q", path, absent, reader, named)
			}
			for _, kept := range []string{results.child, hidden.ID, hiddenResultRun} {
				if held := strings.Contains(got.Body.String(), kept); held != (reader == apitest.SightControl) {
					t.Errorf("GET %s names %s to %s: %t", path, kept, reader, held)
				}
			}
			if !strings.Contains(query, "check=both") && strings.Contains(got.Body.String(), alone.ID) != (reader == apitest.SightControl) {
				t.Errorf("GET %s names %s to %s: %t", path, alone.ID, reader, reader != apitest.SightControl)
			}
		}
	}
	project, _, _ := strings.Cut(results.child, "-")
	missing := project + "-999"
	for _, query := range []string{"", "?" + past} {
		apitest.RequireTaken(t, "read the checks"+query+" of the other issue", read("/api/v2/issues/"+results.child+"/checks"+query, apitest.SightControl), http.StatusOK)
		for _, reader := range []string{apitest.SightOutsider, agentNamingSeen} {
			of, none := read("/api/v2/issues/"+results.child+"/checks"+query, reader), read("/api/v2/issues/"+missing+"/checks"+query, reader)
			apitest.RequireRefused(t, of, http.StatusNotFound, "ISSUE_NOT_FOUND")
			if want := strings.ReplaceAll(none.Body.String(), missing, results.child); none.Code != of.Code || of.Body.String() != want {
				t.Errorf("GET the checks%s of %s answers %s: %s, want %d %s", query, results.child, reader, of.Body, none.Code, want)
			}
		}
	}
}

func TestAHiddenPassGivesItsAnswerAndNoEvidence(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	results := newHiddenResults(t, options)
	github.Carry("main", apitest.FormerA, apitest.FormerB)
	testserver.SetDefaultRepository(t, results.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	results.record(t, results.parent, "both", shownResultRun)
	shown := results.record(t, results.parent, "trunk", shownResultRun)
	apitest.WriteHeadOf(t, results.Rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	hidden := map[string]string{}
	for _, check := range []string{"both", "trunk", "hidden-trunk"} {
		hidden[check] = results.recordAt(t, results.child, check, hiddenResultRun, apitest.FormerB, "pass").ID
	}
	byRole := results.recordAt(t, results.child, "role", hiddenResultRun, apitest.FormerB, "pass").ID
	apitest.SeedExec(t, results.Rig.Database, "give the hidden pass to the child's tester", `update check_results set role = 'tester' where id = $1`, byRole)
	passed := results.recordAt(t, results.parent, "conflict", shownResultRun, apitest.FormerB, "pass").ID
	failed := results.recordAt(t, results.child, "conflict", hiddenResultRun, apitest.FormerB, "fail").ID
	path := "/api/v2/issues/" + results.parent + "/checks"
	every, _ := results.checks(t, path, apitest.SightControl)
	for check, id := range hidden {
		stands := every[check].PassStands
		named := slices.Clone(stands.Results)
		for _, subject := range stands.Subjects {
			named = append(named, subject.Results...)
		}
		if stands.Answer != model.PassStandsYes || !stands.NoRole || !slices.Contains(named, id) || check != "both" && stands.Commit != apitest.FormerB {
			t.Fatalf("a member of HIDDEN reads %+v for %s, want its pass by %s", stands, check, id)
		}
	}
	subjectOf := func(check displaymodel.CheckBlock) model.PassStandsSubject {
		if len(check.PassStands.Subjects) != 1 {
			t.Fatalf("%s stands by %+v, want one head", check.BlockID, check.PassStands)
		}
		return check.PassStands.Subjects[0]
	}
	if role, conflict := subjectOf(every["role"]), subjectOf(every["conflict"]); !slices.Equal(role.Roles, []string{"tester"}) || !slices.Equal(role.Results, []string{byRole}) ||
		conflict.Answer != model.PassStandsUnknown || conflict.Reason != model.PassStandsReasonPassAndFail || !slices.Contains(conflict.Results, passed) || !slices.Contains(conflict.Results, failed) {
		t.Fatalf("a member of HIDDEN reads %+v for role and %+v for conflict, want the tester's pass, and unknown by %s and %s", role, conflict, passed, failed)
	}
	for _, reader := range []string{apitest.SightOutsider, agentNamingSeen} {
		seen, body := results.checks(t, path, reader)
		for _, id := range append(slices.Collect(maps.Values(hidden)), byRole, failed) {
			if strings.Contains(body, id) {
				t.Errorf("GET %s names the hidden result %s to %s", path, id, reader)
			}
		}
		if conflict := subjectOf(seen["conflict"]); seen["conflict"].PassStands.Answer != model.PassStandsUnknown || conflict.Answer != model.PassStandsUnknown ||
			conflict.Reason != model.PassStandsReasonPassAndFail || !slices.Equal(conflict.Results, []string{passed}) {
			t.Errorf("%s reads that conflict stands by %+v, want unknown, for a pass and a fail, by %s alone", reader, conflict, passed)
		}
		if role := subjectOf(seen["role"]); role.Answer != model.PassStandsYes || len(role.Roles) != 0 || len(role.Results) != 0 {
			t.Errorf("%s reads that role stands by %+v, want yes and no evidence", reader, role)
		}
		for check, want := range map[string]displaymodel.CheckPassStands{
			"both": {}, "role": {}, "hidden-trunk": {}, "trunk": {NoRole: true, Results: []string{shown.ID}, Commit: apitest.FormerA},
		} {
			got := seen[check].PassStands
			evidence := displaymodel.CheckPassStands{Roles: got.Roles, NoRole: got.NoRole, Results: got.Results, Commit: got.Commit}
			if got.Answer != model.PassStandsYes || len(got.Roles) != 0 || got.NoRole != want.NoRole || got.Commit != want.Commit || !slices.Equal(got.Results, want.Results) {
				t.Errorf("%s reads that %s stands %q by %+v, want yes by %+v", reader, check, got.Answer, evidence, want)
			}
			for _, subject := range got.Subjects {
				if subject.Answer != model.PassStandsYes || len(subject.Roles) != 0 || subject.NoRole || len(subject.Results) != 0 {
					t.Errorf("%s reads that %s stands at %s by %+v, want yes and no evidence", reader, check, subject.Basis.Commit, subject)
				}
			}
		}
	}
}

func TestTheFormsOfACheckHoldTheResultsOfTheirReadersListAlone(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	results := newHiddenResults(t, options)
	github.Carry("main", apitest.FormerA, apitest.FormerB)
	testserver.SetDefaultRepository(t, results.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	earlier := results.recordAt(t, results.child, "both", hiddenResultRun, apitest.FormerB, "fail")
	later := results.recordAt(t, results.parent, "both", shownResultRun, apitest.FormerA, "pass")
	apitest.SeedSupersession(t, results.Rig.Database, later.ID, earlier.ID)
	shown := results.recordAt(t, results.parent, "trunk", shownResultRun, apitest.FormerA, "pass")
	stray := results.recordAt(t, results.parent, "trunk", shownResultRun, strings.Repeat("9", 40), "fail")
	apitest.WriteHeadOf(t, results.Rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	results.recordAt(t, results.parent, "conflict", shownResultRun, apitest.FormerB, "pass")
	hidden := []string{earlier.ID}
	for check, verdict := range map[string]string{"hidden": "pass", "role": "pass", "conflict": "fail", "trunk": "pass", "hidden-trunk": "pass"} {
		hidden = append(hidden, results.recordAt(t, results.child, check, hiddenResultRun, apitest.FormerB, verdict).ID)
	}
	results.upload(t, results.Rig.Handler, apitest.CheckStatesBlock("by-hand", apitest.CiCheckOrdinary+` ci_check="go-test"`, "The child alone runs what a CI job proves."),
		apitest.CheckStatesBlock("live", `when="after_merge" subject="production" program="gateway"`, "The parent passes this one on the server and the child fails it."))
	testserver.AwaitSettledDocuments(t, results.Rig.Database)
	byHand := results.recordAt(t, results.child, "hidden", hiddenResultRun, strings.Repeat("9", 40), "pass").ID
	apitest.SeedExec(t, results.Rig.Database, "make it a result of the check that a CI job proves", `
		update check_results set (check_block_id, check_version, check_sha256) = (select block_id, version, text_sha256 from document_block_history
			where artifact_id = check_artifact_id and block_id = 'by-hand' order by version desc limit 1) where id = $1::uuid`, byHand)
	hidden = append(hidden, byHand)
	now := time.Now().UTC()
	for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
		for _, read := range []testserver.CheckLinesRead{{}, {At: apitest.FormerB}, {At: apitest.FormerA}, {AsOf: &now}} {
			read.Handler, read.Served, read.Issue, read.Login = results.Rig.Handler, results.Rig.Served, results.parent, reader
			lines, heads := testserver.CheckFormsBesideToday(t, read)
			body, err := json.Marshal([]any{lines, heads})
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range hidden {
				if named := strings.Contains(string(body), id); named && reader == apitest.SightOutsider {
					t.Errorf("a form names %s, which is not in the list of %s (%+v)", id, reader, read)
				}
			}
			if read.At == "" && read.AsOf == nil && reader == apitest.SightOutsider &&
				(lines["trunk"].PassStands.Answer != model.PassStandsYes || !slices.Equal(testserver.DecidingIDs(lines["trunk"]), []string{stray.ID, shown.ID}) || lines["hidden"].ResultCount != 0) {
				t.Errorf("%s reads the lines %s, want trunk by %s below the newer %s, and no result counted for hidden", reader, body, shown.ID, stray.ID)
			}
		}
	}
	apitest.WriteKnownMergeOnBase(t, results.Rig.Database, hiddenResultsRepo, 8, strings.Repeat("8", 40), results.parent, "main", apitest.FormerA)
	github.Hold(apitest.FormerA, apitest.FormerB)
	apitest.PostDeploy(t, results.Rig.Handler, apitest.DeployBody("gateway", apitest.FormerB), http.StatusCreated)
	results.recordAt(t, results.parent, "live", shownResultRun, apitest.FormerB, "pass")
	results.recordAt(t, results.child, "live", hiddenResultRun, apitest.FormerB, "fail")
	for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
		lines, _ := testserver.CheckFormsBesideToday(t, testserver.CheckLinesRead{Handler: results.Rig.Handler, Served: results.Rig.Served, Issue: results.parent, Login: reader})
		if stands := lines["live"].PassStands; stands.Answer != model.PassStandsNo || stands.Reason != "fail" {
			t.Errorf("%s reads that live stands %+v, want no by the child's fail", reader, stands)
		}
	}
}

func TestTheAnswerOfARetractionNamesNoHiddenEarlierResult(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	hidden := results.record(t, results.child, "both", hiddenResultRun)
	for reader, names := range map[string]bool{apitest.SightControl: true, apitest.SightOutsider: false} {
		shown := results.record(t, results.parent, "both", shownResultRun)
		apitest.SeedSupersession(t, results.Rig.Database, shown.ID, hidden.ID)
		answer := apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPut, "/api/v2/results/"+shown.ID+"/state",
			map[string]any{"state": "retracted", "reason": "It ran on the wrong host."}, reader)
		apitest.RequireTaken(t, "retract the shown result as "+reader, answer, http.StatusOK)
		for _, said := range []string{hidden.ID, "The gateway was repaired.", "supersession"} {
			if strings.Contains(answer.Body.String(), said) != names {
				t.Errorf("the retraction by %s names %q: %t, want %t: %s", reader, said, !names, names, answer.Body)
			}
		}
	}
}

func TestTheRepeatOfARetractionNamesNoEarlierResultThatItsCallerLost(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	hidden := results.record(t, results.child, "both", hiddenResultRun)
	results.HiddenNoLonger(t)
	retract := map[string]func() *httptest.ResponseRecorder{}
	first := map[string]string{}
	for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
		shown, key := results.record(t, results.parent, "both", shownResultRun), uuid.NewString()
		apitest.SeedSupersession(t, results.Rig.Database, shown.ID, hidden.ID)
		retract[reader] = func() *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, results.Rig.Handler, http.MethodPut, "/api/v2/results/"+shown.ID+"/state",
				map[string]any{"state": "retracted", "reason": "It ran on the wrong host."}, reader, key)
		}
		answer := retract[reader]()
		apitest.RequireTaken(t, "retract the shown result as "+reader, answer, http.StatusOK)
		if first[reader] = answer.Body.String(); !strings.Contains(first[reader], hidden.ID) {
			t.Fatalf("while HIDDEN is public, the retraction by %s answers %s, want it to name %s", reader, first[reader], hidden.ID)
		}
	}
	apitest.SeedExec(t, results.Rig.Database, "make HIDDEN private again", `update projects set visibility = 'private' where key = $1`, apitest.SightHidden)
	member, outsider := retract[apitest.SightControl](), retract[apitest.SightOutsider]()
	if !apitest.Replayed(member) || member.Body.String() != first[apitest.SightControl] {
		t.Errorf("a member of HIDDEN repeats: %d %s, want the first answer %s", member.Code, member.Body, first[apitest.SightControl])
	}
	if !apitest.Replayed(outsider) || outsider.Code != http.StatusOK || !strings.Contains(outsider.Body.String(), `"retracted"`) {
		t.Errorf("an outsider repeats: %d %s, want the kept retraction", outsider.Code, outsider.Body)
	}
	for _, said := range []string{hidden.ID, "The gateway was repaired.", "supersession"} {
		if strings.Contains(outsider.Body.String(), said) {
			t.Errorf("the repeat by an outsider names %q: %s", said, outsider.Body)
		}
	}
	if body := first[apitest.SightOutsider]; !strings.HasSuffix(outsider.Body.String(), body[strings.LastIndexByte(body, '}'):]) {
		t.Errorf("the repeat by an outsider ends with %q, want the end of the first answer, %q", outsider.Body.String()[max(0, outsider.Body.Len()-2):], body[strings.LastIndexByte(body, '}'):])
	}
}

func TestASupersessionAnswersAHiddenEarlierResultAsAMissingOne(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	results := newHiddenResults(t, options)
	github.Carry("main", apitest.FormerA)
	testserver.SetDefaultRepository(t, results.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	hidden := results.record(t, results.child, "both", shownResultRun)
	shown := results.record(t, results.parent, "both", shownResultRun)
	path := "/api/v2/results/" + shown.ID + "/supersession"
	body := func(earlier string) map[string]any {
		return apitest.SupersessionBody(earlier, "The second run repeats the check on a repaired gateway.")
	}
	for writer, send := range map[string]func(earlier string) *httptest.ResponseRecorder{
		"an outsider": func(earlier string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPut, path, body(earlier), apitest.SightOutsider)
		},
		"an outsider's agent whose token names SEEN": func(earlier string) *httptest.ResponseRecorder {
			return results.asAgent(t, http.MethodPut, path, body(earlier), apitest.SightOutsider, apitest.SightSeen)
		},
		"an outsider's agent whose token names HIDDEN": func(earlier string) *httptest.ResponseRecorder {
			return results.asAgent(t, http.MethodPut, path, body(earlier), apitest.SightOutsider, apitest.SightHidden)
		},
		agentNamingSeen: func(earlier string) *httptest.ResponseRecorder {
			return results.asAgent(t, http.MethodPut, path, body(earlier), apitest.SightControl, apitest.SightSeen)
		},
	} {
		of, missing := send(hidden.ID), send(uuid.NewString())
		apitest.RequireRefusal(t, writer+" names a result that nobody has", missing, "RESULT_SUPERSESSION_INPUT", "")
		if of.Code != missing.Code || of.Body.String() != missing.Body.String() {
			t.Errorf("%s names HIDDEN's result: %d %s, want the answer to a result that nobody has: %d %s", writer, of.Code, of.Body, missing.Code, missing.Body)
		}
	}
	if stored := apitest.CountRows(t, results.Rig.Database, `select count(*) from check_result_supersessions`); stored != 0 {
		t.Errorf("the refused supersessions left %d rows, want none", stored)
	}
	apitest.RequireTaken(t, "a member of HIDDEN names its result",
		apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPut, path, body(hidden.ID), apitest.SightControl), http.StatusOK)
}

func TestTheRepeatOfASupersessionIsRefusedOnceItsCallerLostTheEarlierResult(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	results := newHiddenResults(t, options)
	github.Carry("main", apitest.FormerA)
	testserver.SetDefaultRepository(t, results.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	hidden := results.record(t, results.child, "both", shownResultRun)
	results.HiddenNoLonger(t)
	const key = "explained-while-public"
	explain := map[string]func(earlier, key string) *httptest.ResponseRecorder{}
	first := map[string]string{}
	for _, reviewer := range []string{apitest.SightControl, apitest.SightOutsider} {
		path := "/api/v2/results/" + results.record(t, results.parent, "both", shownResultRun).ID + "/supersession"
		explain[reviewer] = func(earlier, key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, results.Rig.Handler, http.MethodPut, path,
				apitest.SupersessionBody(earlier, "The second run repeats the check on a repaired gateway."), reviewer, key)
		}
		answer := explain[reviewer](hidden.ID, key)
		apitest.RequireTaken(t, "explain the later result as "+reviewer, answer, http.StatusOK)
		if first[reviewer] = answer.Body.String(); !strings.Contains(first[reviewer], hidden.ID) {
			t.Fatalf("while HIDDEN is public, the explanation by %s answers %s, want it to name %s", reviewer, first[reviewer], hidden.ID)
		}
	}
	if again := explain[apitest.SightOutsider](hidden.ID, key); !apitest.Replayed(again) || again.Body.String() != first[apitest.SightOutsider] {
		t.Errorf("while HIDDEN is public, the outsider repeats: %d %s, want the first answer %s", again.Code, again.Body, first[apitest.SightOutsider])
	}
	apitest.SeedExec(t, results.Rig.Database, "make HIDDEN private again", `update projects set visibility = 'private' where key = $1`, apitest.SightHidden)
	if again := explain[apitest.SightControl](hidden.ID, key); !apitest.Replayed(again) || again.Body.String() != first[apitest.SightControl] {
		t.Errorf("a member of HIDDEN repeats: %d %s, want the first answer %s", again.Code, again.Body, first[apitest.SightControl])
	}
	again, missing := explain[apitest.SightOutsider](hidden.ID, key), explain[apitest.SightOutsider](uuid.NewString(), uuid.NewString())
	apitest.RequireRefusal(t, "the outsider names a result that nobody has", missing, "RESULT_SUPERSESSION_INPUT", "")
	if again.Code != missing.Code || again.Body.String() != missing.Body.String() {
		t.Errorf("the outsider repeats: %d %s, want the answer to a result that nobody has: %d %s", again.Code, again.Body, missing.Code, missing.Body)
	}
}

func TestACarryTakesItsWordsFromAPassItsWriterSees(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	results.record(t, results.parent, "both", shownResultRun)
	hidden := []string{results.record(t, results.child, "both", hiddenResultRun).ID, results.record(t, results.child, "hidden", hiddenResultRun).ID}
	push := func(before, head string, at int) {
		apitest.WriteHeadOf(t, results.Rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PushOf(before, head, at))
	}
	carry := func(check, login, from, to string, status int, says string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPost, "/api/v1/issues/"+results.parent+"/result-carries",
			map[string]any{"check": check, "commit": to, "carried_from": from, "reason": "The push changes a comment alone."}, login)
		if answer.Code != status || !strings.Contains(answer.Body.String(), says) {
			t.Fatalf("%s carries %s: %d %s, want %d saying %s", login, check, answer.Code, answer.Body, status, says)
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, answer).Result.ID
	}
	push(apitest.FormerA, apitest.FormerB, 10)
	carry("hidden", apitest.SightOutsider, apitest.FormerA, apitest.FormerB, http.StatusConflict, "(state no: no_result)")
	shown := []string{carry("both", apitest.SightOutsider, apitest.FormerA, apitest.FormerB, http.StatusCreated, shownResultRun)}

	requests := results.onRequests(t, "GET /api/v1/issues/{key}/results", "GET /api/v2/issues/{key}/checks", "GET /api/v2/issues/{key}")
	withholds := func(when string) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/" + results.parent + "/results", "/api/v2/issues/" + results.parent + "/checks"} {
			for _, view := range []string{"?results=standing", "?check=both", "?check=hidden"} {
				for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
					system := apitest.DispatchRequest(t, results.Rig.Handler, http.MethodGet, path+view, nil, reader)
					apitest.RequireTaken(t, when+" GET "+path+view+" as "+reader, system, http.StatusOK)
					if request := apitest.DispatchRequest(t, requests, http.MethodGet, path+view, nil, reader); request.Code != system.Code || request.Body.String() != system.Body.String() {
						t.Errorf("%s GET %s answers %s on a request pool %d %s, want the system pool's %s", when, path+view, reader, request.Code, request.Body, system.Body)
					}
				}
			}
			for pool, handler := range map[string]http.Handler{"the system pool": results.Rig.Handler, "a request pool": requests} {
				what := when + " GET " + path + " on " + pool
				member := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, apitest.SightControl).Body.String()
				outsider := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, apitest.SightOutsider)
				apitest.RequireTaken(t, what, outsider, http.StatusOK)
				for _, id := range slices.Concat(hidden, shown) {
					if !strings.Contains(member, id) {
						t.Fatalf("%s answers a member of HIDDEN without %s: %s", what, id, member)
					}
				}
				for _, id := range shown {
					if !strings.Contains(outsider.Body.String(), id) {
						t.Errorf("%s answers an outsider without the carry %s of a pass they see: %s", what, id, outsider.Body)
					}
				}
				results.hides(t, what, outsider, hidden...)
			}
		}
		for pool, handler := range map[string]http.Handler{"the system pool": results.Rig.Handler, "a request pool": requests} {
			for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
				lines, heads := testserver.CheckFormsBesideToday(t, testserver.CheckLinesRead{Handler: handler, Served: results.Rig.Served, Issue: results.parent, Login: reader})
				body, err := json.Marshal([]any{lines, heads})
				if err != nil {
					t.Fatal(err)
				}
				for _, id := range hidden {
					if reader == apitest.SightOutsider && strings.Contains(string(body), id) {
						t.Errorf("%s on %s a form names %s to %s: %s", when, pool, id, reader, body)
					}
				}
			}
		}
	}
	withholds("after an outsider's carry")
	hidden = append(hidden, carry("hidden", apitest.SightControl, apitest.FormerA, apitest.FormerB, http.StatusCreated, hiddenResultRun))
	withholds("after a member's carry of a hidden pass")
	push(apitest.FormerB, apitest.FormerC, 20)
	carry("hidden", apitest.SightOutsider, apitest.FormerB, apitest.FormerC, http.StatusConflict, "(state no: no_result)")
	hidden = append(hidden, carry("hidden", apitest.SightControl, apitest.FormerB, apitest.FormerC, http.StatusCreated, hiddenResultRun))
	shown = append(shown, carry("both", apitest.SightOutsider, apitest.FormerB, apitest.FormerC, http.StatusCreated, shownResultRun))
	withholds("after a carry of each carry")
}

func TestTheAdviceOnAnEditNamesNoGateOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	handler, owner := results.Rig.Handler, "/api/v1/issues/"+results.parent
	document := apitest.ArtifactIDNamed(t, handler, owner+"/artifacts", "spec.md")
	apitest.SeedExec(t, results.Rig.Database, "rest a gate of HIDDEN's child on the parent's spec",
		`insert into design_gates (issue, step, artifact_id, holds) values ($1, 'spec', $2, true)`, results.child, document)
	for index, reader := range []struct {
		login string
		names bool
	}{{apitest.SightControl, true}, {apitest.SightOutsider, false}} {
		apitest.ApproveVersion(t, handler, document, "alice", index+1)
		answer := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{
			"name": "spec.md", "content": "Edited by " + reader.login + ".\n", "precondition": apitest.UploadBaseNamed(t, handler, owner+"/artifacts", "spec.md"),
		}, reader.login)
		apitest.RequireTaken(t, "edit the approved spec as "+reader.login, answer, http.StatusCreated)
		if body := answer.Body.String(); !strings.Contains(body, `"superseded_approval"`) || strings.Contains(body, results.child) != reader.names {
			t.Errorf("the edit of an approved spec answers %s %s, want the superseded approval, naming %s: %t", reader.login, body, results.child, reader.names)
		}
	}
}
