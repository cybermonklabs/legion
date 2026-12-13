package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

const advancesBob = "ses_advances_bob"
const advancesAlice = "ses_advances_alice"

// advancesOtherSubject is a PUBB issue under PUBA-6. Its events name PUBA-6 and PRIV-1 alone.
const advancesOtherSubject = "PUBB-3"

// advancesBusWorld records parent states as real issue events, which the past-time walk reads.
func advancesBusWorld(t *testing.T, database *store.Store, mixed bool) {
	t.Helper()
	busIssueWorld(t, database, false)
	withholdExec(t, database,
		`insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
		 ('PUBA-6', 'PUBA', 6, 'Visible parent', 'PRIV-1', '{"kind":"user","id":"alice"}', 'X'),
		 ('PUBA-5', 'PUBA', 5, 'Visible child', 'PUBA-6', '{"kind":"user","id":"alice"}', 'Y')`,
	)
	for _, row := range []struct{ key, parent string }{{"PRIV-1", ""}, {"PUBA-6", "PRIV-1"}, {"PUBA-5", "PUBA-6"}, {"PUBA-2", "PRIV-1"}} {
		var parent *string
		if row.parent != "" {
			parent = new(row.parent)
		}
		appendEvent(t, database, events.NewBroker(), model.Event{IssueKey: new(row.key), Type: "issue.created", Actor: withholdAlice,
			Payload: map[string]any{"key": row.key, "parent": parent}})
	}
	advanceBusPriority(t, database, "PRIV-1", "record-goal", true)
	if mixed {
		advanceBusPriority(t, database, "PUBA-6", "visible-goal", true)
	}
	withholdExec(t, database,
		`update events set published_at = now()`,
		`update projects set visibility = 'private' where key = 'PRIV'`,
	)
	recordTokenList(t, database, advancesBob, "PUBA")
	recordTokenList(t, database, advancesAlice, "PUBA", "PRIV")
}

func advanceBusPriority(t *testing.T, database *store.Store, key, id string, create bool) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var at time.Time
	if err := tx.QueryRow(t.Context(), `select now()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if create {
		if err := prioritystore.Create(t.Context(), tx, id, prioritystore.Attributes{Title: id}, withholdAlice, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := prioritystore.Advance(t.Context(), tx, key, id, withholdAlice, at); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func advancesBusEvent(t *testing.T, database *store.Store, key, route, title string, ids ...string) model.Event {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update issues set route = $2 where key = $1`, key, route); err != nil {
		t.Fatal(err)
	}
	ancestors := []string{"PRIV-1"}
	if key == "PUBA-5" || key == advancesOtherSubject {
		ancestors = []string{"PUBA-6", "PRIV-1"}
	}
	entries := make([]model.IssueAdvance, 0, len(ids))
	for _, id := range ids {
		entries = append(entries, model.IssueAdvance{ID: id, Inherited: true})
	}
	return appendEvent(t, database, events.NewBroker(), model.Event{IssueKey: new(key), Type: "issue.updated", Actor: withholdAlice,
		Payload: map[string]any{"key": key, "title": title, "parent": ancestors[0], "ancestors": ancestors, "advances": entries}})
}

func requireBusAdvances(t *testing.T, payload []byte, ids []string, shared bool) {
	t.Helper()
	var fields struct {
		Advances []model.IssueAdvance `json:"advances"`
		Withheld []string             `json:"withheld"`
	}
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	want := make([]model.IssueAdvance, 0, len(ids))
	for _, id := range ids {
		want = append(want, model.IssueAdvance{ID: id, Inherited: true})
	}
	if !slices.Equal(fields.Advances, want) {
		t.Errorf("advances = %v, want %v: %s", fields.Advances, want, payload)
	}
	if slices.Contains(fields.Withheld, "advances") != shared {
		t.Errorf("withheld = %v, want advances marker %t: %s", fields.Withheld, shared, payload)
	}
}

func requireBusSessionAdvances(t *testing.T, payload []byte, ids []string) {
	t.Helper()
	requireBusAdvances(t, payload, ids, false)
	var members map[string]json.RawMessage
	if err := json.Unmarshal(payload, &members); err != nil {
		t.Fatal(err)
	}
	if _, held := members["withheld"]; held {
		t.Errorf("the session copy has withheld: %s", payload)
	}
}

