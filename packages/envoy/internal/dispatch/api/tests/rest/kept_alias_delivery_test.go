//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestARestrictedWriterReadsItsSendToARoleSpeltWithItsDaemonsTokenQueuedThenSent has carol, a restricted member who reads TEST
// alone, write a message to, and mention in a comment, the reviewer of TEST-1 spelt with e2elegion, the project token that TEST's
// Legion daemon reports (e2e-legion) and a spelling that names no project Dispatch holds. Nobody holds the role, so Dispatch keeps
// each post for it. The listener then forwards each kept copy to the role's new holder, and Dispatch's outbox settles the attempt
// sent to that session. Carol reads each attempt, in each read of the two posts, queued for the role with no session, and then sent
// to that session, and so does bob, a full member of TEST, who reads no project that e2elegion spells either. Controls: each post
// is kept for the role, queued under its copy's envelope, and the store holds each attempt sent to that session once the outbox
// read the copy's forward, both read from the store and not through a read that judges who may see the attempt.
func TestARestrictedWriterReadsItsSendToARoleSpeltWithItsDaemonsTokenQueuedThenSent(t *testing.T) {
	t.Parallel()
	listener := apitest.NewStoppedAgentListener(t)
	listener.NotAnswering.Store(true)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	apitest.SeedRestrictedCarol(t, handler, database, deps)
	apitest.SeedExec(t, database, "TEST's Legion daemon", `insert into legion_settings (project, state_url, created_by)
		values ('TEST', 'http://legion-daemon.invalid', '{"kind":"user","id":"alice"}'::jsonb)`)
	apitest.SeedLegionObservation(t, database, "TEST", legion.AdmissionKey, legion.FieldSettings, `{"project":"e2e-legion"}`, time.Now())
	_, url := testnats.Start(t)
	copies, err := envoybustest.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the copies' stream: %v", err)
	}
	testcleanup.Add(t, copies.Close)
	const role, holder = "legion-e2elegion-test-1-reviewer", "ses_later_confirmed_holder"
	target := "role:" + role

	var messageID, commentID string
	var message model.MessageDelivery
	var mention model.CommentDelivery
	if !t.Run("carol's posts to the role", func(t *testing.T) {
		messageID, message = testserver.MessageRole(t, handler, database, "TEST-1", role, apitest.RestrictedCarol)
		commentID, mention = testserver.MentionRole(t, handler, database, "TEST-1", role, apitest.RestrictedCarol)
	}) {
		return
	}
	if message.State != model.DeliveryStateQueued || message.EnvelopeID == nil || mention.State != model.DeliveryStateQueued || mention.EnvelopeID == nil {
		t.Fatalf("control: carol's message to and mention of %s are %+v and %+v, want each kept for the role, queued under its copy's envelope",
			target, message, mention)
	}
	reads := func(login string) map[string][]map[string]any {
		t.Helper()
		told := map[string][]map[string]any{}
		for _, base := range []string{"/api/v1", "/api/v2"} {
			for name, path := range map[string]string{"the comment": "/comments/" + commentID, "the message": "/messages/" + messageID} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, base+path, nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s as %s: %d %s, want 200", base+path, login, response.Code, response.Body)
				}
				told["GET "+base+" "+name] = deliveriesTo(t, response.Body.String(), target)
			}
		}
		return told
	}
	each := func(attempts []map[string]any, holds func(map[string]any) bool) bool {
		return len(attempts) > 0 && !slices.ContainsFunc(attempts, func(attempt map[string]any) bool { return !holds(attempt) })
	}
	for what, attempts := range reads(apitest.RestrictedCarol) {
		if !each(attempts, func(attempt map[string]any) bool {
			return attempt["state"] == model.DeliveryStateQueued && (attempt["session_id"] == nil || attempt["session_id"] == "")
		}) {
			t.Errorf("before the forwards, %s as carol holds the attempts %v to %s, want each queued for the role with no session", what, attempts, target)
		}
	}

	for _, kept := range []struct {
		post     listenerwire.DispatchPost
		envelope string
		query    string
	}{
		{listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: messageID}, *message.EnvelopeID,
			`select state from message_deliveries where message_id = $1 and attempt = 1`},
		{listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: commentID}, *mention.EnvelopeID,
			`select state from comment_deliveries where comment_id = $1 and attempt = 1`},
	} {
		read := func() (string, *string, *string, string) {
			var state string
			if err := database.Pool.QueryRow(t.Context(), kept.query, kept.post.ID).Scan(&state); err != nil {
				t.Fatalf("read %s %s's attempt: %v", kept.post.Kind, kept.post.ID, err)
			}
			return state, nil, nil, ""
		}
		forwardExpiredKeptAttempt(t, deps, copies, kept.post, read, role, kept.envelope)
		var state, session string
		if err := database.Pool.QueryRow(t.Context(), `select state, coalesce(session_id, '') from (`+
			`select state, session_id from message_deliveries where message_id = $1 and attempt = 1 union all `+
			`select state, session_id from comment_deliveries where comment_id = $1 and attempt = 1) stored`, kept.post.ID).
			Scan(&state, &session); err != nil {
			t.Fatalf("read %s %s's stored attempt: %v", kept.post.Kind, kept.post.ID, err)
		}
		if state != model.DeliveryStateSent || session != holder {
			t.Fatalf("control: the store holds %s %s's attempt %s to %q, want it sent to %s", kept.post.Kind, kept.post.ID, state, session, holder)
		}
	}
	for _, login := range []string{"bob", apitest.RestrictedCarol} {
		for what, attempts := range reads(login) {
			if !each(attempts, func(attempt map[string]any) bool {
				return attempt["state"] == model.DeliveryStateSent && attempt["session_id"] == holder
			}) {
				t.Errorf("after the forwards, %s as %s holds the attempts %v to %s, want each sent to %s", what, login, attempts, target, holder)
			}
		}
	}
}

// deliveriesTo walks an answer and gives each delivery in it to target: each object with an attempt number whose target, or the
// target of the post that holds it, is target.
func deliveriesTo(t *testing.T, body, target string) []map[string]any {
	t.Helper()
	var answer any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	var found []map[string]any
	var walk func(any, any)
	walk = func(value, held any) {
		switch value := value.(type) {
		case map[string]any:
			if own, named := value["target"]; named {
				held = own
			}
			if _, numbered := value["attempt"].(float64); numbered && held == target {
				found = append(found, value)
			}
			for _, member := range value {
				walk(member, held)
			}
		case []any:
			for _, member := range value {
				walk(member, held)
			}
		}
	}
	walk(answer, nil)
	return found
}
