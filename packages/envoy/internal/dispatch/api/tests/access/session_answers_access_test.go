//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestSessionAnswersKeepPrivateProjectRowsFromNonmembers(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	testserver.SeedMember(t, f.Database, f.Deps, "alice", "full", "")
	testserver.SeedMember(t, f.Database, f.Deps, "bob", "full", "")
	f.Route(t, "session:"+apitest.AnswersSession)
	issueAsk := f.Ask(t, apitest.AnswersSession, "Which database backs the private queue?")
	doc := testserver.CreateProjectDocument(t, f.Handler, "ANS", "Private handbook", "# Handbook\n")
	docAsk := f.Write(t, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/asks", map[string]any{
		"question": "Is the private handbook current?",
	}, apitest.AnswersSession)
	declined := f.Ask(t, apitest.AnswersSession, "Should the private queue move?")
	cursor := f.List(t, apitest.AnswersSession, "").Cursor
	f.Answer(t, issueAsk, []string{"Postgres"}, "Postgres", nil)
	f.Answer(t, docAsk, nil, "Yes", nil)
	f.Decline(t, declined, new("Keep the queue here."))
	comment := f.Comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	message := f.Message(t, map[string]any{"body": "The private queue needs a vacuum."}, "alice")
	f.PublishOutbox(t)
	makeAnswersProjectPrivate(t, f)

	for _, reader := range []struct {
		login string
		want  int
	}{{"alice", 5}, {"bob", 0}} {
		t.Run(reader.login, func(t *testing.T) {
			read := func(t *testing.T, path string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, reader.login)
			}
			checkAnswerAccessReads(t, apitest.AnswersSession, cursor, read, reader.want, func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
				got := make(map[string]bool)
				for _, item := range items {
					got[item.ID] = true
					switch item.ID {
					case issueAsk:
						f.IssuePlace(t, item, "ask")
						if item.Ask == nil || item.Ask.Question != "Which database backs the private queue?" {
							t.Errorf("issue ask lost its question: %+v", item.Ask)
						}
					case docAsk:
						if item.Owner == nil || item.Owner.Document == nil || item.Owner.Document.Project != "ANS" ||
							item.Ask == nil || item.Ask.Question != "Is the private handbook current?" {
							t.Errorf("document ask lost its project or question: %+v", item)
						}
					case declined:
						f.IssuePlace(t, item, "ask")
						if item.Kind != model.SessionAnswerKindDeclined || item.Text != "Keep the queue here." {
							t.Errorf("decline lost its kind or note: %+v", item)
						}
					case comment:
						f.IssuePlace(t, item, "comment")
						if item.Text != "The private queue needs an index." {
							t.Errorf("comment lost its text: %+v", item)
						}
					case message:
						f.IssuePlace(t, item, "message")
						if item.Text != "The private queue needs a vacuum." {
							t.Errorf("message lost its text: %+v", item)
						}
					}
				}
				for _, id := range []string{issueAsk, docAsk, declined, comment, message} {
					if !got[id] {
						t.Errorf("member did not get item %s", id)
					}
				}
			})
		})
	}
}

func TestSessionAnswersKeepDirectMessageHistoryForPersonalTokens(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	testserver.SeedMember(t, f.Database, f.Deps, "alice", "full", "")
	token := apitest.MintPersonalToken(t, f.Handler, "alice", "answers-reader", nil).Token
	cursor := f.List(t, apitest.AnswersSession, "").Cursor
	const words = "Review the transfer with me."
	message := f.Write(t, http.MethodPost, "/api/v1/agents/"+apitest.AnswersSession+"/messages",
		map[string]any{"body": words, "delivery": "btw"}, "alice")
	f.PublishOutbox(t)
	makeAnswersProjectPrivate(t, f)
	requireMessage := func(t *testing.T) {
		checkAnswerAccessReads(t, apitest.AnswersSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
			return apitest.BearerTokenRequest(t, f.Handler, http.MethodGet, path, token, nil)
		}, 1, func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
			if item := items[0]; item.ID != message || item.Text != words || item.Owner != nil {
				t.Errorf("read %+v, want the direct message %s without a project owner", item, message)
			}
		})
	}
	t.Run("placed nowhere", requireMessage)
	apitest.CreateInteractionIssue(t, f.Handler, "OPEN", "Public handbook", "Review in the open.")
	apitest.SeedExec(t, f.Database, "place the session in OPEN",
		`insert into session_projects (session_id, project_key) values ($1, 'OPEN')`, apitest.AnswersSession)
	t.Run("placed in a public project", requireMessage)
}

