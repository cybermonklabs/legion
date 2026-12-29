package sessionanswers

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
