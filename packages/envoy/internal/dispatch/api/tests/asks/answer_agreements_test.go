//go:build testhooks

package asks_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type doneToken struct {
	Session   string   `json:"session"`
	TokenName string   `json:"token_name"`
	Scopes    []string `json:"scopes"`
}

type doneRow struct {
	Kind            string     `json:"kind"`
	AskID           string     `json:"ask_id"`
	Current         bool       `json:"current"`
	EventID         *int64     `json:"event_id"`
	ThroughToken    *doneToken `json:"through_token"`
	WaitingOnPerson *string    `json:"waiting_on_person"`
	Project         *string    `json:"project"`
	Root            *string    `json:"root"`
	AnswerEventID   *int64     `json:"answer_event_id"`
	Answer          *struct {
		At       time.Time       `json:"at"`
		Selected []string        `json:"selected"`
		Text     *string         `json:"text"`
		Act      *model.ActorAct `json:"act"`
	} `json:"answer"`
	Reply *struct {
		ID string `json:"id"`
	} `json:"reply"`
}

type donePage struct {
	Rows  []doneRow `json:"rows"`
	Total int       `json:"total"`
}

func doneAnswers(t *testing.T, handler http.Handler, login string) donePage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's answers: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[donePage](t, response)
}

func doneRowsOf(page donePage, askID, kind string) []doneRow {
	var rows []doneRow
	for _, row := range page.Rows {
		if row.AskID == askID && row.Kind == kind {
			rows = append(rows, row)
		}
	}
	return rows
}

func doneRowOf(t *testing.T, page donePage, askID, kind string) doneRow {
	t.Helper()
	rows := doneRowsOf(page, askID, kind)
	if len(rows) != 1 {
		t.Fatalf("the answers read lists %d %s rows of ask %s, want one: %+v", len(rows), kind, askID, page.Rows)
	}
	return rows[0]
}

func requireEventID(t *testing.T, what string, row doneRow, event int64) {
	t.Helper()
	if row.EventID == nil || *row.EventID != event {
		t.Fatalf("%s carries event_id %v, want %d, the id of the ask.answered event that records it", what, row.EventID, event)
	}
}

func requireThroughToken(t *testing.T, what string, row doneRow, session, name string, scopes []string) {
	t.Helper()
	token := row.ThroughToken
	if token == nil {
		t.Fatalf("%s carries no through_token, want one naming the token %q of session %s", what, name, session)
	}
	if token.Session != session || token.TokenName != name || token.Scopes == nil || !slices.Equal(token.Scopes, scopes) {
		t.Fatalf("%s through_token = %+v, want session %q, token %q and scopes %q", what, *token, session, name, scopes)
	}
}

func requireV2DoneRows(t *testing.T, response *httptest.ResponseRecorder, v1 donePage) {
	t.Helper()
	v2 := apitest.DecodeBody[struct {
		Items []doneRow `json:"items"`
	}](t, response)
	if len(v2.Items) != len(v1.Rows) {
		t.Fatalf("/api/v2 lists %d answers and replies, want %d", len(v2.Items), len(v1.Rows))
	}
	v2Rows := donePage{Rows: v2.Items}
	for _, want := range v1.Rows {
		got := doneRowOf(t, v2Rows, want.AskID, want.Kind)
		if !reflect.DeepEqual(got.EventID, want.EventID) ||
			!reflect.DeepEqual(got.AnswerEventID, want.EventID) ||
			!reflect.DeepEqual(got.ThroughToken, want.ThroughToken) ||
			!reflect.DeepEqual(got.WaitingOnPerson, want.WaitingOnPerson) ||
			!reflect.DeepEqual(got.Project, want.Project) ||
			!reflect.DeepEqual(got.Root, want.Root) {
			t.Errorf("/api/v2 %s on ask %s differs from /api/v1: %s", want.Kind, want.AskID, response.Body)
		}
	}
}

func browserAnswer(t *testing.T, handler http.Handler, askID, login, selected string, replaces *time.Time) {
	t.Helper()
	body := map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{selected}}
	if replaces != nil {
		body["expected_answer_at"] = replaces.UTC().Format(time.RFC3339Nano)
	}
	if answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", body, login); answered.Code != http.StatusOK {
		t.Fatalf("%s answers ask %s in the browser: status=%d body=%s", login, askID, answered.Code, answered.Body.String())
	}
}

func tokenAnswer(t *testing.T, handler http.Handler, askID, token, session, selected string) {
	t.Helper()
	if answered := apitest.AnswerAsToken(t, handler, askID, token, session, map[string]any{"selected": []string{selected}}); answered.Code != http.StatusOK {
		t.Fatalf("session %s answers ask %s through a personal token: status=%d body=%s", session, askID, answered.Code, answered.Body.String())
	}
}

