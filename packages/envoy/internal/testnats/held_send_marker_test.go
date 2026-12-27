package testnats_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// One try of a held send writes its fence, then its copy, which names the fence's sequence as the
// last one of the fence's subject and carries the try's message id. Where the copy goes
// unanswered, a marker on the fence's subject under the same message id settles it: the server
// answers it as the copy's duplicate where the copy is stored, and otherwise stores it, which
// takes the id and moves the fence, so the copy can no longer be stored.
const (
	heldStream  = "HELD_SEND"
	expectSeq   = "Nats-Expected-Last-Subject-Sequence"
	expectOnSub = "Nats-Expected-Last-Subject-Sequence-Subject"

	// A leader change can drop a request, so each read has its own limit.
	readWait = 2 * time.Second
)

type heldRig struct {
	cluster *testnats.Cluster
	conn    *natsgo.Conn
	js      jetstream.JetStream
	stream  jetstream.Stream
	// empty: a try writes no fence, and its copy expects its subject to be empty (sequence 0).
	empty bool
}

func startHeldRig(t *testing.T, window time.Duration) heldRig {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{
		Name: heldStream, Subjects: []string{"held.copy.>", "held.fence.>"}, Storage: jetstream.FileStorage, Replicas: 3,
		MaxAge: window, Duplicates: window, Discard: jetstream.DiscardNew, DenyDelete: true, DenyPurge: true,
	}); err != nil {
		t.Fatal(err)
	}
	return dialHeldRig(t, cluster)
}

// dialHeldRig opens a new connection to the cluster: a connection of this package's never
// reconnects, so one to a stopped member stays closed.
func dialHeldRig(t *testing.T, cluster *testnats.Cluster) heldRig {
	t.Helper()
	conn := testnats.Connect(t, cluster.URL())
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(testnats.Context(t), heldStream)
	if err != nil {
		t.Fatal(err)
	}
	return heldRig{cluster: cluster, conn: conn, js: js, stream: stream}
}

func copyOf(key string) string  { return "held.copy." + key }
func fenceOf(key string) string { return "held.fence." + key }
func tryOf(key string) string   { return key + ":try-1" }

