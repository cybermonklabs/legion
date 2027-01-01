//go:build natslive

package logread

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const againInbox = "_AGAIN"

func newRepeatRig(t testing.TB, options ...nats.Option) (liveRig, bus.DefiniteDial) {
	t.Helper()
	_, url := testnats.Start(t)
	return rigOn(t, testnats.Connect(t, url)), bus.DialWith(url, append([]nats.Option{nats.CustomInboxPrefix(againInbox)}, options...)...)
}

type lostAfterTheAnswer struct {
	mu    sync.Mutex
	conns []*losingConn
}

func (d *lostAfterTheAnswer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d *lostAfterTheAnswer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	losing := &losingConn{Conn: conn}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.conns = append(d.conns, losing)
	return losing, nil
}

func (d *lostAfterTheAnswer) lost() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.ContainsFunc(d.conns, func(conn *losingConn) bool { return conn.lost.Load() })
}

type losingConn struct {
	net.Conn
	line []byte
	left int
	lost atomic.Bool
}

func (c *losingConn) Read(p []byte) (int, error) {
	if c.lost.Load() {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(p)
	for i, b := range p[:n] {
		if c.left > 0 {
			c.left--
			if c.left == 0 {
				c.lost.Store(true)
				return i + 1, nil
			}
			continue
		}
		c.line = append(c.line, b)
		if b != '\n' {
			continue
		}
		fields := strings.Fields(string(c.line))
		c.line = c.line[:0]
		if len(fields) < 4 || (fields[0] != "MSG" && fields[0] != "HMSG") || !strings.HasPrefix(fields[1], againInbox+".") {
			continue
		}
		size, convErr := strconv.Atoi(fields[len(fields)-1])
		if convErr != nil {
			continue
		}
		c.left = size + len("\r\n")
	}
	return n, err
}

func fromAgain(req *nats.Msg) bool { return strings.HasPrefix(req.Reply, againInbox+".") }

func answerNobody(conn *nats.Conn, target string, req *nats.Msg) {
	_ = conn.PublishRequest(target, conn.NewInbox(), req.Data)
}

func consumersOf(t testing.TB, rig liveRig) []string {
	t.Helper()
	names := rig.stream.ConsumerNames(testwait.Context(t))
	var all []string
	for name := range names.Name() {
		all = append(all, name)
	}
	if err := names.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(all)
	return all
}

// TestLiveACreateAnsweredOnlyOnAConnectionOfItsOwnOpensTheReaderOnThatConsumer loses the answer to each
// create of a reader's consumer on the reader's connection, though the server makes the consumer, and
// passes the answer to the create's repeat on a connection of its own. Open returns a reader that reads
// message 1 on that consumer, the only one that the stream holds, after one create on the reader's
// connection. It catches an Open that fails where only the repeat was answered, or that takes the
// consumer by another create on the reader's connection.
func TestLiveACreateAnsweredOnlyOnAConnectionOfItsOwnOpensTheReaderOnThatConsumer(t *testing.T) {
	t.Parallel()
	rig, dial := newRepeatRig(t)
	rig.publish(t, 1)
	var lost atomic.Int32
	var again atomic.Int32
	conn := rig.conn
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		switch {
		case !strings.HasPrefix(target, apiCreate):
			return false
		case fromAgain(req):
			again.Add(1)
			return false
		default:
			lost.Add(1)
			answerNobody(conn, target, req)
			return true
		}
	})
	r, err := Open(testwait.Context(t), rig.js, "LOG", 1, WithDial(dial))
	if err != nil {
		t.Fatalf("Open after a create that only its repeat on a connection of its own answered: %v, want a reader", err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	if again.Load() != 1 || lost.Load() != 1 {
		t.Fatalf("the create went out %d times on a connection of its own and %d times on the reader's, want once on each", again.Load(), lost.Load())
	}
	if names := consumersOf(t, rig); !slices.Equal(names, []string{r.consumer}) {
		t.Fatalf("the stream holds consumers %v, want the reader's %s alone", names, r.consumer)
	}
	if got, err := r.Next(testwait.Context(t)); err != nil || got.Seq != 1 {
		t.Fatalf("the reader's first message: %d, %v, want message 1", got.Seq, err)
	}
}

// TestLiveARefusedLookupOfAConsumerThatOnlyARepeatConfirmedEndsOpen loses the answer to a reader's
// create of its consumer on the reader's connection, passes the answer to the create's repeat on a
// connection of its own, and loses the answer to the lookup of that consumer (CONSUMER.INFO) on the
// reader's connection, while the grant refuses that lookup on a connection of its own. Open fails with
// that refusal, and the stream holds no consumer once it returns. It catches a lookup that does not go
// out again where the reader's connection leaves it unanswered, so that Open ends with a missing answer
// where the grant refuses the lookup.
func TestLiveARefusedLookupOfAConsumerThatOnlyARepeatConfirmedEndsOpen(t *testing.T) {
	t.Parallel()
	const apiInfo = "$JS.API.CONSUMER.INFO."
	seed, user := testnats.User(t)
	url := testnats.StartNkeyDenied(t, user, "standin.API.CONSUMER.INFO.>")
	rig := rigOn(t, testnats.Connect(t, url))
	dial := bus.DialWith(url, testnats.SeedOption(t, seed), nats.CustomInboxPrefix(againInbox))
	var lookups atomic.Int32
	conn := rig.conn
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		switch {
		case fromAgain(req):
			return false
		case strings.HasPrefix(target, apiCreate):
			answerNobody(conn, target, req)
			return true
		case strings.HasPrefix(target, apiInfo):
			lookups.Add(1)
			return true
		}
		return false
	})
	if _, err := Open(testwait.Context(t), rig.js, "LOG", 1, WithDial(dial)); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("Open whose lookup of its consumer the grant refuses: %v, want that refusal", err)
	}
	if lookups.Load() == 0 {
		t.Fatal("the reader sent no lookup on its connection, so the test proves nothing")
	}
	if names := consumersOf(t, rig); len(names) != 0 {
		t.Fatalf("the stream holds consumers %v after an Open whose lookup was refused, want none", names)
	}
}

