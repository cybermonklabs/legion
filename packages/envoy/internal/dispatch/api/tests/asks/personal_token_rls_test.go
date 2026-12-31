//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func hideContentOfUnseenIssues(t *testing.T, rig testserver.PersonalTokenRig) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "hide the asks of unseen issues, and the marks and answers on them", `
		alter table asks enable row level security;
		create policy asks_of_seen_issues on asks to dispatch_app
			using (issue_key is null or exists (select from issues where issues.key = asks.issue_key));
		alter table answer_agreements enable row level security;
		create policy marks_on_seen_asks on answer_agreements to dispatch_app
			using (exists (select from asks where asks.id = answer_agreements.ask_id));
		alter table person_answers enable row level security;
		create policy answers_to_seen_asks on person_answers to dispatch_app
			using (exists (select from asks where asks.id = person_answers.ask_id));
	`)
}

func askOf(t *testing.T, rig testserver.PersonalTokenRig, issue, person string) string {
	t.Helper()
	ask := testserver.OpenAskAs(t, rig.Handler, issue, "session-asking", "Which transport?")
	apitest.HandAskOn(t, rig.Handler, ask, person, apitest.AccessOwner)
	return ask
}

func requireSameAnswer(t *testing.T, owner, requests http.Handler, path, login string) {
	t.Helper()
	want := apitest.DispatchRequest(t, owner, http.MethodGet, path, nil, login)
	got := apitest.DispatchRequest(t, requests, http.MethodGet, path, nil, login)
	if want.Code != http.StatusOK || got.Code != want.Code || got.Body.String() != want.Body.String() {
		t.Fatalf("with every project public, %s answers a request %d %s, want the owner's %d %s", path, got.Code, got.Body, want.Code, want.Body)
	}
}

func TestAnAnswerCarriesTheScopesOfItsReadersOwnTokenAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPersonalTokenRig(t)
	open, private := rig.Project(t, "OPEN"), rig.Project(t, "PRIV")
	scopes := []string{model.ScopePerson, model.ScopeApprove}
	own := apitest.MintPersonalToken(t, rig.Handler, apitest.AccessFull, "own", scopes)
	other := apitest.MintPersonalToken(t, rig.Handler, apitest.AccessOwner, "other", scopes)
	answered := func(issue string) string {
		ask := askOf(t, rig, issue, apitest.AccessFull)
		tokenAnswer(t, rig.Handler, ask, own.Token, "session-answering", "Yes")
		return ask
	}
	openAsk, privateAsk, foreignAsk := answered(open), answered(private), answered(open)
	apitest.SeedExec(t, rig.Database, "record the answers without scopes",
		`update events set actor = actor #- '{act,scopes}' where type = 'ask.answered'`)
	apitest.SeedExec(t, rig.Database, "record another person's token on an answer",
		`update events set actor = jsonb_set(actor, '{act,token_id}', to_jsonb($2::text)) where type = 'ask.answered' and payload->>'id' = $1`,
		foreignAsk, other.ID)
	owner, requests := rig.On(t, rig.Database), rig.OnRequests(t)
	const named, unnamed = "/api/v1/me/answers", "/api/v2/me/answers"
	paths := []string{named, unnamed}
	for _, path := range paths {
		requireSameAnswer(t, owner, requests, path, apitest.AccessFull)
	}
	hideContentOfUnseenIssues(t, rig)
	requireAnswers := func(what string, want map[string][]string) {
		t.Helper()
		for _, path := range paths {
			response := apitest.DispatchRequest(t, requests, http.MethodGet, path, nil, apitest.AccessFull)
			apitest.RequireTaken(t, what+", "+path, response, http.StatusOK)
			page := apitest.DecodeBody[struct {
				Rows, Items []doneRow
				Total       int
			}](t, response)
			rows := slices.Concat(page.Rows, page.Items)
			if page.Total != len(want) || len(rows) != len(want) {
				t.Fatalf("%s, %s: %d rows and a total of %d, want %d: %+v", what, path, len(rows), page.Total, len(want), rows)
			}
			for _, row := range rows {
				held, listed := want[row.AskID]
				if !listed {
					t.Fatalf("%s, %s lists ask %s, want %v", what, path, row.AskID, want)
				}
				if path == named {
					requireThroughToken(t, what, row, "session-answering", "own", held)
				}
			}
		}
	}
	every := map[string][]string{openAsk: scopes, privateAsk: scopes, foreignAsk: {}}
	requireAnswers("with every project public", every)
	rig.MakePrivate(t, "PRIV")
	requireAnswers("to a reader who does not see the private project", map[string][]string{openAsk: scopes, foreignAsk: {}})
	rig.Admit(t, "PRIV", apitest.AccessFull)
	requireAnswers("to a reader who sees the private project", every)
	rig.MakeRestricted(t, apitest.AccessFull)
	for _, path := range paths {
		requireAgreementRefusal(t, "a limited member reads "+path, apitest.DispatchRequest(t, requests, http.MethodGet, path, nil, apitest.AccessFull),
			http.StatusForbidden, "RESTRICTED_MEMBER")
	}
}

