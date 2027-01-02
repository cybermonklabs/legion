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

func TestTheCatchUpPassWritesTheRowsOfWhatAnOlderBuildPublished(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	event := aMarkedComment(t, database)
	var published time.Time
	if err := database.Pool.QueryRow(ctx, `
		update event_delivery_state set published_at = now(), published_destinations = $2 where id = $1 returning published_at
	`, event.ID, []string{
		contracts.DispatchIssueSubject("TT", "T-1", event.Type),
		contracts.LegacyAgentSubject("session-route"), contracts.LegacyAgentSubject("session-other"),
	}).Scan(&published); err != nil {
		t.Fatalf("publish event %d as an older outbox records it: %v", event.ID, err)
	}
	storetest.WaitPastTheCatchUpMargin(t, database, published)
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

func TestAnOlderPendingCheckInChangeStillReachesItsSessionsAfterCatchUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	actor := model.Actor{Kind: "user", ID: "alice"}
	checkIn := writeEvent(t, database, model.Event{
		IssueKey: new("T-1"), Type: model.CheckInChanged, Actor: actor,
		Payload: model.CheckInChangedPayload{
			CheckInID: uuid.NewString(), ThreadID: uuid.NewString(), State: "active", Change: model.CheckInChangeAgent,
			SessionID: "session-new", PreviousSessionID: "session-old",
		},
	})
	comment := writeEvent(t, database, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: actor,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: uuid.NewString()}},
	})
	current, previous := contracts.LegacyAgentSubject("session-new"), contracts.LegacyAgentSubject("session-old")
	// The pass writes no second row for a session that the write recorded, so only a session that it
	// did not record shows whether the pass read an event's subjects.
	unrecorded := contracts.LegacyAgentSubject("session-other")
	ids := []int64{checkIn.ID, comment.ID}
	if _, err := database.Pool.Exec(ctx, `update event_delivery_state set published_destinations = $1 where id = any($2)`,
		[]string{current, unrecorded}, ids); err != nil {
		t.Fatalf("record the subjects each event reached before the older outbox backed off: %v", err)
	}
	if _, err := database.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL); err != nil {
		t.Fatalf("catch up older recipients: %v", err)
	}
	want := []storetest.RecipientRow{
		{Kind: "session", Addressee: "session-new", Reason: "check-in-change", Place: 1, AtCommit: true},
		{Kind: "session", Addressee: "session-old", Reason: "check-in-change", Place: 2, AtCommit: true},
	}
	rows := storetest.ReadRecipientRows(t, database, ids)
	if control := rows[comment.ID]; len(control) != 2 || !control[0].PersonWords || !control[1].PersonWords {
		t.Fatalf("the control comment has rows %+v, want a person's-words catch-up row for each session it reached", control)
	}
	if got := rows[checkIn.ID]; !slices.Equal(got, want) {
		t.Fatalf("after the catch-up pass the check-in change has rows %+v, want its write's alone, %+v", got, want)
	}
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("publish pending events: %v", err)
	}
	var sent []string
	for _, item := range publisher.all() {
		if item.SourceEventID == fmt.Sprint(checkIn.ID) {
			sent = append(sent, item.Topic)
		}
	}
	if !slices.Equal(sent, []string{previous}) {
		t.Errorf("the outbox sent to %v, want only the former session it still owed %s", sent, previous)
	}
	event := readEventRow(t, database, checkIn.ID)
	if reached := []string{current, unrecorded, previous}; event.publishedAt == nil || !slices.Equal(event.destinations, reached) {
		t.Errorf("the check-in change has published_at %v and reached %v, want it published to %v", event.publishedAt, event.destinations, reached)
	}
	if got := storetest.ReadRecipientRows(t, database, ids)[checkIn.ID]; !slices.Equal(got, want) {
		t.Errorf("the published check-in change has rows %+v, want its write's alone, %+v", got, want)
	}
}

func TestAMarkedEventsDestinationsAreTheWritesRowsAloneAfterTheCatchUpPassAddsOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	event := aMarkedComment(t, database)
	deps := withHeldRoles(Deps{Store: database})
	first, err := SelectWriteDestinations(ctx, t.Context, deps, []int64{event.ID})
	if err != nil {
		t.Fatalf("the write's recipients answer: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update event_delivery_state set published_destinations = $2 where id = $1`,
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

	replay, err := SelectWriteDestinations(ctx, t.Context, deps, []int64{event.ID})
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

	pending, _, _, err := readBatch(ctx, deps, holding(t, deps).instance)
	if err != nil {
		t.Fatalf("read the batch: %v", err)
	}
	if len(pending) != 1 || pending[0].event.ID != event.ID {
		t.Fatalf("the batch read %d events, want event %d alone", len(pending), event.ID)
	}
	item := &batchEvent{pendingEvent: pending[0], delivered: recordedSetOf(pending[0].destinations)}
	if item.item, err = envelope(item.event, item.slug, item.record); err != nil {
		t.Fatalf("the envelope of event %d: %v", event.ID, err)
	}
	selected := eventDestinations(item)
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

func aMarkedComment(t *testing.T, database *store.Store) model.Event {
	t.Helper()
	seedIssue(t, database, "T-1", nil)
	event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.CommentEventPayload{Comment: model.Comment{ID: uuid.NewString()}}})
	storetest.MarkWithRows(t, database, event.ID, model.PersonWordsEventTypesSQL, markedCommentRows())
	return event
}

func markedCommentRows() []storetest.RecipientRow {
	return []storetest.RecipientRow{
		{Kind: "session", Addressee: "session-route", Reason: "route", Place: 1, PersonWords: true, AtCommit: true},
		{Kind: "session", Addressee: "session-claimant", Reason: "claimant", Place: 2, PersonWords: true, AtCommit: true},
	}
}