func TestTheAnswersReadNamesThePersonalTokenAnAnswerWasMadeThrough(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "DONE", "Answers made for a person", "A spec")
	approve := apitest.MintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	personOnly := apitest.MintPersonalToken(t, handler, "alice", "helper", []string{model.ScopePerson})
	legacy := apitest.MintPersonalToken(t, handler, "alice", "legacy", []string{model.ScopePerson, model.ScopeApprove})

	approveAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Answered through the approve token?")
	tokenAnswer(t, handler, approveAsk, approve.Token, "session-owner-proxy", "Yes")
	personAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Answered through a token without approve?")
	tokenAnswer(t, handler, personAsk, personOnly.Token, "session-helper", "Yes")
	browserAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Answered in the browser?")
	apitest.HandAskOn(t, handler, browserAsk, "bob", "alice")
	browserAnswer(t, handler, browserAsk, "alice", "Yes", nil)
	legacyAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Answered by an act that recorded no scopes?")
	tokenAnswer(t, handler, legacyAsk, legacy.Token, "session-legacy", "No")
	goneAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Answered through a token no row holds?")
	tokenAnswer(t, handler, goneAsk, personOnly.Token, "session-gone", "No")
	if replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": browserAsk, "body": "Alice's reply.",
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies on the browser ask: status=%d body=%s", replied.Code, replied.Body.String())
	}

	if _, err := database.Pool.Exec(ctx, `update agent_tokens set scopes = array['person'] where id = $1`, approve.ID); err != nil {
		t.Fatalf("narrow the approve token: %v", err)
	}
	for _, restated := range []struct{ askID, statement string }{
		{legacyAsk, `update events set
			actor = jsonb_set(actor #- '{act,scopes}', '{act,session_proven}', 'true'),
			payload = payload #- '{answer,act}'
			where type = 'ask.answered' and payload->>'id' = $1`},
		{goneAsk, `update events set actor = jsonb_set(actor #- '{act,scopes}', '{act,token_id}', '"00000000-0000-4000-8000-00000000dead"')
			where type = 'ask.answered' and payload->>'id' = $1`},
	} {
		if moved, err := database.Pool.Exec(ctx, restated.statement, restated.askID); err != nil || moved.RowsAffected() != 1 {
			t.Fatalf("restate the act of ask %s's answer: %d rows, %v", restated.askID, moved.RowsAffected(), err)
		}
	}

	page := doneAnswers(t, handler, "alice")
	approveRow := doneRowOf(t, page, approveAsk, "answer")
	requireEventID(t, "the approve token's answer", approveRow, apitest.AnswerEventIDsOf(t, database, approveAsk)[0])
	requireThroughToken(t, "the approve token's answer", approveRow, "session-owner-proxy", "owner-proxy",
		[]string{model.ScopePerson, model.ScopeApprove})

	personRow := doneRowOf(t, page, personAsk, "answer")
	requireEventID(t, "the person token's answer", personRow, apitest.AnswerEventIDsOf(t, database, personAsk)[0])
	requireThroughToken(t, "the person token's answer", personRow, "session-helper", "helper", []string{model.ScopePerson})

	browserRow := doneRowOf(t, page, browserAsk, "answer")
	requireEventID(t, "the browser's answer", browserRow, apitest.AnswerEventIDsOf(t, database, browserAsk)[0])
	if browserRow.ThroughToken != nil {
		t.Fatalf("the browser's answer carries through_token %+v, want none: the person answered in the browser", *browserRow.ThroughToken)
	}

	legacyRow := doneRowOf(t, page, legacyAsk, "answer")
	requireEventID(t, "the legacy answer", legacyRow, apitest.AnswerEventIDsOf(t, database, legacyAsk)[0])
	requireThroughToken(t, "the answer whose act recorded no scopes", legacyRow, "session-legacy", "legacy",
		[]string{model.ScopePerson, model.ScopeApprove})
	requireLegacyAct := func(where string, act *model.ActorAct) {
		t.Helper()
		if act == nil || act.TokenID != legacy.ID || act.Session != "session-legacy" || !act.SessionProven {
			t.Fatalf("%s: answer act = %+v, want the token id and proved session kept on the event", where, act)
		}
	}
	requireLegacyAct("wide history", legacyRow.Answer.Act)
	scoped := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+legacyAsk+"/my-answers", nil, "alice")
	if scoped.Code != http.StatusOK {
		t.Fatalf("read the legacy ask's scoped history: status=%d body=%s", scoped.Code, scoped.Body.String())
	}
	exact := apitest.DecodeBody[struct {
		Items []doneRow `json:"items"`
	}](t, scoped).Items
	if len(exact) != 1 || exact[0].Answer == nil {
		t.Fatalf("scoped history = %+v, want one answer", exact)
	}
	requireLegacyAct("scoped history", exact[0].Answer.Act)
	goneRow := doneRowOf(t, page, goneAsk, "answer")
	requireEventID(t, "the answer through a token no row holds", goneRow, apitest.AnswerEventIDsOf(t, database, goneAsk)[0])
	requireThroughToken(t, "the answer through a token no row holds", goneRow, "session-gone", "helper", []string{})

	replyRow := doneRowOf(t, page, browserAsk, "reply")
	if replyRow.EventID != nil || replyRow.ThroughToken != nil {
		t.Fatalf("the reply row carries event_id %v and through_token %v, want neither", replyRow.EventID, replyRow.ThroughToken)
	}
	for _, waits := range []struct {
		what   string
		row    doneRow
		person string
	}{
		{"the answer to the ask handed to bob", browserRow, "bob"},
		{"the reply on the ask handed to bob", replyRow, "bob"},
		{"the answer to the ask on alice's issue", approveRow, "alice"},
	} {
		if waits.row.WaitingOnPerson == nil || *waits.row.WaitingOnPerson != waits.person {
			t.Fatalf("%s carries waiting_on_person %v, want %s, the person its ask waits on", waits.what, waits.row.WaitingOnPerson, waits.person)
		}
	}

	filtered := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/me/answers?project=DONE&root="+issue.Key+"&through_token=owner-proxy", nil, "alice")
	if filtered.Code != http.StatusOK {
		t.Fatalf("read filtered answers: status=%d body=%s", filtered.Code, filtered.Body.String())
	}
	filteredPage := apitest.DecodeBody[donePage](t, filtered)
	if filteredPage.Total != 1 || len(filteredPage.Rows) != 1 {
		t.Fatalf("filtered history = %+v, want only the owner-proxy answer", filteredPage)
	}
	filteredRow := doneRowOf(t, filteredPage, approveAsk, "answer")
	requireEventID(t, "the filtered answer", filteredRow, *approveRow.EventID)
	requireThroughToken(t, "the filtered answer", filteredRow, "session-owner-proxy", "owner-proxy",
		[]string{model.ScopePerson, model.ScopeApprove})
	if filteredRow.Project == nil || *filteredRow.Project != "DONE" ||
		filteredRow.Root == nil || *filteredRow.Root != issue.Key {
		t.Fatalf("filtered answer context = project %v root %v, want DONE and %s",
			filteredRow.Project, filteredRow.Root, issue.Key)
	}

	v2 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers?token_name=legacy", nil, "alice")
	if v2.Code != http.StatusOK {
		t.Fatalf("read alice's answers on /api/v2: status=%d body=%s", v2.Code, v2.Body.String())
	}
	requireV2DoneRows(t, v2, donePage{Rows: []doneRow{legacyRow}})
	v2All := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers?limit=200", nil, "alice")
	apitest.RequireTaken(t, "read alice's full v2 history", v2All, http.StatusOK)
	requireV2DoneRows(t, v2All, page)
}

type markToken struct {
	Session       string `json:"session"`
	TokenID       string `json:"token_id"`
	SessionProven bool   `json:"session_proven"`
	TokenName     string `json:"token_name"`
}

type agreementWrite struct {
	AskID         string     `json:"ask_id"`
	AnswerEventID int64      `json:"answer_event_id"`
	Agreed        bool       `json:"agreed"`
	AgreedAt      *string    `json:"agreed_at"`
	ThroughToken  *markToken `json:"through_token"`
}

type agreementRow struct {
	AskID         string    `json:"ask_id"`
	AnswerEventID int64     `json:"answer_event_id"`
	AnswerAt      time.Time `json:"answer_at"`
	AgreedAt      time.Time `json:"agreed_at"`
	Current       bool      `json:"current"`
	Change        *struct {
		AnswerEventID int64       `json:"answer_event_id"`
		At            time.Time   `json:"at"`
		By            model.Actor `json:"by"`
	} `json:"change"`
	ThroughToken *markToken `json:"through_token"`
}

