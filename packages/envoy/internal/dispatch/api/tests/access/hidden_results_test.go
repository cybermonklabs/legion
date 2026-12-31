//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
	*testserver.SightFixture
	parent, child string
	agent         *testserver.BrokerCaller
}

func newHiddenResults(t *testing.T, options testserver.TestServerOptions) *hiddenResults {
	t.Helper()
	results := &hiddenResults{agent: testserver.NewBrokerCaller(t)}
	options.TestHooks = true
	rig := testserver.NewBrokerTokenRigOn(t, options)
	results.SightFixture = testserver.SightFixtureOn(t, rig, func(*testserver.SightFixture) {
		file := func(project, title, parent string) string {
			body := map[string]any{"project": project, "title": title, "spec": "The spec of " + title + ".\n", "force": true}
			if parent != "" {
				body["parent"] = parent
			}
			return apitest.CreatedIssue(t, title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
		}
		results.parent = file(apitest.SightSeen, "Holds the checks", "")
		results.child = file(apitest.SightHidden, "Runs the checks", results.parent)
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+results.parent, "verification.md",
			apitest.CheckStatesBlock("both", "", "Both issues run this one.")+apitest.CheckStatesBlock("hidden", "", "The child alone runs this one."))
	})
	apitest.WriteHeadOf(t, rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PrEventOf("opened", apitest.FormerA, 0))
	return results
}

func (results *hiddenResults) record(t *testing.T, issue, check, run string) displaymodel.CheckResult {
	t.Helper()
	return apitest.RecordBranchResultAsPerson(t, results.Rig.Handler, issue, "alice", apitest.ResultBody(
		"dispatch://"+results.parent+"/artifact/verification-md#b-"+check, "pass", apitest.FormerA, map[string]any{"role": "", "run": run, "run_branch": "main", "surface": "cli"}))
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
	apitest.SeedExec(t, results.Rig.Database, "let the shown result replace the hidden one", `
		insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
		values ($1, $2, 'The gateway was repaired.', '{"branch":"main","environment":"old"}', '{"branch":"main","environment":"new"}', '{"kind":"user","id":"alice"}')`,
		shown.ID, hidden.ID)
	for _, path := range []string{
		"/api/v1/issues/" + results.parent + "/results", "/api/v1/issues/" + results.parent + "/results?results=standing",
		"/api/v1/issues/" + results.parent + "/results?check=both&at=" + apitest.FormerA, "/api/v2/issues/" + results.parent + "/checks",
	} {
		every, _ := results.checks(t, path, apitest.SightControl)
		if both := resultIDs(every["both"]); !slices.Contains(both, hidden.ID) || !strings.Contains(path, "standing") && !slices.Contains(both, shown.ID) {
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
			for block, check := range seen {
				whole := every[block]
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

func TestACarryTakesItsWordsFromAPassItsWriterSees(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	results.record(t, results.parent, "both", shownResultRun)
	results.record(t, results.child, "both", hiddenResultRun)
	results.record(t, results.child, "hidden", hiddenResultRun)
	apitest.WriteHeadOf(t, results.Rig.Database, hiddenResultsRepo, 7, results.parent, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	carry := func(check, login string, status int, says string) {
		t.Helper()
		answer := apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPost, "/api/v1/issues/"+results.parent+"/result-carries",
			map[string]any{"check": check, "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "The push changes a comment alone."}, login)
		if answer.Code != status || !strings.Contains(answer.Body.String(), says) {
			t.Fatalf("%s carries %s: %d %s, want %d saying %s", login, check, answer.Code, answer.Body, status, says)
		}
	}
	carry("hidden", apitest.SightOutsider, http.StatusConflict, "(state no: no_result)")
	carry("both", apitest.SightOutsider, http.StatusCreated, shownResultRun)
	if _, body := results.checks(t, "/api/v1/issues/"+results.parent+"/results", apitest.SightOutsider); strings.Contains(body, hiddenResultRun) {
		t.Errorf("after an outsider's carry the results of %s hold the run of HIDDEN's pass: %.1500s", results.parent, body)
	}
	carry("hidden", apitest.SightControl, http.StatusCreated, hiddenResultRun)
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
