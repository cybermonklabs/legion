package outbox

import (
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheOutboxRunsNoRecipientLookupForAMarkedEvent writes, on I-1 of the fixture world, one
// marked event of each type recipientstest.Rows names, with rows of its own (listedRowsOf), and
// then moves everything a lookup would read: the issue's route and claim, a follow of its ask and
// a credit of its two documents. The batch reads each event, and its destinations, built over
// lookups whose eight recipient reads fail the test when asked, are its owner subjects, then its
// rows in place order, a role row as its role topic: what the write recorded, whatever the route
// and the claim say now. SelectWriteDestinations answers the same subjects and the same
// recipients for the same events.
func TestTheOutboxRunsNoRecipientLookupForAMarkedEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	w := seedStaticWorld(t, database)[0]
	alice := model.Actor{Kind: "user", ID: "alice"}
	recorded := map[int64][]storetest.RecipientRow{}
	var ids []int64
	for _, eventType := range listedTypes() {
		event := insertUnmarkedEvent(t, database, model.Event{
			IssueKey: new(w.key), Type: eventType, Actor: alice, Payload: worldPayloads(eventType, w)[0].payload,
		})
		rows := listedRowsOf(eventType)
		storetest.MarkWithRows(t, database, event.ID, model.PersonWordsEventTypesSQL, rows)
		recorded[event.ID] = rows
		ids = append(ids, event.ID)
	}
	moveTheRouting(t, database, w)

	deps := withHeldRoles(Deps{Store: database})
	pending, _, _, err := readBatch(ctx, deps)
	if err != nil {
		t.Fatalf("read the batch: %v", err)
	}
	if len(pending) != len(ids) {
		t.Fatalf("the batch read %d events, want the %d marked ones", len(pending), len(ids))
	}
	for _, read := range pending {
		item := &batchEvent{pendingEvent: read, delivered: publishedDestinationSet(read.destinations)}
		if item.item, err = envelope(read.event, read.slug, read.record); err != nil {
			t.Fatalf("the envelope of event %d: %v", read.event.ID, err)
		}
		selected, err := eventDestinations(ctx, deps, item, markedEventLookups{t: t, event: read.event})
		if err != nil {
			t.Errorf("the destinations of marked %s event %d: %v", read.event.Type, read.event.ID, err)
			continue
		}
		var got []string
		for _, dest := range selected.list {
			got = append(got, dest.subject)
		}
		want := slices.Clone(ownerSubjects(read.event, item.item))
		for _, row := range recorded[read.event.ID] {
			want = append(want, recipientSubject(row))
		}
		if !slices.Equal(got, want) {
			t.Errorf("marked %s event %d goes to %v, want its owner subjects and then its rows, %v",
				read.event.Type, read.event.ID, got, want)
		}
	}

	answers, err := SelectWriteDestinations(ctx, deps, ids)
	if err != nil {
		t.Fatalf("the write's recipients answer of the marked events: %v", err)
	}
	for _, answer := range answers {
		item, err := envelope(answer.Event, "", nil)
		if err != nil {
			t.Fatalf("the envelope of event %d: %v", answer.Event.ID, err)
		}
		if want := ownerSubjects(answer.Event, item); !slices.Equal(answer.Subjects, want) {
			t.Errorf("the answer for marked %s event %d names the subjects %v, want %v", answer.Event.Type, answer.Event.ID, answer.Subjects, want)
		}
		var got, want []recipientKey
		for _, recipient := range answer.Items {
			got = append(got, recipientKey{recipient.Kind, recipient.ID})
		}
		for _, row := range recorded[answer.Event.ID] {
			want = append(want, recipientKey{row.Kind, row.Addressee})
		}
		if !slices.Equal(got, want) {
			t.Errorf("the answer for marked %s event %d names %v, want its rows, %v", answer.Event.Type, answer.Event.ID, got, want)
		}
	}
}

// listedTypes is each event type recipientstest.Rows names, in the list's order.
func listedTypes() []string {
	var types []string
	for _, row := range recipientstest.Rows {
		if !slices.Contains(types, row.Type) {
			types = append(types, row.Type)
		}
	}
	return types
}

