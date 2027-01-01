//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// An open ask waits on the human until someone replies; a session's plain reply
// keeps it that way, a session's progress note (turn agent) keeps the turn with
// the agent, and a human's reply always hands the turn to the agent, whatever
// turn the request claims.
func TestAskReplyTurnDecidesWhoTheAskWaitsOn(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Turns", "spec")
	askID := testserver.OpenTurnAsk(t, handler, issue.Key, "Which auditor?")

	fresh := apitest.ReadInboxRow(t, handler, askID)
	if fresh.WaitingOn != "human" || fresh.LastReply != nil {
		t.Fatalf("unreplied inbox row = %#v, want waiting_on human with no last_reply", fresh)
	}

	human := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Which auditors are available?", "ask_id": askID, "turn": "human",
	}, "alice")
	if human.Code != http.StatusCreated {
		t.Fatalf("human reply: status=%d body=%s", human.Code, human.Body.String())
	}
	if comment := apitest.DecodeBody[model.Comment](t, human); comment.Turn == nil || *comment.Turn != "agent" {
		t.Fatalf("human reply turn = %#v, want agent regardless of the requested turn", comment.Turn)
	}
	if row := apitest.ReadInboxRow(t, handler, askID); row.WaitingOn != "agent" || row.LastReply == nil || row.LastReply.Author.Kind != "user" {
		t.Fatalf("inbox row after human reply = %#v, want waiting_on agent", row)
	}
	if payload := apitest.LatestCommentCreatedPayload(t, handler, issue.Key); payload["ask_waiting_on"] != "agent" {
		t.Fatalf("comment.created after human reply = %#v, want ask_waiting_on agent", payload)
	}

	progress := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Dispatched two auditors, back with results.", "ask_id": askID, "turn": "agent", "actor": apitest.SessionActor(),
	})
	if progress.Code != http.StatusCreated {
		t.Fatalf("progress note: status=%d body=%s", progress.Code, progress.Body.String())
	}
	if comment := apitest.DecodeBody[model.Comment](t, progress); comment.Turn == nil || *comment.Turn != "agent" {
		t.Fatalf("progress note turn = %#v, want agent", comment.Turn)
	}
	if row := apitest.ReadInboxRow(t, handler, askID); row.WaitingOn != "agent" || row.LastReply == nil || row.LastReply.Author.Kind != "session" {
		t.Fatalf("inbox row after progress note = %#v, want waiting_on agent with the session's last_reply", row)
	}
	if detail := apitest.ReadAskDetail(t, handler, askID); detail.WaitingOn != "agent" {
		t.Fatalf("ask detail after progress note = %#v, want waiting_on agent", detail)
	}
	if payload := apitest.LatestCommentCreatedPayload(t, handler, issue.Key); payload["ask_waiting_on"] != "agent" || payload["turn"] != "agent" {
		t.Fatalf("comment.created after progress note = %#v, want ask_waiting_on and turn agent", payload)
	}

	plain := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Both auditors pick the first option; your call.", "ask_id": askID, "actor": apitest.SessionActor(),
	})
	if plain.Code != http.StatusCreated {
		t.Fatalf("plain reply: status=%d body=%s", plain.Code, plain.Body.String())
	}
	if comment := apitest.DecodeBody[model.Comment](t, plain); comment.Turn == nil || *comment.Turn != "human" {
		t.Fatalf("plain session reply turn = %#v, want human by default", comment.Turn)
	}
	if row := apitest.ReadInboxRow(t, handler, askID); row.WaitingOn != "human" {
		t.Fatalf("inbox row after plain reply = %#v, want waiting_on human", row)
	}
	if payload := apitest.LatestCommentCreatedPayload(t, handler, issue.Key); payload["ask_waiting_on"] != "human" {
		t.Fatalf("comment.created after plain reply = %#v, want ask_waiting_on human", payload)
	}

	asks := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/asks?state=open", nil)
	if asks.Code != http.StatusOK {
		t.Fatalf("list issue asks: status=%d body=%s", asks.Code, asks.Body.String())
	}
	if listed := apitest.DecodeBody[core.PageForTest[apitest.TurnAskRow]](t, asks).Items; len(listed) != 1 || listed[0].WaitingOn != "human" {
		t.Fatalf("issue asks = %#v, want the one open ask waiting on human", listed)
	}
	detail := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil)
	if detail.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	if open := apitest.DecodeBody[struct {
		OpenAsks []apitest.TurnAskRow `json:"open_asks"`
	}](t, detail).OpenAsks; len(open) != 1 || open[0].WaitingOn != "human" || open[0].LastReply == nil || open[0].LastReply.Author.Kind != "session" {
		t.Fatalf("issue open_asks = %#v, want waiting_on human beside the session's last_reply", open)
	}
}

