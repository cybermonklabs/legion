//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func waitingCountOf(t *testing.T, handler http.Handler, login string) int {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/asks/waiting-count", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read the waiting count as %s: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Count int `json:"count"`
	}](t, response).Count
}

func storedAskTurn(t *testing.T, database *store.Store, id string) *string {
	t.Helper()
	var turn *string
	if err := database.Pool.QueryRow(context.Background(), `select turn from asks where id = $1`, id).Scan(&turn); err != nil {
		t.Fatalf("read the turn of ask %s: %v", id, err)
	}
	return turn
}

func shownTurn(turn *string) string {
	if turn == nil {
		return "null"
	}
	return *turn
}

func TestAPersonsQuestionUnderANodeAskedOfNobodyWaitsOnAgentsUntilAnAgentReplies(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "CORE", "Another issue", "A spec")
	issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CORE", "title": "A spec talked through", "assignee": "alice"}, "alice")).Key
	root := "dispatch://" + issue
	open := func(name string, written *httptest.ResponseRecorder) string {
		t.Helper()
		if written.Code != http.StatusCreated {
			t.Fatalf("open %s: status=%d body=%s", name, written.Code, written.Body.String())
		}
		return apitest.DecodeBody[writtenUnder](t, written).ID
	}
	asks := "/api/v2/issues/" + issue + "/asks"
	before := waitingCountOf(t, handler, "alice")

	tree := open("a person's question under the issue", apitest.DispatchRequest(t, handler, http.MethodPost, asks,
		map[string]any{"question": "Why do the reads come first?", "under": root}, "alice"))
	plain := open("a person's question in no tree", apitest.DispatchRequest(t, handler, http.MethodPost, asks,
		map[string]any{"question": "Which week ships it?"}, "alice"))
	named := open("a person's question under the issue asked of a person", apitest.DispatchRequest(t, handler, http.MethodPost, asks,
		map[string]any{"question": "Who owns the rollout?", "under": root, "asked_of": "alice"}, "alice"))
	agents := open("a session's question under the issue", apitest.SessionRequest(t, handler, http.MethodPost, asks,
		map[string]any{"question": "Which store holds it?", "under": root, "actor": apitest.SessionActor()}))
	agent := "agent"
	for _, ask := range []struct {
		name, id, waitingOn string
		turn                *string
	}{
		{"the person's question under the issue", tree, "agent", &agent},
		{"the person's question in no tree", plain, "human", nil},
		{"the person's question asked of a person", named, "human", nil},
		{"the session's question under the issue", agents, "human", nil},
	} {
		if got := apitest.ReadAskDetail(t, handler, ask.id).WaitingOn; got != ask.waitingOn {
			t.Errorf("%s waits on %q, want %q", ask.name, got, ask.waitingOn)
		}
		if got := apitest.ReadInboxRow(t, handler, ask.id).WaitingOn; got != ask.waitingOn {
			t.Errorf("the Inbox row of %s waits on %q, want %q", ask.name, got, ask.waitingOn)
		}
		if got := storedAskTurn(t, database, ask.id); !samePointer(got, ask.turn) {
			t.Errorf("%s stores turn %s, want %s", ask.name, shownTurn(got), shownTurn(ask.turn))
		}
	}
	if got := waitingCountOf(t, handler, "alice"); got != before+3 {
		t.Fatalf("alice's waiting count is %d after four questions, want %d: only the three that wait on a person count", got, before+3)
	}

	reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "The reads come first because the writes read them.", "under": root + "/ask/" + tree, "actor": apitest.SessionActor(),
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply under the question: status=%d body=%s", reply.Code, reply.Body.String())
	}
	if replied := apitest.DecodeBody[writtenUnder](t, reply); replied.AskID == nil || *replied.AskID != tree {
		t.Fatalf("the reply under the question answers ask_id %v, want %s: %s", replied.AskID, tree, reply.Body.String())
	}
	if got := apitest.ReadAskDetail(t, handler, tree).WaitingOn; got != "human" {
		t.Errorf("the question waits on %q after the agent's reply, want human", got)
	}
	if got := waitingCountOf(t, handler, "alice"); got != before+4 {
		t.Errorf("alice's waiting count is %d after the agent's reply, want %d", got, before+4)
	}

	resolved := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+tree+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Answered in the thread.", "actor": apitest.SessionActor(),
	})
	if resolved.Code != http.StatusOK {
		t.Fatalf("the agent resolves the question: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	if got := waitingCountOf(t, handler, "alice"); got != before+3 {
		t.Errorf("alice's waiting count is %d after the agent resolved the question, want %d", got, before+3)
	}
}

