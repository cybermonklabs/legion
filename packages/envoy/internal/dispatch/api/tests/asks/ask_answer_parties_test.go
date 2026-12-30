//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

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
			apitest.AnswerWithText(t, handler, ask.ID, tc.text, nil)
			recorded := apitest.AnsweredParties(t, database, ask.ID)
			if len(recorded) != 1 {
				t.Fatalf("the answer appended %d ask.answered events, want one", len(recorded))
			}
			if got := recorded[0]; !slices.Equal(got.Targets, tc.want) || got.Present != (tc.want != nil) {
				t.Fatalf("the answer %q records named_targets %#v (present %v), want %#v", tc.text, got.Targets, got.Present, tc.want)
			}
		})
	}
}

func TestAChangedAnswerRecordsThePartiesOfItsNewText(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Changed answer parties", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	first := apitest.AnswerWithText(t, handler, ask.ID, "Ship it. [@Planner](dispatch://agent/session-planner) takes it.", nil)
	firstAt := core.TimestampValueForTest(first.Answer.At)
	apitest.AnswerWithText(t, handler, ask.ID, "Ship it. [@Reviewer](dispatch://role/reviewer) confirms first.", &firstAt)
	recorded := apitest.AnsweredParties(t, database, ask.ID)
	if len(recorded) != 2 {
		t.Fatalf("the ask holds %d ask.answered events, want the first answer and its change", len(recorded))
	}
	if !slices.Equal(recorded[0].Targets, []string{"session:session-planner"}) {
		t.Fatalf("the first answer records %#v, want the planner it named", recorded[0].Targets)
	}
	if !slices.Equal(recorded[1].Targets, []string{"role:reviewer"}) {
		t.Fatalf("the changed answer records %#v, want the role its new text names alone", recorded[1].Targets)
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
	recorded := apitest.AnsweredParties(t, database, ask.ID)
	if len(recorded) != 1 {
		t.Fatalf("the answer appended %d ask.answered events, want one", len(recorded))
	}
	if want := []string{"session:session-planner"}; !recorded[0].Present || !slices.Equal(recorded[0].Targets, want) {
		t.Fatalf("the /api/v2 answer %q records named_targets %#v (present %v), want %#v", text, recorded[0].Targets, recorded[0].Present, want)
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
	for _, recorded := range apitest.AnsweredParties(t, database, request.ID) {
		if recorded.Present {
			t.Fatalf("the review's answer records named_targets %#v, want none", recorded.Targets)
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
			recorded := apitest.AnsweredParties(t, rig.Database, asks.Approval)
			if len(recorded) != 1 {
				t.Fatalf("the answer appended %d ask.answered events, want one", len(recorded))
			}
			if recorded[0].Present {
				t.Fatalf("the approve-only token's answer records named_targets %#v, want none", recorded[0].Targets)
			}
		})
	}
}
