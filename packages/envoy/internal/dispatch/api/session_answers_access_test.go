package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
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
	appendProjectlessEvent(t, f)
	cursors := map[string]string{}
	for _, login := range []string{"alice", "bob"} {
		cursors[login] = answersCursor(t, answersSession, browserReads(f, login))
	}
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
			checkAnswerAccessReads(t, answersSession, cursors[reader.login], browserReads(f, reader.login), reader.want, func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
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

func TestSessionAnswersKeepDirectMessageHistoryForPersonalTokens(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	read := tokenReads(f, mintPersonalToken(t, f.handler, "alice", "answers-reader", nil).Token)
	awaitBackgroundWrites(t, f.served)
	// The cursor names the newest event, and a reader who may no longer see that one reads the whole list again.
	createInteractionIssue(t, f.handler, "OPEN", "Read by every member", "The issue's spec.")
	awaitBackgroundWrites(t, f.served)
	cursor := answersCursor(t, answersSession, read)
	const words = "Review the transfer with me."
	message := f.write(t, http.MethodPost, "/api/v1/agents/"+answersSession+"/messages",
		map[string]any{"body": words, "delivery": "btw"}, "alice")
	f.publishOutbox(t)
	makeAnswersProjectPrivate(t, f)
	checkAnswerAccessReads(t, answersSession, cursor, read, 1, func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
		if item := items[0]; item.ID != message || item.Text != words || item.Owner != nil {
			t.Errorf("read %+v, want the direct message %s without a project owner", item, message)
		}
	})
}

func TestSessionAnswersAtACutIgnoreUnreadablePendingPublication(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	issue := createInteractionIssue(t, rig.handler, "ANS", "Private publication", "The issue's spec.")
	f := &answersFixture{handler: rig.handler, database: rig.database, deps: rig.deps, served: rig.served, issue: issue.Key}
	f.receiver = func(_ context.Context, session string) (model.Actor, error) {
		if session != answersSession {
			return model.Actor{Kind: "session", ID: session}, nil
		}
		return access.RecipientActor(session, "alice", []string{"ANS"}, false, ""), nil
	}
	seedMember(t, f.database, f.deps, "bob", "full", "")
	f.route(t, "session:"+answersSession)
	ask := f.ask(t, answersSession, "Which database backs the private queue?")
	f.answer(t, ask, []string{"Postgres"}, "Postgres", nil)
	f.comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	f.message(t, map[string]any{"body": "The private queue needs a vacuum."}, "alice")
	makeAnswersProjectPrivate(t, f)
	rig.settle(t)
	cut := databaseCut(t, f.database)
	f.publishOutboxItself(t)
	if topics := f.destinations(t, "ask.answered", ask); !slices.Contains(topics, contracts.LegacyAgentSubject(answersSession)) {
		t.Fatalf("the outbox recorded the answer on %v, want the receiving session's topic", topics)
	}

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
		list := decodeBody[displaymodel.SessionAnswersResponse](t, nonmember)
		if list.Items == nil || len(list.Items) != 0 || list.Total != 0 {
			t.Fatalf("nonmember at %s: %s, want an empty list", at, nonmember.Body)
		}
	}
}

func TestSessionAnswersKeepProjectlessAskHistoryForPersonalTokens(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	read := tokenReads(f, mintPersonalToken(t, f.handler, "alice", "conversation-answers", nil).Token)
	comment := seedConversationFileComment(t, f.database)
	makeAnswersProjectPrivate(t, f)
	cursor := answersCursor(t, conversationSession, read)
	seedExec(t, f.database, "delivered history of two legacy conversation-file asks", `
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
		) written`, comment, conversationSession, contracts.LegacyAgentSubject(conversationSession))

	checkAnswerAccessReads(t, conversationSession, cursor, read, 3, func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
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
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	read := tokenReads(f, mintPersonalToken(t, f.handler, "alice", "conversation-comments", nil).Token)
	makeAnswersProjectPrivate(t, f)
	comment := seedConversationFileComment(t, f.database)
	cursor := answersCursor(t, conversationSession, read)
	seedExec(t, f.database, "a delivered standalone comment on the conversation file", `
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'comment.created', author, to_jsonb(c), true, now(), array[$2::text]
		from comments c where id = $1`, comment, contracts.LegacyAgentSubject(conversationSession))

	requireComment := func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
		t.Helper()
		if item := items[0]; item.ID != comment || item.Ask != nil || item.Text != "Zebraquill wording here." {
			t.Errorf("read %+v, want the conversation file's standalone comment %s", item, comment)
		}
	}
	checkAnswerAccessReads(t, conversationSession, cursor, read, 1, requireComment)
}