func TestWithdrawAnswerReturnsTheTurnToThePerson(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Withdraw after a reply", "A spec.")
	apitest.AssignIssue(t, handler, issue.Key, "alice")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	v1Path := "/api/v1/asks/" + ask.ID
	v2Path := "/api/v2/asks/" + ask.ID

	replyOnAsk := func(body string) model.Comment {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": body, "ask_id": ask.ID, "turn": "agent",
		}, "alice")
		apitest.RequireTaken(t, "Reply on the ask", response, http.StatusCreated)
		reply := apitest.DecodeBody[model.Comment](t, response)
		if reply.ID == "" || reply.Turn == nil || *reply.Turn != "agent" {
			t.Fatalf("reply on the ask response = %+v, want a saved reply with turn agent", reply)
		}
		return reply
	}
	checkV1 := func(t *testing.T, wantTurn string, reply model.Comment) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, v1Path, nil, "alice")
		apitest.RequireTaken(t, v1Path, response, http.StatusOK)
		detail := apitest.DecodeBody[askroutes.AskRead](t, response)
		if detail.Ask.WaitingOn != wantTurn {
			t.Errorf("%s waiting_on = %q, want %q", v1Path, detail.Ask.WaitingOn, wantTurn)
		}
		replies := detail.Replies
		if len(replies) == 0 || replies[len(replies)-1].ID != reply.ID ||
			replies[len(replies)-1].Turn == nil || *replies[len(replies)-1].Turn != "agent" {
			t.Errorf("%s replies = %+v, want the latest reply %s with turn agent", v1Path, replies, reply.ID)
		}
	}
	readInbox := func(t *testing.T, path string) apiinbox.MeInboxForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		apitest.RequireTaken(t, path, response, http.StatusOK)
		return apitest.DecodeBody[apiinbox.MeInboxForTest](t, response)
	}
	checkInboxCount := func(t *testing.T, want int) {
		t.Helper()
		const path = "/api/v2/me/inbox?shape=counts"
		if got := readInbox(t, path).Counts.AsksWaiting; got != want {
			t.Errorf("%s counts.asks_waiting = %d, want %d", path, got, want)
		}
	}

	reply := replyOnAsk("Which release would this ship in?")
	checkV1(t, "agent", reply)
	checkInboxCount(t, 0)
	answered := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if answered.State != "answered" || answered.Answer == nil || answered.Answer.At.IsZero() {
		t.Fatalf("answer response = %+v, want the answered ask with its answer time", answered)
	}
	withdraw := apitest.DispatchRequest(t, handler, http.MethodPut, v2Path+"/state", map[string]any{
		"state": "open", "expected_answer_at": apiform.Timestamp(answered.Answer.At),
	}, "alice")
	apitest.RequireTaken(t, "withdraw the answer", withdraw, http.StatusOK)
	if reopened := apitest.DecodeBody[displaymodel.AskWriteV2](t, withdraw); reopened.ID != ask.ID || reopened.State != "open" || reopened.Answer != nil {
		t.Fatalf("withdraw response = %+v, want the same ask open without an answer", reopened)
	}

	checkReopened := func(t *testing.T, waitingOn string, last *model.AskLastReply) {
		t.Helper()
		if waitingOn != "human" {
			t.Errorf("waiting_on = %q, want human", waitingOn)
		}
		if last == nil || last.Author.Kind != "user" || last.Author.ID != "alice" || last.CreatedAt != apiform.Timestamp(reply.CreatedAt) {
			t.Errorf("last_reply = %+v, want Alice's reply at %s", last, apiform.Timestamp(reply.CreatedAt))
		}
	}
	t.Run("v1 ask", func(t *testing.T) {
		checkV1(t, "human", reply)
	})
	t.Run("v2 ask", func(t *testing.T) {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, v2Path, nil, "alice")
		apitest.RequireTaken(t, v2Path, response, http.StatusOK)
		detail := apitest.DecodeBody[displaymodel.AskV2](t, response)
		checkReopened(t, detail.WaitingOn, detail.LastReply)
	})
	t.Run("v1 Inbox", func(t *testing.T) {
		row := apitest.ReadInboxRow(t, handler, ask.ID)
		checkReopened(t, row.WaitingOn, row.LastReply)
	})
	t.Run("v2 Inbox", func(t *testing.T) {
		inbox := readInbox(t, "/api/v2/me/inbox?type=question")
		if len(inbox.Items) != 1 || inbox.Items[0].Ask == nil || inbox.Items[0].Ask.ID != ask.ID {
			t.Errorf("Inbox items = %+v, want one question with ID %s", inbox.Items, ask.ID)
		} else {
			row := inbox.Items[0].Ask
			checkReopened(t, row.WaitingOn, row.LastReply)
		}
		if inbox.Counts.AsksWaiting != 1 {
			t.Errorf("Inbox counts.asks_waiting = %d, want 1", inbox.Counts.AsksWaiting)
		}
	})
	t.Run("Inbox count", func(t *testing.T) {
		checkInboxCount(t, 1)
	})
	t.Run("waiting count", func(t *testing.T) {
		const path = "/api/v2/me/asks/waiting-count"
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		apitest.RequireTaken(t, path, response, http.StatusOK)
		if got := apitest.DecodeBody[apiinbox.AsksWaitingCount](t, response).Count; got != 1 {
			t.Errorf("%s count = %d, want 1", path, got)
		}
	})

	newReply := replyOnAsk("Can this wait for the next release?")
	checkV1(t, "agent", newReply)
	checkInboxCount(t, 0)
}

