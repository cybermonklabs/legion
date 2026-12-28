package testnats_test

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "S", Subjects: []string{"a.>", "b.>", "c.>"}, Storage: storage}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	durables := map[string]*natsgo.ConsumerConfig{
		"one-filter":    {Durable: "one-filter", FilterSubject: "a.>", AckPolicy: natsgo.AckExplicitPolicy},
		"two-filters":   {Durable: "two-filters", FilterSubjects: []string{"a.>", "b.>"}, AckPolicy: natsgo.AckExplicitPolicy},
		"last-subject":  {Durable: "last-subject", FilterSubject: "c.>", AckPolicy: natsgo.AckExplicitPolicy},
		"no-filter":     {Durable: "no-filter", AckPolicy: natsgo.AckExplicitPolicy},
		"full-wildcard": {Durable: "full-wildcard", FilterSubject: ">", AckPolicy: natsgo.AckExplicitPolicy},
	}
	for name, config := range durables {
		if _, err := js.AddConsumer("S", config); err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
	}
	requireNewest := func(when string, wants map[string]uint64) {
		t.Helper()
		for name, want := range wants {
			if got, err := testnats.NewestMatched(js, "S", name); err != nil || got != want {
				t.Errorf("%s, NewestMatched of %s = %d, %v; want %d, the newest message the stream holds that it filters for", when, name, got, err, want)
			}
		}
	}
	requireNewest("on an empty stream", map[string]uint64{"one-filter": 0, "two-filters": 0, "last-subject": 0})
	for _, subject := range []string{"a.1", "b.1", "a.2", "b.2", "c.1"} {
		if _, err := js.Publish(subject, []byte(subject)); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}
	requireNewest("after a.1, b.1, a.2, b.2 and c.1", map[string]uint64{"one-filter": 3, "two-filters": 4, "last-subject": 5})
	if err := js.DeleteMsg("S", 4); err != nil {
		t.Fatalf("remove b.2: %v", err)
	}
	requireNewest("after b.2 is removed", map[string]uint64{"one-filter": 3, "two-filters": 3, "last-subject": 5})
	if err := js.DeleteMsg("S", 5); err != nil {
		t.Fatalf("remove c.1: %v", err)
	}
	info, err := js.StreamInfo("S")
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if info.State.LastSeq != 5 {
		t.Fatalf("after c.1 is removed the stream's last sequence is %d, want 5, the removed message's", info.State.LastSeq)
	}
	requireNewest("after c.1, the stream's last message, is removed", map[string]uint64{"one-filter": 3, "two-filters": 3, "last-subject": 0})
	for _, name := range []string{"no-filter", "full-wildcard"} {
		if got, err := testnats.NewestMatched(js, "S", name); err == nil {
			t.Errorf("NewestMatched of %s = %d, nil; want a refusal, since nats-server reads the newest message on every subject at the stream's last sequence", name, got)
		}
	}
}

