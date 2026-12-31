//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type recordedParties struct {
	targets []string
	present bool
}

func answeredParties(t *testing.T, database *store.Store, askID string) []recordedParties {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select payload->'named_targets' from events
		where type = 'ask.answered' and payload->>'id' = $1 order by id
	`, askID)
	if err != nil {
		t.Fatalf("read the ask.answered events of ask %s: %v", askID, err)
	}
	defer rows.Close()
	var recorded []recordedParties
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan an ask.answered event of ask %s: %v", askID, err)
		}
		var parties recordedParties
		if raw != nil {
			parties.present = true
			if err := json.Unmarshal(raw, &parties.targets); err != nil {
				t.Fatalf("decode named_targets %s: %v", raw, err)
			}
		}
		recorded = append(recorded, parties)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ask.answered events of ask %s: %v", askID, err)
	}
	return recorded
}

func answerWithText(t *testing.T, handler http.Handler, askID, text string, replaces *string) model.Ask {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": text, "expected_answer_at": replaces,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer %q: status=%d body=%s", text, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Ask](t, response)
}

func TestAnAnswerRecordsTheAgentsAndRolesItsTextNames(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answer parties", "A spec")
	eleven := make([]string, 0, 11)
	elevenRoutes := make([]string, 0, 11)
	for index := range 11 {
		eleven = append(eleven, fmt.Sprintf("[@Agent %d](dispatch://agent/session-%d)", index, index))
		elevenRoutes = append(elevenRoutes, fmt.Sprintf("session:session-%d", index))
	}
	for _, tc := range []struct {
		name string
		text string
		want []string
	}{
		{"an agent", "Ship it. [@Planner](dispatch://agent/session-planner) takes it from here.", []string{"session:session-planner"}},
		{"a role", "Ship it. [@Reviewer](dispatch://role/reviewer) confirms.", []string{"role:reviewer"}},
		{"a person", "Ship it. [Bob](dispatch://person/bob@example.com) reads this.", nil},
		{"an agent in a code span", "Ship it. `dispatch://agent/session-planner` is the address.", nil},
		{"an agent in a fenced block", "Ship it.\n\n```\ndispatch://agent/session-planner\n```", nil},
		{"an agent named twice", "[@Planner](dispatch://agent/session-planner), then [@Planner](dispatch://agent/session-planner) again.", []string{"session:session-planner"}},
		{"an address no route reads", "Ship it. [@Odd](dispatch://agent/a.b) and [@Planner](dispatch://agent/session-planner).", []string{"session:session-planner"}},
		{
			"an agent, a role, a person and code together",
			"[@Reviewer](dispatch://role/reviewer), [Bob](dispatch://person/bob@example.com), `dispatch://role/in-code` " +
				"and [@Planner](dispatch://agent/session-planner).",
			[]string{"role:reviewer", "session:session-planner"},
		},
		{"eleven agents", "Ship it. " + strings.Join(eleven, " "), elevenRoutes},
		{"nobody", "Ship it.", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
			answerWithText(t, handler, ask.ID, tc.text, nil)
			recorded := answeredParties(t, database, ask.ID)
			if len(recorded) != 1 {
				t.Fatalf("the answer appended %d ask.answered events, want one", len(recorded))
			}
			if got := recorded[0]; !slices.Equal(got.targets, tc.want) || got.present != (tc.want != nil) {
				t.Fatalf("the answer %q records named_targets %#v (present %v), want %#v", tc.text, got.targets, got.present, tc.want)
			}
		})
	}
}

