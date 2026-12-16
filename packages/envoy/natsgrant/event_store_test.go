//go:build unix

package natsgrant_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// The event store makes its durable, updates it, binds it, pulls a message, acknowledges it, reads
// the stream's info and gets a stored message, through its own inbox; the server refuses it a
// create with a filter token, another durable, a consumer delete, the direct get, a message delete
// and any publish outside the JetStream API.
func TestTheEventStoreGrantMakesAndReadsItsDurableAlone(t *testing.T) {
	storeSeed, storePublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: storePublic, Grant: streamNamesServerGrant(natsgrant.EventStore())})
	admin := testnats.Connect(t, server.AdminURL)
	defer admin.Close()
	adminJS, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err = adminJS.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage, AllowDirect: true}); err != nil {
		t.Fatal(err)
	}
	if _, err = adminJS.Publish(ctx, "notifications.legion.example.state", []byte("stored")); err != nil {
		t.Fatal(err)
	}

	storeErrs := make(chan error, 16)
	store, err := testnats.AwaitConnectSeed(t, server.URL(), storeSeed, natsgo.CustomInboxPrefix(natsgrant.EventStoreInbox), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { storeErrs <- err }))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	storeJS, err := jetstream.New(store)
	if err != nil {
		t.Fatal(err)
	}
	durable := jetstream.ConsumerConfig{Durable: natsgrant.EventStoreDurable, AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: jetstream.DeliverAllPolicy}
	if _, err = storeJS.CreateOrUpdateConsumer(ctx, bus.Stream, durable); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	durable.AckWait = time.Minute
	consumer, err := storeJS.CreateOrUpdateConsumer(ctx, bus.Stream, durable)
	if err != nil {
		t.Fatalf("update the durable: %v", err)
	}
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var pulled int
	for m := range batch.Messages() {
		if err := m.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge: %v", err)
		}
		pulled++
	}
	if pulled != 1 || batch.Error() != nil {
		t.Fatalf("pulled %d messages (%v), want 1", pulled, batch.Error())
	}
	stream, err := storeJS.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if _, err = stream.Info(ctx, jetstream.WithDeletedDetails(true)); err != nil {
		t.Fatalf("stream info with deleted details: %v", err)
	}
	reply, err := store.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+bus.Stream, []byte(`{"seq":1,"next_by_subj":">"}`))
	if err != nil || !strings.Contains(string(reply.Data), `"seq":1`) {
		t.Fatalf("stored-message get: %v %s", err, replyData(reply))
	}

	for _, subject := range []string{
		"notifications.legion.example",
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + natsgrant.EventStoreDurable + ".notifications.>",
		"$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + natsgrant.EventStoreDurable,
		"$JS.API.CONSUMER.CREATE." + bus.Stream,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + ".other",
		"$JS.API.CONSUMER.INFO." + bus.Stream + ".other",
		"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".other",
		"$JS.ACK." + bus.Stream + ".other.1.1.1.1.1",
		"$JS.API.CONSUMER.DELETE." + bus.Stream + "." + natsgrant.EventStoreDurable,
		"$JS.API.DIRECT.GET." + bus.Stream,
		"$JS.API.STREAM.MSG.DELETE." + bus.Stream,
	} {
		if err = store.Publish(subject, []byte("test")); err != nil {
			t.Fatal(err)
		}
		refusal := testwait.Receive(t, "the server to refuse "+subject, storeErrs)
		if !errors.Is(refusal, natsgo.ErrPermissionViolation) || !strings.Contains(refusal.Error(), subject) {
			t.Fatalf("%s: got %v, want permission violation", subject, refusal)
		}
	}
}

func replyData(m *natsgo.Msg) string {
	if m == nil {
		return ""
	}
	return string(m.Data)
}