type agreementsPage struct {
	Rows   []agreementRow `json:"rows"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

func putAgreement(t *testing.T, handler http.Handler, login, askID string, event int64, agreed bool) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/agreement",
		map[string]any{"answer_event_id": event, "agreed": agreed}, login)
}

func agreeWith(t *testing.T, handler http.Handler, login, askID string, event int64, agreed bool) agreementWrite {
	t.Helper()
	response := putAgreement(t, handler, login, askID, event, agreed)
	if response.Code != http.StatusOK {
		t.Fatalf("%s sets agreed=%t on answer event %d of ask %s: status=%d body=%s", login, agreed, event, askID, response.Code, response.Body.String())
	}
	written := apitest.DecodeBody[agreementWrite](t, response)
	if written.AskID != askID || written.AnswerEventID != event || written.Agreed != agreed || (written.AgreedAt != nil) != agreed {
		t.Fatalf("%s's agreed=%t on answer event %d of ask %s answered %+v, want that mark", login, agreed, event, askID, written)
	}
	return written
}

func agreementsOf(t *testing.T, handler http.Handler, login, query string) agreementsPage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agreements"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's agreements%s: status=%d body=%s", login, query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[agreementsPage](t, response)
}

func requireAgreementRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || apitest.DecodeBody[apitest.RefusedAnswer](t, response).Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
}

func TestOwnHistoryListsOnlyProjectsThePresentedCredentialCanRead(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	const login = apitest.AccessOwner
	public := testserver.OpenAskAs(t, f.Handler, f.Project(t, "VISIBLE"), "session-asking", "Public question")
	private := testserver.OpenAskAs(t, f.Handler, f.Project(t, "PRIVATE"), "session-asking", "Private question")
	for _, id := range []string{public, private} {
		browserAnswer(t, f.Handler, id, login, "Yes", nil)
		event := apitest.AnswerEventIDsOf(t, f.Database, id)[0]
		agreeWith(t, f.Handler, login, id, event, true)
	}
	f.MakePrivate(t, "PRIVATE")
	token := apitest.MintPersonalToken(t, f.Handler, login, "history reader", []string{model.ScopePerson})
	privateRoute := "/api/v2/asks/" + private + "/my-answers"
	if reply := apitest.AgentRequest(t, f.Handler, http.MethodGet, privateRoute, nil, token.Token); reply.Code != http.StatusNotFound {
		t.Fatalf("token's read of the private ask: %d %s, want 404", reply.Code, reply.Body.String())
	}
	for _, route := range []string{"/api/v1/me/answers", "/api/v1/me/agreements"} {
		t.Run(route, func(t *testing.T) {
			browserReply := f.Send(t, http.MethodGet, route, nil, login)
			browser := apitest.DecodeBody[donePage](t, browserReply)
			if browserReply.Code != http.StatusOK || browser.Total != 2 || len(browser.Rows) != 2 || browser.Rows[0].AskID != private {
				t.Fatalf("browser's history: %d %s, want both rows, private first", browserReply.Code, browserReply.Body.String())
			}
			tokenReply := apitest.AgentRequest(t, f.Handler, http.MethodGet, route+"?limit=1", nil, token.Token)
			page := apitest.DecodeBody[donePage](t, tokenReply)
			if tokenReply.Code != http.StatusOK || page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].AskID != public {
				t.Errorf("token's first page: %d %s, want only the public row and total=1", tokenReply.Code, tokenReply.Body.String())
			}
			tokenReply = apitest.AgentRequest(t, f.Handler, http.MethodGet, route+"?limit=1&offset=1", nil, token.Token)
			page = apitest.DecodeBody[donePage](t, tokenReply)
			if tokenReply.Code != http.StatusOK || page.Total != 0 || len(page.Rows) != 0 {
				t.Errorf("token's second page: %d %s, want empty rows and total=0", tokenReply.Code, tokenReply.Body.String())
			}
		})
	}
}

func TestAnAgreeMarkIsThePersonsOwnAndOnlyOnTheCurrentAnswer(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "AGREE", "Agreeing with an answer", "A spec")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	otherAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which region?")
	browserAnswer(t, handler, askID, "alice", "Yes", nil)
	browserAnswer(t, handler, otherAsk, "alice", "No", nil)
	row := doneRowOf(t, doneAnswers(t, handler, "alice"), askID, "answer")
	answered := apitest.AnswerEventIDsOf(t, database, askID)
	requireEventID(t, "alice's answer", row, answered[0])
	event := *row.EventID

	marked := agreeWith(t, handler, "alice", askID, event, true)
	read := agreementsOf(t, handler, "alice", "")
	if read.Total != 1 || len(read.Rows) != 1 || read.Limit != 50 || read.Offset != 0 {
		t.Fatalf("alice's agreements = %+v, want her one mark on the default page", read)
	}
	mark := read.Rows[0]
	if mark.AskID != askID || mark.AnswerEventID != event || !mark.Current || mark.Change != nil || !mark.AnswerAt.Equal(row.Answer.At) {
		t.Fatalf("alice's mark = %+v, want the current answer %d of ask %s, at %s, with no change", mark, event, askID, row.Answer.At)
	}
	if again := agreeWith(t, handler, "alice", askID, event, true); *again.AgreedAt != *marked.AgreedAt {
		t.Fatalf("marking the answer again answered agreed_at %s, want the first mark's %s", *again.AgreedAt, *marked.AgreedAt)
	}

	if bobs := agreementsOf(t, handler, "bob", ""); bobs.Total != 0 || len(bobs.Rows) != 0 {
		t.Fatalf("bob reads %+v before he marks anything, want no mark: alice's is hers", bobs)
	}
	agreeWith(t, handler, "bob", askID, event, false)
	if kept := agreementsOf(t, handler, "alice", ""); len(kept.Rows) != 1 || kept.Rows[0].AnswerEventID != event || !kept.Rows[0].AgreedAt.Equal(mark.AgreedAt) {
		t.Fatalf("after bob's unmark alice's agreements = %+v, want her mark as it was", kept)
	}
	bobMarked := agreeWith(t, handler, "bob", askID, event, true)
	if *bobMarked.AgreedAt == *marked.AgreedAt {
		t.Fatalf("bob's mark answered agreed_at %s, alice's own: a second person's mark shows the first's", *bobMarked.AgreedAt)
	}
	if bobs := agreementsOf(t, handler, "bob", ""); len(bobs.Rows) != 1 || bobs.Rows[0].AgreedAt.Equal(mark.AgreedAt) {
		t.Fatalf("bob's agreements = %+v, want his own one mark", bobs)
	}
	agreeWith(t, handler, "bob", askID, event, false)
	if kept := agreementsOf(t, handler, "alice", ""); len(kept.Rows) != 1 || !kept.Rows[0].AgreedAt.Equal(mark.AgreedAt) {
		t.Fatalf("after bob took his mark off alice's agreements = %+v, want her mark as it was", kept)
	}

	proxy := apitest.MintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	viaToken := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/me/agreements?ask="+askID, nil, proxy.Token)
	if viaToken.Code != http.StatusOK {
		t.Fatalf("the owner proxy's token reads alice's agreements: status=%d body=%s", viaToken.Code, viaToken.Body.String())
	}
	if proxied := apitest.DecodeBody[agreementsPage](t, viaToken); len(proxied.Rows) != 1 || proxied.Rows[0].AnswerEventID != event {
		t.Fatalf("the owner proxy's token read %+v, want alice's one mark", proxied)
	}
	if narrowed := agreementsOf(t, handler, "alice", "?ask="+otherAsk); narrowed.Total != 0 || len(narrowed.Rows) != 0 {
		t.Fatalf("alice's agreements on the other ask = %+v, want none", narrowed)
	}
	requireAgreementRefusal(t, "an ask list holding no ask id", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agreements?ask=not-an-ask", nil, "alice"),
		http.StatusBadRequest, "INVALID_QUERY")

	agreeWith(t, handler, "alice", askID, event, false)
	if cleared := agreementsOf(t, handler, "alice", ""); cleared.Total != 0 || len(cleared.Rows) != 0 {
		t.Fatalf("after agreed false alice's agreements = %+v, want none", cleared)
	}

	missing := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/agreement", map[string]any{"agreed": true}, "alice")
	requireAgreementRefusal(t, "a mark naming no answer", missing, http.StatusBadRequest, "INVALID_BODY")
	requireAgreementRefusal(t, "a mark on another ask's answer", putAgreement(t, handler, "alice", askID, apitest.AnswerEventIDsOf(t, database, otherAsk)[0], true),
		http.StatusConflict, "ANSWER_NOT_FOUND")
	requireAgreementRefusal(t, "a mark on an event nothing records", putAgreement(t, handler, "alice", askID, event+1_000_000, true),
		http.StatusConflict, "ANSWER_NOT_FOUND")
	browserAnswer(t, handler, askID, "alice", "No", &row.Answer.At)
	requireAgreementRefusal(t, "a mark on the replaced answer", putAgreement(t, handler, "alice", askID, event, true),
		http.StatusConflict, "ANSWER_NOT_CURRENT")
	if refused := agreementsOf(t, handler, "alice", ""); len(refused.Rows) != 0 {
		t.Fatalf("after the refused marks alice's agreements = %+v, want none", refused)
	}
}

func tokenMarks(t *testing.T, handler http.Handler, token, session, askID string, event int64, agreed bool) agreementWrite {
	t.Helper()
	response := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/agreement?session="+session,
		map[string]any{"answer_event_id": event, "agreed": agreed}, token)
	if response.Code != http.StatusOK {
		t.Fatalf("session %s sets agreed=%t on answer event %d of ask %s through a personal token: status=%d body=%s",
			session, agreed, event, askID, response.Code, response.Body.String())
	}
	written := apitest.DecodeBody[agreementWrite](t, response)
	if written.AskID != askID || written.AnswerEventID != event {
		t.Fatalf("session %s's agreed=%t on answer event %d of ask %s answered %+v, want that answer", session, agreed, event, askID, written)
	}
	return written
}

func markOf(t *testing.T, page agreementsPage, event int64) agreementRow {
	t.Helper()
	var found []agreementRow
	for _, row := range page.Rows {
		if row.AnswerEventID == event {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the agreements read holds %d marks on answer event %d, want one: %+v", len(found), event, page.Rows)
	}
	return found[0]
}

func requireMadeThrough(t *testing.T, what string, token *markToken, session, name string) {
	t.Helper()
	if token == nil {
		t.Fatalf("%s carries no through_token, want one naming the token %q of session %s that made it", what, name, session)
	}
	if token.Session != session || token.TokenName != name {
		t.Fatalf("%s through_token = %+v, want session %q and token %q", what, *token, session, name)
	}
}

func requireMadeInBrowser(t *testing.T, what string, token *markToken) {
	t.Helper()
	if token != nil {
		t.Fatalf("%s carries through_token %+v, want none: the person made it in the browser", what, *token)
	}
}

func (w agreementWrite) String() string {
	agreedAt := "null"
	if w.AgreedAt != nil {
		agreedAt = *w.AgreedAt
	}
	return fmt.Sprintf("{ask %s, answer event %d, agreed %t, agreed_at %s, through_token %v}",
		w.AskID, w.AnswerEventID, w.Agreed, agreedAt, w.ThroughToken)
}

func (m *markToken) String() string {
	if m == nil {
		return "none"
	}
	return fmt.Sprintf("{session %q, token_name %q}", m.Session, m.TokenName)
}

type agentAgreement func(what string, agreed bool) agreementWrite

func requireTheBrowserMarkWins(t *testing.T, handler http.Handler, login, askID string, event int64, agent agentAgreement, session, name string, proved bool) {
	stored := func() *agreementRow {
		t.Helper()
		for _, row := range agreementsOf(t, handler, login, "?ask="+askID).Rows {
			if row.AnswerEventID == event {
				return &row
			}
		}
		return nil
	}
	requireAgentMark := func(what string, written agreementWrite) {
		t.Helper()
		if !written.Agreed || written.AgreedAt == nil {
			t.Fatalf("%s answered %+v, want a mark", what, written)
		}
		requireMadeThrough(t, what+", as the route answers it", written.ThroughToken, session, name)
		mark := stored()
		if mark == nil {
			t.Fatalf("after %s the read holds no mark on answer event %d, want the agent's", what, event)
		}
		requireMadeThrough(t, what+", in the read", mark.ThroughToken, session, name)
		if written.ThroughToken.SessionProven != proved || mark.ThroughToken.SessionProven != proved {
			t.Fatalf("%s: wrote session_proven=%t and read session_proven=%t, want %t",
				what, written.ThroughToken.SessionProven, mark.ThroughToken.SessionProven, proved)
		}
	}
	requireBrowserMark := func(what string, written agreementWrite, agreedAt string) {
		t.Helper()
		if !written.Agreed || written.AgreedAt == nil || *written.AgreedAt != agreedAt || written.ThroughToken != nil {
			t.Fatalf("%s answered %+v, want %s's browser mark agreed at %s, with no through_token", what, written, login, agreedAt)
		}
		want, err := time.Parse(time.RFC3339Nano, agreedAt)
		if err != nil {
			t.Fatalf("read the agreed_at %q the route answered: %v", agreedAt, err)
		}
		if mark := stored(); mark == nil || mark.ThroughToken != nil || !mark.AgreedAt.Equal(want) {
			t.Fatalf("after %s the read holds %+v, want %s's browser mark agreed at %s, with no through_token", what, mark, login, agreedAt)
		}
	}
	requireNoMark := func(what string) {
		t.Helper()
		if mark := stored(); mark != nil {
			t.Fatalf("after %s the read holds %+v, want no mark on answer event %d", what, *mark, event)
		}
	}

	first := agent("the agent's mark", true)
	requireAgentMark("the agent's mark", first)
	again := agent("the agent's second mark", true)
	requireAgentMark("the agent's second mark", again)
	if *again.AgreedAt != *first.AgreedAt {
		t.Fatalf("the agent's second mark answered agreed_at %s, want its first one's %s", *again.AgreedAt, *first.AgreedAt)
	}
	if off := agent("the agent's unmark of its own mark", false); off.Agreed || off.AgreedAt != nil || off.ThroughToken != nil {
		t.Fatalf("the agent's unmark of its own mark answered %+v, want no mark", off)
	}
	requireNoMark("the agent's unmark of its own mark")

	requireAgentMark("the agent's mark before the person's", agent("the agent's mark before the person's", true))
	person := agreeWith(t, handler, login, askID, event, true)
	requireBrowserMark("the person's browser mark over the agent's", person, *person.AgreedAt)
	requireBrowserMark("the person's second browser mark", agreeWith(t, handler, login, askID, event, true), *person.AgreedAt)

	requireBrowserMark("the agent's mark over the person's browser mark",
		agent("the agent's mark over the person's browser mark", true), *person.AgreedAt)
	requireBrowserMark("the agent's unmark of the person's browser mark",
		agent("the agent's unmark of the person's browser mark", false), *person.AgreedAt)

	agreeWith(t, handler, login, askID, event, false)
	requireNoMark("the person's unmark of their own mark")
	requireAgentMark("the agent's mark after the person's unmark", agent("the agent's mark after the person's unmark", true))
	agreeWith(t, handler, login, askID, event, false)
	requireNoMark("the person's unmark of the agent's mark")
}

func TestAnAgreeMarkRecordsWhetherAPersonalTokenMadeIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "MAKER", "Who agreed", "A spec")
	proxy := apitest.MintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	const proxySession = "session-owner-proxy"
	proxyAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	tokenAnswer(t, handler, proxyAsk, proxy.Token, proxySession, "Yes")
	browserAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which region?")
	browserAnswer(t, handler, browserAsk, "alice", "No", nil)
	proxyEvent := apitest.AnswerEventIDsOf(t, database, proxyAsk)[0]
	browserEvent := apitest.AnswerEventIDsOf(t, database, browserAsk)[0]

	byProxy := tokenMarks(t, handler, proxy.Token, proxySession, proxyAsk, proxyEvent, true)
	requireMadeThrough(t, "the owner proxy's mark as the route answers it", byProxy.ThroughToken, proxySession, "owner-proxy")
	if byProxy.ThroughToken.TokenID != proxy.ID {
		t.Fatalf("the proxy mark returned token_id %q, want %q", byProxy.ThroughToken.TokenID, proxy.ID)
	}
	byAlice := agreeWith(t, handler, "alice", browserAsk, browserEvent, true)
	requireMadeInBrowser(t, "alice's browser mark as the route answers it", byAlice.ThroughToken)
	read := agreementsOf(t, handler, "alice", "")
	requireMadeThrough(t, "the owner proxy's mark in alice's agreements", markOf(t, read, proxyEvent).ThroughToken, proxySession, "owner-proxy")
	requireMadeInBrowser(t, "alice's browser mark in alice's agreements", markOf(t, read, browserEvent).ThroughToken)
	byTokenWithoutSession := tokenMarks(t, handler, proxy.Token, "", browserAsk, browserEvent, true)
	requireMadeInBrowser(t, "mark over the browser's existing mark", byTokenWithoutSession.ThroughToken)
	agreeWith(t, handler, "alice", browserAsk, browserEvent, false)
	byTokenWithoutSession = tokenMarks(t, handler, proxy.Token, "", browserAsk, browserEvent, true)
	requireMadeThrough(t, "personal-token mark without a session", byTokenWithoutSession.ThroughToken, "", "owner-proxy")
	tokenRead := markOf(t, agreementsOf(t, handler, "alice", "?ask="+browserAsk), browserEvent)
	requireMadeThrough(t, "read of the personal-token mark without a session", tokenRead.ThroughToken, "", "owner-proxy")
	if byTokenWithoutSession.ThroughToken.TokenID != proxy.ID || tokenRead.ThroughToken.TokenID != proxy.ID {
		t.Fatalf("the sessionless mark wrote and read token IDs %q and %q, want %q",
			byTokenWithoutSession.ThroughToken.TokenID, tokenRead.ThroughToken.TokenID, proxy.ID)
	}
	viaToken := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/me/agreements?ask="+proxyAsk, nil, proxy.Token)
	if viaToken.Code != http.StatusOK {
		t.Fatalf("the owner proxy's token reads alice's agreements: status=%d body=%s", viaToken.Code, viaToken.Body.String())
	}
	requireMadeThrough(t, "the owner proxy's mark as its token reads it", markOf(t, apitest.DecodeBody[agreementsPage](t, viaToken), proxyEvent).ThroughToken,
		proxySession, "owner-proxy")

	requireTheBrowserMarkWins(t, handler, "alice", proxyAsk, proxyEvent, func(what string, agreed bool) agreementWrite {
		t.Helper()
		return tokenMarks(t, handler, proxy.Token, proxySession, proxyAsk, proxyEvent, agreed)
	}, proxySession, "owner-proxy", false)
}

func signedSessionAgreement(t *testing.T, rig *testserver.BrokerTokenRig, askID string, event int64) agentAgreement {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	const token = "a-signed-in-session-token"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	return func(what string, agreed bool) agreementWrite {
		t.Helper()
		response := rig.Serve(caller.Presenting(t, http.MethodPut, "/api/v1/asks/"+askID+"/agreement", token,
			map[string]any{"answer_event_id": event, "agreed": agreed}))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		written := apitest.DecodeBody[agreementWrite](t, response)
		if written.AskID != askID || written.AnswerEventID != event {
			t.Fatalf("%s answered %+v, want the answer on answer event %d of ask %s", what, written, event, askID)
		}
		return written
	}
}

func TestAnAgreeMarkASignedInSessionMadeNamesThatSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "SIGNED", "Agreed by a signed-in session", "A spec")
	askID := testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asking", "Which transport?")
	browserAnswer(t, rig.Handler, askID, apitest.BrokerTestPerson, "Yes", nil)
	event := apitest.AnswerEventIDsOf(t, rig.Database, askID)[0]

	requireTheBrowserMarkWins(t, rig.Handler, apitest.BrokerTestPerson, askID, event,
		signedSessionAgreement(t, rig, askID, event), apitest.BrokerTestSession, "", true)
}

func TestLegacyAgreementWriterCannotRestoreSessionProof(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "LEGACY", "An older writer changes the mark", "A spec")
	askID := testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asking", "Which transport?")
	const login, session = apitest.BrokerTestPerson, apitest.BrokerTestSession
	browserAnswer(t, rig.Handler, askID, login, "Yes", nil)
	event := apitest.AnswerEventIDsOf(t, rig.Database, askID)[0]
	signedSessionAgreement(t, rig, askID, event)("the signed-in session marks the answer", true)

	before := markOf(t, agreementsOf(t, rig.Handler, login, "?ask="+askID), event).ThroughToken
	requireMadeThrough(t, "before the older writer", before, session, "")
	if !before.SessionProven || before.TokenID != "" {
		t.Fatalf("the signed-in session's stored mark has session_proven=%t and token_id=%q, want true and no token ID",
			before.SessionProven, before.TokenID)
	}

	const legacyUpdate = `
		update answer_agreements set token_id = $4, session = $5
		where login = $1 and ask_id = $2 and answer_event_id = $3
	`
	apitest.SeedExec(t, rig.Database, "the older writer changes the maker", legacyUpdate,
		login, askID, event, "older-token", "older-session")
	apitest.SeedExec(t, rig.Database, "the older writer restores the original maker", legacyUpdate,
		login, askID, event, nil, session)

	var hasProof bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select proved_maker is not null from answer_agreements
		where login = $1 and ask_id = $2 and answer_event_id = $3
	`, login, askID, event).Scan(&hasProof); err != nil {
		t.Fatalf("read the agreement after both legacy updates: %v", err)
	}
	if hasProof {
		t.Fatal("the older writer restored the original maker and the stored proof reattached")
	}
	after := markOf(t, agreementsOf(t, rig.Handler, login, "?ask="+askID), event).ThroughToken
	requireMadeThrough(t, "after the older writer restored the maker", after, session, "")
	if after.SessionProven || after.TokenID != "" {
		t.Fatalf("the restored maker has session_proven=%t and token_id=%q, want false and no token ID",
			after.SessionProven, after.TokenID)
	}
}

