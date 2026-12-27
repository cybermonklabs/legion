//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADroppedConsumerReadDoesNotHoldTheWaitForTheWholeReadWait(t *testing.T) {
	t.Parallel()
	relay, js, _ := consumerBehindRelay(t, "DROPPED", "dropped")
	relay.Arm(1)
	began := time.Now()
	info := AwaitConsumerCopies(t, js, "DROPPED", "dropped", 1)
	took := time.Since(began)
	if info == nil || info.Name != "dropped" || !settled(info.Cluster, 1) {
		t.Fatalf("AwaitConsumerCopies returned %+v, want the settled consumer dropped", info)
	}
	if sent := relay.Sent(); sent < 2 {
		t.Fatalf("the relay saw %d consumer reads, want the dropped one and at least one more", sent)
	}
	if took >= readWait/2 {
		t.Fatalf("AwaitConsumerCopies returned %s after its first read was dropped, want under %s: the unanswered read held the wait", took, readWait/2)
	}
}

func TestAConsumerReadAnsweredUnavailableDoesNotEndTheWait(t *testing.T) {
	t.Parallel()
	relay, js, uri := consumerBehindRelay(t, "UNAVAILABLE", "unavailable")
	misdirected := "envoy.test.readiness.unavailable"
	RespondOn(t, Connect(t, uri), misdirected, ConsumerReadUnavailable)
	relay.Misdirect(0, 1, misdirected)
	info := AwaitConsumerCopies(t, js, "UNAVAILABLE", "unavailable", 1)
	if info == nil || info.Name != "unavailable" || !settled(info.Cluster, 1) {
		t.Fatalf("AwaitConsumerCopies returned %+v after a read answered 10008, want the settled consumer unavailable", info)
	}
	if sent := relay.Sent(); sent < 2 {
		t.Fatalf("the relay saw %d consumer reads, want the one answered 10008 and at least one more", sent)
	}
}

func consumerBehindRelay(t *testing.T, stream, consumer string) (*UnansweredRelay, natsgo.JetStreamContext, string) {
	t.Helper()
	uri := StartCluster(t, 2).Servers[0].URL()
	direct, err := Connect(t, uri).JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := direct.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{stream}}); err != nil {
		t.Fatal(err)
	}
	if _, err := direct.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	AwaitConsumerCopies(t, direct, stream, consumer, 1)
	relay := StartUnansweredRelayOn(t, uri, "$JS.API.CONSUMER.INFO."+stream+"."+consumer)
	js, err := Connect(t, relay.URL()).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	return relay, js, uri
}

func TestMoveStreamLeaderStepsTheLeaderDownToTheChosenMember(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	cluster.CreateStream(t, natsgo.StreamConfig{Name: "MOVED", Subjects: []string{"moved"}, Replicas: 3})
	js := cluster.JetStream(t)
	from := cluster.Member(AwaitSettledStream(t, js, "MOVED").Cluster.Leader)
	to := (from + 1) % len(cluster.Servers)
	watch := Connect(t, cluster.URL())
	stepDowns, err := watch.SubscribeSync("$JS.API.STREAM.LEADER.STEPDOWN.MOVED")
	if err != nil {
		t.Fatal(err)
	}
	if err := watch.FlushWithContext(Context(t)); err != nil {
		t.Fatal(err)
	}
	cluster.MoveStreamLeader(t, "MOVED", to)
	if _, err := stepDowns.NextMsgWithContext(Context(t)); err != nil {
		t.Fatalf("MoveStreamLeader from %s to %s sent no step-down request: %v", cluster.Name(from), cluster.Name(to), err)
	}
	after, err := js.StreamInfo("MOVED")
	if err != nil || after.Cluster == nil || after.Cluster.Leader != cluster.Name(to) || !settled(after.Cluster, 3) {
		t.Fatalf("after MoveStreamLeader to %s the stream read %s (%v), want it led by %s with every copy current", cluster.Name(to), describeStream(after), err, cluster.Name(to))
	}
}

func TestAWaitWhoseReadsAreNeverAnsweredKeepsItsOpenReadsBounded(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		js := &unansweredReads{}
		wait := &readsGiveUp{TB: t, deadline: time.Now().Add(2 * time.Minute)}
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			AwaitStreamCopies(wait, js, "UNANSWERED", 3)
		}()
		<-ended
		if wait.failure == "" {
			t.Fatal("the wait whose reads were never answered did not give up")
		}
		const bound = 21
		most := js.most.Load()
		t.Logf("the wait held up to %d reads open at once, of a bound of %d", most, bound)
		if most < 2 || most > bound {
			t.Fatalf("the wait held up to %d reads open at once, want between 2 and %d: while a turn's read is open, an extra read starts every 500 ms, and each read stays open at most 10 s", most, bound)
		}
		if open := js.open.Load(); open != 0 {
			t.Fatalf("%d reads were still open when the wait gave up", open)
		}
	})
}

type unansweredReads struct {
	natsgo.JetStreamContext
	open, most atomic.Int32
}

func (js *unansweredReads) StreamInfo(_ string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	open := js.open.Add(1)
	defer js.open.Add(-1)
	for most := js.most.Load(); open > most && !js.most.CompareAndSwap(most, open); most = js.most.Load() {
	}
	for _, opt := range opts {
		if bound, ok := opt.(natsgo.ContextOpt); ok {
			<-bound.Done()
			return nil, bound.Err()
		}
	}
	return nil, errors.New("a stream read with no context to end it")
}

type readsGiveUp struct {
	testing.TB
	deadline time.Time
	failure  string
}

func (w *readsGiveUp) Deadline() (time.Time, bool) { return w.deadline, true }

func (w *readsGiveUp) Fatalf(format string, args ...any) {
	w.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
