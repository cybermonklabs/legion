//go:build testhooks

package artifacts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func requestedVersions(t *testing.T, handler http.Handler, issueKey, askID string) []string {
	t.Helper()
	var stated []string
	for _, event := range apitest.IssueEvents(t, handler, issueKey) {
		var payload struct {
			ID       string `json:"id"`
			Approval struct {
				RequestedVersion int `json:"requested_version"`
				Documents        []struct {
					RequestedVersion int `json:"requested_version"`
				} `json:"documents"`
			} `json:"approval"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode %s payload: %v", event.Type, err)
		}
		if payload.ID != askID {
			continue
		}
		line := fmt.Sprintf("%s %d", event.Type, payload.Approval.RequestedVersion)
		for _, document := range payload.Approval.Documents {
			line += fmt.Sprintf(" [%d]", document.RequestedVersion)
		}
		stated = append(stated, line)
	}
	return stated
}

func TestApprovalRequestNamesThePersonItReaches(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewInteractionHandler(t, nil)
	const project, assignee, recipient = "TEST", "alice", "bob"
	const version = 1
	apitest.CreateTestProject(t, handler, project)

	t.Run("v2", func(t *testing.T) {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{
			"project": project, "title": "Named approval", "spec": "Review the rollout.", "assignee": assignee,
		}, assignee)
		apitest.RequireTaken(t, "create the assigned issue", created, http.StatusCreated)
		issue := apitest.DecodeBody[struct {
			Key        string `json:"key"`
			ArtifactID string `json:"primary_artifact_id"`
		}](t, created)

		path := "/api/v2/artifacts/" + issue.ArtifactID + "/approval-requests?asked_of=" + recipient
		body := map[string]any{"actor": apitest.SessionActor(), "summary": "Review the rollout."}
		requested := apitest.SessionRequest(t, handler, http.MethodPost, path, body)
		if requested.Code != http.StatusCreated {
			cards, openings := approvalOpenWrites(t, database, issue.Key)
			t.Fatalf("request approval for %s: status=%d body=%s, want 201. Stored approval cards=%d, ask.opened events=%d",
				recipient, requested.Code, requested.Body.String(), cards, openings)
		}
		type approvalCard struct {
			ID              string `json:"id"`
			AskedOf         string `json:"asked_of"`
			WaitingOnPerson string `json:"waiting_on_person"`
			Approval        struct {
				ArtifactID       string `json:"artifact_id"`
				RequestedVersion int    `json:"requested_version"`
			} `json:"approval"`
		}
		answer := apitest.DecodeBody[struct {
			Ask     approvalCard `json:"ask"`
			Version int          `json:"version"`
		}](t, requested)
		if answer.Ask.ID == "" {
			t.Fatalf("the response names no approval card: %s", requested.Body)
		}
		if answer.Ask.WaitingOnPerson != recipient || answer.Ask.AskedOf != recipient || answer.Version != version {
			t.Errorf("approval response waits on %q with asked_of %q at version %d, want %q for both recipient fields at version %d",
				answer.Ask.WaitingOnPerson, answer.Ask.AskedOf, answer.Version, recipient, version)
		}

		askedOf, by, at := apitest.AskedOfColumns(t, database, answer.Ask.ID)
		if askedOf == nil || *askedOf != recipient || by != nil || at != nil {
			t.Errorf("stored approval recipient = %v with hand-on attribution %v at %v, want %q without hand-on attribution",
				askedOf, by, at, recipient)
		}
		event := apitest.NewestEventPayload[approvalCard](t, database, "ask.opened", issue.Key)
		if event.ID != answer.Ask.ID || event.WaitingOnPerson != "" || event.AskedOf != recipient ||
			event.Approval.ArtifactID != issue.ArtifactID || event.Approval.RequestedVersion != version {
			t.Errorf("unprojected ask.opened payload = %+v, want ask %s with the selected override at version %d and no waiting_on_person member",
				event, answer.Ask.ID, version)
		}
		requireStoredApprovalRecipient(t, database, issue.Key, answer.Ask.ID, recipient)
		requireApprovalAssignee(t, database, issue.Key, assignee)
		requireApprovalInbox(t, handler, assignee, answer.Ask.ID, 0)
		requireApprovalInbox(t, handler, recipient, answer.Ask.ID, 1)
	})
}

func requireStoredApprovalRecipient(t *testing.T, database *store.Store, issue, askID, want string) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(t.Context(), `
		select approval_recipient from events where issue_key = $1 and type = 'ask.opened' and payload->>'id' = $2
	`, issue, askID).Scan(&got); err != nil {
		t.Fatalf("read the recorded approval recipient: %v", err)
	}
	if got != want {
		t.Errorf("stored opening recipient is %q, want %q", got, want)
	}
}

func requireApprovalAssignee(t *testing.T, database *store.Store, issue, want string) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(t.Context(), `select assignee from issues where key = $1`, issue).Scan(&got); err != nil {
		t.Fatalf("read issue assignee: %v", err)
	}
	if got != want {
		t.Errorf("issue assignee is %q, want %q", got, want)
	}
}

func requireApprovalInbox(t *testing.T, handler http.Handler, person, askID string, want int) {
	t.Helper()
	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=me", nil, person)
	apitest.RequireTaken(t, "read the Inbox of "+person, inbox, http.StatusOK)
	count := 0
	for _, item := range apitest.DecodeBody[apiinbox.MeInboxForTest](t, inbox).Items {
		if item.Ask != nil && item.Ask.ID == askID {
			count++
		}
	}
	if count != want {
		t.Errorf("Inbox of %q holds %d entries for approval %s, want %d", person, count, askID, want)
	}
}

func approvalOpenWrites(t *testing.T, database *store.Store, issue string) (cards, openings int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from asks where issue_key = $1 and kind = 'approval'),
		       (select count(*) from events where issue_key = $1 and type = 'ask.opened')
	`, issue).Scan(&cards, &openings); err != nil {
		t.Fatalf("read the approval writes for %s: %v", issue, err)
	}
	return cards, openings
}

func TestApprovalRequestWithNoRecipientUsesTheAssignmentDefaults(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewInteractionHandler(t, nil)
	apitest.CreateTestProject(t, handler, "TEST")
	apitest.PutDefaultAssignee(t, handler, "TEST", "bob")

	for _, scenario := range []struct {
		title, apiVersion, recipient, other string
		assigned                            map[string]any
	}{
		{title: "issue assignee", apiVersion: "v1", recipient: "alice", other: "bob", assigned: map[string]any{"assignee": "alice"}},
		{title: "project default", apiVersion: "v2", recipient: "bob", other: "alice", assigned: map[string]any{"unassigned": true}},
	} {
		fields := scenario.assigned
		fields["title"], fields["project"], fields["spec"] = scenario.title, "TEST", "Review the rollout."
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", fields, "alice")
		apitest.RequireTaken(t, "create the issue for "+scenario.title, created, http.StatusCreated)
		issue := apitest.DecodeBody[struct {
			Key        string `json:"key"`
			ArtifactID string `json:"primary_artifact_id"`
		}](t, created)
		opened := apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/"+scenario.apiVersion+"/artifacts/"+issue.ArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
		apitest.RequireTaken(t, "request approval for the "+scenario.title, opened, http.StatusCreated)
		reply := apitest.DecodeBody[struct {
			Ask     model.Ask `json:"ask"`
			Version int       `json:"version"`
		}](t, opened)
		event := apitest.NewestEventPayload[model.Ask](t, database, "ask.opened", issue.Key)
		if reply.Ask.ID == "" || event.ID != reply.Ask.ID || reply.Ask.WaitingOnPerson != scenario.recipient ||
			event.WaitingOnPerson != "" || reply.Ask.AskedOf != nil || event.AskedOf != nil {
			t.Fatalf("approval for the %s = %+v, unprojected event = %+v, want the same card with no explicit override and no waiting_on_person in the unprojected payload",
				scenario.title, reply, event)
		}
		requireStoredApprovalRecipient(t, database, issue.Key, reply.Ask.ID, scenario.recipient)
		if reply.Version != 1 || event.Approval == nil || event.Approval.ArtifactID != issue.ArtifactID || event.Approval.RequestedVersion != 1 {
			t.Fatalf("approval for the %s = %+v, event approval = %+v, want %s at version 1",
				scenario.title, reply, event.Approval, issue.ArtifactID)
		}
		requireApprovalInbox(t, handler, scenario.recipient, reply.Ask.ID, 1)
		requireApprovalInbox(t, handler, scenario.other, reply.Ask.ID, 0)
	}
}

func TestApprovalRequestRefusesAnUnavailableRecipientWithoutOpeningACard(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewInteractionServer(t, nil)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Private release", "Review the rollout.")
	testserver.MakeProjectPrivateFor(t, database, deps, "TEST", "alice")
	eventCount := func() int64 {
		return apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 or artifact_id = $2`, issue.Key, issue.PrimaryArtifactID)
	}
	before := eventCount()
	if before == 0 {
		t.Fatal("the fixture issue and document have no events")
	}

	for _, wrong := range []struct {
		name, version, query, code string
		body                       map[string]string
	}{
		{name: "v2 JSON selector", version: "v2", body: map[string]string{"asked_of": "alice"}, code: "INVALID_BODY"},
		{name: "v2 empty", version: "v2", query: "?asked_of=", code: "INVALID_QUERY"},
		{name: "v2 repeated", version: "v2", query: "?asked_of=alice&asked_of=bob", code: "INVALID_QUERY"},
		{name: "v2 whitespace", version: "v2", query: "?asked_of=%20", code: "ASSIGNEE_NOT_ALLOWED"},
		{name: "v2 unknown", version: "v2", query: "?asked_of=unknown", code: "ASSIGNEE_NOT_ALLOWED"},
		{name: "v2 unreadable", version: "v2", query: "?asked_of=bob", code: "ASSIGNEE_NOT_ALLOWED"},
		{name: "v1 JSON selector", version: "v1", body: map[string]string{"asked_of": "alice"}, code: "INVALID_BODY"},
		{name: "v1 query selector", version: "v1", query: "?asked_of=alice", code: "INVALID_QUERY"},
	} {
		t.Run(wrong.name, func(t *testing.T) {
			path := "/api/" + wrong.version + "/artifacts/" + issue.PrimaryArtifactID + "/approval-requests" + wrong.query
			var body any
			if wrong.body != nil {
				body = wrong.body
			}
			refused := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
			if refused.Code != http.StatusBadRequest || apitest.ResponseCode(t, refused) != wrong.code {
				t.Errorf("request approval: status=%d body=%s, want 400 %s", refused.Code, refused.Body, wrong.code)
			}
			if cards, openings := approvalOpenWrites(t, database, issue.Key); cards != 0 || openings != 0 {
				t.Errorf("refused request left %d cards and %d ask.opened events, want zero", cards, openings)
			}
			if after := eventCount(); after != before {
				t.Errorf("refused request changed the issue and document event count from %d to %d", before, after)
			}
		})
	}
	control := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests?asked_of=alice", nil, "alice")
	apitest.RequireTaken(t, "request approval for a person who reads the project", control, http.StatusCreated)
	if cards, openings := approvalOpenWrites(t, database, issue.Key); cards != 1 || openings != 1 {
		t.Errorf("accepted request left %d cards and %d ask.opened events, want one of each", cards, openings)
	}
	if after := eventCount(); after <= before {
		t.Errorf("accepted request left %d events, want more than %d", after, before)
	}
}

func TestApprovalRequestKeepsTheOpenRecipientUntilAnAuthorizedHandOn(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewInteractionHandler(t, nil)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Repeat approval", "Review the rollout.")
	const issuer, assignee, first, next = "bob", "alice", "bob", "alice"
	apitest.AssignIssue(t, handler, issue.Key, assignee)
	path := "/api/v2/artifacts/" + issue.PrimaryArtifactID + "/approval-requests"
	body := map[string]string{"summary": "Review the rollout."}
	const requestKey = "02412abc-f9e5-4a8e-84be-9dba21597838"

	create := apitest.KeyedRequest(t, handler, http.MethodPost, path+"?asked_of="+first, body, issuer, requestKey)
	apitest.RequireTaken(t, "open a request for Bob", create, http.StatusCreated)
	type approvalAnswer struct {
		Ask     *model.Ask `json:"ask"`
		Version int        `json:"version"`
	}
	opened := apitest.DecodeBody[approvalAnswer](t, create)
	if opened.Ask == nil || opened.Ask.ID == "" || opened.Ask.Author.ID != issuer || opened.Ask.WaitingOnPerson != first || opened.Version != 1 {
		t.Fatalf("first approval request = %+v, want an open ask from %s for %s at version 1", opened, issuer, first)
	}
	askID := opened.Ask.ID
	requireUnchanged := func(query, recipient string) {
		t.Helper()
		again := apitest.DispatchRequest(t, handler, http.MethodPost, path+query, body, issuer)
		apitest.RequireTaken(t, "repeat the request", again, http.StatusOK)
		reply := apitest.DecodeBody[approvalAnswer](t, again)
		if reply.Ask == nil || reply.Ask.ID != askID || reply.Ask.Author.ID != issuer ||
			reply.Ask.Author.Kind != opened.Ask.Author.Kind || reply.Ask.WaitingOnPerson != recipient ||
			reply.Ask.Approval == nil || reply.Ask.Approval.RequestedVersion != 1 || reply.Version != 1 {
			t.Fatalf("repeat = %+v, want ask %s from %s for %s at version 1", reply, askID, issuer, recipient)
		}
		requireApprovalAssignee(t, database, issue.Key, assignee)
	}
	apitest.RequireAnswerAgain(t, "replay the named request", create,
		apitest.KeyedRequest(t, handler, http.MethodPost, path+"?asked_of="+first, body, issuer, requestKey))
	reused := apitest.KeyedRequest(t, handler, http.MethodPost, path+"?asked_of="+next, body, issuer, requestKey)
	apitest.RequireRefused(t, reused, http.StatusUnprocessableEntity, "KEY_REUSED")
	requireUnchanged("", first)
	requireUnchanged("?asked_of=BoB", first)
	requireApprovalInbox(t, handler, first, askID, 1)
	requireApprovalInbox(t, handler, next, askID, 0)

	conflict := apitest.DispatchRequest(t, handler, http.MethodPost, path+"?asked_of="+next, body, issuer)
	apitest.RequireRefused(t, conflict, http.StatusConflict, "ASK_NOT_OPEN")
	transfer := "/api/v2/asks/" + askID
	move := map[string]any{"asked_of": next}
	agent := apitest.SessionRequest(t, handler, http.MethodPatch, transfer, move)
	apitest.RequireRefused(t, agent, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	requireUnchanged("", first)
	requireApprovalInbox(t, handler, first, askID, 1)
	requireApprovalInbox(t, handler, next, askID, 0)
	if events := apitest.AskEventPayloads(t, database, issue.Key); len(events["ask.opened"]) != 1 || len(events["ask.asked_of"]) != 0 {
		t.Fatalf("approval changes before hand-on: events=%v, want one opening and no transfer", events)
	}

	human := apitest.DispatchRequest(t, handler, http.MethodPatch, transfer, move, next)
	apitest.RequireTaken(t, "hand the card on as a person", human, http.StatusOK)
	requireUnchanged("", next)
	requireApprovalInbox(t, handler, first, askID, 0)
	requireApprovalInbox(t, handler, next, askID, 1)
	if events := apitest.AskEventPayloads(t, database, issue.Key); len(events["ask.opened"]) != 1 || len(events["ask.asked_of"]) != 1 {
		t.Fatalf("approval changes after hand-on: events=%v, want one opening and one transfer", events)
	}
	reviewPath := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/versions/1/reviews"
	review := map[string]any{"state": "approved", "reason": "I reviewed the rollout."}
	denied := apitest.SessionRequest(t, handler, http.MethodPost, reviewPath, review)
	apitest.RequireRefused(t, denied, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	if reviews := apitest.ListReviews(t, handler, issue.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("reviews after the denied request = %+v, want none", reviews)
	}
	reviewed := apitest.DispatchRequest(t, handler, http.MethodPost, reviewPath, review, next)
	apitest.RequireTaken(t, "approve the requested version as the person", reviewed, http.StatusCreated)
	if approval := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID).Approval; approval == nil ||
		approval.Version == nil || *approval.Version != 1 || approval.State != "approved" ||
		approval.By == nil || approval.By.ID != next {
		t.Fatalf("approval after hand-on = %+v, want version 1 approved by %s", approval, next)
	}
	requireApprovalInbox(t, handler, first, askID, 0)
	requireApprovalInbox(t, handler, next, askID, 0)
	satisfied := apitest.DispatchRequest(t, handler, http.MethodPost, path+"?asked_of="+first, body, issuer)
	apitest.RequireTaken(t, "request a version already approved", satisfied, http.StatusOK)
	if reply := apitest.DecodeBody[approvalAnswer](t, satisfied); reply.Ask != nil || reply.Version != 1 {
		t.Fatalf("approval request for an approved version = %+v, want version 1 with no ask", reply)
	}
	if cards, openings := approvalOpenWrites(t, database, issue.Key); cards != 1 || openings != 1 {
		t.Errorf("the approved version has %d cards and %d opening events, want the original only", cards, openings)
	}
}

func TestApprovalRequestOpensAnAskWhoseAnswerPinsAReviewToTheDocumentVersion(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approve me", "A spec")
	if got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); got.Approval == nil || got.Approval.State != "draft" || got.Approval.LatestVersion != 1 {
		t.Fatalf("fresh document approval = %#v, want draft at version 1", got.Approval)
	}

	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := apitest.DecodeBody[struct {
		Ask struct {
			ID       string `json:"id"`
			Kind     string `json:"kind"`
			Question string `json:"question"`
			Options  []struct {
				Label string `json:"label"`
			} `json:"options"`
			Approval struct {
				ArtifactID string `json:"artifact_id"`
				Version    int    `json:"version"`
			} `json:"approval"`
		} `json:"ask"`
		Version int `json:"version"`
	}](t, requested)
	if request.Ask.Kind != "approval" || len(request.Ask.Options) != 2 || request.Ask.Options[0].Label != "Approve" || request.Ask.Options[1].Label != "Request changes" || request.Ask.Approval.ArtifactID != issue.PrimaryArtifactID || request.Version != 1 {
		t.Fatalf("approval ask = %#v", request)
	}
	if got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); got.Approval.State != "awaiting" || got.Approval.AskID == nil || *got.Approval.AskID != request.Ask.ID {
		t.Fatalf("approval after request = %#v, want awaiting with the ask id", got.Approval)
	}
	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?project=TEST", nil, "alice")
	if !strings.Contains(inbox.Body.String(), `"kind":"approval"`) {
		t.Fatalf("inbox = %s, want the approval ask", inbox.Body.String())
	}
	again := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), request.Ask.ID) {
		t.Fatalf("repeat request: status=%d body=%s", again.Code, again.Body.String())
	}
	if edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+request.Ask.ID, map[string]any{"question": "Other", "actor": apitest.SessionActor()}); edited.Code != http.StatusConflict {
		t.Fatalf("edit approval ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	if agent := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.Ask.ID+"/answer", map[string]any{"selected": []string{"Approve"}, "actor": apitest.SessionActor()}); agent.Code < 400 {
		t.Fatalf("agent answered an approval ask: status=%d", agent.Code)
	}
	if noReason := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.Ask.ID+"/answer", map[string]any{"selected": []string{"Request changes"}}, "alice"); noReason.Code != http.StatusBadRequest {
		t.Fatalf("request changes without reason: status=%d body=%s", noReason.Code, noReason.Body.String())
	}
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.Ask.ID+"/answer", map[string]any{"selected": []string{"Approve"}}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("approve: status=%d body=%s", answered.Code, answered.Body.String())
	}
	got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID)
	if got.Approval.State != "approved" || got.Approval.Version == nil || *got.Approval.Version != 1 || got.Approval.By == nil || got.Approval.By.ID != "alice" || got.Approval.AskID == nil || *got.Approval.AskID != request.Ask.ID {
		t.Fatalf("approval after answer = %#v, want approved at v1 by alice via the ask", got.Approval)
	}
	events := apitest.IssueEvents(t, handler, issue.Key)
	var approvedPayload map[string]any
	for _, event := range events {
		if event.Type == "artifact.approved" {
			if err := json.Unmarshal(event.Payload, &approvedPayload); err != nil {
				t.Fatalf("decode artifact.approved: %v", err)
			}
		}
	}
	if approvedPayload == nil || approvedPayload["artifact_id"] != issue.PrimaryArtifactID || approvedPayload["version"] != float64(1) || approvedPayload["ask_id"] != request.Ask.ID || approvedPayload["name"] != "spec.md" {
		t.Fatalf("artifact.approved payload = %#v", approvedPayload)
	}

	satisfied := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if satisfied.Code != http.StatusOK || !strings.Contains(satisfied.Body.String(), `"ask":null`) || !strings.Contains(satisfied.Body.String(), `"state":"approved"`) {
		t.Fatalf("request on an approved document: status=%d body=%s", satisfied.Code, satisfied.Body.String())
	}
	if got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); got.Approval.State != "approved" {
		t.Fatalf("approval after a satisfied request = %#v, want still approved", got.Approval)
	}

	if _, err := apitest.ReplaceDocumentText(database, documentService, issue.PrimaryArtifactID, "A revised spec", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("revise document: %v", err)
	}
	if named := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "revised"}, "alice"); named.Code != http.StatusCreated {
		t.Fatalf("settle revised version: status=%d body=%s", named.Code, named.Body.String())
	}
	got = apitest.ReadApproval(t, handler, issue.PrimaryArtifactID)
	if got.Approval.State != "stale" || got.Approval.LatestVersion != 2 || *got.Approval.Version != 1 {
		t.Fatalf("approval after edit = %#v, want stale (approved v1, latest v2)", got.Approval)
	}

	header := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, "alice")
	if header.Code != http.StatusCreated {
		t.Fatalf("header approve: status=%d body=%s", header.Code, header.Body.String())
	}
	got = apitest.ReadApproval(t, handler, issue.PrimaryArtifactID)
	if got.Approval.State != "approved" || *got.Approval.Version != 2 || got.Approval.AskID != nil {
		t.Fatalf("approval after header approve = %#v, want approved v2 with no ask", got.Approval)
	}
	reviews := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews", nil, "alice")
	var history []struct {
		Version int    `json:"version"`
		State   string `json:"state"`
	}
	if err := json.NewDecoder(reviews.Body).Decode(&history); err != nil {
		t.Fatalf("decode reviews: %v", err)
	}
	if len(history) != 2 || history[0].Version != 2 || history[1].Version != 1 {
		t.Fatalf("review history = %#v, want v2 then v1", history)
	}
}

// An approval request's question carries the requester's summary of what the human is approving,
// within the ask cap at every version the request can reach. While the request waits on the human,
// a repeat with a different summary is refused and changes nothing, so the card the human is
// reading keeps its question and revision and an answer started from it is saved.
func TestApprovalRequestSummaryAndARepeatWithANewSummary(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	type approvalAsk struct {
		ID       string  `json:"id"`
		State    string  `json:"state"`
		Question string  `json:"question"`
		EditedAt *string `json:"edited_at"`
		Approval struct {
			Version          int `json:"version"`
			RequestedVersion int `json:"requested_version"`
		} `json:"approval"`
	}
	type requestResponse struct {
		Ask     approvalAsk `json:"ask"`
		Version int         `json:"version"`
	}
	request := func(artifactID string, summary *string) *httptest.ResponseRecorder {
		body := map[string]any{"actor": apitest.SessionActor()}
		if summary != nil {
			body["summary"] = *summary
		}
		return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/approval-requests", body)
	}

	plain := apitest.CreateInteractionIssue(t, handler, "TEST", "Unsummarised approval", "Another spec")
	unsummarised := request(plain.PrimaryArtifactID, nil)
	if unsummarised.Code != http.StatusCreated {
		t.Fatalf("request without a summary: status=%d body=%s", unsummarised.Code, unsummarised.Body.String())
	}
	if got := apitest.DecodeBody[requestResponse](t, unsummarised).Ask.Question; got != "Approve spec.md (version 1)?" {
		t.Fatalf("question without a summary = %q", got)
	}

	issue := apitest.CreateInteractionIssue(t, handler, "SUM", "Summarised approval", "A spec")
	for _, blank := range []string{"", " \n\t "} {
		if refused := request(issue.PrimaryArtifactID, &blank); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"SUMMARY_INPUT"`) {
			t.Fatalf("summary %q: status=%d body=%s", blank, refused.Code, refused.Body.String())
		}
	}
	atCap := strings.Repeat("é", 997)
	padded := "  " + atCap + "\n"
	over := padded + " "
	const overCap = "Shorten the summary to 1,000 characters or fewer"
	if refused := request(issue.PrimaryArtifactID, &over); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"CAP_EXCEEDED"`) || !strings.Contains(refused.Body.String(), overCap) {
		t.Fatalf("summary over the cap: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); got.Approval.State != "draft" {
		t.Fatalf("approval after refused requests = %#v, want draft with nothing opened", got.Approval)
	}
	first := request(issue.PrimaryArtifactID, &padded)
	if first.Code != http.StatusCreated {
		t.Fatalf("summary at the cap: status=%d body=%s", first.Code, first.Body.String())
	}
	opened := apitest.DecodeBody[requestResponse](t, first).Ask
	if opened.Question != "Approve spec.md (version 1)? "+atCap || opened.Approval.Version != 1 {
		t.Fatalf("summarised approval ask = %#v", opened)
	}

	other := "A different summary."
	reworded := request(issue.PrimaryArtifactID, &other)
	if reworded.Code != http.StatusConflict || !strings.Contains(reworded.Body.String(), `"code":"APPROVAL_WAITS_ON_HUMAN"`) {
		t.Fatalf("a different summary while the request waits on the human: status=%d body=%s", reworded.Code, reworded.Body.String())
	}
	if shown := apitest.ReadAskDetail(t, handler, opened.ID); shown.Question != opened.Question || shown.EditedAt != nil || shown.WaitingOn != "human" {
		t.Fatalf("ask after a refused rewording = %#v, want %q unedited and waiting on the human", shown, opened.Question)
	}
	if counts := apitest.AskEventCounts(t, handler, issue.Key, opened.ID); counts["ask.opened"] != 1 || counts["ask.edited"] != 0 || counts["ask.handed_back"] != 0 {
		t.Fatalf("ask events after a refused rewording = %#v, want the opening alone", counts)
	}
	if refused := request(issue.PrimaryArtifactID, &over); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), overCap) {
		t.Fatalf("summary over the cap on a repeat at the same version: status=%d body=%s", refused.Code, refused.Body.String())
	}

	if approved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+opened.ID+"/answer", map[string]any{
		"selected": []string{"Approve"}, "expected_edited_at": opened.EditedAt,
	}, "alice"); approved.Code != http.StatusOK {
		t.Fatalf("approve version 1 from the card shown before the repeat: status=%d body=%s", approved.Code, approved.Body.String())
	}

	if refused := request(issue.PrimaryArtifactID, &over); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), overCap) {
		t.Fatalf("summary over the cap on an approved document: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if satisfied := request(issue.PrimaryArtifactID, &other); satisfied.Code != http.StatusOK || !strings.Contains(satisfied.Body.String(), `"ask":null`) || !strings.Contains(satisfied.Body.String(), `"state":"approved"`) {
		t.Fatalf("request on an approved document: status=%d body=%s", satisfied.Code, satisfied.Body.String())
	}
}

func approvalOf(name string, version int) []model.AskApprovalDocument {
	return []model.AskApprovalDocument{{ArtifactID: "artifact-1", Name: name, Version: version, RequestedVersion: version}}
}

// A version move rebuilds an approval request's question at the document's new version without
// asking again, so the summary is budgeted against the longest version a request can reach: the
// longest summary the route accepts keeps the ask's question and options within the ask bound
// however many digits the version gains, and that budget is the tightest that does.
func TestTheLongestAcceptedSummaryFitsTheBoundAtEveryVersion(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"spec.md", "a", strings.Repeat("n", 100)} {
		for _, requested := range []int{1, 9, 12345} {
			refused := sort.Search(contracts.DispatchEventBodyMax+2, func(length int) bool {
				return documents.RefuseLongSummaryForTest(approvalOf(name, requested), strings.Repeat("é", length)) != nil
			})
			limit := refused - 1
			summary := strings.Repeat("é", limit)
			if err := documents.RefuseLongSummaryForTest(approvalOf(name, requested), summary+"é"); err == nil {
				t.Fatalf("%s at version %d: one past the %d-unit limit = %v, want CAP_EXCEEDED", name, requested, limit, err)
			}
			for boundary := 9; boundary < documents.MaxApprovalVersionForTest; boundary = boundary*10 + 9 {
				moved := asks.ApprovalQuestion(approvalOf(name, boundary+1), summary)
				if units := asks.WordingUnits(moved, asking.ApprovalOptions); units > contracts.DispatchEventBodyMax {
					t.Fatalf("%s requested at version %d, moved to %d: question and options are %d units, past the %d bound", name, requested, boundary+1, units, contracts.DispatchEventBodyMax)
				}
			}
			longest := asks.ApprovalQuestion(approvalOf(name, documents.MaxApprovalVersionForTest), summary)
			if units := asks.WordingUnits(longest, asking.ApprovalOptions); units != contracts.DispatchEventBodyMax {
				t.Fatalf("%s requested at version %d, moved to the longest version: question and options are %d units, want exactly the %d bound", name, requested, units, contracts.DispatchEventBodyMax)
			}
		}
	}
}

// The longest summary the route accepts at version 1 still fits the ask bound once a version
// move rebuilds the question at version 10, whose number is one character longer.
func TestAVersionMoveKeepsTheLongestAcceptedSummaryWithinTheAskBound(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Long summary", "A spec")
	request := func(summary string) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
			map[string]any{"actor": apitest.SessionActor(), "summary": summary})
	}
	summary := strings.Repeat("é", 1000)
	requested := request(summary)
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval with the longest summary: status=%d body=%s", requested.Code, requested.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select v.artifact_id, n, v.markdown, '[]'
		from artifact_versions v, generate_series(2, 9) n
		where v.artifact_id = $1 and v.number = 1
	`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("write versions 2 to 9: %v", err)
	}
	if named := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "revised"}, "alice"); named.Code != http.StatusCreated {
		t.Fatalf("name version 10: status=%d body=%s", named.Code, named.Body.String())
	}
	moved := apitest.ReadAskDetail(t, handler, askID)
	if moved.Question != "Approve spec.md (version 10)? "+summary {
		t.Fatalf("moved question = %q, want version 10 with the summary unchanged", moved.Question)
	}
	if units := asks.WordingUnits(moved.Question, asking.ApprovalOptions); units > contracts.DispatchEventBodyMax {
		t.Fatalf("the moved question and its options are %d units, past the %d-unit ask bound", units, contracts.DispatchEventBodyMax)
	}
}