// TestLiveACloseEndsARequestOfNextThatTheReadersConnectionLeavesUnanswered ends a reader's pull and never
// answers the create of its next consumer on the reader's connection, under a JetStream client's timeout
// of 10s. Close, called while that create waits, returns within a second, and Next ends with ErrClosed.
// It catches a request of Next, the create or the lookup of a consumer among them, that ends with Next's
// caller alone: Next holds the reader's lock, so Close would wait out the whole of the client's timeout.
func TestLiveACloseEndsARequestOfNextThatTheReadersConnectionLeavesUnanswered(t *testing.T) {
	t.Parallel()
	rig, dial := newRepeatRig(t)
	rig.publish(t, 1)
	var armed, ended atomic.Bool
	created := make(chan struct{}, 1)
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		switch {
		case !armed.Load() || fromAgain(req):
			return false
		case strings.HasPrefix(target, apiPull) && ended.CompareAndSwap(false, true):
			endPull(req, "409", "Leadership Change")
			return true
		case strings.HasPrefix(target, apiCreate):
			select {
			case created <- struct{}{}:
			default:
			}
			return true
		}
		return false
	})
	js, err := jetstream.NewWithAPIPrefix(rig.conn, "standin.API", jetstream.WithDefaultTimeout(goesOnWithin))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(testwait.Context(t), js, "LOG", 1, WithDial(dial))
	if err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	answered := make(chan error, 1)
	go func() {
		_, err := r.Next(testwait.Context(t))
		answered <- err
	}()
	testwait.Receive(t, "the create of the reader's next consumer", created)
	began := time.Now()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	if err := testwait.Receive(t, "the end of Next", answered); !errors.Is(err, ErrClosed) || took > time.Second {
		t.Fatalf("Close took %s and Next ended with %v, want within 1s and ErrClosed", took.Round(time.Millisecond), err)
	}
}

