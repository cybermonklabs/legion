package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (f *answersFixture) newestEvent(t *testing.T) (int64, time.Time) {
	t.Helper()
	var id int64
	var createdAt time.Time
	if err := f.database.Pool.QueryRow(context.Background(), `
		select id, created_at from events order by id desc limit 1
	`).Scan(&id, &createdAt); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return id, createdAt
}

func (f *answersFixture) answersRead(t *testing.T, session, query string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/agents/"+session+"/answers"+query, nil, "alice")
}

func (f *answersFixture) changesAfter(t *testing.T, session, cursor string) displaymodel.SessionAnswersChanges {
	t.Helper()
	response := f.answersRead(t, session, "?after="+url.QueryEscape(cursor))
	if response.Code != http.StatusOK {
		t.Fatalf("read %s answers after %s: status=%d body=%s", session, cursor, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.SessionAnswersChanges](t, response)
}

// catchUpAnswers runs the recipients' catch-up pass until its cursor passes every published
// person's event: a pass moves the cursor only below the oldest start of another transaction open
// in the database that can write events, and not at all while it cannot read such a start.
func (f *answersFixture) catchUpAnswers(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the answers catch-up pass to pass every published person's event", func() (struct{}, bool) {
		if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
			t.Fatalf("run the answers catch-up pass: %v", err)
		}
		var passed bool
		if err := f.database.Pool.QueryRow(t.Context(), `
			select not exists (
				select from events e
				where e.actor->>'kind' = 'user' and e.type in `+model.PersonWordsEventTypesSQL+`
				  and e.published_at is not null
				  and not exists (
					select from event_recipients_catch_up k where (k.published_at, k.event_id) >= (e.published_at, e.id)
				  )
			)
		`).Scan(&passed); err != nil {
			t.Fatalf("read whether the catch-up cursor passed every published person's event: %v", err)
		}
		return struct{}{}, passed
	})
}

func requireAnswersRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	if body := decodeBody[errorBody](t, response); body.Code != code {
		t.Fatalf("%s: code %q (%s), want %s", what, body.Code, body.Error, code)
	}
}

func TestAFullReadCarriesACursorAtTheHorizon(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+answersSession)
	f.comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.publishOutbox(t)
	f.catchUpAnswers(t)
	id, createdAt := f.newestEvent(t)

	full := f.list(t, answersSession, "")
	if len(full.Items) != 1 {
		t.Fatalf("the full read lists %d items, want the comment", len(full.Items))
	}
	position, err := sessionanswers.ParseCursor(full.Cursor)
	if err != nil {
		t.Fatalf("the full read's cursor %q does not parse: %v", full.Cursor, err)
	}
	if position.ID != id || !position.CreatedAt.Equal(createdAt) || !position.Unsettled.IsZero() {
		t.Fatalf("the full read's cursor is %+v, want event %d of %s with nothing unsettled", position, id, createdAt)
	}

	quiet := f.changesAfter(t, answersSession, full.Cursor)
	if len(quiet.Changed) != 0 || len(quiet.Removed) != 0 || quiet.Cursor != full.Cursor {
		t.Fatalf("the caught-up session's idle delta is %+v, want no changes and cursor %q", quiet, full.Cursor)
	}
}

func TestALegacyAnswersCursorAnswers409WithWholeListRecovery(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+answersSession)
	f.comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.publishOutbox(t)
	id, createdAt := f.newestEvent(t)
	legacy := fmt.Sprintf("%d.%d", id, createdAt.UnixMicro())

	for _, cursor := range []string{legacy, legacy + "." + fmt.Sprint(createdAt.UnixMicro())} {
		response := f.answersRead(t, answersSession, "?after="+url.QueryEscape(cursor))
		requireAnswersRefusal(t, "legacy cursor "+cursor, response, http.StatusConflict, "ANSWERS_CURSOR_STALE")
		if body := decodeBody[errorBody](t, response); !strings.Contains(body.Error, "read the whole list again, with no after") {
			t.Errorf("the legacy cursor refusal %q gives no whole-list recovery instruction", body.Error)
		}
	}
}

