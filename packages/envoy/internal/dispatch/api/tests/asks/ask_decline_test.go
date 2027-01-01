//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireNotDeclinable(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusConflict {
		t.Fatalf("%s: status=%d body=%s, want 409", what, response.Code, response.Body.String())
	}
	body := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if body.Code != "ASK_NOT_DECLINABLE" {
		t.Fatalf("%s: the refusal = %+v, want ASK_NOT_DECLINABLE", what, body)
	}
	if !strings.Contains(body.Error, docs.ApprovalOptionApprove) || !strings.Contains(body.Error, docs.ApprovalOptionRequestChanges) {
		t.Fatalf("%s: the refusal says %q, want it to name %q and %q",
			what, body.Error, docs.ApprovalOptionApprove, docs.ApprovalOptionRequestChanges)
	}
}

func TestOnlyAPersonScopeRecordsADeclineAndNeverOnAnApprovalRequest(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "DEC", "Declining a question", "A spec")
	note := "I have no view on this."

	scopeless := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport, asked of a scopeless caller?")
	refused := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+scopeless+"/state", map[string]any{"state": "declined", "reason": note})
	if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.OAuthScopeRequired.Name() {
		t.Fatalf("a decline by the shared token: status=%d body=%s, want 403 %s", refused.Code, refused.Body.String(), apicode.OAuthScopeRequired.Name())
	}
	apitest.RequireAskState(t, database, "after the shared token's decline", scopeless, "open")

	browser := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport, asked of a browser?")
	if declined := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+browser+"/state",
		map[string]any{"state": "declined", "reason": note}, "alice"); declined.Code != http.StatusOK {
		t.Fatalf("a person's decline: status=%d body=%s", declined.Code, declined.Body.String())
	}
	apitest.RequireAskState(t, database, "after the person's decline", browser, "resolved")

	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	byAgent := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport, asked of an agent?")
	if declined := apitest.AgentRequest(t, handler, http.MethodPut,
		"/api/v2/asks/"+byAgent+"/state", map[string]any{
			"state": "declined", "reason": note, "actor": map[string]any{"kind": "session", "id": apitest.ActingSession},
		}, token.Token); declined.Code != http.StatusOK {
		t.Fatalf("a decline with the person's own token: status=%d body=%s", declined.Code, declined.Body.String())
	}
	resolution := apitest.StoredAskResolution(t, database, byAgent)
	apitest.RequirePersonActor(t, "the stored resolution's", resolution.Actor, "alice")
	apitest.RequireActingToken(t, "the stored resolution's", resolution.Actor.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)
	apitest.RequirePersonActor(t, "the ask.resolved event's", apitest.LatestAskEventActor(t, database, byAgent, "ask.resolved"), "alice")

	approval := testserver.OpenApprovalAsk(t, handler, issue.PrimaryArtifactID)
	requireNotDeclinable(t, "a person's decline of an approval request",
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+approval+"/decline", apitest.DeclineBody(&note), "alice"))
	requireNotDeclinable(t, "an agent's decline of an approval request with the person's token",
		apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/asks/"+approval+"/decline?session="+apitest.ActingSession,
			apitest.DeclineBody(nil), token.Token))
	requireNotDeclinable(t, "a person's decline of an approval request on /api/v2",
		apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+approval+"/state",
			map[string]any{"state": "declined", "reason": note, "expected_edited_at": "2026-12-28T00:00:00Z"}, "alice"))
	requireNotDeclinable(t, "an agent's decline of an approval request on /api/v2 with the person's token",
		apitest.AgentRequest(t, handler, http.MethodPut, "/api/v2/asks/"+approval+"/state",
			map[string]any{"state": "declined", "actor": map[string]any{"kind": "session", "id": apitest.ActingSession}}, token.Token))
	apitest.RequireAskState(t, database, "after the refused declines", approval, "open")
	options := []string{}
	for _, option := range testserver.ReadBlockAsk(t, handler, approval).Options {
		options = append(options, option.Label)
	}
	if len(options) != 2 || options[0] != docs.ApprovalOptionApprove || options[1] != docs.ApprovalOptionRequestChanges {
		t.Fatalf("the approval request's options = %v, want %q and %q",
			options, docs.ApprovalOptionApprove, docs.ApprovalOptionRequestChanges)
	}

	for _, kind := range []string{"retracted", "resolved"} {
		ask := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport, "+kind+" with no reason?")
		response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
			map[string]any{"state": kind, "reason": "  "}, "alice")
		if response.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != "INVALID_RESOLUTION" {
			t.Fatalf("a %s with a blank reason: status=%d body=%s, want 400 INVALID_RESOLUTION",
				kind, response.Code, response.Body.String())
		}
		apitest.RequireAskState(t, database, "after the blank-reason "+kind, ask, "open")
	}

	t.Run("a token scoped to one project", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-scoped-to-one-project"
		rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
		fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

		refused := rig.Serve(caller.Presenting(t, http.MethodPut,
			"/api/v2/asks/"+fixture.Ask+"/state", token, map[string]any{"state": "declined", "reason": "Not mine to say."}))
		if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.OAuthScopeRequired.Name() {
			t.Fatalf("a decline by a project-scoped token: status=%d body=%s, want 403 %s",
				refused.Code, refused.Body.String(), apicode.OAuthScopeRequired.Name())
		}
		apitest.RequireAskState(t, rig.Database, "after the project-scoped token's decline", fixture.Ask, "open")
	})
}