func TestEditedLegacyTableCellPipeDocumentStalesApproval(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approved table", "| header |\n| :--- |\n| `one\\|two` |\n")
	approved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]string{"state": "approved"}, "alice")
	if approved.Code != http.StatusCreated {
		t.Fatalf("approve document: status=%d body=%s", approved.Code, approved.Body.String())
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
	`, issue.PrimaryArtifactID, "| header |\n| :--- |\n| `one|two` |\n"); err != nil {
		t.Fatalf("seed legacy canonical markdown: %v", err)
	}
	if _, err := apitest.ReplaceDocumentText(database, documentService, issue.PrimaryArtifactID, "| header |\n| :--- |\n| `one\\|three` |\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("edit legacy document: %v", err)
	}
	if named := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "human edit"}, "alice"); named.Code != http.StatusCreated {
		t.Fatalf("record human version: status=%d body=%s", named.Code, named.Body.String())
	}
	got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID)
	if got.Approval == nil || got.Approval.State != "stale" || got.Approval.LatestVersion != 2 || got.Approval.Version == nil || *got.Approval.Version != 1 {
		t.Fatalf("approval after editing legacy table = %#v, want stale review v1 at latest v2", got.Approval)
	}
}

// If this test fails because it is brittle, delete it.
func TestHeaderChangesRequestedAnswersTheOpenApprovalAskAndNeedsAReason(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Needs work", "A spec")
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID

	if missing := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{"state": "changes_requested"}, "alice"); missing.Code != http.StatusBadRequest {
		t.Fatalf("changes requested without reason: status=%d body=%s", missing.Code, missing.Body.String())
	}
	if agent := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved", "actor": apitest.SessionActor()}); agent.Code < 400 {
		t.Fatalf("agent wrote a review: status=%d", agent.Code)
	}
	review := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{"state": "changes_requested", "reason": "Name the rollback path."}, "alice")
	if review.Code != http.StatusCreated {
		t.Fatalf("request changes: status=%d body=%s", review.Code, review.Body.String())
	}
	got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID)
	if got.Approval.State != "changes_requested" || got.Approval.Reason == nil || *got.Approval.Reason != "Name the rollback path." || got.Approval.AskID == nil || *got.Approval.AskID != askID {
		t.Fatalf("approval = %#v, want changes_requested with the reason, via the open ask", got.Approval)
	}
	ask := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	if !strings.Contains(ask.Body.String(), `"state":"answered"`) || !strings.Contains(ask.Body.String(), `"selected":["Request changes"]`) {
		t.Fatalf("approval ask after header review = %s, want answered with Request changes", ask.Body.String())
	}
	log := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if !strings.Contains(log.Body.String(), `"type":"artifact.changes_requested"`) || !strings.Contains(log.Body.String(), `"reason":"Name the rollback path."`) {
		t.Fatalf("events = %s, want artifact.changes_requested with the reason", log.Body.String())
	}
}

func specMovedToVersionTwo(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Review a version", "A spec")
	if _, err := apitest.ReplaceDocumentText(database, documentService, issue.PrimaryArtifactID, "A revised spec", model.Actor{Kind: "session", ID: "session-0123456789abcdef"}); err != nil {
		t.Fatalf("revise document: %v", err)
	}
	if named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]string{"summary": "revised"}, "alice"); named.Code != http.StatusCreated {
		t.Fatalf("settle revised version: status=%d body=%s", named.Code, named.Body.String())
	}
	return handler, issue.Key, issue.PrimaryArtifactID
}

func approvalShown(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	encoded, err := json.Marshal(apitest.ReadApproval(t, handler, artifactID).Approval)
	if err != nil {
		t.Fatalf("encode the approval: %v", err)
	}
	return string(encoded)
}

// A review that names the version its reviewer read records it only when it is the version the
// review would record, which with no approval request open is the latest settled version. A
// version the document has moved past is refused 409 REVIEW_VERSION_MOVED, naming the version to
// read, and nothing is written - no review, no event, the approval as it was - so `dispatch
// review --version 1` never records version 2 in a person's name.
func TestAReviewNamingAVersionRecordsOnlyTheVersionTheReviewWouldRecord(t *testing.T) {
	t.Parallel()
	handler, issueKey, artifactID := specMovedToVersionTwo(t)
	reviewEvents := func() []string {
		t.Helper()
		var written []string
		for _, event := range apitest.IssueEvents(t, handler, issueKey) {
			if event.Type != "artifact.approved" && event.Type != "artifact.changes_requested" {
				continue
			}
			var payload struct {
				ArtifactID string `json:"artifact_id"`
				Version    int    `json:"version"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatalf("decode %s payload: %v", event.Type, err)
			}
			if payload.ArtifactID == artifactID {
				written = append(written, event.Type+" at version "+strconv.Itoa(payload.Version))
			}
		}
		return written
	}
	approvalBefore := approvalShown(t, handler, artifactID)
	eventsBefore := len(apitest.IssueEvents(t, handler, issueKey))

	for _, review := range []struct {
		state  string
		reason string
	}{
		{state: "approved"},
		{state: "changes_requested", reason: "Name the rollback path."},
	} {
		moved := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.VersionReviewPath(artifactID, "1"), map[string]any{"state": review.state, "reason": review.reason}, "alice")
		code, _ := testserver.RefusalOf(t, moved)
		if moved.Code != http.StatusConflict || code != "REVIEW_VERSION_MOVED" {
			t.Fatalf("%s naming version 1 of a document at version 2: status=%d body=%s, want 409 REVIEW_VERSION_MOVED naming version 2", review.state, moved.Code, moved.Body.String())
		}
	}
	if reviews := apitest.ListReviews(t, handler, artifactID); len(reviews) != 0 {
		t.Fatalf("reviews after the refusals = %#v, want none", reviews)
	}
	if appended := len(apitest.IssueEvents(t, handler, issueKey)) - eventsBefore; appended != 0 {
		t.Fatalf("the refused reviews appended %d events, want none", appended)
	}
	if approval := approvalShown(t, handler, artifactID); approval != approvalBefore {
		t.Fatalf("approval after the refusals = %s, want it unchanged from %s", approval, approvalBefore)
	}

	matched := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.VersionReviewPath(artifactID, "2"), map[string]any{"state": "approved"}, "alice")
	if matched.Code != http.StatusCreated {
		t.Fatalf("review naming version 2: status=%d body=%s", matched.Code, matched.Body.String())
	}
	if review := apitest.DecodeBody[model.ArtifactReview](t, matched); review.Version != 2 || review.State != "approved" || review.Actor.ID != "alice" || review.AskID != nil {
		t.Fatalf("review = %#v, want alice's approval of version 2 answering no ask", review)
	}
	if reviews := apitest.ListReviews(t, handler, artifactID); len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" {
		t.Fatalf("reviews = %#v, want the one approval of version 2", reviews)
	}
	if written := reviewEvents(); len(written) != 1 || written[0] != "artifact.approved at version 2" {
		t.Fatalf("review events = %v, want the one artifact.approved at version 2", written)
	}
	if got := apitest.ReadApproval(t, handler, artifactID); got.Approval == nil || got.Approval.State != "approved" || got.Approval.Version == nil || *got.Approval.Version != 2 {
		t.Fatalf("approval = %#v, want approved at version 2", got.Approval)
	}
}

// A {number} that is no version of any document, whether zero, a negative number or a word, is
// refused 400 INVALID_REVIEW before the document is read, and nothing is written.
// If this test fails because it is brittle, delete it.
func TestAReviewNamingNoVersionOfTheDocumentIsRefusedWithNothingWritten(t *testing.T) {
	t.Parallel()
	handler, issueKey, artifactID := specMovedToVersionTwo(t)
	approvalBefore := approvalShown(t, handler, artifactID)
	eventsBefore := len(apitest.IssueEvents(t, handler, issueKey))

	for _, number := range []string{"0", "-1", "two"} {
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.VersionReviewPath(artifactID, number), map[string]any{"state": "approved"}, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_REVIEW" {
			t.Fatalf("review naming version %q: status=%d body=%s, want 400 INVALID_REVIEW", number, refused.Code, refused.Body.String())
		}
	}
	if reviews := apitest.ListReviews(t, handler, artifactID); len(reviews) != 0 {
		t.Fatalf("reviews after the refusals = %#v, want none", reviews)
	}
	if appended := len(apitest.IssueEvents(t, handler, issueKey)) - eventsBefore; appended != 0 {
		t.Fatalf("the refused reviews appended %d events, want none", appended)
	}
	if approval := approvalShown(t, handler, artifactID); approval != approvalBefore {
		t.Fatalf("approval after the refusals = %s, want it unchanged from %s", approval, approvalBefore)
	}
}

// The version a review names is read only once the credential is known to be that of a person who
// may review (recordArtifactReview), so a caller who may not review is told that, and never that
// its {number} is no version. A credential without the person scope - a machine's broker token
// that names no person, or a personal token holding no scope - and a person's broker token on a
// machine, which holds the person scope and never approve (brokerTokenActor), are each refused 403
// OAUTH_SCOPE_REQUIRED by the row's caller gate (GateCallerRule), which runs before the handler.
// The person's broker token is refused the same on POST /api/v2/artifacts/{id}/reviews, the
// /api/v2 route that answers this one, with the version in its body, before its decoder reads it.
// A personal token of the same person holding approve
// passes that gate and is refused 400 INVALID_REVIEW, so the number check is live for the callers
// the 403 turned away. None of them writes a review.
func TestAReviewByACallerWhoMayNotReviewIsRefusedForItsCredentialBeforeItsNumber(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const personToken = "a-person-token-that-would-review"
	rig.Broker.Says(personToken, apitest.PersonScopedTokenAnswer(caller.Jkt))
	const machineToken = "a-machine-token-naming-no-person"
	rig.Broker.Says(machineToken, apitest.ServiceOnlyToken(caller.Jkt))
	unscoped := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson)
	reviewer := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson, model.ScopePerson, model.ScopeApprove)

	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "REV", "name": "Reviews",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "REV", "title": "Reviewed by callers who may not review", "spec": "# Spec\n\nA passage.",
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", issue.Code, issue.Body.String())
	}
	artifactID := apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, issue).PrimaryArtifactID
	body := map[string]any{"state": "approved"}

	for _, number := range []string{"0", "two"} {
		path := apitest.VersionReviewPath(artifactID, number)
		var version any = number
		if whole, err := strconv.Atoi(number); err == nil {
			version = whole
		}
		for _, row := range []struct {
			caller string
			send   func() *httptest.ResponseRecorder
			code   string
		}{
			{
				caller: "a machine's broker token naming no person",
				send: func() *httptest.ResponseRecorder {
					return rig.Serve(caller.Presenting(t, http.MethodPost, path, machineToken, body))
				},
				code: apicode.OAuthScopeRequired.V1Name(),
			},
			{
				caller: "a personal token holding no scope",
				send: func() *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, rig.Handler, http.MethodPost, path, body, unscoped)
				},
				code: apicode.OAuthScopeRequired.V1Name(),
			},
			{
				caller: "a person's broker token on a machine, which never holds approve",
				send: func() *httptest.ResponseRecorder {
					return rig.Serve(caller.Presenting(t, http.MethodPost, path, personToken, body))
				},
				code: apicode.OAuthScopeRequired.V1Name(),
			},
			{
				caller: "a person's broker token on the /api/v2 route that answers this one",
				send: func() *httptest.ResponseRecorder {
					return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/reviews", personToken,
						map[string]any{"state": "approved", "version": version}))
				},
				code: apicode.OAuthScopeRequired.V1Name(),
			},
		} {
			refused := row.send()
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != row.code {
				t.Fatalf("%s reviewing version %q: status=%d body=%s, want 403 %s", row.caller, number, refused.Code, refused.Body.String(), row.code)
			}
		}
		live := apitest.AgentRequest(t, rig.Handler, http.MethodPost, path, body, reviewer)
		if code, _ := testserver.RefusalOf(t, live); live.Code != http.StatusBadRequest || code != "INVALID_REVIEW" {
			t.Fatalf("the person's own personal token holding approve reviewing version %q: status=%d body=%s, want 400 INVALID_REVIEW", number, live.Code, live.Body.String())
		}
	}
	if reviews := apitest.ListReviews(t, rig.Handler, artifactID); len(reviews) != 0 {
		t.Fatalf("reviews after the refusals = %#v, want none", reviews)
	}
}

// With an approval request open, the review answers it at the version the request names for the
// document, so that is the version a review naming one must name. Every route that writes a
// version moves the open request to it (TestANewVersionMovesTheOpenApprovalAsk), so the two part
// only for a version written straight into artifact_versions, as an older build wrote one; that
// row holds them apart here, and the review is held to the request's version, not the latest. A
// refused review leaves the request open and unanswered, writes no review and appends no event.
func TestAReviewUnderAnOpenRequestMustNameTheVersionTheRequestNames(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Review under a request", "A spec")
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select artifact_id, 2, markdown, authors from artifact_versions where artifact_id = $1 and number = 1
	`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("write version 2 as an older build would: %v", err)
	}
	askState := func() string {
		t.Helper()
		return apitest.DecodeBody[struct {
			Ask struct {
				State string `json:"state"`
			} `json:"ask"`
		}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")).Ask.State
	}
	approvalBefore := approvalShown(t, handler, issue.PrimaryArtifactID)
	eventsBefore := len(apitest.IssueEvents(t, handler, issue.Key))

	latest := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.VersionReviewPath(issue.PrimaryArtifactID, "2"), map[string]any{"state": "approved"}, "alice")
	code, _ := testserver.RefusalOf(t, latest)
	if latest.Code != http.StatusConflict || code != "REVIEW_VERSION_MOVED" {
		t.Fatalf("review naming the latest version under a request for version 1: status=%d body=%s, want 409 REVIEW_VERSION_MOVED naming version 1", latest.Code, latest.Body.String())
	}
	if reviews := apitest.ListReviews(t, handler, issue.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("reviews after the refusal = %#v, want none", reviews)
	}
	if state := askState(); state != "open" {
		t.Fatalf("approval request after the refusal is %s, want it still open", state)
	}
	if appended := len(apitest.IssueEvents(t, handler, issue.Key)) - eventsBefore; appended != 0 {
		t.Fatalf("the refused review appended %d events, want none", appended)
	}
	if approval := approvalShown(t, handler, issue.PrimaryArtifactID); approval != approvalBefore {
		t.Fatalf("approval after the refusal = %s, want it unchanged from %s", approval, approvalBefore)
	}

	answered := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.VersionReviewPath(issue.PrimaryArtifactID, "1"), map[string]any{"state": "approved"}, "alice")
	if answered.Code != http.StatusCreated {
		t.Fatalf("review naming the request's version: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if review := apitest.DecodeBody[model.ArtifactReview](t, answered); review.Version != 1 || review.State != "approved" || review.AskID == nil || *review.AskID != askID {
		t.Fatalf("review = %#v, want an approval of version 1 answering %s", review, askID)
	}
	if state := askState(); state != "answered" {
		t.Fatalf("approval request after the review is %s, want it answered", state)
	}
	if counts := apitest.AskEventCounts(t, handler, issue.Key, askID); counts["ask.answered"] != 1 || counts["artifact.approved"] != 1 {
		t.Fatalf("events of the request after the review = %#v, want it answered once and one approval carrying it", counts)
	}
}

// An architect writes a spec whose decisions are ask blocks and a human approves it straight
// away. Settlement indexes those blocks seconds later, over words nobody has touched since. A
// version minted for that indexing staled an approval a human had just given and closed Legion's
// design gate with nothing in the event log to explain it (LEGION-273); the approval carry would
// now carry the approval to it instead, a version and an artifact.approved event nothing explains,
// so settlement mints none and the approval stays at the version the human approved.
func TestApprovedSpecStaysApprovedThroughItsAskBlockSettlement(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approve the decisions", "Context\n\n"+apitest.TransportAsk)
	approved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, "alice")
	if approved.Code != http.StatusCreated {
		t.Fatalf("approve the spec: status=%d body=%s", approved.Code, approved.Body.String())
	}
	if got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); got.Approval.State != "approved" || got.Approval.LatestVersion != 1 {
		t.Fatalf("approval of the spec as written = %#v, want approved at version 1", got.Approval)
	}

	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "decision", "Which transport?")
	got := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID)
	if got.Approval.State != "approved" || got.Approval.LatestVersion != 1 || got.Approval.Version == nil || *got.Approval.Version != 1 {
		t.Fatalf("approval after the settlement that indexed the block = %#v, want it still approved at version 1", got.Approval)
	}
}