func TestMalformedAnswersCursorsAnswer400(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	for _, cursor := range []string{
		"", "not-a-cursor", "41.x", "01.5", "41.5.0", "9223372036854775808.5",
		"r1:", "r1:41", "r1:41.x", "r1:01.5", "r1:41.5.0", "r1:41.5.6.7", "r1:r1:41.5", "r2:41.5",
		"r1:9223372036854775808.5", "r1:41.9223372036854775808", "r1:41.5.9223372036854775808",
	} {
		requireAnswersRefusal(t, "cursor "+cursor, f.answersRead(t, answersSession, "?after="+url.QueryEscape(cursor)),
			http.StatusBadRequest, "INVALID_QUERY")
	}
}

// A request with no after answers as it did before cursors: a host's read, which names since,
// max_chars and command_outcomes, carries no cursor, and a read that names none of them the same
// items and total with a cursor beside them.
func TestAReadWithNoAfterAnswersAsBefore(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+answersSession)
	f.comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.comment(t, map[string]any{"body": "And a vacuum."}, "alice")
	f.publishOutbox(t)

	since := time.Now().Add(-sessionAnswersWindow).UTC().Format(time.RFC3339)
	host := f.answersRead(t, answersSession, "?since="+url.QueryEscape(since)+"&max_chars=100000&command_outcomes=true")
	if host.Code != http.StatusOK {
		t.Fatalf("a host's read: status=%d body=%s", host.Code, host.Body.String())
	}
	plain := f.answersRead(t, answersSession, "")
	hostAnswer := decodeBody[displaymodel.SessionAnswersResponse](t, host)
	plainAnswer := decodeBody[displaymodel.SessionAnswersResponse](t, plain)
	if hostAnswer.Total != 2 || plainAnswer.Total != 2 || !reflect.DeepEqual(hostAnswer.Items, plainAnswer.Items) {
		t.Fatalf("the host's read lists %+v (total %d), the plain read %+v (total %d), want the two comments in each",
			hostAnswer.Items, hostAnswer.Total, plainAnswer.Items, plainAnswer.Total)
	}
	if hostAnswer.Cursor != "" || plainAnswer.Cursor == "" {
		t.Fatalf("the host's read carries cursor %q and the plain read %q, want none on the host's read and one on the plain read",
			hostAnswer.Cursor, plainAnswer.Cursor)
	}
}

// A read after a cursor answers what a person wrote since it: an answer to the session's ask, then
// an edit of a comment the full read listed, each named changed at its new words as a full read
// renders it, then nothing once nothing more was written.
func TestAnAfterReadAnswersWhatAPersonWroteSinceTheCursor(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+answersSession)
	older := f.comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	f.publishOutbox(t)
	f.catchUpAnswers(t)
	full := f.list(t, answersSession, "")
	if full.Cursor == "" || len(full.Items) != 1 {
		t.Fatalf("the full read lists %+v with cursor %q, want the comment and a cursor", full.Items, full.Cursor)
	}

	requireOnly := func(changes displaymodel.SessionAnswersChanges, kind, id string) {
		t.Helper()
		var listed *displaymodel.SessionAnswerWithTrees
		for _, item := range f.list(t, answersSession, "").Items {
			if item.Kind == kind && item.ID == id {
				listed = &item
			}
		}
		if listed == nil {
			t.Fatalf("the full read does not list %s %s", kind, id)
		}
		if len(changes.Changed) != 1 || !reflect.DeepEqual(changes.Changed[0], *listed) || len(changes.Removed) != 0 {
			t.Fatalf("the after read names %+v changed and %+v removed, want only %s %s as the full read lists it, %+v",
				changes.Changed, changes.Removed, kind, id, *listed)
		}
		if changes.SessionID != answersSession || changes.Cursor == "" {
			t.Fatalf("the after read answers session %q and cursor %q", changes.SessionID, changes.Cursor)
		}
	}

	f.answer(t, askID, []string{"Postgres"}, "Postgres 18.", nil)
	f.publishOutbox(t)
	f.catchUpAnswers(t)
	answered := f.changesAfter(t, answersSession, full.Cursor)
	requireOnly(answered, model.SessionAnswerKindAnswer, askID)

	if edited := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/comments/"+older, map[string]any{"body": "The queue needs two indexes."}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit comment %s: status=%d body=%s", older, edited.Code, edited.Body.String())
	}
	f.publishOutbox(t)
	f.catchUpAnswers(t)
	edits := f.changesAfter(t, answersSession, answered.Cursor)
	requireOnly(edits, model.SessionAnswerKindComment, older)
	if edits.Changed[0].Text != "The queue needs two indexes." {
		t.Fatalf("the edited comment reads %q", edits.Changed[0].Text)
	}

	quiet := f.changesAfter(t, answersSession, edits.Cursor)
	if len(quiet.Changed) != 0 || len(quiet.Removed) != 0 {
		t.Fatalf("a read with nothing new answers %+v, want nothing", quiet)
	}
}

