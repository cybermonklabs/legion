package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The Legion daemon's attestation write that sets an attestation's fact appends one
// attestation.recorded, a record as step.recorded is (INFRA-979 plan row 75): a row no issue owns,
// at seq 0, which goes out once, on its record subject alone,
// notifications.dispatch.record.<PROJECT>.<KEY>.attestation.recorded, though the issue has a
// route, quiet and notifying nobody. The event it carries states the issue as issue_key and
// project and carries the attestation as the route wrote it, with a summary naming the attesting
// step, the attested task and the verdict; Envelope rebuilds the message from the event as the
// event store's route does. The publisher records what it is handed, so no bus is started.
func TestAnAttestationRecordGoesOutQuietOnItsRecordSubjectAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:tester"
	seedIssue(t, database, recordIssueKey, &route)
	recordWrite(t, answerRoute(t, database, broker), "/api/v1/issues/"+recordIssueKey+"/attestations/1/a/c/1", map[string]any{
		"step": recordStepID, "entry": 1, "attempt": 1, "source_head": strings.Repeat("a", 40),
		"read_head": strings.Repeat("c", 40), "verdict": "pass",
	})
	recorded := recordRowsOf(t, database, recordIssueKey)
	if len(recorded) != 1 || recorded[0].typ != "attestation.recorded" || recorded[0].issue != nil || recorded[0].seq != 0 {
		t.Fatalf("the attestation write appended %+v, want one attestation.recorded no issue owns at seq 0", recorded)
	}

	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	subject := contracts.DispatchRecordSubject("TT", recordIssueKey, "attestation.recorded")
	items := publisher.all()
	if len(items) != 1 || items[0].Topic != subject {
		topics := make([]string, 0, len(items))
		for _, item := range items {
			topics = append(topics, item.Topic)
		}
		t.Fatalf("the outbox published on %v, want %s alone", topics, subject)
	}
	published := readEventRow(t, database, recorded[0].id)
	if published.publishedAt == nil || !slices.Equal(published.destinations, []string{subject}) {
		t.Fatalf("the record has published_at %v and published_destinations %v, want it published to %s alone",
			published.publishedAt, published.destinations, subject)
	}
	envelope := items[0]
	var event struct {
		IssueKey *string        `json:"issue_key"`
		Project  string         `json:"project"`
		Seq      int            `json:"seq"`
		Type     string         `json:"type"`
		Notify   bool           `json:"notify"`
		Quiet    bool           `json:"quiet"`
		Payload  map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		t.Fatalf("decode the event: %v", err)
	}
	if event.IssueKey == nil || *event.IssueKey != recordIssueKey || event.Project != "TT" || event.Seq != 0 ||
		event.Type != "attestation.recorded" || event.Notify || !event.Quiet {
		t.Fatalf("the event is %+v, want a quiet attestation.recorded of %s in project TT at seq 0 that notifies nobody", event, recordIssueKey)
	}
	if event.Payload["issue"] != recordIssueKey || event.Payload["task"] != "a" || event.Payload["attester"] != "c" ||
		event.Payload["step"] != recordStepID || event.Payload["verdict"] != "pass" || event.Payload["read_head"] != strings.Repeat("c", 40) {
		t.Fatalf("the event carries %v, want the attestation c gave on a at its step", event.Payload)
	}
	// The row keeps the mark that held it from an earlier build's outbox; the bus never carries it.
	if _, held := event.Payload["pending"]; held {
		t.Fatalf("the event on the bus carries pending: %v", event.Payload)
	}
	if stored := storedPending(t, database, recorded[0].id); stored != "true" {
		t.Fatalf("the stored record's pending is %q, want true", stored)
	}
	if summary := recordIssueKey + " attestation recorded: c step 1 on a: pass"; envelope.PayloadSummary != summary {
		t.Fatalf("the summary is %q, want %q", envelope.PayloadSummary, summary)
	}
	var carried model.Event
	if err := json.Unmarshal([]byte(envelope.Payload), &carried); err != nil {
		t.Fatalf("decode the event as a model.Event: %v", err)
	}
	rebuilt, subjects, err := Envelope(carried, "")
	if err != nil || !reflect.DeepEqual(rebuilt, envelope) || !slices.Equal(subjects, []string{subject}) {
		t.Fatalf("Envelope of the event answers %+v (%v) on %v, want the envelope published on %s alone", rebuilt, err, subjects, subject)
	}
}

// storedPending is the pending of the stored payload of event id, "" for none.
func storedPending(t *testing.T, database *store.Store, id int64) string {
	t.Helper()
	var pending *string
	if err := database.Pool.QueryRow(context.Background(), `select payload ->> 'pending' from events where id = $1`, id).Scan(&pending); err != nil {
		t.Fatalf("read the pending of event %d: %v", id, err)
	}
	if pending == nil {
		return ""
	}
	return *pending
}

