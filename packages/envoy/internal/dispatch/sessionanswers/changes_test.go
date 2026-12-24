package sessionanswers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The tests of an after read (Changes) hold it to the full read (List): each item an after read
// names as changed is the item a full read of the session renders for it at the same moment, and
// an item it names as removed is one the session reached that a full read no longer renders. Each
// test reads the answers fixture's reader from a cursor taken once the fixture is written, writes
// what it holds to, and reads again from that cursor.

// settlement is the actor of what a document's settlement writes on its own (docs.SettlementActor).
var settlement = model.Actor{Kind: "system", ID: "document-settlement"}

// afterReadFixture is the answers fixture with every event settled as the outbox and the catch-up
// pass settle it: the fixture writes an event with no owner (a direct message's) with no
// published_at, which the outbox sets once it has published it, and an after read takes an
// unpublished event, or an older build's event published above the catch-up pass's cursor, for
// one whose rows may still grow (PositionAt). The template's Fill ran the pass over every event it
// published (writeAnswersFixture), and the direct messages' publish here falls below its cursor.
func afterReadFixture(t *testing.T) *answersFixture {
	t.Helper()
	f := newAnswersFixture(t)
	f.exec(`update events set published_at = created_at where published_at is null`)
	f.send()
	return f
}

// newest is the id of the newest event the fixture's database holds: the horizon of a read, since
// nothing else writes the database while a test runs.
func (f *answersFixture) newest(t *testing.T) int64 {
	t.Helper()
	var newest int64
	if err := f.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event id: %v", err)
	}
	return newest
}

func (f *answersFixture) position(t *testing.T) Position {
	t.Helper()
	position, err := PositionAt(context.Background(), f.database.Pool, *model.ServerViewer, f.newest(t), time.Now().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("read the position at the newest event: %v", err)
	}
	return position
}

// changesSince is session's after read from after up to the newest event, over the week an after
// read renders.
func (f *answersFixture) changesSince(t *testing.T, session string, after Position) Change {
	t.Helper()
	change, err := Changes(context.Background(), f.database.Pool, *model.ServerViewer, session, after, f.newest(t), time.Now().Add(-7*24*time.Hour), false)
	if err != nil {
		t.Fatalf("read %s's answers after %+v: %v", session, after, err)
	}
	return change
}

// rendered is each item of session's full read over the week an after read renders, by kind and
// id: what an after read must name an item it touched as.
func (f *answersFixture) rendered(t *testing.T, session string) map[model.SessionAnswerRef]model.SessionAnswer {
	t.Helper()
	items, err := List(context.Background(), f.database.Pool, *model.ServerViewer, session, time.Now().Add(-7*24*time.Hour), false)
	if err != nil {
		t.Fatalf("list %s's answers: %v", session, err)
	}
	byRef := make(map[model.SessionAnswerRef]model.SessionAnswer, len(items))
	for _, item := range items {
		byRef[model.SessionAnswerRef{Kind: item.Kind, ID: item.ID}] = item
	}
	return byRef
}

// requireChanged fails unless changed holds exactly the items wanted, each as session's full read
// renders it now.
func (f *answersFixture) requireChanged(t *testing.T, session string, changed []model.SessionAnswer, wanted ...model.SessionAnswerRef) {
	t.Helper()
	full := f.rendered(t, session)
	got := make([]model.SessionAnswerRef, 0, len(changed))
	for _, item := range changed {
		ref := model.SessionAnswerRef{Kind: item.Kind, ID: item.ID}
		got = append(got, ref)
		if listed, ok := full[ref]; !ok || !reflect.DeepEqual(listed, item) {
			t.Errorf("the after read names %s %s as %+v, want it as the full read renders it, %+v (listed %t)", ref.Kind, ref.ID, item, listed, ok)
		}
	}
	slices.SortFunc(got, compareRefs)
	slices.SortFunc(wanted, compareRefs)
	if !slices.Equal(got, wanted) {
		t.Errorf("the after read names %v changed, want %v", got, wanted)
	}
}

