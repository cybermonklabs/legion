//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func openChildOfAHiddenParent(t *testing.T) (rig *testserver.BrokerTokenRig, parent, child string) {
	t.Helper()
	rig = testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	parent = testserver.SeedProject(t, rig, repeatsHidden, "Hidden").Issue
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", apitest.TwoChecks)
	child = apitest.CreatedIssue(t, "a child of the hidden issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": repeatsOpen, "title": "An open child", "parent": parent, "force": true}, apitest.BrokerTestPerson)).Key
	return rig, parent, child
}

func requireWithheld(t *testing.T, sender repeatSender, path string, body map[string]any, key string) {
	t.Helper()
	if again := sender.send(t, path, body, key); !strings.Contains(again.Body.String(), contracts.IdempotencyAnswerNotKept) || strings.Contains(again.Body.String(), repeatsHidden) {
		t.Errorf("%s: %s repeats: %d %s, want %s without the parent", path, sender.name, again.Code, again.Body.String(), contracts.IdempotencyAnswerNotKept)
	}
}

func TestAKeptResultOfAHiddenCheckIsNotRepeated(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	member := agentOfThePerson(t, rig, "an agent whose token lists both projects", repeatsHidden, repeatsOpen)
	other := agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	result := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		path, key := version+"/issues/"+child+"/results", uuid.NewString()
		first := member.send(t, path, result, key)
		requireWritten(t, "a result of the parent's check", first, http.StatusCreated)
		if !strings.Contains(first.Body.String(), parent) {
			t.Fatalf("the result names no check of the parent: %s", first.Body.String())
		}
		if again := member.send(t, path, result, key); !isKeptAnswer(again, http.StatusCreated) || again.Body.String() != first.Body.String() {
			t.Errorf("%s repeats: %d %s, want the first answer %s", member.name, again.Code, again.Body.String(), first.Body.String())
		}
		requireWithheld(t, other, path, result, key)
	}
}

func TestAKeptRefusalOfAResultNamesNoHiddenParent(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+child, "verification.md", apitest.TwoChecks)
	person, other := personAtSignIn(rig.Handler), agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	result := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	carry := map[string]any{"check": "k1", "commit": apitest.HeadCommit, "carried_from": strings.Repeat("2", 40), "reason": "Nothing that the check reads changed."}
	writes := []struct {
		path string
		body map[string]any
		key  string
	}{
		{"/api/v1/issues/" + child + "/results", result, uuid.NewString()},
		{"/api/v2/issues/" + child + "/results", result, uuid.NewString()},
		{"/api/v2/issues/" + child + "/results/dry-run", result, uuid.NewString()},
		{"/api/v2/issues/" + child + "/result-carries", carry, uuid.NewString()},
		{"/api/v2/issues/" + child + "/result-carries/dry-run", carry, uuid.NewString()},
	}
	var kept []string
	for _, write := range writes {
		refused := person.send(t, write.path, write.body, write.key)
		kept = append(kept, refused.Body.String())
		requireWritten(t, "a result of a check that both issues have", refused, http.StatusConflict)
		if body := refused.Body.String(); !strings.Contains(body, "CHECK_AMBIGUOUS") || !strings.Contains(body, parent) {
			t.Fatalf("%s: %s, want CHECK_AMBIGUOUS with the parent", write.path, body)
		}
		if again := other.send(t, write.path, write.body, write.key); !isKeptAnswer(again, http.StatusConflict) || again.Body.String() != refused.Body.String() {
			t.Errorf("%s: while every project is public, the repeat answers %d %s, want the kept refusal %s", write.path, again.Code, again.Body.String(), refused.Body.String())
		}
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	for at, write := range writes {
		if again := person.send(t, write.path, write.body, write.key); !isKeptAnswer(again, http.StatusConflict) || again.Body.String() != kept[at] {
			t.Errorf("%s: the person, who sees the parent, repeats: %d %s, want the kept refusal %s", write.path, again.Code, again.Body.String(), kept[at])
		}
		requireWithheld(t, other, write.path, write.body, write.key)
	}
}