func checkAdvanceBusCopies(t *testing.T, publisher *recordingPublisher, event model.Event, reader string, ids []string, shortened bool) {
	t.Helper()
	for _, arm := range []struct {
		keep   func(string) bool
		shared bool
		want   int
	}{{onTheSubjectOf(reader), false, 1}, {onTheTopic, shortened, 2}} {
		copies := carried(t, publisher, event, arm.keep)
		if len(copies) != arm.want {
			t.Fatalf("event %d has %d copies, want %d", event.ID, len(copies), arm.want)
		}
		for _, copy := range copies {
			requireBusAdvances(t, copy, ids, arm.shared)
		}
	}
}

func TestBusAdvancesStopAtAHiddenIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	advancesBusWorld(t, database, false)
	for _, reader := range []string{advancesBob, advancesAlice} {
		event := advancesBusEvent(t, database, "PUBA-2", "session:"+reader, "Alice retitles the child", "record-goal")
		publisher := &recordingPublisher{}
		scanOnce(t, Deps{Store: database, Publisher: publisher})
		own := carried(t, publisher, event, onTheSubjectOf(reader))
		if len(own) != 1 {
			t.Fatalf("the session got %d copies, want one", len(own))
		}
		var ids []string
		if reader == advancesAlice {
			ids = []string{"record-goal"}
		}
		requireBusSessionAdvances(t, own[0], ids)
		topic := carried(t, publisher, event, onTheTopic)
		if len(topic) != 2 {
			t.Fatalf("the topic got %d copies, want both issue subjects", len(topic))
		}
		for _, copy := range topic {
			requireBusAdvances(t, copy, nil, true)
		}
	}
}

func TestBusAdvancesKeepTheVisibleSource(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	advancesBusWorld(t, database, true)
	for _, reader := range []string{advancesBob, advancesAlice} {
		event := advancesBusEvent(t, database, "PUBA-5", "session:"+reader, "Alice retitles the grandchild", "record-goal", "visible-goal")
		publisher := &recordingPublisher{}
		scanOnce(t, Deps{Store: database, Publisher: publisher})
		own := carried(t, publisher, event, onTheSubjectOf(reader))
		if len(own) != 1 {
			t.Fatalf("the session got %d copies, want one", len(own))
		}
		ids := []string{"visible-goal"}
		if reader == advancesAlice {
			ids = []string{"record-goal", "visible-goal"}
		}
		requireBusSessionAdvances(t, own[0], ids)
		topic := carried(t, publisher, event, onTheTopic)
		if len(topic) != 2 {
			t.Fatalf("the topic got %d copies, want both issue subjects", len(topic))
		}
		for _, copy := range topic {
			requireBusAdvances(t, copy, []string{"visible-goal"}, true)
		}
	}
}

// A session's walk starts at the subject it was admitted to, though no issue the event names shares
// the subject's project. Its sight list holds only the projects of named issues, PUBA and PRIV.
// The stored entries are not in byte order, so the kept entries must keep the stored order.
func TestBusAdvancesClimbFromASubjectInAProjectNoReferenceShares(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	advancesBusWorld(t, database, true)
	withholdExec(t, database, `insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
		 ('`+advancesOtherSubject+`', 'PUBB', 3, 'Child in another project', 'PUBA-6', '{"kind":"user","id":"alice"}', 'Z')`)
	appendEvent(t, database, events.NewBroker(), model.Event{IssueKey: new(advancesOtherSubject), Type: "issue.created", Actor: withholdAlice,
		Payload: map[string]any{"key": advancesOtherSubject, "parent": "PUBA-6"}})
	advanceBusPriority(t, database, "PUBA-6", "another-visible-goal", true)
	withholdExec(t, database, `update events set published_at = now() where published_at is null`)
	recordTokenList(t, database, advancesBob, "PUBA", "PUBB")
	recordTokenList(t, database, advancesAlice, "PUBA", "PUBB", "PRIV")
	visible := []string{"visible-goal", "another-visible-goal"}
	for _, reader := range []string{advancesBob, advancesAlice} {
		event := advancesBusEvent(t, database, advancesOtherSubject, "session:"+reader, "Alice retitles the other project's child",
			"visible-goal", "record-goal", "another-visible-goal")
		publisher := &recordingPublisher{}
		scanOnce(t, Deps{Store: database, Publisher: publisher})
		own := carried(t, publisher, event, onTheSubjectOf(reader))
		if len(own) != 1 {
			t.Fatalf("the session got %d copies, want one", len(own))
		}
		ids := visible
		if reader == advancesAlice {
			ids = []string{"visible-goal", "record-goal", "another-visible-goal"}
		}
		requireBusSessionAdvances(t, own[0], ids)
		topic := carried(t, publisher, event, onTheTopic)
		if len(topic) != 2 {
			t.Fatalf("the topic got %d copies, want both issue subjects", len(topic))
		}
		for _, copy := range topic {
			requireBusAdvances(t, copy, visible, true)
		}
	}
}

