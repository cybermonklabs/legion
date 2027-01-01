//go:build natslive

package oldlog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type liveRig struct {
	t      testing.TB
	ctx    context.Context
	conn   *nats.Conn
	js     jetstream.JetStream
	loss   string
	logID  string
	writes int
}

func newLiveRig(t *testing.T) *liveRig {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	r := &liveRig{t: t, ctx: testwait.Context(t), loss: id.New()}
	if err := fanouttest.MakeStores(r.ctx, cluster.URLs(), 4<<20); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitBucket(t, native.FanoutBucket)
	r.conn = testnats.Connect(t, cluster.URL())
	t.Cleanup(r.conn.Close)
	legacy := r.legacy()
	for _, reader := range topology.FanoutLogReaders() {
		cfg := reader.Consumer.Config
		if _, err := legacy.AddConsumer(reader.Stream, &cfg, nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
	}
	js, err := jetstream.New(r.conn)
	if err != nil {
		t.Fatal(err)
	}
	r.js = js
	r.logID = look.Identity{Stream: r.stream(bus.Stream).Config.Metadata[bus.StreamIDMetadataKey], Loss: r.loss}.String()
	return r
}

func (r *liveRig) legacy() nats.JetStreamContext {
	r.t.Helper()
	legacy, err := bus.JetStreamOn(r.conn)
	if err != nil {
		r.t.Fatal(err)
	}
	return legacy
}

func (r *liveRig) stream(name string) *jetstream.StreamInfo {
	r.t.Helper()
	stream, err := r.js.Stream(r.ctx, name)
	if err != nil {
		r.t.Fatal(err)
	}
	return stream.CachedInfo()
}

func (r *liveRig) send(msg *nats.Msg) uint64 {
	r.t.Helper()
	ack, err := r.js.PublishMsg(r.ctx, msg)
	if err != nil {
		r.t.Fatalf("publish on %s: %v", msg.Subject, err)
	}
	return ack.Sequence
}

func (r *liveRig) list(session, reason string) native.FanoutBehind {
	r.t.Helper()
	r.writes++
	write, body := fmt.Sprintf("%032x", r.writes), listBody(r.t, session, "")
	seq := r.send(&nats.Msg{Subject: native.SessionListPrefix + session, Header: nats.Header{fanouttest.FixtureListWriteHeader: {write}}, Data: body})
	return native.FanoutBehind{
		LogID: r.logID, LogSeq: seq, List: body, ListLogSeq: seq, ListLogID: r.logID,
		ListWriteID: write, ListCountFrom: seq, Change: 1, Reason: reason,
	}
}

func (r *liveRig) mail(session, text string) uint64 {
	r.t.Helper()
	subject := contracts.AgentTopicPrefix + session
	return r.send(&nats.Msg{Subject: subject, Data: mailBody(r.t, subject, text)})
}

func (r *liveRig) open(slice, window int, read *atomic.Int64) func(context.Context, uint64) (Reader, error) {
	return func(ctx context.Context, from uint64) (Reader, error) {
		reader, err := logread.OpenDurable(ctx, r.js, bus.Stream, topology.FanoutOldLogReaderName(slice), from, logread.WithWindow(window))
		if err != nil {
			return nil, err
		}
		return countingReader{Reader: reader, bytes: read}, nil
	}
}

func (r *liveRig) storedAt(ctx context.Context, seq uint64) (time.Time, error) {
	return logread.StoredAt(ctx, r.js, bus.Stream, seq)
}

type countingReader struct {
	Reader
	bytes *atomic.Int64
}

func (c countingReader) Next(ctx context.Context) (route.Message, error) {
	m, err := c.Reader.Next(ctx)
	if err == nil {
		c.bytes.Add(int64(storedBytes(m)))
	}
	return m, err
}

type sliceReading struct {
	read  *atomic.Int64
	stop  context.CancelFunc
	ended chan error
}

func TestLivePassesShareTheHubBudget(t *testing.T) {
	const (
		blockBytes = 16 << 10
		step       = 250 * time.Millisecond
		phase      = 6 * time.Second
	)
	r := newLiveRig(t)
	clock := clocktest.New(time.Now())
	marks := make([]native.FanoutBehind, native.FanoutSlices)
	for slice := range marks {
		marks[slice] = r.list(sessionOf(slice, 0), native.FanoutBehindMailWaited)
	}
	before := r.stream(bus.Stream).State
	filler := &nats.Msg{Subject: "notifications.slack.filler", Header: nats.Header{"Filler": {"kept"}}, Data: []byte(strings.Repeat("x", 1000))}
	for range 448 {
		r.send(filler)
	}
	after := r.stream(bus.Stream).State
	estimate := uint64(448 * storedBytes(route.Message{Subject: filler.Subject, Header: filler.Header, Data: filler.Data}))
	if stored := after.Bytes - before.Bytes; estimate != stored {
		t.Fatalf("the size of 448 messages is taken as %d bytes, the log stores %d", estimate, stored)
	}
	var reads []*atomic.Int64
	start := func(slice int) sliceReading {
		t.Helper()
		taken := newMemorySlice(clock)
		taken.applied = after.LastSeq
		reading := sliceReading{read: new(atomic.Int64), ended: make(chan error, 1)}
		reads = append(reads, reading.read)
		pass := New(Config{Slice: slice, LogID: r.logID, BlockBytes: blockBytes, Clock: clock}, Dependencies{
			Open: r.open(slice, 8, reading.read), StoredAt: r.storedAt, Lists: fanouttest.FixtureLists{}, Visible: fanouttest.FixtureVisibility{},
			History: fixtureHistory{}, Slice: taken, RightsReadable: func() bool { return true },
			Lost: func(session string, _ uint64, hole *logread.Hole) { t.Errorf("%s lost %v", session, hole) },
		})
		if err := pass.Join(sessionOf(slice, 0), marks[slice], 1); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		reading.stop = cancel
		go func() { reading.ended <- pass.Run(ctx) }()
		t.Cleanup(cancel)
		return reading
	}
	elapsed := time.Duration(0)
	runFor := func(programs int, d time.Duration) {
		t.Helper()
		waiting := func(armed []time.Time) bool { return len(armed) >= 2*native.FanoutSlices }
		for range d / step {
			clock.AwaitArmedWhere(t, "each slice to wait for its next block", waiting)
			clock.Advance(step)
			elapsed += step
		}
		clock.AwaitArmedWhere(t, "each slice to wait for its next block", waiting)
		var blocks int64
		for _, read := range reads {
			blocks += read.Load() / blockBytes
		}
		if most := int64(4 * elapsed / time.Second); blocks > most {
			t.Fatalf("the hub's old-log budget grew with its programs: %d programs read %d blocks in %s, want at most %d", programs, blocks, elapsed, most)
		}
		if least := int64(3 * elapsed / time.Second); blocks < least {
			t.Fatalf("%d programs read only %d blocks in %s, want at least %d", programs, blocks, elapsed, least)
		}
	}
	owned := make([]sliceReading, native.FanoutSlices)
	for slice := range owned {
		owned[slice] = start(slice)
	}
	runFor(4, phase)
	for slice := native.FanoutSlices / 2; slice < native.FanoutSlices; slice++ {
		owned[slice].stop()
		if err := testwait.Receive(t, "a slice to end in the program that leaves", owned[slice].ended); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		owned[slice] = start(slice)
	}
	runFor(2, phase)
}

func TestLiveAPassThatIsSetBackAgainAndAgainEnds(t *testing.T) {
	const (
		n       = 4
		between = 150
		apart   = 90 * time.Second
		most    = 6
	)
	r := newLiveRig(t)
	clock := clocktest.New(time.Now().Add(time.Hour))
	w := newWatchedRun(r, n, 1)
	close(w.rows)
	name := sessionOf(n, 0)
	mark := r.list(name, native.FanoutBehindMailWaited)
	mail := func(text string) { w.owes(name, r.mail(name, text)) }
	mail("the first of the start")
	mail("the last of the start")
	filler := &nats.Msg{Subject: "notifications.slack.filler", Data: []byte(strings.Repeat("x", 400))}
	for range between {
		r.send(filler)
	}
	mail("the first of the end")
	mail("the last of the end")
	owed := w.want(name)
	mark.LogSeq = owed[0]
	w.markStands(r, name, mark)
	oneBlock := storedBytes(route.Message{Subject: filler.Subject, Data: filler.Data})
	pass := w.passes(r, Config{Slice: n, BlockBytes: oneBlock, RetryEvery: 2 * time.Second, Clock: clock}, 8)
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	sliceEnded := make(chan error, 1)
	go func() { sliceEnded <- w.Run(ctx, w.start) }()
	testwait.Eventually(t, "the slice to have read the log", func() bool {
		return w.Counts().Read == int64(owed[len(owed)-1]) && pass.Values().Behind == 1
	})

	ended := make(chan error, 1)
	live := func() bool { return w.noted("live " + name) }
	setBacks := 0
	for ; ; setBacks++ {
		go func() { ended <- pass.Run(ctx) }()
		until := clock.Now().Add(apart)
		drive(t, clock, "a run to read until its reader is set back", func() bool { return live() || !clock.Now().Before(until) })
		if live() {
			break
		}
		if setBacks == most {
			t.Fatalf("set back again and again, the pass never ended: after %d runs of %s the mailbox holds the messages %v, want %v", most+1, apart, r.copiesOf(name), owed)
		}
		other, err := r.open(n, 8, new(atomic.Int64))(ctx, mark.LogSeq)
		if err != nil {
			t.Fatal(err)
		}
		end := driveToEnd(t, clock, ended, live)
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}
		if live() {
			break
		}
		if !errors.Is(end, logread.ErrSetBack) {
			t.Fatalf("another reading of the slice's reader ended the run with %v, want %v", end, logread.ErrSetBack)
		}
	}
	if setBacks < 2 {
		t.Fatalf("no pass longer than two set-backs: it ended after %d", setBacks)
	}
	got := testwait.Until(t, "the session to have its owed mail", func() ([]uint64, bool) {
		got := r.copiesOf(name)
		return got, len(got) >= len(owed)
	})
	if !slices.Equal(got, owed) {
		t.Fatalf("over %d set-backs the session has copies of %v, want each of %v once and in order", setBacks, got, owed)
	}
	cancel()
	for what, ended := range map[string]chan error{"slice": sliceEnded, "passes": ended} {
		if err := testwait.Receive(t, "the "+what+" to end", ended); !errors.Is(err, context.Canceled) {
			t.Errorf("the %s ended with %v", what, err)
		}
	}
}