func openAskRows(t *testing.T, handler http.Handler) []apitest.TurnAskRow {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the open asks: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.PageForTest[apitest.TurnAskRow]](t, response).Items
}

// The list of open asks groups them by whose turn it is, not by who replied last: a progress
// note keeps its ask with the human-replied ones under "waiting on agents".
func TestOpenAsksGroupAProgressNotedAskWithThoseWaitingOnAgents(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Inbox turns", "spec")
	noted := testserver.OpenTurnAsk(t, handler, issue.Key, "Noted")
	fresh := testserver.OpenTurnAsk(t, handler, issue.Key, "Fresh")
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Working on it.", "ask_id": noted, "turn": "agent", "actor": apitest.SessionActor(),
	}); response.Code != http.StatusCreated {
		t.Fatalf("progress note: status=%d body=%s", response.Code, response.Body.String())
	}
	rows := openAskRows(t, handler)
	if len(rows) != 2 || rows[0].ID != fresh || rows[0].WaitingOn != "human" || rows[1].ID != noted || rows[1].WaitingOn != "agent" {
		t.Fatalf("open asks = %#v, want the fresh ask (waiting on human) before the noted one (waiting on agent)", rows)
	}
}

// Priority outranks whose turn it is: the list of open asks orders every row by the owning
// issue's priority (unset last) and only then puts the human-turn asks before the
// agent-turn ones, so a P0 ask an agent is still working on sits above a P2 ask
// nobody has answered.
func TestOpenAsksOrderByPriorityBeforeWhoseTurn(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	createIssue := func(title string, priority any) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": title,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		key := apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"priority": priority,
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("set %s priority %v: status=%d body=%s", key, priority, response.Code, response.Body.String())
		}
		return key
	}
	progressNote := func(issueKey, askID string) {
		t.Helper()
		if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
			"body": "Working on it.", "ask_id": askID, "turn": "agent", "actor": apitest.SessionActor(),
		}); response.Code != http.StatusCreated {
			t.Fatalf("progress note on %s: status=%d body=%s", askID, response.Code, response.Body.String())
		}
	}

	unsetIssue := createIssue("Unset issue", nil)
	testserver.OpenTurnAsk(t, handler, unsetIssue, "Unset, waiting on human")
	p2AgentIssue := createIssue("P2 agent issue", 2)
	p2Agent := testserver.OpenTurnAsk(t, handler, p2AgentIssue, "P2, waiting on agent")
	progressNote(p2AgentIssue, p2Agent)
	p2HumanIssue := createIssue("P2 human issue", 2)
	testserver.OpenTurnAsk(t, handler, p2HumanIssue, "P2, waiting on human")
	p0Issue := createIssue("P0 issue", 0)
	p0Agent := testserver.OpenTurnAsk(t, handler, p0Issue, "P0, waiting on agent")
	progressNote(p0Issue, p0Agent)

	rows := openAskRows(t, handler)
	got := make([]string, 0, len(rows))
	for _, row := range rows {
		got = append(got, row.Question+" ("+row.WaitingOn+")")
	}
	want := []string{
		"P0, waiting on agent (agent)",
		"P2, waiting on human (human)",
		"P2, waiting on agent (agent)",
		"Unset, waiting on human (human)",
	}
	if strings.Join(got, "; ") != strings.Join(want, "; ") {
		t.Fatalf("open ask order = %q, want %q", got, want)
	}
}