// A cursor names its event by id and by created_at. Once the log was reset - its events above an
// earlier point deleted and its sequence set back, as packages/dispatch/e2e/reset.ts resets it -
// a cursor above the log's newest event answers 409 ANSWERS_CURSOR_STALE, and so does the cursor
// once the log grows past it again, its id now naming another event, written later.
func TestACursorTheLogNoLongerHoldsAnswers409(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+answersSession)
	first := f.comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.comment(t, map[string]any{"body": "And a vacuum."}, "alice")
	f.publishOutbox(t)
	full := f.list(t, answersSession, "")
	cursor, err := sessionanswers.ParseCursor(full.Cursor)
	if err != nil {
		t.Fatalf("the full read's cursor %q does not parse: %v", full.Cursor, err)
	}

	var floor int64
	if err := f.database.Pool.QueryRow(context.Background(), `
		select id from events where type = 'comment.created' and payload->>'id' = $1
	`, first).Scan(&floor); err != nil {
		t.Fatalf("read the first comment's event: %v", err)
	}
	if _, err := f.database.Pool.Exec(context.Background(), `
		with gone as (delete from events where id >= $1)
		select setval(pg_get_serial_sequence('events', 'id'), $1 - 1)
	`, floor); err != nil {
		t.Fatalf("reset the log below event %d: %v", floor, err)
	}
	requireAnswersRefusal(t, "a cursor above the reset log's newest event", f.answersRead(t, answersSession, "?after="+url.QueryEscape(full.Cursor)),
		http.StatusConflict, "ANSWERS_CURSOR_STALE")

	for written := 0; ; written++ {
		if id, _ := f.newestEvent(t); id >= cursor.ID {
			break
		}
		if written > 50 {
			t.Fatalf("the log holds no event at %d after %d comments", cursor.ID, written)
		}
		f.comment(t, map[string]any{"body": "Written after the reset."}, "alice")
	}
	requireAnswersRefusal(t, "a cursor whose id names an event written after the reset", f.answersRead(t, answersSession, "?after="+url.QueryEscape(full.Cursor)),
		http.StatusConflict, "ANSWERS_CURSOR_STALE")
}

// after reads what changed since a full read, so it names neither the start of a window nor a
// cap on one: after beside max_chars or since is 400 INVALID_QUERY, and so is an after no read
// answered or one named twice.
func TestAfterWithMaxCharsIs400(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	full := f.list(t, answersSession, "")
	after := "after=" + url.QueryEscape(full.Cursor)
	since := "since=" + url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	for _, query := range []string{
		"?" + after + "&max_chars=1000",
		"?" + after + "&" + since,
		"?after=not-a-cursor",
		"?after=",
		"?" + after + "&" + after,
	} {
		requireAnswersRefusal(t, "a read with "+query, f.answersRead(t, answersSession, query), http.StatusBadRequest, "INVALID_QUERY")
	}
}

// At a cut nothing changes after any point, so an after read at a cut answers no change and the
// cursor it was given, whatever was written since that cursor.
func TestAnAfterReadAtACutAnswersNoChange(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	issue := createInteractionIssue(t, rig.handler, "ANS", "After at a cut", "The issue's spec.")
	f := &answersFixture{handler: rig.handler, database: rig.database, deps: rig.deps, served: rig.served, issue: issue.Key}
	f.route(t, "session:"+answersSession)
	f.comment(t, map[string]any{"body": "Before the cursor."}, "alice")
	f.publishOutboxItself(t)
	full := f.list(t, answersSession, "")
	if full.Cursor == "" {
		t.Fatal("the full read of the present carries no cursor")
	}
	f.comment(t, map[string]any{"body": "After the cursor."}, "alice")
	f.publishOutboxItself(t)
	rig.settle(t)
	cut := databaseCut(t, f.database)

	target := withAsOf(t, "/api/v1/agents/"+answersSession+"/answers?after="+url.QueryEscape(full.Cursor), cut)
	response := dispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("an after read at a cut: status=%d body=%s", response.Code, response.Body.String())
	}
	changes := decodeBody[displaymodel.SessionAnswersChanges](t, response)
	if changes.Cursor != full.Cursor || changes.Changed == nil || len(changes.Changed) != 0 || changes.Removed == nil || len(changes.Removed) != 0 {
		t.Fatalf("an after read at a cut answers %s, want no change and the cursor %q", response.Body.String(), full.Cursor)
	}
}

