//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func createdEventPayload(t *testing.T, handler http.Handler, key string) model.IssueEventPayload {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events?after=0&limit=50", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's events: status=%d body=%s", key, response.Code, response.Body.String())
	}
	var events []struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &events); err != nil {
		t.Fatalf("decode %s's events: %v", key, err)
	}
	for _, event := range events {
		if event.Type != "issue.created" {
			continue
		}
		var payload model.IssueEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode %s's issue.created payload: %v", key, err)
		}
		return payload
	}
	t.Fatalf("%s has no issue.created event", key)
	return model.IssueEventPayload{}
}

func TestCreateIssueForcedPastARefusalRecordsWhatItNamed(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewDuplicateTestHandler(t)
	fixture := apitest.NewDuplicateVocabulary(t, handler, "FORCED", 1)

	forced := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": fixture.Project, "title": fixture.Title, "spec": fixture.Spec, "force": true,
	}))
	payload := createdEventPayload(t, handler, forced.Key)
	if payload.Forced == nil {
		t.Fatalf("forced create %s carries no forced record", forced.Key)
	}
	if len(payload.Forced.Past) == 0 || payload.Forced.Past[0] != fixture.Candidate.Key {
		t.Fatalf("forced.past = %v, want %s first", payload.Forced.Past, fixture.Candidate.Key)
	}
}

func TestCreateIssueForcedPastNothingRecordsNothing(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewDuplicateTestHandler(t)
	apitest.CreateDuplicateTestProject(t, handler, "FORCED")
	apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "FORCED", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe,
	}))

	forced := testserver.RequireAnsweredCreate(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "FORCED", "title": "Orchard pickers cannot log a crate",
		"spec": apitest.DuplicateSpecHarvest, "force": true,
	}))
	plain := testserver.RequireAnsweredCreate(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "FORCED", "title": "Weighbridge power returns",
		"spec": strings.Join(apitest.DuplicateWords[:6], " ") + ".",
	}))
	for _, key := range []string{forced.Key, plain.Key} {
		if payload, ok := apitest.RawCreatedPayload(t, handler, key)["forced"]; ok {
			t.Fatalf("%s carries forced = %#v, want no forced key", key, payload)
		}
	}
}

const spentGateBound = -time.Nanosecond

func TestCreateIssueForcedWithNoAnswerRecordsAnEmptyList(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateDuplicateTestProject(t, handler, "FORCED")
	apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "FORCED", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe,
	}))

	(*api.ServerDuplicateBoundForTest(served)) = spentGateBound

	forced := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "FORCED", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe, "force": true,
	}))
	payload := createdEventPayload(t, handler, forced.Key)
	if payload.Forced == nil || len(payload.Forced.Past) != 0 {
		t.Fatalf("forced record of a create whose check did not answer = %#v, want an empty past", payload.Forced)
	}
	raw := apitest.RawCreatedPayload(t, handler, forced.Key)
	forcedRaw, ok := raw["forced"].(map[string]any)
	if !ok {
		t.Fatalf("forced on the wire = %#v", raw["forced"])
	}
	if past, ok := forcedRaw["past"].([]any); !ok || len(past) != 0 {
		t.Fatalf("forced.past on the wire = %#v, want []", forcedRaw["past"])
	}
}

func TestCreateIssueForcedExternalRecordsNoCheckThatNeverRan(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe,
	}))

	response := apitest.CreateIssueRequest(t, handler, map[string]any{
		"external": "owner/repo#41", "project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe, "force": true,
	})
	created := apitest.RequireCreatedIssue(t, response)
	if forced, ok := apitest.RawCreatedPayload(t, handler, created.Key)["forced"]; ok {
		t.Fatalf("forced external create %s carries forced = %#v, want no forced key: no gate ran",
			created.Key, forced)
	}
	suggestions := apitest.DecodeBody[struct {
		Advice struct {
			Suggestions displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}](t, response).Advice.Suggestions
	if suggestions.NearCopyCheck != "" || len(suggestions.TitleMatches) != 0 || suggestions.LikelyDuplicate != nil {
		t.Fatalf("a create that ran no gate told its filer about one: %q %#v %#v",
			suggestions.NearCopyCheck, suggestions.TitleMatches, suggestions.LikelyDuplicate)
	}
}

