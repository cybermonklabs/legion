package topology_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// createOnlyRow is a one-copy stream row with one declared pull durable, as a server of its own
// holds them.
func createOnlyRow() topology.Store {
	return topology.Store{
		Stream: &nats.StreamConfig{
			Name: "CREATE_ONLY", Subjects: []string{"create-only.>"}, Retention: nats.LimitsPolicy,
			Storage: nats.FileStorage, Replicas: 1, Discard: nats.DiscardOld, MaxAge: time.Hour,
			Duplicates: 2 * time.Minute, MaxBytes: 1 << 20,
		},
		Consumers: []topology.Consumer{{Config: nats.ConsumerConfig{
			Durable: "create-only-reader", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "create-only.>", AckWait: time.Minute,
		}}},
	}
}

// A store the hub lacks is made with exactly its row's configuration, its stream and its declared
// consumer, so Check then finds no difference.
func TestCreateOnlyMakesAMissingStoreExactlyAsDeclared(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	row := createOnlyRow()
	changes, differences, err := reconcile.CreateOnly(testwait.Context(t), conn, row)
	if err != nil || len(differences) != 0 || len(changes) != 2 {
		t.Fatalf("CreateOnly made %v and found %v (%v), want the stream and its consumer made", changes, differences, err)
	}
	if found, owed, err := reconcile.Check(testwait.Context(t), conn, []topology.Store{row}, reconcile.FixedNames); err != nil || len(found) != 0 || len(owed) != 0 {
		t.Fatalf("Check finds %v and owes %v (%v) after CreateOnly, want nothing", found, owed, err)
	}
}

// A stream and a consumer the hub holds at other settings than their rows are left as they are:
// CreateOnly returns each difference and sends no update.
func TestCreateOnlyReportsAHeldStoresDifferencesAndChangesNothing(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	row := createOnlyRow()
	held := row.Config()
	held.MaxBytes = 2 << 20
	if _, err := js.AddStream(&held, testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	consumer := row.Consumers[0].Config
	consumer.AckWait = 2 * time.Minute
	if _, err := js.AddConsumer(held.Name, &consumer, testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	updates, err := conn.SubscribeSync("$JS.API.*.UPDATE.>")
	if err != nil {
		t.Fatal(err)
	}
	creates, err := conn.SubscribeSync("$JS.API.CONSUMER.CREATE.>")
	if err != nil {
		t.Fatal(err)
	}
	changes, differences, err := reconcile.CreateOnly(testwait.Context(t), conn, row)
	if err != nil || len(changes) != 0 {
		t.Fatalf("CreateOnly made %v (%v), want nothing made", changes, err)
	}
	fields := map[string]bool{}
	for _, difference := range differences {
		fields[difference.Consumer+"/"+difference.Field] = true
	}
	if !fields["/max_bytes"] || !fields["create-only-reader/ack_wait"] || len(differences) != 2 {
		t.Fatalf("CreateOnly found %v, want the stream's max_bytes and the consumer's ack_wait", differences)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []*nats.Subscription{updates, creates} {
		if msg, err := sub.NextMsg(0); err == nil {
			t.Errorf("CreateOnly sent %s: %s", msg.Subject, msg.Data)
		}
	}
	info, err := js.StreamInfo(held.Name, testnats.MaxWait(t))
	if err != nil || info.Config.MaxBytes != 2<<20 {
		t.Fatalf("the stream holds %+v (%v) after CreateOnly, want its byte limit of %d", info, err, 2<<20)
	}
}
