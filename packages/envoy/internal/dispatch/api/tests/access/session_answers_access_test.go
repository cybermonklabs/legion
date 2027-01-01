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
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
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
	if _, err := access.TieSession(t.Context(), f.Database.Pool, apitest.AnswersSession, "bob", access.ProofHeld); err != nil {
		t.Fatal(err)
	}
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
	const tie = `insert into session_owners (session_id, login) values ($1, 'alice')`
	for placed, seeds := range map[string][]string{
		"by a recorded project":        {`insert into session_projects (session_id, project_key) values ($1, 'ANS')`},
		"by a project that it reached": {tie, `insert into session_reached_projects (session_id, project_key) values ($1, 'ANS')`},
		"by the listener's list": {
			tie,
			`insert into route_roster (answered, sessions, sent_at, expires_at) values (true,
				jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array('ANS'))), now(), now() + interval '1 hour')`,
			`delete from session_reached_projects where session_id = $1`,
		},
		"by a credential that names the project": {`insert into agent_sessions (id, target_project_keys) values ($1, '{ANS}')
			on conflict (id) do update set target_project_keys = excluded.target_project_keys`},
		"by the project of its first use": {`insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'ANS', true)
			on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker`},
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
			for _, seed := range seeds {
				apitest.SeedExec(t, f.Database, "place the session "+placed, seed, apitest.AnswersSession)
			}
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

func TestSessionAnswersAtACutListOnlyWhatTheReaderMayRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTracedAsOfRig(t, testserver.TestServerOptions{RecipientsAtCommit: true})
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
	if absent := member.Header().Get(contracts.DispatchAsOfAbsentHeader); member.Code != http.StatusOK || absent != "" {
		t.Fatalf("member's read: status=%d absent=%q body=%s, want the readable items with nothing absent", member.Code, absent, member.Body)
	}
	listed := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, member)
	kinds := map[string]bool{}
	for _, item := range listed.Items {
		kinds[item.Kind] = true
	}
	if listed.Total != 3 || len(listed.Items) != 3 ||
		!kinds[model.SessionAnswerKindAnswer] || !kinds[model.SessionAnswerKindComment] || !kinds[model.SessionAnswerKindMessage] {
		t.Fatalf("member's read: %s, want the answer, the comment and the message", member.Body)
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
	for _, login := range []string{"alice", "bob"} {
		testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
	}
	apitest.SeedExec(t, f.Database, "record the session that reads its answers", `insert into agent_sessions (id) values ($1)`, apitest.AnswersSession)
	apitest.SeedExec(t, f.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	comment := apitest.SeedConversationFileComment(t, f.Database)
	apitest.SeedExec(t, f.Database, "a comment on one session's file, delivered to another session", `
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'comment.created', author, to_jsonb(c), true, now(), array[$2::text]
		from comments c where id = $1`, comment, contracts.LegacyAgentSubject(apitest.AnswersSession))
	f.PublishedRecipient(t, "comment.created", comment, apitest.AnswersSession)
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
	requireListed("once the later project is private", "bob", 1)
	apitest.SeedExec(t, f.Database, "place the file's session in the later project",
		`insert into session_projects (session_id, project_key) values ($1, 'LATER')`, apitest.ConversationSession)
	requireListed("once the file's session works in a later private project", "bob", 0)
	requireListed("once the file's session works in a later private project", "alice", 1)
}

func TestATokenWithoutAPersonFindsAHiddenAgentsAnswersAsThoseOfAnAgentWithoutARecord(t *testing.T) {
	t.Parallel()
	const hidden, unknown = apitest.AnswersSession, apitest.AnswersOther
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ANS", "Public deploys", "The issue's spec.")
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served, Issue: issue.Key}
	apitest.CreateInteractionIssue(t, f.Handler, "LATER", "The hidden agent's project", "The issue's spec.")
	apitest.SeedExec(t, f.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	cursor := f.List(t, unknown, "").Cursor
	comment := f.Comment(t, map[string]any{"body": "The deploy is done."}, "alice")
	apitest.SeedExec(t, f.Database, "the comment, delivered to both agents", `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at, published_destinations)
		select issue_key, 1000, 'comment.created', author, to_jsonb(c), true, now(), array[$2::text, $3::text]
		from comments c where id = $1`, comment, contracts.LegacyAgentSubject(hidden), contracts.LegacyAgentSubject(unknown))
	apitest.SeedExec(t, f.Database, "both agents as that event's recipients", `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select e.id, $2, agent, $3, 1, true, false, e.created_at
		from events e cross join unnest(array[$4::text, $5::text]) agent
		where e.issue_key = $1 and e.seq = 1000`, issue.Key, model.RecipientKindSession, model.RecipientReasonPublished, hidden, unknown)
	rig.Settle(t)
	cut := apitest.DatabaseCut(t, f.Database)
	read := func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.AgentRequest(t, f.Handler, http.MethodGet, path, nil, "agent-token")
	}
	requireListed := func(when, agent string, want int) {
		t.Helper()
		requireComment := func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
			t.Helper()
			if items[0].ID != comment {
				t.Errorf("%s %s lists %+v, want the comment %s", agent, when, items[0], comment)
			}
		}
		checkAnswerAccessReads(t, agent, cursor, read, want, requireComment)
		path := testserver.WithAsOf(t, "/api/v1/agents/"+agent+"/answers", cut)
		past := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, apitest.WantStatus(t, path+" "+when, read(t, path), http.StatusOK))
		if past.Total != want || len(past.Items) != want {
			t.Errorf("%s %s lists %+v of %d, want %d", path, when, past.Items, past.Total, want)
		}
	}
	for _, agent := range []string{hidden, unknown} {
		requireListed("while every project is public", agent, 1)
	}
	makeProjectPrivate(t, f, "LATER")
	apitest.SeedExec(t, f.Database, "place the hidden agent in the private project",
		`insert into session_projects (session_id, project_key) values ($1, 'LATER')`, hidden)
	for _, agent := range []string{hidden, unknown} {
		requireListed("while a project is private", agent, 0)
	}
	apitest.SeedExec(t, f.Database, "put the unknown agent on record", `insert into agent_sessions (id) values ($1)`, unknown)
	requireListed("once the agent is on record", unknown, 1)
}

