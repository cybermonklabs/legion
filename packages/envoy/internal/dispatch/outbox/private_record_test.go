package outbox

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
)

const recordGrantMachine = "record-publisher"

func recordGrant() natsgrant.Permissions {
	return natsgrant.Dispatch(recordGrantMachine, natslayout.StoreAccountWords())
}

type privateRecordHub struct {
	server  *testnats.Granted
	admin   *natsgo.Conn
	seed    string
	key     string
	readers []testnats.GrantedUser
	readerA *natsgo.Conn
	readerB *natsgo.Conn
}

func recordServerGrant(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
	}
}

func newPrivateRecordHub(t *testing.T, writer natsgrant.Permissions) *privateRecordHub {
	t.Helper()
	seed, key := testnats.User(t)
	aSeed, aKey := testnats.User(t)
	bSeed, bKey := testnats.User(t)
	readers := []testnats.GrantedUser{
		{Public: aKey, Grant: recordServerGrant(natsgrant.Permissions{
			Publish:   []string{"record-reader.AA.control"},
			Subscribe: []string{"notifications.dispatch.>", "private.AA.notifications.>"},
		})},
		{Public: bKey, Grant: recordServerGrant(natsgrant.Permissions{
			Publish:   []string{"record-reader.BB.control"},
			Subscribe: []string{"private.BB.notifications.>"},
		})},
	}
	users := append(slices.Clone(readers), testnats.GrantedUser{Public: key, Grant: recordServerGrant(writer)})
	server := testnats.StartGranted(t, users...)
	if _, err := testnatsstream.Provision([]string{server.AdminURL}, testnatsstream.Settings{}); err != nil {
		t.Fatal(err)
	}
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	connect := func(seed string) *natsgo.Conn {
		t.Helper()
		conn, err := bus.Dial("record-reader", []string{server.URL()}, testnats.SeedOnly(seed))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
	return &privateRecordHub{
		server: server, admin: admin, seed: seed, key: key, readers: readers,
		readerA: connect(aSeed), readerB: connect(bSeed),
	}
}

func (h *privateRecordHub) publisher(t *testing.T) *bus.Client {
	t.Helper()
	client, err := bus.Connect(
		[]string{h.server.URL()},
		bus.WithName("dispatch-outbox"),
		bus.WithInboxPrefix(natsgrant.DispatchOutboxInbox(recordGrantMachine)),
		bus.WithEnvironment(testnats.SeedOnly(h.seed)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return client
}

func (h *privateRecordHub) regrant(t *testing.T, writer natsgrant.Permissions) {
	t.Helper()
	h.server.Regrant(t, append(slices.Clone(h.readers), testnats.GrantedUser{Public: h.key, Grant: recordServerGrant(writer)})...)
}

func newPrivateRecordScene(t *testing.T) *laneScene {
	t.Helper()
	return newLaneSceneForIssue(t, "TT-1")
}

func seedRecordProjects(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, visibility) values
		('AA', 'Public records', 'alice', 'public'), ('BB', 'Private records', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank) values
		('AA-1', 'AA', 1, 'Public records', '{"kind":"user","id":"alice"}', 'U'),
		('BB-1', 'BB', 1, 'Private records', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatal(err)
	}
}

func writeRecordPair(t *testing.T, database *store.Store, broker *events.Broker, project, issue string) {
	t.Helper()
	by := model.Actor{Kind: "session", ID: "legion-daemon:" + project}
	appendEvents(t, database, broker,
		model.Event{Type: model.PlanRecordedEventType, Actor: by, Payload: model.PlanRecordedEventPayload{
			PlanRecord: model.PlanRecord{ID: recordPlanID, Issue: issue, Generation: 1, Source: "default",
				Tasks: []model.PlanTask{{ID: "default", Steps: []string{"implementer", "tester"}}}},
			Changed: []string{"issue", "generation", "source", "tasks"},
		}},
		model.Event{Type: model.StepRecordedEventType, Actor: by, Payload: model.StepRecordedEventPayload{
			StepRecord: model.StepRecord{ID: recordStepID, Issue: issue, Task: "default", Step: 1, Kind: "step", Role: "tester"},
			Changed:    []string{"issue"},
		}},
	)
}

func privateRecordReceipts(t *testing.T, conn *natsgo.Conn, filters ...string) <-chan *natsgo.Msg {
	t.Helper()
	received := make(chan *natsgo.Msg, 32)
	for _, filter := range filters {
		if _, err := conn.ChanSubscribe(filter, received); err != nil {
			t.Fatal(err)
		}
	}
	flushSubscriber(t, conn)
	return received
}

func readPrivateRecordBarrier(t *testing.T, received <-chan *natsgo.Msg, barrier string) []*natsgo.Msg {
	t.Helper()
	ctx := testwait.Context(t)
	var messages []*natsgo.Msg
	for {
		select {
		case msg := <-received:
			if msg.Subject == barrier {
				return messages
			}
			messages = append(messages, msg)
		case <-ctx.Done():
			t.Fatalf("reader never received barrier %s: %v", barrier, ctx.Err())
		}
	}
}

func recordEnvelope(t *testing.T, data []byte) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatal(err)
	}
	return item
}