func TestAnAgreeMarkStaysOnTheAnswerItEndorsedWhenTheAnswerChanges(t *testing.T) {
	t.Parallel()
	for _, start := range []struct {
		name    string
		session string
	}{
		{"an answer through the approve token", "session-owner-proxy"},
		{"an answer in the browser", ""},
	} {
		t.Run(start.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			issue := apitest.CreateInteractionIssue(t, handler, "CHANGE", "A changed answer", "A spec")
			askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
			if start.session != "" {
				proxy := apitest.MintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
				tokenAnswer(t, handler, askID, proxy.Token, start.session, "Yes")
			} else {
				browserAnswer(t, handler, askID, "alice", "Yes", nil)
			}
			first := doneRowOf(t, doneAnswers(t, handler, "alice"), askID, "answer")
			if (first.ThroughToken != nil) != (start.session != "") {
				t.Fatalf("the first answer's through_token = %+v, want one exactly for the token's answer", first.ThroughToken)
			}
			requireEventID(t, "the first answer", first, apitest.AnswerEventIDsOf(t, database, askID)[0])
			agreeWith(t, handler, "alice", askID, *first.EventID, true)

			browserAnswer(t, handler, askID, "alice", "No", &first.Answer.At)
			events := apitest.AnswerEventIDsOf(t, database, askID)
			if len(events) != 2 {
				t.Fatalf("ask %s has answer events %v, want the first answer's and the change's", askID, events)
			}
			changed := doneAnswers(t, handler, "alice")
			var newer *doneRow
			for _, row := range doneRowsOf(changed, askID, "answer") {
				if row.EventID != nil && *row.EventID == events[1] {
					newer = &row
				}
			}
			if newer == nil || !newer.Current {
				t.Fatalf("the answers read = %+v, want the change as the ask's current answer, event %d", changed.Rows, events[1])
			}

			read := agreementsOf(t, handler, "alice", "")
			if len(read.Rows) != 1 {
				t.Fatalf("alice's agreements after the change = %+v, want the one mark on the first answer", read)
			}
			mark := read.Rows[0]
			if mark.AnswerEventID != *first.EventID || mark.Current {
				t.Fatalf("alice's mark after the change = %+v, want the first answer %d, no longer current", mark, *first.EventID)
			}
			change := mark.Change
			if change == nil || change.AnswerEventID != events[1] || !change.At.Equal(newer.Answer.At) {
				t.Fatalf("alice's mark after the change carries change %+v, want the change, event %d at %s", change, events[1], newer.Answer.At)
			}
			if change.By.Kind != "user" || change.By.ID != "alice" || change.By.Act != nil {
				t.Fatalf("the change was made by %+v, want alice in the browser, with no act", change.By)
			}
			for _, row := range read.Rows {
				if row.AnswerEventID == events[1] {
					t.Fatalf("alice's agreements hold a mark on the new answer %d: %+v", events[1], row)
				}
			}
		})
	}
}