// untilAnswered sends msg until the stream answers it: a leader change or a write in flight on the
// fence's subject refuses or drops it, and the message id makes the repeat safe.
func (r heldRig) untilAnswered(ctx context.Context, msg *natsgo.Msg) (*jetstream.PubAck, error) {
	for {
		one, cancel := context.WithTimeout(ctx, 2*time.Second)
		ack, err := r.js.PublishMsg(one, msg, jetstream.WithRetryAttempts(0))
		cancel()
		var api *jetstream.APIError
		switch {
		case err == nil:
			return ack, nil
		case ctx.Err() != nil || r.conn.IsClosed():
			return nil, errors.Join(ctx.Err(), err)
		case errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence:
			return nil, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (r heldRig) openFence(ctx context.Context, key string) (uint64, error) {
	if r.empty {
		return 0, nil
	}
	ack, err := r.untilAnswered(ctx, &natsgo.Msg{Subject: fenceOf(key), Data: []byte("fence"), Header: natsgo.Header{jetstream.MsgIDHeader: {key + ":fence-1"}}})
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

func original(key string, fence uint64) *natsgo.Msg {
	return &natsgo.Msg{Subject: copyOf(key), Data: []byte("copy"), Header: natsgo.Header{
		jetstream.MsgIDHeader: {tryOf(key)}, expectSeq: {strconv.FormatUint(fence, 10)}, expectOnSub: {fenceOf(key)},
	}}
}

// settle answers whether the try's copy is stored.
func (r heldRig) settle(ctx context.Context, key string, fence uint64) (stored bool, err error) {
	ack, err := r.untilAnswered(ctx, &natsgo.Msg{Subject: fenceOf(key), Data: []byte("marker"), Header: natsgo.Header{
		jetstream.MsgIDHeader: {tryOf(key)}, expectSeq: {strconv.FormatUint(fence, 10)}, expectOnSub: {fenceOf(key)},
	}})
	if err != nil || !ack.Duplicate {
		return false, err
	}
	for {
		one, cancel := context.WithTimeout(ctx, readWait)
		held, err := r.stream.GetMsg(one, ack.Sequence)
		cancel()
		if err == nil {
			return held.Subject == copyOf(key), nil
		}
		if ctx.Err() != nil {
			return false, errors.Join(ctx.Err(), err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (r heldRig) copies(t *testing.T) map[string]int {
	t.Helper()
	ctx := testnats.Context(t)
	r.cluster.AwaitAgreedStreamLeader(t, heldStream)
	info, err := r.stream.Info(ctx, jetstream.WithSubjectFilter("held.copy.>"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for subject, count := range info.State.Subjects {
		found[subject] = int(count)
	}
	return found
}

// moveLeaders asks the stream's leader to step down again and again until stop closes.
func (r heldRig) moveLeaders(t *testing.T, stop <-chan struct{}) (moved *atomic.Int64, done chan struct{}) {
	moved, done = &atomic.Int64{}, make(chan struct{})
	conn := testnats.Connect(t, r.cluster.URL())
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(60+rand.IntN(200)) * time.Millisecond):
				if reply, err := conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+heldStream, nil, time.Second); err == nil && len(reply.Data) > 0 {
					moved.Add(1)
				}
			}
		}
	}()
	return moved, done
}

// verdict is what one key's try came to; decided is false where no answer came in time.
type verdict struct {
	key     string
	stored  bool
	decided bool
}

// race runs one try for each key while the leader moves: the copy leaves with no answer read, and
// decide says whether it is stored.
func (r heldRig) race(t *testing.T, keys int, send func(conn *natsgo.Conn, key string, fence uint64) error, decide func(ctx context.Context, key string, fence uint64) (bool, error)) []verdict {
	t.Helper()
	stop := make(chan struct{})
	moved, done := r.moveLeaders(t, stop)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	senders := make([]*natsgo.Conn, 3)
	for i := range senders {
		senders[i] = testnats.Connect(t, r.cluster.URLs()[i])
	}
	verdicts := make([]verdict, keys)
	failures := make(chan error, keys)
	var work sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range keys {
		slots <- struct{}{}
		work.Go(func() {
			defer func() { <-slots }()
			key := fmt.Sprintf("k%d", i)
			fence, err := r.openFence(ctx, key)
			if err != nil {
				failures <- fmt.Errorf("%s: open the fence: %w", key, err)
				return
			}
			sent := make(chan error, 1)
			go func() {
				time.Sleep(time.Duration(rand.IntN(4000)) * time.Microsecond)
				sent <- send(senders[i%3], key, fence)
			}()
			time.Sleep(time.Duration(rand.IntN(4000)) * time.Microsecond)
			stored, err := decide(ctx, key, fence)
			if err = errors.Join(err, <-sent); err != nil {
				failures <- fmt.Errorf("%s: %w", key, err)
				return
			}
			verdicts[i] = verdict{key: key, stored: stored, decided: true}
		})
	}
	work.Wait()
	close(stop)
	<-done
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	for _, conn := range senders {
		if err := conn.FlushTimeout(5 * time.Second); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(2 * time.Second)
	t.Logf("%d keys, %d leader step-downs", keys, moved.Load())
	return verdicts
}

func judge(t *testing.T, verdicts []verdict, copies map[string]int) (wrong, stored, absent int) {
	t.Helper()
	for _, v := range verdicts {
		if !v.decided {
			continue
		}
		held := copies[copyOf(v.key)]
		if held > 1 {
			t.Errorf("%s has %d copies", v.key, held)
		}
		if v.stored {
			stored++
		} else {
			absent++
		}
		if v.stored != (held == 1) {
			wrong++
		}
	}
	return wrong, stored, absent
}

const racedKeys = 1500

func TestAMarkerSettlesAnUnansweredHeldSendWhileTheLeaderMoves(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	verdicts := r.race(t, racedKeys, func(conn *natsgo.Conn, key string, fence uint64) error {
		msg := original(key, fence)
		msg.Reply = natsgo.NewInbox()
		return conn.PublishMsg(msg)
	}, r.settle)
	wrong, stored, absent := judge(t, verdicts, r.copies(t))
	t.Logf("settled %d as stored and %d as absent, %d wrong", stored, absent, wrong)
	if wrong != 0 || stored == 0 || absent == 0 || stored+absent != racedKeys {
		t.Fatalf("%d of %d verdicts are wrong (%d stored, %d absent), want every key decided, none wrong and both answers seen", wrong, len(verdicts), stored, absent)
	}
}

// The control: the same race with no fence, no shared message id and a read in place of the marker.
func TestAReadAloneMissesALateHeldSend(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	verdicts := r.race(t, racedKeys, func(conn *natsgo.Conn, key string, _ uint64) error {
		return conn.PublishMsg(&natsgo.Msg{Subject: copyOf(key), Data: []byte("copy"), Reply: natsgo.NewInbox()})
	}, func(ctx context.Context, key string, _ uint64) (bool, error) {
		for {
			one, cancel := context.WithTimeout(ctx, readWait)
			_, err := r.stream.GetLastMsgForSubject(one, copyOf(key))
			cancel()
			switch {
			case err == nil:
				return true, nil
			case errors.Is(err, jetstream.ErrMsgNotFound):
				return false, nil
			case ctx.Err() != nil:
				return false, errors.Join(ctx.Err(), err)
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
	wrong, stored, absent := judge(t, verdicts, r.copies(t))
	t.Logf("read %d as stored and %d as absent, %d wrong", stored, absent, wrong)
	if wrong == 0 {
		t.Fatal("no read missed a late copy, so the race does not show what the marker is for")
	}
}

func TestAMarkerFindsAStoredHeldSendOnEveryNewLeader(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	ctx := testnats.Context(t)
	for round := range 9 {
		member := round % 3
		key := fmt.Sprintf("moved%d", round)
		fence, err := r.openFence(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.untilAnswered(ctx, original(key, fence)); err != nil {
			t.Fatal(err)
		}
		if round < 6 {
			r.cluster.MoveAgreedStreamLeader(t, heldStream, member)
		} else {
			r.cluster.Servers[member].Stop(t)
			r.cluster.Servers[member].Start(t)
			r.cluster.AwaitReady(t)
			r = dialHeldRig(t, r.cluster)
			r.cluster.MoveAgreedStreamLeader(t, heldStream, member)
		}
		stored, err := r.settle(ctx, key, fence)
		if err != nil || !stored {
			t.Fatalf("round %d on %s: the marker answered stored %v, %v; the copy was acknowledged before the leader moved", round, r.cluster.Name(member), stored, err)
		}
	}
}

// A cluster that loses its routes cannot commit. The copy reaches a cut-off member, the routes
// come back, and whichever member leads decides whether the copy lands.
func TestAMarkerSettlesAHeldSendCutOffWithItsLeader(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	var verdicts []verdict
	for round := range 8 {
		key := fmt.Sprintf("cut%d", round)
		fence, err := r.openFence(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		info, err := r.stream.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		leader := testnats.Connect(t, r.cluster.URLs()[r.cluster.Member(info.Cluster.Leader)])
		thaw := r.cluster.FreezeRoutes(t)
		msg := original(key, fence)
		msg.Reply = natsgo.NewInbox()
		if err := errors.Join(leader.PublishMsg(msg), leader.FlushTimeout(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(round) * 1500 * time.Millisecond)
		thaw()
		stored, err := r.settle(ctx, key, fence)
		if err != nil {
			t.Fatal(err)
		}
		verdicts = append(verdicts, verdict{key: key, stored: stored, decided: true})
	}
	time.Sleep(3 * time.Second)
	wrong, stored, absent := judge(t, verdicts, r.copies(t))
	t.Logf("settled %d as stored and %d as absent, %d wrong", stored, absent, wrong)
	if wrong != 0 {
		t.Fatalf("%d of %d verdicts are wrong", wrong, len(verdicts))
	}
}

func TestAMarkerIsTrustedOnlyInsideTheWindow(t *testing.T) {
	const window, keys = 6 * time.Second, 120
	r := startHeldRig(t, window)
	ctx := testnats.Context(t)
	type try struct {
		key   string
		fence uint64
		sent  time.Time
	}
	tries := make([]try, keys)
	for i := range tries {
		key := fmt.Sprintf("aged%d", i)
		fence, err := r.openFence(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		sent := time.Now()
		if _, err := r.untilAnswered(ctx, original(key, fence)); err != nil {
			t.Fatal(err)
		}
		tries[i] = try{key: key, fence: fence, sent: sent}
	}
	first := time.Duration(0)
	late := 0
	for i, held := range tries {
		time.Sleep(time.Until(held.sent.Add(window - 1500*time.Millisecond + time.Duration(i)*25*time.Millisecond)))
		stored, err := r.settle(ctx, held.key, held.fence)
		var api *jetstream.APIError
		if errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence {
			stored, err = false, nil
		}
		if err != nil {
			t.Fatal(err)
		}
		age := time.Since(held.sent)
		if !stored {
			late++
			if first == 0 {
				first = age
			}
		}
	}
	t.Logf("window %s: the first stored copy that a marker missed was %s old when the answer came; %d of %d missed", window, first, late, keys)
	if late == 0 {
		t.Fatal("no marker missed a copy past the window, so the age rule is not shown to matter")
	}
	if first < window {
		t.Fatalf("a marker missed a copy that was only %s old, inside the %s window", first, window)
	}
}

func TestALateHeldSendStaysRefusedAfterItsFenceExpires(t *testing.T) {
	const window = 4 * time.Second
	r := startHeldRig(t, window)
	ctx := testnats.Context(t)
	fence, err := r.openFence(ctx, "expired")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.settle(ctx, "expired", fence)
	if err != nil || stored {
		t.Fatalf("the marker answered stored %v, %v, before any copy left", stored, err)
	}
	time.Sleep(window + 3*time.Second)
	info, err := r.stream.Info(ctx, jetstream.WithSubjectFilter(">"))
	if err != nil {
		t.Fatal(err)
	}
	if len(info.State.Subjects) != 0 {
		t.Fatalf("the stream still holds %v", info.State.Subjects)
	}
	if ack, err := r.untilAnswered(ctx, original("expired", fence)); err == nil {
		t.Fatalf("the late copy was stored at %d after its fence expired", ack.Sequence)
	}
	unfenced := original("expired", fence)
	delete(unfenced.Header, expectSeq)
	delete(unfenced.Header, expectOnSub)
	if _, err := r.untilAnswered(ctx, unfenced); err != nil {
		t.Fatalf("the control, the same copy with no fence, was refused: %v", err)
	}
}

func TestALateHeldSendIsRefusedByARestoredStream(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	ctx := testnats.Context(t)
	if _, err := r.openFence(ctx, "before"); err != nil {
		t.Fatal(err)
	}
	snap, err := testnats.SnapshotStream(ctx, r.conn, heldStream)
	if err != nil {
		t.Fatal(err)
	}
	fence, err := r.openFence(ctx, "after")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.js.DeleteStream(ctx, heldStream); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, r.conn, heldStream, snap); err != nil {
		t.Fatal(err)
	}
	if ack, err := r.untilAnswered(ctx, original("after", fence)); err == nil {
		t.Fatalf("the restored stream stored a copy at %d whose fence it does not hold", ack.Sequence)
	}
}
