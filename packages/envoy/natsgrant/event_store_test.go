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

func TestEventStoreGrantAllowsOnlyItsConsumerAndNoNotificationPublish(t *testing.T) {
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
	_, err = js.Publish("notifications.legion.example.state", []byte("stored"))
	if err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 8)
	client, err := testnats.AwaitConnectSeed(t, server.URL(), seed, natsgo.CustomInboxPrefix(natsgrant.EventStoreInbox), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	consumerJS, err := client.JetStream(natsgo.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = consumerJS.StreamInfo(bus.Stream); err != nil {
		t.Fatalf("stream info: %v", err)
	}
	raw, err := consumerJS.GetMsg(bus.Stream, 1)
	if err != nil || string(raw.Data) != "stored" {
		t.Fatalf("stored-message get: %v", err)
	}
	_, err = consumerJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: "event-store", AckPolicy: natsgo.AckExplicitPolicy, FilterSubjects: []string{"notifications.legion.*.state", "notifications.legion.*.worker", "notifications.legion.wake", "notifications.dispatch.>", "notifications.github.>"}})
	if err != nil {
		t.Fatalf("create consumer: %v", err)
	}
	if _, err = consumerJS.ConsumerInfo(bus.Stream, "event-store"); err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	sub, err := consumerJS.PullSubscribe("", "", natsgo.Bind(bus.Stream, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, natsgo.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if string(msgs[0].Data) != "stored" {
		t.Fatalf("wrong message: %q", msgs[0].Data)
	}
	if err = msgs[0].AckSync(); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	for _, subject := range []string{
		"notifications.legion.example",
		"$JS.API.CONSUMER.CREATE." + bus.Stream + ".other",
		"$JS.API.CONSUMER.INFO." + bus.Stream + ".other",
		"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".other",
		"$JS.ACK." + bus.Stream + ".other.1.1.1.1.1",
		"$JS.API.DIRECT.GET." + bus.Stream,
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
