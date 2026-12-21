package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestSessionAnswersKeepPrivateProjectRowsFromNonmembers(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	seedMember(t, f.database, f.deps, "bob", "full", "")
	f.route(t, "session:"+answersSession)
	issueAsk := f.ask(t, answersSession, "Which database backs the private queue?")
	doc := createProjectDocument(t, f.handler, "ANS", "Private handbook", "# Handbook\n")
	docAsk := f.write(t, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/asks", map[string]any{
		"question": "Is the private handbook current?",
	}, answersSession)
	declined := f.ask(t, answersSession, "Should the private queue move?")
	cursor := f.list(t, answersSession, "").Cursor
	f.answer(t, issueAsk, []string{"Postgres"}, "Postgres", nil)
	f.answer(t, docAsk, nil, "Yes", nil)
	f.decline(t, declined, new("Keep the queue here."))
	comment := f.comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	message := f.message(t, map[string]any{"body": "The private queue needs a vacuum."}, "alice")
	f.publishOutbox(t)
	makeAnswersProjectPrivate(t, f)

	for _, reader := range []struct {
		login string
		want  int
	}{{"alice", 5}, {"bob", 0}} {
		t.Run(reader.login, func(t *testing.T) {
			read := func(t *testing.T, path string) *httptest.ResponseRecorder {
				t.Helper()
				return dispatchRequest(t, f.handler, http.MethodGet, path, nil, reader.login)
			}
			checkAnswerAccessReads(t, answersSession, cursor, read, reader.want, func(t *testing.T, items []model.SessionAnswer) {
				got := make(map[string]bool)
				for _, item := range items {
					got[item.ID] = true
					switch item.ID {
					case issueAsk:
						f.issuePlace(t, item, "ask")
						if item.Ask == nil || item.Ask.Question != "Which database backs the private queue?" {
							t.Errorf("issue ask lost its question: %+v", item.Ask)
						}
					case docAsk:
						if item.Owner == nil || item.Owner.Document == nil || item.Owner.Document.Project != "ANS" ||
							item.Ask == nil || item.Ask.Question != "Is the private handbook current?" {
							t.Errorf("document ask lost its project or question: %+v", item)
						}
					case declined:
						f.issuePlace(t, item, "ask")
						if item.Kind != model.SessionAnswerKindDeclined || item.Text != "Keep the queue here." {
							t.Errorf("decline lost its kind or note: %+v", item)
						}
					case comment:
						f.issuePlace(t, item, "comment")
						if item.Text != "The private queue needs an index." {
							t.Errorf("comment lost its text: %+v", item)
						}
					case message:
						f.issuePlace(t, item, "message")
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

func TestSessionAnswersHoldDirectMessagesToTheirConversation(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	seedMember(t, f.database, f.deps, "bob", "full", "")
	cursor := f.list(t, answersSession, "").Cursor
	const words = "Review the transfer with me."
	message := f.write(t, http.MethodPost, "/api/v1/agents/"+answersSession+"/messages",
		map[string]any{"body": words, "delivery": "btw"}, "alice")
	f.publishOutbox(t)
	makeAnswersProjectPrivate(t, f)
	seedAnswersSessionAccess(t, f, answersSession)

	t.Run("project member", func(t *testing.T) {
		checkAnswerAccessReads(t, answersSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, f.handler, http.MethodGet, path, nil, "alice")
		}, 1, func(t *testing.T, items []model.SessionAnswer) {
			if item := items[0]; item.ID != message || item.Text != words || item.Owner != nil {
				t.Errorf("read %+v, want the direct message %s without a project owner", item, message)
			}
		})
	})
	t.Run("nonmember", func(t *testing.T) {
		checkAnswerAccessReads(t, answersSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, f.handler, http.MethodGet, path, nil, "bob")
		}, 0, nil)
	})
}

func seedAnswersSessionAccess(t *testing.T, f *answersFixture, session string) {
	t.Helper()
	seedExec(t, f.database, "session project", `insert into session_projects (session_id, project_key) values ($1, 'ANS')`, session)
	seedExec(t, f.database, "session owner", `insert into session_owners (session_id, login) values ($1, 'alice') on conflict do nothing`, session)
	seedExec(t, f.database, "session project backfill mark", `insert into session_projects_filled default values`)
}

func TestSessionAnswersAtACutIgnoreUnreadablePendingPublication(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	issue := createInteractionIssue(t, rig.handler, "ANS", "Private publication", "The issue's spec.")
	f := &answersFixture{handler: rig.handler, database: rig.database, deps: rig.deps, issue: issue.Key}
	seedMember(t, f.database, f.deps, "bob", "full", "")
	f.route(t, "session:"+answersSession)
	ask := f.ask(t, answersSession, "Which database backs the private queue?")
	f.answer(t, ask, []string{"Postgres"}, "Postgres", nil)
	f.comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	f.message(t, map[string]any{"body": "The private queue needs a vacuum."}, "alice")
	makeAnswersProjectPrivate(t, f)
	rig.settle(t)
	cut := databaseCut(t, f.database)
	f.publishOutbox(t)

	target := withAsOf(t, "/api/v1/agents/"+answersSession+"/answers", cut)
	member := dispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice")
	if absent := member.Header().Get(contracts.DispatchAsOfAbsentHeader); member.Code != http.StatusOK ||
		absent != "/items,/total" {
		t.Fatalf("member's read: status=%d absent=%q body=%s, want publication unknown", member.Code, absent, member.Body)
	}
	for _, at := range []asof.Cut{cut, databaseCut(t, f.database)} {
		nonmember := dispatchRequest(t, f.handler, http.MethodGet, withAsOf(t, "/api/v1/agents/"+answersSession+"/answers", at), nil, "bob")
		if absent := nonmember.Header().Get(contracts.DispatchAsOfAbsentHeader); nonmember.Code != http.StatusOK || absent != "" {
			t.Fatalf("nonmember at %s: status=%d absent=%q body=%s, want an empty list", at, nonmember.Code, absent, nonmember.Body)
		}
		list := decodeBody[model.SessionAnswersResponse](t, nonmember)
		if list.Items == nil || len(list.Items) != 0 || list.Total != 0 {
			t.Fatalf("nonmember at %s: %s, want an empty list", at, nonmember.Body)
		}
	}
}

func TestSessionAnswersUseTheConversationFilesOwnerRule(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	createInteractionIssue(t, rig.handler, "ANS", "Session answers", "The issue's spec.")
	f := &answersFixture{handler: rig.handler, database: rig.database, deps: rig.deps}
	seedMember(t, f.database, f.deps, "bob", "full", "")
	seedConversationFileComment(t, f.database)
	cursor := f.list(t, conversationSession, "").Cursor
	var askID string
	if err := f.database.Pool.QueryRow(t.Context(), `
		with written as (
			insert into asks (artifact_id, author, question, state, answer)
			select id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Where is the spare key?',
				'answered', jsonb_build_object('user', 'alice', 'text', 'In the shed.', 'at', now())
			from artifacts where session_id = $1 returning *
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'ask.answered', '{"kind":"user","id":"alice"}', to_jsonb(written), true, now(), array[$2::text]
		from written returning payload->>'id'`, conversationSession, contracts.LegacyAgentSubject(conversationSession)).Scan(&askID); err != nil {
		t.Fatalf("store an answered ask on the conversation file: %v", err)
	}

	requireAnswer := func(t *testing.T, items []model.SessionAnswer) {
		t.Helper()
		if item := items[0]; item.ID != askID || item.Ask == nil || item.Ask.Question != "Where is the spare key?" {
			t.Errorf("read %+v, want the conversation file's answer %s", item, askID)
		}
	}
	readAsBob := func(t *testing.T, path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
	}
	t.Run("full member with no private projects", func(t *testing.T) {
		checkAnswerAccessReads(t, conversationSession, cursor, readAsBob, 1, requireAnswer)
	})
	makeAnswersProjectPrivate(t, f)

	caller := newBrokerCaller(t)
	const token = "a-token-for-the-answers-conversation-session"
	answer := liveNamedToken(caller.jkt)
	answer.Person, answer.Session = "alice", conversationSession
	rig.broker.Says(token, answer)
	t.Run("conversation session", func(t *testing.T) {
		checkAnswerAccessReads(t, conversationSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, path, token, nil))
			return response
		}, 1, requireAnswer)
	})
	t.Run("unrelated member with a private project", func(t *testing.T) {
		checkAnswerAccessReads(t, conversationSession, cursor, readAsBob, 0, nil)
	})
	seedAnswersSessionAccess(t, f, conversationSession)
	t.Run("project member with session access", func(t *testing.T) {
		checkAnswerAccessReads(t, conversationSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		}, 1, requireAnswer)
	})
}

func makeAnswersProjectPrivate(t *testing.T, f *answersFixture) {
	t.Helper()
	accessWrite(t, f.database, "make ANS private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, f.deps.Events, "ANS", "alice", model.BrowserActor("alice")); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, f.deps.Events, "ANS", model.ProjectPrivate, model.BrowserActor("alice"))
		return err
	})
}

func checkAnswerAccessReads(t *testing.T, session, cursor string, read func(*testing.T, string) *httptest.ResponseRecorder, want int, check func(*testing.T, []model.SessionAnswer)) {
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
			var items []model.SessionAnswer
			switch kind {
			case "v1 full":
				full := decodeBody[model.SessionAnswersResponse](t, response)
				items = full.Items
				if full.Total != want {
					t.Errorf("total=%d, want %d", full.Total, want)
				}
			case "v1 changes":
				changes := decodeBody[model.SessionAnswersChanges](t, response)
				items = changes.Changed
				if changes.Removed == nil || len(changes.Removed) != 0 {
					t.Errorf("removed=%+v, want []", changes.Removed)
				}
			case "v2 full":
				full := decodeBody[sessionAnswersV2](t, response)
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
