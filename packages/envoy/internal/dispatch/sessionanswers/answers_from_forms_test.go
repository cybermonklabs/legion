package sessionanswers

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type recordedForm struct {
	name, subject string
	read          bool
}

func recordedForms(t *testing.T, session string) []recordedForm {
	t.Helper()
	form := func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("build a per-session form of %s: %v", session, err)
		}
		return subject
	}
	dispatch := form(native.DispatchAgentSubject("AN", session))
	return []recordedForm{
		{"Dispatch's form under a project", dispatch, true},
		{"Dispatch's form under a project the table does not hold", form(native.DispatchAgentSubject("GONE", session)), true},
		{"Dispatch's form with no project", form(native.DispatchAgentSubject(contracts.NoProject, session)), true},
		{"the merge-state copy", form(native.MergeStateSubject("acme", "widgets", "7", session)), true},
		{"the broker's wake", form(native.BrokerWakeSubject(session)), true},
		{"the listener's notice", form(native.NoticeSubject("AN", session)), true},
		{"a malformed subject under Dispatch's prefix", dispatch + ".more", false},
	}
}

// Two writers read a recorded name for the answers read: the outbox's record of an unmarked event
// and the catch-up pass, whose cursor never comes back to an event it passed. This test is the
// pass's: a person's event recorded on any per-session form is in the named session's list after
// it, whether the event was published or an outbox recorded its destination and backed it off.
func TestTheAnswersReadListsAnEventRecordedOnEachPerSessionForm(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed nowhere", nil, nil)
	owner := issueOwner("AN-1")
	comment := func(body string, at time.Time, publishedAt *time.Time, topic string) answerItem {
		written := f.comment(fixtureComment{issue: "AN-1", author: alice, body: body, at: at})
		f.writeEvent(recipientsEvent{
			owner: owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(written), at: at,
			publishedAt: publishedAt, destinations: []string{owner.topic("comment.created"), topic},
		})
		return answerItem{"comment", written.ID}
	}
	forms := recordedForms(t, backfillReader)
	cut := f.now.Add(-96 * time.Hour)
	names := map[answerItem]string{}
	atPresent, atCut := itemSet(), itemSet()
	for index, form := range forms {
		before := -time.Duration(index+1) * 10 * time.Minute
		at, earlier := f.now.Add(before), cut.Add(before)
		published := comment("Published now.", at, new(at.Add(time.Second)), form.subject)
		backedOff := comment("Still owed its other copies.", at.Add(time.Minute), nil, form.subject)
		old := comment("Published before the cut.", earlier, new(earlier.Add(time.Second)), form.subject)
		names[published], names[backedOff], names[old] = form.name+", published", form.name+", not published", form.name+", at the cut"
		if form.read {
			atPresent[published], atPresent[backedOff], atCut[old] = true, true, true
		}
	}
	f.send()
	if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
		t.Fatalf("run the catch-up pass: %v", err)
	}
	for item, name := range names {
		t.Logf("%s is on %s", item, name)
	}
	const window = 72 * time.Hour
	requireListedItems(t, "the list at the present", listItems(t, t.Context(), f, backfillReader, f.now.Add(-window)), atPresent)
	requireListedItems(t, "the list at the cut", listItems(t, asof.WithCut(t.Context(), asof.CutAt(cut)), f, backfillReader, cut.Add(-window)), atCut)
	requireListedItems(t, "another session's list", listItems(t, t.Context(), f, backfillOther, f.now.Add(-window)), itemSet())
}