const declineWordsFromTheVerification = "The person chose not to answer this question. Decide the next step without an answer. Do not ask this question again unless the facts change. Write in your work what you assumed."

func TestADeclinedAskReadsDeclinedAndWritesNoAnswer(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "DEC", "What a decline records", "A spec")
	note := "The team decides this one, not me."

	withNote := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport, declined with a note?")
	before := time.Now().UTC()
	if declined := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+withNote+"/state",
		map[string]any{"state": "declined", "reason": note}, "alice"); declined.Code != http.StatusOK {
		t.Fatalf("decline with a note: status=%d body=%s", declined.Code, declined.Body.String())
	}
	after := time.Now().UTC()
	resolution := apitest.StoredAskResolution(t, database, withNote)
	if resolution.Kind != "declined" {
		t.Fatalf("the resolution's kind = %q, want declined", resolution.Kind)
	}
	apitest.RequirePersonActor(t, "the resolution's", resolution.Actor, "alice")
	if resolution.At.Before(before) || resolution.At.After(after) {
		t.Fatalf("the resolution's at = %s, want it between %s and %s", resolution.At, before, after)
	}
	if resolution.DispatchWords != declineWordsFromTheVerification {
		t.Fatalf("the resolution's dispatch_words = %q, want %q", resolution.DispatchWords, declineWordsFromTheVerification)
	}
	if resolution.Reason != note {
		t.Fatalf("the resolution's reason = %q, want the note %q alone", resolution.Reason, note)
	}
	if strings.Contains(resolution.Reason, "The person chose not to answer") {
		t.Fatalf("the resolution's reason = %q, want it free of the words Dispatch writes", resolution.Reason)
	}
	served := map[string]any{}
	if err := json.Unmarshal([]byte(declinedAskJSON(t, handler, withNote)), &served); err != nil {
		t.Fatalf("decode the served ask: %v", err)
	}
	if served["dispatch_words"] != declineWordsFromTheVerification || served["reason"] != note {
		t.Fatalf("the served resolution = %v, want the sentences in dispatch_words and the note in reason", served)
	}

	withoutNote := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport, declined with no note?")
	if declined := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+withoutNote+"/state",
		map[string]any{"state": "declined"}, "alice"); declined.Code != http.StatusOK {
		t.Fatalf("decline with no note: status=%d body=%s", declined.Code, declined.Body.String())
	}
	bare := apitest.StoredAskResolution(t, database, withoutNote)
	if bare.Kind != "declined" || bare.DispatchWords != declineWordsFromTheVerification || bare.Reason != "" {
		t.Fatalf("the resolution of a decline with no note = %+v, want the kind declined, the sentences and no reason", bare)
	}

	atTheBound := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport, declined at the bound?")
	longest := strings.Repeat("a", contracts.DispatchEventBodyMax)
	if declined := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+atTheBound+"/state",
		map[string]any{"state": "declined", "reason": longest}, "alice"); declined.Code != http.StatusOK {
		t.Fatalf("decline with a note at the bound: status=%d body=%.200s", declined.Code, declined.Body.String())
	}
	if stored := apitest.StoredAskResolution(t, database, atTheBound); stored.Reason != longest {
		t.Fatalf("the note at the bound was stored as %d characters, want all %d", len(stored.Reason), len(longest))
	}
	overTheBound := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport, declined over the bound?")
	over := longest + "a"
	refused := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+overTheBound+"/state",
		map[string]any{"state": "declined", "reason": over}, "alice")
	testserver.AssertCapExceeded(t, "a decline's note", refused, "note",
		contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax, "")
	apitest.RequireAskState(t, database, "after the note over the bound", overTheBound, "open")

	for _, ask := range []string{withNote, withoutNote} {
		if read := testserver.ReadBlockAsk(t, handler, ask); read.State != "resolved" || read.Answer != nil {
			t.Fatalf("the declined ask reads state %q with answer %+v, want resolved and no answer", read.State, read.Answer)
		}
	}
	for _, row := range testserver.GetMyAnswers(t, handler, "alice", "").Rows {
		if row.AskID == withNote || row.AskID == withoutNote {
			t.Fatalf("a declined ask is on the answers page: %#v", row)
		}
	}

	resolved := map[string]int{}
	for _, payload := range apitest.EventPayloads(t, handler, issue.Key, "ask.resolved") {
		id, _ := payload["id"].(string)
		resolved[id]++
	}
	for _, ask := range []string{withNote, withoutNote, atTheBound} {
		if resolved[ask] != 1 {
			t.Fatalf("ask %s has %d ask.resolved events, want exactly one", ask, resolved[ask])
		}
	}
	if resolved[overTheBound] != 0 {
		t.Fatalf("the ask the bound refused has %d ask.resolved events, want none", resolved[overTheBound])
	}

	t.Run("a declined block ask reads resolved in its document", func(t *testing.T) {
		handler, database := testserver.BlockAskHandler(t)
		issue, askID := apitest.SeedBlockAsk(t, handler, "Declined block", "decision", apitest.TransportAsk, "Which transport?")
		testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
		before := apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)
		if declined := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state",
			map[string]any{"state": "declined", "reason": "Whoever builds it decides."}, "alice"); declined.Code != http.StatusOK {
			t.Fatalf("decline a block ask: status=%d body=%s", declined.Code, declined.Body.String())
		}
		apitest.AwaitTextShows(t, handler, issue.PrimaryArtifactID, `the block reading state="resolved"`,
			apitest.Contains(`#decision state="resolved"`), nil)
		latest := testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, before[len(before)-1].Number, 1)
		if stored := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, latest); !strings.Contains(stored, ` state="resolved"}`) {
			t.Fatalf("the decline's version = %s, want the block's opener showing it resolved", stored)
		}
	})
}