func TestSessionAnswersGiveANonmemberNothingOfAPrivateProjectsSession(t *testing.T) {
	t.Parallel()
	for placed, seed := range map[string]string{
		"by a recorded project": `insert into session_projects (session_id, project_key) values ($1, 'ANS')`,
		"by the listener's list": `insert into route_roster (answered, sessions, sent_at, expires_at) values (true,
			jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array('ANS'))), now(), now() + interval '1 hour')`,
		"by a credential that names the project": `insert into agent_sessions (id, target_project_keys) values ($1, '{ANS}')
			on conflict (id) do update set target_project_keys = excluded.target_project_keys`,
		"by the project of its first use": `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'ANS', true)
			on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker`,
	} {
		t.Run(placed, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixture(t)
			for _, login := range []string{"alice", "bob"} {
				testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
			}
			cursor := f.List(t, apitest.AnswersSession, "").Cursor
			f.Write(t, http.MethodPost, "/api/v1/agents/"+apitest.AnswersSession+"/messages",
				map[string]any{"body": "Review the private transfer.", "delivery": "btw"}, "alice")
			f.PublishOutbox(t)
			makeAnswersProjectPrivate(t, f)
			apitest.SeedExec(t, f.Database, "place the session "+placed, seed, apitest.AnswersSession)
			for login, want := range map[string]int{"alice": 1, "bob": 0} {
				t.Run(login, func(t *testing.T) {
					checkAnswerAccessReads(t, apitest.AnswersSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
						return apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, login)
					}, want, nil)
				})
			}
		})
	}
}

func TestSessionAnswersAtACutIgnoreUnreadablePendingPublication(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ANS", "Private publication", "The issue's spec.")
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served, Issue: issue.Key}
	testserver.SeedMember(t, f.Database, f.Deps, "bob", "full", "")
	f.Route(t, "session:"+apitest.AnswersSession)
	ask := f.Ask(t, apitest.AnswersSession, "Which database backs the private queue?")
	f.Answer(t, ask, []string{"Postgres"}, "Postgres", nil)
	f.Comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	f.Message(t, map[string]any{"body": "The private queue needs a vacuum."}, "alice")
	makeAnswersProjectPrivate(t, f)
	rig.Settle(t)
	cut := apitest.DatabaseCut(t, f.Database)
	f.PublishOutboxItself(t)

	target := testserver.WithAsOf(t, "/api/v1/agents/"+apitest.AnswersSession+"/answers", cut)
	member := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice")
	if absent := member.Header().Get(contracts.DispatchAsOfAbsentHeader); member.Code != http.StatusOK ||
		absent != "/items,/total" {
		t.Fatalf("member's read: status=%d absent=%q body=%s, want publication unknown", member.Code, absent, member.Body)
	}
	for _, at := range []asof.Cut{cut, apitest.DatabaseCut(t, f.Database)} {
		nonmember := apitest.DispatchRequest(t, f.Handler, http.MethodGet, testserver.WithAsOf(t, "/api/v1/agents/"+apitest.AnswersSession+"/answers", at), nil, "bob")
		if absent := nonmember.Header().Get(contracts.DispatchAsOfAbsentHeader); nonmember.Code != http.StatusOK || absent != "" {
			t.Fatalf("nonmember at %s: status=%d absent=%q body=%s, want an empty list", at, nonmember.Code, absent, nonmember.Body)
		}
		list := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, nonmember)
		if list.Items == nil || len(list.Items) != 0 || list.Total != 0 {
			t.Fatalf("nonmember at %s: %s, want an empty list", at, nonmember.Body)
		}
	}
}

