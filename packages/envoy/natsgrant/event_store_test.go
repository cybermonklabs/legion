//go:build unix

package natsgrant_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// The event store's writer reads the stream's info and its stored messages through its own inbox,
// and the server refuses it every consumer request, every acknowledgement, the direct get and any
// publish outside them.
func TestEventStoreGrantReadsTheStreamAndHoldsNoConsumer(t *testing.T) {
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(natsgrant.EventStore())})
	admin := testnats.Connect(t, server.AdminURL)
	defer admin.Close()
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage, AllowDirect: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish("notifications.legion.example.state", []byte("stored")); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 16)
	client, err := testnats.AwaitConnectSeed(t, server.URL(), seed, natsgo.CustomInboxPrefix(natsgrant.EventStoreInbox), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	writerJS, err := client.JetStream(natsgo.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writerJS.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{DeletedDetails: true}); err != nil {
		t.Fatalf("stream info: %v", err)
	}
	raw, err := writerJS.GetMsg(bus.Stream, 1)
	if err != nil || string(raw.Data) != "stored" {
		t.Fatalf("stored-message get: %v", err)
	}
	for _, subject := range []string{
		"notifications.legion.example",
		"$JS.API.CONSUMER.CREATE." + bus.Stream + ".event-store",
		"$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + ".event-store",
		"$JS.API.CONSUMER.CREATE." + bus.Stream,
		"$JS.API.CONSUMER.INFO." + bus.Stream + ".event-store",
		"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".event-store",
		"$JS.ACK." + bus.Stream + ".event-store.1.1.1.1.1",
		"$JS.API.DIRECT.GET." + bus.Stream,
		"$JS.API.STREAM.MSG.DELETE." + bus.Stream,
	} {
		if err = client.Publish(subject, []byte("test")); err != nil {
			t.Fatal(err)
		}
		refusal := testwait.Receive(t, "the server to refuse "+subject, errs)
		if !errors.Is(refusal, natsgo.ErrPermissionViolation) || !strings.Contains(refusal.Error(), subject) {
			t.Fatalf("%s: got %v, want permission violation", subject, refusal)
		}
	}
}