func TestAChangedAnswerRecordsThePartiesOfItsNewText(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Changed answer parties", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	first := answerWithText(t, handler, ask.ID, "Ship it. [@Planner](dispatch://agent/session-planner) takes it.", nil)
	firstAt := apiform.Timestamp(first.Answer.At)
	answerWithText(t, handler, ask.ID, "Ship it. [@Reviewer](dispatch://role/reviewer) confirms first.", &firstAt)
	recorded := answeredParties(t, database, ask.ID)
	if len(recorded) != 2 {
		t.Fatalf("the ask holds %d ask.answered events, want the first answer and its change", len(recorded))
	}
	if !slices.Equal(recorded[0].targets, []string{"session:session-planner"}) {
		t.Fatalf("the first answer records %#v, want the planner it named", recorded[0].targets)
	}
	if !slices.Equal(recorded[1].targets, []string{"role:reviewer"}) {
		t.Fatalf("the changed answer records %#v, want the role its new text names alone", recorded[1].targets)
	}
}

func TestAnAnswerThroughTheV2StateRouteRecordsTheAgentsItsTextNames(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "V2 answer parties", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	text := "Ship it. [@Planner](dispatch://agent/session-planner) takes it, not `dispatch://role/in-code`."
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "selected": []string{"Ship"}, "text": text, "expected_edited_at": nil,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer %q through PUT /api/v2/asks/{id}/state: status=%d body=%s", text, response.Code, response.Body.String())
	}
	recorded := answeredParties(t, database, ask.ID)
	if len(recorded) != 1 {
		t.Fatalf("the answer appended %d ask.answered events, want one", len(recorded))
	}
	if want := []string{"session:session-planner"}; !recorded[0].present || !slices.Equal(recorded[0].targets, want) {
		t.Fatalf("the /api/v2 answer %q records named_targets %#v (present %v), want %#v", text, recorded[0].targets, recorded[0].present, want)
	}
}

func TestAReviewsAnswerOfAnApprovalRequestRecordsNoParty(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Review names parties", "A spec")
	request := apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)
	reason := "Approved. [@Planner](dispatch://agent/session-planner) and [@Reviewer](dispatch://role/reviewer) go on."
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", reason)
	var text string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(payload->'answer'->>'text', '') from events
		where type = 'ask.answered' and payload->>'id' = $1 order by id desc limit 1
	`, request.ID).Scan(&text); err != nil {
		t.Fatalf("read the request's answer: %v", err)
	}
	if !strings.Contains(text, "dispatch://agent/session-planner") {
		t.Fatalf("the request's answer reads %q, want the reason that names the planner", text)
	}
	for _, recorded := range answeredParties(t, database, request.ID) {
		if recorded.present {
			t.Fatalf("the review's answer records named_targets %#v, want none", recorded.targets)
		}
	}
}

func TestAnApproveOnlyTokensAnswerRecordsNoParty(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	const text = "Approved. [@Planner](dispatch://agent/session-planner) takes it from here."
	for _, version := range testserver.ApproveOnlyVersions {
		t.Run(version.Prefix, func(t *testing.T) {
			asks := testserver.OpenApproveOnlyAsks(t, rig, version)
			answered := rig.Serve(version.Answering(t, rig, rig.ApproveOnly, asks.Approval, []string{"Approve"}, text))
			if answered.Code != http.StatusOK {
				t.Fatalf("the approve-only token's answer %q of the approval request = %d %s; want 200", text, answered.Code, answered.Body.String())
			}
			var stored string
			if err := rig.Database.Pool.QueryRow(context.Background(), `
				select coalesce(payload->'answer'->>'text', '') from events
				where type = 'ask.answered' and payload->>'id' = $1 order by id desc limit 1
			`, asks.Approval).Scan(&stored); err != nil {
				t.Fatalf("read the approval request's answer: %v", err)
			}
			if !strings.Contains(stored, "dispatch://agent/session-planner") {
				t.Fatalf("the approval request's answer reads %q, want the text that names the planner", stored)
			}
			recorded := answeredParties(t, rig.Database, asks.Approval)
			if len(recorded) != 1 {
				t.Fatalf("the answer appended %d ask.answered events, want one", len(recorded))
			}
			if recorded[0].present {
				t.Fatalf("the approve-only token's answer records named_targets %#v, want none", recorded[0].targets)
			}
		})
	}
}