func TestSessionAnswersKeepProjectlessAskHistoryForPersonalTokens(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	testserver.SeedMember(t, f.Database, f.Deps, "alice", "full", "")
	token := apitest.MintPersonalToken(t, f.Handler, "alice", "conversation-answers", nil).Token
	facts.LetRowsDiffer(t, f.Database.Pool)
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
	f.CatchUpAnswers(t)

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
	f.CatchUpAnswers(t)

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

func TestAProjectThatAReaderGainsEndsItsAnswersCursor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*testing.T, *testserver.AnswersFixture)
		gained bool
	}{
		{"the project is made public", func(t *testing.T, f *testserver.AnswersFixture) {
			apitest.AccessWrite(t, f.Database, "make ANS public", func(tx pgx.Tx) error {
				_, _, err := access.SetVisibility(t.Context(), tx, f.Deps.Events, "ANS", model.ProjectPublic, model.BrowserActor("alice"))
				return err
			})
		}, true},
		{"the reader is named", func(t *testing.T, f *testserver.AnswersFixture) {
			testserver.SeedMember(t, f.Database, f.Deps, "bob@example.com", "full", "ANS")
		}, true},
		{"a group that holds the reader is named", func(t *testing.T, f *testserver.AnswersFixture) {
			apitest.AccessWrite(t, f.Database, "name the group crew on ANS's access list", func(tx pgx.Tx) error {
				_, _, err := access.AddPrincipal(t.Context(), tx, f.Deps.Events, "ANS", access.PrincipalGroup, "crew", model.BrowserActor("alice"))
				return err
			})
		}, true},
		{"another person is named", func(t *testing.T, f *testserver.AnswersFixture) {
			testserver.SeedMember(t, f.Database, f.Deps, "carol@example.com", "full", "ANS")
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixture(t)
			comment := commentOfAPrivateProject(t, f)
			full := func(what string, want ...string) string {
				t.Helper()
				list := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, answersReadBy(t, f, "bob@example.com", ""))
				var got []string
				for _, item := range list.Items {
					got = append(got, item.ID)
				}
				if !slices.Equal(got, want) || list.Cursor == "" {
					t.Fatalf("bob's full read %s lists %v with cursor %q, want %v and a cursor", what, got, list.Cursor, want)
				}
				return list.Cursor
			}
			requireQuiet := func(what, cursor string) {
				t.Helper()
				read := answersReadBy(t, f, "bob@example.com", "?after="+url.QueryEscape(cursor))
				if read.Code != http.StatusOK {
					t.Fatalf("bob's after read %s: status=%d body=%s", what, read.Code, read.Body.String())
				}
				if change := apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, read); len(change.Changed) != 0 || len(change.Removed) != 0 {
					t.Fatalf("bob's after read %s names %+v changed and %+v removed, want nothing", what, change.Changed, change.Removed)
				}
			}

			cursor := full("of a private project's session")
			row.change(t, f)
			if !row.gained {
				requireQuiet("once "+row.name, cursor)
				return
			}
			requireAnswersRefusal(t, "bob's after read once "+row.name, answersReadBy(t, f, "bob@example.com", "?after="+url.QueryEscape(cursor)),
				http.StatusConflict, "ANSWERS_CURSOR_STALE")
			requireQuiet("from the new cursor", full("once "+row.name, comment))
		})
	}
}