func declinedAskJSON(t *testing.T, handler http.Handler, askID string) string {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read ask %s: status=%d body=%s", askID, read.Code, read.Body.String())
	}
	resolution := apitest.DecodeBody[struct {
		Resolution json.RawMessage `json:"resolution"`
	}](t, read).Resolution
	if len(resolution) == 0 {
		t.Fatalf("the served ask %s carries no resolution", askID)
	}
	return string(resolution)
}

type declineRoute struct {
	route string
	code  func(apicode.Code) string
	send  func(ask, note string) *httptest.ResponseRecorder
}

func declineRoutes(t *testing.T, handler http.Handler) []declineRoute {
	return []declineRoute{
		{route: "POST /api/v1/asks/{id}/decline", code: apicode.Code.V1Name, send: func(ask, note string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/decline", map[string]any{"note": note}, "alice")
		}},
		{route: "PUT /api/v2/asks/{id}/state", code: apicode.Code.Name, send: func(ask, note string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask+"/state", map[string]any{"state": "declined", "reason": note}, "alice")
		}},
	}
}

func TestADeclineOfAReadableOpenApprovalRequestAnswersItsNoteAndIssueStatusChecksBeforeAskNotDeclinable(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	routes := declineRoutes(t, handler)
	const note = "A note within its bound."

	open := apitest.CreateInteractionIssue(t, handler, "DCO", "An open approval request declined", "A spec")
	approval := testserver.OpenApprovalAsk(t, handler, open.PrimaryArtifactID)
	over := strings.Repeat("a", contracts.DispatchEventBodyMax+1)
	for _, each := range routes {
		refused := each.send(approval, over)
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != each.code(apicode.CapExceeded) {
			t.Errorf("%s of an open approval request with a note past its bound: %d %s, want 400 %s, the note's check, before 409 ASK_NOT_DECLINABLE",
				each.route, refused.Code, strings.TrimSpace(refused.Body.String()), each.code(apicode.CapExceeded))
		}
		requireNotDeclinable(t, each.route+" of an open approval request with a note within its bound", each.send(approval, note))
	}
	apitest.RequireAskState(t, database, "after the refused declines of the open approval request", approval, "open")

	closed := apitest.CreateInteractionIssue(t, handler, "DCC", "An approval request whose issue closed", "A spec")
	closedApproval := testserver.OpenApprovalAsk(t, handler, closed.PrimaryArtifactID)
	apitest.SeedExec(t, database, "close "+closed.Key+" with its approval request still open", `update issues set status = 'done', closed_at = now() where key = $1`, closed.Key)
	for _, each := range routes {
		refused := each.send(closedApproval, note)
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != each.code(apicode.IssueClosed) {
			t.Errorf("%s of an approval request on a closed issue: %d %s, want 409 %s, the issue status's check, before 409 ASK_NOT_DECLINABLE",
				each.route, refused.Code, strings.TrimSpace(refused.Body.String()), each.code(apicode.IssueClosed))
		}
	}
	apitest.RequireAskState(t, database, "after the refused declines on the closed issue", closedApproval, "open")

	hidden := apitest.CreateInteractionIssue(t, handler, "DCH", "An approval request its decliner may not read", "A spec")
	hiddenApproval := testserver.OpenApprovalAsk(t, handler, hidden.PrimaryArtifactID)
	const carol = "carol-owns-the-declined-project@example.com"
	apitest.SeedExec(t, database, "carol, a full member", `insert into people (email, member_kind) values ($1, 'full') on conflict (email) do nothing`, carol)
	apitest.AccessWrite(t, database, "give DCH to carol and make it private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(context.Background(), tx, deps.Events, "DCH", carol, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(context.Background(), tx, deps.Events, "DCH", model.ProjectPrivate, by)
		return err
	})
	for _, each := range routes {
		absent := uuid.NewString()
		hiddenAnswer, missing := each.send(hiddenApproval, note), each.send(absent, note)
		if want := strings.ReplaceAll(missing.Body.String(), absent, hiddenApproval); missing.Code != http.StatusNotFound ||
			hiddenAnswer.Code != missing.Code || hiddenAnswer.Body.String() != want {
			t.Errorf("%s of an approval request alice may not read: %d %s, and of an id no ask holds %d %s, want 404 and one answer but for the id",
				each.route, hiddenAnswer.Code, strings.TrimSpace(hiddenAnswer.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
		}
	}
	apitest.RequireAskState(t, database, "after the declines of the approval request alice may not read", hiddenApproval, "open")
}

func openRewordableAsk(t *testing.T, handler http.Handler, issueKey, question string) apitest.EditableAsk {
	t.Helper()
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "HTTP"}, {"label": "MCP"}}, "actor": apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("open %q: status=%d body=%s", question, created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[apitest.EditableAsk](t, created)
	if ask.EditedAt != nil {
		t.Fatalf("the new ask %q reads edited_at %s, want null", question, *ask.EditedAt)
	}
	return ask
}

