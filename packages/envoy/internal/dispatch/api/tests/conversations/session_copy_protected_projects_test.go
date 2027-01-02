//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func storeKeys(t *testing.T, database *store.Store, update, id string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), update, id)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", update, err)
	}
}

const answeredWords = "Done behind the quay."

// answerOnACredential has agent s2 answer the post on a token that names one project, and gives the answer's id.
func answerOnACredential(t *testing.T, rig *testserver.BrokerTokenRig, post, project string) string {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Session, token.Projects = "s2", []string{project}
	rig.Broker.Says("a-token-of-one-project", token)
	answered := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies", "a-token-of-one-project",
		map[string]any{"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 1, "body": answeredWords}))
	return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "answer the direct post", answered, http.StatusCreated)).ID
}

// TestAnAnswerLeavesInNoCopyAndItsEventNamesItsCredentialsProject: an agent that asked is sent no copy of the answer. What tells
// of the answer is its event, and that names the hidden project of the credential on which the answer was written.
func TestAnAnswerLeavesInNoCopyAndItsEventNamesItsCredentialsProject(t *testing.T) {
	t.Parallel()
	for project, want := range map[string][]string{"OTHER": {"OTHER"}, "OPEN": {}} {
		t.Run("on a credential of "+project, func(t *testing.T) {
			t.Parallel()
			modes := []string{"aside", "btw", "steer"}
			listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
				"asker": {Title: "asker", Capabilities: modes}, "s2": {Title: "tester", Capabilities: modes},
			})
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.Url, TakeoverWindow: conversations.ListenerTakeoverWindowForTest})
			apitest.SeedExec(t, rig.Database, "the projects", `insert into projects (key, name, default_assignee) values ('OPEN', 'Open', 'alice'), ('OTHER', 'Other', 'alice')`)
			caller := testserver.NewBrokerCaller(t)
			asking := apitest.PersonScopedTokenAnswer(caller.Jkt)
			asking.Session, asking.Person = "asker", "alice"
			rig.Broker.Says("the-asking-agents-token", asking)
			asked := requireCreatedMessage(t, rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/agents/s2/messages", "the-asking-agents-token",
				map[string]any{"body": "Where is it?", "delivery": "steer"}))).ID
			testserver.RelayOutOfItsRetries(t, rig.Database, asked)
			testserver.AwaitIntentsSettled(t, rig.Database, asked)
			if sent := listener.SentTo("s2"); len(sent) != 1 {
				t.Fatalf("the question reached its agent in %d copies, want one", len(sent))
			}
			answer := answerOnACredential(t, rig, asked, project)
			apitest.SeedExec(t, rig.Database, "hide the project", `update projects set visibility = 'private', owner = 'alice' where key = 'OTHER'`)

			if intents := testserver.IntentsOf(t, rig.Database, answer); len(intents) != 0 {
				t.Errorf("the answer has the deliveries %+v, want none", intents)
			}
			if sent := listener.SentTo("asker"); len(sent) != 0 {
				t.Errorf("the agent that asked was sent %v, want nothing", sent)
			}
			var named []string
			var undecided bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `with `+access.HiddenProjectsCTE+` select `+
				access.ProtectedProjectsSQL("e.subject_project", "e.owner", "e.target_project_keys", "e.copied_project_keys")+`
				from events e where e.type = 'comment.answered' and e.payload ->> 'id' = $1`, answer).Scan(&named, &undecided); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(named, want) {
				t.Errorf("the answer's event names the hidden projects %q, want %q", named, want)
			}
		})
	}
}