func TestAgreementFollowsSameValueWritesToTheOriginalReceipt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SAME", "Repeated answer", "A spec")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	token := apitest.MintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson})
	tokenAnswer(t, handler, askID, token.Token, "session-proxy", "Yes")
	first := doneRowOf(t, doneAnswers(t, handler, "alice"), askID, "answer")
	original := apitest.AnswerEventIDsOf(t, database, askID)[0]
	agreeWith(t, handler, "alice", askID, original, true)

	current := func() doneRow {
		t.Helper()
		rows := doneRowsOf(doneAnswers(t, handler, "alice"), askID, "answer")
		index := slices.IndexFunc(rows, func(row doneRow) bool { return row.Current })
		if index == -1 {
			t.Fatalf("no current answer in history of ask %s: %+v", askID, rows)
		}
		return rows[index]
	}
	delegated := apitest.AnswerAsToken(t, handler, askID, token.Token, "session-delegated", map[string]any{
		"selected": []string{"Yes"}, "text": "\uFEFF", "expected_answer_at": first.Answer.At,
	})
	if delegated.Code != http.StatusOK {
		t.Fatalf("repeat through a token: status=%d body=%s", delegated.Code, delegated.Body.String())
	}
	second := current()
	if second.Answer.Text == nil || *second.Answer.Text != "\uFEFF" {
		t.Fatalf("the native same-value write must store the Unicode blank, got %+v", second.Answer)
	}
	browserAnswer(t, handler, askID, "alice", "Yes", &second.Answer.At)
	third := current()
	events := apitest.AnswerEventIDsOf(t, database, askID)
	if len(events) != 3 || third.EventID == nil || *third.EventID != events[2] {
		t.Fatalf("answer events = %v, want the original and two distinct same-value writes", events)
	}
	apitest.SeedExec(t, database, "record a mark from an older client on the latest same-value event", `
		insert into answer_agreements (login, ask_id, answer_event_id, answer_at, token_id, session)
		values ('alice', $1, $2, $3, $4, 'legacy-agent')
	`, askID, events[2], third.Answer.At, token.ID)
	page := agreementsOf(t, handler, "alice", "?ask="+askID+"&limit=1")
	if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].AnswerEventID != original || page.Rows[0].ThroughToken != nil {
		t.Fatalf("canonical agreement page = %+v, want one browser mark on event %d", page, original)
	}
	marks := agreementsOf(t, handler, "alice", "?ask="+askID).Rows
	if len(marks) != 1 || !marks[0].Current || marks[0].Change != nil || marks[0].AnswerEventID != original {
		t.Fatalf("after repeated answers, marks = %+v, want the current mark on original event %d", marks, original)
	}
	agreeWith(t, handler, "alice", askID, original, false)
	if cleared := agreementsOf(t, handler, "alice", "?ask="+askID); len(cleared.Rows) != 0 {
		t.Fatalf("removing the original mark left %+v", cleared.Rows)
	}
	response := putAgreement(t, handler, "alice", askID, events[2], true)
	if response.Code != http.StatusOK || apitest.DecodeBody[agreementWrite](t, response).AnswerEventID != original {
		t.Fatalf("mark from latest receipt %d: status=%d body=%s, want original receipt %d", events[2], response.Code, response.Body.String(), original)
	}
	browserAnswer(t, handler, askID, "alice", "No", &third.Answer.At)
	changed := apitest.AnswerEventIDsOf(t, database, askID)
	marks = agreementsOf(t, handler, "alice", "?ask="+askID).Rows
	if len(changed) != 4 || len(marks) != 1 || marks[0].Current || marks[0].Change == nil || marks[0].Change.AnswerEventID != changed[3] {
		t.Fatalf("after a different answer, marks = %+v, want only the genuine change", marks)
	}
	requireAgreementRefusal(t, "mark after a different answer", putAgreement(t, handler, "alice", askID, original, true),
		http.StatusConflict, "ANSWER_NOT_CURRENT")
	changedAnswer := current()
	browserAnswer(t, handler, askID, "alice", "Yes", &changedAnswer.Answer.At)
	requireAgreementRefusal(t, "mark after changing back to the original value", putAgreement(t, handler, "alice", askID, original, true),
		http.StatusConflict, "ANSWER_NOT_CURRENT")
}