// A project that was public at the cursor gave its reader nothing after it, whatever hid it in
// between: the list at the cursor held what the project held, and an event names each change since.
func TestAProjectPublicAtTheAnswersCursorIsNoGain(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*testing.T, *testserver.AnswersFixture){
		"the reader is named": func(t *testing.T, f *testserver.AnswersFixture) {
			testserver.SeedMember(t, f.Database, f.Deps, "bob@example.com", "full", "ANS")
		},
		"the project is made public again": func(t *testing.T, f *testserver.AnswersFixture) {
			apitest.AccessWrite(t, f.Database, "make ANS public again", func(tx pgx.Tx) error {
				_, _, err := access.SetVisibility(t.Context(), tx, f.Deps.Events, "ANS", model.ProjectPublic, model.BrowserActor("alice"))
				return err
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixture(t)
			read := func(query string) *httptest.ResponseRecorder {
				t.Helper()
				return answersReadBy(t, f, "bob@example.com", query)
			}
			public, comment := commentAfterBobsCursor(t, f, read)
			makeAnswersProjectPrivate(t, f)
			private := requireAnswersChanged(t, "bob's after read while ANS is private", read("?after="+url.QueryEscape(public)))
			change(t, f)
			requireAnswersChanged(t, "bob's after read from the cursor of the public project", read("?after="+url.QueryEscape(public)), comment)
			requireAnswersRefusal(t, "bob's after read from the cursor of the private project", read("?after="+url.QueryEscape(private)),
				http.StatusConflict, "ANSWERS_CURSOR_STALE")
		})
	}
}

// recordAnswersSession has Dispatch know the session. While a project is private, one without a record
// reads like a hidden one.
func recordAnswersSession(t *testing.T, f *testserver.AnswersFixture) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "record the session that reads its answers",
		`insert into agent_sessions (id) values ($1) on conflict do nothing`, apitest.AnswersSession)
	apitest.SeedExec(t, f.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
}

func commentAfterBobsCursor(t *testing.T, f *testserver.AnswersFixture, bobs func(query string) *httptest.ResponseRecorder) (cursor, comment string) {
	t.Helper()
	for _, person := range []string{"alice", "bob@example.com", "carol@example.com"} {
		testserver.SeedMember(t, f.Database, f.Deps, person, "full", "")
	}
	recordAnswersSession(t, f)
	f.Route(t, "session:"+apitest.AnswersSession)
	first := apitest.WantStatus(t, "bob's first full read", bobs(""), http.StatusOK)
	if cursor = apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, first).Cursor; cursor == "" {
		t.Fatal("bob's first full read carries no cursor")
	}
	comment = f.Comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)
	return cursor, comment
}

func requireAnswersChanged(t *testing.T, what string, response *httptest.ResponseRecorder, want ...string) (cursor string) {
	t.Helper()
	change := apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, apitest.WantStatus(t, what, response, http.StatusOK))
	var got []string
	for _, item := range change.Changed {
		got = append(got, item.ID)
	}
	if !slices.Equal(got, want) || len(change.Removed) != 0 {
		t.Fatalf("%s names %v changed and %+v removed, want %v changed alone", what, got, change.Removed, want)
	}
	return change.Cursor
}

func commentOfAPrivateProject(t *testing.T, f *testserver.AnswersFixture) string {
	t.Helper()
	for _, person := range []string{"alice", "bob@example.com", "carol@example.com"} {
		testserver.SeedMember(t, f.Database, f.Deps, person, "full", "")
	}
	recordAnswersSession(t, f)
	apitest.AccessWrite(t, f.Database, "put bob in the group crew", func(tx pgx.Tx) error {
		_, _, err := access.PutGroup(t.Context(), tx, f.Deps.Events, "crew", "alice", []string{"bob@example.com"}, model.BrowserActor("alice"))
		return err
	})
	f.Route(t, "session:"+apitest.AnswersSession)
	comment := f.Comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	f.PublishOutbox(t)
	makeAnswersProjectPrivate(t, f)
	f.CatchUpAnswers(t)
	return comment
}

func answersReadBy(t *testing.T, f *testserver.AnswersFixture, login, query string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+apitest.AnswersSession+"/answers"+query, nil, login)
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
				full := apitest.DecodeBody[conversations.SessionAnswersV2ForTest](t, response)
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
