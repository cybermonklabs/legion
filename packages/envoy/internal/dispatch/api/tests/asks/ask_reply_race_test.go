//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestReplyRacingAnAnswerLandsOnOneSideOfTheTransition(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reply race", "A spec")

	for round := range 24 {
		askID := testserver.OpenAskAs(t, handler, issue.Key, "s1", "Ship it?")

		var wait sync.WaitGroup
		start := make(chan struct{})
		var reply, answer *httptest.ResponseRecorder
		wait.Add(2)
		go func() {
			defer wait.Done()
			<-start
			reply = apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body":   "Considered.",
				"ask_id": askID,
				"actor":  map[string]any{"kind": "session", "id": "s2"},
			})
		}()
		go func() {
			defer wait.Done()
			<-start
			answer = apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
				"state": "answered", "expected_edited_at": nil, "selected": []string{"Yes"},
			}, "alice")
		}()
		close(start)
		wait.Wait()

		if reply.Code != http.StatusCreated {
			t.Fatalf("round %d: reply: status=%d body=%s", round, reply.Code, reply.Body.String())
		}
		if answer.Code != http.StatusOK && answer.Code != http.StatusCreated {
			t.Fatalf("round %d: answer: status=%d body=%s", round, answer.Code, answer.Body.String())
		}

		var replyFirst bool
		var turn *string
		if err := database.Pool.QueryRow(context.Background(), `
			select (select seq from events where issue_key = $1 and type = 'comment.created'
			        order by seq desc limit 1)
			     < (select seq from events where issue_key = $1 and type = 'ask.answered'
			        order by seq desc limit 1),
			       (select turn from comments where ask_id = $2)
		`, issue.Key, askID).Scan(&replyFirst, &turn); err != nil {
			t.Fatalf("round %d: read outcome: %v", round, err)
		}
		switch {
		case replyFirst && turn == nil:
			t.Fatalf("round %d: reply committed before the answer but recorded no turn", round)
		case !replyFirst && turn != nil:
			t.Fatalf("round %d: reply committed after the ask was answered but recorded turn %q", round, *turn)
		}
	}
}