func TestFoldingAnAgreementAliasCopiesSessionProof(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "FOLD", "A proved mark on a repeated answer", "A spec")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	const login, session = apitest.BrokerTestPerson, apitest.BrokerTestSession
	browserAnswer(t, handler, askID, login, "Yes", nil)
	first := doneRowOf(t, doneAnswers(t, handler, login), askID, "answer")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": "\uFEFF", "expected_answer_at": first.Answer.At,
	}, login)
	if response.Code != http.StatusOK {
		t.Fatalf("repeat the same answer: status=%d body=%s", response.Code, response.Body.String())
	}
	repeated := apitest.DecodeBody[model.Ask](t, response)
	events := apitest.AnswerEventIDsOf(t, database, askID)
	if len(events) != 2 || repeated.Answer == nil {
		t.Fatalf("the repeated answer was %+v with answer events %v, want a distinct same-value answer event", repeated.Answer, events)
	}
	original, alias := events[0], events[1]
	apitest.SeedExec(t, database, "an older proved alias and a later unproved original mark", `
		insert into answer_agreements (login, ask_id, answer_event_id, answer_at, agreed_at, session, proved_maker)
		values ($1, $2, $3, $4, now(), 'unproved-session', null),
		       ($1, $2, $5, $6, now() - interval '1 second', $7::text, array[null::text, $7::text])
	`, login, askID, original, first.Answer.At, alias, repeated.Answer.At, session)
	apitest.SeedExec(t, database, "record the folded maker before the browser upsert replaces it", `
		create table folded_agreement_makers (answer_event_id bigint, session text, proved_maker text[]);
		create function record_folded_agreement_maker() returns trigger language plpgsql as $$
		begin
			insert into folded_agreement_makers values (new.answer_event_id, new.session, new.proved_maker);
			return null;
		end $$;
		create trigger record_folded_agreement_maker after update on answer_agreements
		for each row when (new.session is not null) execute function record_folded_agreement_maker();
	`)

	written := agreeWith(t, handler, login, askID, original, true)
	requireMadeInBrowser(t, "the browser's mark after folding", written.ThroughToken)

	var copiedProof, aliasRemains bool
	if err := database.Pool.QueryRow(t.Context(), `
		select proved_maker is not distinct from array[null::text, $2::text],
		       exists (select from answer_agreements where login = $3 and answer_event_id = $4)
		from folded_agreement_makers where answer_event_id = $1 and session = $2
	`, original, session, login, alias).Scan(&copiedProof, &aliasRemains); err != nil {
		t.Fatalf("read the maker folded from alias event %d to original event %d: %v", alias, original, err)
	}
	if !copiedProof || aliasRemains {
		t.Fatalf("folding alias event %d into event %d copied the proof=%t and left the alias=%t, want true and false",
			alias, original, copiedProof, aliasRemains)
	}
}