func TestAnAnswersCursorItsReaderCannotSeeIsRefusedAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	seedMember(t, f.database, f.deps, "bob", "full", "")
	alice, bob := browserReads(f, "alice"), browserReads(f, "bob")
	token := tokenReads(f, mintPersonalToken(t, f.handler, "alice", "answers-cursor", nil).Token)
	f.route(t, "session:"+answersSession)
	f.comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	f.publishOutbox(t)
	revoked := answersCursor(t, answersSession, bob)
	makeAnswersProjectPrivate(t, f)
	crossed := answersCursor(t, answersSession, alice)
	newest, _ := f.newestEvent(t)
	missing := sessionanswers.Position{ID: newest + 1_000_000, CreatedAt: time.Now()}.Cursor()
	const after = "/api/v1/agents/" + answersSession + "/answers?after="

	for _, tc := range []struct {
		name, cursor string
		read         func(*testing.T, string) *httptest.ResponseRecorder
	}{
		{"its reader lost the project", revoked, bob},
		{"another credential of the same person took it", crossed, token},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if control := alice(t, after+url.QueryEscape(tc.cursor)); control.Code != http.StatusOK {
				t.Fatalf("control: the project's owner reads after the cursor: status=%d body=%s, want 200", control.Code, control.Body)
			}
			hidden, absent := tc.read(t, after+url.QueryEscape(tc.cursor)), tc.read(t, after+url.QueryEscape(missing))
			requireAnswersRefusal(t, "a cursor whose event the reader cannot see", hidden, http.StatusConflict, "ANSWERS_CURSOR_STALE")
			requireAnswersRefusal(t, "a cursor whose event does not exist", absent, http.StatusConflict, "ANSWERS_CURSOR_STALE")
			if hidden.Body.String() != absent.Body.String() {
				t.Fatalf("a hidden event is refused with %s and a missing one with %s, want the same answer", hidden.Body, absent.Body)
			}
			reread := tc.read(t, after+url.QueryEscape(answersCursor(t, answersSession, tc.read)))
			if reread.Code != http.StatusOK {
				t.Fatalf("after the whole list was read again: status=%d body=%s, want 200", reread.Code, reread.Body)
			}
			if changes := decodeBody[displaymodel.SessionAnswersChanges](t, reread); len(changes.Changed) != 0 || len(changes.Removed) != 0 {
				t.Fatalf("after the whole list was read again: %s, want no change", reread.Body)
			}
		})
	}
}

func TestAnAnswersCursorNamesNoEventItsReaderCannotSee(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	seedMember(t, f.database, f.deps, "bob", "full", "")
	f.route(t, "session:"+answersSession)
	makeAnswersProjectPrivate(t, f)
	createTestProject(t, f.handler, "OPEN")
	var visible sessionanswers.Position
	visible.ID, visible.CreatedAt = f.newestEvent(t)
	comment := f.comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	f.publishOutbox(t)
	hidden := holdCommentPublication(t, f, comment)

	owner, err := sessionanswers.ParseCursor(answersCursor(t, answersSession, browserReads(f, "alice")))
	if err != nil || owner.ID < hidden.ID || !owner.Unsettled.Equal(hidden.CreatedAt) {
		t.Fatalf("control: the project's owner reads the cursor %+v (%v), want one at or after the unsettled comment %+v", owner, err, hidden)
	}
	bob := browserReads(f, "bob")
	cursor := answersCursor(t, answersSession, bob)
	requireAnswersPosition(t, "the outsider's full read", cursor, visible)
	response := bob(t, "/api/v1/agents/"+answersSession+"/answers?after="+url.QueryEscape(cursor))
	if response.Code != http.StatusOK {
		t.Fatalf("the outsider's after read: status=%d body=%s", response.Code, response.Body)
	}
	requireAnswersPosition(t, "the outsider's after read", decodeBody[displaymodel.SessionAnswersChanges](t, response).Cursor, visible)
}