// askNamed is the fixture's ask whose question is question.
func (f *answersFixture) askNamed(t *testing.T, question string) *fixtureAsk {
	t.Helper()
	ask := &fixtureAsk{}
	var issueKey string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select id::text, issue_key, author, question, created_at from asks where question = $1
	`, question).Scan(&ask.ID, &issueKey, &ask.Author, &ask.Question, &ask.CreatedAt); err != nil {
		t.Fatalf("read the ask %q: %v", question, err)
	}
	ask.IssueKey, ask.owner, ask.State = &issueKey, issueOwner(issueKey), "answered"
	return ask
}

// retract writes a retraction of ask's answer as a document's settlement left one before it
// retracted only an open ask: the row resolved with no answer, as the asks table holds a resolved
// row (asks_answer_state_check), and an ask.resolved event in settlement's name delivered to
// topics, the ask's followers as the follower route reaches them.
func (f *answersFixture) retract(ask *fixtureAsk, at time.Time, topics ...string) {
	ask.State, ask.Answer = "resolved", nil
	ask.Resolution = &model.AskResolution{Kind: "retracted", Reason: "removed from the document in version 3", Actor: settlement, At: at}
	f.exec(`update asks set state = 'resolved', answer = null, resolution = $2 where id = $1`, ask.ID, f.encode(ask.Resolution))
	f.event(ask.owner, "ask.resolved", settlement, model.NewAskEventPayload(ask.Ask, model.ReferenceChanges{}, ""), at, topics...)
}

// An answer an after read touched that the full read no longer renders is named removed, and only
// it: the reader's own answered ask, whose retraction reached it by the follower route, and the
// answer of the asker's ask on the issue the reader claims, whose retraction reached the asker
// alone, since only a person's event takes the claimant route. The reader reached that answer by
// the claimant route all the same, so its list holds it until the retraction, and the after read
// names it removed whatever topics the retraction itself reached.
func TestAnAfterReadNamesARetractedAnswerRemoved(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	pool := f.askNamed(t, "How large is the pool?")
	before := f.rendered(t, answersReader)
	for _, ask := range []*fixtureAsk{f.items.answered, pool} {
		if _, listed := before[model.SessionAnswerRef{Kind: model.SessionAnswerKindAnswer, ID: ask.ID}]; !listed {
			t.Fatalf("the reader's list does not hold the answer of %q before its retraction", ask.Question)
		}
	}
	cursor := f.position(t)
	at := time.Now()
	f.retract(f.items.answered, at, agentTopic(answersReader))
	f.retract(pool, at, agentTopic(answersAsker))
	f.send()

	change := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, change.Changed)
	want := []model.SessionAnswerRef{
		{Kind: model.SessionAnswerKindAnswer, ID: f.items.answered.ID},
		{Kind: model.SessionAnswerKindAnswer, ID: pool.ID},
	}
	slices.SortFunc(want, compareRefs)
	if !slices.Equal(change.Removed, want) {
		t.Fatalf("the after read names %v removed, want the two retracted answers %v", change.Removed, want)
	}
}

// An edit of a comment the reader's list held before the cursor is touched by the comment.edited
// event, whatever topics it reached: the comment on the issue routed to the reader, whose edit
// reached the reader's topic, and the comment a mention delivered to the reader, whose edit
// reached the role's topic alone. The after read names both at their new words.
func TestAnAfterReadCarriesAnEditOfACommentOlderThanTheCursor(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	cursor := f.position(t)
	at := time.Now()
	f.editComment(f.items.onIssue, "The queue needs two indexes.", at, agentTopic(answersReader))
	f.editComment(f.items.mention, "@session-reader, look at the pool and the queue.", at, roleTopic)
	f.send()

	change := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, change.Changed,
		model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: f.items.onIssue.ID},
		model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: f.items.mention.ID},
	)
	if len(change.Removed) != 0 {
		t.Fatalf("the after read names %v removed, want none", change.Removed)
	}
	for _, item := range change.Changed {
		if item.EditedAt == nil {
			t.Errorf("%s %s carries no edited_at", item.Kind, item.ID)
		}
	}
}

// An after read from the newest position, with nothing written since, names nothing and answers
// the same position.
func TestAnAfterReadWithNothingNewReadsNoItem(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	cursor := f.position(t)
	if cursor.ID == 0 || cursor.CreatedAt.IsZero() || !cursor.Unsettled.IsZero() {
		t.Fatalf("the fixture's position is %+v, want its newest event and no unsettled publication", cursor)
	}
	change := f.changesSince(t, answersReader, cursor)
	if len(change.Changed) != 0 || len(change.Removed) != 0 {
		t.Fatalf("an after read with nothing new names %v changed and %v removed, want nothing", change.Changed, change.Removed)
	}
	if change.Next != cursor {
		t.Fatalf("an after read with nothing new answers position %+v, want the cursor's %+v", change.Next, cursor)
	}
}

// What a person writes for another session after the cursor - an answer, a comment and an edit
// of it, each delivered to another session's topic - is in no list of the reader's, and the
// reader's after read names none of it, though its events are in the range it reads.
func TestAChangeForAnotherSessionIsNotTouched(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	cursor := f.position(t)
	at := time.Now()
	noise := model.Actor{Kind: "session", ID: noiseSession(3)}
	topics := []string{roleTopic, agentTopic(noise.ID)}
	f.answer(f.ask(issueOwner("AN-3"), noise, "Which shard is next?", at.Add(-time.Minute)), bob, "Shard 9.", at, topics...)
	comment := f.comment(fixtureComment{issue: "AN-3", author: bob, body: "Shard 9 is full.", at: at})
	f.commentCreated(comment, topics...)
	f.editComment(comment, "Shard 9 is almost full.", at.Add(time.Second), topics...)
	f.send()

	change := f.changesSince(t, answersReader, cursor)
	if len(change.Changed) != 0 || len(change.Removed) != 0 {
		t.Fatalf("the reader's after read names %v changed and %v removed, want nothing of another session's", change.Changed, change.Removed)
	}
	other := f.changesSince(t, noise.ID, cursor)
	if len(other.Changed) != 2 {
		t.Fatalf("the other session's after read names %d changed, want its answer and its comment", len(other.Changed))
	}
}

// A person's event an older build wrote, which the outbox has not published when a read takes its
// position, gains its rows of event_recipients when the outbox's lookup path records them at the
// publish, after the read. The position keeps the time of the oldest event that can still gain a
// row (Position.Unsettled), and the next after read reads the reader's rows from that time again,
// so a comment the publish addressed to the reader after the cursor, below the cursor's event, is
// named changed. Once the catch-up pass has passed the published event, whose rows it would
// otherwise write, the next position names nothing unsettled.
func TestAnAfterReadCarriesACommentPublishedAfterTheCursor(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	f.database.RecipientsCatchUpMargin = time.Microsecond
	at := time.Now().Add(-time.Second)
	comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
	f.writeEvent(recipientsEvent{owner: comment.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at})
	f.send()
	cursor := f.position(t)
	if cursor.Unsettled.IsZero() {
		t.Fatalf("the position %+v names nothing unsettled, want the comment's", cursor)
	}
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID}
	if listed := f.rendered(t, answersReader); len(listed) == 0 {
		t.Fatal("the reader's list is empty")
	} else if _, ok := listed[ref]; ok {
		t.Fatal("the reader's list holds the comment before its publish recorded its rows")
	}
	f.exec(`
		update events set published_at = now(), published_destinations = array[$2, $3]
		where type = 'comment.created' and payload->>'id' = $1
	`, comment.ID, comment.owner.topic("comment.created"), agentTopic(answersReader))
	f.recipient("comment.created", comment.ID, model.RecipientKindSession, answersReader, model.RecipientReasonRoute, 1, false)
	f.send()
	if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
		t.Fatalf("run the catch-up pass: %v", err)
	}

	change := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, change.Changed, ref)
	if !change.Next.Unsettled.IsZero() {
		t.Fatalf("the next position %+v names something unsettled, want nothing once the catch-up pass passed the comment", change.Next)
	}
}

func TestAnAfterReadCarriesARowTheCatchUpPassWroteAfterTheCursor(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{false, true} {
		for _, hasCursor := range []bool{false, true} {
			t.Run(fmt.Sprintf("marked=%t/catch-up-cursor=%t", marked, hasCursor), func(t *testing.T) {
				t.Parallel()
				f := afterReadFixture(t)
				f.database.RecipientsCatchUpMargin = time.Microsecond
				const session = "session-catch-up"
				if !hasCursor {
					f.exec(`delete from events`)
					f.exec(`delete from event_recipients_catch_up`)
				}
				at := time.Now().Add(-time.Second)
				comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The pool is resized.", at: at})
				f.writeEvent(recipientsEvent{
					owner: comment.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at,
					publishedAt: &at, destinations: []string{comment.owner.topic("comment.created"), agentTopic(session)},
				})
				if marked {
					f.mark("comment.created", comment.ID)
					f.recipient("comment.created", comment.ID, model.RecipientKindSession, answersAsker, model.RecipientReasonRoute, 1, true)
				}
				f.send()
				ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID}
				if listed := f.rendered(t, session); len(listed) != 0 {
					t.Fatalf("the session's list before the catch-up pass holds %v, want no items", listed)
				}
				if marked {
					if _, ok := f.rendered(t, answersAsker)[ref]; !ok {
						t.Fatal("the commit-time recipient's list lacks the comment before the catch-up pass")
					}
				}
				cursor, err := PositionAt(t.Context(), f.database.Pool, *model.ServerViewer, f.newest(t), time.Now().Add(-7*24*time.Hour))
				if err != nil {
					t.Fatalf("read the position before the catch-up pass: %v", err)
				}
				if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
					t.Fatalf("run the catch-up pass: %v", err)
				}
				if listed := f.rendered(t, session); len(listed) != 1 {
					t.Fatalf("the session's list after the catch-up pass holds %v, want only %v", listed, ref)
				} else if _, ok := listed[ref]; !ok {
					t.Fatalf("the session's list after the catch-up pass lacks %v", ref)
				}

				change := f.changesSince(t, session, cursor)
				f.requireChanged(t, session, change.Changed, ref)
				if len(change.Removed) != 0 {
					t.Errorf("the catch-up delta removes %v, want no removals", change.Removed)
				}
				if !change.Next.Unsettled.IsZero() {
					t.Fatalf("the next position %+v names something unsettled after the catch-up pass", change.Next)
				}
				idle := f.changesSince(t, session, change.Next)
				if len(idle.Changed) != 0 || len(idle.Removed) != 0 || idle.Next != change.Next {
					t.Fatalf("the caught-up session's idle delta is %+v, want no changes and position %+v", idle, change.Next)
				}
			})
		}
	}
}

// A row the write recorded at its event's commit was read with its event by the read that took the
// cursor. So while the catch-up pass has not yet passed a published event, which holds the
// position's Unsettled at it, an after read does not read that row again: idle after reads name
// nothing, before the catch-up pass and after it.
func TestACommitTimeRowAboveTheCatchUpCursorIsNotReadAgain(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	f.database.RecipientsCatchUpMargin = time.Microsecond
	at := time.Now().Add(-time.Second).UTC().Truncate(time.Microsecond)
	comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The shard is back.", at: at})
	f.writeEvent(recipientsEvent{owner: comment.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at, publishedAt: &at})
	f.mark("comment.created", comment.ID)
	f.recipient("comment.created", comment.ID, model.RecipientKindSession, answersReader, model.RecipientReasonRoute, 1, true)
	f.send()
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("control: the reader's list lacks the routed comment its commit-time row lists")
	}
	cursor := f.position(t)
	if cursor.Unsettled.IsZero() {
		t.Fatalf("the position %+v names nothing unsettled, want the published comment the catch-up pass has not passed", cursor)
	}

	for _, when := range []string{"before the catch-up pass", "after the catch-up pass"} {
		if when == "after the catch-up pass" {
			if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
				t.Fatalf("run the catch-up pass: %v", err)
			}
		}
		idle := f.changesSince(t, answersReader, cursor)
		if len(idle.Changed) != 0 || len(idle.Removed) != 0 {
			t.Fatalf("an after read %s names %v changed and %v removed, want nothing", when, idle.Changed, idle.Removed)
		}
	}
}

func TestPublishedEventsOutsideTheAfterWindowKeepNoPositionUnsettled(t *testing.T) {
	t.Parallel()
	for _, hasCursor := range []bool{false, true} {
		t.Run(fmt.Sprintf("catch-up-cursor=%t", hasCursor), func(t *testing.T) {
			t.Parallel()
			f := afterReadFixture(t)
			const session = "session-catch-up"
			if !hasCursor {
				f.exec(`delete from events`)
				f.exec(`delete from event_recipients_catch_up`)
			}
			createdAt, publishedAt := time.Now().Add(-Window-time.Hour), time.Now().Add(-time.Second)
			comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The old rollout is complete.", at: createdAt})
			f.writeEvent(recipientsEvent{
				owner: comment.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: createdAt,
				publishedAt: &publishedAt, destinations: []string{agentTopic(session)},
			})
			f.exec(`
				insert into events (seq, type, actor, payload, notify, published_at)
				values (0, 'test.unnamed', '{"kind": "system", "id": "test"}', '{}', false, now())
			`)
			f.send()

			position, err := PositionAt(t.Context(), f.database.Pool, *model.ServerViewer, f.newest(t), time.Now().Add(-7*24*time.Hour))
			if err != nil {
				t.Fatalf("read the position with an old published event: %v", err)
			}
			if !position.Unsettled.IsZero() {
				t.Fatalf("the position %+v waits for published history outside its supported window", position)
			}
		})
	}
}

// requireNamedThenQuiet fails unless the reader's after read from cursor names exactly changed, each
// as the full read renders it, and exactly removed, and the two after reads that follow it, each
// from the cursor the one before answered, name nothing. It answers the first after read.
func (f *answersFixture) requireNamedThenQuiet(t *testing.T, cursor Position, changed, removed []model.SessionAnswerRef) Change {
	t.Helper()
	first := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, first.Changed, changed...)
	if !slices.Equal(first.Removed, removed) {
		t.Errorf("the after read names %v removed, want %v", first.Removed, removed)
	}
	f.requireQuiet(t, first.Next)
	return first
}

// requireQuiet fails unless two after reads of the reader from next, each from the cursor the one
// before answered, name nothing.
func (f *answersFixture) requireQuiet(t *testing.T, next Position) {
	t.Helper()
	for read := range 2 {
		idle := f.changesSince(t, answersReader, next)
		if len(idle.Changed) != 0 || len(idle.Removed) != 0 {
			t.Fatalf("idle after read %d from %+v names %v changed and %v removed, want nothing", read+1, next, idle.Changed, idle.Removed)
		}
		next = idle.Next
	}
}

// catchUp runs the catch-up pass over every published event, so no position keeps the time of an
// event it has not passed (PositionAt) and an after read re-reads no row.
func (f *answersFixture) catchUp(t *testing.T) {
	t.Helper()
	if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
		t.Fatalf("run the catch-up pass: %v", err)
	}
}

// ownMention writes what a comment's write commits beside the event of eventType that it appends
// for c, its comment.created or the comment.edited of an edit that adds the mention: the first
// attempt of c's mention of the reader, pending, and that attempt's delivery intent, which names
// the event and, as the event does, takes the transaction's now() for its created_at (api's
// queueMentionAttempt and queueLatestEventDeliveryIntent).
func (f *answersFixture) ownMention(c *writtenComment, eventType string) {
	target := "session:" + answersReader
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at)
		select $1::uuid, $2, 1, 'steer', 'pending', e.created_at
		from events e where e.type = $3 and e.payload->>'id' = $1::text
	`, c.ID, target, eventType)
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id, created_at)
		select 'comment', $1::uuid, $2, 1, e.id, $3, 'mention', 'steer', $4, e.created_at
		from events e where e.type = $5 and e.payload->>'id' = $1::text
	`, c.ID, target, answersReader, model.CommentMentionIdempotencyKey(c.ID, target, "steer"), eventType)
}

// retryMention writes what a Retry of c's mention of the reader commits for attempt, at at: the
// attempt, pending, and its delivery intent, which names the comment's comment.created, an event an
// earlier transaction wrote, and no event of its own (api's commitMentionRetryIntent).
func (f *answersFixture) retryMention(c *writtenComment, attempt int, at time.Time) {
	target := "session:" + answersReader
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at)
		values ($1, $2, $3, 'steer', 'pending', $4)
	`, c.ID, target, attempt, at)
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id, created_at)
		select 'comment', $1::uuid, $2, $3, e.id, $4, 'mention', 'steer', $5, $6
		from events e where e.type = 'comment.created' and e.payload->>'id' = $1::text
	`, c.ID, target, attempt, answersReader, model.CommentMentionIdempotencyKey(c.ID, target, "steer"), at)
}

// settleMention writes what the relay's settle of attempt of c's mention of the reader writes in
// its one transaction: the attempt in state, with the reader's session, its comment.delivery
// receipt at at, and the attempt's intent settled with that receipt (api's settleRelayIntent).
func (f *answersFixture) settleMention(c *writtenComment, attempt int, state string, at time.Time) {
	target := "session:" + answersReader
	f.exec(`
		update comment_deliveries set state = $4, session_id = $5
		where comment_id = $1 and target = $2 and attempt = $3
	`, c.ID, target, attempt, state, answersReader)
	f.event(c.owner, "comment.delivery", c.Author, model.CommentDeliveryEventPayload{
		CommentID: c.ID, Target: target, Attempt: attempt, Delivery: "steer", SessionID: new(answersReader), State: state,
	}, at)
	f.exec(`
		update delivery_intents set state = $4, settled_at = $5, receipt_event_id = `+store.LatestEventID+`
		where post_kind = 'comment' and post_id = $1 and target = $2 and attempt = $3
	`, c.ID, target, attempt, state, at)
}

// ownMessage writes what the write of m, a message to the reader, commits beside its
// message.created: the first attempt, pending, and that attempt's delivery intent, which names the
// event and takes its created_at (api/messages.go).
func (f *answersFixture) ownMessage(m *writtenMessage) {
	f.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
		select $1::uuid, 1, 'steer', '', 'pending', e.created_at
		from events e where e.type = 'message.created' and e.payload->>'id' = $1::text
	`, m.ID)
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id, created_at)
		select 'message', $1::uuid, $2, 1, e.id, $3, 'direct', 'steer', $4, e.created_at
		from events e where e.type = 'message.created' and e.payload->>'id' = $1::text
	`, m.ID, "session:"+answersReader, answersReader, model.MessageIdempotencyKey(m.ID, "steer"))
}

// retryMessage writes what a Retry of m commits for attempt, at at: the attempt, pending, and its
// delivery intent, which names the message's message.created and no event of its own (api's
// commitMessageRetryIntent).
func (f *answersFixture) retryMessage(m *writtenMessage, attempt int, at time.Time) {
	f.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
		values ($1, $2, 'steer', '', 'pending', $3)
	`, m.ID, attempt, at)
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id, created_at)
		select 'message', $1::uuid, $2, $3, e.id, $4, 'direct', 'steer', $5, $6
		from events e where e.type = 'message.created' and e.payload->>'id' = $1::text
	`, m.ID, "session:"+answersReader, attempt, answersReader, model.MessageIdempotencyKey(m.ID, "steer"), at)
}

// settleMessage writes what the relay's settle of attempt of m writes in its one transaction: the
// attempt in state, with the reader's session, its message.delivery receipt at at, and the
// attempt's intent settled with that receipt (api's settleRelayIntent).
func (f *answersFixture) settleMessage(m *writtenMessage, attempt int, state string, at time.Time) {
	f.exec(`update message_deliveries set state = $3, session_id = $4 where message_id = $1 and attempt = $2`,
		m.ID, attempt, state, answersReader)
	f.event(m.owner, "message.delivery", m.Author, model.MessageDeliveryEventPayload{
		MessageID: m.ID, Attempt: attempt, Delivery: "steer", SessionID: answersReader, State: state,
	}, at)
	f.exec(`
		update delivery_intents set state = $3, settled_at = $4, receipt_event_id = `+store.LatestEventID+`
		where post_kind = 'message' and post_id = $1 and attempt = $2
	`, m.ID, attempt, state, at)
}

// unnamedEventAt writes an event that names no item, created at at: the cursor's event of a read
// that follows it, whatever the created_at of the events before it.
func (f *answersFixture) unnamedEventAt(at time.Time) {
	f.exec(`
		insert into events (seq, type, actor, payload, notify, created_at, published_at)
		values (0, 'test.unnamed', '{"kind":"system","id":"test"}', '{}', false, $1, $1)
	`, at)
}

// A mention's own write commits its attempt, pending, and the attempt's delivery intent beside the
// comment's event: the full read lists the comment from that commit, and the first after read from
// a cursor taken before the write names it changed, by that event. While the attempt stays
// pending, as one the relay backs off from does, nothing changes, and the after reads that follow
// name nothing.
func TestAPostsOwnPendingIntentListsItFromItsCommit(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	cursor := f.position(t)
	at := time.Now().Add(-time.Minute)
	mention := f.mentionedComment("AN-3", "@session-reader, the shard moved.", "session:"+answersReader, at, &at,
		issueOwner("AN-3").topic("comment.created"), roleTopic)
	f.ownMention(mention, "comment.created")
	f.exec(`update delivery_intents set attempt_count = 5, next_attempt_at = now() + interval '1 hour' where post_id = $1`, mention.ID)
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: mention.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("the reader's list lacks the mention whose own write committed its attempt pending")
	}

	f.requireNamedThenQuiet(t, cursor, []model.SessionAnswerRef{ref}, nil)
}

// A comment edit that adds a mention commits the mention's attempt, pending, and its delivery
// intent beside the comment.edited event, which the intent names: the full read lists the comment
// from the edit's commit, the first after read from a cursor taken before the edit names it
// changed, and the after reads that follow name nothing while the attempt stays pending.
func TestAnEditThatAddsAMentionListsTheCommentFromTheEditsCommit(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	comment := f.comment(fixtureComment{issue: "AN-3", author: alice, body: "The shard moved.", at: time.Now().Add(-2 * time.Minute)})
	f.commentCreated(comment, roleTopic)
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("control: the reader's list holds the comment before an edit mentions the reader")
	}
	cursor := f.position(t)
	edited := time.Now().Add(-time.Minute)
	f.editComment(comment, "@session-reader, the shard moved.", edited, roleTopic)
	f.exec(`insert into comment_mentions (comment_id, target, delivery, added_at) values ($1, $2, 'steer', $3)`,
		comment.ID, "session:"+answersReader, edited)
	f.ownMention(comment, "comment.edited")
	f.send()
	f.catchUp(t)
	if item, ok := f.rendered(t, answersReader)[ref]; !ok || item.Relation != model.SessionAnswerRelationMentionedYou {
		t.Fatalf("the reader's list holds the comment as %+v (listed %t) after the edit that mentions the reader, want it %s",
			item, ok, model.SessionAnswerRelationMentionedYou)
	}

	f.requireNamedThenQuiet(t, cursor, []model.SessionAnswerRef{ref}, nil)
}

// An intent written with its message's event shares that event's created_at, so the full read
// lists the message from its write, before any attempt is taken. The relay's settle of the attempt
// sent appends its receipt, which the first after read names the message by, and the after reads
// that follow name nothing, even where the cursor's event began before the message's transaction
// and committed after it.
func TestAnIdleAfterReadNamesNoIntentWrittenWithItsEventOnceItSettled(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "The shard is back.", target: &target, at: at})
	f.messageCreated(message)
	f.ownMessage(message)
	f.unnamedEventAt(at.Add(-time.Second))
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindMessage, ID: message.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("the reader's list lacks the message while its own attempt is pending")
	}
	cursor := f.position(t)
	if !cursor.CreatedAt.Before(at) {
		t.Fatalf("the cursor's event was created at %v, want before the message's intent at %v", cursor.CreatedAt, at)
	}
	f.settleMessage(message, 1, "sent", time.Now())
	f.send()

	f.requireNamedThenQuiet(t, cursor, []model.SessionAnswerRef{ref}, nil)
}

// A Retry commits its attempt, pending, and the attempt's delivery intent with no event of its own,
// and is no source of the list: while the attempt is pending, the full read lacks the comment,
// whose one earlier attempt failed, and an after read names nothing. Once the relay settles the
// attempt sent, with its receipt, the full read lists the comment from the attempt, the first
// after read names it changed, and the after reads that follow name nothing.
func TestAPendingRetryIsListedOnlyOnceItsAttemptIsTaken(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	at := time.Now().Add(-time.Minute)
	mention := f.mentionedComment("AN-3", "@session-reader, the shard is back.", "session:"+answersReader, at, &at,
		issueOwner("AN-3").topic("comment.created"), roleTopic)
	f.ownMention(mention, "comment.created")
	f.settleMention(mention, 1, "failed", at.Add(time.Second))
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: mention.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("control: the reader's list holds the mention whose only attempt failed")
	}
	cursor := f.position(t)
	f.retryMention(mention, 2, time.Now())
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("the reader's list holds the mention while its Retry's attempt is pending")
	}
	pending := f.changesSince(t, answersReader, cursor)
	if len(pending.Changed) != 0 || len(pending.Removed) != 0 {
		t.Fatalf("the after read names %v changed and %v removed while the Retry's attempt is pending, want nothing", pending.Changed, pending.Removed)
	}
	f.settleMention(mention, 2, "sent", time.Now())
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("the reader's list lacks the mention its Retry delivered")
	}

	f.requireNamedThenQuiet(t, pending.Next, []model.SessionAnswerRef{ref}, nil)
}

// A Retry's comment enters the reader's list at the receipt of its attempt: the first after read
// from a cursor taken before the Retry names the comment changed, and the after reads that follow
// name nothing, though their cursor's event began before the Retry's transaction and was inserted
// after the receipt.
func TestARetryIsNamedOnceAtItsReceiptWhenTheCursorsEventBeganBeforeIt(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	mentioned := at.Add(-time.Minute)
	mention := f.mentionedComment("AN-3", "@session-reader, the shard is back.", "session:"+answersReader, mentioned, &mentioned,
		issueOwner("AN-3").topic("comment.created"), roleTopic)
	f.ownMention(mention, "comment.created")
	f.settleMention(mention, 1, "failed", mentioned.Add(time.Second))
	f.send()
	f.catchUp(t)
	cursor := f.position(t)
	retried := at.Add(time.Second)
	f.retryMention(mention, 2, retried)
	f.settleMention(mention, 2, "sent", at.Add(2*time.Second))
	f.unnamedEventAt(at)
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: mention.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("control: the reader's list lacks the mention its Retry delivered")
	}

	first := f.requireNamedThenQuiet(t, cursor, []model.SessionAnswerRef{ref}, nil)
	if !first.Next.CreatedAt.Before(retried) {
		t.Fatalf("the next cursor's event was created at %v, want before the Retry at %v", first.Next.CreatedAt, retried)
	}
}

// A settled Retry is named once, at its receipt, while another mention's own intent to the reader
// stays pending, backed off by the relay: the first after read names both comments changed, the
// one by its event and the other by the Retry's receipt, and the after reads that follow name
// nothing, as neither intent changes the list again.
func TestASettledRetryIsNamedOnceWhileAnotherIntentBacksOff(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute)
	earlier := at.Add(-time.Hour)
	retried := f.mentionedComment("AN-3", "@session-reader, the shard is back.", target, earlier, &earlier,
		issueOwner("AN-3").topic("comment.created"), roleTopic)
	f.ownMention(retried, "comment.created")
	f.settleMention(retried, 1, "failed", earlier.Add(time.Second))
	f.send()
	f.catchUp(t)
	cursor := f.position(t)
	backingOff := f.mentionedComment("AN-3", "@session-reader, the shard moved.", target, at, &at,
		issueOwner("AN-3").topic("comment.created"), roleTopic)
	f.ownMention(backingOff, "comment.created")
	f.exec(`update delivery_intents set attempt_count = 5, next_attempt_at = now() + interval '1 hour' where post_id = $1`, backingOff.ID)
	f.retryMention(retried, 2, at.Add(time.Second))
	f.settleMention(retried, 2, "sent", at.Add(2*time.Second))
	f.send()
	f.catchUp(t)
	refs := []model.SessionAnswerRef{
		{Kind: model.SessionAnswerKindComment, ID: backingOff.ID}, {Kind: model.SessionAnswerKindComment, ID: retried.ID},
	}
	for _, ref := range refs {
		if _, ok := f.rendered(t, answersReader)[ref]; !ok {
			t.Fatalf("control: the reader's list lacks the comment %s", ref.ID)
		}
	}

	f.requireNamedThenQuiet(t, cursor, refs, nil)
}

// The session's error callback fails a Retry's attempt of a message, writing the attempt failed
// and the session's message.delivery receipt in one transaction, and the relay then settles the
// Retry's intent with no event. The Retry never listed the message, whose own attempt failed
// before the cursor, so the first after read names it removed once, at the session's receipt, as
// one its own intent reached, and the after reads that follow name nothing, though their cursor's
// event began before the Retry's transaction.
func TestARetryTheSessionsFailureReceiptSettlesIsNamedOnce(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "Please look at the pool.", target: &target, at: at.Add(-time.Minute)})
	f.messageCreated(message)
	f.ownMessage(message)
	f.settleMessage(message, 1, "failed", at.Add(-time.Minute+time.Second))
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindMessage, ID: message.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("control: the reader's list holds the message whose only attempt failed")
	}
	cursor := f.position(t)
	retried := at.Add(time.Second)
	f.retryMessage(message, 2, retried)
	const refused = "the session refused the send"
	f.exec(`update message_deliveries set state = 'failed', error = $2, session_id = $3 where message_id = $1 and attempt = 2`,
		message.ID, refused, answersReader)
	f.event(message.owner, "message.delivery", reader, model.MessageDeliveryEventPayload{
		MessageID: message.ID, Attempt: 2, Delivery: "steer", SessionID: answersReader, State: "failed", Error: refused,
	}, at.Add(2*time.Second))
	f.exec(`
		update delivery_intents set state = 'failed', last_error = $2, settled_at = $3, next_attempt_at = null
		where post_kind = 'message' and post_id = $1 and attempt = 2
	`, message.ID, refused, at.Add(3*time.Second))
	f.unnamedEventAt(at)
	f.send()
	f.catchUp(t)
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("control: the reader's list holds the message whose Retry the session failed")
	}

	first := f.requireNamedThenQuiet(t, cursor, nil, []model.SessionAnswerRef{ref})
	if !first.Next.CreatedAt.Before(retried) {
		t.Fatalf("the next cursor's event was created at %v, want before the Retry at %v", first.Next.CreatedAt, retried)
	}
}

// The list reads whether a mention's attempt is still pending, never its intent's state: another
// sender that settles the attempt first, failed, writes the attempt and its comment.delivery
// receipt in one transaction, and the first after read names the comment removed, at that receipt.
// The relay then settles the intent with no event, after that receipt, which changes nothing the
// list holds: the full read lacks the comment before that settlement and after it, and the after
// reads that follow name nothing.
func TestAnIntentSettledAfterAnotherSendersReceiptChangesNothing(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute)
	mention := f.mentionedComment("AN-3", "@session-reader, the shard moved.", target, at, &at,
		issueOwner("AN-3").topic("comment.created"), roleTopic)
	f.ownMention(mention, "comment.created")
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: mention.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("control: the reader's list lacks the mention while its attempt is pending")
	}
	cursor := f.position(t)
	const refused = "the session refused the send"
	f.exec(`
		update comment_deliveries set state = 'failed', session_id = $3, error = $4
		where comment_id = $1 and target = $2 and attempt = 1
	`, mention.ID, target, answersReader, refused)
	f.event(mention.owner, "comment.delivery", alice, model.CommentDeliveryEventPayload{
		CommentID: mention.ID, Target: target, Attempt: 1, Delivery: "steer", SessionID: new(answersReader), State: "failed", Error: refused,
	}, at.Add(time.Second))
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("the reader's list holds the mention whose attempt another sender failed, while its intent is pending")
	}

	first := f.changesSince(t, answersReader, cursor)
	if len(first.Changed) != 0 || !slices.Equal(first.Removed, []model.SessionAnswerRef{ref}) {
		t.Fatalf("the after read names %v changed and %v removed, want only the mention %s removed", first.Changed, first.Removed, mention.ID)
	}
	f.exec(`
		update delivery_intents set state = 'failed', last_error = $2, settled_at = now(), next_attempt_at = null
		where post_id = $1
	`, mention.ID, refused)
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("the reader's list holds the mention once its intent settled")
	}
	f.requireQuiet(t, first.Next)
}

// An older build's mention writes the comment's event and the mention's first attempt, pending,
// and no delivery intent; the outbox adopts the attempt later, inserting its intent in a
// transaction of its own, with no event. That intent is no source of the list: while the attempt
// is pending, the full read lacks the comment, as it lacks any attempt no session took, and an
// after read names nothing. Once the relay settles the attempt sent, with its receipt, the first
// after read names the comment changed, and the after reads that follow name nothing.
func TestAnAdoptedIntentListsNothingUntilItsAttemptIsTaken(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-2 * time.Minute)
	comment := f.comment(fixtureComment{issue: "AN-3", author: alice, body: "@session-reader, the shard moved.", at: at})
	f.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, comment.ID, target)
	f.commentCreated(comment, roleTopic)
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at)
		values ($1, $2, 1, 'steer', 'pending', $3)
	`, comment.ID, target, at)
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("control: the reader's list holds the mention whose older build's attempt is pending")
	}
	cursor := f.position(t)
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id, created_at)
		select 'comment', $1::uuid, $2, 1, e.id, $3, 'mention', 'steer', $4, $5
		from events e where e.type = 'comment.created' and e.payload->>'id' = $1::text
	`, comment.ID, target, answersReader, model.CommentMentionIdempotencyKey(comment.ID, target, "steer"), at.Add(time.Minute))
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("the reader's list holds the mention while its adopted attempt is pending")
	}
	adopted := f.changesSince(t, answersReader, cursor)
	if len(adopted.Changed) != 0 || len(adopted.Removed) != 0 {
		t.Fatalf("the after read names %v changed and %v removed once the attempt is adopted, want nothing", adopted.Changed, adopted.Removed)
	}
	f.settleMention(comment, 1, "sent", time.Now())
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("control: the reader's list lacks the mention its adopted attempt delivered")
	}

	f.requireNamedThenQuiet(t, adopted.Next, []model.SessionAnswerRef{ref}, nil)
}

// A Retry that supersedes a mention's own pending attempt writes, in one transaction, that attempt
// failed with its comment.delivery receipt, and the Retry's attempt, pending, with its intent and
// no event. The comment leaves the reader's list at the superseded attempt's receipt, whatever the
// state of that attempt's intent, and the Retry's pending attempt does not list it: the first after
// read names it removed, and the after reads that follow name nothing.
func TestARetryThatSupersedesAPendingAttemptRemovesItsCommentOnce(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute)
	mention := f.mentionedComment("AN-3", "@session-reader, the shard moved.", target, at, &at,
		issueOwner("AN-3").topic("comment.created"), roleTopic)
	f.ownMention(mention, "comment.created")
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: mention.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("control: the reader's list lacks the mention while its own attempt is pending")
	}
	cursor := f.position(t)
	superseded := time.Now()
	const supersededError = "not sent: a later attempt of this mention superseded it"
	f.exec(`
		update comment_deliveries set state = 'failed', error = $3
		where comment_id = $1 and target = $2 and attempt = 1
	`, mention.ID, target, supersededError)
	f.event(mention.owner, "comment.delivery", alice, model.CommentDeliveryEventPayload{
		CommentID: mention.ID, Target: target, Attempt: 1, Delivery: "steer", State: "failed", Error: supersededError,
	}, superseded)
	f.retryMention(mention, 2, superseded)
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("the reader's list holds the mention once a Retry superseded its pending attempt")
	}

	f.requireNamedThenQuiet(t, cursor, nil, []model.SessionAnswerRef{ref})
}

// The session's error callback fails a message's own attempt, writing the attempt failed and the
// session's message.delivery receipt in one transaction, while the attempt's intent is still
// pending; the session then replies in the same send, which moves the attempt from failed to sent
// with the reply. This build's reply commits its sent receipt too (api's
// TestASuccessorsReplyAfterAFailureIsNamedInTheFailedSessionsAfterRead); the fixture writes an
// older build's reply, which appends no receipt, only the reply's message.answered. The full read
// lists the message from that reply, and lacks it before (the control), and the first after read
// from a cursor taken before the reply names it changed once, by the reply's event, which names the
// message it answers; the after reads that follow name nothing.
func TestAReplyAfterTheSessionsFailureReceiptNamesItsMessageOnce(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute)
	message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "Please look at the pool.", target: &target, at: at})
	f.messageCreated(message)
	f.ownMessage(message)
	const failure = "the session could not take the message"
	f.exec(`update message_deliveries set state = 'failed', error = $2, session_id = $3 where message_id = $1 and attempt = 1`,
		message.ID, failure, answersReader)
	f.event(message.owner, "message.delivery", reader, model.MessageDeliveryEventPayload{
		MessageID: message.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader, State: "failed", Error: failure,
	}, at.Add(time.Second))
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindMessage, ID: message.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("control: the reader's list holds the message whose attempt the session failed")
	}
	cursor := f.position(t)
	reply := f.message(fixtureMessage{issue: "AN-1", author: reader, body: "Looked: the pool holds 40.", inReplyTo: message, at: time.Now()})
	f.exec(`update message_deliveries set state = 'sent', error = null, reply_id = $2 where message_id = $1 and attempt = 1`,
		message.ID, reply.ID)
	f.messageCreated(reply)
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("control: the reader's list lacks the message its reply answered")
	}

	f.requireNamedThenQuiet(t, cursor, []model.SessionAnswerRef{ref}, nil)
}

// The same for a mention: the session's error callback fails a mention's own attempt with its
// comment.delivery receipt while the intent is still pending, and the session then answers the
// mention in the same send, which moves the attempt from failed to sent with the reply. The fixture
// writes an older build's reply, which appends no receipt, only the reply's comment.answered, whose
// answers names the comment. The walk reads that event as the session's own, so the first after
// read from a cursor taken before the reply names the comment changed once, as the full read then
// renders it, and the after reads that follow name nothing.
func TestAReplyAfterTheSessionsFailureReceiptNamesItsMentionOnce(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute)
	mention := f.mentionedComment("AN-3", "@session-reader, the shard moved.", target, at, &at,
		issueOwner("AN-3").topic("comment.created"), roleTopic)
	f.ownMention(mention, "comment.created")
	const failure = "the session could not take the mention"
	f.exec(`
		update comment_deliveries set state = 'failed', error = $3, session_id = $4
		where comment_id = $1 and target = $2 and attempt = 1
	`, mention.ID, target, failure, answersReader)
	f.event(mention.owner, "comment.delivery", reader, model.CommentDeliveryEventPayload{
		CommentID: mention.ID, Target: target, Attempt: 1, Delivery: "steer", SessionID: new(answersReader), State: "failed", Error: failure,
	}, at.Add(time.Second))
	f.send()
	f.catchUp(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: mention.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("control: the reader's list holds the mention whose attempt the session failed")
	}
	cursor := f.position(t)
	replied := time.Now()
	reply := f.comment(fixtureComment{issue: "AN-3", author: reader, body: "Moved it back.", replyTo: mention, at: replied})
	f.exec(`
		update comment_deliveries set state = 'sent', error = null, reply_id = $3
		where comment_id = $1 and target = $2 and attempt = 1
	`, mention.ID, target, reply.ID)
	f.event(reply.owner, "comment.answered", reader, f.commentPayload(reply), replied, roleTopic)
	f.send()
	if item, ok := f.rendered(t, answersReader)[ref]; !ok || item.Relation != model.SessionAnswerRelationMentionedYou {
		t.Fatalf("control: the reader's list holds the mention as %+v (listed %t) once the reader answered it, want it %s",
			item, ok, model.SessionAnswerRelationMentionedYou)
	}

	f.requireNamedThenQuiet(t, cursor, []model.SessionAnswerRef{ref}, nil)
}

// A person's event the outbox has not published for longer than Window, whose rows may still grow,
// holds a position's Unsettled at its time, but an after read re-reads the session's rows from no
// earlier than Window before its cursor's event: a comment whose row addresses the reader before
// then, which the full read over the oldest window renders (the control), is not named changed.
func TestAnAfterReadReReadsLatePublicationsOnlyWithinTheWindow(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	stuck := f.comment(fixtureComment{issue: "AN-3", author: bob, body: "Shard 3 is stuck.", at: time.Now().Add(-Window - 8*time.Hour)})
	f.commentCreated(stuck, roleTopic)
	f.exec(`update events set published_at = null where type = 'comment.created' and payload->>'id' = $1`, stuck.ID)
	older := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Shard 2 is back.", at: time.Now().Add(-Window - 4*time.Hour)})
	f.commentCreated(older, agentTopic(answersReader))
	// The newest event, so the cursor's event is of now.
	f.exec(`
		insert into events (seq, type, actor, payload, notify, published_at)
		values (0, 'test.unnamed', '{"kind": "system", "id": "test"}', '{}', false, now())
	`)
	f.send()
	cursor := f.position(t)
	if cursor.Unsettled.IsZero() || !cursor.Unsettled.Before(older.CreatedAt) {
		t.Fatalf("control: the position %+v names no unsettled publication older than the comment of %s", cursor, older.CreatedAt)
	}
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: older.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("control: the full read over the oldest window lacks the comment published before the window")
	}

	change := f.changesSince(t, answersReader, cursor)
	for _, item := range change.Changed {
		if item.Kind == ref.Kind && item.ID == ref.ID {
			t.Fatalf("the after read names the comment of %s changed, published %s before its cursor's event, more than Window", older.CreatedAt, time.Since(older.CreatedAt).Round(time.Hour))
		}
	}
}

// A mention delivered after the cursor brings into the reader's list a comment whose own event is
// below the cursor: its comment.delivery receipt, appended where the delivery is settled, names
// the comment and the session it reached in its payload, whoever settled it.
func TestAnAfterReadCarriesAMentionDeliveredAfterTheCursor(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	comment := f.comment(fixtureComment{issue: "AN-2", author: alice, body: "@session-reader, the pool is resized.", at: time.Now()})
	f.commentCreated(comment, roleTopic)
	f.send()
	cursor := f.position(t)
	at := time.Now()
	f.commentDelivery(comment, answersReader, "sent", at)
	reader := answersReader
	f.event(comment.owner, "comment.delivery", alice, model.CommentDeliveryEventPayload{
		CommentID: comment.ID, Target: "session:" + answersReader, Attempt: 1, Delivery: "steer", SessionID: &reader, State: "sent",
	}, at)
	f.send()

	change := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, change.Changed, model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID})
	if len(change.Changed) == 1 && change.Changed[0].Relation != model.SessionAnswerRelationMentionedYou {
		t.Fatalf("the mentioned comment's relation is %q, want %q", change.Changed[0].Relation, model.SessionAnswerRelationMentionedYou)
	}
}

// What an agent writes can reach the reader through a delivery source and still be in no list of
// the reader's, since a full read renders a person's words alone: an agent's comment that mentions
// the reader and an agent's message aimed at the reader, each written and delivered after the
// cursor, are named neither changed nor removed by the after read, as no full read renders them.
func TestAnAfterReadNamesNoAgentsWordsRemoved(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	cursor := f.position(t)
	at := time.Now()
	agent := model.Actor{Kind: "session", ID: answersAsker}
	comment := f.comment(fixtureComment{issue: "AN-2", author: agent, body: "@session-reader, the pool is resized.", at: at})
	f.commentCreated(comment, roleTopic)
	f.commentDelivery(comment, answersReader, "sent", at)
	reader := answersReader
	f.event(comment.owner, "comment.delivery", agent, model.CommentDeliveryEventPayload{
		CommentID: comment.ID, Target: "session:" + answersReader, Attempt: 1, Delivery: "steer", SessionID: &reader, State: "sent",
	}, at)
	target := "session:" + answersReader
	message := f.message(fixtureMessage{author: agent, body: "Resize the pool.", target: &target, at: at})
	f.messageCreated(message)
	f.messageDelivery(message, answersReader, "steer", "sent", at)
	f.send()

	change := f.changesSince(t, answersReader, cursor)
	if len(change.Changed) != 0 || len(change.Removed) != 0 {
		t.Fatalf("the after read names %v changed and %v removed, want neither the agent's comment %s nor its message %s",
			change.Changed, change.Removed, comment.ID, message.ID)
	}
}

// A session's reply to a mention brings the mentioned comment into its list: the reply route pins
// the mention's attempt to the session and marks it sent (api's answerCommentDelivery), and the
// reply's comment.answered event names the reply, the mentioned comment only as its answers. A
// person's comment that mentions the reviewer role, its attempt kept for the role with no session
// before the cursor, is in no list of the reader's; once the reader answers it, the full read
// renders it (the control), and the after read names it changed as the full read renders it.
func TestAnAfterReadCarriesACommentTheSessionsMentionReplyBroughtIn(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	mentioned := f.comment(fixtureComment{issue: "AN-3", author: alice, body: "@reviewer, the pool is resized.", at: time.Now()})
	f.commentCreated(mentioned, roleTopic)
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at)
		values ($1, 'role:reviewer', 1, 'steer', 'queued', $2)
	`, mentioned.ID, mentioned.CreatedAt)
	f.send()
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: mentioned.ID}
	if _, ok := f.rendered(t, answersReader)[ref]; ok {
		t.Fatal("the reader's list holds the mentioned comment before the reader answered its mention")
	}
	cursor := f.position(t)
	at := time.Now()
	reader := model.Actor{Kind: "session", ID: answersReader}
	reply := f.comment(fixtureComment{issue: "AN-3", author: reader, body: "Resized; the pool holds 40.", replyTo: mentioned, at: at})
	f.exec(`
		update comment_deliveries set session_id = $2, state = 'sent', reply_id = $3
		where comment_id = $1 and target = 'role:reviewer' and attempt = 1
	`, mentioned.ID, answersReader, reply.ID)
	f.event(reply.owner, "comment.answered", reader, f.commentPayload(reply), at, roleTopic)
	f.send()
	if _, ok := f.rendered(t, answersReader)[ref]; !ok {
		t.Fatal("the reader's list lacks the mentioned comment after the reader answered its mention")
	}

	change := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, change.Changed, ref)
}