// A pod of the build before this one serves beside it while a release rolls, and after a
// rollback, and its outbox knows only step.recorded and plan.recorded: an ownerless row of any
// other type it reads, it settles with no destination, so a record of a kind it does not know
// would never reach the bus or the event store. An attestation the route writes is held: that
// outbox, run here with the build before's lists (model.RecordEventTypes without
// attestation.recorded, and no held types, so the read is the train's: fresh, retried and owner
// parts, none of which takes a pending row), leaves the row unpublished and untried, and sends
// nothing; this build's outbox then sends it once, and a second scan sends nothing more. The
// control is Review11983's reproduction on #11983: the record as 0788ac58 wrote it, with no
// pending, is taken by that outbox and settled published with no destination, and this build's
// outbox then sends nothing.
//
// It swaps the package-level lists, so it runs alone, before the parallel tests of the package.
func TestABuildThatDoesNotKnowAHeldRecordLeavesItForOneThatDoes(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, recordIssueKey, nil)
	handler := answerRoute(t, database, broker)
	attest := func(attester string) int64 {
		t.Helper()
		before := len(recordRowsOf(t, database, recordIssueKey))
		recordWrite(t, handler, "/api/v1/issues/"+recordIssueKey+"/attestations/1/a/"+attester+"/1", map[string]any{
			"step": recordStepID, "entry": 1, "attempt": 1, "source_head": strings.Repeat("a", 40),
			"read_head": strings.Repeat("c", 40), "verdict": "pass",
		})
		rows := recordRowsOf(t, database, recordIssueKey)
		if len(rows) != before+1 {
			t.Fatalf("the attestation of %s appended %d records, want 1", attester, len(rows)-before)
		}
		return rows[len(rows)-1].id
	}
	types, held := model.RecordEventTypes, model.HeldRecordEventTypes
	t.Cleanup(func() { model.RecordEventTypes, model.HeldRecordEventTypes = types, held })
	scan := func(publisher *recordingPublisher, before bool) {
		t.Helper()
		model.RecordEventTypes, model.HeldRecordEventTypes = types, held
		if before {
			model.RecordEventTypes = []string{model.StepRecordedEventType, model.PlanRecordedEventType}
			model.HeldRecordEventTypes = nil
		}
		holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
		model.RecordEventTypes, model.HeldRecordEventTypes = types, held
	}
	subject := contracts.DispatchRecordSubject("TT", recordIssueKey, "attestation.recorded")

	// The control: the record as 0788ac58 wrote it, unheld.
	unheld := attest("b")
	if _, err := database.Pool.Exec(ctx, `update events set payload = payload - 'pending' where id = $1`, unheld); err != nil {
		t.Fatalf("write the record as 0788ac58 wrote it: %v", err)
	}
	old := &recordingPublisher{}
	scan(old, true)
	if row := readEventRow(t, database, unheld); row.publishedAt == nil || len(row.destinations) != 0 || len(old.all()) != 0 {
		t.Fatalf("control: the build before settled the unheld record with published_at %v and destinations %v, sending %d, want it settled with no destination and nothing sent",
			row.publishedAt, row.destinations, len(old.all()))
	}
	lost := &recordingPublisher{}
	scan(lost, false)
	if len(lost.all()) != 0 {
		t.Fatalf("control: this build sent %d messages after the build before settled the unheld record, want none: the record is lost", len(lost.all()))
	}

	// The held record, as this build writes it.
	id := attest("c")
	if stored := storedPending(t, database, id); stored != "true" {
		t.Fatalf("the record is stored with pending %q, want true", stored)
	}
	old = &recordingPublisher{}
	scan(old, true)
	if row := readEventRow(t, database, id); row.publishedAt != nil || len(row.destinations) != 0 || row.attempts != 0 || row.nextAttempt != nil || len(old.all()) != 0 {
		t.Fatalf("the build before touched the held record: published_at %v, destinations %v, %d attempts, next attempt %v, %d sent; want it left as written",
			row.publishedAt, row.destinations, row.attempts, row.nextAttempt, len(old.all()))
	}
	current := &recordingPublisher{}
	scan(current, false)
	items := current.all()
	if len(items) != 1 || items[0].Topic != subject {
		t.Fatalf("this build sent %d messages after the build before left the held record, want 1 on %s: %+v", len(items), subject, items)
	}
	if row := readEventRow(t, database, id); row.publishedAt == nil || !slices.Equal(row.destinations, []string{subject}) {
		t.Fatalf("the held record has published_at %v and destinations %v, want it published to %s", row.publishedAt, row.destinations, subject)
	}
	scan(current, false)
	if len(current.all()) != 1 {
		t.Fatalf("a second scan sent %d messages in all, want the one", len(current.all()))
	}
}