func outcomeAfterFollowUp(t *testing.T, followUp, outcome string) {
	t.Helper()
	f := newCommandReplyFixture(t, 1)
	read := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/agents/s1/answers?command_outcomes=true"+query, nil, "alice")
	}
	deferred := f.send("/cost", "steer", true)
	f.body(deferred.ID, waitingForCost, "", false, http.StatusCreated)
	response := read("")
	if response.Code != http.StatusOK {
		t.Fatalf("full read: status=%d body=%s", response.Code, response.Body.String())
	}
	full := decodeBody[displaymodel.SessionAnswersResponse](t, response)
	requireCommandAnswer(t, full.Items, deferred, "not_known")
	if full.Cursor == "" {
		t.Fatalf("the full read carries no cursor: %s", response.Body.String())
	}

	f.body(deferred.ID, followUp, outcome, true, http.StatusCreated)
	requireCommandAnswer(t, f.answers(), deferred, "ran")

	response = read("&after=" + url.QueryEscape(full.Cursor))
	if response.Code != http.StatusOK {
		t.Fatalf("after read: status=%d body=%s", response.Code, response.Body.String())
	}
	requireCommandAnswer(t, decodeBody[displaymodel.SessionAnswersChanges](t, response).Changed, deferred, "ran")
}

// A follow-up that records a command's outcome is named on the read after the cursor.
func TestAnAfterReadCarriesTheOutcomeAFollowUpRecords(t *testing.T) {
	t.Parallel()
	outcomeAfterFollowUp(t, "123 tokens; 0 errors.", "ran")
}

// A follow-up whose body the legacy classifier reads as ran is named on the read after the cursor.
func TestAnAfterReadCarriesTheOutcomeALegacyFollowUpShows(t *testing.T) {
	t.Parallel()
	outcomeAfterFollowUp(t, "/cost ran in this session and printed nothing.", "")
}

func itemOf(t *testing.T, items []displaymodel.SessionAnswerWithTrees, kind, id string) displaymodel.SessionAnswerWithTrees {
	t.Helper()
	for _, item := range items {
		if item.Kind == kind && item.ID == id {
			return item
		}
	}
	t.Fatalf("no %s %s in %+v", kind, id, items)
	return displaymodel.SessionAnswerWithTrees{}
}