var myAnswersHeadFixture = filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "dispatch-api", "my-answers-head.json")

var myAnswersVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))` +
	`|"(?:answer_)?event_id": (\d+)`)

func normalizeMyAnswers(t *testing.T, encoded []byte) []byte {
	t.Helper()
	kinds := []string{1: "uuid", 2: "time", 3: "event"}
	type found struct {
		start, end int
		kind       string
		value      string
	}
	var matches []found
	distinct := map[string][]string{}
	for _, match := range myAnswersVarying.FindAllSubmatchIndex(encoded, -1) {
		for group := 1; group < len(kinds); group++ {
			start, end := match[2*group], match[2*group+1]
			if start < 0 {
				continue
			}
			value := string(encoded[start:end])
			if !slices.Contains(distinct[kinds[group]], value) {
				distinct[kinds[group]] = append(distinct[kinds[group]], value)
			}
			matches = append(matches, found{start, end, kinds[group], value})
			break
		}
	}
	slices.SortFunc(distinct["time"], func(left, right string) int {
		leftTime, leftErr := time.Parse(time.RFC3339Nano, left)
		rightTime, rightErr := time.Parse(time.RFC3339Nano, right)
		if leftErr != nil || rightErr != nil {
			t.Fatalf("a time of the answers read is no RFC 3339 time: %q, %q", left, right)
		}
		return leftTime.Compare(rightTime)
	})
	slices.SortFunc(distinct["event"], func(left, right string) int {
		leftID, leftErr := strconv.ParseInt(left, 10, 64)
		rightID, rightErr := strconv.ParseInt(right, 10, 64)
		if leftErr != nil || rightErr != nil {
			t.Fatalf("an event id of the answers read is no integer: %q, %q", left, right)
		}
		return cmp.Compare(leftID, rightID)
	})
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stands := map[string]string{}
	for kind, values := range distinct {
		for index, value := range values {
			n := index + 1
			switch kind {
			case "uuid":
				stands[kind+" "+value] = fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
			case "time":
				stands[kind+" "+value] = epoch.Add(time.Duration(n) * time.Second).Format(time.RFC3339)
			default:
				stands[kind+" "+value] = strconv.Itoa(n)
			}
		}
	}
	var normalized []byte
	last := 0
	for _, match := range matches {
		normalized = append(normalized, encoded[last:match.start]...)
		normalized = append(normalized, stands[match.kind+" "+match.value]...)
		last = match.end
	}
	return append(normalized, encoded[last:]...)
}

// If this test fails because it is brittle, delete it.
func TestTheAnswersReadRecordsTheRowsTheDoneViewDraws(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "DONE", "The rows the Done view draws", "A spec")
	proxy := apitest.MintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	browserAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	browserAnswer(t, handler, browserAsk, "alice", "Yes", nil)
	proxyAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which region?")
	apitest.HandAskOn(t, handler, proxyAsk, "bob", "alice")
	if answered := apitest.AnswerAsToken(t, handler, proxyAsk, proxy.Token, "session-owner-proxy", map[string]any{
		"selected": []string{"No"}, "text": "The owner proxy's answer.",
	}); answered.Code != http.StatusOK {
		t.Fatalf("the owner proxy answers: status=%d body=%s", answered.Code, answered.Body.String())
	}
	replyAsk := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which database?")
	if replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": replyAsk, "body": "Alice's reply.",
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies: status=%d body=%s", replied.Code, replied.Body.String())
	}

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read alice's answers: status=%d body=%s", response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[donePage](t, response)
	if len(page.Rows) != 3 {
		t.Fatalf("alice's answers = %+v, want the reply, the owner proxy's answer and her own", page.Rows)
	}
	requireThroughToken(t, "the owner proxy's answer", doneRowOf(t, page, proxyAsk, "answer"), "session-owner-proxy", "owner-proxy",
		[]string{model.ScopePerson, model.ScopeApprove})
	proxyRow := doneRowOf(t, page, proxyAsk, "answer")
	requireEventID(t, "the owner proxy's answer", proxyRow, apitest.AnswerEventIDsOf(t, database, proxyAsk)[0])
	if proxyRow.WaitingOnPerson == nil || *proxyRow.WaitingOnPerson != "bob" {
		t.Fatalf("the owner proxy's answer = %+v, want bob as the person its ask waits on", proxyRow)
	}
	browserRow := doneRowOf(t, page, browserAsk, "answer")
	requireEventID(t, "alice's own answer", browserRow, apitest.AnswerEventIDsOf(t, database, browserAsk)[0])
	if browserRow.ThroughToken != nil {
		t.Fatalf("alice's own answer = %+v, want no through_token", browserRow)
	}
	if reply := doneRowOf(t, page, replyAsk, "reply"); reply.EventID != nil || reply.ThroughToken != nil {
		t.Fatalf("alice's reply = %+v, want no event_id or through_token", reply)
	}
	v1 := recordedAnswersRead(t, response)
	if strings.Count(string(v1), `"through_token"`) != 1 {
		t.Fatalf("the recorded answers read names through_token %d times, want once, on the owner proxy's answer:\n%s",
			strings.Count(string(v1), `"through_token"`), v1)
	}

	v2Response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers", nil, "alice")
	if v2Response.Code != http.StatusOK {
		t.Fatalf("read alice's answers on /api/v2: status=%d body=%s", v2Response.Code, v2Response.Body.String())
	}
	requireV2DoneRows(t, v2Response, page)
	v2 := recordedAnswersRead(t, v2Response)
	if strings.Count(string(v2), `"through_token"`) != 1 {
		t.Fatalf("the recorded /api/v2 answers read must name through_token once, on the owner proxy's answer:\n%s", v2)
	}
	if strings.Count(string(v2), `"ask_id"`) != 3 {
		t.Fatalf("the recorded /api/v2 answers read holds %d items, want the three /api/v1 lists:\n%s",
			strings.Count(string(v2), `"ask_id"`), v2)
	}

	requireRecordedAnswersRead(t, myAnswersHeadFixture, v1)
	requireRecordedAnswersRead(t, myAnswersHeadV2Fixture, v2)
}

var myAnswersHeadV2Fixture = filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "dispatch-api", "my-answers-head-v2.json")

func recordedAnswersRead(t *testing.T, response *httptest.ResponseRecorder) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.UseNumber()
	var body any
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode the answers read: %v", err)
	}
	encoded, err := json.MarshalIndent(body, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	return normalizeMyAnswers(t, append(encoded, '\n'))
}

func requireRecordedAnswersRead(t *testing.T, path string, got []byte) {
	t.Helper()
	if *apitest.UpdateFixtures {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", path)
		return
	}
	const rewrite = "go test -tags testhooks ./internal/dispatch/api/tests/asks -run '^TestTheAnswersReadRecordsTheRowsTheDoneViewDraws$' -count=1 -update"
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", path, rewrite, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the answers read this run served; when the change is meant, rewrite it with %s:\n%s",
			path, rewrite, got)
	}
}
