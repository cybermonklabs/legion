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
	"github.com/sjawhar/envoy/internal/testwait"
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

// position is the position at the newest event, of an after read over the week it renders.
func (f *answersFixture) position(t *testing.T) Position {
	t.Helper()
	position, err := PositionAt(context.Background(), f.database.Pool, *model.ServerViewer, f.newest(t), time.Now().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("read the position at the newest event: %v", err)
	}
	return position
}

func (f *answersFixture) pastTheCatchUpMargin(t *testing.T, at time.Time) {
	t.Helper()
	past := at.Add(store.RecipientsCatchUpMargin * 11 / 10)
	testwait.Until(t, "the database's clock to pass "+past.Format(time.RFC3339Nano), func() (struct{}, bool) {
		var passed bool
		if err := f.database.Pool.QueryRow(context.Background(), `select clock_timestamp() > $1`, past).Scan(&passed); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return struct{}{}, passed
	})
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
				f.pastTheCatchUpMargin(t, at)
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
			f.pastTheCatchUpMargin(t, at)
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

// isMovedReceiptLookup is whether node is an after read's read of the receipts of its touched posts
// after the position (movedAttempts): a read of receiptsIndex whose condition names the post and
// bounds its whole key, the post and the id, from below.
func isMovedReceiptLookup(node explaintest.Node) bool {
	return node.Index == receiptsIndex && strings.Contains(node.IndexCond, "COALESCE") && strings.Contains(node.IndexCond, "> ROW(")
}

// isReceiptsAfterScan is whether node is a full read's read of the events after the position
// (movedAttempts' receipts_after): a read of eventsKey bounded from below by the position.
func isReceiptsAfterScan(node explaintest.Node) bool {
	return node.Alias == "after_bound" && node.Index == eventsKey && strings.Contains(node.IndexCond, "id >")
}

// An after read renders the items it touched by their ids, so its cost follows what changed
// rather than the session's window or the log above its positions: under the generic plan a
// prepared statement settles on and under the plan made for its values, both run, the render as of
// the newest event and the reach as of a cursor as far back as an after read walks, from no window's
// start, read events only through the indexes of the touched items' payload ids, the event of each
// of their intents by its id, and the receipts of a touched post by its post
// (readsTheTouchedItemsByID), and each reads the receipts at or below its position and after it
// by their post (isReceiptLookup, isMovedReceiptLookup), over the answers fixture, whose window
// holds 4,000 events delivered to other sessions and the reader's own deliveries of a week. The
// controls must fail the same check: the full read (query), which reads the session's window
// through its rows of event_recipients and each row's event by its primary key, and the render with
// the full read's read of the events after its position along the primary key.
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
	newest := f.newest(t)
	rendered := append(slices.Clone(touched), newest)
	reached := append(slices.Clone(touched), newest-maxAfterEvents)
	reached[1] = unbounded
	full := []any{answersReader, since, serverVisibility, newest}
	scansAfterItsPosition := strings.Replace(renderQuery, movedAttempts(touchedFilter.movedPosts, "$9"), movedAttempts("", "$9"), 1)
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
			nodes := explaintest.Nodes(t, plan.plan)
			if !slices.ContainsFunc(nodes, isReceiptLookup) || !slices.ContainsFunc(nodes, isMovedReceiptLookup) {
				t.Errorf("%s reads the touched posts' receipts by no read of %s that names the post and bounds the id from above and one from below:\n%s",
					subject, receiptsIndex, plan.plan)
			}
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
		insert into events (seq, type, actor, payload, notify, created_at, published_at)
		select 0, 'message.delivery', $1::jsonb,
		       jsonb_build_object('message_id', gen_random_uuid()::text, 'attempt', 1, 'delivery', 'steer',
		                          'session_id', $2::text, 'state', 'failed', 'error', 'The listener could not be reached.'),
		       false, at, at
		from generate_series(1, 3000) n
		cross join lateral (select now() - interval '30 days' - make_interval(hours => n) as at) old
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
	defer connection.Release()
	messages := []string{command.ID}
	newest := f.newest(t)
	touched := func(start any) []any {
		return []any{answersReader, start, []string{}, []string{}, messages, []string{}, messages, serverVisibility, newest}
	}
	sessionsFailedReceipts := strings.Replace(commandReachQuery, failedReceiptIDs(touchedFilter.failedMessages, false, "$9"),
		failedReceiptIDs("", false, "$9")+` and e.payload->>'message_id' = any($5::text[])`, 1)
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
	list := []any{answersReader, time.Now().Add(-Window), serverVisibility, noBound}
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