// A session that renews another session's open approval request hands it back (ask.handed_back)
// and follows it (asks.PlanFollowAuthor) with no ask.follower_added. The hand-back's payload names
// the ask, not its thread: a person's reply in the thread, which the reader's list holds by the
// issue's route and not as an owner's (the control), is replied_on_your_ask once the reader
// follows the ask, and the after read names it and the ask's answer changed as the full read then
// renders them.
func TestAnAfterReadCarriesTheThreadOfAnAskTheSessionRenewed(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	pool := f.askNamed(t, "How large is the pool?")
	reply := f.comment(fixtureComment{issue: "AN-2", author: alice, body: "Eight is plenty.", ask: pool, at: time.Now().Add(-time.Minute)})
	f.commentCreated(reply, roleTopic, agentTopic(answersReader), agentTopic(answersAsker))
	f.send()
	answer := model.SessionAnswerRef{Kind: model.SessionAnswerKindAnswer, ID: pool.ID}
	comment := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: reply.ID}
	if item, ok := f.rendered(t, answersReader)[comment]; !ok || item.Relation == model.SessionAnswerRelationRepliedOnYourAsk {
		t.Fatalf("control: before the renewal the reader's list holds the reply as %+v (listed %t), want it listed and not as an owner's", item, ok)
	}
	cursor := f.position(t)
	f.event(pool.owner, "ask.handed_back", reader, model.NewAskEventPayload(pool.Ask, model.ReferenceChanges{}, ""), time.Now(),
		roleTopic, agentTopic(answersAsker))
	f.follow(pool, answersReader)
	f.send()
	if got := f.rendered(t, answersReader)[comment].Relation; got != model.SessionAnswerRelationRepliedOnYourAsk {
		t.Fatalf("control: after the renewal the full read renders the reply as %q, want %q", got, model.SessionAnswerRelationRepliedOnYourAsk)
	}

	change := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, change.Changed, answer, comment)
}

