package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func tourLoginRecord(record, state string) wire.RecordResponse {
	return wire.RecordResponse{
		RecordID: record, Kind: "launcher_credential", State: state, Approver: "alice",
		Identifiers: []string{"tour-host"}, Reason: "the tour's machine", RulesVersion: "tour",
		ExpiresAt: time.Now().UTC().Add(time.Hour), RequestedAt: time.Now().UTC(),
	}
}

func tourMachineLogins(person string) []wire.LauncherCredentialResp {
	issued := time.Now().UTC().Truncate(time.Second)
	service, subject := "legion-daemon", "system:serviceaccount:legion-system:legion-daemon"
	podService, podSubject := "person-pods", "system:serviceaccount:people:"+person
	return []wire.LauncherCredentialResp{
		{
			CredentialID: "tour-person-pod-login", Host: "people/" + person, Service: &podService, Subject: &podSubject,
			Person: &person, IssuedAt: issued, ExpiresAt: issued.Add(time.Hour),
		},
		{
			CredentialID: "tour-service-login", Host: "legion-system/legion-daemon", Service: &service, Subject: &subject,
			IssuedAt: issued, ExpiresAt: issued.Add(time.Hour),
		},
	}
}

// If this test fails because it is brittle, delete it.
func TestV2BulkMarksAndTheV1InboxWritesOfOnePersonAtOnceAllLand(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "RACE", "Marks at once", "A spec")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	threads := []string{seedUnreadThread(t, handler, comments, "Which way?"), seedUnreadThread(t, handler, comments, "And then?")}
	var roots []string
	for index := range 2 {
		root, _ := agentThread(t, handler, "btw", fmt.Sprintf("Ask %d", index), fmt.Sprintf("Answer %d", index))
		roots = append(roots, root.ID)
	}
	for round := range 10 {
		var replies []string
		for _, thread := range threads {
			sessionComment(t, handler, comments, map[string]any{"body": fmt.Sprintf("Round %d.", round), "reply_to": thread})
		}
		for _, root := range roots {
			replied := replyTo(t, handler, root, fmt.Sprintf("Round %d, %s.", round, root))
			if replied.Code != http.StatusCreated {
				t.Fatalf("round %d: the session's reply under %s: %d %s", round, root, replied.Code, replied.Body.String())
			}
			replies = append(replies, decodeBody[model.Message](t, replied).ID)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		reversed := slices.Clone(replies)
		slices.Reverse(reversed)
		dismissal := map[string]any{"dismiss_through": now, "restore": round%2 == 1}
		writes := map[string]*http.Request{
			"the bulk write under /api/v2": newDispatchRequest(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
				{"kind": "agent", "id": "s1", "read_through": now, "read_replies": replies},
				{"kind": "thread", "id": threads[1], "read_through": now},
				{"kind": "issue", "id": issue.Key, "pinned": round%2 == 0},
				{"kind": "thread", "id": threads[0], "read_through": now},
			}}, "alice"),
			"the mark-all":  newDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": now}, "alice"),
			"the dismissal": newDispatchRequest(t, http.MethodPost, "/api/v1/me/inbox/dismiss", dismissal, "alice"),
			"the conversation's state": newDispatchRequest(t, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{
				"read_through": now, "read_replies": reversed,
			}, "alice"),
		}
		responses := make(map[string]*httptest.ResponseRecorder, len(writes))
		var mu sync.Mutex
		var sending sync.WaitGroup
		for name, write := range writes {
			sending.Go(func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, write)
				mu.Lock()
				defer mu.Unlock()
				responses[name] = response
			})
		}
		sending.Wait()
		for name, response := range responses {
			if response.Code != http.StatusOK {
				t.Fatalf("round %d: %s, sent beside the others, answered %d %s, want 200", round, name, response.Code, response.Body.String())
			}
		}
	}
}