// Each review keeps the sequence of the artifact.* event it appended on its issue, and the
// approval read returns the latest review's as `seq` beside its `at`, which equals the event's own
// created_at: one transaction writes both. A person who requests changes twice with the same
// reason at one version writes two reviews the read tells apart by their sequences. A review
// recorded before Dispatch kept the sequence reads with its `at` and no `seq`.
func TestTheApprovalReadNamesTheLatestReviewsEventSequence(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Review twice", "A spec")
	type sequencedRead struct {
		Approval struct {
			State string  `json:"state"`
			At    *string `json:"at"`
			Seq   *int64  `json:"seq"`
		} `json:"approval"`
	}
	type reviewEvent struct {
		Seq       int64     `json:"seq"`
		Type      string    `json:"type"`
		CreatedAt time.Time `json:"created_at"`
	}
	latestReviewEvent := func() reviewEvent {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?order=desc&limit=1", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
		}
		events := apitest.DecodeBody[[]reviewEvent](t, response)
		if len(events) != 1 || events[0].Type != "artifact.changes_requested" {
			t.Fatalf("newest event = %#v, want the review's artifact.changes_requested", events)
		}
		return events[0]
	}
	var seqs []int64
	for range 2 {
		review := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews",
			map[string]any{"state": "changes_requested", "reason": "Name the rollback path."}, "alice")
		if review.Code != http.StatusCreated {
			t.Fatalf("request changes: status=%d body=%s", review.Code, review.Body.String())
		}
		event := latestReviewEvent()
		read := apitest.DecodeBody[sequencedRead](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice"))
		if read.Approval.State != "changes_requested" || read.Approval.Seq == nil || *read.Approval.Seq != event.Seq {
			t.Fatalf("approval = %#v, want changes_requested naming its event's sequence %d", read.Approval, event.Seq)
		}
		at, err := time.Parse(time.RFC3339Nano, *read.Approval.At)
		if err != nil || !at.Equal(event.CreatedAt) {
			t.Fatalf("approval at = %v (%v), want its event's created_at %s", read.Approval.At, err, event.CreatedAt)
		}
		seqs = append(seqs, event.Seq)
	}
	if seqs[1] <= seqs[0] {
		t.Fatalf("review sequences = %v, want the second review's later than the first's", seqs)
	}

	if _, err := database.Pool.Exec(context.Background(), `update artifact_reviews set event_seq = null where artifact_id = $1`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("clear the reviews' sequences: %v", err)
	}
	read := apitest.DecodeBody[sequencedRead](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice"))
	if read.Approval.Seq != nil || read.Approval.At == nil {
		t.Fatalf("approval of a review with no recorded sequence = %#v, want its at and no seq", read.Approval)
	}
}