// A cursor round-trips: the cursor a position writes parses back to that position, with and
// without an unsettled publication, and a text no position writes is refused.
func TestACursorParsesBackToItsPosition(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 3, 4, 5, 678901000, time.UTC)
	for _, position := range []Position{
		{},
		{ID: 41, CreatedAt: at},
		{ID: 41, CreatedAt: at, Unsettled: at.Add(-time.Minute)},
	} {
		parsed, err := ParseCursor(position.Cursor())
		if err != nil || parsed != position {
			t.Errorf("cursor %q parses to %+v (%v), want %+v", position.Cursor(), parsed, err, position)
		}
	}
	for _, legacy := range []string{"0.0", "41.1797735845678901", "41.1797735845678901.1797735785678901"} {
		if parsed, err := ParseCursor(legacy); !errors.Is(err, ErrCursorStale) {
			t.Errorf("legacy cursor %q parses to %+v (%v), want ErrCursorStale", legacy, parsed, err)
		}
	}
	for _, malformed := range []string{
		"", "41", "41.", ".5", "41.x", "-1.5", "01.5", "41.5.", "41.5.6.7", "41.5.0", " 41.5",
		"9223372036854775808.5", "41.9223372036854775808", "41.5.9223372036854775808",
		"r1:", "r1:41", "r1:01.5", "r1:41.x", "r1:41.5.0", "r1:r1:41.5", "r2:41.5",
		"r1:9223372036854775808.5", "r1:41.9223372036854775808", "r1:41.5.9223372036854775808",
	} {
		if parsed, err := ParseCursor(malformed); !errors.Is(err, ErrCursorMalformed) {
			t.Errorf("cursor %q parses to %+v (%v), want ErrCursorMalformed", malformed, parsed, err)
		}
	}
}

