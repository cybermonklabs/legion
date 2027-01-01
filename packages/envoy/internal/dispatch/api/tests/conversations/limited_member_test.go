//go:build testhooks

package conversations_test

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestALimitedMembersPostGoesToASessionOnlyWithALoginThatNamesItsProject: no project is private, and each post holds words of a
// limited member, which the post, the question above it or the block that it quotes shows. Its copy names the project for the login of
// the session, and a session no login of which named that project gets none, at the first try and at a retry. A direct post stands in no
// project, so its copy names those that the member sees. A comment that was made from a message goes by the same rule, and so does a
// change of it that the message's own event tells of. A copy that shows the session its own words alone names no project, and neither
// does one of a reply that quotes no block, which shows no words of the post that it answers.
func TestALimitedMembersPostGoesToASessionOnlyWithALoginThatNamesItsProject(t *testing.T) {
	t.Parallel()
	direct := func(t *testing.T, handler http.Handler, _ string) string {
		t.Helper()
		return requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s2", map[string]any{"body": "Please look.", "delivery": "steer"}, "bob@example.com")).ID
	}
	directPost := func(t *testing.T, handler http.Handler, _ string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/s2/comments", map[string]any{"body": "Please look.", "delivery": "steer"}, "bob@example.com")
		return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "write to the agent", response, http.StatusCreated)).ID
	}
	agentsMention := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		token := apitest.MintPersonalToken(t, handler, "bob@example.com", "bob's machine", []string{}).Token
		response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Please look.", "actor": apitest.NamedSession("s9"), "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
		}, token)
		return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "an agent comments for bob", response, http.StatusCreated)).ID
	}
	onIssue := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		return apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "Please look.", "target": "session:s2", "delivery": "steer"}, "bob@example.com").ID
	}
	mention := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Please look.", "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
		}, "bob@example.com")
		return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "comment on the issue", response, http.StatusCreated)).ID
	}
	agentWrites := func(t *testing.T, handler http.Handler, what, person, method, path, body string, status int) model.Comment {
		t.Helper()
		token := apitest.MintPersonalToken(t, handler, person, person+"'s machine", []string{}).Token
		return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, what, apitest.AgentRequest(t, handler, method, path,
			map[string]any{"body": body, "actor": apitest.NamedSession("s9")}, token), status))
	}
	edit := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		id := agentWrites(t, handler, "an agent comments for alice", "alice", http.MethodPost, "/api/v1/issues/"+issue+"/comments", "Please look.", http.StatusCreated).ID
		agentWrites(t, handler, "the same agent edits for bob", "bob@example.com", http.MethodPatch, "/api/v1/comments/"+id,
			"Please look, [tester](dispatch://agent/s2).", http.StatusOK)
		return id
	}
	underQuestionOf := func(asking string) func(*testing.T, http.Handler, string) string {
		return func(t *testing.T, handler http.Handler, issue string) string {
			t.Helper()
			token := apitest.MintPersonalToken(t, handler, "bob@example.com", "bob's machine", []string{}).Token
			asked := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
				map[string]any{"question": "Which quay?", "actor": apitest.NamedSession(asking)}, token)
			ask := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "an agent asks for bob", asked, http.StatusCreated)).ID
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "The north one.", "ask_id": ask, "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
			}, "alice")
			return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "alice comments under the question", response, http.StatusCreated)).ID
		}
	}
	quotingComment := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		quoted := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "The north quay."}, "bob@example.com").ID
		return apitest.CreateThreadComment(t, handler, issue, map[string]any{
			"body": "Please look.", "reply_to": quoted, "reply_to_block": "b1", "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
		}, "alice").ID
	}
	quotingWordsThatChange := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		quoted := agentWrites(t, handler, "an agent comments for alice", "alice", http.MethodPost, "/api/v1/issues/"+issue+"/comments", "The north quay.", http.StatusCreated).ID
		id := apitest.CreateThreadComment(t, handler, issue, map[string]any{
			"body": "Please look.", "reply_to": quoted, "reply_to_block": "b1", "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
		}, "alice").ID
		agentWrites(t, handler, "the same agent edits for bob", "bob@example.com", http.MethodPatch, "/api/v1/comments/"+quoted, "The north quay, at noon.", http.StatusOK)
		return id
	}
	quotingAgent := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		token := apitest.MintPersonalToken(t, handler, "alice", "alice's machine", []string{}).Token
		quoted := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "The north quay."}, "bob@example.com").ID
		response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Please look.", "reply_to": quoted, "reply_to_block": "b1", "actor": apitest.NamedSession("s9"),
			"mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
		}, token)
		return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "an agent quotes for alice", response, http.StatusCreated)).ID
	}
	answeringMessage := func(quotes map[string]any) func(*testing.T, http.Handler, string) string {
		return func(t *testing.T, handler http.Handler, issue string) string {
			t.Helper()
			answered := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "The north quay."}, "bob@example.com").ID
			reply := map[string]any{"body": "Please look.", "in_reply_to": answered, "target": "session:s2", "delivery": "steer"}
			maps.Copy(reply, quotes)
			return apitest.CreateIssueMessage(t, handler, issue, reply, "alice").ID
		}
	}
	answeringItsMessage := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		token := apitest.MintPersonalToken(t, handler, "bob@example.com", "bob's machine", []string{}).Token
		wrote := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages",
			map[string]any{"body": "The north quay.", "actor": apitest.NamedSession("ghost")}, token)
		answered := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "an agent writes for bob", wrote, http.StatusCreated)).ID
		return apitest.CreateIssueMessage(t, handler, issue, map[string]any{
			"body": "Please look.", "in_reply_to": answered, "in_reply_to_block": "b1", "target": "session:ghost", "delivery": "steer",
		}, "alice").ID
	}
	const (
		byBob        = `{"kind":"user","id":"bob@example.com"}`
		forTheWriter = "not sent: no login of this session names a project that gives it this post"
		forTheWords  = "not sent: this post shows words of an invited person, and this agent does not work in a project where it may read them. " +
			"Write to it in a post of its own."
		unnamed = ""
	)
	copied := func(author string, events ...[2]string) func(*testing.T, *store.Store) string {
		return func(t *testing.T, database *store.Store) string {
			t.Helper()
			var id string
			if err := database.Pool.QueryRow(t.Context(), `
				insert into messages (author, body, target) values ($1::text::jsonb, 'Please look.', 'session:s2') returning id::text`, author).Scan(&id); err != nil {
				t.Fatalf("store the message: %v", err)
			}
			for _, event := range events {
				apitest.SeedExec(t, database, "its event "+event[0], `
					insert into events (seq, type, actor, payload, notify) values (0, $2, $3::text::jsonb, jsonb_build_object('id', $1::text), false)`, id, event[0], event[1])
			}
			apitest.SeedExec(t, database, "its waiting attempt", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1, 1, 'steer', 's2', 'pending', '{"kind":"user","id":"alice"}')`, id)
			apitest.SeedExec(t, database, "its intent", `
				insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
				values ($1, $2::uuid, 'session:s2', 1, null, 'agent:s2', 0, 's2', 'direct', 'steer', false, $2::uuid::text || ':steer', null)`, model.IntentPostMessage, id)
			return id
		}
	}
	brought := func(t *testing.T, database *store.Store) string {
		t.Helper()
		id := copied(byBob, [2]string{"message.created", byBob})(t, database)
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `update comments set writer_recorded = null, writer_person = null where id = $1::uuid`, id)
			return err
		}); err != nil {
			t.Fatalf("take from the comment what it says of its writer: %v", err)
		}
		if done, err := store.CopyMovedPostWriters(t.Context(), database.Pool); err != nil || done.Copied != 1 || !done.Whole {
			t.Fatalf("the pass did %+v (%v), want this comment written and nothing left", done, err)
		}
		return id
	}
	type write = func(t *testing.T, handler http.Handler, issue string) string
	for _, post := range []struct {
		name    string
		write   write
		copied  func(t *testing.T, database *store.Store) string
		kind    string
		to      string
		failure string
	}{
		{"a direct message", direct, nil, "messages", "s2", forTheWriter},
		{"a direct post", directPost, nil, "comments", "s2", forTheWriter},
		{"a message on an issue", onIssue, nil, "messages", "s2", forTheWriter},
		{"a mention in a comment", mention, nil, "comments", "s2", forTheWriter},
		{"a mention by a limited member's agent", agentsMention, nil, "comments", "s2", forTheWriter},
		{"a mention in an edit", edit, nil, "comments", "s2", forTheWriter},
		{"a comment that was made from a limited member's message", nil, copied(byBob, [2]string{"message.created", byBob}), "messages", "s2", forTheWriter},
		{"a comment that got its writer from a limited member's message later", nil, brought, "messages", "s2", forTheWriter},
		{"a comment that was made from an agent's message, which a limited member's token changed last", nil,
			copied(`{"kind":"session","id":"s9","owner":"alice"}`, [2]string{"message.created", `{"kind":"session","id":"s9","owner":"alice"}`},
				[2]string{"message.edited", `{"kind":"session","id":"s9","owner":"bob@example.com"}`}), "messages", "s2", forTheWriter},
		{"a full member's mention under the question of a limited member's agent", underQuestionOf("s9"), nil, "comments", "s2", forTheWords},
		{"a full member's mention of the limited member's agent under its own question", underQuestionOf("s2"), nil, "comments", "s2", unnamed},
		{"a full member's mention of an agent under a question that a limited member's token asked in its name", underQuestionOf("s2"), nil, "comments", "s2", forTheWords},
		{"a full member's mention in a reply that quotes a limited member's comment", quotingComment, nil, "comments", "s2", forTheWords},
		{"a full member's mention in a reply that quotes a comment which a limited member's token changed after it", quotingWordsThatChange, nil, "comments", "s2", forTheWords},
		{"a mention by a full member's agent in a reply that quotes a limited member's comment", quotingAgent, nil, "comments", "s2", forTheWords},
		{"a full member's reply that quotes a limited member's message", answeringMessage(map[string]any{"in_reply_to_block": "b1"}), nil, "messages", "s2", forTheWords},
		{"a full member's reply to a limited member's message that quotes no block", answeringMessage(nil), nil, "messages", "s2", unnamed},
		{"a full member's reply that quotes the limited member's agent, which the listener does not know", answeringItsMessage, nil, "messages", "ghost", unnamed},
	} {
		for _, session := range []struct {
			name, named string
			gets        bool
		}{
			{"a login of the session names the project", "{OTHER,TEST}", true},
			{"each login of the session names another project", "{OTHER}", false},
		} {
			t.Run(post.name+", "+session.name, func(t *testing.T) {
				t.Parallel()
				listener := apitest.StoppedAndLive(t)
				handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
				issue := testserver.CreateTestIssue(t, handler, "TEST", "Rebuild the quay")
				login := func(named string) {
					t.Helper()
					apitest.SeedExec(t, database, "the projects that the session's logins named", `
						insert into agent_sessions (id, person, target_project_keys) values ($1, 'alice', $2::text[])
						on conflict (id) do update set target_project_keys = excluded.target_project_keys`, post.to, named)
				}
				if post.failure == unnamed {
					apitest.SeedExec(t, database, "the tie of the session to its owner",
						`insert into session_owners (session_id, login) values ($1, 'bob@example.com')`, post.to)
				}
				var id string
				if post.copied != nil {
					id = post.copied(t, database)
				} else {
					id = post.write(t, handler, issue)
				}
				relayed := func() (copies []string, state, failure string) {
					t.Helper()
					testserver.RelayOutOfItsRetries(t, database, id)
					testserver.AwaitIntentsSettled(t, database, id)
					for _, sent := range listener.SentTo(post.to) {
						payload, _ := sent["payload"].(string)
						copies = append(copies, payload)
					}
					for _, queued := range publishedBy(t, deps) {
						copies = append(copies, queued.Payload)
					}
					if err := database.Pool.QueryRow(t.Context(), `
						select state, coalesce(error, '') from comment_deliveries where comment_id = $1 order by attempt desc limit 1
					`, id).Scan(&state, &failure); err != nil {
						t.Fatalf("read the newest attempt: %v", err)
					}
					return copies, state, failure
				}
				testserver.SeedMember(t, database, deps, "bob@example.com", "restricted", "TEST")
				login(session.named)

				retried := func() (copies []string, state, failure string) {
					t.Helper()
					apitest.WantStatus(t, "another person retries the delivery", apitest.DispatchRequest(t, handler, http.MethodPost,
						"/api/v2/"+post.kind+"/"+id+"/deliveries", map[string]any{"delivery": "steer"}, "alice"), http.StatusCreated)
					return relayed()
				}

				copies, state, failure := relayed()
				if !session.gets && post.failure != unnamed {
					requireFailed := func(try string) {
						t.Helper()
						if len(copies) != 0 || state != model.DeliveryStateFailed || failure != post.failure {
							t.Fatalf("after %s the post left in %d copies and its attempt is %s with %q, want no copy and a failure with %q",
								try, len(copies), state, failure, post.failure)
						}
					}
					requireFailed("the first try")
					copies, state, failure = retried()
					requireFailed("a retry")
					login("{OTHER,TEST}")
					copies, state, failure = retried()
				}
				if len(copies) != 1 || strings.Contains(copies[0], `"protected_projects":["login:TEST"]`) == (post.failure == unnamed) {
					t.Errorf("the post left as %q, want one copy that names the post's project for the login %t", copies, post.failure != unnamed)
				}
				if state == model.DeliveryStateFailed {
					t.Errorf("the attempt failed: %s", failure)
				}
			})
		}
	}
}

func TestTheHolderOfARoleGetsALimitedMembersMentionOnce(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewMentionListener(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rebuild the quay", "before").Key
	apitest.WantStatus(t, "route the issue to the role's holder", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"route": "session:s1"}, "alice"), http.StatusOK)
	testserver.SeedMember(t, database, deps, "bob@example.com", "restricted", "TEST")
	apitest.SeedExec(t, database, "the projects that the holder's logins named",
		`insert into agent_sessions (id, person, target_project_keys) values ('s1', 'alice', '{OTHER,TEST}')
		on conflict (id) do update set target_project_keys = excluded.target_project_keys`)

	comment := apitest.CreateThreadComment(t, handler, issue, map[string]any{
		"body": "Please look.", "mentions": []map[string]any{{"target": "role:reviewer", "delivery": "steer"}},
	}, "bob@example.com").ID
	twice := publishedToSession(t, deps, issue, comment, "s1")
	settled := testserver.SettledCommentDeliveries(t, database, comment)
	if len(settled) != 1 || settled[0].State != model.DeliveryStateSent || settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
		t.Fatalf("the mention of the role = %#v, want its one attempt sent to s1", settled)
	}
	if twice {
		t.Errorf("an event of comment %s went to s1 beside the mention, want the mention alone", comment)
	}
}

func TestTheVersionOfAnAcceptedSuggestionNamesThePersonWhoSuggestedIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rebuild the quay", "The north quay.").Key
	suggestion := apitest.CreateThreadComment(t, handler, issue, map[string]any{
		"body": "Suggested.", "anchor": map[string]any{"artifact": "spec", "quote": "north"}, "suggestion": map[string]string{"replace_with": "south"},
	}, "bob@example.com").ID
	before := apitest.CountRows(t, database, `select coalesce(max(id), 0) from events`)
	apitest.WantStatus(t, "accept the suggestion", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestion+"/accept",
		map[string]any{}, "alice"), http.StatusOK)
	var editor, cause string
	if err := database.Pool.QueryRow(t.Context(), `
		select actor->>'id', coalesce(caused_by::text, 'nobody') from events where type = 'artifact.version' and id > $1 order by id limit 1
	`, before).Scan(&editor, &cause); err != nil {
		t.Fatalf("read the version's event: %v", err)
	}
	if editor != "alice" || cause != "{bob@example.com}" {
		t.Errorf("the version is by %s and names %s as its cause, want alice and bob", editor, cause)
	}
}
