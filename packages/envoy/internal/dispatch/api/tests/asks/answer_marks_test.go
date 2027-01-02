//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type answerMarks struct {
	Items []answerMarkRow `json:"items"`
	Total int             `json:"total"`
}

type answerMarkRow struct {
	Kind         string     `json:"kind"`
	ID           string     `json:"id"`
	Agreed       *bool      `json:"agreed"`
	AgreedAt     *string    `json:"agreed_at"`
	AnswerAt     *string    `json:"answer_at"`
	AskID        *string    `json:"ask_id"`
	Current      *bool      `json:"current"`
	ThroughToken *markToken `json:"through_token"`
}

type marksSender func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder

func marksAs(handler http.Handler, login string) marksSender {
	return func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, method, path, body, login)
	}
}

func agreed(event int64, with bool) map[string]any {
	return map[string]any{"kind": "answer", "id": strconv.FormatInt(event, 10), "agreed": with}
}

func (send marksSender) patch(t *testing.T, items ...map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items})
}

func (send marksSender) write(t *testing.T, what string, updated int, kept []string, items ...map[string]any) {
	t.Helper()
	response := send.patch(t, items...)
	apitest.RequireTaken(t, what, response, http.StatusOK)
	wrote := apitest.DecodeBody[struct {
		Updated int
		Kept    []struct{ Kind, ID string }
	}](t, response)
	var got []string
	for _, mark := range wrote.Kept {
		got = append(got, mark.Kind+" "+mark.ID)
	}
	if wrote.Updated != updated || !slices.Equal(got, kept) {
		t.Fatalf("%s answered %s, want %d updated and %v kept", what, response.Body, updated, kept)
	}
}

func (send marksSender) read(t *testing.T, ids ...string) answerMarks {
	t.Helper()
	query := url.Values{"kind": {"answer"}}
	if len(ids) > 0 {
		query.Set("ids", strings.Join(ids, ","))
	}
	response := send(t, http.MethodGet, "/api/v2/me/marks?"+query.Encode(), nil)
	apitest.RequireTaken(t, "read the answer marks", response, http.StatusOK)
	return apitest.DecodeBody[answerMarks](t, response)
}

func (send marksSender) one(t *testing.T, event int64) answerMarkRow {
	t.Helper()
	page := send.read(t, strconv.FormatInt(event, 10))
	if len(page.Items) != 1 || page.Total != 1 || page.Items[0].Agreed == nil {
		t.Fatalf("the mark on the answer of event %d = %+v, want one row that says whether it is agreed with", event, page)
	}
	return page.Items[0]
}

func (send marksSender) requireNoPinOrAgreement(t *testing.T, after string) {
	t.Helper()
	for _, kind := range []string{"issue", "answer"} {
		response := send(t, http.MethodGet, "/api/v2/me/marks?kind="+kind, nil)
		apitest.RequireTaken(t, "read every mark of the kind "+kind, response, http.StatusOK)
		if page := apitest.DecodeBody[answerMarks](t, response); page.Total != 0 {
			t.Errorf("after %s the marks are %s, want none", after, response.Body)
		}
	}
}

func answeredAsk(t *testing.T, handler http.Handler, issue, question string) string {
	t.Helper()
	ask := testserver.OpenAskAs(t, handler, issue, "session-asking", question)
	browserAnswer(t, handler, ask, "alice", "Yes", nil)
	return ask
}