// The approval read names the review whose event committed last, not the one whose transaction
// started last. Two reviews are written here as two real transactions: the second begins first and
// takes the document owner's lock after the first commits, so it carries the earlier created_at
// (its transaction's start) and the later event sequence. The read must name it, since every
// reader of the approval — the Legion daemon's design gate above all — decides from the newest
// review.
func TestTheApprovalReadNamesTheReviewThatCommittedLast(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Review order", "A spec")
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice"))
	ctx := context.Background()
	delayed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the delayed review's transaction: %v", err)
	}
	defer func() { _ = delayed.Rollback(ctx) }()
	if _, err := delayed.Exec(ctx, "select now()"); err != nil {
		t.Fatalf("start the delayed review's transaction clock: %v", err)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "Name the rollback path."}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("request changes: status=%d body=%s", response.Code, response.Body.String())
	}
	first := apitest.DecodeBody[model.ArtifactReview](t, response)
	reason := "And name who runs the restore."
	second, event, err := apitest.WriteReviewInTx(ctx, delayed, deps.Events, artifact, first.Version, "changes_requested",
		docs.ReviewKindPerson, model.Actor{Kind: "user", ID: "alice"}, &reason, nil)
	if err != nil {
		t.Fatalf("write the delayed review: %v", err)
	}
	if err := delayed.Commit(ctx); err != nil {
		t.Fatalf("commit the delayed review: %v", err)
	}
	var firstSeq int64
	if err := database.Pool.QueryRow(ctx, `select event_seq from artifact_reviews where id = $1`, first.ID).Scan(&firstSeq); err != nil {
		t.Fatalf("read the first review's sequence: %v", err)
	}
	if !second.CreatedAt.Before(first.CreatedAt) || second.EventSeq == nil || *second.EventSeq <= firstSeq {
		t.Fatalf("delayed review at=%s seq=%v, first at=%s seq=%d; want the delayed one earlier in time and later in sequence",
			second.CreatedAt, second.EventSeq, first.CreatedAt, firstSeq)
	}
	type orderedRead struct {
		Approval struct {
			Reason *string `json:"reason"`
			Seq    *int64  `json:"seq"`
		} `json:"approval"`
	}
	got := apitest.DecodeBody[orderedRead](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice"))
	if got.Approval.Seq == nil || *got.Approval.Seq != int64(event.Seq) || got.Approval.Reason == nil || *got.Approval.Reason != reason {
		t.Fatalf("approval = %#v, want the review that committed last (sequence %d, reason %q)", got.Approval, event.Seq, reason)
	}
	listed := apitest.DocumentReviews(t, handler, issue.PrimaryArtifactID)
	if len(listed) != 2 || listed[0].ID != second.ID || listed[1].ID != first.ID {
		ids := make([]string, len(listed))
		for i, review := range listed {
			ids[i] = review.ID
		}
		t.Fatalf("reviews listed %v, want the delayed review %s, which committed last, before %s", ids, second.ID, first.ID)
	}
}

