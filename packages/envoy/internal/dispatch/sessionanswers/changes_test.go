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
	change, err := Changes(context.Background(), f.database.Pool, *model.ServerViewer, session, false, after, f.newest(t), time.Now().Add(-7*24*time.Hour), false, false)
	if err != nil {
		t.Fatalf("read %s's answers after %+v: %v", session, after, err)
	}
	return change
}

// rendered is each item of session's full read over the week an after read renders, by kind and
// id: what an after read must name an item it touched as.
func (f *answersFixture) rendered(t *testing.T, session string) map[model.SessionAnswerRef]model.SessionAnswer {
	t.Helper()
	items, err := List(context.Background(), f.database.Pool, *model.ServerViewer, session, time.Now().Add(-7*24*time.Hour), false, false)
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
// index of its events' payload ids (touchedEvents), the asks' own for answer_events too, and the
// message events' for the events of a message that an older build writes. The comment arm's type
// matches events_comment_state's predicate as well as events_comment_created_id's, so it may take
// either.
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
// (unsettled, takenAt, failedCommandAt, deliveredAsMessage): a read of receiptsIndex whose condition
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
		select distinct ` + receiptPost("r") + ` as post, ` + receiptTarget("r") + ` as target, r.payload->>'attempt' as attempt
		from receipts_after r
		where r.type in ` + receiptTypes + ` and ` + receiptPost("r") + ` is not null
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
// controls must fail the same check: the full read (queries), which reads the session's window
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
	comments := []string{f.items.onIssue.ID, f.items.mention.ID, f.items.inAnswersThread.ID, f.items.onIssueMessage.ID, f.items.aimed.ID}
	touched := []any{
		answersReader, since,
		[]string{f.items.answered.ID, f.items.declined.ID}, comments, comments,
		serverVisibility,
	}
	newest := f.newest(t)
	rendered := append(slices.Clone(touched), newest)
	reached := append(slices.Clone(touched), newest-maxAfterEvents)
	reached[1] = unbounded
	full := []any{answersReader, since, serverVisibility}
	scansAfterItsPosition := strings.Replace(renderQueries.of(legacyReader), movedAttempts(touchedFilter.movedPosts, "$7"), receiptsAfterThePosition("$7"), 1)
	if scansAfterItsPosition == renderQueries.of(legacyReader) {
		t.Fatal("the render names no read of its touched posts' receipts after its position to replace")
	}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"an after read's render", renderQueries.of(legacyReader), rendered, false},
		{"an after read's render with command outcomes", renderQueries.of(commandReader), rendered, false},
		{"an after read's reach", reachQueries.of(legacyReader), reached, false},
		{"an after read's reach with command outcomes", reachQueries.of(commandReader), reached, false},
		{"the full read", queries.of(legacyReader), full, true},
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
		return []any{answersReader, start, []string{}, comments, comments, serverVisibility, position}
	}
	rendered, reached := touched(time.Now().Add(-7*24*time.Hour), newest), touched(unbounded, newest-maxAfterEvents)
	const probed = "\n\t\t               offset 0) and "
	reach := reachQueries.of(legacyReader)
	hashable := strings.ReplaceAll(reach, probed, ") and ")
	if hashable == reach {
		t.Fatal("the reach names no probe of a touched event's rows to replace")
	}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"an after read's render", renderQueries.of(legacyReader), rendered, false},
		{"an after read's render with command outcomes", renderQueries.of(commandReader), rendered, false},
		{"an after read's reach", reachQueries.of(legacyReader), reached, false},
		{"an after read's reach with command outcomes", reachQueries.of(commandReader), reached, false},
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
	scansAfterItsPosition := strings.Replace(asOfQueries.of(legacyReader), movedAttempts(asOfFilter.movedPosts, "$4"), receiptsAfterThePosition("$4"), 1)
	if scansAfterItsPosition == asOfQueries.of(legacyReader) {
		t.Fatal("the read names no read of the moved posts' receipts to replace")
	}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"the read as of a position", asOfQueries.of(legacyReader), asOf, false},
		{"the read with command outcomes as of a position", asOfQueries.of(commandReader), asOf, false},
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

// failedReceiptAlias is the alias under which a read as of a position reads the receipts that say
// whether a post's accepted attempt had failed (failedCommandAt).
const failedReceiptAlias = "command_receipt"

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