func TestCommentTurnRequiresAnAskReply(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Turn validation", "spec")
	root := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A root comment.", "turn": "agent", "actor": apitest.SessionActor(),
	})
	if root.Code != http.StatusBadRequest || !strings.Contains(root.Body.String(), `"code":"TURN_REQUIRES_ASK"`) {
		t.Fatalf("turn on a root comment: status=%d body=%s, want 400 TURN_REQUIRES_ASK", root.Code, root.Body.String())
	}
	askID := testserver.OpenTurnAsk(t, handler, issue.Key, "Which one?")
	invalid := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Soon.", "ask_id": askID, "turn": "nobody", "actor": apitest.SessionActor(),
	})
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), `"code":"INVALID_COMMENT"`) {
		t.Fatalf("invalid turn value: status=%d body=%s, want 400 INVALID_COMMENT", invalid.Code, invalid.Body.String())
	}
	plain := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Not an ask reply.", "actor": apitest.SessionActor(),
	})
	if plain.Code != http.StatusCreated {
		t.Fatalf("root comment: status=%d body=%s", plain.Code, plain.Body.String())
	}
	if comment := apitest.DecodeBody[model.Comment](t, plain); comment.Turn != nil {
		t.Fatalf("root comment turn = %q, want null", *comment.Turn)
	}
}