// holdAdvancePublisher sends each copy through holdAdvanceWindow.
type holdAdvancePublisher struct {
	Publisher
	event int64
}

func (p holdAdvancePublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return holdAdvanceWindow{Sender: p.Publisher.WindowUntil(deadline), event: p.event}
}

// holdAdvanceWindow refuses each copy of event before the stream stores it. The outbox must record its back-off.
type holdAdvanceWindow struct {
	bus.Sender
	event int64
}

func (w holdAdvanceWindow) PublishAsync(item contracts.Envelope) <-chan error {
	if item.SourceEventID != fmt.Sprint(w.event) {
		return w.Sender.PublishAsync(item)
	}
	return answered(fmt.Errorf("the copy stays unsent: %w", bus.ErrNotAcknowledged))
}

// The role keeps the T1 copy whole while every project is public, so the copy holds record-goal.
// PRIV then turns private and PUBA-6 takes record-goal before the copy's hour ends.
// The expiry pass keeps the copy again with only the entries reached at T1.
func TestAnExpiredKeptBusCopyUsesTheEventTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRoleRig(t)
	advancesBusWorld(t, rig.database, true)
	const role = "advances-expired"
	withholdExec(t, rig.database, `update projects set visibility = 'public' where key = 'PRIV'`)
	first := advancesBusEvent(t, rig.database, "PUBA-5", "role:"+role, "T1 kept whole", "record-goal", "visible-goal")
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	kept, ok := readEnvelopeEvent(envelopeOf(t, lane[0]))
	if !ok || kept.ID != first.ID {
		t.Fatal("the role kept the wrong event")
	}
	requireBusAdvances(t, kept.Payload, []string{"record-goal", "visible-goal"}, false)
	withholdExec(t, rig.database, `update projects set visibility = 'private' where key = 'PRIV'`)
	advanceBusPriority(t, rig.database, "PUBA-6", "record-goal", false)
	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})
	if rows := expiryRows(t, rig.database, first.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("the outbox recorded %+v, want the expiry settled with the copy kept again", rows)
	}
	lane = keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the copy kept again", role, len(lane))
	}
	again, ok := readEnvelopeEvent(envelopeOf(t, lane[1]))
	if !ok || again.ID != first.ID {
		t.Fatal("the expiry pass kept the wrong event")
	}
	requireBusAdvances(t, again.Payload, []string{"visible-goal"}, true)
}