// touchedItemIndexes are the indexes an after read's render may read events through: each kind's
// index of its events' payload ids (touchedEvents), the asks' own for answer_events too, and the
// session's failed receipts (failed_receipt_ids). The comment arm's type matches
// events_comment_state's predicate as well as events_comment_created_id's, so it may take either.
var touchedItemIndexes = []string{
	askPayloadIndex, "events_comment_created_id", "events_comment_state", "events_message_state",
	"events_session_failed_message_deliveries",
}

// readsTheTouchedItemsByID holds plan, a plan of an after read's render or of its reach, to reading
// events only by the ids of the touched items (touchedItemIndexes) and the event of each of their
// intents by its id (isOwnWriteProbe), never the session's window through its rows, and every
// relation under an index condition. Each failure names subject and prints the plan through
// t.Errorf, which is what a control reads (explaintest.RequireControlFails).
func readsTheTouchedItemsByID(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		// A Bitmap Index Scan names its index and no relation; each index of events is named events_.
		onEvents := node.Relation == "events" || strings.HasPrefix(node.Index, "events_")
		if node.Index == "" || !onEvents {
			continue
		}
		if !slices.Contains(touchedItemIndexes, node.Index) && !isOwnWriteProbe(node) {
			t.Errorf("%s reads events by %s, want a read by the touched items' ids through one of %v:\n%s",
				subject, node, touchedItemIndexes, plan)
		}
	}
	requireKeyedAnswersPlan(t, plan, subject)
}