// TestPrivateRecordSubjectsRespectProjectGrants sends the plan and step records of a public and of a
// private project under the publisher's production grant, to a reader of each.
func TestPrivateRecordSubjectsRespectProjectGrants(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	hub := newPrivateRecordHub(t, recordGrant())
	public := privateRecordReceipts(t, hub.readerA, "notifications.dispatch.>", "private.AA.notifications.>")
	private := privateRecordReceipts(t, hub.readerB, "private.BB.notifications.>")
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	writeRecordPair(t, database, broker, "AA", "AA-1")
	writeRecordPair(t, database, broker, "BB", "BB-1")
	holding(t, Deps{Store: database, Publisher: hub.publisher(t), Broker: broker}).scan(ctx, unfenced{})

	const publicBarrier = "notifications.dispatch.project.AA.record_barrier"
	const privateBarrier = "private.BB.notifications.dispatch.project.BB.record_barrier"
	for _, subject := range []string{publicBarrier, privateBarrier} {
		if err := hub.admin.Publish(subject, []byte("barrier")); err != nil {
			t.Fatal(err)
		}
	}
	flushSubscriber(t, hub.admin)
	for _, reader := range []struct {
		project, issue, prefix string
		messages               []*natsgo.Msg
	}{
		{"AA", "AA-1", "", readPrivateRecordBarrier(t, public, publicBarrier)},
		{"BB", "BB-1", "private.BB.", readPrivateRecordBarrier(t, private, privateBarrier)},
	} {
		records := recordRowsOf(t, database, reader.issue)
		if len(records) != 2 {
			t.Fatalf("%s has %d record events, want a plan and a step", reader.issue, len(records))
		}
		want := map[string]int64{
			reader.prefix + contracts.DispatchIssueSubject(reader.project, reader.issue, report.TaskDependencyChangedEvent): records[0].id,
		}
		for _, record := range records {
			want[reader.prefix+contracts.DispatchRecordSubject(reader.project, reader.issue, record.typ)] = record.id
		}
		for _, message := range reader.messages {
			item := recordEnvelope(t, message.Data)
			if id, wanted := want[message.Subject]; !wanted || sourceEventID(t, item) != id || item.Topic != message.Subject {
				t.Fatalf("the reader of %s received event %s on %s, topic %s; still wanted %v", reader.project, item.SourceEventID, message.Subject, item.Topic, want)
			}
			if item.TraceID != item.EventID {
				t.Fatalf("the event on %s carries trace id %q, want its event id %q", message.Subject, item.TraceID, item.EventID)
			}
			delete(want, message.Subject)
			if reader.project == "AA" && strings.Contains(string(message.Data), "BB") {
				t.Fatalf("the reader of public subjects received the private project's name on %s: %s", message.Subject, message.Data)
			}
		}
		if len(want) != 0 {
			t.Fatalf("the reader of %s never received %v", reader.project, want)
		}
		for _, record := range records {
			if row := readEventRow(t, database, record.id); row.publishedAt == nil || row.attempts != 0 {
				t.Fatalf("record %d of %s was not delivered: %+v", record.id, reader.issue, row)
			}
		}
	}
	for _, message := range streamMessages(t, hub.admin) {
		if strings.HasPrefix(message.Subject, "notifications.") && strings.Contains(message.Subject, "BB") {
			t.Fatalf("the stream stores %s of the private project", message.Subject)
		}
	}
}

// TestPrivateRecordSubjectsJoinTheOwnersTopicFamily reads the key and the message identity of a
// private record's subject, and of names that only look like one.
func TestPrivateRecordSubjectsJoinTheOwnersTopicFamily(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded",
	} {
		if got := destinationKey(subject); got != ownerTopicKey {
			t.Errorf("destinationKey(%q) = %q, want the owner's topic family", subject, got)
		}
		if got, want := subjectnames.OldForm(subject), contracts.PublicForm(subject); got != want {
			t.Errorf("OldForm(%q) = %q, want %q, which names the stored message", subject, got, want)
		}
		if !recordedSetOf([]string{subject}).has(contracts.PublicForm(subject)) {
			t.Errorf("a record stored on %s does not count as sent on its public subject", subject)
		}
	}
	for _, subject := range []string{
		"private.AA.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.*.notifications.dispatch.record.BB.BB-1.plan.recorded",
		"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded.extra",
	} {
		if got := destinationKey(subject); got == ownerTopicKey {
			t.Errorf("%q is no private record's subject and entered the owner's topic family", subject)
		}
		if got := subjectnames.OldForm(subject); got != subject {
			t.Errorf("OldForm(%q) = %q, want the name itself, since it is no private record's subject", subject, got)
		}
	}
}