func TestDelayedBusAdvancesUseTheEventTime(t *testing.T) {
	t.Parallel()
	t.Run("retry_after_backoff", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		advancesBusWorld(t, rig.database, true)
		first := advancesBusEvent(t, rig.database, "PUBA-5", "session:"+advancesBob, "T1", "record-goal", "visible-goal")
		scanOnce(t, rig.publisherOn(holdAdvancePublisher{Publisher: rig.client, event: first.ID}))
		if published, backedOff := eventOutcome(t, rig.database, first.ID); published || !backedOff {
			t.Fatalf("the unsent event is published %t, backed off %t, want false and true", published, backedOff)
		}
		for _, subject := range []string{
			contracts.LegacyAgentSubject(advancesBob),
			"notifications.dispatch.issue.PUBA-5.issue.updated",
			"notifications.dispatch.issue.PUBA.PUBA-5.issue.updated",
		} {
			if got := len(storedOn(t, rig.client, subject)); got != 0 {
				t.Fatalf("%s stored %d copies before the source changed", subject, got)
			}
		}
		advanceBusPriority(t, rig.database, "PUBA-6", "record-goal", false)
		dueNow(t, rig.database, first.ID)
		scanOnce(t, rig.deps())
		for _, arm := range []struct {
			subject string
			shared  bool
		}{
			{contracts.LegacyAgentSubject(advancesBob), false},
			{"notifications.dispatch.issue.PUBA-5.issue.updated", true},
			{"notifications.dispatch.issue.PUBA.PUBA-5.issue.updated", true},
		} {
			copies := storedOn(t, rig.client, arm.subject)
			if len(copies) != 1 {
				t.Fatalf("%s has %d copies, want one", arm.subject, len(copies))
			}
			event, ok := readEnvelopeEvent(envelopeOf(t, copies[0]))
			if !ok || event.ID != first.ID {
				t.Fatal("the delayed copy has the wrong event")
			}
			requireBusAdvances(t, event.Payload, []string{"visible-goal"}, arm.shared)
		}
		later := advancesBusEvent(t, rig.database, "PUBA-5", "session:"+advancesBob, "T2", "record-goal", "visible-goal")
		publisher := &recordingPublisher{}
		scanOnce(t, rig.publisherOn(publisher))
		checkAdvanceBusCopies(t, publisher, later, advancesBob, []string{"record-goal", "visible-goal"}, false)
	})
	t.Run("held_fallback_and_role_handover", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		advancesBusWorld(t, rig.database, true)
		const role = "advances-held"
		first := advancesBusEvent(t, rig.database, "PUBA-5", "role:"+role, "T1 held", "record-goal", "visible-goal")
		// Fallback rows retain the same stored issue event while their comment attempts finish.
		comment := seedComment(t, rig.database, "PUBA-5", withholdAlice, "A held copy", nil)
		for _, reader := range []string{advancesBob, advancesAlice} {
			seedDelivery(t, rig.database, comment, "session:"+reader, reader, "failed")
			if _, err := rig.database.Pool.Exec(t.Context(), `insert into comment_fallback_copies
			 (comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)`, comment, contracts.LegacyAgentSubject(reader), first.ID, reader); err != nil {
				t.Fatal(err)
			}
		}
		advanceBusPriority(t, rig.database, "PUBA-6", "record-goal", false)
		recv := rig.receiver(t, advancesAlice)
		claimed := make(chan error, 1)
		publisherUnderKeep := claimedUnderTheKeep(rig.client, func() {
			claimed <- rig.claimUnder(role, advancesAlice, session.SessionEntry{SelfSubscribed: true})
		})
		scanOnce(t, rig.publisherOn(publisherUnderKeep))
		if err := testwait.Receive(t, "the holder's claim", claimed); err != nil {
			t.Fatal(err)
		}
		kept := keptCopies(t, rig.client, role)
		if len(kept) != 1 {
			t.Fatalf("the role holds %d copies, want one", len(kept))
		}
		copied, ok := readEnvelopeEvent(kept[0])
		if !ok || copied.ID != first.ID {
			t.Fatal("the role kept the wrong event")
		}
		requireBusAdvances(t, copied.Payload, []string{"visible-goal"}, true)
		publisher := &recordingPublisher{}
		holding(t, rig.publisherOn(publisher)).publishFallbackCopies(t.Context(), unfenced{})
		for _, reader := range []string{advancesBob, advancesAlice} {
			copies := carried(t, publisher, first, onTheSubjectOf(reader))
			if len(copies) != 1 {
				t.Fatalf("%s has %d fallback copies, want one", reader, len(copies))
			}
			ids := []string{"visible-goal"}
			if reader == advancesAlice {
				ids = []string{"record-goal", "visible-goal"}
			}
			requireBusSessionAdvances(t, copies[0], ids)
		}
		handed := handedNow(t, recv, "the held event at its handover")
		copied, ok = readEnvelopeEvent(handed)
		if !ok || copied.ID != first.ID {
			t.Fatal("the handover sent the wrong event")
		}
		requireBusAdvances(t, copied.Payload, []string{"visible-goal"}, true)
	})
}