// An after read renders the items it touched by their ids, so its cost follows what changed
// rather than the session's window: under the generic plan a prepared statement settles on and
// under the plan made for its values, both run, the render and the reach read events only through
// the indexes of the touched items' payload ids, and the event of each of their intents by its id
// (readsTheTouchedItemsByID), over the answers fixture, whose window holds 4,000 events delivered
// to other sessions and the reader's own deliveries of a week. The control is the full read (query),
// which reads the session's window through its rows of event_recipients and each row's event by its
// primary key: the same check must fail on it.
func TestAnAfterReadRendersTheTouchedItemsByTheirIDs(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	since := time.Now().Add(-7 * 24 * time.Hour)
	comments := []string{f.items.onIssue.ID, f.items.mention.ID, f.items.inAnswersThread.ID}
	messages := []string{f.items.onIssueMessage.ID, f.items.aimed.ID}
	touched := []any{
		answersReader, since,
		[]string{f.items.answered.ID, f.items.declined.ID}, comments, messages, comments, messages,
		serverVisibility,
	}
	full := []any{answersReader, since, serverVisibility}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"an after read's render", renderQuery, touched, false},
		{"an after read's render with command outcomes", commandRenderQuery, touched, false},
		{"an after read's reach", reachQuery, touched, false},
		{"an after read's reach with command outcomes", commandReachQuery, touched, false},
		{"the full read", query, full, true},
	} {
		parameters, literals := benchtime.PreparedArguments(t, text.name, text.arguments...)
		for _, plan := range []struct {
			name string
			plan json.RawMessage
		}{
			{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("after_read_%d", number),
				text.statement, parameters, literals, "set local enable_seqscan = off")},
			{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, text.statement,
				[]string{"set local enable_seqscan = off"}, text.arguments...)},
		} {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of the session's window from a read of the touched items",
					plan.plan, func(t testing.TB) { readsTheTouchedItemsByID(t, plan.plan, subject) })
				continue
			}
			readsTheTouchedItemsByID(t, plan.plan, subject)
		}
	}
}