// B reads by the issue's route the answer to A's ask, as answered_an_ask, and a person's reply in
// the ask's thread, as commented_on_an_issue. B then comments in the thread, which makes B a
// follower of the ask (asks.PlanFollowAuthor) and writes no ask.follower_added: the full read then
// renders the answer as answered_your_ask and the reply as replied_on_your_ask (the control), and
// the read after the earlier cursor must name both so, through B's comment's ask and its thread.
func TestAnAfterReadCarriesTheAskACommentInItsThreadMadeTheSessionsOwn(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+askSessionB)
	askID := f.ask(t, askSessionA, "Which database backs the queue?")
	f.answer(t, askID, []string{"Postgres"}, "Postgres, for the pool.", nil)
	reply := f.comment(t, map[string]any{"body": "And the pool holds 40.", "ask_id": askID}, "alice")
	f.publishOutbox(t)
	full := f.list(t, askSessionB, "")
	if got := itemOf(t, full.Items, model.SessionAnswerKindAnswer, askID); got.Relation != model.SessionAnswerRelationAnsweredAnAsk {
		t.Fatalf("before its comment B reads the answer as %s, want %s", got.Relation, model.SessionAnswerRelationAnsweredAnAsk)
	}
	if got := itemOf(t, full.Items, model.SessionAnswerKindComment, reply); got.Relation == model.SessionAnswerRelationRepliedOnYourAsk {
		t.Fatalf("before its comment B reads the person's reply as %s, an owner's relation", got.Relation)
	}
	if full.Cursor == "" {
		t.Fatal("the full read carries no cursor")
	}

	f.comment(t, map[string]any{"body": "I will take the pool size.", "ask_id": askID}, askSessionB)
	f.publishOutbox(t)
	now := f.list(t, askSessionB, "").Items
	if got := itemOf(t, now, model.SessionAnswerKindAnswer, askID); got.Relation != model.SessionAnswerRelationAnsweredYourAsk {
		t.Fatalf("after its comment the full read renders the answer as %s, want %s", got.Relation, model.SessionAnswerRelationAnsweredYourAsk)
	}
	if got := itemOf(t, now, model.SessionAnswerKindComment, reply); got.Relation != model.SessionAnswerRelationRepliedOnYourAsk {
		t.Fatalf("after its comment the full read renders the person's reply as %s, want %s", got.Relation, model.SessionAnswerRelationRepliedOnYourAsk)
	}

	changes := f.changesAfter(t, askSessionB, full.Cursor)
	if got := itemOf(t, changes.Changed, model.SessionAnswerKindAnswer, askID); got.Relation != model.SessionAnswerRelationAnsweredYourAsk {
		t.Fatalf("the after read names the answer as %s, want %s", got.Relation, model.SessionAnswerRelationAnsweredYourAsk)
	}
	if got := itemOf(t, changes.Changed, model.SessionAnswerKindComment, reply); got.Relation != model.SessionAnswerRelationRepliedOnYourAsk {
		t.Fatalf("the after read names the person's reply as %s, want %s", got.Relation, model.SessionAnswerRelationRepliedOnYourAsk)
	}
}

// An after read renders the session's list of the 7 days before it, whatever start the full read
// that took its cursor named, so that read's cursor holds at an earlier published event the
// catch-up pass has not passed even where the event falls before the read's own start
// (sessionanswers.PositionAt's floor): once the pass writes the event's row, the next after read
// names the comment, with and without a catch-up cursor.
func TestAnAfterReadNamesACatchUpRowBeforeItsFullReadsStart(t *testing.T) {
	t.Parallel()
	for _, hasCursor := range []bool{false, true} {
		t.Run(fmt.Sprintf("catch-up-cursor=%t", hasCursor), func(t *testing.T) {
			t.Parallel()
			f := newAnswersFixture(t)
			f.route(t, "session:"+answersSession)
			comment := f.comment(t, map[string]any{"body": "The shard moved."}, "alice")
			f.publishOutbox(t)
			id := commentEventID(t, f.database, comment)
			unmark(t, f.database, id)
			earlier := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Microsecond)
			seedExec(t, f.database, "date the comment and its published event two hours back",
				`update events set created_at = $2, published_at = $2 where id = $1`, id, earlier)
			seedExec(t, f.database, "date the comment two hours back",
				`update comments set created_at = $2 where id = $1::uuid`, comment, earlier)
			seedExec(t, f.database, "clear the catch-up cursor", `delete from event_recipients_catch_up`)
			if hasCursor {
				seedExec(t, f.database, "hold the catch-up cursor before the event",
					`insert into event_recipients_catch_up (published_at, event_id) values ($1, 0)`, earlier.Add(-time.Second))
			}

			full := f.list(t, answersSession, "?since="+url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)))
			if len(full.Items) != 0 {
				t.Fatalf("the full read from an hour back lists %d items, want none before its start", len(full.Items))
			}
			f.catchUpAnswers(t)

			change := f.changesAfter(t, answersSession, full.Cursor)
			if len(change.Changed) != 1 || change.Changed[0].ID != comment {
				t.Fatalf("the after read names %+v changed, want the comment %s whose row the catch-up pass wrote", change.Changed, comment)
			}
		})
	}
}

// unmark takes the event's rows of event_recipients and its mark away, as if a build before them had written the event.
func unmark(t *testing.T, database *store.Store, id int64) {
	t.Helper()
	seedExec(t, database, "take the event's mark away", `delete from event_recipients_written where event_id = $1`, id)
	seedExec(t, database, "take the event's recipients away", `delete from event_recipients where event_id = $1`, id)
}
