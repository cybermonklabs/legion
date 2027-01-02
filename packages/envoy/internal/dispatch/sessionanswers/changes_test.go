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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	f.exec(`update event_delivery_state s set published_at = e.created_at from events e where e.id = s.id and s.published_at is null`)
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

// position is the position at the newest event, of an after read over the week it renders.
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
	change, err := Changes(context.Background(), f.database.Pool, *model.ServerViewer, session, false, after, f.newest(t), time.Now().Add(-7*24*time.Hour), false)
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
	f.exec(`select by_hand.settle($1, 'resolved', null, $2)`, ask.ID, f.encode(ask.Resolution))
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

func TestAnAfterReadCarriesARowTheCatchUpPassWroteAfterTheCursor(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{false, true} {
		for _, hasCursor := range []bool{false, true} {
			t.Run(fmt.Sprintf("marked=%t/catch-up-cursor=%t", marked, hasCursor), func(t *testing.T) {
				t.Parallel()
				f := afterReadFixture(t)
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
				storetest.WaitPastTheCatchUpMargin(t, f.database, at)
				catchUp(t, f)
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

// A holder that settles an event at its first read writes the mark and the rows after the commit, so
// a cursor taken between the two is past the event with no item of it.
func TestAnAfterReadCarriesARowSettledAfterTheCursor(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	at := time.Now().Add(-time.Second)
	comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The queue is drained.", at: at})
	f.writeEvent(recipientsEvent{owner: comment.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at})
	f.send()
	event := f.newest(t)
	ref := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID}
	if _, listed := f.rendered(t, answersReader)[ref]; listed {
		t.Fatal("control: the reader's list holds the comment before anything records the reader as its recipient")
	}
	cursor := f.position(t)

	storetest.SettleWithRows(t, f.database, event, model.PersonWordsEventTypesSQL, []storetest.RecipientRow{
		{Kind: model.RecipientKindSession, Addressee: answersReader, Reason: model.RecipientReasonRoute, Place: 1},
	})
	change := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, change.Changed, ref)
	if len(change.Removed) != 0 {
		t.Errorf("the delta after the settling removes %v, want no removals", change.Removed)
	}
}

// A row the write recorded at its event's commit was read with its event by the read that took the
// cursor. So while the catch-up pass has not yet passed a published event, which holds the
// position's Unsettled at it, an after read does not read that row again: idle after reads name
// nothing, before the catch-up pass and after it.
func TestACommitTimeRowAboveTheCatchUpCursorIsNotReadAgain(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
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
			storetest.WaitPastTheCatchUpMargin(t, f.database, at)
			catchUp(t, f)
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
				with written as (
					insert into events (seq, type, actor, payload, notify)
					values (0, 'test.unnamed', '{"kind": "system", "id": "test"}', '{}', false)
					returning id
				)
				insert into event_delivery_state (id, published_at) select id, now() from written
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

// A person's event the outbox has not published for longer than Window, whose rows may still grow,
// holds a position's Unsettled at its time, but an after read re-reads the session's rows from no
// earlier than Window before its cursor's event: a comment whose row addresses the reader before
// then, which the full read over the oldest window renders (the control), is not named changed.
func TestAnAfterReadReReadsLatePublicationsOnlyWithinTheWindow(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	stuck := f.comment(fixtureComment{issue: "AN-3", author: bob, body: "Shard 3 is stuck.", at: time.Now().Add(-Window - 8*time.Hour)})
	f.commentCreated(stuck, roleTopic)
	f.exec(`update event_delivery_state set published_at = null where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)`, stuck.ID)
	older := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Shard 2 is back.", at: time.Now().Add(-Window - 4*time.Hour)})
	f.commentCreated(older, agentTopic(answersReader))
	// The newest event, so the cursor's event is of now.
	f.exec(`
		with written as (
			insert into events (seq, type, actor, payload, notify)
			values (0, 'test.unnamed', '{"kind": "system", "id": "test"}', '{}', false)
			returning id
		)
		insert into event_delivery_state (id, published_at) select id, now() from written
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
// and follows it (asks.FollowAuthor) with no ask.follower_added. The hand-back's payload names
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
// without an unsettled publication, and a text no position writes is refused: an unprefixed cursor
// of a build before r1 as stale, anything else as malformed.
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
		"r1:", "r1:41", "r1:01.5", "r1:41.x", "r1:41.5.0", "r1:41.5.6.7", "r1:r1:41.5", "r2:41.5",
		"r1:9223372036854775808.5", "r1:41.9223372036854775808", "r1:41.5.9223372036854775808",
	} {
		if parsed, err := ParseCursor(malformed); !errors.Is(err, ErrCursorMalformed) {
			t.Errorf("cursor %q parses to %+v (%v), want ErrCursorMalformed", malformed, parsed, err)
		}
	}
}

// touchedItemIndexes are the indexes an after read's render may read events through: each kind's
// index of its events' payload ids (touchedEvents), and the asks' own for answer_events too. The
// comment arm's type matches events_comment_state's predicate as well as
// events_comment_created_id's, so it may take either.
var touchedItemIndexes = []string{
	askPayloadIndex, "events_comment_created_id", "events_comment_state", "events_message_state",
}

// readsTheTouchedItemsByID holds plan, a plan of an after read's render or of its reach, to reading
// events only by the ids of the touched items (touchedItemIndexes), the event of each of their
// intents by its id (isOwnWriteProbe), and the receipts of the touched posts at or below the
// position and after it by their posts (isReceiptLookup, isMovedReceiptLookup), never the session's
// window through its rows nor the events after the position along the primary key, and every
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
		if !slices.Contains(touchedItemIndexes, node.Index) && !isOwnWriteProbe(node) && !isReceiptLookup(node) && !isMovedReceiptLookup(node) {
			t.Errorf("%s reads events by %s, want a read by the touched items' ids through one of %v:\n%s",
				subject, node, touchedItemIndexes, plan)
		}
	}
	requireKeyedAnswersPlan(t, plan, subject)
}

// receiptsIndex is the index the reach reads the touched posts' receipts through: by the post the
// receipt's attempt delivers, then the receipt's id.
const receiptsIndex = "events_delivery_receipts"

// isReceiptLookup is whether node is a read of the receipts of a post at or below the position
// (pendingIntents, attemptKind.takenAt, failedCommandAt): a read of receiptsIndex whose condition
// names the post and bounds the id from above.
func isReceiptLookup(node explaintest.Node) bool {
	return node.Index == receiptsIndex && strings.Contains(node.IndexCond, "COALESCE") && strings.Contains(node.IndexCond, "id <=")
}

// isMovedReceiptLookup is whether node is a read of the receipts of a post after the position
// (movedAttempts): a read of receiptsIndex whose condition names the post and bounds its whole key,
// the post and the id, from below.
func isMovedReceiptLookup(node explaintest.Node) bool {
	return node.Index == receiptsIndex && strings.Contains(node.IndexCond, "COALESCE") && strings.Contains(node.IndexCond, "> ROW(")
}

// isReceiptsAfterScan is whether node is a read of the events after the position along eventsKey,
// bounded from below by the position alone (receiptsAfterThePosition).
func isReceiptsAfterScan(node explaintest.Node) bool {
	return node.Alias == "after_bound" && node.Index == eventsKey && strings.Contains(node.IndexCond, "id >")
}

// receiptsAfterThePosition is the CTE moved_attempts read from every event after the event id bound
// along events_pkey, a range bounded from below alone, which a generic plan prices at a third of
// the log: the control of the plan tests that hold moved_attempts to the moved posts' receipts
// (movedAttempts).
func receiptsAfterThePosition(bound string) string {
	return `receipts_after as materialized (
		select after_bound.type, after_bound.payload from events after_bound where after_bound.id > ` + bound + `
	), moved_attempts as (
		select distinct r.type, ` + receiptPost("r") + ` as post, r.payload->>'target' as target, r.payload->>'attempt' as attempt
		from receipts_after r
		where r.type in ('comment.delivery', 'message.delivery') and ` + receiptPost("r") + ` is not null
	), `
}

// An after read renders the items it touched by their ids, so its cost follows what changed
// rather than the session's window or the log above its positions: under the generic plan a
// prepared statement settles on and under the plan made for its values, both run, the render as of
// the newest event and the reach as of a cursor as far back as an after read walks, from no window's
// start, read events only through the indexes of the touched items' payload ids, the event of each
// of their intents by its id, and the receipts of a touched post by its post
// (readsTheTouchedItemsByID), and each reads the receipts at or below its position and after it
// by their post (isReceiptLookup, isMovedReceiptLookup) and the touched events' rows of
// event_recipients by event (readsTheTouchedEventsRecipientsByEvent), over the answers fixture, whose window
// holds 4,000 events delivered to other sessions and the reader's own deliveries of a week. The
// controls must fail the same check: the full read (query), which reads the session's window
// through its rows of event_recipients and each row's event by its primary key, and the render that
// reads the events after its position along the primary key (receiptsAfterThePosition).
func TestAnAfterReadRendersTheTouchedItemsByTheirIDs(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)
	since := time.Now().Add(-7 * 24 * time.Hour)
	comments := []string{f.items.onIssue.ID, f.items.mention.ID, f.items.inAnswersThread.ID}
	messages := []string{f.items.onIssueMessage.ID, f.items.aimed.ID}
	touched := []any{
		answersReader, since,
		[]string{f.items.answered.ID, f.items.declined.ID}, comments, messages, comments, messages,
		serverVisibility,
	}
	newest := f.newest(t)
	rendered := append(slices.Clone(touched), newest)
	reached := append(slices.Clone(touched), newest-maxAfterEvents)
	reached[1] = unbounded
	full := []any{answersReader, since, serverVisibility}
	scansAfterItsPosition := strings.Replace(renderQuery, movedAttempts(touchedFilter.movedPosts, "$9"), receiptsAfterThePosition("$9"), 1)
	if scansAfterItsPosition == renderQuery {
		t.Fatal("the render names no read of its touched posts' receipts after its position to replace")
	}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"an after read's render", renderQuery, rendered, false},
		{"an after read's render with command outcomes", commandRenderQuery, rendered, false},
		{"an after read's reach", reachQuery, reached, false},
		{"an after read's reach with command outcomes", commandReachQuery, reached, false},
		{"the full read", query, full, true},
		{"a render that reads the events after its position", scansAfterItsPosition, rendered, true},
	} {
		for _, plan := range afterReadPlans(t, ctx, connection, f.database.Pool, fmt.Sprintf("after_read_%d", number), text.name, text.statement, text.arguments) {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of the session's window or of the log after the position from a read of the touched items",
					plan.plan, func(t testing.TB) { readsTheTouchedItemsByID(t, plan.plan, subject) })
				continue
			}
			readsTheTouchedItemsByID(t, plan.plan, subject)
			readsTheTouchedEventsRecipientsByEvent(t, plan.plan, subject, 16)
			nodes := explaintest.Nodes(t, plan.plan)
			if !slices.ContainsFunc(nodes, isReceiptLookup) || !slices.ContainsFunc(nodes, isMovedReceiptLookup) {
				t.Errorf("%s reads the touched posts' receipts by no read of %s that names the post and bounds the id from above and one from below:\n%s",
					subject, receiptsIndex, plan.plan)
			}
		}
	}
}

// recipientsKey is the index an after read probes a touched event's rows of event_recipients
// through: by the event, then the addressee's kind and md5(addressee).
const recipientsKey = "event_recipients_key"

// readsTheTouchedEventsRecipientsByEvent holds plan, a plan of an after read's render or reach, to
// reading event_recipients only by a probe of recipientsKey for each touched event, whose
// condition names the event, never the session's rows through recipientsIndex, and to at most
// maxRows rows of it in all. Each failure names subject and prints the plan through t.Errorf,
// which is what a control reads (explaintest.RequireControlFails).
func readsTheTouchedEventsRecipientsByEvent(t testing.TB, plan json.RawMessage, subject string, maxRows float64) {
	t.Helper()
	probes := 0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Index == "" || node.Relation != "event_recipients" && !strings.HasPrefix(node.Index, "event_recipients") {
			continue
		}
		probes++
		if node.Index != recipientsKey || !explaintest.CondNamesFirstKey(node.IndexCond, "event_id") {
			t.Errorf("%s reads event_recipients by %s on `%s`, want a probe of %s by each touched event:\n%s",
				subject, node, node.IndexCond, recipientsKey, plan)
		}
	}
	if probes == 0 {
		t.Errorf("%s reads event_recipients through no index:\n%s", subject, plan)
	}
	rows := 0.0
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation == "event_recipients" {
			rows += read.RowsRead
		}
	}
	if rows > maxRows {
		t.Errorf("%s reads %.0f rows of event_recipients, want at most %.0f, those of the touched events:\n%s", subject, rows, maxRows, plan)
	}
}

// An after read reads whether a touched event reached the session by that event's own rows, so its
// cost follows the touched events, not how long the session has run: with 3,000 old rows of the
// reader's in event_recipients, from 20 to 60 days old, and one touched comment, the render from
// the floor and the reach from no window's start (unbounded), with command outcomes and without,
// under the generic plan and the plan for its values, both run, probe recipientsKey by each touched
// event and read a few rows in all (readsTheTouchedEventsRecipientsByEvent). The control, the reach
// whose test of the rows is an exists with no offset, must fail the same check under the generic
// plan, which prices a touched event as many and so hashes the session's rows from the start.
func TestAnAfterReadProbesTheTouchedEventsRecipientsByEvent(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	f.exec(`
		with old as (
			insert into events (seq, type, actor, payload, notify, created_at)
			select 0, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb,
			       jsonb_build_object('id', gen_random_uuid()::text), false, at
			from generate_series(1, 3000) n
			cross join lateral (select now() - interval '20 days' - make_interval(mins => n * 19) as at) old
			returning id, created_at
		), old_delivery as (
			insert into event_delivery_state (id, published_at) select id, created_at from old
		)
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', $1, 'route', 0, true, true, created_at from old
	`, answersReader)
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `analyze event_recipients, events`); err != nil {
		t.Fatalf("analyze event_recipients and events: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)
	comments := []string{f.items.mention.ID}
	newest := f.newest(t)
	touched := func(start any, position int64) []any {
		return []any{answersReader, start, []string{}, comments, []string{}, comments, []string{}, serverVisibility, position}
	}
	rendered, reached := touched(time.Now().Add(-7*24*time.Hour), newest), touched(unbounded, newest-maxAfterEvents)
	const probed = "\n\t\t               offset 0) and "
	hashable := strings.ReplaceAll(reachQuery, probed, ") and ")
	if hashable == reachQuery {
		t.Fatal("the reach names no probe of a touched event's rows to replace")
	}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"an after read's render", renderQuery, rendered, false},
		{"an after read's render with command outcomes", commandRenderQuery, rendered, false},
		{"an after read's reach", reachQuery, reached, false},
		{"an after read's reach with command outcomes", commandReachQuery, reached, false},
		{"a reach whose test of the rows has no offset", hashable, reached, true},
	} {
		for _, plan := range afterReadPlans(t, ctx, connection, f.database.Pool, fmt.Sprintf("recipients_probe_%d", number), text.name, text.statement, text.arguments) {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				if plan.name == "the generic plan" {
					explaintest.RequireControlFails(t, subject, "the control", "a read of the session's rows from a probe of the touched events'",
						plan.plan, func(t testing.TB) { readsTheTouchedEventsRecipientsByEvent(t, plan.plan, subject, 16) })
				}
				continue
			}
			readsTheTouchedEventsRecipientsByEvent(t, plan.plan, subject, 16)
		}
	}
}

// readsTheMovedPostsByKey holds plan, a plan of the full read as of a position, to reading the
// attempts that receipts after the position name by the posts that movedPostsQuery passes: their
// receipts through receiptsIndex by the post and the position (isMovedReceiptLookup), and never the
// events after the position along eventsKey (isReceiptsAfterScan). Each failure names subject and
// prints the plan through t.Errorf, which is what a control reads (explaintest.RequireControlFails).
func readsTheMovedPostsByKey(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	for _, node := range nodes {
		if isReceiptsAfterScan(node) {
			t.Errorf("%s reads the events after its position by %s on `%s`, want the moved posts' receipts read by post:\n%s",
				subject, node, node.IndexCond, plan)
		}
	}
	if !slices.ContainsFunc(nodes, isMovedReceiptLookup) {
		t.Errorf("%s reads no moved post's receipts through %s by the post and the position:\n%s", subject, receiptsIndex, plan)
	}
}

// readsTheEventsAfterThePositionByARange holds plan, a plan of movedPostsQuery, to reading the events
// after the position through eventsKey alone, under both ends of the range, the position and the
// newest event, and to no Seq Scan of events. Each failure names subject and prints the plan
// through t.Errorf, which is what a control reads (explaintest.RequireControlFails).
func readsTheEventsAfterThePositionByARange(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	if explaintest.SeqScansRelation(t, plan, "events") {
		t.Errorf("%s reads events by a Seq Scan:\n%s", subject, plan)
	}
	nodes := explaintest.Nodes(t, plan)
	reads := 0
	for at, node := range nodes {
		if node.Index == "" || scanAlias(nodes, at) != "after_bound" {
			continue
		}
		reads++
		if node.Index != eventsKey || !strings.Contains(node.IndexCond, "id >") || !strings.Contains(node.IndexCond, "id <=") {
			t.Errorf("%s reads the events after the position by %s on `%s`, want a read of %s bounded by the position and the newest event:\n%s",
				subject, node, node.IndexCond, eventsKey, plan)
		}
	}
	if reads == 0 {
		t.Errorf("%s reads the events after the position through no index:\n%s", subject, plan)
	}
}

// The full read as of a position (ListAsOf) reads the attempts that receipts after its position
// name by the posts those receipts carry, which movedPostsQuery reads first in the same snapshot, so
// a cached generic plan of the list prices them as an array's few whatever the log holds above the
// position: with one receipt written after the position, under the generic plan a prepared
// statement settles on and under the plan made for its values, both run, the read with command
// outcomes and without reads the moved posts' receipts by post and never the events after the
// position (readsTheMovedPostsByKey). The control, the read whose moved_attempts reads every event
// after the position along events_pkey (receiptsAfterThePosition), must fail the check. The read of
// the moved posts itself (movedPostsQuery), under its generic plan and the plan for its values, both
// run with the planner's own settings, reads events_pkey from the position to the newest event
// (readsTheEventsAfterThePositionByARange); its control, the range bounded below alone, must fail.
func TestAFullReadAsOfAPositionReadsTheMovedPostsByKey(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	position := f.newest(t)
	f.exec(`
		with written as (
			insert into events (seq, type, actor, payload, notify, created_at)
			values (0, 'comment.delivery', '{"kind":"system","id":"relay"}',
			        jsonb_build_object('comment_id', $1::text, 'target', 'session:' || $2::text, 'attempt', 1,
			                           'delivery', 'btw', 'session_id', $2::text, 'state', 'sent'),
			        false, now())
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written
	`, f.items.mention.ID, answersReader)
	f.send()
	moved, err := movedAfter(ctx, f.database.Pool, position)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(moved, []string{f.items.mention.ID}) {
		t.Fatalf("the posts moved after the position are %v, want the mention %s alone", moved, f.items.mention.ID)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)
	since := time.Now().Add(-Window)
	asOf := []any{answersReader, since, serverVisibility, position, moved}
	scansAfterItsPosition := strings.Replace(asOfQuery, movedAttempts(asOfFilter.movedPosts, "$4"), receiptsAfterThePosition("$4"), 1)
	if scansAfterItsPosition == asOfQuery {
		t.Fatal("the read names no read of the moved posts' receipts to replace")
	}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"the read as of a position", asOfQuery, asOf, false},
		{"the read with command outcomes as of a position", commandAsOfQuery, asOf, false},
		{"a read that reads the events after its position", scansAfterItsPosition, asOf[:4], true},
	} {
		for _, plan := range afterReadPlans(t, ctx, connection, f.database.Pool, fmt.Sprintf("moved_posts_%d", number), text.name, text.statement, text.arguments) {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of the log after the position from a read of the moved posts",
					plan.plan, func(t testing.TB) { readsTheMovedPostsByKey(t, plan.plan, subject) })
				continue
			}
			readsTheMovedPostsByKey(t, plan.plan, subject)
		}
	}
	boundedBelow := strings.Replace(movedPostsQuery, " and after_bound.id <= (select max(newest.id) from events newest)", "", 1)
	if boundedBelow == movedPostsQuery {
		t.Fatal("the read of the moved posts names no upper bound to remove")
	}
	for number, text := range []struct {
		name, statement string
		control         bool
	}{
		{"the read of the moved posts", movedPostsQuery, false},
		{"a read of the moved posts bounded below alone", boundedBelow, true},
	} {
		for _, plan := range []afterReadPlan{
			{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("moved_posts_read_%d", number),
				text.statement, []string{"bigint"}, []string{fmt.Sprint(position)})},
			{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, text.statement, nil, position)},
		} {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a range bounded below alone from one bounded at both ends",
					plan.plan, func(t testing.TB) { readsTheEventsAfterThePositionByARange(t, plan.plan, subject) })
				continue
			}
			readsTheEventsAfterThePositionByARange(t, plan.plan, subject)
		}
	}
}

// afterReadPlan is a plan of an after read's statement, named for the planning that made it.
type afterReadPlan struct {
	name string
	plan json.RawMessage
}

// afterReadPlans is statement's plans for arguments with sequential scans off, both run: the
// generic plan a prepared statement settles on, prepared on connection as prepared, and the plan
// made for the values on pool. benchtime writes no literal of an unbounded start ($2, unbounded),
// so the generic plan's is -infinity.
func afterReadPlans(t *testing.T, ctx context.Context, connection explaintest.Session, pool explaintest.Beginner, prepared, name, statement string, arguments []any) []afterReadPlan {
	t.Helper()
	literalArguments := slices.Clone(arguments)
	fromNoStart := literalArguments[1] == unbounded
	if fromNoStart {
		literalArguments[1] = time.Time{}
	}
	parameters, literals := benchtime.PreparedArguments(t, name, literalArguments...)
	if fromNoStart {
		literals[1] = "'-infinity'::timestamptz"
	}
	return []afterReadPlan{
		{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, prepared, statement, parameters, literals, "set local enable_seqscan = off")},
		{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, pool, statement, []string{"set local enable_seqscan = off"}, arguments...)},
	}
}

// failedReceiptAlias is the alias under which an after read reads the failed receipts of the
// messages it touched (failedReceiptIDs).
const failedReceiptAlias = "failed_receipt"

// scanAlias is the alias of the relation the scan nodes[at] reads: its own, or, for a Bitmap Index
// Scan and a BitmapAnd or BitmapOr above it, that of the Bitmap Heap Scan they feed.
func scanAlias(nodes []explaintest.Node, at int) string {
	for at >= 0 && strings.HasPrefix(nodes[at].Type, "Bitmap") && nodes[at].Type != "Bitmap Heap Scan" {
		at = nodes[at].Parent
	}
	if at < 0 {
		return ""
	}
	return nodes[at].Alias
}

// readsTheTouchedMessagesFailedReceipts holds plan, an after read's with command outcomes, to
// reading the session's failed receipts by the touched messages alone: under failedReceiptAlias,
// through receiptsIndex by an index condition that names the message and bounds the id from above
// (isReceiptLookup), at most maxRows rows in all, and never through
// events_session_failed_message_deliveries, keyed by the session and the time, which from no
// window's start reads every failed receipt the session wrote. Each failure names subject and
// prints the plan through t.Errorf, which is what a control reads (explaintest.RequireControlFails).
func readsTheTouchedMessagesFailedReceipts(t testing.TB, plan json.RawMessage, subject string, maxRows float64) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	lookups, rows := 0, 0.0
	for at, node := range nodes {
		if node.Index == "events_session_failed_message_deliveries" {
			t.Errorf("%s reads failed receipts by %s on `%s`, want the touched messages' receipts read through %s:\n%s",
				subject, node, node.IndexCond, receiptsIndex, plan)
		}
		if scanAlias(nodes, at) != failedReceiptAlias {
			continue
		}
		if node.Relation != "" {
			rows += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		}
		if node.Index == "" {
			continue
		}
		lookups++
		if !isReceiptLookup(node) {
			t.Errorf("%s reads the touched messages' failed receipts by %s on `%s`, want a read of %s whose condition names the message and bounds the id from above:\n%s",
				subject, node, node.IndexCond, receiptsIndex, plan)
		}
	}
	if lookups == 0 {
		t.Errorf("%s reads no failed receipt through an index under the alias %s:\n%s", subject, failedReceiptAlias, plan)
	}
	if rows > maxRows {
		t.Errorf("%s reads %.0f rows of the touched messages' receipts, want at most %.0f:\n%s", subject, rows, maxRows, plan)
	}
}

// An after read with command outcomes reads the failed receipts of the messages it touched by those
// messages, so its cost follows them, not how long the session has run: with 3,000 failed receipts
// of the reader's from one to five months old, before any window, and one touched command whose
// attempt the reader failed with the stopped error, the render as of the newest event and the reach
// as of it from no window's start, under the generic plan and under the plan for its values, both
// run, read failed receipts only through receiptsIndex by the touched message and at or below the
// position, a few rows in all (readsTheTouchedMessagesFailedReceipts). The control, the reach with
// the full read's read of the session's failed receipts by the session and their time, narrowed to
// the touched messages by their payloads' message_id, which from no window's start reads every
// failed receipt of the session's, must fail the same check.
func TestAnAfterReadReadsTheFailedReceiptsOfTheMessagesItTouched(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	f.exec(`
		with written as (
			insert into events (seq, type, actor, payload, notify, created_at)
			select 0, 'message.delivery', $1::jsonb,
			       jsonb_build_object('message_id', gen_random_uuid()::text, 'attempt', 1, 'delivery', 'steer',
			                          'session_id', $2::text, 'state', 'failed', 'error', 'The listener could not be reached.'),
			       false, at
			from generate_series(1, 3000) n
			cross join lateral (select now() - interval '30 days' - make_interval(hours => n) as at) old
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written
	`, f.encode(reader), answersReader)
	target := "session:" + answersReader
	at := time.Now()
	command := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.commandDelivery(command, 1, commandAttempt{
		mode: "steer", state: "failed", failure: stoppedBeforeCommand, acceptedAt: new(at.Add(time.Second)), receiptAt: at.Add(2 * time.Second),
	})
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)
	messages := []string{command.ID}
	newest := f.newest(t)
	touched := func(start any) []any {
		return []any{answersReader, start, []string{}, []string{}, messages, []string{}, messages, serverVisibility, newest}
	}
	sessionsFailedReceipts := strings.Replace(commandReachQuery, failedReceiptIDs(touchedFilter.failedMessages, "$9"),
		failedReceiptIDs("", "$9")+` and e.payload->>'message_id' = any($5::text[])`, 1)
	if sessionsFailedReceipts == commandReachQuery {
		t.Fatal("the reach names no read of its touched messages' failed receipts to replace")
	}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"an after read's render with command outcomes", commandRenderQuery, touched(time.Now().Add(-7 * 24 * time.Hour)), false},
		{"an after read's reach with command outcomes", commandReachQuery, touched(unbounded), false},
		{"a reach that reads the session's failed receipts", sessionsFailedReceipts, touched(unbounded), true},
	} {
		for _, plan := range afterReadPlans(t, ctx, connection, f.database.Pool, fmt.Sprintf("failed_receipts_%d", number), text.name, text.statement, text.arguments) {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of the session's failed receipts from a read of the touched messages'",
					plan.plan, func(t testing.TB) { readsTheTouchedMessagesFailedReceipts(t, plan.plan, subject, 8) })
				continue
			}
			readsTheTouchedMessagesFailedReceipts(t, plan.plan, subject, 8)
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
// on, never the pending intents of every session: each intent arm of the full read (pendingIntents)
// as the current state decides it and as of a position, with command outcomes and without, reads
// delivery_intents through intentsIndex alone, by an index condition that names the target and
// bounds created_at from below (readsTheSessionsIntentsByTheirIndex), under the generic plan and
// under the plan for its values, both run, with sequential scans off and 400 pending intents of
// each post kind of 20 other sessions in the table. The control is a read whose intent arms read
// every session's pending intents, through which one session's long-pending intent would widen
// every session's read: the same check must fail on it.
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
	defer store.ReleaseAsNew(ctx, connection)
	list := []any{answersReader, time.Now().Add(-Window), serverVisibility}
	asOf := append(slices.Clone(list), f.newest(t), []string{})
	const sessionsIntents = "where i.target = 'session:' || $1 and "
	if arms := strings.Count(query, sessionsIntents); arms != 2 {
		t.Fatalf("the read names %d reads of the session's intents, want its two intent arms", arms)
	}
	everySession := strings.ReplaceAll(query, sessionsIntents, "where i.state = 'pending' and i.target like 'session:%' and ")
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"the read", query, list, false},
		{"the read with command outcomes", commandQuery, list, false},
		{"the read as of a position", asOfQuery, asOf, false},
		{"the read with command outcomes as of a position", commandAsOfQuery, asOf, false},
		{"a read of every session's pending intents", everySession, list, true},
	} {
		parameters, literals := benchtime.PreparedArguments(t, text.name, text.arguments...)
		for _, plan := range []struct {
			name string
			plan json.RawMessage
		}{
			{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("list_intents_%d", number),
				text.statement, parameters, literals, "set local enable_seqscan = off")},
			{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, f.database.Pool, text.statement,
				[]string{"set local enable_seqscan = off"}, text.arguments...)},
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
	index, firstKey := "event_delivery_publications_created", "created_at"
	if hasCursor {
		index, firstKey = "event_delivery_publications_time", "published_at"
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
		if read.Relation == "events" || read.Relation == "event_delivery_state" || read.Relation == "event_delivery_publications" {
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
			select n, case when n <= 512
			       then $1::timestamptz - interval '48 hours' - make_interval(mins => n)
			       else $1::timestamptz - make_interval(mins => n - 512) end as at
			from generate_series(1, 520) n
		), written as (
			insert into events (project_key, seq, type, actor, payload, notify, created_at)
			select 'AN', n, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb,
			       jsonb_build_object('id', gen_random_uuid()::text), false, at
			from noise
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written
	`, at)
	f.exec(`
		with written as (
			insert into events (seq, type, actor, payload, notify, created_at)
			values (0, 'test.unnamed', '{"kind":"system","id":"test"}', '{}', false, $1)
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written
	`, at)
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `analyze events, event_delivery_state, event_delivery_queue, event_delivery_publications`); err != nil {
		t.Fatalf("analyze events and delivery state: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)

	withoutCursorBound := strings.Replace(positionQuery,
		"(d.published_at, d.id) > (k.published_at, k.event_id)", "true", 1)
	withoutWindowBounds := strings.Replace(positionQuery,
		"and d.published_at >= f.event_from and e.created_at >= f.event_from", "", 1)
	withoutUncursoredBound := strings.Replace(positionQuery,
		"\n\t\t  and d.created_at >= f.event_from", "", 1)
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

// rangedRelations are the relations whose every read an answers statement holds to a range of an
// index (readsByIndexRanges).
var rangedRelations = []string{
	"events", "event_recipients", "comment_deliveries", "message_deliveries", "delivery_intents", "comments", "messages",
}

// readsByIndexRanges holds plan to reading each of rangedRelations under an index condition alone:
// no Seq Scan of one, and no index scan of one with no condition. Each failure names subject and
// prints the plan through t.Errorf, which is what a control reads (explaintest.RequireControlFails).
func readsByIndexRanges(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	for _, relation := range rangedRelations {
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(unkeyed) > 0 {
			t.Errorf("%s reads %s by %v under no index condition:\n%s", subject, relation, unkeyed, plan)
		}
	}
}

// An after read reads each arm of each of its statements by a range of an index, with the catch-up
// cursor's table as a new database holds it, never analyzed (pg_clear_relation_stats), which the
// planner prices at 1,810 rows: under the generic plan a prepared statement settles on and under
// the plan made for its values, both run, with sequential scans off, the cursor's check, the
// position (PositionAt), the walk of the touched items from a cursor as far back as an after read
// walks, with the session's rows from the window's start, and the render and the reach with command
// outcomes and without read every relation of rangedRelations under an index condition
// (readsByIndexRanges), and the position reads the person's events past the catch-up cursor, the 8
// the test writes, through event_delivery_publications_time, a few rows in all, rather than every
// person's event of the window (readsPublishedEventsThroughBoundedIndexes). The controls must fail
// their checks under both plans: the position that joins the cursor's table rather than read its
// one row, and the walk that compares a touched thread's comments by an expression no index holds,
// which Postgres can only read whole. A thousand threads hold one comment each: where a few threads
// hold all comments, reading their index whole costs no more than reading a range of it.
func TestAnAfterReadReadsEachArmByAnIndexRange(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	f.exec(`
		with written as (
			insert into events (project_key, seq, type, actor, payload, notify, created_at)
			select 'AN', n, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb,
			       jsonb_build_object('id', gen_random_uuid()::text), false, now()
			from generate_series(1, 8) n
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written
	`)
	f.exec(`insert into asks (issue_key, author, question) select $1, '{"kind":"user","id":"alice"}', 'A thread of its own?' from generate_series(1, 1000)`, f.items.onIssue.IssueKey)
	f.exec(`insert into comments (issue_key, author, body, ask_id) select issue_key, author, 'Noted.', id from asks where question = 'A thread of its own?'`)
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `select pg_clear_relation_stats('public', 'event_recipients_catch_up')`); err != nil {
		t.Fatalf("clear the catch-up cursor's statistics: %v", err)
	}
	if _, err := f.database.Pool.Exec(ctx, `analyze comments, messages`); err != nil {
		t.Fatalf("analyze comments and messages: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)
	floor := time.Now().Add(-7 * 24 * time.Hour)
	comments := []string{f.items.onIssue.ID, f.items.mention.ID, f.items.inAnswersThread.ID}
	messages := []string{f.items.onIssueMessage.ID, f.items.aimed.ID}
	touched := []any{
		answersReader, floor,
		[]string{f.items.answered.ID, f.items.declined.ID}, comments, messages, comments, messages,
		serverVisibility,
	}
	newest := f.newest(t)
	after := newest - maxAfterEvents
	rendered := append(slices.Clone(touched), newest)
	reached := append(slices.Clone(touched), after)
	reached[1] = unbounded
	const cursorRow = "(select catch_up.published_at, catch_up.event_id from event_recipients_catch_up catch_up limit 1) k"
	joinsTheCursorsTable := strings.Replace(positionQuery, cursorRow, "event_recipients_catch_up k", 1)
	if joinsTheCursorsTable == positionQuery {
		t.Fatal("the position names no read of the catch-up cursor's one row to replace")
	}
	const threadsByArray = "c.ask_id::text = any(array(select id from named where kind = 'thread' and id is not null))"
	readsEveryComment := strings.Replace(touchedQuery, threadsByArray, strings.Replace(threadsByArray, "c.ask_id::text", "c.ask_id::text || ''", 1), 1)
	if readsEveryComment == touchedQuery {
		t.Fatal("the walk names no read of a touched thread's comments by an array to replace")
	}
	walk := []any{after, newest, &floor, answersReader, serverVisibility}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         func(t testing.TB, plan json.RawMessage, subject string)
	}{
		{"the cursor's check", cursorCheckQuery, []any{after, newest, int64(maxAfterEvents + 1)}, nil},
		{"the position", positionQuery, []any{newest, floor, serverVisibility}, nil},
		{"the walk of the touched items", touchedQuery, walk, nil},
		{"the render", renderQuery, rendered, nil},
		{"the render with command outcomes", commandRenderQuery, rendered, nil},
		{"the reach", reachQuery, reached, nil},
		{"the reach with command outcomes", commandReachQuery, reached, nil},
		{"a position that joins the catch-up cursor's table", joinsTheCursorsTable, []any{newest, floor, serverVisibility},
			func(t testing.TB, plan json.RawMessage, subject string) {
				readsPublishedEventsThroughBoundedIndexes(t, plan, subject, true, 64)
			}},
		{"a walk that compares a touched thread's comments by an expression no index holds", readsEveryComment, walk, readsByIndexRanges},
	} {
		for _, plan := range afterReadPlans(t, ctx, connection, f.database.Pool, fmt.Sprintf("after_read_arms_%d", number), text.name, text.statement, text.arguments) {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control != nil {
				explaintest.RequireControlFails(t, subject, "the control", "a read by no index from a read by a range of one",
					plan.plan, func(t testing.TB) { text.control(t, plan.plan, subject) })
				continue
			}
			readsByIndexRanges(t, plan.plan, subject)
			if text.statement == positionQuery {
				readsPublishedEventsThroughBoundedIndexes(t, plan.plan, subject, true, 64)
			}
		}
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
		change, err := Changes(ctx, single.Pool, *model.ServerViewer, answersReader, false, cursor, f.newest(t), time.Now().Add(-7*24*time.Hour), false)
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
			with written as (
				insert into events (id, seq, type, actor, payload, notify)
				select $1::bigint + i * 100, 0, 'test.unnamed', '{"kind": "system", "id": "test"}', '{}', false
				from generate_series(0, $2::bigint - 1) i
				returning id
			)
			insert into event_delivery_state (id, published_at) select id, now() from written
		`, first, count)
		f.exec(`select setval('events_id_seq', $1::bigint)`, first+(count-1)*100)
		f.send()
	}
	sparse(cursor.ID+100, maxAfterEvents)
	if _, err := Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, false, cursor, f.newest(t), since, false); err != nil {
		t.Fatalf("an after read with %d events after its cursor: %v, want it read", maxAfterEvents, err)
	}
	sparse(f.newest(t)+100, 1)
	_, err := Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, false, cursor, f.newest(t), since, false)
	if !errors.Is(err, ErrCursorStale) {
		t.Fatalf("an after read with %d events after its cursor answers %v, want ErrCursorStale", maxAfterEvents+1, err)
	}
}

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

func TestAnUncursoredPositionSkipsHistoryBeforeTheOldestVisiblePublication(t *testing.T) {
	t.Parallel()
	const lookup = `
		from event_delivery_published d
		cross join lateral (
			select e.* from event_delivery e where e.id = d.id offset 0
		) e`
	const flattened = `
		from event_delivery_published d
		join event_delivery e on e.id = d.id`
	control := strings.Replace(positionQuery, lookup, flattened, 1)
	if strings.Count(positionQuery, lookup)+strings.Count(positionQuery, flattened) != 1 {
		t.Fatal("the position names neither one keyed nor one flattened uncursored event lookup")
	}
	for _, history := range []int{512, 4096} {
		t.Run(fmt.Sprintf("%d older events", history), func(t *testing.T) {
			f := privateProjectFixture(t)
			reader := f.openProject()
			ctx := t.Context()
			since := f.now.Add(-7 * 24 * time.Hour)
			hiddenAt, visibleAt := f.now.Add(-20*time.Minute), f.now.Add(-10*time.Minute)
			f.exec(`
				with written as (
					insert into events (project_key, seq, type, actor, payload, notify, created_at)
					select 'OP', n, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb,
					       jsonb_build_object('id', gen_random_uuid()::text), false, at
					from generate_series(1, $2::int) n
					cross join lateral (
						select $1::timestamptz - interval '8 days' - make_interval(mins => n) as at
					) old
					returning id, created_at
				)
				insert into event_delivery_state (id, published_at) select id, created_at from written
			`, f.now, history)
			f.writeEvent(recipientsEvent{owner: issueOwner("AN-1"), eventType: "comment.created", actor: alice,
				payload: map[string]any{"id": "hidden-comment"}, at: hiddenAt, publishedAt: &hiddenAt})
			f.exec(`
				with written as (
					insert into events (project_key, seq, type, actor, payload, notify, created_at)
					values ('OP', $3::int + 1, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"visible-comment"}', false, $1),
					       ('OP', $3::int + 2, 'test.unnamed', '{"kind":"system","id":"test"}', '{}', false, $2)
					returning id, created_at
				)
				insert into event_delivery_state (id, published_at) select id, created_at from written
			`, visibleAt, f.now, history)
			f.exec(`delete from event_recipients_catch_up`)
			f.send()
			if _, err := f.database.Pool.Exec(ctx, `analyze events, event_delivery_state, event_delivery_queue, event_delivery_publications, event_recipients_catch_up`); err != nil {
				t.Fatalf("analyze the publication history: %v", err)
			}
			newest := f.newest(t)
			position, err := PositionAt(ctx, f.database.Pool, reader, newest, since)
			if err != nil {
				t.Fatalf("read the nonmember's position with no catch-up cursor: %v", err)
			}
			if !position.Unsettled.Equal(visibleAt) {
				t.Fatalf("the nonmember's unsettled time is %s, want the visible publication at %s after the hidden one at %s",
					position.Unsettled, visibleAt, hiddenAt)
			}
			connection, err := f.database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire a connection for the publication plans: %v", err)
			}
			defer connection.Release()
			arguments := []any{newest, since, `{"person":"bob","open":true,"private":true,"sees":["OP"],"lists":[]}`}
			for number, text := range []struct {
				name, statement string
				control         bool
			}{
				{"the uncursored position", positionQuery, false},
				{"the uncursored position with a flattened event lookup", control, true},
			} {
				for _, plan := range afterReadPlans(t, ctx, connection, f.database.Pool,
					fmt.Sprintf("uncursored_history_%d_%d", history, number), text.name, text.statement, arguments) {
					subject := fmt.Sprintf("%s with %d older events under %s", text.name, history, plan.name)
					if text.control {
						var rowsRead float64
						explaintest.RequireControlFails(t, subject, "the control", "a historical event scan from a publication-keyed lookup",
							plan.plan, func(t testing.TB) {
								rowsRead = readsPublishedEventsThroughBoundedIndexes(t, plan.plan, subject, false, 64)
							})
						if rowsRead < float64(history) {
							t.Errorf("%s reads only %.0f event rows, want at least the %d older events to expose its historical scan:\n%s",
								subject, rowsRead, history, plan.plan)
						}
						continue
					}
					readsByIndexRanges(t, plan.plan, subject)
					readsPublishedEventsThroughBoundedIndexes(t, plan.plan, subject, false, 64)
				}
			}
		})
	}
}

func TestAnUnpublishedPositionReadsOnlyItsQueueAsHistoryGrows(t *testing.T) {
	t.Parallel()
	const keyed = `from event_delivery_outstanding q
			cross join lateral (
				select e.* from event_delivery e where e.id = q.id offset 0
			) e
			where `
	// Only with the person's words as a test of the read, which implies the predicate of an index of
	// the whole log, does each plan of the flattened lookup scan the history.
	flattened := `from event_delivery_outstanding q join event_delivery e on e.id = q.id
			where ` + personWords + ` and `
	control := strings.Replace(positionQuery, keyed, flattened, 1)
	if strings.Count(positionQuery, keyed)+strings.Count(positionQuery, flattened) != 1 {
		t.Fatal("the position names neither one keyed nor one flattened unpublished event lookup")
	}
	check := func(t testing.TB, plan json.RawMessage, subject string, queued int) float64 {
		t.Helper()
		expected := map[string]struct {
			key  string
			rows int
		}{
			"events":               {"events_pkey", queued + 1},
			"event_delivery_state": {"event_delivery_state_pkey", queued},
		}
		counted := map[string]float64{}
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Node.Loops == 0 {
				continue
			}
			if read.Relation == "event_delivery_queue" && read.Node.Loops != 1 {
				t.Errorf("%s runs %s %.0f times, want the queue read once:\n%s", subject, read, read.Node.Loops, plan)
			}
			want, relevant := expected[read.Relation]
			if !relevant {
				continue
			}
			counted[read.Relation] += read.RowsRead
			if read.Node.Index != want.key || !explaintest.CondNamesFirstKey(read.Node.IndexCond, "id") {
				t.Errorf("%s reads %s under `%s`, want its own ids through %s:\n%s",
					subject, read, read.Node.IndexCond, want.key, plan)
			}
		}
		for relation, want := range expected {
			if counted[relation] != float64(want.rows) {
				t.Errorf("%s reads %.0f rows of %s, want exactly %d from the queue and horizon:\n%s",
					subject, counted[relation], relation, want.rows, plan)
			}
		}
		return counted["events"]
	}
	for _, history := range []int{1000, 10000} {
		for _, queued := range []int{0, 40} {
			t.Run(fmt.Sprintf("%d published and %d queued", history, queued), func(t *testing.T) {
				f := privateProjectFixture(t)
				reader := f.openProject()
				ctx := t.Context()
				f.exec(`
					with written as (
						insert into events (project_key, seq, type, actor, payload, notify, created_at)
						select 'OP', n, case when n % 10 = 0 then 'comment.created' else 'test.unnamed' end,
						       '{"kind":"user","id":"alice"}'::jsonb, jsonb_build_object('id', gen_random_uuid()::text),
						       false, at
						from generate_series(1, $2::int) n
						cross join lateral (
							select $1::timestamptz - interval '8 days' - make_interval(secs => n) as at
						) old
						returning id, created_at
					)
					insert into event_delivery_state (id, published_at) select id, created_at from written
				`, f.now, history)
				f.exec(`insert into event_recipients_catch_up (published_at, event_id) values ($1, 0)`, f.now.Add(time.Hour))
				if queued > 0 {
					f.exec(`
						insert into events (project_key, seq, type, actor, payload, notify, created_at)
						select 'OP', $2::int + n, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb,
						       jsonb_build_object('id', gen_random_uuid()::text), false,
						       $1::timestamptz - make_interval(mins => n)
						from generate_series(1, 37) n
					`, f.now, history)
					f.writeEvent(recipientsEvent{owner: issueOwner("AN-1"), eventType: "comment.created", actor: alice,
						payload: map[string]any{"id": "hidden-unpublished"}, at: f.now.Add(-60 * time.Minute)})
					f.exec(`
						insert into events (project_key, seq, type, actor, payload, notify, created_at)
						values ('OP', $3::int + 38, 'comment.created', '{"kind":"system","id":"test"}', '{}', false, $1),
						       ('OP', $3::int + 39, 'test.unnamed', '{"kind":"user","id":"alice"}', '{}', false, $2)
					`, f.now.Add(-70*time.Minute), f.now.Add(-75*time.Minute), history)
				}
				f.exec(`
					with written as (
						insert into events (project_key, seq, type, actor, payload, notify, created_at)
						values ('OP', $3::int + 40, 'comment.created', '{"kind":"user","id":"alice"}', '{"pending":true}', false, $1),
						       ('OP', $3::int + 41, 'test.unnamed', '{"kind":"system","id":"test"}', '{}', false, $2)
						returning id, type, created_at
					)
					insert into event_delivery_state (id, published_at)
					select id, created_at from written where type = 'test.unnamed'
				`, f.now.Add(-80*time.Minute), f.now, history)
				f.send()
				horizon := f.newest(t)
				if queued > 0 {
					f.exec(`
						insert into events (project_key, seq, type, actor, payload, notify, created_at)
						values ('OP', $2::int + 42, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"above-horizon"}', false, $1)
					`, f.now.Add(-90*time.Minute), history)
					f.send()
				}
				if _, err := f.database.Pool.Exec(ctx, `analyze events, event_delivery_state, event_delivery_queue, event_delivery_publications, event_recipients_catch_up`); err != nil {
					t.Fatalf("analyze the queue and publication history: %v", err)
				}
				var queueRows int
				if err := f.database.Pool.QueryRow(ctx, `select count(*) from event_delivery_outstanding where id <= $1`, horizon).Scan(&queueRows); err != nil {
					t.Fatalf("read the queue's size below the horizon: %v", err)
				}
				if queueRows != queued {
					t.Fatalf("the fixture has %d queued rows below the horizon, want %d", queueRows, queued)
				}
				since := f.now.Add(-7 * 24 * time.Hour)
				position, err := PositionAt(ctx, f.database.Pool, reader, horizon, since)
				if err != nil {
					t.Fatalf("read the unpublished position: %v", err)
				}
				if position.ID != horizon || !position.CreatedAt.Equal(f.now) {
					t.Errorf("the position names event %d at %s, want horizon %d at %s",
						position.ID, position.CreatedAt, horizon, f.now)
				}
				if queued == 0 {
					if !position.Unsettled.IsZero() {
						t.Errorf("the empty queue holds the position at %s, want no unsettled time", position.Unsettled)
					}
				} else if want := f.now.Add(-37 * time.Minute); !position.Unsettled.Equal(want) {
					t.Errorf("the position is unsettled at %s, want oldest readable person's queued event at %s", position.Unsettled, want)
				}
				args := []any{horizon, since, `{"person":"bob","open":true,"private":true,"sees":["OP"],"lists":[]}`}
				for _, mode := range explaintest.PlanCacheModes {
					subject := fmt.Sprintf("the position with %d published and %d queued under %s", history, queued, mode)
					plan := explaintest.ExplainBuffered(t, ctx, f.database.Pool,
						explaintest.Statement{SQL: positionQuery, Args: args}, mode, "json")
					check(t, plan, subject, queued)
					if queued == 0 {
						continue
					}
					controlPlan := explaintest.ExplainBuffered(t, ctx, f.database.Pool,
						explaintest.Statement{SQL: control, Args: args}, mode, "json")
					var eventsRead float64
					explaintest.RequireControlFails(t, subject, "the flattened unpublished lookup", "a historical event scan from queue-keyed event lookups",
						controlPlan, func(t testing.TB) { eventsRead = check(t, controlPlan, subject, queued) })
					if eventsRead < float64(history/10) {
						t.Errorf("%s control reads only %.0f events, want at least the %d published person events to expose its history scan:\n%s",
							subject, eventsRead, history/10, controlPlan)
					}
				}
			})
		}
	}
}

// TestLargePositionSnapshot compares the one-statement cursor with the split cursor on one
// synthetic history. The large population sits outside the supported floor so that a lost range
// cannot disappear into the cost of reading the recent candidates.
func TestLargePositionSnapshot(t *testing.T) {
	const history = 120_000
	const recent = 10
	const publicationBound = 64 // the existing narrow publication bound, including this probe's queue
	f := limitedMemberFixture(t)
	ctx := t.Context()
	pool := f.database.Pool
	floor := f.now.Add(-7 * 24 * time.Hour)
	ago := func(minutes int) time.Time { return f.now.Add(-time.Duration(minutes) * time.Minute) }
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'private')`)
	const historyBatch = 5_000
	for first := 1; first <= history; first += historyBatch {
		f.exec(`
			with written as (
				insert into events (project_key, seq, type, actor, payload, notify, created_at)
				select 'AN', n, case when n % 10 = 0 then 'comment.created' else 'test.unnamed' end,
				       '{"kind":"user","id":"alice"}', jsonb_build_object('id', gen_random_uuid(), 'large_position', 'history'),
				       false, $1::timestamptz - interval '8 days' - make_interval(secs => n)
				from generate_series($2::int, $3::int) n
				returning id, created_at
			)
			insert into event_delivery_state (id, published_at) select id, created_at from written
		`, f.now, first, min(first+historyBatch-1, history))
	}
	for _, batch := range []struct {
		name                  string
		seq                   int
		hidden, limited, open time.Time
	}{
		{"published", history, ago(100), ago(90), ago(80)},
		{"queued", history + recent, ago(200), ago(190), ago(70)},
	} {
		f.exec(`
			with written as (
				insert into events (project_key, seq, type, actor, payload, notify, created_at)
				select case when n < 9 then 'HID' else 'AN' end, $1::int + n, 'comment.created',
				       jsonb_build_object('kind', 'user', 'id', case when n = 9 then 'bob' else 'alice' end),
				       jsonb_build_object('id', gen_random_uuid(), 'large_position', $2::text), false,
				       case when n = 9 then $4::timestamptz when n = 10 then $5::timestamptz
				            else $3::timestamptz + make_interval(secs => n - 1) end
				from generate_series(1, 10) n order by n
				returning id, created_at
			)
			insert into event_delivery_state (id, published_at) select id, created_at from written where $2 = 'published'
		`, batch.seq, batch.name, batch.hidden, batch.limited, batch.open)
	}
	f.send()
	if _, err := pool.Exec(ctx, `analyze events, event_delivery_state, event_delivery_queue, event_delivery_publications`); err != nil {
		t.Fatalf("analyze large position fixture: %v", err)
	}

	find := func(batch string, at time.Time) Position {
		t.Helper()
		var p Position
		if err := pool.QueryRow(ctx, `select id, created_at from events where created_at = $1 and payload->>'large_position' = $2`, at, batch).Scan(&p.ID, &p.CreatedAt); err != nil {
			t.Fatalf("find %s event at %s: %v", batch, at, err)
		}
		if p.ID <= 0 || !p.CreatedAt.Equal(at) {
			t.Fatalf("find %s at %s: invalid event %+v", batch, at, p)
		}
		return p
	}
	oldest := find("history", f.now.Add(-8*24*time.Hour-time.Duration(history)*time.Second))
	hiddenHorizon, publishedHorizon, queuedHorizon := find("published", ago(90)), find("published", ago(80)), find("queued", ago(70))
	if !(oldest.ID < hiddenHorizon.ID && hiddenHorizon.ID < publishedHorizon.ID && publishedHorizon.ID < queuedHorizon.ID) {
		t.Fatalf("unexpected fixture ordering: %d %d %d %d", oldest.ID, hiddenHorizon.ID, publishedHorizon.ID, queuedHorizon.ID)
	}
	var oldRows, oldWords, published, queued, publishedHidden, queuedHidden, publishedLimited, queuedLimited int
	if err := pool.QueryRow(ctx, `
		select count(*) filter (where s.published_at is not null and e.created_at < $1),
		       count(*) filter (where p.id is not null and e.created_at < $1 and e.type = 'comment.created'),
		       count(*) filter (where p.id is not null and e.created_at >= $1),
		       count(*) filter (where q.id is not null),
		       count(*) filter (where p.id is not null and e.project_key = 'HID'),
		       count(*) filter (where q.id is not null and e.project_key = 'HID'),
		       count(*) filter (where p.id is not null and e.actor->>'id' = 'bob'),
		       count(*) filter (where q.id is not null and e.actor->>'id' = 'bob')
		from events e left join event_delivery_publications p on p.id = e.id
		left join event_delivery_state s on s.id = e.id
		left join event_delivery_outstanding q on q.id = e.id
		where e.payload ? 'large_position'
	`, floor).Scan(&oldRows, &oldWords, &published, &queued, &publishedHidden, &queuedHidden, &publishedLimited, &queuedLimited); err != nil {
		t.Fatalf("count the synthetic history and recent delivery populations: %v", err)
	}
	if oldRows != history || oldWords != history/10 || published != recent || queued != recent ||
		publishedHidden != 8 || queuedHidden != 8 || publishedLimited != 1 || queuedLimited != 1 {
		t.Fatalf("unexpected population old=%d old_words=%d published=%d queued=%d published_hidden=%d queued_hidden=%d published_limited=%d queued_limited=%d",
			oldRows, oldWords, published, queued, publishedHidden, queuedHidden, publishedLimited, queuedLimited)
	}
	t.Logf("large_position_corpus test=%s old=%d old_words=%d published=%d queued=%d published_hidden=%d queued_hidden=%d published_limited=%d queued_limited=%d",
		t.Name(), oldRows, oldWords, published, queued, publishedHidden, queuedHidden, publishedLimited, queuedLimited)

	for _, group := range []struct {
		name                 string
		horizon, catchUp     Position
		mask, queueRows      int
		wantWithout, wantFor time.Time
	}{
		{"absent_hidden", hiddenHorizon, Position{}, 4, 0, time.Time{}, ago(90)},
		{"absent_published", publishedHorizon, Position{}, 4, 0, ago(80), ago(90)},
		{"lagging_published", publishedHorizon, oldest, 2, 0, ago(80), ago(90)},
		{"caught_up", publishedHorizon, publishedHorizon, 0, 0, time.Time{}, time.Time{}},
		{"caught_up_queue", queuedHorizon, publishedHorizon, 1, recent, ago(70), ago(190)},
		{"absent_mixed", queuedHorizon, Position{}, 5, recent, ago(80), ago(190)},
		{"lagging_mixed", queuedHorizon, oldest, 3, recent, ago(80), ago(190)},
	} {
		t.Run(group.name, func(t *testing.T) {
			ctx := t.Context()
			if _, err := pool.Exec(ctx, `delete from event_recipients_catch_up`); err != nil {
				t.Fatalf("clear catch-up cursor: %v", err)
			}
			if group.catchUp.ID != 0 {
				if _, err := pool.Exec(ctx, `insert into event_recipients_catch_up (published_at, event_id) values ($1, $2)`, group.catchUp.CreatedAt, group.catchUp.ID); err != nil {
					t.Fatalf("write catch-up cursor: %v", err)
				}
			}
			if _, err := pool.Exec(ctx, `analyze event_recipients_catch_up`); err != nil {
				t.Fatalf("analyze catch-up cursor: %v", err)
			}
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatalf("begin cursor comparison snapshot: %v", err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			var catchUpRows, queueRows int
			var catchUpID int64
			var publishedAt *time.Time
			if err := tx.QueryRow(ctx, `select count(*), coalesce(max(event_id), 0), max(published_at) from event_recipients_catch_up`).Scan(&catchUpRows, &catchUpID, &publishedAt); err != nil {
				t.Fatalf("read catch-up cursor: %v", err)
			}
			if err := tx.QueryRow(ctx, `select count(*) from event_delivery_outstanding where id <= $1`, group.horizon.ID).Scan(&queueRows); err != nil {
				t.Fatalf("read queue population: %v", err)
			}
			wantCatchUpRows := 0
			var catchUpAt time.Time
			if publishedAt != nil {
				catchUpAt = *publishedAt
			}
			if group.catchUp.ID != 0 {
				wantCatchUpRows = 1
			}
			if catchUpID != group.catchUp.ID || !catchUpAt.Equal(group.catchUp.CreatedAt) || catchUpRows != wantCatchUpRows || queueRows != group.queueRows {
				t.Fatalf("snapshot populations catch_up=(%d,%d,%s) queued=%d, want (%d,%d,%s) and %d",
					catchUpRows, catchUpID, catchUpAt, queueRows, wantCatchUpRows, group.catchUp.ID, group.catchUp.CreatedAt, group.queueRows)
			}
			for _, mode := range explaintest.PlanCacheModes {
				if _, err := tx.Exec(ctx, "set local plan_cache_mode = "+mode); err != nil {
					t.Fatalf("set planner mode %s: %v", mode, err)
				}
				args := []any{group.horizon.ID, floor}
				var id int64
				var created time.Time
				var unpublished, lagging, absent bool
				if err := tx.QueryRow(ctx, positionCandidates, args...).Scan(&id, &created, &unpublished, &lagging, &absent); err != nil {
					t.Fatalf("%s: read actual cursor candidates: %v", mode, err)
				}
				mask := 0
				for bit, found := range []bool{unpublished, lagging, absent} {
					if found {
						mask |= 1 << bit
					}
				}
				t.Logf("large_position_mask test=%s mode=%s actual=%d expected=%d horizon=%d catch_up_rows=%d catch_up_id=%d catch_up_us=%d queue_rows=%d",
					t.Name(), mode, mask, group.mask, id, catchUpRows, catchUpID, microseconds(catchUpAt), queueRows)
				if mask != group.mask || id != group.horizon.ID || !created.Equal(group.horizon.CreatedAt) {
					t.Fatalf("%s: candidate returned mask %d and event %d at %s, want %d and %+v", mode, mask, id, created, group.mask, group.horizon)
				}

				readers := []struct {
					name   string
					viewer model.Viewer
					want   time.Time
				}{
					{"empty", model.Viewer{Open: true, Sees: []string{"AN", "OTHER"}, LoginProjects: []string{}}, group.wantWithout},
					{"other", model.Viewer{Open: true, Sees: []string{"AN", "OTHER"}, LoginProjects: []string{"OTHER"}}, group.wantWithout},
					{"matching", model.Viewer{Open: true, Sees: []string{"AN", "OTHER"}, LoginProjects: []string{"AN"}}, group.wantFor},
				}
				for _, reader := range readers {
					want := group.horizon
					want.Unsettled = reader.want
					checkLargePositionPair(t, tx, reader.viewer, floor, want, mask, mode, reader.name)
				}

				candidate := explainLargePosition(t, tx, positionCandidates, args, mode, "candidate", "all", mask)
				checkLargePositionPlan(t, candidate, mode+" candidate", mask, queueRows, publicationBound, true)
				for _, reader := range readers {
					visibilityArgs := []any{group.horizon.ID, floor, string(access.VisibilityArgument(reader.viewer))}
					if group.name == "absent_published" && mode == "force_generic_plan" && reader.name == "empty" {
						// The control changes a copy of the explained SQL. The product queries and the fixture stay intact.
						bound := "and d.created_at >= f.event_from"
						if strings.Count(positionQueries[mask], bound) != 1 {
							t.Fatalf("the range control cannot find exactly one publication floor")
						}
						withoutFloor := strings.Replace(positionQueries[mask], bound, "", 1)
						control := explainLargePosition(t, tx, withoutFloor, visibilityArgs, mode, "missing_floor_control", reader.name, mask)
						explaintest.RequireControlFails(t, "large position", "missing publication floor", "an unbounded publication read from a range",
							control, func(tb testing.TB) {
								checkLargePositionPlan(tb, control, "missing publication floor", mask, queueRows, publicationBound, false)
							})
					}
					original := explainLargePosition(t, tx, positionQuery, visibilityArgs, mode, "original", reader.name, mask)
					checkLargePositionPlan(t, original, mode+" "+reader.name+" original", mask, queueRows, publicationBound, false)
					if mask != 0 {
						selected := explainLargePosition(t, tx, positionQueries[mask], visibilityArgs, mode, "selected", reader.name, mask)
						checkLargePositionPlan(t, selected, mode+" "+reader.name+" selected", mask, queueRows, publicationBound, false)
					}
				}
			}
		})
	}
}

// largePositionTrace forwards the production split read and records which statement it ran.
type largePositionTrace struct {
	pgx.Tx
	statements []string
}

func (tx *largePositionTrace) QueryRow(ctx context.Context, statement string, args ...any) pgx.Row {
	tx.statements = append(tx.statements, statement)
	return tx.Tx.QueryRow(ctx, statement, args...)
}

func checkLargePositionPair(t *testing.T, tx pgx.Tx, viewer model.Viewer, floor time.Time, want Position, mask int, mode, reader string) {
	t.Helper()
	ctx := t.Context()
	trace := &largePositionTrace{Tx: tx}
	warm, err := positionInSnapshot(ctx, trace, viewer, want.ID, floor)
	if err != nil || warm.Cursor() != want.Cursor() {
		t.Fatalf("%s %s: split warm-up cursor=%s, want=%s, err=%v", mode, reader, warm.Cursor(), want.Cursor(), err)
	}
	statements := []string{positionCandidates}
	if mask != 0 {
		statements = append(statements, positionQueries[mask])
	}
	if !slices.Equal(trace.statements, statements) {
		t.Fatalf("%s %s: split did not execute the observed mask %d's statements in order, got %d statements, want %d",
			mode, reader, mask, len(trace.statements), len(statements))
	}
	warm, err = PositionAt(ctx, tx, viewer, want.ID, floor)
	if err != nil || warm.Cursor() != want.Cursor() {
		t.Fatalf("%s %s: original warm-up cursor=%s, want=%s, err=%v", mode, reader, warm.Cursor(), want.Cursor(), err)
	}
	for pair := range 4 {
		var cursor [2]Position
		var ns [2]int64
		for i := range 2 {
			side := (i + pair) % 2
			start := time.Now()
			if side == 0 {
				cursor[side], err = PositionAt(ctx, tx, viewer, want.ID, floor)
			} else {
				cursor[side], err = positionInSnapshot(ctx, tx, viewer, want.ID, floor)
			}
			ns[side] = time.Since(start).Nanoseconds()
			if err != nil {
				t.Fatalf("%s %s: read cursor side %d in pair %d: %v", mode, reader, side, pair, err)
			}
		}
		if cursor[0].Cursor() != want.Cursor() || cursor[1].Cursor() != want.Cursor() || ns[0] <= 0 || ns[1] <= 0 {
			t.Fatalf("%s %s: pair %d original=%s split=%s want=%s elapsed_ns=%v",
				mode, reader, pair, cursor[0].Cursor(), cursor[1].Cursor(), want.Cursor(), ns)
		}
		t.Logf("large_position_pair test=%s mode=%s viewer=%s mask=%d pair=%d first=%s original_ns=%d split_ns=%d original_cursor=%s split_cursor=%s expected_cursor=%s",
			t.Name(), mode, reader, mask, pair, [2]string{"original", "split"}[pair%2], ns[0], ns[1], cursor[0].Cursor(), cursor[1].Cursor(), want.Cursor())
	}
}

// Prepare afresh for each EXPLAIN. The reused Explaintest JSON checker sees the inner Plan,
// while the envelope retains PostgreSQL's measured planning and execution times.
func explainLargePosition(t *testing.T, tx pgx.Tx, statement string, args []any, mode, kind, reader string, mask int) json.RawMessage {
	t.Helper()
	ctx := t.Context()
	const name = "large_position_explain"
	// PREPARE infers parameter types from the actual statement, including the visibility JSON.
	_, literals := benchtime.PreparedArguments(t, kind, args...)
	explainTx, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("%s %s %s: begin explain savepoint: %v", mode, reader, kind, err)
	}
	prepared := false
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		if err := explainTx.Rollback(cleanup); err != nil {
			t.Errorf("roll back large cursor explain: %v", err)
			return
		}
		if prepared {
			if _, err := tx.Exec(cleanup, "deallocate "+name); err != nil {
				t.Errorf("deallocate large cursor explain: %v", err)
			}
		}
	}()
	if _, err := explainTx.Exec(ctx, "prepare "+name+" as "+statement); err != nil {
		t.Fatalf("%s %s %s: prepare: %v", mode, reader, kind, err)
	}
	prepared = true
	var raw []byte
	if err := explainTx.QueryRow(ctx, "explain (analyze, buffers, format json) execute "+name+"("+strings.Join(literals, ", ")+")").Scan(&raw); err != nil {
		t.Fatalf("%s %s %s: explain: %v", mode, reader, kind, err)
	}
	var plans []struct {
		Planning  *float64 `json:"Planning Time"`
		Execution *float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 || plans[0].Planning == nil || plans[0].Execution == nil ||
		*plans[0].Planning < 0 || *plans[0].Execution <= 0 {
		t.Fatalf("%s %s %s: missing actual planning/execution time: %v: %s", mode, reader, kind, err, raw)
	}
	var custom, generic int64
	if err := explainTx.QueryRow(ctx, `select custom_plans, generic_plans from pg_prepared_statements where name = $1`, name).Scan(&custom, &generic); err != nil {
		t.Fatalf("%s %s %s: read actual plan counts: %v", mode, reader, kind, err)
	}
	if custom+generic != 1 || (mode == "force_custom_plan" && custom != 1) || (mode == "force_generic_plan" && generic != 1) {
		t.Fatalf("%s %s %s: expected one plan in the requested mode, got custom=%d generic=%d", mode, reader, kind, custom, generic)
	}
	plan := explaintest.OnePlan(t, raw)
	nodes := explaintest.Nodes(t, plan)
	if len(nodes) == 0 || nodes[0].Rows != 1 || nodes[0].Loops != 1 {
		t.Fatalf("%s %s %s: actual plan did not return the position row once: %s", mode, reader, kind, plan)
	}
	type scan struct {
		Relation string  `json:"relation"`
		Node     string  `json:"node"`
		Alias    string  `json:"alias"`
		Index    string  `json:"index"`
		Cond     string  `json:"cond"`
		Loops    float64 `json:"loops"`
		RowsRead float64 `json:"rows_read"`
	}
	var scans []scan
	for _, read := range explaintest.ScanReads(t, plan) {
		switch read.Relation {
		case "events", "event_delivery_state", "event_delivery_publications", "event_delivery_queue":
			scans = append(scans, scan{read.Relation, read.Node.Type, read.Node.Alias, read.Node.Index, read.Node.IndexCond, read.Node.Loops, read.RowsRead})
		}
	}
	encoded, err := json.Marshal(scans)
	if err != nil || len(scans) == 0 {
		t.Fatalf("%s %s %s: missing actual cursor scans: %v", mode, reader, kind, err)
	}
	t.Logf("large_position_plan test=%s mode=%s viewer=%s mask=%d statement=%s custom=%d generic=%d planning_ms=%.3f execution_ms=%.3f shared_hit=%.0f shared_read=%.0f scans=%s",
		t.Name(), mode, reader, mask, kind, custom, generic, *plans[0].Planning, *plans[0].Execution,
		nodes[0].SharedHitBlocks, nodes[0].SharedReadBlocks, encoded)
	return plan
}

func checkLargePositionPlan(t testing.TB, plan json.RawMessage, subject string, mask, queueRows, publicationBound int, candidate bool) {
	t.Helper()
	readsByIndexRanges(t, plan, subject)
	nodes := explaintest.Nodes(t, plan)
	var events, state, publications, queueEvents, queueState float64
	queueRead := false
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Node.Loops == 0 {
			continue
		}
		switch read.Relation {
		case "events", "event_delivery_state":
			inQueue := read.Node.SubplanName == "CTE unsent"
			for parent := read.Node.Parent; parent >= 0 && !inQueue; parent = nodes[parent].Parent {
				inQueue = nodes[parent].SubplanName == "CTE unsent"
			}
			index := "events_pkey"
			if read.Relation == "events" {
				events += read.RowsRead
				if inQueue {
					queueEvents += read.RowsRead
				}
			} else {
				index = "event_delivery_state_pkey"
				state += read.RowsRead
				if inQueue {
					queueState += read.RowsRead
				}
			}
			if read.Node.Index != index || !explaintest.CondNamesFirstKey(read.Node.IndexCond, "id") {
				t.Errorf("%s reads %s without an ID condition on %s:\n%s", subject, read, index, plan)
			}
		case "event_delivery_publications":
			publications += read.RowsRead
			if mask&6 == 0 && read.Node.Type != "Bitmap Heap Scan" &&
				(read.Node.Index != "event_delivery_publications_time" || !strings.Contains(read.Node.IndexCond, "published_at >=") ||
					!strings.Contains(read.Node.IndexCond, "> ROW(") || !strings.Contains(read.Node.IndexCond, "event_id")) {
				t.Errorf("%s probes the caught-up publication range without both index bounds: %s under %q:\n%s",
					subject, read.Node, read.Node.IndexCond, plan)
			}
		case "event_delivery_queue":
			queueRead = queueRead || read.RowsRead > 0
			if read.Node.Loops != 1 {
				t.Errorf("%s runs the queue scan %.0f times, want once:\n%s", subject, read.Node.Loops, plan)
			}
		}
	}
	if events < 1 {
		t.Errorf("%s read no event rows for a positive horizon:\n%s", subject, plan)
	}
	if (queueRows > 0 && (!queueRead || queueEvents < 1 || queueState < 1)) ||
		queueEvents > float64(queueRows) || queueState > float64(queueRows) ||
		(!candidate && (queueEvents != float64(queueRows) || queueState != float64(queueRows))) {
		t.Errorf("%s had queue scan=%t and read %.0f events and %.0f delivery-state rows under the queue CTE for %d queued:\n%s",
			subject, queueRead, queueEvents, queueState, queueRows, plan)
	}
	if mask&6 != 0 {
		readsPublishedEventsThroughBoundedIndexes(t, plan, subject, mask&2 != 0, publicationBound)
		return
	}
	// A caught-up cursor gives the publication ranges zero rows. The positive-row premise
	// of the publication checker does not apply. Keep the queue-test bounds on the actual reads.
	if publications != 0 || events > float64(queueRows+1) || state > float64(queueRows) ||
		(!candidate && (events != float64(queueRows+1) || state != float64(queueRows))) {
		t.Errorf("%s read %.0f events, %.0f delivery-state rows and %.0f publications with %d queued:\n%s",
			subject, events, state, publications, queueRows, plan)
	}
}