func rewordAsk(t *testing.T, handler http.Handler, ask apitest.EditableAsk, question string) apitest.EditableAsk {
	t.Helper()
	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{
		"question": question, "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("reword ask %s: status=%d body=%s", ask.ID, edited.Code, edited.Body.String())
	}
	current := apitest.DecodeBody[apitest.EditableAsk](t, edited)
	if current.EditedAt == nil || ask.EditedAt != nil && *current.EditedAt == *ask.EditedAt {
		t.Fatalf("the reworded ask %s reads %s, want an edited_at past the version it had", ask.ID, edited.Body.String())
	}
	return current
}

func TestADeclineOnAPIV2ThatNamesTheVersionItReadDeclinesThatVersionAlone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "DEV", "Declining the version read", "A spec")
	decline := func(ask string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body["state"], body["reason"] = "declined", "Not mine to decide."
		return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask+"/state", body, "alice")
	}
	resolutions := func(ask string) int {
		t.Helper()
		count := 0
		for _, payload := range apitest.EventPayloads(t, handler, issue.Key, "ask.resolved") {
			if payload["id"] == ask {
				count++
			}
		}
		return count
	}
	requireDeclined := func(what, ask string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, strings.TrimSpace(response.Body.String()))
		}
		apitest.RequireAskState(t, database, what, ask, "resolved")
		if resolution := apitest.StoredAskResolution(t, database, ask); resolution.Kind != model.AskResolutionDeclined {
			t.Fatalf("%s: the stored resolution's kind = %q, want declined", what, resolution.Kind)
		}
		if count := resolutions(ask); count != 1 {
			t.Fatalf("%s: ask %s has %d ask.resolved events, want one", what, ask, count)
		}
	}
	requireRefused := func(what, ask string, response *httptest.ResponseRecorder, status int, want apicode.Code) {
		t.Helper()
		if code, _ := testserver.RefusalOf(t, response); response.Code != status || code != want.Name() {
			t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, strings.TrimSpace(response.Body.String()), status, want.Name())
		}
		apitest.RequireAskState(t, database, what, ask, "open")
		if count := resolutions(ask); count != 0 {
			t.Fatalf("%s: ask %s has %d ask.resolved events, want none", what, ask, count)
		}
	}

	never := openRewordableAsk(t, handler, issue.Key, "Which transport, never reworded?")
	requireRefused("a decline of a never-edited ask that names an edit it never had", never.ID,
		decline(never.ID, map[string]any{"expected_edited_at": "2026-12-28T00:00:00Z"}), http.StatusConflict, apicode.AskEdited)
	requireDeclined("a decline of a never-edited ask that names null", never.ID,
		decline(never.ID, map[string]any{"expected_edited_at": nil}))

	read := openRewordableAsk(t, handler, issue.Key, "Which transport, as the person read it?")
	first := rewordAsk(t, handler, read, "Which transport, reworded once?")
	latest := rewordAsk(t, handler, first, "Which transport, reworded twice since the person read it?")
	requireRefused("a decline that names the unedited version an agent has reworded since", read.ID,
		decline(read.ID, map[string]any{"expected_edited_at": nil}), http.StatusConflict, apicode.AskEdited)
	requireRefused("a decline that names an edit the ask has moved past", read.ID,
		decline(read.ID, map[string]any{"expected_edited_at": *first.EditedAt}), http.StatusConflict, apicode.AskEdited)
	requireRefused("a decline whose expected_edited_at is not a timestamp", read.ID,
		decline(read.ID, map[string]any{"expected_edited_at": 7}), http.StatusBadRequest, apicode.InvalidAnswer)
	requireRefused("a decline whose expected_edited_at is a string the ask's edited_at is not", read.ID,
		decline(read.ID, map[string]any{"expected_edited_at": "yesterday"}), http.StatusConflict, apicode.AskEdited)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+read.ID, nil, "alice")
	apitest.RequireTaken(t, "read the latest wording on v2", response, http.StatusOK)
	served := apitest.DecodeBody[apitest.EditableAsk](t, response)
	if served.EditedAt == nil || *served.EditedAt != *latest.EditedAt {
		t.Fatalf("v2 read of ask %s: body=%s, want edited_at %q", read.ID, response.Body, *latest.EditedAt)
	}
	requireDeclined("a decline that names the version the ask holds", read.ID,
		decline(read.ID, map[string]any{"expected_edited_at": *served.EditedAt}))
	requireDeclined("the person's repeat of their decline, which is not compared with expected_edited_at", read.ID,
		decline(read.ID, map[string]any{"expected_edited_at": nil}))

	unnamed := openRewordableAsk(t, handler, issue.Key, "Which transport, declined with no version named?")
	rewordAsk(t, handler, unnamed, "Which transport, reworded and then declined with no version named?")
	requireDeclined("a decline that names no version, as each caller did before expected_edited_at", unnamed.ID,
		decline(unnamed.ID, map[string]any{}))

	legacy := openRewordableAsk(t, handler, issue.Key, "Which transport, declined on v1?")
	rewordAsk(t, handler, legacy, "Which transport, reworded before declining on v1?")
	requireDeclined("a v1 decline of a reworded ask", legacy.ID,
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+legacy.ID+"/decline", apitest.DeclineBody(nil), "alice"))
}

