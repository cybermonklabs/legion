//go:build natslive && unix

package metrics_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	fanout "github.com/sjawhar/envoy/internal/fanout/metrics"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const liveSlice = 3

type liveRig struct {
	t         testing.TB
	ctx       context.Context
	cluster   *testnats.Cluster
	js        jetstream.JetStream
	raw       nats.JetStreamContext
	states    liveStates
	log       *look.StreamLeader
	stores    slice.Stores
	lists     []slice.StoredList
	registry  *metrics.Registry
	values    *fanout.Slice
	marksHang atomic.Bool
}

// liveStates gives the places of the other slices, which no test runs, as written just now.
type liveStates struct{ *state.State }

func (s liveStates) PlaceWritten(ctx context.Context, number int) (time.Time, error) {
	if number != liveSlice {
		return time.Now(), nil
	}
	return s.State.PlaceWritten(ctx, number)
}

// settledLeader gives the lead of the log as older than it is, since the test's servers have only just chosen it.
type settledLeader struct{ *look.StreamLeader }

func (l settledLeader) Leader(ctx context.Context) (look.Leadership, error) {
	lead, err := l.StreamLeader.Leader(ctx)
	lead.Since -= int64(2 * look.LeadSettles)
	return lead, err
}

func liveSession(n int) string {
	for i := 0; ; i++ {
		if name := "session-" + strconv.Itoa(i); topology.FanoutSliceOf(name) == liveSlice {
			if n == 0 {
				return name
			}
			n--
		}
	}
}

func connected(t testing.TB, url string) (jetstream.JetStream, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := bus.JetStreamOn(conn)
	if err != nil {
		t.Fatal(err)
	}
	return js, raw
}