// TestAReplysEventNamesAHiddenProjectWhereItRepeatsTheAnswer: an agent answers on a credential of a hidden project, and a person
// of no project replies. The reply's event repeats words of the answer only where the reply quotes a block of it. Then the
// reply takes the answer's projects, and its event takes them from the reply.
func TestAReplysEventNamesAHiddenProjectWhereItRepeatsTheAnswer(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]struct {
		input   map[string]any
		repeats bool
		want    []string
	}{
		"a reply that quotes a block": {map[string]any{"in_reply_to_block": "b1"}, true, []string{"OTHER"}},
		"a reply that quotes nothing": {map[string]any{}, false, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.StoppedAndLive(t)
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.Url, TakeoverWindow: conversations.ListenerTakeoverWindowForTest})
			apitest.SeedExec(t, rig.Database, "the project", `insert into projects (key, name, default_assignee) values ('OTHER', 'Other', 'alice')`)
			asked := requireCreatedMessage(t, apitest.PostAgentMessage(t, rig.Handler, "s2", map[string]any{"body": "Where is it?", "delivery": "steer"}, "alice")).ID
			testserver.RelayOutOfItsRetries(t, rig.Database, asked)
			testserver.AwaitIntentsSettled(t, rig.Database, asked)
			reply.input["body"], reply.input["delivery"], reply.input["in_reply_to"] = "Thank you.", "steer", answerOnACredential(t, rig, asked, "OTHER")
			apitest.SeedExec(t, rig.Database, "the agent lost its place", `update agent_sessions set project_key = null, placed_by_broker = false where id = 's2'`)
			replied := requireCreatedMessage(t, apitest.PostAgentMessage(t, rig.Handler, "s2", reply.input, "alice")).ID
			apitest.SeedExec(t, rig.Database, "hide the project", `update projects set visibility = 'private', owner = 'alice' where key = 'OTHER'`)

			var payload string
			var named []string
			var undecided bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `with `+access.HiddenProjectsCTE+` select e.payload::text, `+
				access.ProtectedProjectsSQL("e.subject_project", "e.owner", "e.target_project_keys", "e.copied_project_keys")+`
				from events e where e.type in ('comment.created', 'comment.answered') and e.payload ->> 'id' = $1`, replied).Scan(&payload, &named, &undecided); err != nil {
				t.Fatal(err)
			}
			if repeats := strings.Contains(payload, answeredWords); repeats != reply.repeats {
				t.Errorf("the reply's event repeats the answer's words: %t, want %t: %s", repeats, reply.repeats, payload)
			}
			if !slices.Equal(named, reply.want) {
				t.Errorf("the reply's event names the hidden projects %q, want %q", named, reply.want)
			}
		})
	}
}