// listedRowsOf is the rows of a marked event of eventType: one for each entry of
// recipientstest.Rows that names a route for that type, with the entry's reason, in the list's
// order, each for a session of its own that no lookup of the fixture world names, and worldRole
// for the role route's entry. A type whose entries name no route gets none.
func listedRowsOf(eventType string) []storetest.RecipientRow {
	var rows []storetest.RecipientRow
	for _, entry := range recipientstest.Rows {
		if entry.Route == "" || entry.Type != eventType {
			continue
		}
		place := int64(len(rows) + 1)
		row := storetest.RecipientRow{Kind: "session", Addressee: "session-recorded-" + strconv.FormatInt(place, 10), Reason: entry.Reason, Place: place}
		if entry.Case == "route role" {
			row.Kind, row.Addressee = "role", worldRole
		}
		rows = append(rows, row)
	}
	return rows
}

// recipientSubject is the subject the outbox sends row's copy to: a session's own subject, or a
// role's topic, which the batch forwards to its holder.
func recipientSubject(row storetest.RecipientRow) string {
	if row.Kind == "role" {
		return contracts.RoleTopicPrefix + row.Addressee
	}
	return contracts.LegacyAgentSubject(row.Addressee)
}

// moveTheRouting changes what each lookup of w's events would read after they were written: its
// route and its claim, a follow of its ask, and a credit of its spec and of its notes.
func moveTheRouting(t *testing.T, database *store.Store, w worldIssue) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'session:session-new-route' where key = $1`, w.key); err != nil {
		t.Fatalf("route %s anew: %v", w.key, err)
	}
	claimIssue(t, database, w.key, model.Actor{Kind: "session", ID: "session-new-claimant"})
	seedFollower(t, database, w.ask, "session-new-follower")
	for _, document := range []string{w.spec, w.notes} {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 2, 'Text, again.', '[{"kind":"session","id":"session-new-credit"}]')
		`, document); err != nil {
			t.Fatalf("credit a new session in document %s: %v", document, err)
		}
	}
}

// markedEventLookups is the lookup a marked event's destinations are built over: each of its
// eight recipient reads fails the test, naming the event and the read, and answers an error. The
// reading of a comment's mentions and the event's intents, which are no recipient reads, answer
// none.
type markedEventLookups struct {
	t     *testing.T
	event model.Event
}

func (l markedEventLookups) asked(read, id string) error {
	l.t.Errorf("the destinations of marked %s event %d asked %s(%s), a recipient read", l.event.Type, l.event.ID, read, id)
	return fmt.Errorf("a marked event asked %s(%s)", read, id)
}

func (l markedEventLookups) followers(askID string) ([]string, error) {
	return nil, l.asked("followers", askID)
}

func (l markedEventLookups) rootCommentAuthor(commentID string) (model.Actor, bool, error) {
	return model.Actor{}, false, l.asked("rootCommentAuthor", commentID)
}

func (l markedEventLookups) messageAuthor(messageID string) (model.Actor, bool, error) {
	return model.Actor{}, false, l.asked("messageAuthor", messageID)
}

func (l markedEventLookups) documentAuthors(artifactID string) ([]string, error) {
	return nil, l.asked("documentAuthors", artifactID)
}

func (l markedEventLookups) commentRecipients(commentID string) ([]threadRecipient, error) {
	return nil, l.asked("commentRecipients", commentID)
}

func (l markedEventLookups) primaryDocumentAuthors(issueKey string) ([]string, error) {
	return nil, l.asked("primaryDocumentAuthors", issueKey)
}

func (l markedEventLookups) mentionFallbackKeys(commentID string) (map[string]string, error) {
	return nil, l.asked("mentionFallbackKeys", commentID)
}

func (l markedEventLookups) threadLeaves(commentID string) ([]string, error) {
	return nil, l.asked("threadLeaves", commentID)
}

func (markedEventLookups) mentionDeliveries(string) (mentionDeliveries, error) {
	return newMentionDeliveries(), nil
}

func (markedEventLookups) intentsOfEvent(int64) []eventIntent { return nil }