const holdAskEditEvents = `
	create function hold_ask_edit_event() returns trigger language plpgsql as $$
	begin
		perform pg_advisory_xact_lock(tg_argv[0]::bigint);
		return new;
	end $$;
	create trigger hold_ask_edit_event before insert on events for each row
		when (new.type = 'ask.edited') execute function hold_ask_edit_event('1043101');`

// A decline on /api/v2 reads the ask on the pool, holding no lock, and only then takes the ask's owner
// lock, which an agent's reword of the ask takes too. A reword that commits while the decline waits for
// that lock changes the wording the person would decline, so the decline compares expected_edited_at
// with the ask it reads under the lock: it is 409 ASK_EDITED, the ask stays open in its new words, and
// no ask.resolved is written.
//
// The reword stops at its ask.edited event, holding the owner lock, behind a transaction of the test's
// own (holdAskEditEvents). The decline, sent with the edited_at the person read before the reword,
// queues behind the reword on its own pinned backend (OneConnectionHandler), and the test's transaction
// then lets the reword go on and commit.
func TestADeclineThatWaitsBehindARewordOfItsAskIsRefusedAsEdited(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "DER", "A decline behind a reword", "A spec")
	read := openRewordableAsk(t, handler, issue.Key, "Which transport, as the person read it before the reword?")
	if _, err := database.Pool.Exec(ctx, holdAskEditEvents); err != nil {
		t.Fatalf("install the trigger that holds the reword: %v", err)
	}
	declineHandler, declinePID := testserver.OneConnectionHandler(t, deps)
	testserver.AwaitSettledDocuments(t, database)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the reword: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(1043101)`); err != nil {
		t.Fatalf("take the key the reword waits on: %v", err)
	}
	reworded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reworded <- apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+read.ID, map[string]any{
			"question": "Which transport, reworded while the person declined?", "actor": apitest.SessionActor(),
		})
	}()
	apitest.WaitForDatabaseLocks(t, holder, 1)
	declined := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		declined <- apitest.DispatchRequest(t, declineHandler, http.MethodPut, "/api/v2/asks/"+read.ID+"/state",
			map[string]any{"state": "declined", "reason": "Not mine to decide.", "expected_edited_at": read.EditedAt}, "alice")
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, declinePID, declined); early {
		t.Fatalf("the decline answered %d before it queued behind the reword: %s", answer.Code, answer.Body.String())
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the reword go on: %v", err)
	}
	if reword := testwait.Receive(t, "the reword to answer after it was let go", reworded); reword.Code != http.StatusOK {
		t.Fatalf("the reword answers status=%d body=%s, want 200", reword.Code, reword.Body.String())
	}
	decline := testwait.Receive(t, "the decline that waited behind the reword to answer", declined)
	if code, _ := testserver.RefusalOf(t, decline); decline.Code != http.StatusConflict || code != apicode.AskEdited.Name() {
		t.Fatalf("the decline that waited behind the reword answers status=%d body=%s, want 409 %s",
			decline.Code, strings.TrimSpace(decline.Body.String()), apicode.AskEdited.Name())
	}
	apitest.RequireAskState(t, database, "after the decline that waited behind the reword", read.ID, "open")
	for _, payload := range apitest.EventPayloads(t, handler, issue.Key, "ask.resolved") {
		if payload["id"] == read.ID {
			t.Fatalf("the ask the reword changed under the decline has an ask.resolved event: %v", payload)
		}
	}
}