// A comment's created_at is when its insert ran (migration 0065's default), after the reply took
// the owner row, so the thread's newest reply is the one that committed last. Here the agent's
// reply begins first and waits for the owner row while a human's reply, begun after it, commits;
// the agent's reply is the newer one, and the ask's turn, its row and its place in the list of open
// asks follow it. The test holds the owner row and writes the human's reply directly, in a transaction
// that begins after the agent's: a reply that took the owner row itself would commit at that
// moment or later, with a created_at no later than its commit. Stamped at its transaction's start,
// the agent's reply would sort before the human's, and the ask would wait on the agent that had
// already answered.
func TestAReplyThatWaitedForTheOwnerRowIsTheNewest(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name   string
		author string
		open   func(t *testing.T, handler http.Handler, database *store.Store, issueKey, askID string) func(http.Handler) *httptest.ResponseRecorder
	}{
		{
			name:   "a comment posted to the ask",
			author: apitest.SessionActor()["id"].(string),
			open: func(t *testing.T, handler http.Handler, _ *store.Store, issueKey, askID string) func(http.Handler) *httptest.ResponseRecorder {
				return func(handler http.Handler) *httptest.ResponseRecorder {
					return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
						"body": "The second approach.", "ask_id": askID, "actor": apitest.SessionActor(),
					})
				}
			},
		},
		{
			name:   "a mention's callback reply",
			author: "s1",
			open: func(t *testing.T, handler http.Handler, database *store.Store, issueKey, askID string) func(http.Handler) *httptest.ResponseRecorder {
				clarification := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issueKey, map[string]any{
					"body": "Say more, @session:s1.", "ask_id": askID,
					"mentions": []map[string]any{{"target": "session:s1"}},
				}))
				testserver.SettledCommentDeliveries(t, database, clarification.ID)
				return func(handler http.Handler) *httptest.ResponseRecorder {
					return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+clarification.ID+"/reply", map[string]any{
						"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "The second approach.",
					})
				}
			},
		},
	} {
		t.Run(path.name, func(t *testing.T) {
			ctx := context.Background()
			live := true
			sent := []map[string]any{}
			listener := apitest.SessionListener(t, &live, &sent)
			defer listener.Close()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Racing replies", "spec")
			askID := testserver.OpenTurnAsk(t, handler, issue.Key, "Which approach?")
			other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Another thread", "spec")
			otherAskID := testserver.OpenTurnAsk(t, handler, other.Key, "Which region?")
			agentReply := path.open(t, handler, database, issue.Key, askID)

			hold, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the owner lock hold: %v", err)
			}
			defer hold.Rollback(ctx)
			if err := store.LockOwner(ctx, hold, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("hold the owner lock: %v", err)
			}
			callHandler, callPID := testserver.OneConnectionHandler(t, deps)
			replied := make(chan *httptest.ResponseRecorder, 1)
			go func() { replied <- agentReply(callHandler) }()
			if response, early := storetest.WaitForQueuedBehind(t, hold, callPID, replied); early {
				t.Fatalf("the agent's reply answered %d before it queued behind the owner row: %s", response.Code, response.Body.String())
			}
			var humanReplyID string
			if err := database.Pool.QueryRow(ctx, `
				insert into comments (issue_key, author, body, ask_id, turn)
				values ($1, '{"kind":"user","id":"alice"}', 'Can it ship today?', $2, 'agent')
				returning id::text
			`, issue.Key, askID).Scan(&humanReplyID); err != nil {
				t.Fatalf("commit the human's reply: %v", err)
			}
			if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+other.Key+"/comments", map[string]any{
				"body": "Frankfurt.", "ask_id": otherAskID, "actor": apitest.SessionActor(),
			}); response.Code != http.StatusCreated {
				t.Fatalf("reply on the other ask: status=%d body=%s", response.Code, response.Body.String())
			}
			if err := hold.Rollback(ctx); err != nil {
				t.Fatalf("release the owner lock: %v", err)
			}
			response := apitest.AwaitResponse(t, replied)
			if response.Code != http.StatusCreated {
				t.Fatalf("agent's reply: status=%d body=%s", response.Code, response.Body.String())
			}
			reply := apitest.DecodeBody[struct {
				model.Comment
				AskWaitingOn string `json:"ask_waiting_on"`
			}](t, response)
			if reply.AskWaitingOn != "human" {
				t.Fatalf("agent's reply ask_waiting_on = %q, want human", reply.AskWaitingOn)
			}
			events := apitest.DecodeBody[[]struct {
				Type    string         `json:"type"`
				Payload map[string]any `json:"payload"`
			}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"))
			recorded := false
			for _, event := range events {
				if event.Payload["id"] != reply.ID {
					continue
				}
				recorded = true
				if event.Payload["ask_waiting_on"] != "human" {
					t.Fatalf("%s ask_waiting_on = %#v, want human", event.Type, event.Payload["ask_waiting_on"])
				}
			}
			if !recorded {
				t.Fatalf("no event records the agent's reply %s", reply.ID)
			}

			detail := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil)
			if detail.Code != http.StatusOK {
				t.Fatalf("read ask: status=%d body=%s", detail.Code, detail.Body.String())
			}
			ask := apitest.DecodeBody[displaymodel.AskV2](t, detail)
			if ask.WaitingOn != "human" {
				t.Fatalf("ask detail waiting_on = %q, want human", ask.WaitingOn)
			}
			replies := ask.Thread.Replies
			if count := len(replies); count < 2 || replies[count-2].ID != humanReplyID || replies[count-1].ID != reply.ID {
				t.Fatalf("ask replies = %#v, want the human's reply %s then the agent's %s", replies, humanReplyID, reply.ID)
			}

			rows := openAskRows(t, handler)
			if len(rows) != 2 || rows[0].ID != askID || rows[0].WaitingOn != "human" || rows[0].LastReply == nil ||
				rows[0].LastReply.Author.ID != path.author || rows[1].ID != otherAskID || rows[1].WaitingOn != "human" {
				t.Fatalf("open asks = %#v, want %s (waiting on human after %s's reply) above %s", rows, askID, path.author, otherAskID)
			}
		})
	}
}