func TestAnAnswerIsAgreedWithThroughTheMarksAsThroughItsOwnRoute(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "AGREE", "Agreeing with an answer", "A spec")
	alice, bob := marksAs(handler, "alice"), marksAs(handler, "bob")
	var asks []string
	var events []int64
	for _, question := range []string{"Which transport?", "Which region?", "Which database?"} {
		ask := answeredAsk(t, handler, issue.Key, question)
		asks, events = append(asks, ask), append(events, apitest.AnswerEventIDsOf(t, database, ask)[0])
	}
	if unmarked := alice.one(t, events[0]); *unmarked.Agreed || unmarked.AgreedAt != nil || unmarked.Current != nil || unmarked.AskID == nil || *unmarked.AskID != asks[0] || unmarked.AnswerAt == nil {
		t.Fatalf("the answer before any mark = %+v, want it not agreed with, with its ask and its time and no current", unmarked)
	}
	agreeWith(t, handler, "alice", asks[0], events[0], true)
	alice.write(t, "agree with two answers and pin their issue", 3, nil,
		agreed(events[1], true), map[string]any{"kind": "issue", "id": issue.Key, "pinned": true}, agreed(events[2], true))
	alice.write(t, "agree with one of them again", 0, nil, agreed(events[1], true))

	rows := agreementsOf(t, handler, "alice", "")
	listed := alice.read(t)
	if rows.Total != 3 || listed.Total != 3 || len(listed.Items) != 3 {
		t.Fatalf("alice's marks = %+v, and by the route of their own %+v, want the three in both", listed, rows)
	}
	for index, row := range rows.Rows {
		mark := listed.Items[index]
		if mark.Kind != "answer" || mark.ID != strconv.FormatInt(row.AnswerEventID, 10) || !*mark.Agreed || *mark.AskID != row.AskID ||
			*mark.AgreedAt != apiform.Timestamp(row.AgreedAt) || *mark.AnswerAt != apiform.Timestamp(row.AnswerAt) || mark.ThroughToken != nil {
			t.Errorf("mark %d of alice's = %+v, want the row at its place in the other list: %+v", index, mark, row)
		}
	}
	if bobs := bob.read(t); bobs.Total != 0 || len(bobs.Items) != 0 {
		t.Fatalf("bob's marks = %+v, want none: alice's are hers", bobs)
	}
	bob.write(t, "bob takes off an agreement that he did not make", 0, nil, agreed(events[1], false))

	alice.write(t, "take off the one that the other route stored", 1, nil, agreed(events[0], false))
	if cleared := alice.one(t, events[0]); *cleared.Agreed {
		t.Fatalf("after agreed false the mark = %+v, want it not agreed with", cleared)
	}
	if left := alice.read(t); left.Total != 2 || agreementsOf(t, handler, "alice", "?ask="+asks[0]).Total != 0 {
		t.Fatalf("after agreed false alice's marks = %+v, want the other two", left)
	}
}

func TestAnAgreementThatIsRefusedLeavesItsWholeListUnwritten(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "AGREE", "Agreeing with an answer", "A spec")
	alice := marksAs(handler, "alice")
	good := apitest.AnswerEventIDsOf(t, database, answeredAsk(t, handler, issue.Key, "Which transport?"))[0]
	event := apitest.AnswerEventIDsOf(t, database, answeredAsk(t, handler, issue.Key, "Which region?"))[0]
	var other int64
	if err := database.Pool.QueryRow(t.Context(), `select min(id) from events where type = 'ask.opened'`).Scan(&other); err != nil {
		t.Fatalf("read an event that records no answer: %v", err)
	}
	named := strconv.FormatInt(event, 10)
	for what, refused := range map[string]struct {
		mark   map[string]any
		status int
		code   string
		says   string
	}{
		"an event that records no answer": {agreed(other, true), http.StatusNotFound, "ANSWER_NOT_FOUND", "no answer has the id " + strconv.FormatInt(other, 10)},
		"an event that nothing holds":     {agreed(event+1_000_000, true), http.StatusNotFound, "ANSWER_NOT_FOUND", "no answer has the id " + strconv.FormatInt(event+1_000_000, 10)},
		"an id that is no number":         {map[string]any{"kind": "answer", "id": "first", "agreed": true}, http.StatusNotFound, "ANSWER_NOT_FOUND", "no answer has the id first"},
		"the number in another form":      {map[string]any{"kind": "answer", "id": "0" + named, "agreed": true}, http.StatusNotFound, "ANSWER_NOT_FOUND", "no answer has the id 0" + named},
		"no agreed":                       {map[string]any{"kind": "answer", "id": named}, http.StatusBadRequest, "INVALID_INPUT", "agreed is required"},
		"an agreed that is no boolean":    {map[string]any{"kind": "answer", "id": named, "agreed": "yes"}, http.StatusBadRequest, "INVALID_INPUT", "the answer mark on " + named},
		"one answer named twice":          {agreed(good, false), http.StatusBadRequest, "INVALID_INPUT", "twice"},
	} {
		pin := map[string]any{"kind": "issue", "id": issue.Key, "pinned": true}
		t.Run(what, func(t *testing.T) {
			apitest.RequireRefused(t, alice.patch(t, pin, agreed(good, true), refused.mark), refused.status, refused.code, refused.says)
		})
		alice.requireNoPinOrAgreement(t, what)
	}
}

