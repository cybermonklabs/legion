package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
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
			checkAnswerAccessReads(t, answersSession, cursor, read, reader.want, func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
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
	token := mintPersonalToken(t, f.handler, "alice", "answers-reader", nil).Token
	cursor := f.list(t, answersSession, "").Cursor
	const words = "Review the transfer with me."
	message := f.write(t, http.MethodPost, "/api/v1/agents/"+answersSession+"/messages",
		map[string]any{"body": words, "delivery": "btw"}, "alice")
	f.publishOutbox(t)
	makeAnswersProjectPrivate(t, f)
	checkAnswerAccessReads(t, answersSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
		return bearerTokenRequest(t, f.handler, http.MethodGet, path, token, nil)
	}, 1, func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
		if item := items[0]; item.ID != message || item.Text != words || item.Owner != nil {
			t.Errorf("read %+v, want the direct message %s without a project owner", item, message)
		}
	})
}

func TestSessionAnswersAtACutListOnlyWhatTheReaderMayRead(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	issue := createInteractionIssue(t, rig.handler, "ANS", "Private publication", "The issue's spec.")
	f := &answersFixture{handler: rig.handler, database: rig.database, deps: rig.deps, served: rig.served, issue: issue.Key}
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

	target := withAsOf(t, "/api/v1/agents/"+answersSession+"/answers", cut)
	member := dispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice")
	if absent := member.Header().Get(contracts.DispatchAsOfAbsentHeader); member.Code != http.StatusOK || absent != "" {
		t.Fatalf("member's read: status=%d absent=%q body=%s, want the readable items with nothing absent", member.Code, absent, member.Body)
	}
	listed := decodeBody[displaymodel.SessionAnswersResponse](t, member)
	kinds := map[string]bool{}
	for _, item := range listed.Items {
		kinds[item.Kind] = true
	}
	if listed.Total != 3 || len(listed.Items) != 3 ||
		!kinds[model.SessionAnswerKindAnswer] || !kinds[model.SessionAnswerKindComment] || !kinds[model.SessionAnswerKindMessage] {
		t.Fatalf("member's read: %s, want the answer, the comment and the message", member.Body)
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
	token := mintPersonalToken(t, f.handler, "alice", "conversation-answers", nil).Token
	comment := seedConversationFileComment(t, f.database)
	makeAnswersProjectPrivate(t, f)
	cursor := f.list(t, conversationSession, "").Cursor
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
	f.catchUpAnswers(t)

	checkAnswerAccessReads(t, conversationSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
		return bearerTokenRequest(t, f.handler, http.MethodGet, path, token, nil)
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
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	token := mintPersonalToken(t, f.handler, "alice", "conversation-comments", nil).Token
	makeAnswersProjectPrivate(t, f)
	comment := seedConversationFileComment(t, f.database)
	cursor := f.list(t, conversationSession, "").Cursor
	seedExec(t, f.database, "a delivered standalone comment on the conversation file", `
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'comment.created', author, to_jsonb(c), true, now(), array[$2::text]
		from comments c where id = $1`, comment, contracts.LegacyAgentSubject(conversationSession))
	f.catchUpAnswers(t)

	requireComment := func(t *testing.T, items []displaymodel.SessionAnswerWithTrees) {
		t.Helper()
		if item := items[0]; item.ID != comment || item.Ask != nil || item.Text != "Zebraquill wording here." {
			t.Errorf("read %+v, want the conversation file's standalone comment %s", item, comment)
		}
	}
	checkAnswerAccessReads(t, conversationSession, cursor, func(t *testing.T, path string) *httptest.ResponseRecorder {
		return bearerTokenRequest(t, f.handler, http.MethodGet, path, token, nil)
	}, 1, requireComment)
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

// The answers cursor carries the time of a session's pending intent only to a reader who may read
// its post (sessionanswers.PositionAt): with the session's comment on a now private project
// published and passed by the catch-up pass, a pending intent of that comment leaves a
// nonmember's cursor, from the full read and from the changes read alike, at the position it
// read before the intent, and gives the member the intent's created_at as its Unsettled.
func TestTheAnswersCursorCarriesAPendingIntentOnlyToAReaderOfItsPost(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	seedMember(t, f.database, f.deps, "alice", "full", "")
	seedMember(t, f.database, f.deps, "bob", "full", "")
	f.route(t, "session:"+answersSession)
	comment := f.comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	f.publishOutbox(t)
	makeAnswersProjectPrivate(t, f)
	f.publishOutbox(t)
	f.catchUpAnswers(t)
	full := "/api/v1/agents/" + answersSession + "/answers"
	position := func(t *testing.T, login, path string, changes bool) sessionanswers.Position {
		t.Helper()
		response := dispatchRequest(t, f.handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s reads %s: status=%d body=%s", login, path, response.Code, response.Body.String())
		}
		var cursor string
		if changes {
			cursor = decodeBody[displaymodel.SessionAnswersChanges](t, response).Cursor
		} else {
			cursor = decodeBody[displaymodel.SessionAnswersResponse](t, response).Cursor
		}
		parsed, err := sessionanswers.ParseCursor(cursor)
		if err != nil {
			t.Fatalf("%s reads %s with cursor %q: %v", login, path, cursor, err)
		}
		return parsed
	}
	before := position(t, "bob", full, false)
	if !before.Unsettled.IsZero() {
		t.Fatalf("the nonmember's cursor before the intent is %q, want no Unsettled, or the reads below prove nothing", before.Cursor())
	}
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if _, err := f.database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, created_at,
		                              next_attempt_at)
		values ('comment', $1::uuid, 'session:' || $2, 1, $2, 'mention', 'steer', gen_random_uuid()::text, $3,
		        now() + interval '1 hour')
	`, comment, answersSession, at); err != nil {
		t.Fatalf("write the pending intent, which the fixture's relay leaves for an hour: %v", err)
	}
	withIntent := before
	withIntent.Unsettled = at
	changes := full + "?after=" + url.QueryEscape(before.Cursor())
	for _, read := range []struct {
		login, path string
		changes     bool
		want        sessionanswers.Position
	}{
		{"bob", full, false, before},
		{"bob", changes, true, before},
		{"alice", full, false, withIntent},
		{"alice", changes, true, withIntent},
	} {
		if got := position(t, read.login, read.path, read.changes); got.Cursor() != read.want.Cursor() {
			t.Errorf("%s reads %s with cursor %q, want %q", read.login, read.path, got.Cursor(), read.want.Cursor())
		}
	}
	var pending bool
	if err := f.database.Pool.QueryRow(t.Context(), `
		select settled_at is null from delivery_intents where post_id = $1::uuid and target = 'session:' || $2
	`, comment, answersSession).Scan(&pending); err != nil || !pending {
		t.Fatalf("the intent is pending=%t after the reads (%v), want pending, or the reads above prove nothing", pending, err)
	}
}