func newLiveRig(t *testing.T) *liveRig {
	t.Helper()
	r := &liveRig{t: t, ctx: testwait.Context(t), cluster: testnats.StartCluster(t, 3), registry: metrics.New()}
	if err := fanouttest.MakeStores(r.ctx, r.cluster.URLs(), 4<<20); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitBucket(t, native.FanoutBucket)
	r.js, r.raw = connected(t, r.cluster.URL())
	kv, err := bus.OpenKeyValue(r.ctx, r.js.Conn(), r.raw, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.states, r.log = liveStates{state.New(kv)}, look.NewStreamLeader(r.js, bus.Stream)
	r.stores = slice.Stores{Log: r.drawn(native.FanoutLossStoreLog, bus.Stream), Mailboxes: r.drawn(native.FanoutLossStoreMailboxes, native.MailboxStream)}
	r.values = fanout.New(r.registry, clock.Real()).Slice(liveSlice, r.log)
	bucket := "$KV." + native.FanoutBucket + "."
	r.reader(bus.Stream, topology.FanoutLogReaderName(liveSlice))
	r.reader("KV_"+native.FanoutBucket, topology.FanoutRowsReaderName(liveSlice), fmt.Sprintf("%snewest.%d.>", bucket, liveSlice), fmt.Sprintf("%sbehind.%d.>", bucket, liveSlice))
	return r
}

func (r *liveRig) reader(stream, durable string, filters ...string) {
	r.t.Helper()
	if _, err := r.raw.AddConsumer(stream, &nats.ConsumerConfig{
		Durable: durable, Replicas: 3, DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckNonePolicy, FilterSubjects: filters,
	}, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *liveRig) drawn(store, stream string) slice.Store {
	r.t.Helper()
	loss := native.FanoutLoss{Value: id.New(), At: uint64(time.Now().Add(-look.NoPlaceTells).UnixMilli()), StreamID: r.stream(stream).Config.Metadata[bus.StreamIDMetadataKey]}
	if answer, err := r.states.WriteLoss(r.ctx, store, loss, 0); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the loss value of the %s: %+v %v", store, answer, err)
	}
	return slice.Store{Ancestry: look.Ancestry{Now: look.Identity{Stream: loss.StreamID, Loss: loss.Value}}, At: time.UnixMilli(int64(loss.At))}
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

func (r *liveRig) storedAt(seq uint64) time.Time {
	r.t.Helper()
	m, err := r.log.Get(r.ctx, seq)
	if err != nil {
		r.t.Fatal(err)
	}
	return time.Unix(0, m.StoredAt)
}

func (r *liveRig) list(session string) {
	r.t.Helper()
	body, err := json.Marshal(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Context: fanouttest.FixtureContext(session), Change: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	msg := &nats.Msg{
		Subject: native.SessionListPrefix + session, Data: body,
		Header: nats.Header{fanouttest.FixtureListWriteHeader: {fmt.Sprintf("%032x", len(r.lists)+1)}},
	}
	stored := slice.StoredList{Raw: body}
	if stored.Entry, err = (fanouttest.FixtureLists{}).DecodeList(msg.Subject, msg.Header, body); err != nil {
		r.t.Fatal(err)
	}
	stored.Entry.Seq = r.send(msg)
	stored.Entry.StoredAt = r.storedAt(stored.Entry.Seq).UnixNano()
	r.lists = append(r.lists, stored)
}

func (r *liveRig) mail(session, text string) uint64 {
	r.t.Helper()
	subject := contracts.AgentTopicPrefix + session
	body, err := json.Marshal(listenerwire.Envelope{
		EventID: text, Source: "agent", SourceEventID: text, Topic: subject, DedupeKey: text, IssuedAt: time.Now().UnixMilli(), PayloadSummary: text, TraceID: text,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.send(&nats.Msg{Subject: subject, Data: body})
}

func (r *liveRig) Entries(context.Context, int, string, uint64) ([]slice.StoredList, error) {
	return r.lists, nil
}

type liveLists struct{ fanouttest.FixtureLists }

func (liveLists) ListOrigin(string, map[string][]string, []byte) (slice.ListOrigin, error) {
	return slice.ListOrigin{}, nil
}

type hangingMarks struct {
	liveStates
	hang *atomic.Bool
}

func (h hangingMarks) WriteBehind(ctx context.Context, number int, session string, mark native.FanoutBehind, owner state.Owner) (state.Answer, error) {
	for h.hang.Load() {
		if err := clock.Real().Sleep(ctx, 10*time.Millisecond); err != nil {
			return state.Answer{}, err
		}
	}
	return h.liveStates.WriteBehind(ctx, number, session, mark, owner)
}

func (r *liveRig) lookAt(stores slice.Stores) slice.Look {
	leader := settledLeader{r.log}
	return look.NewLog(leader, leader, look.Config{Loss: stores.Log.Now.Loss, SignPause: 50 * time.Millisecond})
}

func (r *liveRig) take(ctx context.Context, process string) (slice.Start, error) {
	return slice.Take(ctx, slice.Config{Slice: liveSlice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, slice.Takeover{
		Claim: func(ctx context.Context, number int) (state.Owner, error) {
			standing, err := r.states.ReadOwner(ctx, number)
			if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return state.Owner{}, err
			}
			owner, answer, err := r.states.TakeOwner(ctx, number, process, standing.Revision)
			if err == nil && answer.Outcome != state.Stored {
				err = fmt.Errorf("claim %+v", answer)
			}
			return owner, err
		},
		Kept: r.states, Look: r.lookAt, AnyEntry: r.log, Entries: r, Lists: liveLists{}, Log: r.js, Mailboxes: r.js, Waits: r.values.Waits,
	})
}

func (r *liveRig) run(process string, mailboxes jetstream.JetStream) (run *slice.Runner, end func()) {
	r.t.Helper()
	start, err := r.take(r.ctx, process)
	if err != nil {
		r.t.Fatalf("%s takes the slice: %v", process, err)
	}
	writer := copywrite.New(mailboxes, copywrite.Config{MailboxID: start.Stores.Mailboxes.ID(), QuietOpen: 4, RequestTimeout: 100 * time.Millisecond})
	copies := look.NewStreamLeader(r.js, native.MailboxStream)
	run = slice.New(slice.Config{Slice: liveSlice, RecordsID: fanouttest.FixtureRecordsID, PlaceEvery: 20 * time.Millisecond, RetryEvery: 20 * time.Millisecond}, slice.Dependencies{
		Log: r.js, Mailboxes: r.js, State: hangingMarks{r.states, &r.marksHang}, Writer: writer, Lists: liveLists{}, Visible: fanouttest.FixtureVisibility{},
		OwnCopies: look.NewMailboxes(copies, copies, look.Config{Loss: start.Stores.Mailboxes.Now.Loss}), Look: r.lookAt(start.Stores),
		Renew: func(ctx context.Context, number int) (state.Owner, error) {
			standing, err := r.states.ReadOwner(ctx, number)
			if err != nil {
				return state.Owner{}, err
			}
			owner, _, err := r.states.RenewOwner(ctx, number, standing)
			return owner, err
		},
	})
	r.values.Runs(run, noPass)
	ctx, cancel := context.WithCancel(r.ctx)
	ended := make(chan error, 1)
	go func() { ended <- run.Run(ctx, start) }()
	return run, func() {
		cancel()
		if err := testwait.Receive(r.t, "the slice to end", ended); !errors.Is(err, context.Canceled) {
			r.t.Fatalf("the slice of %s ended with %v", process, err)
		}
		_ = writer.Close(ctx)
	}
}

func (r *liveRig) passes(run *slice.Runner, seq uint64) map[string]native.FanoutBehind {
	r.t.Helper()
	return testwait.Until(r.t, fmt.Sprintf("the slice to pass message %d", seq), func() (map[string]native.FanoutBehind, bool) {
		place, behind, err := run.Standing(r.ctx)
		return behind, err == nil && place >= seq
	})
}

func (r *liveRig) sample() (lag, late time.Duration, got map[string]float64) {
	r.t.Helper()
	if err := r.values.Sample(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	got = served(r.t, r.registry)
	seconds := func(series string) time.Duration {
		return time.Duration(got[of(series, liveSlice)] * float64(time.Second))
	}
	return seconds(lagSeries), seconds(lateSeries), got
}

func (r *liveRig) leaderClock() time.Time {
	r.t.Helper()
	info, err := r.log.Info(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return info.At
}

func (r *liveRig) rises(why string) {
	r.t.Helper()
	_, first, _ := r.sample()
	testwait.Span(r.t, 1200*time.Millisecond, "the value has to rise while "+why)
	if lag, late, _ := r.sample(); late < first+1200*time.Millisecond || lag < late {
		r.t.Fatalf("while %s the late value goes from %s to %s in 1.2 seconds, with a lag of %s", why, first, late, lag)
	}
}

func TestLateLiveIsTheAgeOfTheOldestCopyStillWaiting(t *testing.T) {
	r := newLiveRig(t)
	silent, refused, healthy := liveSession(0), liveSession(1), liveSession(2)
	silentBox, err := native.SessionMailboxSubject(silent, fanouttest.FixtureContext(silent))
	if err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], silentBox)
	mailboxes, _ := connected(t, relay.URL())
	run, end := r.run("first", mailboxes)
	for _, session := range []string{silent, refused, healthy} {
		r.list(session)
	}
	r.passes(run, r.mail(healthy, "before the takeover"))
	end()
	run, end = r.run("second", mailboxes)
	defer func() { end() }()
	r.passes(run, r.mail(healthy, "after the takeover"))
	if lag, late, got := r.sample(); lag != 0 || late != 0 || got[of("envoy_fanout_partition_copies_stored_total", liveSlice)] < 1 {
		t.Fatalf("a healthy takeover leaves a lag of %s and a late value of %s, with the series %v", lag, late, got)
	}

	config := r.stream(native.MailboxStream).Config
	full := config
	full.Discard, full.MaxMsgs = jetstream.DiscardNew, int64(r.stream(native.MailboxStream).State.Msgs)
	if _, err := r.js.UpdateStream(r.ctx, full); err != nil {
		t.Fatal(err)
	}
	refusal := r.mail(refused, "refused")
	if mark := r.passes(run, refusal)[refused]; mark.LogSeq != refusal || mark.Reason != native.FanoutBehindMailboxRefuses {
		t.Fatalf("the refused session's mark is %+v", mark)
	}
	testwait.Span(t, 100*time.Millisecond, "the refused mail has to have an age")
	if lag, late, got := r.sample(); lag < 100*time.Millisecond || late != 0 || got[of("envoy_fanout_partition_copies_refused_total", liveSlice)] < 1 {
		t.Fatalf("a mailbox that refuses leaves a lag of %s and a late value of %s, with the series %v", lag, late, got)
	}
	if _, err := r.js.UpdateStream(r.ctx, config); err != nil {
		t.Fatal(err)
	}

	r.marksHang.Store(true)
	relay.Arm(1 << 20)
	owed := r.mail(silent, "never answered")
	r.rises("the write of a mark hangs")
	r.marksHang.Store(false)
	if mark := r.passes(run, r.mail(healthy, "while the other session waits"))[silent]; mark.LogSeq != owed || mark.Reason != native.FanoutBehindCopiesInLine {
		t.Fatalf("the silent session's mark is %+v", mark)
	}
	early := r.leaderClock().Sub(r.storedAt(owed))
	lag, late, _ := r.sample()
	if late < early || late > r.leaderClock().Sub(r.storedAt(owed)) {
		t.Fatalf("the late value is %s once a mark lets the place pass a copy that has waited for %s", late, early)
	}
	if lag < late+r.storedAt(owed).Sub(r.storedAt(refusal))-time.Millisecond {
		t.Fatalf("the lag is %s, which leaves out the mail of the session whose mailbox refused", lag)
	}
	end()
	end = func() {}
}

func TestLateLiveRisesWhileASliceStandsStillForASignOfLoss(t *testing.T) {
	r := newLiveRig(t)
	session := liveSession(0)
	run, end := r.run("first", r.js)
	r.list(session)
	r.passes(run, r.mail(session, "before the note"))
	claim, answer, err := r.states.TakeOwner(r.ctx, liveSlice+1, "another", 0)
	if err != nil || answer.Outcome != state.Stored {
		t.Fatalf("the claim of another slice: %+v %v", answer, err)
	}
	note := native.FanoutSign{
		Store: r.stores.Log.ID(), Seq: 1, StoredAt: 1, PublicationDigest: fmt.Sprintf("%064x", 1),
		Bucket: r.stream("KV_" + native.FanoutBucket).Config.Metadata[bus.StreamIDMetadataKey],
	}
	noted, err := r.states.WriteSign(r.ctx, liveSlice+1, note, claim)
	if err != nil || noted.Outcome != state.Stored {
		t.Fatalf("the note of another slice: %+v %v", noted, err)
	}
	standsStill := func() {
		t.Helper()
		testwait.Until(t, "the gauge to name the note of a sign", func() (map[string]float64, bool) {
			_, _, got := r.sample()
			return got, got[stoppedFor(liveSlice, native.FanoutStopSignNote)] == 1
		})
	}
	standsStill()
	held := r.mail(session, "while the note stands")
	r.rises("another slice's note stands")
	if answer, err := r.states.DeleteSign(r.ctx, liveSlice+1, noted.Seq); err != nil || answer.Outcome != state.Stored {
		t.Fatalf("the end of the note: %+v %v", answer, err)
	}
	r.passes(run, held)
	if _, late, got := r.sample(); late != 0 || got[stoppedFor(liveSlice, native.FanoutStopSignNote)] != 0 {
		t.Fatalf("once the note is gone the late value is %s, with the series %v", late, got)
	}
	end()

	owner, err := r.states.ReadOwner(r.ctx, liveSlice)
	if err != nil {
		t.Fatal(err)
	}
	place, _, err := r.states.ReadPlace(r.ctx, liveSlice)
	if err != nil {
		t.Fatal(err)
	}
	place.LogSeq, place.LogAt = r.stream(bus.Stream).State.LastSeq+3, r.leaderClock().UnixNano()
	if answer, err := r.states.WritePlace(r.ctx, liveSlice, place, owner); err != nil || answer.Outcome != state.Stored {
		t.Fatalf("a place that the log no longer reaches: %+v %v", answer, err)
	}
	r.registry = metrics.New()
	r.values = fanout.New(r.registry, clock.Real()).Slice(liveSlice, r.log)
	ctx, cancel := context.WithCancel(r.ctx)
	taken := make(chan error, 1)
	go func() {
		_, err := r.take(ctx, "second")
		taken <- err
	}()
	defer func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the takeover to end", taken)
	}()
	testwait.Until(t, "the takeover to say what it knows", func() (error, bool) {
		err := r.values.Sample(r.ctx)
		return err, err == nil
	})
	standsStill()
	if _, late, _ := r.sample(); late != 0 {
		t.Fatalf("the late value is %s while nothing is unread in the log that lost its end", late)
	}
	r.mail(session, "at a number that the log gives again")
	r.rises("the log that lost its end has unread mail")
}
