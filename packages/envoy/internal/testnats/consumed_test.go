package testnats_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestNewestMatchedIsTheNewestMessageOnTheDurablesOwnSubjects(t *testing.T) {
	t.Parallel()
	for _, storage := range []natsgo.StorageType{natsgo.MemoryStorage, natsgo.FileStorage} {
		t.Run(storage.String(), func(t *testing.T) {
			t.Parallel()
			newestMatchedOn(t, storage)
		})
	}
}

func newestMatchedOn(t *testing.T, storage natsgo.StorageType) {
	_, url := testnats.Start(t)
	conn, err := natsgo.Connect(url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "S", Subjects: []string{"a.>", "b.>", "c.>"}, Storage: storage}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	durables := map[string]*natsgo.ConsumerConfig{
		"one-filter":   {Durable: "one-filter", FilterSubject: "a.>", AckPolicy: natsgo.AckExplicitPolicy},
		"two-filters":  {Durable: "two-filters", FilterSubjects: []string{"a.>", "b.>"}, AckPolicy: natsgo.AckExplicitPolicy},
		"every-filter": {Durable: "every-filter", AckPolicy: natsgo.AckExplicitPolicy},
	}
	for name, config := range durables {
		if _, err := js.AddConsumer("S", config); err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
	}
	for name, want := range map[string]uint64{"one-filter": 0, "two-filters": 0} {
		if got, err := testnats.NewestMatched(js, "S", name); err != nil || got != want {
			t.Errorf("NewestMatched of %s on an empty stream = %d, %v; want %d", name, got, err, want)
		}
	}
	for _, subject := range []string{"a.1", "b.1", "a.2", "b.2", "c.1"} {
		if _, err := js.Publish(subject, []byte(subject)); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}
	for name, want := range map[string]uint64{"one-filter": 3, "two-filters": 4} {
		if got, err := testnats.NewestMatched(js, "S", name); err != nil || got != want {
			t.Errorf("NewestMatched of %s = %d, %v; want %d, the newest of a.1, b.1, a.2, b.2, c.1 it filters for", name, got, err, want)
		}
	}
	if err := js.DeleteMsg("S", 4); err != nil {
		t.Fatalf("remove b.2: %v", err)
	}
	for name, want := range map[string]uint64{"one-filter": 3, "two-filters": 3} {
		if got, err := testnats.NewestMatched(js, "S", name); err != nil || got != want {
			t.Errorf("NewestMatched of %s after b.2 is removed = %d, %v; want %d, the newest message the stream still holds that it filters for", name, got, err, want)
		}
	}
	if got, err := testnats.NewestMatched(js, "S", "every-filter"); err == nil {
		t.Errorf("NewestMatched of a durable with no filter = %d, nil; want a refusal, since nats-server reads the newest message on every subject at the stream's last sequence", got)
	}
}