// TestAListOfMarksWhoseFirstRunMeetsAnotherWriteIsJudgedAnewAndWrittenOnce has Postgres end the first run of a list, which
// Dispatch then runs again. The second run writes each mark and each event once. Where the answer or the issue's mark moved
// between the two runs, it refuses the whole list.
func TestAListOfMarksWhoseFirstRunMeetsAnotherWriteIsJudgedAnewAndWrittenOnce(t *testing.T) {
	t.Parallel()
	const marks = "/api/v2/me/marks"
	type marked struct{ issue, ask string }
	for name, run := range map[string]struct {
		ends   store.ConflictPlace
		moves  func(t *testing.T, handler http.Handler, database *store.Store, on marked)
		code   string
		events int64
	}{
		"ended at its first write": {ends: store.BeforeFirstWrite, events: 2},
		"ended at its commit":      {ends: store.CommitConflict, events: 2},
		"the answer was replaced": {ends: store.CommitConflict, code: "ASK_ANSWER_CHANGED",
			moves: func(t *testing.T, handler http.Handler, database *store.Store, on marked) {
				answer := apitest.StoredAskAnswer(t, database, on.ask)
				browserAnswer(t, handler, on.ask, "alice", "No", &answer.At)
			}},
		"another tab wrote the issue's mark": {ends: store.CommitConflict, code: "PRECONDITION_FAILED", events: 1,
			moves: func(t *testing.T, handler http.Handler, _ *store.Store, on marked) {
				apitest.RequireTaken(t, "the other tab's write", marksAs(handler, "alice")(t, http.MethodPatch, marks+"/issue/"+on.issue,
					map[string]any{"pinned": false, "seq": 7}), http.StatusOK)
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
			issue := apitest.CreateInteractionIssue(t, handler, "AGAIN", "A list that runs twice", "A spec").Key
			on := marked{issue: issue, ask: answeredAsk(t, handler, issue, "Which transport?")}
			answer := apitest.AnswerEventIDsOf(t, database, on.ask)[0]
			open := testserver.OpenAskAs(t, handler, issue, "session-asking", "Which region?")
			alice := marksAs(handler, "alice")
			events := func() int64 {
				return apitest.CountRows(t, database, `select count(*) from events where type = 'user_state.updated'`)
			}
			apitest.ArmConflict(t, handler, http.MethodPatch, marks, 1, run.ends, "")
			between := 0
			api.SetServerWriteAttemptWaitForTest(served, func() time.Duration {
				if between++; run.moves != nil {
					run.moves(t, handler, database, on)
				}
				return 0
			})
			before := events()
			response := alice.patch(t, agreed(answer, true), map[string]any{"kind": "issue", "id": issue, "pinned": true, "seq": 5},
				map[string]any{"kind": "ask", "id": open, "snoozed_until": "2100-01-01T00:00:00Z"})
			if attempts := testserver.AttemptsOf(t, handler, http.MethodPatch, marks); len(attempts) != 2 || between != 1 {
				t.Fatalf("the list answered %d %s after %+v, want two runs of it", response.Code, response.Body, attempts)
			}
			stored := 1
			if run.code == "" {
				apitest.RequireTaken(t, "the list", response, http.StatusOK)
				if wrote := apitest.DecodeBody[struct{ Updated int }](t, response).Updated; wrote != 3 {
					t.Errorf("the list answered %s, want its three marks updated", response.Body)
				}
			} else {
				stored = 0
				apitest.RequireRefused(t, response, http.StatusConflict, run.code)
			}
			for _, narrowed := range []string{"kind=answer", "kind=issue&has=pinned", "kind=ask"} {
				listed := alice(t, http.MethodGet, marks+"?"+narrowed, nil)
				apitest.RequireTaken(t, "read the marks of "+narrowed, listed, http.StatusOK)
				if page := apitest.DecodeBody[answerMarks](t, listed); page.Total != stored {
					t.Errorf("the marks of %s are %s, want %d", narrowed, listed.Body, stored)
				}
			}
			if wrote := events() - before; wrote != run.events {
				t.Errorf("the two runs left %d events of marks, want %d", wrote, run.events)
			}
		})
	}
}

