package outbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCatchUpPassWritesTheRowsOfWhatAnOlderBuildPublished is the outbox's part of the store's
// test of that name: a marked event that an older outbox published, to its route's session and to
// a session its write's rows do not name, keeps those rows and gains the catch-up pass's row for
// the other session, and a batch after the pass sends the event no second copy.
func TestTheCatchUpPassWritesTheRowsOfWhatAnOlderBuildPublished(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	event := aMarkedComment(t, database)
	var published time.Time
	if err := database.Pool.QueryRow(ctx, `
		update events set published_at = now(), published_destinations = $2 where id = $1 returning published_at
	`, event.ID, []string{
		contracts.DispatchIssueSubject("TT", "T-1", event.Type),
		contracts.LegacyAgentSubject("session-route"), contracts.LegacyAgentSubject("session-other"),
	}).Scan(&published); err != nil {
		t.Fatalf("publish event %d as an older outbox records it: %v", event.ID, err)
	}
	// The pass reads a publish only once the database's clock is past it by the pass's margin.
	database.RecipientsCatchUpMargin = 10 * time.Millisecond
	waitFor(t, "the database's clock to pass the publish by the catch-up's margin", func() bool {
		var past bool
		if err := database.Pool.QueryRow(ctx, `select clock_timestamp() > $1::timestamptz + interval '20 milliseconds'`, published).Scan(&past); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return past
	})
	if _, err := database.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL); err != nil {
		t.Fatalf("a catch-up pass: %v", err)
	}

	publisher := &recordingPublisher{}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()})
	if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	for _, item := range publisher.all() {
		if item.SourceEventID == fmt.Sprint(event.ID) {
			t.Errorf("the outbox sent the published event a second copy, to %s", item.Topic)
		}
	}
	var got []storetest.RecipientRow
	for _, row := range storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID] {
		if row.Reason == "published" {
			row.Place = 0
		}
		got = append(got, row)
	}
	want := append(markedCommentRows(),
		storetest.RecipientRow{Kind: "session", Addressee: "session-other", Reason: "published", PersonWords: true})
	slices.SortFunc(got, func(a, b storetest.RecipientRow) int { return strings.Compare(a.Addressee, b.Addressee) })
	slices.SortFunc(want, func(a, b storetest.RecipientRow) int { return strings.Compare(a.Addressee, b.Addressee) })
	if !slices.Equal(got, want) {
		t.Fatalf("the event holds the rows %+v; want the write's rows as it recorded them and a published row for the session they do not name, %+v", got, want)
	}
}

// TestAMarkedEventsDestinationsAreTheWritesRowsAloneAfterTheCatchUpPassAddsOne: a marked event
// that an older outbox backed off after it reached a session its write's rows do not name gains,
// from the catch-up pass, a published row for that session, whose place counts from 1 as the
// write's rows' places do. A keyed replay of the write's recipients answer
// (SelectWriteDestinations) then names what its first answer named, the write's rows in their
// place order, and the batch's destinations for the event are its owner subjects and those rows:
// the answer and the delivery come from the write's one decision.
func TestAMarkedEventsDestinationsAreTheWritesRowsAloneAfterTheCatchUpPassAddsOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	event := aMarkedComment(t, database)
	deps := withHeldRoles(Deps{Store: database})
	first, err := SelectWriteDestinations(ctx, deps, []int64{event.ID})
	if err != nil {
		t.Fatalf("the write's recipients answer: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update events set published_destinations = $2 where id = $1`,
		event.ID, []string{contracts.LegacyAgentSubject("session-other")}); err != nil {
		t.Fatalf("record the session an older outbox reached before it backed event %d off: %v", event.ID, err)
	}
	if _, err := database.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL); err != nil {
		t.Fatalf("a catch-up pass: %v", err)
	}
	if rows := storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID]; !slices.ContainsFunc(rows, func(row storetest.RecipientRow) bool {
		return row.Addressee == "session-other" && row.Reason == "published" && row.Place == 1
	}) {
		t.Fatalf("after the catch-up pass the event holds the rows %+v; want a published row for session-other at place 1 beside the write's", rows)
	}

	replay, err := SelectWriteDestinations(ctx, deps, []int64{event.ID})
	if err != nil {
		t.Fatalf("the replay of the write's recipients answer: %v", err)
	}
	var want []recipientKey
	for _, row := range markedCommentRows() {
		want = append(want, recipientKey{row.Kind, row.Addressee})
	}
	for _, answered := range []struct {
		name    string
		answers []model.WriteEventDestinations
	}{{"the first answer", first}, {"the replay", replay}} {
		if len(answered.answers) != 1 {
			t.Fatalf("%s answers %d events, want the one", answered.name, len(answered.answers))
		}
		var got []recipientKey
		for _, recipient := range answered.answers[0].Items {
			got = append(got, recipientKey{recipient.Kind, recipient.ID})
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s names %v, want the write's rows in their place order, %v", answered.name, got, want)
		}
	}

	pending, _, _, err := readBatch(ctx, deps)
	if err != nil {
		t.Fatalf("read the batch: %v", err)
	}
	if len(pending) != 1 || pending[0].event.ID != event.ID {
		t.Fatalf("the batch read %d events, want event %d alone", len(pending), event.ID)
	}
	item := &batchEvent{pendingEvent: pending[0], delivered: publishedDestinationSet(pending[0].destinations)}
	if item.item, err = envelope(item.event, item.slug, item.record); err != nil {
		t.Fatalf("the envelope of event %d: %v", event.ID, err)
	}
	selected, err := eventDestinations(ctx, deps, item, markedEventLookups{t: t, event: item.event})
	if err != nil {
		t.Fatalf("the destinations of event %d: %v", event.ID, err)
	}
	var got []string
	for _, dest := range selected.list {
		got = append(got, dest.subject)
	}
	wantSubjects := slices.Clone(ownerSubjects(item.event, item.item))
	for _, row := range markedCommentRows() {
		wantSubjects = append(wantSubjects, recipientSubject(row))
	}
	if !slices.Equal(got, wantSubjects) {
		t.Errorf("the batch sends the event to %v, want its owner subjects and then the write's rows, %v", got, wantSubjects)
	}
}

// aMarkedComment seeds the issue T-1 in database and writes a person's comment on it with the mark
// and rows of markedCommentRows, as its write records them at its commit.
func aMarkedComment(t *testing.T, database *store.Store) model.Event {
	t.Helper()
	seedIssue(t, database, "T-1", nil)
	event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": uuid.NewString()}})
	storetest.MarkWithRows(t, database, event.ID, model.PersonWordsEventTypesSQL, markedCommentRows())
	return event
}

// markedCommentRows is the rows aMarkedComment's write records: the route's session, then the
// claimant, as a person's words.
func markedCommentRows() []storetest.RecipientRow {
	return []storetest.RecipientRow{
		{Kind: "session", Addressee: "session-route", Reason: "route", Place: 1, PersonWords: true, AtCommit: true},
		{Kind: "session", Addressee: "session-claimant", Reason: "claimant", Place: 2, PersonWords: true, AtCommit: true},
	}
}