// intentsIndex is the index the list reads a session's delivery intents through: by their target,
// then their created_at.
const intentsIndex = "delivery_intents_session_target"

// readsTheSessionsIntentsByTheirIndex holds plan to reading delivery_intents only through
// intentsIndex, under an index condition that names the target and bounds created_at from below,
// so the read takes the session's own intents from a time on and no other session's. Each failure
// names subject and prints the plan through t.Errorf, which is what a control reads
// (explaintest.RequireControlFails).
func readsTheSessionsIntentsByTheirIndex(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	reads := 0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Index == "" || node.Relation != "delivery_intents" && !strings.HasPrefix(node.Index, "delivery_intents") {
			continue
		}
		reads++
		if node.Index != intentsIndex || !explaintest.CondNamesFirstKey(node.IndexCond, "target") || !strings.Contains(node.IndexCond, "created_at >=") {
			t.Errorf("%s reads delivery_intents by %s on `%s`, want a read of %s whose condition names the target and bounds created_at from below:\n%s",
				subject, node, node.IndexCond, intentsIndex, plan)
		}
	}
	if reads == 0 {
		t.Errorf("%s reads delivery_intents through no index:\n%s", subject, plan)
	}
}

// The list reads the session's delivery intents by that session and from an hour before its window
// on, never the pending intents of every session: each intent arm of the full read
// (pendingIntents), with command outcomes and without, reads delivery_intents through intentsIndex
// alone, by an index condition that names the target and bounds created_at from below
// (readsTheSessionsIntentsByTheirIndex), under the generic plan and under the plan for its values,
// both run, with sequential scans off and 400 pending intents of each post kind of 20 other
// sessions in the table. The control is a read whose intent arms read every session's pending
// intents, through which one session's long-pending intent would widen every session's read: the
// same check must fail on it.
func TestTheListReadsTheSessionsIntentsThroughTheirIndex(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, created_at)
		select k.post_kind, gen_random_uuid(), 'session:' || s.session, 1, s.session, k.reason, 'steer', gen_random_uuid()::text,
		       now() - make_interval(mins => n)
		from generate_series(1, 400) n
		cross join lateral (select 'session-noise-' || lpad((n % 20)::text, 2, '0') as session) s
		cross join (values ('comment', 'mention'), ('message', 'direct'), ('broadcast', 'broadcast')) k (post_kind, reason)
	`)
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `analyze delivery_intents`); err != nil {
		t.Fatalf("analyze delivery_intents: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	list := []any{answersReader, time.Now().Add(-Window), serverVisibility}
	const sessionsIntents = "where i.target = 'session:' || $1 and "
	if arms := strings.Count(query, sessionsIntents); arms != 2 {
		t.Fatalf("the read names %d reads of the session's intents, want its two intent arms", arms)
	}
	everySession := strings.ReplaceAll(query, sessionsIntents, "where i.state = 'pending' and i.target like 'session:%' and ")
	for number, text := range []struct {
		name, statement string
		control         bool
	}{
		{"the read", query, false},
		{"the read with command outcomes", commandQuery, false},
		{"a read of every session's pending intents", everySession, true},
	} {
		parameters, literals := benchtime.PreparedArguments(t, text.name, list...)
		for _, plan := range []struct {
			name string
			plan json.RawMessage
		}{
			{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("list_intents_%d", number),
				text.statement, parameters, literals, "set local enable_seqscan = off")},
			{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, text.statement,
				[]string{"set local enable_seqscan = off"}, list...)},
		} {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of every session's pending intents from a read of the session's",
					plan.plan, func(t testing.TB) { readsTheSessionsIntentsByTheirIndex(t, plan.plan, subject) })
				continue
			}
			readsTheSessionsIntentsByTheirIndex(t, plan.plan, subject)
		}
	}
}

func readsPublishedEventsThroughBoundedIndexes(t testing.TB, plan json.RawMessage, subject string, hasCursor bool, maxRows int) float64 {
	t.Helper()
	index, firstKey := "events_person_words_with_declines", "created_at"
	if hasCursor {
		index, firstKey = "events_person_words_published", "published_at"
	}
	reads := 0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Index != index || node.Loops == 0 {
			continue
		}
		reads++
		if !explaintest.CondNamesFirstKey(node.IndexCond, firstKey) || !strings.Contains(node.IndexCond, firstKey+" >=") {
			t.Errorf("%s reads published events by %s on `%s`, want an index lower bound on %s:\n%s",
				subject, node, node.IndexCond, firstKey, plan)
		}
		if hasCursor && (!strings.Contains(node.IndexCond, "> ROW(") || !strings.Contains(node.IndexCond, "event_id")) {
			t.Errorf("%s reads published events by %s on `%s`, want the catch-up cursor's (published_at, event_id) lower bound in the index condition:\n%s",
				subject, node, node.IndexCond, plan)
		}
		if node.Rows == 0 {
			t.Errorf("%s reads no published candidates through %s, so its measured rows prove no bound:\n%s", subject, index, plan)
		}
	}
	if reads == 0 {
		t.Errorf("%s executes no published-event read through %s:\n%s", subject, index, plan)
	}
	var rowsRead float64
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation == "events" {
			rowsRead += read.RowsRead
		}
	}
	if rowsRead > float64(maxRows) {
		t.Errorf("%s reads %.0f event rows, want at most %d rather than the published history:\n%s", subject, rowsRead, maxRows, plan)
	}
	return rowsRead
}

func TestAnAfterReadReadsPublishedEventsThroughBoundedIndexes(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := t.Context()
	at := f.now.Add(30 * 24 * time.Hour)
	f.exec(`
		with noise as (
			select case when n <= 512
			       then $1::timestamptz - interval '48 hours' - make_interval(mins => n)
			       else $1::timestamptz - make_interval(mins => n - 512) end as at
			from generate_series(1, 520) n
		)
		insert into events (seq, type, actor, payload, notify, created_at, published_at)
		select 0, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb,
		       jsonb_build_object('id', gen_random_uuid()::text), false, at, at
		from noise
	`, at)
	f.exec(`
		insert into events (seq, type, actor, payload, notify, created_at, published_at)
		values (0, 'test.unnamed', '{"kind":"system","id":"test"}', '{}', false, $1, $1)
	`, at)
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	withoutCursorBound := strings.Replace(positionQuery,
		"(e.published_at, e.id) > (k.published_at, k.event_id)", "true", 1)
	withoutWindowBounds := strings.Replace(positionQuery,
		"and e.published_at >= f.event_from and e.created_at >= f.event_from", "", 1)
	withoutUncursoredBound := strings.Replace(positionQuery,
		"\n\t\t  and e.created_at >= f.event_from", "", 1)
	for name, control := range map[string]string{
		"the catch-up cursor":       withoutCursorBound,
		"the cursored window floor": withoutWindowBounds,
		"the uncursored floor":      withoutUncursoredBound,
	} {
		if control == positionQuery {
			t.Fatalf("the control's text names no %s bound to remove", name)
		}
	}
	newest := f.newest(t)
	oldCursor, windowStart, listStart := f.now.Add(-365*24*time.Hour), at.Add(-7*24*time.Hour), at.Add(-15*time.Minute)
	for number, test := range []struct {
		name           string
		cursor, since  time.Time
		control        string
		maxRows        int
		minControlRows int
	}{
		{"a recent catch-up cursor", at.Add(-30 * time.Minute), windowStart, withoutCursorBound, 64, 512},
		{"the supported window floor", oldCursor, windowStart, withoutWindowBounds, 2048, earlierNoiseEvents},
		{"a later list start", oldCursor, listStart, withoutWindowBounds, 64, earlierNoiseEvents},
		{"no cursor and the supported window floor", time.Time{}, windowStart, withoutUncursoredBound, 2048, 0},
		{"no cursor and a later list start", time.Time{}, listStart, withoutUncursoredBound, 64, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			hasCursor := !test.cursor.IsZero()
			f.exec(`delete from event_recipients_catch_up`)
			if hasCursor {
				f.exec(`insert into event_recipients_catch_up (published_at, event_id) values ($1, 0)`, test.cursor)
			}
			f.send()
			if _, err := f.database.Pool.Exec(ctx, `analyze event_recipients_catch_up`); err != nil {
				t.Fatalf("analyze event_recipients_catch_up: %v", err)
			}
			arguments := []any{newest, test.since, serverVisibility}
			parameters, literals := benchtime.PreparedArguments(t, test.name, arguments...)
			for textNumber, text := range []struct {
				name, statement string
				control         bool
			}{
				{"the position's read", positionQuery, false},
				{"the position without its lower bound", test.control, true},
			} {
				for _, plan := range []struct {
					name string
					plan json.RawMessage
				}{
					{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection,
						fmt.Sprintf("after_read_published_%d_%d", number, textNumber), text.statement, parameters, literals,
						"set local enable_seqscan = off")},
					{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, text.statement,
						[]string{"set local enable_seqscan = off", "set local plan_cache_mode = force_custom_plan"}, arguments...)},
				} {
					subject := fmt.Sprintf("%s under %s", text.name, plan.name)
					if text.control {
						var rowsRead float64
						explaintest.RequireControlFails(t, subject, "the control",
							"a historical published-event read from a read bounded by the catch-up cursor and supported window",
							plan.plan, func(t testing.TB) {
								rowsRead = readsPublishedEventsThroughBoundedIndexes(t, plan.plan, subject, hasCursor, test.maxRows)
							})
						if rowsRead < float64(test.minControlRows) {
							t.Errorf("%s reads only %.0f event rows, want at least %d to expose the lost bound's scan:\n%s",
								subject, rowsRead, test.minControlRows, plan.plan)
						}
						continue
					}
					readsPublishedEventsThroughBoundedIndexes(t, plan.plan, subject, hasCursor, test.maxRows)
				}
			}
		})
	}
}

// An after read runs its render and its reach under their generic plans from a connection's first
// read, so the connection plans each once, which a read of a few touched items would otherwise pay
// several times its run for on each of a connection's first five reads: two after reads that touch
// a comment, on a pool of one connection, leave each of the two statements with two generic plans
// and no custom one (pg_prepared_statements, the connection's own prepared statements).
func TestAnAfterReadRunsItsRenderUnderTheGenericPlan(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	single := storetest.SingleConnection(t, f.database)
	ctx := context.Background()
	cursor := f.position(t)
	f.editComment(f.items.onIssue, "The queue needs two indexes.", time.Now(), agentTopic(answersReader))
	f.send()
	for read := range 2 {
		change, err := Changes(ctx, single.Pool, *model.ServerViewer, answersReader, cursor, f.newest(t), time.Now().Add(-7*24*time.Hour), false)
		if err != nil {
			t.Fatalf("after read %d: %v", read+1, err)
		}
		if len(change.Changed) != 1 {
			t.Fatalf("after read %d names %v changed, want the edited comment", read+1, change.Changed)
		}
	}
	for name, statement := range map[string]string{"the render": renderQuery, "the reach": reachQuery} {
		var generic, custom int64
		if err := single.Pool.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`,
			statement).Scan(&generic, &custom); err != nil {
			t.Fatalf("read how the connection planned %s: %v", name, err)
		}
		if generic != 2 || custom != 0 {
			t.Errorf("two after reads ran %s under %d generic and %d custom plans, want 2 generic and no custom", name, generic, custom)
		}
	}
}