func TestSessionAnswersAtACutHideAFilePostOfASessionPlacedLater(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served}
	testserver.SeedMember(t, f.Database, f.Deps, "bob", "full", "")
	comment := apitest.SeedConversationFileComment(t, f.Database)
	apitest.SeedExec(t, f.Database, "a comment on one session's file, delivered to another session", `
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'comment.created', author, to_jsonb(c), true, now(), array[$2::text]
		from comments c where id = $1`, comment, contracts.LegacyAgentSubject(apitest.AnswersSession))
	rig.Settle(t)
	target := testserver.WithAsOf(t, "/api/v1/agents/"+apitest.AnswersSession+"/answers", apitest.DatabaseCut(t, f.Database))
	requireListed := func(when, login string, want int) {
		t.Helper()
		answer := apitest.WantStatus(t, login+" "+when, apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login), http.StatusOK)
		if list := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, answer); len(list.Items) != want || list.Total != want {
			t.Errorf("%s reads %s %s, want %d items", login, answer.Body, when, want)
		}
	}
	requireListed("before the file's session is placed", "bob", 1)
	apitest.CreateInteractionIssue(t, f.Handler, "LATER", "A project made after the cut", "The issue's spec.")
	makeProjectPrivate(t, f, "LATER")
	apitest.SeedExec(t, f.Database, "place the file's session in the later project",
		`insert into session_projects (session_id, project_key) values ($1, 'LATER')`, apitest.ConversationSession)
	requireListed("once the file's session works in a later private project", "bob", 0)
	requireListed("once the file's session works in a later private project", "alice", 1)
}

func TestSessionAnswersHideADirectMessageWithAHiddenAgent(t *testing.T) {
	t.Parallel()
	const visible, hidden = apitest.AnswersSession, apitest.AnswersOther
	listener, _ := apitest.NewBroadcastListener(t, `[
		{"session_id":"`+visible+`","title":"Visible","capabilities":["aside","btw","steer"],"last_seen":200},
		{"session_id":"`+hidden+`","title":"Hidden","capabilities":["aside","btw","steer"],"last_seen":100}
	]`)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served}
	for login, project := range map[string]string{"alice": "ANS", "bob": "OPEN"} {
		testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
		apitest.CreateInteractionIssue(t, f.Handler, project, "Plans", "The issue's spec.")
	}
	cursor := f.List(t, visible, "").Cursor
	send := func(agent, login, body, answers string) string {
		t.Helper()
		input := map[string]any{"body": body, "delivery": "btw"}
		if answers != "" {
			input["in_reply_to"] = answers
		}
		return f.Write(t, http.MethodPost, "/api/v1/agents/"+agent+"/messages", input, login)
	}
	open := send(visible, "alice", "Hello.", "")
	addressed := send(visible, "alice", "Review the private transfer.", "")
	begun := send(hidden, "bob", "What does the transfer need?", "")
	answer := send(hidden, "alice", "It needs a second signature.", begun)
	f.PublishOutbox(t)
	for message, writer := range map[string]string{addressed: hidden, answer: visible} {
		apitest.SeedExec(t, f.Database, "the agent that wrote in the conversation", `
			update graph_nodes set parties = array_append(parties, 'session:' || $2::text)
			where kind = 'message' and id = $1`, message, writer)
	}
	apitest.SeedExec(t, f.Database, "the answer delivered to the agent that asked", `
		update events set published_destinations = array_append(published_destinations, $2::text)
		where type in ('message.created', 'message.answered') and payload->>'id' = $1`,
		answer, contracts.LegacyAgentSubject(visible))
	testserver.AwaitBackgroundWrites(t, f.Served)
	testserver.SafeHorizon(t, f.Served)
	cut := apitest.DatabaseCut(t, f.Database)
	makeAnswersProjectPrivate(t, f)
	apitest.SeedExec(t, f.Database, "place the hidden agent", `insert into session_projects (session_id, project_key) values ($1, 'ANS')`, hidden)

	caller := testserver.NewBrokerCaller(t)
	const visiblesToken = "the-visible-agents-token"
	own := apitest.LiveNamedToken(caller.Jkt)
	own.Person, own.Session, own.Projects = "bob", visible, []string{"OPEN"}
	rig.Broker.Says(visiblesToken, own)
	as := func(login string) func(*testing.T, string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, login)
		}
	}
	for reader, reads := range map[string]struct {
		get  func(*testing.T, string) *httptest.ResponseRecorder
		want []string
	}{
		"a nonmember": {as("bob"), []string{open}},
		"the agent of the list": {func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodGet, path, visiblesToken, nil))
		}, []string{open, addressed}},
		"a member": {as("alice"), []string{open, addressed, answer}},
	} {
		t.Run(reader, func(t *testing.T) {
			requireMessages := func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
				t.Helper()
				for _, message := range reads.want {
					if !slices.ContainsFunc(items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == message }) {
						t.Errorf("read %+v, want message %s among them", items, message)
					}
				}
			}
			checkAnswerAccessReads(t, visible, cursor, reads.get, len(reads.want), requireMessages)
			t.Run("at a cut", func(t *testing.T) {
				path := testserver.WithAsOf(t, "/api/v1/agents/"+visible+"/answers", cut)
				response := apitest.WantStatus(t, "the answers at "+cut.String(), reads.get(t, path), http.StatusOK)
				list := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response)
				if len(list.Items) != len(reads.want) || list.Total != len(reads.want) {
					t.Errorf("read %s, want %d messages", response.Body, len(reads.want))
				}
				requireMessages(t, list.Items)
			})
		})
	}
}