// TestLiveARefusedReadUnderAShortDeadlineEndsWithItsRefusal leaves a read of the log's state unanswered on
// the reader's connection, under a caller deadline of 2s and a JetStream client's timeout of 10s, and the
// server refuses the read on a connection of its own. The read ends with that refusal. It catches a reader
// whose first send takes all of a caller deadline shorter than the client's timeout, so that no time is
// left for the second.
func TestLiveARefusedReadUnderAShortDeadlineEndsWithItsRefusal(t *testing.T) {
	t.Parallel()
	const apiInfo = "$JS.API.STREAM.INFO."
	seed, user := testnats.User(t)
	url := testnats.StartNkeyDenied(t, user, "standin.API.STREAM.INFO.>")
	rig := rigOn(t, testnats.Connect(t, url))
	dial := bus.DialWith(url, testnats.SeedOption(t, seed), nats.CustomInboxPrefix(againInbox))
	var armed atomic.Bool
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		return armed.Load() && strings.HasPrefix(target, apiInfo) && !fromAgain(req)
	})
	js, err := jetstream.NewWithAPIPrefix(rig.conn, "standin.API", jetstream.WithDefaultTimeout(goesOnWithin))
	if err != nil {
		t.Fatal(err)
	}
	r := openReader(t, liveRig{js: js, conn: rig.conn, stream: rig.stream}, 1, WithDial(dial))
	armed.Store(true)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
	defer cancel()
	if _, err := r.Info(ctx); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("the read under a deadline of 2s: %v, want the refusal of its repeat", err)
	}
}

// TestLiveACreateWhoseRepeatIsUnansweredTooKeepsItsName ends a reader's pull, and then loses the answers
// to the create of its next consumer and to that create's repeat on a connection of its own, though the
// server makes the consumer. The reader sends the create again under the same name, gets that consumer
// and reads message 1; the stream holds that consumer alone. It catches a reader that names each create
// anew, and so leaves a consumer behind for each lost answer.
func TestLiveACreateWhoseRepeatIsUnansweredTooKeepsItsName(t *testing.T) {
	t.Parallel()
	rig, dial := newRepeatRig(t)
	rig.publish(t, 1)
	var armed, ended atomic.Bool
	var lost, lostAgain atomic.Int32
	var mu sync.Mutex
	var named []string
	conn := rig.conn
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		switch {
		case !armed.Load():
			return false
		case strings.HasPrefix(target, apiPull) && ended.CompareAndSwap(false, true):
			endPull(req, "409", "Leadership Change")
			return true
		case !strings.HasPrefix(target, apiCreate):
			return false
		}
		mu.Lock()
		named = append(named, strings.TrimPrefix(target, apiCreate+"LOG."))
		mu.Unlock()
		if lost.Add(1) > 2 {
			return false
		}
		if fromAgain(req) {
			lostAgain.Add(1)
		}
		answerNobody(conn, target, req)
		return true
	})
	r := openReader(t, rig, 1, WithDial(dial))
	first := r.consumer
	armed.Store(true)
	if got := nextUnderALongDeadline(t, r); got.err != nil || got.seq != 1 {
		t.Fatalf("the message after two lost answers to a create: %+v", got)
	}
	testwait.Until(t, "the deletion of the reader's first consumer", func() ([]string, bool) {
		names := consumersOf(t, rig)
		return names, !slices.Contains(names, first)
	})
	if names := consumersOf(t, rig); !slices.Equal(names, []string{r.consumer}) {
		t.Fatalf("the stream holds consumers %v after two lost answers to a create, want the reader's %s alone", names, r.consumer)
	}
	mu.Lock()
	defer mu.Unlock()
	if lostAgain.Load() != 1 || len(named) < 3 || slices.ContainsFunc(named, func(name string) bool { return name != r.consumer }) {
		t.Fatalf("the creates after the pull's end named %v, %d of the lost on a connection of their own, want three or more of the reader's %s alone, one lost there", named, lostAgain.Load(), r.consumer)
	}
}