func TestAKeptRefusalOfAResultTellsNoCheckOfAHiddenParent(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	person, other := personAtSignIn(rig.Handler), agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	var document string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = 'verification.md'`, parent).Scan(&document); err != nil {
		t.Fatal(err)
	}
	testserver.AwaitSettled(t, rig.Database, document)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	ofParent := func(block string, pin int) string {
		reference, ok := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: parent, ID: "verification.md", Block: block, Pin: pin})
		if !ok {
			t.Fatalf("no reference names %s of %s", block, parent)
		}
		return reference
	}
	carry := map[string]any{"check": "k1", "commit": apitest.HeadCommit, "carried_from": strings.Repeat("2", 40), "reason": "Nothing that the check reads changed."}
	for _, refusal := range []struct {
		name, path string
		body       map[string]any
		code       string
		told       bool
	}{
		{"a screenshot that isn't there, on v1", "/api/v1/issues/" + child + "/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit,
			map[string]any{"screenshots": []string{"dispatch://" + child + "/artifact/no-such-image"}}), "RESULT_INPUT", false},
		{"a pass without its control", "/api/v2/issues/" + child + "/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit,
			map[string]any{"negative_control": ""}), "NEGATIVE_CONTROL_REQUIRED", false},
		{"its dry run", "/api/v2/issues/" + child + "/results/dry-run", apitest.ResultBody("k1", "pass", apitest.HeadCommit,
			map[string]any{"negative_control": ""}), "NEGATIVE_CONTROL_REQUIRED", false},
		{"a carry from an unknown head", "/api/v2/issues/" + child + "/result-carries", carry, "CARRY_SOURCE_NOT_IN_PULL_REQUEST", false},
		{"a version that the parent's document doesn't have", "/api/v2/issues/" + child + "/results",
			apitest.ResultBody(ofParent("k1", 99), "pass", apitest.HeadCommit, nil), "UNKNOWN_CHECK", false},
		{"a check that nobody has", "/api/v2/issues/" + child + "/results", apitest.ResultBody("k9", "pass", apitest.HeadCommit, nil), "UNKNOWN_CHECK", true},
		{"a check that the parent named in the request doesn't have", "/api/v2/issues/" + child + "/results",
			apitest.ResultBody(ofParent("k9", 0), "pass", apitest.HeadCommit, nil), "UNKNOWN_CHECK", true},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			key := uuid.NewString()
			refused := person.send(t, refusal.path, refusal.body, key)
			if code, _ := testserver.RefusalOf(t, refused); refused.Code < http.StatusBadRequest || code != refusal.code {
				t.Fatalf("%d %s, want %s", refused.Code, refused.Body.String(), refusal.code)
			}
			if again := person.send(t, refusal.path, refusal.body, key); !isKeptAnswer(again, refused.Code) || again.Body.String() != refused.Body.String() {
				t.Errorf("the person, who sees the parent, repeats: %d %s, want the kept refusal %s", again.Code, again.Body.String(), refused.Body.String())
			}
			if !refusal.told {
				requireWithheld(t, other, refusal.path, refusal.body, key)
				return
			}
			if again := other.send(t, refusal.path, refusal.body, key); !isKeptAnswer(again, refused.Code) || again.Body.String() != refused.Body.String() {
				t.Errorf("%s repeats: %d %s, want the kept refusal %s", other.name, again.Code, again.Body.String(), refused.Body.String())
			}
		})
	}
}

func TestAKeptPlanNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	steps := testserver.TourSteps()
	at := slices.IndexFunc(steps, func(step testserver.TourStep) bool { return step.NameMethod() == "PUT /api/v2/issues/{key}/plans/{id}" })
	if at < 0 {
		t.Fatal("the tour writes no plan")
	}
	route := tour.StepRoute(t, steps[at])
	tour, request := steps[at].SetupMethod(t, tour)
	hidden, key := tour.Issue(t).Key, uuid.NewString()
	first := tour.Send(t, route, request, key)
	requireWritten(t, "a plan", first, http.StatusOK)
	apitest.SeedExec(t, tour.Database, "the kept plan holds a child issue of another project", `update request_keys
		set response = convert_to(jsonb_set(convert_from(response, 'UTF8')::jsonb, '{tasks,0,child_issue}', to_jsonb($2::text))::text, 'UTF8')
		where idempotency_key = $1`, key, hidden)
	if again := tour.Send(t, route, request, key); !isKeptAnswer(again, http.StatusOK) || !strings.Contains(again.Body.String(), `"`+hidden+`"`) {
		t.Fatalf("while every project is public, the repeat answers %d %s, want the kept plan with %s", again.Code, again.Body.String(), hidden)
	}
	apitest.SeedExec(t, tour.Database, "the other project is a stranger's", `update projects set owner = 'stranger@example.com', visibility = 'private'
		where key = split_part($1, '-', 1)`, hidden)
	again := tour.Send(t, route, request, key)
	if !isKeptAnswer(again, http.StatusOK) || strings.Contains(again.Body.String(), hidden) || !strings.Contains(again.Body.String(), `"tasks":[{`) {
		t.Errorf("the repeat answers %d %s, want the kept plan without %s", again.Code, again.Body.String(), hidden)
	}
}