func TestCommentOnMovedApprovalAskReportsItsDerivedWaitingOn(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Moved approval comment", "A spec")
	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "summary": "Names the initial proposal."})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	if _, err := apitest.ReplaceDocumentText(database, documentService,
		issue.PrimaryArtifactID, "A revised spec",
		model.Actor{Kind: "session", ID: apitest.SessionActor()["id"].(string)}); err != nil {
		t.Fatalf("revise document: %v", err)
	}
	if named := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "revised"}, "alice"); named.Code != http.StatusCreated {
		t.Fatalf("name revised version: status=%d body=%s", named.Code, named.Body.String())
	}
	comment := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"actor": apitest.SessionActor(), "ask_id": askID, "body": "The revision is ready."})
	if comment.Code != http.StatusCreated {
		t.Fatalf("comment on moved approval: status=%d body=%s", comment.Code, comment.Body.String())
	}
	response := apitest.DecodeBody[map[string]any](t, comment)
	event := apitest.LatestCommentCreatedPayload(t, handler, issue.Key)
	if response["ask_waiting_on"] != "agent" || event["ask_waiting_on"] != "agent" {
		t.Fatalf("comment ask_waiting_on = %#v, comment.created ask_waiting_on = %#v, want agent on both", response["ask_waiting_on"], event["ask_waiting_on"])
	}
	if _, ok := response["waiting_on"]; ok {
		t.Fatalf("comment response carries waiting_on beside ask_waiting_on: %#v", response)
	}
	if _, ok := event["waiting_on"]; ok {
		t.Fatalf("comment.created carries waiting_on beside ask_waiting_on: %#v", event)
	}
	if detail := apitest.ReadAskDetail(t, handler, askID); detail.WaitingOn != "agent" {
		t.Fatalf("ask detail waiting_on = %q, want agent", detail.WaitingOn)
	}
	if inbox := apitest.ReadInboxRow(t, handler, askID); inbox.WaitingOn != "agent" {
		t.Fatalf("Inbox waiting_on = %q, want agent", inbox.WaitingOn)
	}
}

func TestApprovalWaitingOnSupportsTheMigrationMaximumVersion(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewInteractionHandler(t, nil)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Large approval version", "A spec")
	requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "summary": "Names the large version."})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	if _, err := database.Pool.Exec(context.Background(), `
		update asks
		set approval = $2::jsonb
		where id = $1
	`, askID,
		`{"artifact_id":"`+issue.PrimaryArtifactID+`","name":"spec.md","version":3000000000,"requested_version":3000000000}`,
	); err != nil {
		t.Fatalf("set maximum approval version: %v", err)
	}
	if inbox := apitest.ReadInboxRow(t, handler, askID); inbox.WaitingOn != "human" {
		t.Fatalf("Inbox waiting_on = %q, want human", inbox.WaitingOn)
	}
}
