//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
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
	direct := f.Write(t, http.MethodPost, "/api/v1/agents/"+apitest.AnswersSession+"/messages",
		map[string]any{"body": "Which queue is next?", "delivery": "btw"}, "alice")
	f.PublishOutbox(t)
	makeAnswersProjectPrivate(t, f)

	const inTheProject, ofNobody, nowhere = "a session placed in the project", "a session placed nowhere and tied to nobody", "a session placed nowhere"
	for _, reader := range []struct {
		login, session string
		want           int
	}{
		{"alice", inTheProject, 6},
		{"bob", inTheProject, 0},
		{"alice", ofNobody, 0},
		{"bob", ofNobody, 0},
		{"alice", nowhere, 6},
		{"bob", nowhere, 1},
	} {
		t.Run(reader.login+" of "+reader.session, func(t *testing.T) {
			switch reader.session {
			case ofNobody:
				placeAnswersSessionNowhere(t, f)
			case nowhere:
				placeAnswersSessionNowhere(t, f)
				tieAnswersSession(t, f)
			}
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
						f.IssuePlace(t, item, "comment")
						if item.Text != "The private queue needs a vacuum." {
							t.Errorf("message lost its text: %+v", item)
						}
					}
				}
				ids := []string{direct}
				if reader.login == "alice" {
					ids = []string{issueAsk, docAsk, declined, comment, message, direct}
				}
				for _, id := range ids {
					if !got[id] {
						t.Errorf("%s did not get item %s", reader.login, id)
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

// TestARequestReadsAnAgentsAnswersByItsPlace serves both answers routes from handlers that work in the request's role, which
// may not read where the session worked. Each read names max_chars, so it asks for no cursor: the server reads that on a
// pool that a request has none of.
func TestARequestReadsAnAgentsAnswersByItsPlace(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	for _, login := range []string{"alice", "bob"} {
		testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
	}
	f.Write(t, http.MethodPost, "/api/v1/agents/"+apitest.AnswersSession+"/messages",
		map[string]any{"body": "Review the private transfer.", "delivery": "btw"}, "alice")
	f.PublishOutbox(t)
	makeAnswersProjectPrivate(t, f)
	apitest.SeedExec(t, f.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, f.Database, "place the session in ANS",
		`insert into session_projects (session_id, project_key) values ($1, 'ANS') on conflict do nothing`, apitest.AnswersSession)
	const route = "/agents/{session_id}/answers"
	handler := testserver.RoutesOnRequests(t, f.Database, f.Served, "GET /api/v1"+route, "GET /api/v2"+route)
	for login, want := range map[string]int{"alice": 1, "bob": 0} {
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, prefix+"/agents/"+apitest.AnswersSession+"/answers?max_chars=100000", nil, login)
			apitest.RequireTaken(t, login+" reads the answers of "+prefix, answer, http.StatusOK)
			read := apitest.DecodeBody[struct {
				Total int              `json:"total"`
				Items []map[string]any `json:"items"`
			}](t, answer)
			if read.Total != want || len(read.Items) != want {
				t.Errorf("%s reads %s from %s, want %d items", login, answer.Body, prefix, want)
			}
		}
	}
}

func TestASessionOfAPrivateProjectListsItsPublicItemsToNoNonmember(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	for _, login := range []string{"alice", "bob"} {
		testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
	}
	f.Route(t, "session:"+apitest.AnswersSession)
	cursor := f.List(t, apitest.AnswersSession, "").Cursor
	f.Comment(t, map[string]any{"body": "The public queue needs an index."}, "alice")
	f.PublishOutbox(t)
	read := func(login string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, login)
		}
	}
	apitest.CreateInteractionIssue(t, f.Handler, "HID", "A project of its own", "The issue's spec.")
	apitest.SeedExec(t, f.Database, "record the session", `insert into agent_sessions (id) values ($1) on conflict do nothing`, apitest.AnswersSession)
	makeProjectPrivate(t, f, "HID")
	for _, login := range []string{"alice", "bob"} {
		t.Run("before the session is placed "+login, func(t *testing.T) {
			checkAnswerAccessReads(t, apitest.AnswersSession, cursor, read(login), 1, nil)
		})
	}
	apitest.SeedExec(t, f.Database, "place the session in the private project",
		`insert into session_projects (session_id, project_key) values ($1, 'HID')`, apitest.AnswersSession)
	for login, want := range map[string]int{"alice": 1, "bob": 0} {
		t.Run("once it is placed "+login, func(t *testing.T) {
			checkAnswerAccessReads(t, apitest.AnswersSession, cursor, read(login), want, nil)
		})
		viewer, err := api.ServerViewerOfForTest(f.Served, t.Context(), model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true})
		if err != nil {
			t.Fatalf("resolve the viewer of %s: %v", login, err)
		}
		t.Run("the list itself judges the session "+login, func(t *testing.T) {
			items, err := sessionanswers.List(t.Context(), f.Database.Pool, viewer, apitest.AnswersSession, time.Now().Add(-time.Hour), false, false)
			if err != nil || len(items) != want {
				t.Fatalf("the list gives %s %d items (%v), want %d: %+v", login, len(items), err, want, items)
			}
		})
		t.Run("the changes themselves judge the session "+login, func(t *testing.T) {
			after, err := sessionanswers.ParseCursor(cursor)
			if err != nil {
				t.Fatalf("parse the cursor %q: %v", cursor, err)
			}
			newest, _ := f.NewestEvent(t)
			change, err := sessionanswers.Changes(t.Context(), f.Database.Pool, viewer, apitest.AnswersSession, false, after, newest, time.Now().Add(-conversations.SessionAnswersOldestForTest), false, false)
			if err != nil || len(change.Changed) != want {
				t.Fatalf("the changes give %s %d items (%v), want %d: %+v", login, len(change.Changed), err, want, change.Changed)
			}
		})
	}
}