func TestOnlyTheAnswerThatTheAskHoldsNowIsAgreedWithThroughTheMarks(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CHANGE", "A changed answer", "A spec")
	alice, bob := marksAs(handler, "alice"), marksAs(handler, "bob")
	ask := answeredAsk(t, handler, issue.Key, "Which transport?")
	replaced := apitest.AnswerEventIDsOf(t, database, ask)[0]
	alice.write(t, "agree with the first answer", 1, nil, agreed(replaced, true))
	browserAnswer(t, handler, ask, "alice", "No", &doneRowOf(t, doneAnswers(t, handler, "alice"), ask, "answer").Answer.At)
	holds := apitest.AnswerEventIDsOf(t, database, ask)[1]

	pin := map[string]any{"kind": "issue", "id": issue.Key, "pinned": true}
	apitest.RequireRefused(t, bob.patch(t, pin, agreed(replaced, true)), http.StatusConflict, "ASK_ANSWER_CHANGED", strconv.FormatInt(replaced, 10))
	bob.requireNoPinOrAgreement(t, "the refused agreement")
	apitest.RequireRefused(t, alice.patch(t, agreed(replaced, false)), http.StatusConflict, "ASK_ANSWER_CHANGED", strconv.FormatInt(replaced, 10))
	if mark := alice.one(t, replaced); !*mark.Agreed || mark.Current == nil || *mark.Current {
		t.Fatalf("alice's mark on the replaced answer = %+v, want it where she put it, and not current", mark)
	}
	if mark := alice.one(t, holds); *mark.Agreed {
		t.Fatalf("alice's mark on the new answer = %+v, want none: she agreed with the one before", mark)
	}
	named := agreed(holds, true)
	named["current"] = false
	bob.write(t, "agree with the answer that the ask holds, in an item that says what only a read answers", 1, nil, named)
	if mark := bob.one(t, holds); !*mark.Agreed || mark.Current == nil || !*mark.Current {
		t.Fatalf("bob's mark on the answer that the ask holds = %+v, want it agreed with and current", mark)
	}
}

func TestAnAgentNeitherReplacesNorTakesOffThePersonsAgreementThroughTheMarks(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "MAKER", "Who agreed", "A spec")
	proxy := apitest.MintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	const session = "session-owner-proxy"
	event := apitest.AnswerEventIDsOf(t, database, answeredAsk(t, handler, issue.Key, "Which transport?"))[0]
	alice := marksAs(handler, "alice")
	agent := marksSender(func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		if method != http.MethodGet {
			path += "?session=" + session
		}
		return apitest.AgentRequest(t, handler, method, path, body, proxy.Token)
	})
	on, off, name := agreed(event, true), agreed(event, false), strconv.FormatInt(event, 10)

	agent.write(t, "the agent agrees", 1, nil, on)
	for who, send := range map[string]marksSender{"alice": alice, "the agent": agent} {
		requireMadeThrough(t, "the agent's mark as "+who+" reads it", send.one(t, event).ThroughToken, session, "owner-proxy")
	}
	agent.write(t, "the agent agrees again", 0, nil, on)
	agent.write(t, "the agent takes off its own mark", 1, nil, off)
	agent.write(t, "the agent takes off a mark that is not there", 0, nil, off)
	agent.write(t, "the agent agrees before the person", 1, nil, on)

	alice.write(t, "the person agrees over the agent", 1, nil, on)
	own := alice.one(t, event)
	requireMadeInBrowser(t, "the person's mark", own.ThroughToken)
	requireOwn := func(after string) {
		t.Helper()
		mark := alice.one(t, event)
		requireMadeInBrowser(t, "after "+after+" the mark", mark.ThroughToken)
		if !*mark.Agreed || *mark.AgreedAt != *own.AgreedAt {
			t.Fatalf("after %s the mark = %+v, want the person's own, %+v", after, mark, own)
		}
	}
	agent.write(t, "the agent agrees over the person, beside a pin", 1, []string{"answer " + name},
		on, map[string]any{"kind": "issue", "id": issue.Key, "pinned": false})
	requireOwn("the agent's agreement")
	alice.write(t, "the person agrees again", 0, nil, on)
	agent.write(t, "the agent takes off the person's mark, beside a pin", 1, []string{"answer " + name},
		off, map[string]any{"kind": "issue", "id": issue.Key, "pinned": true})
	requireOwn("the agent's withdrawal")

	alice.write(t, "the person takes off their own mark", 1, nil, off)
	agent.write(t, "the agent agrees after that", 1, nil, on)
	alice.write(t, "the person takes off the agent's mark", 1, nil, off)
	if mark := alice.one(t, event); *mark.Agreed {
		t.Fatalf("after the person's withdrawal the mark = %+v, want none", mark)
	}
}