// TestLiveAnOpenThatFailsAfterACreateDeletesItsConsumer loses the answers to a reader's create of its
// consumer and to the create's repeat on a connection of its own, though the server makes the consumer.
// Open fails, and the stream holds no consumer once it returns. It catches an Open that leaves behind the
// consumer that its create made.
func TestLiveAnOpenThatFailsAfterACreateDeletesItsConsumer(t *testing.T) {
	t.Parallel()
	rig, dial := newRepeatRig(t)
	var sent atomic.Int32
	conn := rig.conn
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		if !strings.HasPrefix(target, apiCreate) {
			return false
		}
		sent.Add(1)
		answerNobody(conn, target, req)
		return true
	})
	if _, err := Open(testwait.Context(t), rig.js, "LOG", 1, WithDial(dial)); !unanswered.Is(err) {
		t.Fatalf("Open whose create nobody answered: %v, want a missing answer", err)
	}
	if sent.Load() == 0 {
		t.Fatal("the reader sent no create, so the test proves nothing")
	}
	if names := consumersOf(t, rig); len(names) != 0 {
		t.Fatalf("the stream holds consumers %v after an Open that failed, want none", names)
	}
}

// TestLiveAnOpenWhoseCallerEndsDuringItsCreateSendsTheDeleteWithoutWaiting has the server make a
// reader's consumer, loses the create's answer and ends Open's context as it does, and loses the answer
// to each delete. Open returns within a second of that end, and the stream soon holds no consumer. It
// catches an Open whose cleanup waits out the whole of the JetStream client's timeout for the delete's
// answer after its caller ended.
func TestLiveAnOpenWhoseCallerEndsDuringItsCreateSendsTheDeleteWithoutWaiting(t *testing.T) {
	t.Parallel()
	rig := newOneServerRig(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var ended atomic.Int64
	var deletes atomic.Int32
	conn := rig.conn
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		switch {
		case strings.HasPrefix(target, apiCreate):
			if _, err := conn.RequestWithContext(testwait.Context(t), target, req.Data); err != nil {
				t.Error(err)
			}
			ended.Store(time.Now().UnixNano())
			cancel()
			return true
		case strings.HasPrefix(target, apiDelete):
			deletes.Add(1)
			answerNobody(conn, target, req)
			return true
		}
		return false
	})
	js, err := jetstream.NewWithAPIPrefix(conn, "standin.API", jetstream.WithDefaultTimeout(goesOnWithin))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, js, "LOG", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Open whose caller ended during its create: %v, want context.Canceled", err)
	}
	if took := time.Since(time.Unix(0, ended.Load())); ended.Load() == 0 || took > time.Second {
		t.Fatalf("Open returned %s after its caller ended, want within 1s", took.Round(time.Millisecond))
	}
	testwait.Eventually(t, "the stream to hold no consumer after the delete that Open sent", func() bool {
		return deletes.Load() > 0 && len(consumersOf(t, rig)) == 0
	})
}

// TestLiveAnOpenWhoseCallerEndsDuringItsCreateSendsTheDeleteBeforeItReturns has the server make a reader's
// consumer, loses the create's answer and ends Open's context as it does, and closes the reader's
// connection as soon as Open returns. The stream soon holds no consumer. It catches an Open that returns
// before its delete is on the connection, or that sends the delete under its caller's context, which the
// JetStream client drops unsent.
func TestLiveAnOpenWhoseCallerEndsDuringItsCreateSendsTheDeleteBeforeItReturns(t *testing.T) {
	t.Parallel()
	rig := newOneServerRig(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var deletes atomic.Int32
	forwarder := rig.conn
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		switch {
		case strings.HasPrefix(target, apiCreate):
			if _, err := forwarder.RequestWithContext(testwait.Context(t), target, req.Data); err != nil {
				t.Error(err)
			}
			cancel()
			return true
		case strings.HasPrefix(target, apiDelete):
			deletes.Add(1)
		}
		return false
	})
	conn := testnats.Connect(t, forwarder.ConnectedUrl())
	js, err := jetstream.NewWithAPIPrefix(conn, "standin.API", jetstream.WithDefaultTimeout(goesOnWithin))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, js, "LOG", 1)
	conn.Close()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Open whose caller ended during its create: %v, want context.Canceled", err)
	}
	testwait.WithinPolling(t, goesOnWithin, 50*time.Millisecond, "the stream to hold no consumer after the delete that Open sent", func() bool {
		return deletes.Load() > 0 && len(consumersOf(t, rig)) == 0
	})
}