func TestSessionAnswersKeepProjectlessAskHistoryForPersonalTokens(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	testserver.SeedMember(t, f.Database, f.Deps, "alice", "full", "")
	token := apitest.MintPersonalToken(t, f.Handler, "alice", "conversation-answers", nil).Token
	comment := apitest.SeedConversationFileComment(t, f.Database)
	makeAnswersProjectPrivate(t, f)
	cursor := f.List(t, apitest.ConversationSession, "").Cursor
	apitest.SeedExec(t, f.Database, "delivered history of two legacy conversation-file asks", `
		with first_ask as (
			insert into asks (artifact_id, author, question, state, answer)
			select artifact_id, jsonb_build_object('kind', 'session', 'id', $2::text), 'Where is the spare key?',
				'answered', jsonb_build_object('user', 'alice', 'text', 'In the shed.', 'at', now())
			from comments where id = $1 returning *
		), declined_ask as (
			insert into asks (artifact_id, author, question, state, resolution)
			select artifact_id, author, 'Should we move it?', 'resolved',
				jsonb_build_object('kind', 'declined', 'reason', 'Keep it there.', 'actor', '{"kind":"user","id":"alice"}'::jsonb, 'at', now())
			from first_ask returning *
		), reply as (
			update comments c set ask_id = first_ask.id from first_ask where c.id = $1 returning c.*
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, seq, kind, '{"kind":"user","id":"alice"}', payload, true, now(), array[$3::text]
		from (
			select artifact_id, 1 as seq, 'ask.answered' as kind, to_jsonb(first_ask) as payload from first_ask
			union all
			select artifact_id, 2, 'ask.resolved', to_jsonb(declined_ask) from declined_ask
			union all
			select artifact_id, 3, 'comment.created', to_jsonb(reply) from reply
		) written`, comment, apitest.ConversationSession, contracts.LegacyAgentSubject(apitest.ConversationSession))

	checkAnswerAccessReads(t, apitest.ConversationSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
		return apitest.BearerTokenRequest(t, f.Handler, http.MethodGet, path, token, nil)
	}, 3, func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
		want := map[string]string{
			model.SessionAnswerKindAnswer: "In the shed.", model.SessionAnswerKindDeclined: "Keep it there.",
			model.SessionAnswerKindComment: "Zebraquill wording here.",
		}
		for _, item := range items {
			if item.Ask == nil || item.Text != want[item.Kind] {
				t.Errorf("read %+v, want the %s on a conversation-file ask", item, item.Kind)
			}
			delete(want, item.Kind)
		}
		if len(want) != 0 {
			t.Errorf("missing conversation history: %v", want)
		}
	})
}