func inboxRowOf(t *testing.T, handler http.Handler, login, id string) (apitest.TurnAskRow, bool) {
	t.Helper()
	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, login)
	if inbox.Code != http.StatusOK {
		t.Fatalf("read the inbox of %s: status=%d body=%s", login, inbox.Code, inbox.Body.String())
	}
	for _, row := range apitest.DecodeBody[[]apitest.TurnAskRow](t, inbox) {
		if row.ID == id {
			return row, true
		}
	}
	return apitest.TurnAskRow{}, false
}

// A question a person writes under a node and asks of nobody waits on agents only until it is
// handed to a person: the hand-on gives the turn to the person it asks, as asking them when it
// opened would have. Handed to bob, it waits on bob; handed to the issue's assignee, which names
// nobody in asked_of, it waits on the assignee.
func TestAQuestionUnderANodeHandedToAPersonWaitsOnThatPerson(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "CORE", "Another issue", "A spec")
	issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CORE", "title": "A spec talked through", "assignee": "alice"}, "alice")).Key
	for _, row := range []struct {
		name, to string
		askedOf  *string
	}{
		{"handed to bob", "bob", new("bob")},
		{"handed to the issue's assignee", "alice", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := waitingCountOf(t, handler, row.to)
			opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
				map[string]any{"question": "Which way do the reads go?", "under": "dispatch://" + issue}, "alice")
			if opened.Code != http.StatusCreated {
				t.Fatalf("alice asks under the issue: status=%d body=%s", opened.Code, opened.Body.String())
			}
			id := apitest.DecodeBody[writtenUnder](t, opened).ID
			if turn := storedAskTurn(t, database, id); shownTurn(turn) != "agent" {
				t.Fatalf("the question stores turn %s before the hand-on, want agent", shownTurn(turn))
			}
			handed := apitest.HandAskTo(t, handler, id, row.to, "alice")
			if handed.Code != http.StatusOK {
				t.Fatalf("alice hands the question to %s: status=%d body=%s", row.to, handed.Code, handed.Body.String())
			}
			if ask := apitest.DecodeBody[model.Ask](t, handed); shownTurn(ask.AskedOf) != shownTurn(row.askedOf) || ask.WaitingOn == "agent" {
				t.Errorf("the hand-on answers asked_of %s and waiting_on %q, want %s and not agent", shownTurn(ask.AskedOf), ask.WaitingOn, shownTurn(row.askedOf))
			}
			if turn := storedAskTurn(t, database, id); turn != nil {
				t.Errorf("the question stores turn %s after the hand-on, want null", *turn)
			}
			if got := apitest.ReadAskDetail(t, handler, id).WaitingOn; got != "human" {
				t.Errorf("the question waits on %q after the hand-on, want human", got)
			}
			if got := waitingCountOf(t, handler, row.to); got != before+1 {
				t.Errorf("%s's waiting count is %d after the hand-on, want %d", row.to, got, before+1)
			}
			if shown, held := inboxRowOf(t, handler, row.to, id); !held || shown.WaitingOn != "human" {
				t.Errorf("%s's inbox holds the question: %t, waiting on %q; want it held, waiting on human", row.to, held, shown.WaitingOn)
			}
		})
	}
}
