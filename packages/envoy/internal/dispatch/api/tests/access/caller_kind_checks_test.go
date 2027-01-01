//go:build testhooks

package access_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func personalTokenActorBody(fields map[string]any) map[string]any {
	body := map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.ActingSession}}
	for name, value := range fields {
		body[name] = value
	}
	return body
}

func TestAPersonsTokenForcesAndReleasesAClaimAsThePersonDoes(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)

	forced := apitest.CreateInteractionIssue(t, handler, "KND", "Forcing a claim", "A spec")
	if claimed := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+forced.Key+"/claim", map[string]any{}, "bob"); claimed.Code != http.StatusOK {
		t.Fatalf("bob claims %s in a browser: status=%d body=%s", forced.Key, claimed.Code, claimed.Body.String())
	}
	took := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+forced.Key+"/claim",
		personalTokenActorBody(map[string]any{"force": true}), token.Token)
	if took.Code != http.StatusOK {
		t.Fatalf("alice's own token forces bob's claim on %s: status=%d body=%s, want 200 as alice's browser gets",
			forced.Key, took.Code, took.Body.String())
	}

	released := apitest.CreateInteractionIssue(t, handler, "KNR", "Releasing a claim", "A spec")
	if claimed := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+released.Key+"/claim", map[string]any{}, "bob"); claimed.Code != http.StatusOK {
		t.Fatalf("bob claims %s in a browser: status=%d body=%s", released.Key, claimed.Code, claimed.Body.String())
	}
	gave := apitest.AgentRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+released.Key+"/claim",
		personalTokenActorBody(nil), token.Token)
	if gave.Code != http.StatusOK {
		t.Fatalf("alice's own token releases bob's claim on %s: status=%d body=%s, want 200 as alice's browser gets",
			released.Key, gave.Code, gave.Body.String())
	}
}

func TestAPersonsTokenFollowsAnAskForAnotherSession(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "KND", "Following for a session", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")

	if followed := apitest.DispatchRequest(t, handler, http.MethodPut,
		"/api/v1/asks/"+askID+"/followers/session-watching", map[string]any{}, "alice"); followed.Code != http.StatusNoContent {
		t.Fatalf("alice follows the ask for another session in a browser: status=%d body=%s", followed.Code, followed.Body.String())
	}
	byToken := apitest.AgentRequest(t, handler, http.MethodPut,
		"/api/v1/asks/"+askID+"/followers/session-watching-too", personalTokenActorBody(nil), token.Token)
	if byToken.Code != http.StatusNoContent {
		t.Fatalf("alice's own token follows the ask for another session: status=%d body=%s, want 204 as alice's browser gets",
			byToken.Code, byToken.Body.String())
	}
}

func TestAPersonsTokenRewordsAnAskItDidNotAsk(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "KND", "Rewording an ask", "A spec")
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", "Which option?")

	if reworded := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID,
		map[string]any{"question": "Which option, as the person words it?"}, "alice"); reworded.Code != http.StatusOK {
		t.Fatalf("alice rewords the ask in a browser: status=%d body=%s", reworded.Code, reworded.Body.String())
	}
	byToken := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID,
		personalTokenActorBody(map[string]any{"question": "Which option, as her agent words it for her?"}), token.Token)
	if byToken.Code != http.StatusOK {
		t.Fatalf("alice's own token rewords the ask: status=%d body=%s, want 200 as alice's browser gets",
			byToken.Code, byToken.Body.String())
	}
}

func TestAPersonsTokenReadsTheirOwnDirectConversation(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)

	own := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "How far is the backfill?", "delivery": "aside",
	}, "alice")
	if own.Code != http.StatusCreated {
		t.Fatalf("alice sends a direct message in a browser: status=%d body=%s", own.Code, own.Body.String())
	}
	messageID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, own).ID

	if read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/"+messageID, nil, "alice"); read.Code != http.StatusOK {
		t.Fatalf("alice reads her own conversation in a browser: status=%d body=%s", read.Code, read.Body.String())
	}
	byToken := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/messages/"+messageID, nil, token.Token)
	if byToken.Code != http.StatusOK {
		t.Fatalf("alice's own token reads her own conversation: status=%d body=%s, want 200 as alice's browser gets",
			byToken.Code, byToken.Body.String())
	}
}