// readsTheTouchedPostsFailedReceipts holds plan, an after read's with command outcomes, to finding
// the session's failed commands by the touched posts alone: their receipts under failedReceiptAlias,
// through receiptsIndex by an index condition that names the post and bounds the id from above
// (isReceiptLookup), at most maxRows rows in all, and no read of the session's failed attempts
// (failedPosts' failed), which from no window's start is every attempt the session failed. Each
// failure names subject and prints the plan through t.Errorf, which is what a control reads
// (explaintest.RequireControlFails).
func readsTheTouchedPostsFailedReceipts(t testing.TB, plan json.RawMessage, subject string, maxRows float64) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	lookups, rows := 0, 0.0
	for at, node := range nodes {
		if node.Relation == "comment_deliveries" && node.Alias == "failed" {
			t.Errorf("%s reads the session's failed attempts by %s on `%s`, want the touched posts' receipts read through %s:\n%s",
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
			t.Errorf("%s reads the touched posts' failed receipts by %s on `%s`, want a read of %s whose condition names the post and bounds the id from above:\n%s",
				subject, node, node.IndexCond, receiptsIndex, plan)
		}
	}
	if lookups == 0 {
		t.Errorf("%s reads no failed receipt through an index under the alias %s:\n%s", subject, failedReceiptAlias, plan)
	}
	if rows > maxRows {
		t.Errorf("%s reads %.0f rows of the touched posts' receipts, want at most %.0f:\n%s", subject, rows, maxRows, plan)
	}
}