// The first read of the durable fails, and the durable's messages are acknowledged only after a
// later read has found them unacknowledged: AwaitConsumed reads again and returns after the acks.
// The acks start at the second read that succeeds, which is the wait's first ack check when
// NewestMatched's reads succeed.
func TestAwaitConsumedReadsAgainAfterAFailedReadUntilEveryMessageIsAcknowledged(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "S", Subjects: []string{"a.>"}, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	if _, err := js.AddConsumer("S", &natsgo.ConsumerConfig{Durable: "d", FilterSubject: "a.>", AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("make the durable: %v", err)
	}
	for _, subject := range []string{"a.1", "a.2"} {
		if _, err := js.Publish(subject, []byte(subject)); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}
	acked := make(chan error, 1)
	reads := &firstReadFails{JetStreamContext: js, t: t, fetched: acked, read: make(chan struct{})}
	sub, err := js.PullSubscribe("a.>", "d", natsgo.Bind("S", "d"))
	if err != nil {
		t.Fatalf("bind to the durable: %v", err)
	}
	fetch := testwait.Context(t)
	go func() {
		select {
		case <-reads.read:
			acked <- fetchAndAck(sub, natsgo.Context(fetch), 2)
		case <-fetch.Done():
		}
	}()
	testnats.AwaitConsumed(t, reads, "S", "d", "the durable to acknowledge a.1 and a.2")
	if !reads.failed {
		t.Fatal("the wait never read the durable through the reader whose first read fails")
	}
	if last := reads.last; last == nil || last.AckFloor.Stream != 2 || last.NumAckPending != 0 {
		t.Errorf("the read the wait ended on is %+v, want the durable acknowledged through 2 with none unacknowledged", last)
	}
	if !reads.fetchEnded {
		if err := testwait.Receive(t, "the fetch and acks of a.1 and a.2 to end", acked); err != nil {
			t.Error(err)
		}
	}
}

func fetchAndAck(sub *natsgo.Subscription, ctx natsgo.ContextOpt, n int) error {
	for taken := 0; taken < n; {
		messages, err := sub.Fetch(n-taken, ctx)
		if err != nil {
			return fmt.Errorf("fetch and acknowledge %d messages: fetched %d: %w", n, taken, err)
		}
		for _, message := range messages {
			if err := message.AckSync(ctx); err != nil {
				return fmt.Errorf("fetch and acknowledge %d messages: acknowledge %s: %w", n, message.Subject, err)
			}
		}
		taken += len(messages)
	}
	return nil
}

// A durable that filters for every subject fails the wait at once with NewestMatched's refusal,
// not with the wait's give-up after reading the refusal again and again. A read of the durable
// after the one NewestMatched refuses fails the test at once.
func TestAwaitConsumedFailsAtOnceOnADurableThatFiltersForEverySubject(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "S", Subjects: []string{"a.>"}, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	if _, err := js.AddConsumer("S", &natsgo.ConsumerConfig{Durable: "every", FilterSubject: ">", AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("make the durable: %v", err)
	}
	const what = "the durable that filters for every subject to acknowledge"
	failed := make(chan string, 1)
	recorder := fatalRecorder{TB: t, failed: failed}
	reads := &answeredOnce{JetStreamContext: js, t: recorder}
	done := make(chan struct{})
	go func() {
		defer close(done)
		testnats.AwaitConsumed(recorder, reads, "S", "every", what)
	}()
	testwait.Receive(t, "the wait on the durable that filters for every subject to end", done)
	select {
	case message := <-failed:
		if !strings.HasPrefix(message, what+": ") || !strings.Contains(message, "nats-server reads at the stream's last sequence") {
			t.Errorf("the wait failed with %q, want the refusal of a durable that filters for every subject", message)
		}
	default:
		t.Error("the wait on a durable that filters for every subject returned without failing")
	}
}

type fatalRecorder struct {
	testing.TB
	failed chan<- string
}

func (r fatalRecorder) Fatalf(format string, args ...any) {
	r.failed <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}

type answeredOnce struct {
	natsgo.JetStreamContext
	t        testing.TB
	answered bool
}

func (r *answeredOnce) ConsumerInfo(stream, durable string, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
	if r.answered {
		r.t.Fatalf("the wait read %s on %s again after a read that answered, which NewestMatched refuses", durable, stream)
	}
	info, err := r.JetStreamContext.ConsumerInfo(stream, durable, opts...)
	r.answered = err == nil
	return info, err
}

type firstReadFails struct {
	natsgo.JetStreamContext
	t          testing.TB
	fetched    <-chan error
	fetchEnded bool
	failed     bool
	succeeded  int
	read       chan struct{}
	last       *natsgo.ConsumerInfo
}

func (r *firstReadFails) ConsumerInfo(stream, durable string, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
	if !r.fetchEnded {
		select {
		case err := <-r.fetched:
			r.fetchEnded = true
			if err != nil {
				r.t.Fatal(err)
			}
		default:
		}
	}
	if !r.failed {
		r.failed = true
		return nil, errors.New("the first read of the durable fails")
	}
	info, err := r.JetStreamContext.ConsumerInfo(stream, durable, opts...)
	if err == nil {
		r.last = info
		if r.succeeded++; r.succeeded == 2 {
			close(r.read)
		}
	}
	return info, err
}