func TestCreateIssueNudgeIsAbsentWhenTheGateDoesNotAnswer(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateDuplicateTestProject(t, handler, "NUDGE")
	apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "NUDGE", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe,
	}))

	(*api.ServerDuplicateBoundForTest(served)) = spentGateBound

	response := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "NUDGE", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe,
	})
	created := apitest.RequireCreatedIssue(t, response)
	suggestions := apitest.DecodeBody[struct {
		Advice struct {
			Suggestions displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}](t, response).Advice.Suggestions
	if want := graphkit.NearCopyCheckNotMadeForTest(spentGateBound); suggestions.NearCopyCheck != want {
		t.Fatalf("create %s says %q about the check that did not answer, want %q: a gate whose bound "+
			"ended is not a gate that failed", created.Key, suggestions.NearCopyCheck, want)
	}
	if suggestions.LikelyDuplicate != nil || len(suggestions.TitleMatches) != 0 {
		t.Fatalf("a create the gate could not check named issues: %#v %#v",
			suggestions.LikelyDuplicate, suggestions.TitleMatches)
	}
	if _, ok := apitest.RawCreatedPayload(t, handler, created.Key)["forced"]; ok {
		t.Fatalf("an unforced create carries a forced record")
	}
}

func TestCreateIssueNudgesTheClosestOpenIssueBelowTheRefusal(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewDuplicateTestHandler(t)
	fixture := apitest.NewDuplicateVocabulary(t, handler, "NUDGE", (graphkit.DuplicateNudgeScoreForTest+graphkit.DuplicateRefuseScoreForTest)/2)

	response := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": fixture.Project, "title": fixture.Title, "spec": fixture.Spec,
	})
	created := apitest.RequireCreatedIssue(t, response)
	body := apitest.DecodeBody[struct {
		Advice struct {
			Suggestions displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}](t, response)
	likely := body.Advice.Suggestions.LikelyDuplicate
	if likely == nil {
		t.Fatalf("create %s at score %.2f named no likely duplicate: %s",
			created.Key, fixture.Score, response.Body.String())
	}
	if likely.Key != fixture.Candidate.Key {
		t.Fatalf("likely duplicate = %s, want %s", likely.Key, fixture.Candidate.Key)
	}
	if likely.Title != fixture.Candidate.Title {
		t.Fatalf("likely duplicate title = %q, want %q", likely.Title, fixture.Candidate.Title)
	}
	if len(body.Advice.Suggestions.TitleMatches) != 0 {
		t.Fatalf("an unforced create filled title_matches: %#v", body.Advice.Suggestions.TitleMatches)
	}
}

func TestCreateIssueNudgesNobodyBelowTheNudgeBar(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewDuplicateTestHandler(t)
	fixture := apitest.NewDuplicateVocabulary(t, handler, "NUDGE", graphkit.DuplicateNudgeScoreForTest/2)

	response := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": fixture.Project, "title": fixture.Title, "spec": fixture.Spec,
	})
	testserver.RequireAnsweredCreate(t, response)
	body := apitest.DecodeBody[struct {
		Advice struct {
			Suggestions displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}](t, response)
	if body.Advice.Suggestions.LikelyDuplicate != nil {
		t.Fatalf("a create at score %.2f named a likely duplicate: %#v",
			fixture.Score, body.Advice.Suggestions.LikelyDuplicate)
	}
}

func TestCreateIssueNudgesNobodyOnACreateItRefuses(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewDuplicateTestHandler(t)
	fixture := apitest.NewDuplicateVocabulary(t, handler, "NUDGE", 1)

	refused := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": fixture.Project, "title": fixture.Title, "spec": fixture.Spec,
	})
	body := apitest.RequireDuplicateRefusal(t, refused)
	if len(body.Candidates) == 0 || body.Candidates[0].Key != fixture.Candidate.Key {
		t.Fatalf("refusal candidates = %#v, want %s first", body.Candidates, fixture.Candidate.Key)
	}
	forced := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": fixture.Project, "title": fixture.Title, "spec": fixture.Spec, "force": true,
	})
	apitest.RequireCreatedIssue(t, forced)
	suggestions := apitest.DecodeBody[struct {
		Advice struct {
			Suggestions displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}](t, forced).Advice.Suggestions
	if suggestions.LikelyDuplicate != nil {
		t.Fatalf("a forced create was nudged: %#v", suggestions.LikelyDuplicate)
	}
	if len(suggestions.TitleMatches) == 0 || suggestions.TitleMatches[0].Key != fixture.Candidate.Key {
		t.Fatalf("title_matches = %#v, want %s first", suggestions.TitleMatches, fixture.Candidate.Key)
	}
}