// An after read with command outcomes finds the failed commands it touched by those posts, so its
// cost follows them, not how long the session has run: with 3,000 attempts that failed to the reader
// from one to five months ago, before any window, and one touched command whose attempt the reader
// failed with the stopped error, the render as of the newest event and the reach as of it from no
// window's start, under the generic plan and under the plan for its values, both run, read failed
// receipts only through receiptsIndex by the touched post and at or below the position, a few rows in
// all (readsTheTouchedPostsFailedReceipts). The control, the reach with the full read's read of the
// session's failed attempts by the session and their time, which from no window's start reads every
// attempt the session failed, must fail the same check.
func TestAnAfterReadReadsTheFailedReceiptsOfThePostsItTouched(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	ctx := context.Background()
	f.exec(`
		with posts as (
			insert into comments (author, body, direct_session_id, created_at)
			select $1::jsonb, 'Look at the pool.', $2::text, now() - interval '30 days' - make_interval(hours => n)
			from generate_series(1, 3000) n
			returning id, created_at
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
		select id, 'session:' || $2::text, 1, 'steer', $2::text, 'failed', 'The listener could not be reached.', created_at from posts
	`, f.encode(alice), answersReader)
	target := "session:" + answersReader
	at := time.Now()
	command := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.commandDelivery(command, 1, commandAttempt{
		mode: "steer", state: "failed", failure: stoppedBeforeCommand, acceptedAt: new(at.Add(time.Second)), receiptAt: at.Add(2 * time.Second),
	})
	f.send()
	if _, err := f.database.Pool.Exec(ctx, `analyze events, comments, comment_deliveries`); err != nil {
		t.Fatalf("analyze events, comments and comment_deliveries: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)
	comments := []string{command.ID}
	newest := f.newest(t)
	touched := func(start any) []any {
		return []any{answersReader, start, []string{}, comments, comments, serverVisibility, newest}
	}
	render, reach := renderQueries.of(commandReader), reachQueries.of(commandReader)
	sessionsFailedAttempts := strings.Replace(reach, failedPosts(touchedFilter, "$7"), failedPosts(sourceFilter{}, "$7"), 1)
	if sessionsFailedAttempts == reach {
		t.Fatal("the reach names no read of its touched posts to replace")
	}
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"an after read's render with command outcomes", render, touched(time.Now().Add(-7 * 24 * time.Hour)), false},
		{"an after read's reach with command outcomes", reach, touched(unbounded), false},
		{"a reach that reads the session's failed attempts", sessionsFailedAttempts, touched(unbounded), true},
	} {
		for _, plan := range afterReadPlans(t, ctx, connection, f.database.Pool, fmt.Sprintf("failed_receipts_%d", number), text.name, text.statement, text.arguments) {
			subject := fmt.Sprintf("%s under %s", text.name, plan.name)
			if text.control {
				explaintest.RequireControlFails(t, subject, "the control", "a read of the session's failed attempts from a read of the touched posts'",
					plan.plan, func(t testing.TB) { readsTheTouchedPostsFailedReceipts(t, plan.plan, subject, 8) })
				continue
			}
			readsTheTouchedPostsFailedReceipts(t, plan.plan, subject, 8)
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
// on, never the pending intents of every session: the intent arm of the full read (pendingIntents)
// as the current state decides it and as of a position, with command outcomes and without, reads
// delivery_intents through intentsIndex alone, by an index condition that names the target and
// bounds created_at from below (readsTheSessionsIntentsByTheirIndex), under the generic plan and
// under the plan for its values, both run, with sequential scans off and 400 pending intents of
// each post kind of 20 other sessions in the table. The control is a read whose intent arm reads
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
	query := queries.of(legacyReader)
	const sessionsIntents = "where i.target = 'session:' || $1\n"
	if arms := strings.Count(query, sessionsIntents); arms != 1 {
		t.Fatalf("the read names %d reads of the session's intents, want its one intent arm", arms)
	}
	everySession := strings.ReplaceAll(query, sessionsIntents, "where i.state = 'pending' and i.target like 'session:%'\n")
	for number, text := range []struct {
		name, statement string
		arguments       []any
		control         bool
	}{
		{"the read", query, list, false},
		{"the read with command outcomes", queries.of(commandReader), list, false},
		{"the read as of a position", asOfQueries.of(legacyReader), asOf, false},
		{"the read with command outcomes as of a position", asOfQueries.of(commandReader), asOf, false},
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
	"events", "event_recipients", "comment_deliveries", "delivery_intents", "comments",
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
	if _, err := f.database.Pool.Exec(ctx, `analyze comments`); err != nil {
		t.Fatalf("analyze comments: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer store.ReleaseAsNew(ctx, connection)
	floor := time.Now().Add(-7 * 24 * time.Hour)
	comments := []string{f.items.onIssue.ID, f.items.mention.ID, f.items.inAnswersThread.ID, f.items.onIssueMessage.ID, f.items.aimed.ID}
	touched := []any{
		answersReader, floor,
		[]string{f.items.answered.ID, f.items.declined.ID}, comments, comments,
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
	const threadsByArray = "c.ask_id = any(array(select id::uuid from named"
	readsEveryComment := strings.Replace(touchedQuery, threadsByArray, "c.ask_id::text || '' = any(array(select id from named", 1)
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
		{"the render", renderQueries.of(legacyReader), rendered, nil},
		{"the render with command outcomes", renderQueries.of(commandReader), rendered, nil},
		{"the reach", reachQueries.of(legacyReader), reached, nil},
		{"the reach with command outcomes", reachQueries.of(commandReader), reached, nil},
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
	viewer := *model.ServerViewer
	viewer.LoginProjects = []string{}
	for read := range 2 {
		change, err := Changes(ctx, single.Pool, viewer, answersReader, false, cursor, f.newest(t), time.Now().Add(-7*24*time.Hour), false, false)
		if err != nil {
			t.Fatalf("after read %d: %v", read+1, err)
		}
		if len(change.Changed) != 1 {
			t.Fatalf("after read %d names %v changed, want the edited comment", read+1, change.Changed)
		}
	}
	for name, statement := range map[string]string{"the render": renderQueries.of(legacyReader), "the reach": reachQueries.of(legacyReader)} {
		var generic, custom int64
		if err := single.Pool.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`,
			statement).Scan(&generic, &custom); err != nil {
			t.Fatalf("read how the connection planned %s: %v", name, err)
		}
		if generic != 2 || custom != 0 {
			t.Errorf("two after reads ran %s under %d generic and %d custom plans, want 2 generic and no custom", name, generic, custom)
		}
	}
	for _, test := range []struct {
		name  string
		login []string
	}{
		{"a nil login list", nil},
		{"an empty login list", []string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := storetest.SingleConnection(t, f.database)
			viewer := *model.ServerViewer
			viewer.LoginProjects = test.login
			ctx := t.Context()
			horizon, floor := f.newest(t), time.Now().Add(-7*24*time.Hour)
			_, items, err := ListAsOf(ctx, request.Pool, viewer, answersReader, horizon, floor, floor, false, false)
			if err != nil || len(items) == 0 {
				t.Fatalf("read a full list with an answer: %d items, error %v", len(items), err)
			}
			change, err := Changes(ctx, request.Pool, viewer, answersReader, false, cursor, horizon, floor, false, false)
			if err != nil || len(change.Changed) != 1 || change.Changed[0].ID != f.items.onIssue.ID {
				t.Fatalf("after read must return the edited comment: changed %v, error %v", change.Changed, err)
			}
			var prepared []string
			var generic, custom []int64
			if err := request.Pool.QueryRow(ctx, `select array_agg(statement order by name),
				array_agg(generic_plans order by name), array_agg(custom_plans order by name) from pg_prepared_statements
				where left(ltrim(statement, E' \n\t'), 4) = 'with' and strpos(statement, 'reached_by_destination as (') > 0`).Scan(&prepared, &generic, &custom); err != nil {
				t.Fatalf("read the session's prepared answer statements: %v", err)
			}
			seen := map[string]bool{}
			for index, sql := range prepared {
				name := "full list"
				if strings.Contains(sql, "touched_events as materialized (") {
					name = "delta render"
					if strings.Contains(sql, "select 'answer' as kind, x.id") {
						name = "prior membership"
					}
				}
				if seen[name] {
					t.Fatalf("the request used two %s variants", name)
				}
				seen[name] = true
				if generic[index] != 1 || custom[index] != 0 {
					t.Errorf("the %s used %d generic plans and %d custom plans, want 1 and 0", name, generic[index], custom[index])
				}
				if got, want := strings.Contains(sql, "not_for_login.hides is null"), test.login != nil; got != want {
					t.Errorf("the %s prepared a login filter: got %t, want %t", name, got, want)
				}
			}
			if len(seen) != 3 {
				t.Fatalf("expected three distinct answer statements, got %v", seen)
			}
		})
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
	if _, err := Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, false, cursor, f.newest(t), since, false, false); err != nil {
		t.Fatalf("an after read with %d events after its cursor: %v, want it read", maxAfterEvents, err)
	}
	sparse(f.newest(t)+100, 1)
	_, err := Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, false, cursor, f.newest(t), since, false, false)
	if !errors.Is(err, ErrCursorStale) {
		t.Fatalf("an after read with %d events after its cursor answers %v, want ErrCursorStale", maxAfterEvents+1, err)
	}
}

// A receipt of a message that names no target is the receipt of the message's one attempt: its
// message was written to one target, which its comment's mention holds (receiptTarget). Two messages
// of an older build, each with such a receipt of the send and, after the cursor, one of the session's
// failure, leave the reader's list: one with no delivery intent, and one whose own intent listed it
// until the first receipt. So the list as of the cursor holds both, the after read names both removed
// and neither changed, and no list holds either now, for a reader that declares targetedComments and
// for one that does not.
func TestAnAfterReadDecidesAMessageByReceiptsThatNameNoTarget(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute)
	message := func(body string) *writtenMessage {
		written := f.message(fixtureMessage{author: alice, body: body, target: &target, at: at})
		f.messageCreated(written)
		return written
	}
	bare, intended := message("Look at the pool."), message("Look at the queue.")
	f.intent(model.IntentPostMessage, intended.ID, target, answersReader, model.IntentReasonDirect, "steer", model.IntentPending, at, nil)
	messages := []*writtenMessage{bare, intended}
	for _, written := range messages {
		f.messageDelivery(written, answersReader, "steer", model.DeliveryStateSent, at.Add(time.Second))
	}
	f.send()
	cursor, floor := f.position(t), time.Now().Add(-7*24*time.Hour)
	for _, written := range messages {
		f.exec(`update message_deliveries set state = 'failed', error = 'The host refused the frame.' where message_id = $1`, written.ID)
		f.event(written.owner, "message.delivery", reader, model.MessageDeliveryEventPayload{
			MessageID: written.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader,
			State: model.DeliveryStateFailed, Error: "The host refused the frame.",
		}, time.Now())
	}
	f.send()
	for _, targetedComments := range []bool{false, true} {
		kind := model.SessionAnswerKindMessage
		if targetedComments {
			kind = model.SessionAnswerKindComment
		}
		want := []model.SessionAnswerRef{{Kind: kind, ID: bare.ID}, {Kind: kind, ID: intended.ID}}
		slices.SortFunc(want, compareRefs)
		_, asOfTheCursor, err := ListAsOf(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, cursor.ID, floor, floor, false, targetedComments)
		if err != nil {
			t.Fatalf("read the list as of the cursor: %v", err)
		}
		held := listedItems(asOfTheCursor)
		for _, ref := range want {
			if !held[answerItem{ref.Kind, ref.ID}] {
				t.Errorf("with targeted_comments=%t, the list as of the cursor lacks %s %s, which the session had taken", targetedComments, ref.Kind, ref.ID)
			}
		}
		change, err := Changes(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, false, cursor, f.newest(t), floor, false, targetedComments)
		if err != nil {
			t.Fatalf("read the after read: %v", err)
		}
		if len(change.Changed) != 0 {
			t.Errorf("with targeted_comments=%t, the after read names %v changed, want nothing", targetedComments, change.Changed)
		}
		if !slices.Equal(change.Removed, want) {
			t.Errorf("with targeted_comments=%t, the after read names %v removed, want the two failed messages %v", targetedComments, change.Removed, want)
		}
		now, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, floor, false, targetedComments)
		if err != nil {
			t.Fatalf("read the list now: %v", err)
		}
		for _, item := range now {
			if item.ID == bare.ID || item.ID == intended.ID {
				t.Errorf("with targeted_comments=%t, the list now holds %s %s, whose one attempt failed", targetedComments, item.Kind, item.ID)
			}
		}
	}
}

// A reader that declares no targetedComments reads a message of an older build before and after its
// receipt: before it, the message's own intent lists it as a comment with no mark, and after it, as
// a message marked targeted, since a message frame brought it to the session (deliveredAsMessage).
// The after read names it changed as that message and removed as that comment, so a client that takes
// the delta into the list it held holds the post once, as the full read then gives it.
func TestAReceiptTurnsACommentIntoAMessageForAReaderOfNoTargetedComments(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	target := "session:" + answersReader
	at := time.Now().Add(-time.Minute)
	message := f.message(fixtureMessage{author: alice, body: "Look at the pool.", target: &target, at: at})
	f.messageCreated(message)
	f.messageDelivery(message, answersReader, "steer", model.DeliveryStatePending, at)
	f.intent(model.IntentPostMessage, message.ID, target, answersReader, model.IntentReasonDirect, "steer", model.IntentPending, at, nil)
	f.send()
	asComment := model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: message.ID}
	asMessage := model.SessionAnswerRef{Kind: model.SessionAnswerKindMessage, ID: message.ID}
	held := f.rendered(t, answersReader)
	if item, listed := held[asComment]; !listed || item.Targeted {
		t.Fatalf("before the receipt the reader's list holds the comment: %t, marked targeted: %t; want it listed with no mark", listed, item.Targeted)
	}
	if _, listed := held[asMessage]; listed {
		t.Fatal("before the receipt the reader's list holds the post as a message too")
	}
	cursor := f.position(t)
	f.exec(`update message_deliveries set state = 'sent' where message_id = $1`, message.ID)
	f.event(message.owner, "message.delivery", relay, model.MessageDeliveryEventPayload{
		MessageID: message.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader, State: model.DeliveryStateSent,
	}, time.Now())
	f.send()

	change := f.changesSince(t, answersReader, cursor)
	f.requireChanged(t, answersReader, change.Changed, asMessage)
	if !slices.Equal(change.Removed, []model.SessionAnswerRef{asComment}) {
		t.Errorf("the after read names %v removed, want %v", change.Removed, asComment)
	}
	for _, ref := range change.Removed {
		delete(held, ref)
	}
	for _, item := range change.Changed {
		held[model.SessionAnswerRef{Kind: item.Kind, ID: item.ID}] = item
	}
	if full := f.rendered(t, answersReader); !reflect.DeepEqual(held, full) {
		t.Errorf("the list with the delta taken in holds %d items, want the %d of the full read", len(held), len(full))
	}
	if item, listed := held[asMessage]; !listed || !item.Targeted {
		t.Errorf("after the receipt the list holds the message: %t, marked targeted: %t; want it listed and marked", listed, item.Targeted)
	}
	if _, listed := held[asComment]; listed {
		t.Error("after the receipt the list holds the post as a comment too")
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