func TestSessionAnswersKeepStandaloneConversationCommentsForPersonalTokens(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	testserver.SeedMember(t, f.Database, f.Deps, "alice", "full", "")
	token := apitest.MintPersonalToken(t, f.Handler, "alice", "conversation-comments", nil).Token
	makeAnswersProjectPrivate(t, f)
	comment := apitest.SeedConversationFileComment(t, f.Database)
	cursor := f.List(t, apitest.ConversationSession, "").Cursor
	apitest.SeedExec(t, f.Database, "a delivered standalone comment on the conversation file", `
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'comment.created', author, to_jsonb(c), true, now(), array[$2::text]
		from comments c where id = $1`, comment, contracts.LegacyAgentSubject(apitest.ConversationSession))

	requireComment := func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
		t.Helper()
		if item := items[0]; item.ID != comment || item.Ask != nil || item.Text != "Zebraquill wording here." {
			t.Errorf("read %+v, want the conversation file's standalone comment %s", item, comment)
		}
	}
	checkAnswerAccessReads(t, apitest.ConversationSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
		return apitest.BearerTokenRequest(t, f.Handler, http.MethodGet, path, token, nil)
	}, 1, requireComment)
}

func makeAnswersProjectPrivate(t *testing.T, f *testserver.AnswersFixture) {
	t.Helper()
	makeProjectPrivate(t, f, "ANS")
}

func makeProjectPrivate(t *testing.T, f *testserver.AnswersFixture, key string) {
	t.Helper()
	apitest.AccessWrite(t, f.Database, "make "+key+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, f.Deps.Events, key, "alice", model.BrowserActor("alice")); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, f.Deps.Events, key, model.ProjectPrivate, model.BrowserActor("alice"))
		return err
	})
}

func checkAnswerAccessReads(t *testing.T, session, cursor string, read func(*testing.T, string) *httptest.ResponseRecorder, want int, check func(*testing.T, []displaymodel.SessionAnswerWithTrees)) {
	t.Helper()
	if cursor == "" {
		t.Fatal("the first read must provide the cursor for the changes read")
	}
	const suffix = "/answers"
	for _, kind := range []string{"v1 full", "v1 changes", "v2 full"} {
		t.Run(kind, func(t *testing.T) {
			path := "/api/v1/agents/" + session + suffix
			switch kind {
			case "v1 changes":
				path += "?after=" + url.QueryEscape(cursor)
			case "v2 full":
				path = "/api/v2/agents/" + session + suffix
			}
			response := read(t, path)
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var items []displaymodel.SessionAnswerWithTrees
			switch kind {
			case "v1 full":
				full := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response)
				items = full.Items
				if full.Total != want {
					t.Errorf("total=%d, want %d", full.Total, want)
				}
			case "v1 changes":
				changes := apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, response)
				items = changes.Changed
				if changes.Removed == nil || len(changes.Removed) != 0 {
					t.Errorf("removed=%+v, want []", changes.Removed)
				}
			case "v2 full":
				full := apitest.DecodeBody[api.SessionAnswersV2ForTest](t, response)
				items = full.Items
				if full.Total != want {
					t.Errorf("total=%d, want %d", full.Total, want)
				}
			}
			if items == nil || len(items) != want {
				t.Fatalf("got %d items, want %d: %s", len(items), want, response.Body.String())
			}
			if check != nil && want != 0 {
				check(t, items)
			}
		})
	}
}