func restoredAnswer(t *testing.T) (handler http.Handler, ask string, first, again int64) {
	t.Helper()
	handler, database := testserver.BlockAskHandler(t)
	issue, ask := apitest.SeedBlockAsk(t, handler, "Restored history", "decision", apitest.TransportAsk, "Which transport?")
	apitest.RequireTaken(t, "answer the ask of the block", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask+"/state", map[string]any{
		"state": "answered", "selected": []string{"REST"}, "expected_edited_at": testserver.ReadBlockAsk(t, handler, ask).EditedAt,
	}, "alice"), http.StatusOK)
	edit := func(what, settled string, op map[string]string) {
		t.Helper()
		apitest.RequireTaken(t, what, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits",
			map[string]any{"ops": []map[string]string{op}}, "bob"), http.StatusOK)
		apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, settled)
	}
	edit("delete the block", "after-the-deletion", map[string]string{"op": "delete", "block": "decision"})
	apitest.SeedExec(t, database, "retract the ask with its block", `
		select by_hand.settle($1, 'resolved', null, jsonb_build_object('kind', 'retracted', 'reason', 'removed from the document in version 3',
			'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'), 'at', now()))`, ask)
	edit("restore the block", "after-the-return", map[string]string{"op": "insert", "after": "end", "markdown": apitest.TransportAsk})
	events := apitest.AnswerEventIDsOf(t, database, ask)
	if len(events) != 2 {
		t.Fatalf("the restored answer has the events %v, want the first and the one of the restoration", events)
	}
	return handler, ask, events[0], events[1]
}

func TestARestoredAnswerIsOneMarkUnderEitherOfItsEvents(t *testing.T) {
	t.Parallel()
	handler, ask, first, again := restoredAnswer(t)
	alice := marksAs(handler, "alice")
	lower, higher := strconv.FormatInt(first, 10), strconv.FormatInt(again, 10)
	requireOne := func(after string, with bool) {
		t.Helper()
		for what, ids := range map[string][]string{"the first event": {lower}, "the later event": {higher}, "both events": {higher, lower}} {
			page := alice.read(t, ids...)
			if len(page.Items) != 1 || page.Total != 1 || page.Items[0].ID != lower || *page.Items[0].Agreed != with {
				t.Errorf("after %s, the mark by %s = %+v, want one row of %s, agreed: %t", after, what, page, lower, with)
			}
		}
	}
	requireOne("the restoration", false)
	alice.write(t, "agree by the later event", 1, nil, agreed(again, true))
	requireOne("the agreement by the later event", true)
	if row := markOf(t, agreementsOf(t, handler, "alice", ""), first); !row.Current {
		t.Fatalf("the route of its own lists %+v, want the mark under the first event", row)
	}
	alice.write(t, "agree by the first event too", 0, nil, agreed(first, true))
	alice.write(t, "take it off by the first event", 1, nil, agreed(first, false))
	requireOne("the withdrawal by the first event", false)
	agreeWith(t, handler, "alice", ask, first, true)
	requireOne("the agreement that the other route stored", true)
	alice.write(t, "take that off by the later event", 1, nil, agreed(again, false))
	requireOne("the withdrawal by the later event", false)
	apitest.RequireRefused(t, alice.patch(t, agreed(first, true), agreed(again, false)), http.StatusBadRequest, "INVALID_INPUT", higher, "twice")
	requireOne("the refused list", false)
}