func TestEveryReadersAnswersCursorIsTheNewestEventWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	seedMember(t, f.database, f.deps, "bob", "full", "")
	readers := map[string]func(*testing.T, string) *httptest.ResponseRecorder{
		"alice's browser": browserReads(f, "alice"),
		"bob's browser":   browserReads(f, "bob"),
		"alice's token":   tokenReads(f, mintPersonalToken(t, f.handler, "alice", "answers-parity", nil).Token),
	}
	f.route(t, "session:"+answersSession)
	comment := f.comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.publishOutbox(t)
	awaitBackgroundWrites(t, f.served)
	unsettled := holdCommentPublication(t, f, comment)
	id, createdAt := f.newestEvent(t)
	want := sessionanswers.Position{ID: id, CreatedAt: createdAt, Unsettled: unsettled.CreatedAt}

	for name, read := range readers {
		t.Run(name, func(t *testing.T) {
			cursor := answersCursor(t, answersSession, read)
			requireAnswersPosition(t, "the full read", cursor, want)
			response := read(t, "/api/v1/agents/"+answersSession+"/answers?after="+url.QueryEscape(cursor))
			if response.Code != http.StatusOK {
				t.Fatalf("the after read: status=%d body=%s", response.Code, response.Body)
			}
			requireAnswersPosition(t, "the after read", decodeBody[displaymodel.SessionAnswersChanges](t, response).Cursor, want)
		})
	}
}

func browserReads(f *answersFixture, login string) func(*testing.T, string) *httptest.ResponseRecorder {
	return func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, f.handler, http.MethodGet, path, nil, login)
	}
}

func tokenReads(f *answersFixture, token string) func(*testing.T, string) *httptest.ResponseRecorder {
	return func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		return bearerTokenRequest(t, f.handler, http.MethodGet, path, token, nil)
	}
}

func answersCursor(t *testing.T, session string, read func(*testing.T, string) *httptest.ResponseRecorder) string {
	t.Helper()
	response := read(t, "/api/v1/agents/"+session+"/answers")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s answers for a cursor: status=%d body=%s", session, response.Code, response.Body)
	}
	return decodeBody[displaymodel.SessionAnswersResponse](t, response).Cursor
}

func requireAnswersPosition(t *testing.T, what, cursor string, want sessionanswers.Position) {
	t.Helper()
	got, err := sessionanswers.ParseCursor(cursor)
	if err != nil {
		t.Fatalf("%s carries the cursor %q: %v", what, cursor, err)
	}
	if got.ID != want.ID || !got.CreatedAt.Equal(want.CreatedAt) || !got.Unsettled.Equal(want.Unsettled) {
		t.Fatalf("%s carries the cursor %+v, want %+v", what, got, want)
	}
}

func appendProjectlessEvent(t *testing.T, f *answersFixture) sessionanswers.Position {
	t.Helper()
	awaitBackgroundWrites(t, f.served)
	var event sessionanswers.Position
	if err := f.database.Pool.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify, published_at)
		values (0, 'test.unnamed', '{"kind":"system","id":"test"}', '{}', false, now())
		returning id, created_at
	`).Scan(&event.ID, &event.CreatedAt); err != nil {
		t.Fatalf("append an event of no project: %v", err)
	}
	return event
}

func holdCommentPublication(t *testing.T, f *answersFixture, comment string) sessionanswers.Position {
	t.Helper()
	var event sessionanswers.Position
	if err := f.database.Pool.QueryRow(t.Context(), `
		update events set published_at = null, next_attempt_at = now() + interval '1 hour'
		where type = 'comment.created' and payload->>'id' = $1
		returning id, created_at
	`, comment).Scan(&event.ID, &event.CreatedAt); err != nil {
		t.Fatalf("hold the publication of comment %s: %v", comment, err)
	}
	return event
}

func makeAnswersProjectPrivate(t *testing.T, f *answersFixture) {
	t.Helper()
	accessWrite(t, f.database, "make ANS private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, f.deps.Events, "ANS", "alice", model.BrowserActor("alice")); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, f.deps.Events, "ANS", model.ProjectPrivate, model.BrowserActor("alice"), noWaitRestriction)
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
				full := decodeBody[displaymodel.SessionAnswersResponse](t, response)
				items = full.Items
				if full.Total != want {
					t.Errorf("total=%d, want %d", full.Total, want)
				}
			case "v1 changes":
				changes := decodeBody[displaymodel.SessionAnswersChanges](t, response)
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
