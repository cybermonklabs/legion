package sessionanswers

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestAnEventOnDispatchsFormThatNamesNoItemLeavesTheOthers holds each read to a person's event on
// Dispatch's form of the session's copy whose payload names no id, a comment.created of payload
// {}, with the session's row: the full read, at the present and at a cut, and the after read each
// list the comment beside it.
func TestAnEventOnDispatchsFormThatNamesNoItemLeavesTheOthers(t *testing.T) {
	t.Parallel()
	form, err := native.DispatchAgentSubject(contracts.NoProject, answersReader)
	if err != nil {
		t.Fatal(err)
	}
	const namesNoItem = `
		with written as (
			insert into events (seq, type, actor, payload, notify, created_at)
			values (0, 'comment.created', '{"kind": "user", "id": "alice"}', '{}', false, $1)
			returning id, created_at
		), delivered as (
			insert into event_delivery_state (id, published_at, published_destinations) select id, created_at, array[$2] from written
		)
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', $3, 'published', 1, true, false, created_at from written`
	t.Run("the full read", func(t *testing.T) {
		t.Parallel()
		f := newCommandAnswersFixture(t)
		at := f.now.Add(-time.Hour)
		f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
		f.issue("AN-1", 1, "The queue's database", nil, nil)
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
		f.commentCreated(comment, form)
		f.exec(namesNoItem, at.Add(time.Second), form, answersReader)
		f.send()
		requireOneRowOfTheEventThatNamesNoItem(t, f)
		for _, read := range []struct {
			name string
			ctx  context.Context
		}{
			{"at the present", t.Context()},
			{"at a cut", asof.WithCut(t.Context(), asof.CutAt(at.Add(time.Minute)))},
		} {
			items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, answersReader, at.Add(-time.Minute), false, false)
			if err != nil {
				t.Fatalf("list the reader's answers %s: %v", read.name, err)
			}
			if len(items) != 1 || items[0].Kind != model.SessionAnswerKindComment || items[0].ID != comment.ID {
				t.Errorf("the reader's list %s holds %+v, want the comment %s alone", read.name, items, comment.ID)
			}
		}
	})
	t.Run("the after read", func(t *testing.T) {
		t.Parallel()
		f := afterReadFixture(t)
		at := time.Now().Add(-time.Minute)
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
		f.commentCreated(comment)
		f.exec(`
			update event_delivery_state set published_at = null, published_destinations = '{}'
			where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)
		`, comment.ID)
		f.exec(namesNoItem, at, form, answersReader)
		f.send()
		cursor := f.position(t)
		if cursor.Unsettled.IsZero() {
			t.Fatalf("the position %+v names no unsettled publication, want the comment's", cursor)
		}
		f.exec(`
			update event_delivery_state set published_at = clock_timestamp() - interval '2 seconds', published_destinations = array[$2, $3]
			where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)
		`, comment.ID, comment.owner.topicStem+"comment.created", form)
		f.recipient("comment.created", comment.ID, model.RecipientKindSession, answersReader, model.RecipientReasonPublished, 1, false)
		f.send()
		requireOneRowOfTheEventThatNamesNoItem(t, f)

		change := f.changesSince(t, answersReader, cursor)
		f.requireChanged(t, answersReader, change.Changed, model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID})
	})
}

func requireOneRowOfTheEventThatNamesNoItem(t *testing.T, f *answersFixture) {
	t.Helper()
	var rows int
	if err := f.database.Pool.QueryRow(t.Context(), `
		select count(*) from event_recipients r join events e on e.id = r.event_id
		where e.type = 'comment.created' and e.payload = '{}' and r.addressee_kind = 'session' and r.addressee = $1
	`, answersReader).Scan(&rows); err != nil {
		t.Fatalf("read the reader's rows of the event that names no item: %v", err)
	}
	if rows != 1 {
		t.Fatalf("the event that names no item has %d rows of the reader, want one: without it no read meets the event", rows)
	}
}

func TestACommentOnDispatchsFormThatMentionsItsSessionKeepsThatRelation(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	form, err := native.DispatchAgentSubject("AN", answersReader)
	if err != nil {
		t.Fatal(err)
	}
	at := f.now.Add(-10 * time.Minute)
	mentioned := f.comment(fixtureComment{issue: "AN-2", author: alice, body: "@session-reader, the pool again.", at: at})
	f.commentCreated(mentioned, form)
	f.commentDelivery(mentioned, answersReader, "sent", at)
	onForm := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Only on Dispatch's form.", at: at.Add(time.Minute)})
	f.commentCreated(onForm, form)
	f.send()

	items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, f.now.Add(-72*time.Hour), false, false)
	if err != nil {
		t.Fatal(err)
	}
	relations := map[string]string{}
	for _, item := range items {
		if item.Kind == model.SessionAnswerKindComment && (item.ID == mentioned.ID || item.ID == onForm.ID) {
			relations[item.ID] = item.Relation
		}
	}
	want := map[string]string{
		mentioned.ID: model.SessionAnswerRelationMentionedYou,
		onForm.ID:    model.SessionAnswerRelationCommentedOnIssue,
	}
	if !maps.Equal(relations, want) {
		t.Errorf("the list holds the two comments on Dispatch's form with relations %v, want %v: the mention keeps its relation", relations, want)
	}
}