// TestACopyForASessionNamesTheHiddenProjectsOfItsItem: each copy of a post that the relay sends to a session, or queues for one that
// no store holds, names in protected_projects the hidden projects that protect the post, and no other project. A direct post has
// the project of its writer, or, where the writer gives none, of the agent that it goes to, and the projects of the posts that it
// quotes. Production change that fails it: a relay that leaves the list out of one of its sends, that adds the project of the
// agent to the writer's, or that reads a direct post's projects from its event, which names every project.
func TestACopyForASessionNamesTheHiddenProjectsOfItsItem(t *testing.T) {
	t.Parallel()
	const (
		projects = `
			insert into projects (key, name, default_assignee) values
				('BACK', 'Back', 'alice'), ('OPEN', 'Open', 'alice'), ('OTHER', 'Other', 'alice'), ('SOON', 'Soon', 'alice')`
		hidden = `
			update projects set visibility = 'private', owner = 'alice' where key = 'OTHER';
			insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values
				('BACK', 1, 'preparing', 'alice', now()), ('BACK', 2, 'cancelled', 'alice', now()),
				('SOON', 1, 'cancelled', 'alice', now()), ('SOON', 2, 'preparing', 'alice', now())`
		preparing = `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('SOON', 1, 'preparing', 'alice', now())`
		private   = `update projects set visibility = 'private', owner = 'alice' where key = 'TEST'`

		worker         = `{"kind":"session","id":"worker"}`
		workerForAlice = `{"kind":"user","id":"alice","act":{"session":"worker"}}`
	)
	type write func(t *testing.T, handler http.Handler, database *store.Store, issue string) (id string)
	place := func(t *testing.T, database *store.Store, session, project string, byBroker bool) {
		t.Helper()
		apitest.SeedExec(t, database, "the project of "+session, `
			insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, $3)
			on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker`, session, project, byBroker)
	}
	post := func(t *testing.T, handler http.Handler, session string, body map[string]any) string {
		t.Helper()
		body["body"], body["delivery"] = "Please look.", "steer"
		return requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, session, body, "alice")).ID
	}
	direct := func(session, author string, places map[string]string) write {
		return func(t *testing.T, handler http.Handler, database *store.Store, _ string) string {
			t.Helper()
			for placed, project := range places {
				place(t, database, placed, project, true)
			}
			id := post(t, handler, session, map[string]any{})
			if author != "" {
				apitest.SeedExec(t, database, "the post's writer", `update comments set author = '`+author+`' where id = $1`, id)
			}
			return id
		}
	}
	onIssue := func(t *testing.T, handler http.Handler, issue string, body map[string]any) string {
		t.Helper()
		body["body"], body["target"], body["delivery"] = "Please look.", "session:s2", "steer"
		return apitest.CreateIssueMessage(t, handler, issue, body, "alice").ID
	}
	for _, test := range []struct {
		name       string
		write      write
		credential string
		states     string
		want       []string
	}{
		{
			name: "a direct post that no hidden project protects", states: hidden,
			write: direct("s2", "", map[string]string{"s2": "OPEN"}),
		},
		{
			name: "a direct post between a person and an agent of no project", states: hidden,
			write: direct("s2", "", nil),
		},
		{
			name: "a direct post for an agent of a private project", states: hidden, want: []string{"OTHER"},
			write: direct("s2", "", map[string]string{"s2": "OTHER"}),
		},
		{
			name: "a direct post from an agent of a private project to an agent outside", states: hidden, want: []string{"OTHER"},
			write: direct("s2", worker, map[string]string{"worker": "OTHER", "s2": "OPEN"}),
		},
		{
			name: "a direct post that an agent of a private project writes for a person", states: hidden, want: []string{"OTHER"},
			write: direct("s2", workerForAlice, map[string]string{"worker": "OTHER", "s2": "OPEN"}),
		},
		{
			name: "a direct post from an agent of a public project to an agent of a private one", states: hidden,
			write: direct("s2", worker, map[string]string{"worker": "OPEN", "s2": "OTHER"}),
		},
		{
			name: "a direct post between agents of two hidden projects", states: hidden, want: []string{"SOON"},
			write: direct("s2", worker, map[string]string{"worker": "SOON", "s2": "OTHER"}),
		},
		{
			name: "a direct post between agents of two projects while one is only being prepared", states: preparing, want: []string{"SOON"},
			write: direct("s2", worker, map[string]string{"worker": "SOON", "s2": "OTHER"}),
		},
		{
			name:  "a direct post between agents of two projects while each is public",
			write: direct("s2", worker, map[string]string{"worker": "SOON", "s2": "OTHER"}),
		},
		{
			name: "a direct post for an agent whose project no broker's token gave", states: hidden,
			write: func(t *testing.T, handler http.Handler, database *store.Store, _ string) string {
				place(t, database, "s2", "OTHER", false)
				return post(t, handler, "s2", map[string]any{})
			},
		},
		{
			name: "a direct post that quotes what its agent answered on a credential of a private project, before it moved", states: hidden, want: []string{"OTHER"},
			credential: "OTHER",
		},
		{
			name: "a direct post from an agent of a private project to an agent that no store holds", states: hidden, want: []string{"OTHER"},
			write: direct("ghost", worker, map[string]string{"worker": "OTHER"}),
		},
		{
			name: "a direct post that quotes one from an agent of a private project", states: hidden, want: []string{"OTHER"},
			write: func(t *testing.T, handler http.Handler, database *store.Store, issue string) string {
				quoted := direct("s2", worker, map[string]string{"worker": "OTHER"})(t, handler, database, issue)
				return post(t, handler, "s2", map[string]any{"in_reply_to": quoted, "in_reply_to_block": "b1"})
			},
		},
		{
			name: "a direct post that quotes an agent's answer to one of a private project", states: hidden,
			write: func(t *testing.T, handler http.Handler, database *store.Store, issue string) string {
				asked := direct("s2", worker, map[string]string{"worker": "OTHER", "s2": "OPEN"})(t, handler, database, issue)
				answer := post(t, handler, "s2", map[string]any{"in_reply_to": asked})
				apitest.SeedExec(t, database, "the answer's writer", `update comments set author = '{"kind":"session","id":"s2"}' where id = $1`, answer)
				return post(t, handler, "s2", map[string]any{"in_reply_to": answer, "in_reply_to_block": "b1"})
			},
		},
		{
			name: "a copy of a broadcast for an agent of a private project", states: hidden, want: []string{"OTHER"},
			write: func(t *testing.T, handler http.Handler, database *store.Store, _ string) string {
				place(t, database, "s2", "OTHER", true)
				response := apitest.PostBroadcast(t, handler, map[string]any{
					"body": "Please look.", "delivery": "steer", "session_ids": []string{"s2"},
				}, "alice")
				sent := apitest.DecodeBody[apitest.BroadcastResponse](t, apitest.WantStatus(t, "send the broadcast", response, http.StatusCreated))
				if len(sent.Recipients) != 1 {
					t.Fatalf("the broadcast has the recipients %+v, want s2 alone", sent.Recipients)
				}
				return sent.Recipients[0].Message.ID
			},
		},
		{
			name: "a direct post of two projects from the release before", states: hidden, want: []string{"OTHER", "SOON"},
			write: func(t *testing.T, _ http.Handler, database *store.Store, _ string) string {
				var id string
				if err := database.Pool.QueryRow(t.Context(), `
					insert into comments (author, body, direct_session_id, moved) values ('{"kind":"user","id":"alice"}', 'Please look.', 's2', true)
					returning id::text`).Scan(&id); err != nil {
					t.Fatalf("store the post: %v", err)
				}
				apitest.SeedExec(t, database, "its addressee", `insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:s2', 'steer', 's2')`, id)
				apitest.SeedExec(t, database, "its event", `
					insert into events (seq, type, actor, payload, notify)
					values (0, 'message.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), false)`, id)
				storeKeys(t, database, `
					update events set owner = 'user:alice', target_project_keys = '{SOON,OPEN,BACK,OTHER}', copied_project_keys = '{}'
					where type = 'message.created' and payload ->> 'id' = $1`, id)
				apitest.SeedExec(t, database, "its waiting attempt", `
					insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by)
					values ($1, 'session:s2', 1, 'steer', 's2', 'pending', '{"kind":"user","id":"alice"}')`, id)
				apitest.SeedExec(t, database, "its intent", `
					insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
					values ($1, $2::uuid, 'session:s2', 1, null, 'agent:s2', 0, 's2', 'direct', 'steer', false, $2::uuid::text || ':steer', null)`, model.IntentPostMessage, id)
				return id
			},
		},
		{
			name: "a message whose attempt only a reader of every project may read", states: hidden,
			write: func(t *testing.T, handler http.Handler, database *store.Store, issue string) string {
				id := onIssue(t, handler, issue, map[string]any{})
				storeKeys(t, database, `update comment_deliveries set target_project_keys = '{*}' where comment_id = $1`, id)
				return id
			},
		},
		{
			name: "a message on an issue of a private project", states: private, want: []string{"TEST"},
			write: func(t *testing.T, handler http.Handler, _ *store.Store, issue string) string {
				return onIssue(t, handler, issue, map[string]any{})
			},
		},
		{
			name: "a mention in a comment", states: hidden, want: []string{"OTHER"},
			write: func(t *testing.T, handler http.Handler, database *store.Store, issue string) string {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
					"body": "Please look.", "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
				}, "alice")
				id := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "comment on the issue", response, http.StatusCreated)).ID
				storeKeys(t, database, `
					update events set target_project_keys = '{OTHER}', copied_project_keys = '{}'
					where type = 'comment.created' and payload ->> 'id' = $1`, id)
				return id
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.StoppedAndLive(t)
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.Url, TakeoverWindow: conversations.ListenerTakeoverWindowForTest})
			handler, database, deps := rig.Handler, rig.Database, rig.Deps
			issue := testserver.CreateTestIssue(t, handler, "TEST", "Rebuild the quay")
			apitest.SeedExec(t, database, "the other projects", projects)
			write := test.write
			if test.credential != "" {
				write = func(t *testing.T, handler http.Handler, database *store.Store, _ string) string {
					answer := answerOnACredential(t, rig, post(t, handler, "s2", map[string]any{}), test.credential)
					place(t, database, "s2", "OPEN", true)
					return post(t, handler, "s2", map[string]any{"in_reply_to": answer, "in_reply_to_block": "b1"})
				}
			}
			id := write(t, handler, database, issue)
			if test.states != "" {
				apitest.SeedExec(t, database, "the state of the projects", test.states)
			}
			testserver.RelayOutOfItsRetries(t, database, id)
			testserver.AwaitIntentsSettled(t, database, id)

			var copies []string
			for _, sent := range listener.SentTo("s2") {
				payload, _ := sent["payload"].(string)
				copies = append(copies, payload)
			}
			for _, queued := range publishedBy(t, deps) {
				copies = append(copies, queued.Payload)
			}
			copies = slices.DeleteFunc(copies, func(payload string) bool { return !strings.Contains(payload, `"comment_id":"`+id+`"`) })
			if len(copies) != 1 {
				t.Fatalf("the post left in %d copies, want one: %q", len(copies), copies)
			}
			var frame struct {
				Event struct {
					Protected []string `json:"protected_projects"`
				} `json:"event"`
			}
			if err := json.Unmarshal([]byte(copies[0]), &frame); err != nil {
				t.Fatalf("decode the copy %s: %v", copies[0], err)
			}
			if !slices.Equal(frame.Event.Protected, test.want) || strings.Count(copies[0], "protected_projects") != min(len(test.want), 1) {
				t.Errorf("the copy's event names the hidden projects %q, want %q and nothing outside the event: %s", frame.Event.Protected, test.want, copies[0])
			}
		})
	}
}