func TestAnAgreementNamesItsReadersOwnTokenAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPersonalTokenRig(t)
	open, private := rig.Project(t, "OPEN"), rig.Project(t, "PRIV")
	scopes := []string{model.ScopePerson, model.ScopeApprove}
	own := apitest.MintPersonalToken(t, rig.Handler, apitest.AccessFull, "own", scopes)
	other := apitest.MintPersonalToken(t, rig.Handler, apitest.AccessOwner, "other", scopes)
	owner, requests := rig.On(t, rig.Database), rig.OnRequests(t)
	hideContentOfUnseenIssues(t, rig)
	const session = "session-agreeing"
	asks := map[int64]string{}
	marked := func(issue string) int64 {
		ask := askOf(t, rig, issue, apitest.AccessFull)
		browserAnswer(t, rig.Handler, ask, apitest.AccessFull, "Yes", nil)
		event := apitest.AnswerEventIDsOf(t, rig.Database, ask)[0]
		asks[event] = ask
		mark := tokenMarks(t, requests, own.Token, session, ask, event, true)
		requireMadeThrough(t, "the mark as the route answers it", mark.ThroughToken, session, "own")
		return event
	}
	openMark, privateMark, foreignMark := marked(open), marked(private), marked(open)
	apitest.SeedExec(t, rig.Database, "record another person's token on a mark",
		`update answer_agreements set token_id = $2 where answer_event_id = $1`, foreignMark, other.ID)
	requireSameAnswer(t, owner, requests, "/api/v1/me/agreements", apitest.AccessFull)
	requireSameAnswer(t, owner, requests, "/api/v2/me/agreements", apitest.AccessFull)
	requireMarks := func(what string, want map[int64]string) {
		t.Helper()
		page := agreementsOf(t, requests, apitest.AccessFull, "")
		response := apitest.DispatchRequest(t, requests, http.MethodGet, "/api/v2/me/agreements", nil, apitest.AccessFull)
		apitest.RequireTaken(t, what+", on /api/v2", response, http.StatusOK)
		v2 := apitest.DecodeBody[struct {
			Items []agreementRow
			Total int
		}](t, response)
		for _, listed := range []agreementsPage{page, {Rows: v2.Items, Total: v2.Total}} {
			if listed.Total != len(want) || len(listed.Rows) != len(want) {
				t.Fatalf("%s: %d marks and a total of %d, want %d: %+v", what, len(listed.Rows), listed.Total, len(want), listed.Rows)
			}
			for event, name := range want {
				requireMadeThrough(t, what, markOf(t, listed, event).ThroughToken, session, name)
			}
		}
	}
	every := map[int64]string{openMark: "own", privateMark: "own", foreignMark: ""}
	requireMarks("with every project public", every)
	rig.MakePrivate(t, "PRIV")
	requireMarks("to a reader who does not see the private project", map[int64]string{openMark: "own", foreignMark: ""})
	requireAgreementRefusal(t, "a mark on an unseen ask", putAgreement(t, requests, apitest.AccessFull, asks[privateMark], privateMark, true),
		http.StatusNotFound, "NOT_FOUND")
	requireAgreementRefusal(t, "a mark on an unseen ask, on /api/v2", apitest.DispatchRequest(t, requests, http.MethodPut, "/api/v2/asks/"+asks[privateMark]+"/agreement",
		map[string]any{"answer_event_id": privateMark, "agreed": true}, apitest.AccessFull), http.StatusNotFound, "ASK_NOT_FOUND")
	rig.Admit(t, "PRIV", apitest.AccessFull)
	requireMarks("to a reader who sees the private project", every)
	apitest.RequireTaken(t, "revoke the token", apitest.DispatchRequest(t, requests, http.MethodDelete, "/api/v1/me/agent-tokens/"+own.ID, nil, apitest.AccessFull), http.StatusNoContent)
	requireMarks("after the token is revoked", every)
	rig.MakeRestricted(t, apitest.AccessFull)
	requireAgreementRefusal(t, "a limited member reads their agreements",
		apitest.DispatchRequest(t, requests, http.MethodGet, "/api/v1/me/agreements", nil, apitest.AccessFull), http.StatusForbidden, "RESTRICTED_MEMBER")
}