// TestAnEventAnOlderBuildWroteReachesTheRecipientsTheLookupsName writes, as a build before the
// static recipients writes them, an ask.answered whose ask two sessions follow and a person's reply
// in a thread a session wrote, neither marked. The outbox sends each to the sessions today's
// lookups name, and records a row for each of them with its route's reason, none written at the
// commit.
func TestAnEventAnOlderBuildWroteReachesTheRecipientsTheLookupsName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	ask := seedAsk(t, database, "T-1", alice, "Ship it?")
	seedFollower(t, database, ask, "session-first-follower")
	seedFollower(t, database, ask, "session-second-follower")
	root := seedThreadComment(t, database, "T-1", "", writer, nil)
	reply := seedThreadComment(t, database, "T-1", "", alice, &root)
	checks := []struct {
		event model.Event
		want  []storetest.RecipientRow
	}{
		{
			event: insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
				Payload: map[string]any{"id": ask}}),
			want: []storetest.RecipientRow{
				{Kind: "session", Addressee: "session-first-follower", Reason: "follower"},
				{Kind: "session", Addressee: "session-second-follower", Reason: "follower"},
			},
		},
		{
			event: insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: map[string]any{"id": reply, "reply_to": root}}),
			want: []storetest.RecipientRow{{Kind: "session", Addressee: writer.ID, Reason: "author"}},
		},
	}

	stop := run(t, database, &recordingPublisher{}, events.NewBroker())
	ids := make([]int64, len(checks))
	for index, check := range checks {
		ids[index] = check.event.ID
		waitFor(t, fmt.Sprintf("the outbox publishing the %s", check.event.Type), func() bool {
			return publishedAt(t, database, check.event.ID) != nil
		})
	}
	stop()
	for _, check := range checks {
		var reached []string
		for _, row := range check.want {
			reached = append(reached, contracts.LegacyAgentSubject(row.Addressee))
		}
		if got := agentTopics(readEventRow(t, database, check.event.ID).destinations); !slices.Equal(got, reached) {
			t.Fatalf("the %s reached %v, want the sessions the lookups name, %v", check.event.Type, got, reached)
		}
	}

	recorded := storetest.ReadRecipientRows(t, database, ids)
	for _, check := range checks {
		var got []storetest.RecipientRow
		for _, row := range recorded[check.event.ID] {
			if row.AtCommit {
				t.Errorf("the %s's row %+v reads written at the commit, which its build did not write", check.event.Type, row)
			}
			got = append(got, storetest.RecipientRow{Kind: row.Kind, Addressee: row.Addressee, Reason: row.Reason})
		}
		if !slices.Equal(got, check.want) {
			t.Errorf("the %s has the rows %+v, want %+v", check.event.Type, got, check.want)
		}
	}
}

// TestTheLookupPathRecordsNoRowForAnAddresseePastTheBound writes, as a build before the static
// recipients writes them, two edits of a person's comment on an issue routed to a session whose
// id is past the store's address bound and claimed by another session, neither marked. One batch
// sends each to both sessions, publishes both, and records for each the claimant's row alone: an
// addressee past the bound is past what an index row of event_recipients holds, and a refused row
// would fail the record of every event of the owner. The events are edits, not comment.created,
// because events_person_words_destinations, which holds a person's words'
// published_destinations, refuses a subject of that size itself.
func TestTheLookupPathRecordsNoRowForAnAddresseePastTheBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	// Incompressible, since an index row compresses a run of one byte under the bound (randRole).
	far := randRole(3000)
	seedIssue(t, database, "T-1", new("session:"+far))
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
	alice := model.Actor{Kind: "user", ID: "alice"}
	ids := make([]int64, 2)
	for index := range ids {
		ids[index] = insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.edited", Actor: alice,
			Payload: map[string]any{"id": uuid.NewString()}}).ID
	}

	deps := withHeldRoles(Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker()})
	if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	reached := []string{contracts.LegacyAgentSubject(far), contracts.LegacyAgentSubject("session-claimant")}
	slices.Sort(reached)
	recorded := storetest.ReadRecipientRows(t, database, ids)
	for _, id := range ids {
		row := readEventRow(t, database, id)
		if row.publishedAt == nil {
			t.Fatalf("the batch did not publish edit %d: %+v", id, row)
		}
		got := agentTopics(row.destinations)
		slices.Sort(got)
		if !slices.Equal(got, reached) {
			t.Errorf("edit %d reached %v, want the route's session and the claimant, %v", id, got, reached)
		}
		var rows []storetest.RecipientRow
		for _, recipient := range recorded[id] {
			rows = append(rows, storetest.RecipientRow{Kind: recipient.Kind, Addressee: recipient.Addressee, Reason: recipient.Reason})
		}
		if want := []storetest.RecipientRow{{Kind: "session", Addressee: "session-claimant", Reason: "claimant"}}; !slices.Equal(rows, want) {
			t.Errorf("edit %d has the rows %+v, want the claimant's alone, %+v", id, rows, want)
		}
	}
}