// TestLiveACloseOnAConnectionOfOldStyleRequestsGetsItsDeletesAnswer closes a reader whose connection sends
// requests of the old style (nats.UseOldRequestStyle), whose user may subscribe to _INBOX.* alone of the
// inbox, the form of those requests' replies. Close gets the delete's answer, and the stream holds no
// consumer. It catches a delete whose reply subject has the form of a new style request's reply, whose
// subscription that grant refuses, so that Close waits out the JetStream client's timeout and fails
// after the server deleted the consumer.
func TestLiveACloseOnAConnectionOfOldStyleRequestsGetsItsDeletesAnswer(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { allow: ["_INBOX.*"] } }`})
	rig := rigOn(t, testnats.Connect(t, url, testnats.SeedOption(t, seed), nats.UseOldRequestStyle()))
	js, err := jetstream.New(rig.conn, jetstream.WithDefaultTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	r := openReader(t, liveRig{js: js, conn: rig.conn, stream: rig.stream}, 1)
	if names := consumersOf(t, rig); len(names) != 1 {
		t.Fatalf("the stream holds consumers %v after Open, want one, so the test proves nothing", names)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v, want the delete's answer", err)
	}
	if names := consumersOf(t, rig); len(names) != 0 {
		t.Fatalf("the stream holds consumers %v after Close, want none", names)
	}
}

// TestLiveAnOpenWhoseCreateRepeatFailsDeletesTheConsumerItsCreateMade loses the answer to a reader's
// create of its consumer, which the server makes all the same, and has the create's repeat on a
// connection of its own refused by the server or answered with a JetStream error, as a limit that the
// server lowered gives. Open fails with that outcome, and the stream holds no consumer once it returns.
// It catches a reader that forgets the name of its consumer once a create of it fails, though the
// failure says nothing about the earlier send, and so leaves that consumer behind.
func TestLiveAnOpenWhoseCreateRepeatFailsDeletesTheConsumerItsCreateMade(t *testing.T) {
	t.Parallel()
	const limitLowered = `{"type":"io.nats.jetstream.api.v1.consumer_create_response","error":{"code":400,"err_code":10125,"description":"consumer max request batch exceeds server limit of 1"}}`
	for _, c := range []struct {
		name   string
		open   func(t *testing.T) (liveRig, bus.DefiniteDial)
		repeat func(conn *nats.Conn, req *nats.Msg) bool
		failed func(err error) bool
	}{
		{
			name: "refused",
			open: func(t *testing.T) (liveRig, bus.DefiniteDial) {
				seed, user := testnats.User(t)
				url := testnats.StartNkeyDenied(t, user, "standin.API.CONSUMER.CREATE.>")
				return rigOn(t, testnats.Connect(t, url)), bus.DialWith(url, testnats.SeedOption(t, seed), nats.CustomInboxPrefix(againInbox))
			},
			repeat: func(*nats.Conn, *nats.Msg) bool { return false },
			failed: func(err error) bool { return errors.Is(err, bus.ErrPublishDenied) },
		},
		{
			name: "answered with a JetStream error",
			open: func(t *testing.T) (liveRig, bus.DefiniteDial) { return newRepeatRig(t) },
			repeat: func(conn *nats.Conn, req *nats.Msg) bool {
				_ = conn.Publish(req.Reply, []byte(limitLowered))
				return true
			},
			failed: func(err error) bool {
				var answer jetstream.JetStreamError
				return errors.As(err, &answer) && answer.APIError() != nil && answer.APIError().ErrorCode == 10125
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig, dial := c.open(t)
			rig.publish(t, 1)
			var sent atomic.Int32
			conn := rig.conn
			rig.takeRequests(t, func(target string, req *nats.Msg) bool {
				switch {
				case !strings.HasPrefix(target, apiCreate):
					return false
				case fromAgain(req):
					return c.repeat(conn, req)
				}
				sent.Add(1)
				answerNobody(conn, target, req)
				return true
			})
			if _, err := Open(testwait.Context(t), rig.js, "LOG", 1, WithDial(dial)); !c.failed(err) {
				t.Fatalf("Open whose create's repeat failed: %v, want the repeat's outcome", err)
			}
			if sent.Load() == 0 {
				t.Fatal("the reader sent no create, so the test proves nothing")
			}
			if names := consumersOf(t, rig); len(names) != 0 {
				t.Fatalf("the stream holds consumers %v after an Open whose create's repeat failed, want none", names)
			}
		})
	}
}

// TestLiveAProbeEndsWithTheReadersClose starts a probe of a reader's consumer whose connection of its own
// never opens, and closes the reader. The probe ends with the close, not at the end of its own wait. It
// catches a probe that waits on its caller's context alone: Next holds the reader's lock while it
// probes, so Close would wait out the whole of the probe's wait.
func TestLiveAProbeEndsWithTheReadersClose(t *testing.T) {
	t.Parallel()
	rig, _ := newRepeatRig(t)
	js, err := jetstream.New(rig.conn, jetstream.WithDefaultTimeout(goesOnWithin))
	if err != nil {
		t.Fatal(err)
	}
	dialing := make(chan struct{}, 1)
	dial := func(ctx context.Context, _ nats.Option) (*nats.Conn, error) {
		select {
		case dialing <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r, err := Open(testwait.Context(t), js, "LOG", 1, WithDial(dial))
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- r.probe(context.Background()) }()
	testwait.Receive(t, "the probe to dial its connection of its own", dialing)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(goesOnWithin / 2):
		t.Fatalf("the probe went on for %s after the reader closed", goesOnWithin/2)
	}
}

// TestLiveAProbeTakesNoMessage probes a reader's consumer that holds a message to deliver. The probe
// ends within a second, and the consumer has delivered nothing. It catches a probe that pulls a message:
// the message comes under its own subject, which is no answer to the probe, so the probe waits out the
// whole of its wait, and the consumer has given the message away.
func TestLiveAProbeTakesNoMessage(t *testing.T) {
	t.Parallel()
	rig, dial := newRepeatRig(t)
	rig.publish(t, 1)
	js, err := jetstream.New(rig.conn, jetstream.WithDefaultTimeout(goesOnWithin))
	if err != nil {
		t.Fatal(err)
	}
	r := openReader(t, liveRig{js: js, conn: rig.conn, stream: rig.stream}, 1, WithDial(dial))
	began := time.Now()
	if err := r.probe(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	consumer, err := rig.stream.Consumer(testwait.Context(t), r.consumer)
	if err != nil {
		t.Fatal(err)
	}
	info, err := consumer.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if took > time.Second || info.Delivered.Consumer != 0 || info.NumPending != 1 {
		t.Fatalf("the probe ended after %s, and the consumer delivered %d messages and holds %d, want an end within 1s, none delivered and 1 held", took.Round(time.Millisecond), info.Delivered.Consumer, info.NumPending)
	}
}

func TestLiveAProbeOfAProvisionedDurableTakesNoMessage(t *testing.T) {
	t.Parallel()
	rig, dial := newRepeatRig(t)
	rig.publish(t, 2)
	name := provision(t, rig, 0)
	js, err := jetstream.New(rig.conn, jetstream.WithDefaultTimeout(goesOnWithin))
	if err != nil {
		t.Fatal(err)
	}
	r := openDurable(t, liveRig{js: js, conn: rig.conn, stream: rig.stream}, name, 1, WithDial(dial))
	consumer, err := rig.stream.Consumer(testwait.Context(t), name)
	if err != nil {
		t.Fatal(err)
	}
	before, err := consumer.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if before.Config.MaxRequestBatch != 0 || before.NumPending == 0 {
		t.Fatalf("the provisioned durable limits a request to %d messages and holds %d, want no limit and a message to take", before.Config.MaxRequestBatch, before.NumPending)
	}
	if err := r.probe(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	after, err := consumer.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if after.Delivered.Consumer != before.Delivered.Consumer || after.NumPending != before.NumPending {
		t.Fatalf("after the probe the durable delivered %d messages and holds %d, want %d delivered and %d held", after.Delivered.Consumer, after.NumPending, before.Delivered.Consumer, before.NumPending)
	}
}

// TestLiveAStreamNotFoundAnswersTheRepeatOfARequest deletes the log, leaves a reader's request without an
// answer on the reader's connection, a read of the log's state or of a message or the create of its next
// consumer, and passes the request's repeat on a connection of its own to the server, which answers that
// the stream is not found. The read, or the reading, ends with jetstream.ErrStreamNotFound, also where
// the connection of its own is cut right after that answer, so that nothing after it comes in. It
// catches a reader that drops a JetStream answer that its repeat got, and asks again for as long as the
// server gives it.
func TestLiveAStreamNotFoundAnswersTheRepeatOfARequest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		request string
		read    func(context.Context, *Reader) error
	}{
		{"$JS.API.STREAM.INFO.", func(ctx context.Context, r *Reader) error { _, err := r.Info(ctx); return err }},
		{apiGet, func(ctx context.Context, r *Reader) error { _, err := r.Get(ctx, 1); return err }},
		{apiCreate, func(ctx context.Context, r *Reader) error { _, err := r.Next(ctx); return err }},
	} {
		for _, lost := range []bool{false, true} {
			name := strings.Trim(strings.TrimPrefix(c.request, "$JS.API."), ".")
			var options []nats.Option
			var losing *lostAfterTheAnswer
			if lost {
				name += "/the connection of its own lost after the answer"
				losing = &lostAfterTheAnswer{}
				options = append(options, nats.SetCustomDialer(losing))
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig, dial := newRepeatRig(t, options...)
				rig.publish(t, 1)
				server := rig.js
				var armed atomic.Bool
				var repeated atomic.Int32
				rig.takeRequests(t, func(target string, req *nats.Msg) bool {
					switch {
					case !armed.Load() || !strings.HasPrefix(target, c.request):
						return false
					case fromAgain(req):
						repeated.Add(1)
						return false
					}
					return true
				})
				r, err := Open(testwait.Context(t), rig.js, "LOG", 1, WithDial(dial))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = r.Close() })
				if err := server.DeleteStream(testwait.Context(t), "LOG"); err != nil {
					t.Fatal(err)
				}
				armed.Store(true)
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				t.Cleanup(cancel)
				ended := make(chan error, 1)
				go func() { ended <- c.read(ctx, r) }()
				select {
				case err := <-ended:
					if !errors.Is(err, jetstream.ErrStreamNotFound) || repeated.Load() == 0 {
						t.Fatalf("the request whose repeat the server answered that the stream is not found ended with %v after %d repeats, want %v", err, repeated.Load(), jetstream.ErrStreamNotFound)
					}
					if losing != nil && !losing.lost() {
						t.Fatalf("no connection of its own was cut right after the answer to a repeat; the read ended with %v", err)
					}
				case <-time.After(goesOnWithin):
					t.Fatalf("the reading goes on for %s after the server answered a repeat that the stream is not found", goesOnWithin)
				}
			})
		}
	}
}

// TestLiveAReadGetsItsAnswerOnAConnectionOfItsOwnWhileTheReadersConnectionLockIsHeld holds nats.go's
// lock of the reader's connection, as nats.go holds it through a reconnect's dial and handshake, and
// reads the log's state under a deadline of 2s. The read's first send ends at half of that, and the read
// gets its answer on a connection of its own while the lock is still held. It catches a reader whose
// first send waits for that lock past its limit, so that Next, and a Close that ends Next, wait for it.
func TestLiveAReadGetsItsAnswerOnAConnectionOfItsOwnWhileTheReadersConnectionLockIsHeld(t *testing.T) {
	t.Parallel()
	rig, dial := newRepeatRig(t)
	r := openReader(t, rig, 1, WithDial(dial))
	release := (&testnats.HandshakeHold{}).HoldWriteLockUnfrozen(t, rig.conn)
	ctx, stop := context.WithTimeout(testwait.Context(t), 2*time.Second)
	defer stop()
	type read struct {
		info Info
		err  error
	}
	done := make(chan read, 1)
	go func() {
		info, err := r.Info(ctx)
		done <- read{info, err}
	}()
	got, ended := testwait.Within(done, 3*time.Second)
	testnats.RequireLockHeld(t, rig.conn)
	release()
	if !ended || got.err != nil || got.info.LogID != "log-identity" {
		t.Fatalf("the read under a deadline of 2s with the connection lock held ended %v within 3s, with %+v, %v; want the log's state", ended, got.info, got.err)
	}
}

// TestLiveACreateGoesNoSecondTimeToAServerThatReadsNoAction loses the answer to the create of a
// reader's consumer on the reader's connection, under the reader's own API prefix, where the connection
// of the create's repeat reports a server of 2.9.25. Such a server reads no action, so a second copy of
// the create could update the consumer. Open must send no create on a connection of its own, and fail
// with the create's loss. It catches a reader whose repeat of its create goes through a check that reads
// the create only from a subject under $JS.API., and it requires that each connection of the reader's own
// opened and reported 2.9.25, so a repeat whose dial failed does not pass it.
func TestLiveACreateGoesNoSecondTimeToAServerThatReadsNoAction(t *testing.T) {
	t.Parallel()
	rig, dialOld := newRepeatRig(t, nats.SetCustomDialer(oldServerDialer{}))
	rig.publish(t, 1)
	var lost, again atomic.Int32
	var versions struct {
		sync.Mutex
		seen []string
	}
	dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := dialOld(ctx, settings)
		if err == nil {
			versions.Lock()
			versions.seen = append(versions.seen, nc.ConnectedServerVersion())
			versions.Unlock()
		}
		return nc, err
	}
	conn := rig.conn
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		switch {
		case !strings.HasPrefix(target, apiCreate):
			return false
		case fromAgain(req):
			again.Add(1)
			return false
		default:
			lost.Add(1)
			answerNobody(conn, target, req)
			return true
		}
	})
	r, err := Open(testwait.Context(t), rig.js, "LOG", 1, WithDial(dial))
	if err == nil {
		t.Cleanup(func() { _ = r.Close() })
		t.Fatal("Open after a lost create, whose repeat would go to a server that reads no action, gave a reader, want the create's loss")
	}
	if again.Load() != 0 || lost.Load() != 1 {
		t.Fatalf("the create went out %d times on a connection of its own and %d times on the reader's, want none and once: Open ended %v", again.Load(), lost.Load(), err)
	}
	versions.Lock()
	defer versions.Unlock()
	if len(versions.seen) == 0 || slices.ContainsFunc(versions.seen, func(version string) bool { return version != "2.9.25" }) {
		t.Fatalf("the connections of the reader's own reported the server versions %q, want at least one and each 2.9.25, so the test reached a check of the server's version: Open ended %v", versions.seen, err)
	}
}

type oldServerDialer struct{}

func (oldServerDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &oldServerConn{Conn: conn, reader: bufio.NewReader(conn)}, nil
}

type oldServerConn struct {
	net.Conn
	reader  *bufio.Reader
	pending []byte
}

var serverVersion = regexp.MustCompile(`"version":"[^"]*"`)

func (c *oldServerConn) Read(p []byte) (int, error) {
	if len(c.pending) == 0 {
		line, err := c.reader.ReadBytes('\n')
		if len(line) == 0 {
			return 0, err
		}
		if bytes.HasPrefix(line, []byte("INFO ")) {
			line = serverVersion.ReplaceAll(line, []byte(`"version":"2.9.25"`))
		}
		c.pending = line
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}