func TestSessionAnswersAtACutListOnlyWhatTheReaderMayRead(t *testing.T) {
	t.Parallel()
	const direct = "Which queue is next?"
	all := []string{"Postgres", "The private queue needs a vacuum.", "The private queue needs an index.", direct}
	for name, session := range map[string]struct {
		recordedAtCommit  bool
		unsent, outsiders []string
	}{
		"a session placed in the project": {recordedAtCommit: true, unsent: all, outsiders: []string{}},
		"a session placed nowhere":        {recordedAtCommit: true, unsent: all, outsiders: []string{direct}},
		"recipients recorded at the send": {unsent: []string{direct}, outsiders: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTracedAsOfRig(t, testserver.TestServerOptions{RecipientsByLookup: !session.recordedAtCommit})
			issue := apitest.CreateInteractionIssue(t, rig.Handler, "ANS", "Private publication", "The issue's spec.")
			f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served, Issue: issue.Key}
			testserver.SeedMember(t, f.Database, f.Deps, "bob", "full", "")
			f.Route(t, "session:"+apitest.AnswersSession)
			ask := f.Ask(t, apitest.AnswersSession, "Which database backs the private queue?")
			f.Answer(t, ask, []string{"Postgres"}, "Postgres", nil)
			f.Comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
			f.Message(t, map[string]any{"body": "The private queue needs a vacuum."}, "alice")
			f.Write(t, http.MethodPost, "/api/v1/agents/"+apitest.AnswersSession+"/messages",
				map[string]any{"body": direct, "delivery": "btw"}, "alice")
			rig.Settle(t)
			whilePublic := apitest.DatabaseCut(t, f.Database)
			makeAnswersProjectPrivate(t, f)
			if len(session.outsiders) != 0 {
				placeAnswersSessionNowhere(t, f)
				tieAnswersSession(t, f)
			}
			rig.Settle(t)
			unsent := apitest.DatabaseCut(t, f.Database)
			f.PublishOutboxItself(t)
			sent := apitest.DatabaseCut(t, f.Database)

			for _, version := range []string{"v1", "v2"} {
				requireTexts := func(when, login string, at asof.Cut, want []string) {
					t.Helper()
					target := testserver.WithAsOf(t, "/api/"+version+"/agents/"+apitest.AnswersSession+"/answers", at)
					answer := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login)
					if absent := answer.Header().Get(contracts.DispatchAsOfAbsentHeader); answer.Code != http.StatusOK || absent != "" {
						t.Fatalf("%s's %s read %s: status=%d absent=%q body=%s, want a list with nothing absent", login, version, when, answer.Code, absent, answer.Body)
					}
					list := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, answer)
					texts := []string{}
					for _, item := range list.Items {
						texts = append(texts, item.Text)
					}
					slices.Sort(texts)
					if list.Items == nil || list.Total != len(list.Items) || !slices.Equal(texts, want) {
						t.Errorf("%s's %s read %s lists %q of %d, want %q", login, version, when, texts, list.Total, want)
					}
				}
				for when, at := range map[string]asof.Cut{"while the project was public": whilePublic, "before the events were sent": unsent} {
					requireTexts(when, "alice", at, session.unsent)
					requireTexts(when, "bob", at, session.outsiders)
				}
				requireTexts("after the events were sent", "alice", sent, all)
				requireTexts("after the events were sent", "bob", sent, session.outsiders)
			}
		})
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
		with written as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select artifact_id, 1, 'comment.created', author, to_jsonb(c), true
			from comments c where id = $1
			returning id
		)
		insert into event_delivery_state (id, published_at, published_destinations) select id, now(), array[$2::text] from written`, comment, contracts.LegacyAgentSubject(apitest.AnswersSession))
	f.PublishedRecipient(t, "comment.created", comment, apitest.AnswersSession)
	rig.Settle(t)
	cut := apitest.DatabaseCut(t, f.Database)
	requireListed := func(when, login string, want int) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			target := testserver.WithAsOf(t, "/api/"+version+"/agents/"+apitest.AnswersSession+"/answers", cut)
			answer := apitest.WantStatus(t, login+" "+when, apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login), http.StatusOK)
			if list := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, answer); len(list.Items) != want || list.Total != want {
				t.Errorf("%s reads %s of %s %s, want %d items", login, answer.Body, version, when, want)
			}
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
		with written as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select issue_key, 1000, 'comment.created', author, to_jsonb(c), true
			from comments c where id = $1
			returning id
		)
		insert into event_delivery_state (id, published_at, published_destinations) select id, now(), array[$2::text, $3::text] from written`, comment, contracts.LegacyAgentSubject(hidden), contracts.LegacyAgentSubject(unknown))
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
		), written as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select artifact_id, seq, kind, '{"kind":"user","id":"alice"}', payload, true
			from (
				select artifact_id, 1 as seq, 'ask.answered' as kind, to_jsonb(first_ask) as payload from first_ask
				union all
				select artifact_id, 2, 'ask.resolved', to_jsonb(declined_ask) from declined_ask
				union all
				select artifact_id, 3, 'comment.created', to_jsonb(reply) from reply
			) written
			returning id, created_at
		), delivered as (
			insert into event_delivery_state (id, published_at, published_destinations) select id, now(), array[$3::text] from written
		)
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', $2, 'published', 1, true, false, created_at from written`, comment, apitest.ConversationSession, contracts.LegacyAgentSubject(apitest.ConversationSession))
	f.SettleAnswers(t)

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
		with written as (
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select artifact_id, 1, 'comment.created', author, to_jsonb(c), true
			from comments c where id = $1
			returning id, created_at
		), delivered as (
			insert into event_delivery_state (id, published_at, published_destinations) select id, now(), array[$2::text] from written
		)
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', $3, 'published', 1, true, false, created_at from written`, comment, contracts.LegacyAgentSubject(apitest.ConversationSession), apitest.ConversationSession)
	f.SettleAnswers(t)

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
			apitest.RequireRefused(t, answersReadBy(t, f, "bob@example.com", "?after="+url.QueryEscape(cursor)), http.StatusConflict, "ANSWERS_CURSOR_STALE")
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
			apitest.RequireRefused(t, read("?after="+url.QueryEscape(private)), http.StatusConflict, "ANSWERS_CURSOR_STALE")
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
	f.SettleAnswers(t)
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
	f.SettleAnswers(t)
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

func placeAnswersSessionNowhere(t *testing.T, f *testserver.AnswersFixture) {
	t.Helper()
	for _, forget := range []string{
		`delete from session_projects where session_id = $1`,
		`delete from session_reached_projects where session_id = $1`,
		`delete from agent_sessions where id = $1`,
	} {
		apitest.SeedExec(t, f.Database, "place the session nowhere", forget, apitest.AnswersSession)
	}
}

func tieAnswersSession(t *testing.T, f *testserver.AnswersFixture) {
	t.Helper()
	if _, err := access.TieSession(t.Context(), f.Database.Pool, apitest.AnswersSession, "bob", access.ProofHeld); err != nil {
		t.Fatal(err)
	}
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