// All three review routes carry the body session on the person's act, as an answer does.
// The review, its event and the approval answer must agree; a direct person's review has no act.
func TestAReviewBodyNamesTheActingSessionWithoutChangingThePerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	personal := apitest.MintPersonalToken(t, rig.Handler, "alice", apitest.ActingTokenName, nil)
	for _, route := range []struct {
		name, project, prefix string
		versioned             bool
	}{
		{"unversioned", "RAA", "/api/v1", false},
		{"versioned", "RAB", "/api/v1", true},
		{"v2", "RAC", "/api/v2", false},
	} {
		t.Run(route.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, rig.Handler, route.project, "The review names its agent", "A spec")
			path := route.prefix + "/artifacts/" + issue.PrimaryArtifactID + "/reviews"
			if route.versioned {
				path = apitest.VersionReviewPath(issue.PrimaryArtifactID, "1")
			}
			body := func(session string) map[string]any {
				input := map[string]any{
					"state": "approved",
					"actor": map[string]any{"kind": "session", "id": session, "owner": "mallory", "proven": true},
				}
				if route.prefix == "/api/v2" {
					input["version"] = 1
				}
				return input
			}
			before := len(apitest.IssueEvents(t, rig.Handler, issue.Key))
			refused := rig.Send(t, rig.ApproveOnly, http.MethodPost, path, body("another-session"))
			if refused.Code != http.StatusForbidden || apitest.ResponseCode(t, refused) != "ACTOR_SESSION_MISMATCH" {
				t.Fatalf("review naming another session: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH", refused.Code, refused.Body.String())
			}
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused)
			if strings.Contains(refusal.Error, apitest.BrokerTestSession) {
				t.Fatalf("refusal = %+v, want it without naming %s", refusal, apitest.BrokerTestSession)
			}
			if reviews := apitest.ListReviews(t, rig.Handler, issue.PrimaryArtifactID); len(reviews) != 0 {
				t.Fatalf("the refused review wrote reviews: %+v", reviews)
			}
			if after := len(apitest.IssueEvents(t, rig.Handler, issue.Key)); after != before {
				t.Fatalf("the refused review appended %d events", after-before)
			}
			refused = rig.Send(t, rig.Person, http.MethodPost, path, body(apitest.BrokerTestSession))
			testserver.AssertScopeRefused(t, "a body session without approve", refused, model.ScopeApprove)

			requested := apitest.SessionRequest(t, rig.Handler, http.MethodPost,
				"/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
				map[string]any{"actor": apitest.SessionActor()})
			if requested.Code != http.StatusCreated {
				t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
			}
			request := apitest.DecodeBody[struct {
				Ask model.Ask `json:"ask"`
			}](t, requested)
			reviewed := apitest.AgentRequest(t, rig.Handler, http.MethodPost, path, body(apitest.ActingSession), personal.Token)
			if reviewed.Code != http.StatusCreated {
				t.Fatalf("review with the session in the body: status=%d body=%s", reviewed.Code, reviewed.Body.String())
			}
			review := apitest.DecodeBody[model.ArtifactReview](t, reviewed)
			if review.AskID == nil || *review.AskID != request.Ask.ID {
				t.Fatalf("review = %+v, want it to answer approval ask %s", review, request.Ask.ID)
			}
			for what, actor := range map[string]model.Actor{
				"the review":          review.Actor,
				"the stored review":   apitest.ListReviews(t, rig.Handler, issue.PrimaryArtifactID)[0].Actor,
				"the review event":    apitest.NewestEventActor(t, rig.Handler, issue.Key, "artifact.approved"),
				"the approval answer": apitest.LatestAskEventActor(t, rig.Database, request.Ask.ID, "ask.answered"),
			} {
				apitest.RequirePersonActor(t, what, actor, "alice")
				apitest.RequireActingToken(t, what, actor.Act, apitest.ActingSession, personal, model.ScopePerson, model.ScopeApprove)
				if actor.Act.SessionProven {
					t.Fatalf("%s proved a session the body alone named", what)
				}
			}
			apitest.RequireActingToken(t, "the stored approval answer", apitest.StoredAskAnswer(t, rig.Database, request.Ask.ID).Act,
				apitest.ActingSession, personal, model.ScopePerson, model.ScopeApprove)

			agreed := rig.Send(t, rig.ApproveOnly, http.MethodPost, path, body(apitest.BrokerTestSession))
			if agreed.Code != http.StatusCreated {
				t.Fatalf("review naming the credential's own session: status=%d body=%s", agreed.Code, agreed.Body.String())
			}
			brokerReview := apitest.DecodeBody[model.ArtifactReview](t, agreed)
			apitest.RequirePersonActor(t, "the broker review", brokerReview.Actor, apitest.BrokerTestPerson)
			if act := brokerReview.Actor.Act; act == nil || act.Session != apitest.BrokerTestSession || !act.SessionProven {
				t.Fatalf("broker review's act = %+v, want its proven session %s", act, apitest.BrokerTestSession)
			}

			for _, supplied := range []bool{false, true} {
				direct := body(apitest.ActingSession)
				if !supplied {
					delete(direct, "actor")
				}
				reviewed = apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, direct, "alice")
				if reviewed.Code != http.StatusCreated {
					t.Fatalf("direct review (body actor %t): status=%d body=%s", supplied, reviewed.Code, reviewed.Body.String())
				}
				directReview := apitest.DecodeBody[model.ArtifactReview](t, reviewed)
				apitest.RequirePersonActor(t, "the direct review", directReview.Actor, "alice")
				if directReview.Actor.Act != nil {
					t.Fatalf("the direct review carries an act: %+v", directReview.Actor.Act)
				}
			}
		})
	}
}