func TestAnEventOnDispatchsFormThatNamesNoItemLeavesTheOthers(t *testing.T) {
	t.Parallel()
	form, err := native.DispatchAgentSubject(contracts.NoProject, answersReader)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("the full read", func(t *testing.T) {
		t.Parallel()
		f := newCommandAnswersFixture(t)
		f.rowless = true
		at := f.now.Add(-time.Hour)
		f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
		f.issue("AN-1", 1, "The queue's database", nil, nil)
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
		f.commentCreated(comment, form)
		f.event(eventOwner{}, "comment.created", alice, map[string]any{}, at.Add(time.Second), form)
		f.exec(`update events set published_at = created_at where published_at is null`)
		f.send()
		if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
			t.Fatalf("run the catch-up pass: %v", err)
		}
		var malformedRecipients int
		if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from event_recipients r
			join events e on e.id = r.event_id
			where e.type = 'comment.created' and e.payload = '{}' and r.addressee_kind = 'session' and r.addressee = $1`,
			answersReader).Scan(&malformedRecipients); err != nil || malformedRecipients != 1 {
			t.Fatalf("malformed event has %d recipient rows: %v, want one to exercise the answers reads", malformedRecipients, err)
		}
		for _, read := range []struct {
			name string
			ctx  context.Context
		}{
			{"at the present", t.Context()},
			{"at a cut", asof.WithCut(t.Context(), asof.CutAt(at.Add(time.Minute)))},
		} {
			items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, answersReader, at.Add(-time.Minute), false)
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
		f.rowless = true
		at := time.Now().Add(-time.Second)
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
		f.commentCreated(comment)
		f.exec(`update events set published_at = null, published_destinations = '{}'
			where type = 'comment.created' and payload->>'id' = $1`, comment.ID)
		f.event(eventOwner{}, "comment.created", alice, map[string]any{}, at, form)
		f.exec(`update events set published_at = created_at where payload = '{}' and type = 'comment.created'`)
		f.send()
		cursor := f.position(t)
		if cursor.Unsettled.IsZero() {
			t.Fatalf("the position %+v names no unsettled publication, want the comment's", cursor)
		}
		publishedAt := time.Now().UTC()
		f.exec(`update events set published_at = $2, published_destinations = array[$3, $4]
			where type = 'comment.created' and payload->>'id' = $1`, comment.ID, publishedAt, comment.owner.topic("comment.created"), form)
		f.send()
		storetest.WaitPastTheCatchUpMargin(t, f.database, publishedAt)
		if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
			t.Fatalf("run the catch-up pass: %v", err)
		}
		var malformedRecipients int
		if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from event_recipients r
			join events e on e.id = r.event_id
			where e.type = 'comment.created' and e.payload = '{}' and r.addressee_kind = 'session' and r.addressee = $1`,
			answersReader).Scan(&malformedRecipients); err != nil || malformedRecipients != 1 {
			t.Fatalf("malformed event has %d recipient rows: %v, want one to exercise the after read", malformedRecipients, err)
		}
		change := f.changesSince(t, answersReader, cursor)
		f.requireChanged(t, answersReader, change.Changed, model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID})
	})
}

func TestTheListShowsAViewerOnlyTheItemsItSeesOnDispatchsFormAsOnTheTopic(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{agentTopic(answersReader), "notifications.dispatch.agent.AN.session-reader"} {
		t.Run(topic, func(t *testing.T) {
			t.Parallel()
			f := newCommandAnswersFixture(t)
			f.rowless = true
			f.exec(`insert into projects (key, name, default_assignee, visibility) values ('AN', 'Answers', 'alice', 'private')`)
			at := f.now.Add(-time.Hour)
			f.issue("AN-1", 1, "The queue's database", nil, nil)
			issue := f.ask(issueOwner("AN-1"), alice, "Which database backs the queue?", at)
			document := f.document(nil, "queue-notes", "Queue notes", answersReader)
			doc := f.ask(document.owner(), alice, "Should the notes list each queue?", at)
			const fileID = "8d0b5f0e-7c1a-4b8e-9f43-2a6d1c5e7b90"
			f.exec(`insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, $2, 'queue-png', 'queue.png', 'image', jsonb_build_object('kind', 'session', 'id', $2::text))`,
				fileID, answersReader)
			conversation := f.ask(eventOwner{artifactID: new(fileID), key: fileID}, alice, "What does the screenshot show?", at)
			f.answer(issue, alice, "A private issue report.", at.Add(time.Second), topic)
			f.answer(doc, alice, "A private document report.", at.Add(time.Second), topic)
			f.answer(conversation, alice, "A conversation report.", at.Add(time.Second), topic)
			message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "A private message.", at: at.Add(2 * time.Second)})
			f.messageCreated(message, topic)
			f.exec(`update events set published_at = created_at where published_at is null`)
			f.send()
			if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
				t.Fatalf("run the catch-up pass: %v", err)
			}

			for _, tc := range []struct {
				name   string
				viewer model.Viewer
				want   map[string]string
			}{
				{"member", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN"}}, map[string]string{
					issue.ID: "A private issue report.", doc.ID: "A private document report.", conversation.ID: "A conversation report.",
					message.ID: "A private message.",
				}},
				{"nonmember", model.Viewer{Person: "bob", Open: true, AnyPrivate: true},
					map[string]string{conversation.ID: "A conversation report."}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					items, err := List(t.Context(), f.database.Pool, tc.viewer, answersReader, at.Add(-time.Minute), false)
					if err != nil {
						t.Fatal(err)
					}
					got := make(map[string]string, len(items))
					for _, item := range items {
						got[item.ID] = item.Text
					}
					if len(items) != len(tc.want) || !maps.Equal(got, tc.want) {
						t.Fatalf("got answers %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
}