// An after read walks at most maxAfterEvents events past its cursor, however many ids they span:
// with that many events after the cursor, a hundred ids apart as production's are, it reads, and
// with one more it refuses the cursor as stale, so the caller reads the whole list rather than the
// log since the cursor.
func TestAnAfterReadRefusesACursorTooFarBehindTheHorizon(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	cursor := f.position(t)
	since := time.Now().Add(-7 * 24 * time.Hour)
	// The events after the cursor, each a hundred ids past the one before, of a type no arm of
	// touchedQuery reads, owned by nothing.
	sparse := func(first, count int64) {
		f.exec(`
			insert into events (id, seq, type, actor, payload, notify, published_at)
			select $1::bigint + i * 100, 0, 'test.unnamed', '{"kind": "system", "id": "test"}', '{}', false, now()
			from generate_series(0, $2::bigint - 1) i
		`, first, count)
		f.exec(`select setval('events_id_seq', $1::bigint)`, first+(count-1)*100)
		f.send()
	}
	sparse(cursor.ID+100, maxAfterEvents)
	if _, err := Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, cursor, f.newest(t), since, false); err != nil {
		t.Fatalf("an after read with %d events after its cursor: %v, want it read", maxAfterEvents, err)
	}
	sparse(f.newest(t)+100, 1)
	_, err := Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, cursor, f.newest(t), since, false)
	if !errors.Is(err, ErrCursorStale) {
		t.Fatalf("an after read with %d events after its cursor answers %v, want ErrCursorStale", maxAfterEvents+1, err)
	}
}
