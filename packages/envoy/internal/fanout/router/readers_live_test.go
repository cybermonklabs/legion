//go:build natslive

// The read-once arm's partition owners reading envoy_presence and envoy_session_positions through
// their partitions' reader durables, as the scan arm's owners do, reset to their checkpoints at
// activation and takeover.

package router_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// fullCheckpoint is partition's committed checkpoint, read at envoy_fanout's leader.
func (w *world) fullCheckpoint(t *testing.T, partition uint32) listenerwire.FanoutCheckpoint {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(partition)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint
}

// contextState is the committed state of sid's context named n, a context of partition 0, the zero
// one for none, read at envoy_fanout's leader under the partition's context key
// (store.ContextPrefix).
func (w *world) contextState(t *testing.T, sid, n string) listenerwire.FanoutContextState {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+store.ContextPrefix(0)+sid+"."+contextOf(t, sid, n)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutContextState{}
	}
	if err != nil {
		t.Fatalf("read %s's context state at the leader: %v", sid, err)
	}
	state, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](msg.Data)
	if err != nil {
		t.Fatalf("decode %s's context state: %v", sid, err)
	}
	return state
}

// presenceAt is the presence time the committed state of sid's context named n holds, zero for
// none.
func (w *world) presenceAt(t *testing.T, sid, n string) time.Time {
	t.Helper()
	return w.contextState(t, sid, n).PresenceAt
}

// absenceOf is the absence the committed state of sid's context named n holds.
func (w *world) absenceOf(t *testing.T, sid, n string) time.Duration {
	t.Helper()
	return time.Duration(w.contextState(t, sid, n).AbsenceMs) * time.Millisecond
}

// positionWriter writes the positions of sid's context named n as its library does.
func (w *world) positionWriter(t *testing.T, sid, n string) *fanouttest.PositionWriter {
	t.Helper()
	s, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	mailboxes := s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	return fanouttest.NewPositionWriter(t, w.ops, sid, contextOf(t, sid, n), mailboxOf(t, sid, n), mailboxes, w.notifications)
}

// nudger answers a nudge that stores, at most once each half second, a source no context follows,
// so the router's next commit step asks each owner for a checkpoint, which an owner commits only
// when the router asks.
func (w *world) nudger() func(*testing.T) {
	var last time.Time
	return func(t *testing.T) {
		if time.Since(last) < 500*time.Millisecond {
			return
		}
		last = time.Now()
		w.topic(t, gamma)
	}
}

// activated is partition's owner of cfg, activated on a connection of its own through member and
// run until the test ends or crash closes the connection with no drain.
type activated struct {
	*router.Owner
	conn  *natsgo.Conn
	proxy *testnats.Proxy
	stop  func()
}

func (w *world) activate(t *testing.T, member int, cfg router.Config, partition uint32) *activated {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member)
	o, err := router.ActivateOwner(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), partition)
	if err != nil {
		t.Fatalf("activate partition %d as %s: %v", partition, cfg.Holder, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- o.Run(ctx) }()
	a := &activated{Owner: o, conn: conn, proxy: proxy}
	var once sync.Once
	a.stop = func() {
		once.Do(func() {
			cancel()
			<-done
			o.Close()
		})
	}
	t.Cleanup(a.stop)
	return a
}

// crash closes the owner's connection with no drain and stops it: it commits nothing more.
func (a *activated) crash() {
	a.conn.Close()
	a.stop()
}

// A routed owner's first start reads envoy_presence from the first message its stream holds, past
// an age removal that raised the stream's first sequence above 1, and counts no receipt for the
// position writes the bucket held before it: the owner's state holds the presence of the stream's
// first stored message, and a handled position stored before the start counts nothing. From then on
// a repeat-only write adds one to delivered again and none to receipts, a registered and an accounted
// write add nothing to receipts or the refused count, and a handled write that raises read_seq adds
// one receipt.
func TestAFirstStartReadsEveryPresenceAndCountsNoRetainedPosition(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_first", 0)
	w.register(t, sid, ctxN(1), alpha)
	fanouttest.PutPresence(t, w.ops, w.sessionIn(t, "ses_filler", 0), "instance-filler")
	fanouttest.AgeOutPresence(t, w.ops)
	first := fanouttest.PutPresence(t, w.ops, sid, "instance-a")
	if first <= 1 {
		t.Fatalf("the presence is stored at %d, want a first sequence above 1", first)
	}
	positions := w.positionWriter(t, sid, ctxN(1))
	retained := positions.Write(t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 5, 5, w.notifications, 5
	})
	cfg := w.config("replica-a")
	w.startRouter(t, 0, cfg)
	owners, _ := w.startOwners(t, 0, cfg, 0)
	// The bucket keeps one message a key, so the next write replaces the handled one: the writes
	// below wait until the reader has read or started past it, so a reader that starts below it
	// reads it.
	fanouttest.AwaitReaderDelivered(t, w.ops, native.PositionsBucket, 0, retained)

	positions.Write(t, func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, p.Repeats+1 })
	positions.Write(t, func(p *native.NativePosition) {
		p.Outcome, p.RegistrationSeq, p.ReadSeq = native.OutcomeRegistered, 20, 0
	})
	positions.Write(t, func(p *native.NativePosition) {
		p.Outcome, p.AccountedSeq, p.AccountedAt = native.OutcomeAccounted, 10, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	})
	last := positions.Write(t, func(p *native.NativePosition) { p.Outcome, p.ReadSeq = native.OutcomeHandled, 1 })
	nudge := w.nudger()
	testwait.Until(t, "the owner's checkpoint to name the positions reader past the handled write", func() (uint64, bool) {
		nudge(t)
		c := w.fullCheckpoint(t, 0)
		if c.PositionsSeq == nil || c.PresenceSeq == nil {
			return 0, false
		}
		return *c.PositionsSeq, *c.PositionsSeq >= last && *c.PresenceSeq >= first
	})
	counts := owners[0].Counts()
	if counts.Receipts != 1 || counts.RefusedReceipts != 0 || counts.DeliveredAgain != 1 {
		t.Errorf("the owner counted %d receipts, %d refused receipts and %d deliveries again; want 1, 0 and 1: none for the position stored before its start, the registered or the accounted write",
			counts.Receipts, counts.RefusedReceipts, counts.DeliveredAgain)
	}
	if got := w.presenceAt(t, sid, ctxN(1)); got.IsZero() {
		t.Errorf("the owner's state holds no presence of %s, which the stream's first stored message holds", sid)
	}
}

// A routed owner reads a presence write and a handled position write and stops before its
// checkpoint batch: its batch never reaches the server, and it crashes. Its successor resets both
// readers to the positions the committed checkpoint names and takes both writes: it counts the
// receipt and its state holds the presence.
func TestASuccessorResetsBothReadersToTheCheckpointAndTakesBothWrites(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_successor", 0)
	w.register(t, sid, ctxN(1), alpha)
	positions := w.positionWriter(t, sid, ctxN(1))
	w.startRouter(t, 0, w.config("router"))
	a := w.activate(t, 1, w.config("replica-a"), 0)
	w.awaitMarker(t, sid, ctxN(1))
	before := w.fullCheckpoint(t, 0)
	held := a.proxy.Withhold("$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(0), "")

	presence := fanouttest.PutPresence(t, w.ops, sid, "instance-a")
	position := positions.Write(t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 1, 1, w.notifications, 1
	})
	testwait.Until(t, "the former owner's readers to take both writes", func() (uint64, bool) {
		got := fanouttest.ReaderDelivered(t, w.ops, native.PresenceBucket, 0)
		return got, got >= presence && fanouttest.ReaderDelivered(t, w.ops, native.PositionsBucket, 0) >= position && a.Counts().Receipts == 1
	})
	nudge := w.nudger()
	nudge(t)
	testwait.Receive(t, "the former owner's checkpoint batch, held back", held.Held())
	a.crash()
	if got := w.fullCheckpoint(t, 0); got.PresenceSeq != nil && *got.PresenceSeq >= presence || got.PositionsSeq != nil && *got.PositionsSeq >= position {
		t.Fatalf("the committed checkpoint names the readers at %v and %v, past the writes at %d and %d the former owner never committed", got.PresenceSeq, got.PositionsSeq, presence, position)
	}
	if before.PositionsSeq == nil || *before.PositionsSeq >= position {
		t.Fatalf("the checkpoint before the writes names the positions reader at %v, want below %d", before.PositionsSeq, position)
	}

	owners, _ := w.startOwners(t, 2, w.config("replica-b"), 0)
	testwait.Until(t, "the successor to count the handled write's receipt and hold the presence", func() (uint64, bool) {
		nudge(t)
		receipts := owners[0].Counts().Receipts
		return receipts, receipts == 1 && !w.presenceAt(t, sid, ctxN(1)).IsZero()
	})
}

// A former routed owner's pull of the presence durable is still outstanding, its process paused,
// while a successor takes the partition over and resets the durable to its checkpoint. The next
// presence write is delivered to the former owner's pull, so the successor's next delivery skips a
// consumer sequence: the successor resets its durable past the last presence it took and takes the
// write the paused pull took, so its state holds that session's presence. Then the former owner
// resumes and resets the durable past the next write, as its own activation would: the successor's
// next delivery comes back at a consumer sequence below the last it took, and the successor resets
// its durable to the next stream sequence it needs and takes the write the former owner's reset
// passed over.
func TestASuccessorTakesThePresenceAPausedOwnersPullTook(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	first, second := w.sessionIn(t, "ses_paused", 0), w.sessionIn(t, "ses_live", 0)
	passed, after := w.sessionIn(t, "ses_passed", 0), w.sessionIn(t, "ses_after", 0)
	for _, sid := range []string{first, second, passed, after} {
		w.register(t, sid, ctxN(1), alpha)
	}
	w.startRouter(t, 0, w.config("router"))
	a := w.activate(t, 1, w.config("replica-a"), 0)
	for _, sid := range []string{first, second, passed, after} {
		w.awaitMarker(t, sid, ctxN(1))
	}
	a.crash()

	// The former owner's pull, a pull of one delivery as a reader's first is, outstanding with
	// nothing to deliver while its process is paused.
	paused, _ := w.rig.ConnectFanout(t, 1)
	pulled := fanouttest.PausedPull(t, paused, native.PresenceBucket, 0)

	w.startOwners(t, 2, w.config("replica-b"), 0)
	fanouttest.PutPresence(t, w.ops, first, "instance-a")
	took, err := pulled.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the paused pull's delivery: %v", err)
	}
	if meta, err := took.Metadata(); err != nil || meta.Sequence.Consumer != 1 {
		t.Fatalf("the paused pull took %+v (%v), want the first presence after the successor's reset", meta, err)
	}
	fanouttest.PutPresence(t, w.ops, second, "instance-b")
	nudge := w.nudger()
	testwait.Until(t, "the successor's state to hold the presence its own pull took", func() (bool, bool) {
		nudge(t)
		return true, !w.presenceAt(t, second, ctxN(1)).IsZero()
	})
	if w.presenceAt(t, first, ctxN(1)).IsZero() {
		t.Errorf("the successor's state holds no presence of %s, whose write the paused pull took", first)
	}

	fanouttest.ResetReader(t, paused, native.PresenceBucket, 0, fanouttest.BucketLast(t, w.ops, native.PresenceBucket)+2)
	fanouttest.PutPresence(t, w.ops, passed, "instance-c")
	fanouttest.PutPresence(t, w.ops, after, "instance-d")
	testwait.Until(t, "the successor's state to hold the presence after the former owner's reset", func() (bool, bool) {
		nudge(t)
		return true, !w.presenceAt(t, after, ctxN(1)).IsZero()
	})
	if w.presenceAt(t, passed, ctxN(1)).IsZero() {
		t.Errorf("the successor's state holds no presence of %s, which the former owner's reset passed over", passed)
	}
}

// handled is a change of a native position to a handled one of the source at seq of the stream of
// identity notifications, raising read_seq and mailbox_seq to seq.
func handled(notifications string, seq uint64) func(*native.NativePosition) {
	return func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, seq, seq, notifications, seq
	}
}

// While a routed owner runs, envoy_presence is made again empty under a new identity, its recovery
// record naming restored_through 0, and envoy_session_positions is restored from a snapshot under a
// new identity with a recovery record, each bucket's reader durable made again as provisioning
// makes it. Before the restores a former owner's clock left a registered session's context within
// ten minutes of the absence limit, the session never present; after them the session writes its
// presence at the new identity's first sequence, below the owner's presence position, and two
// handled positions below its positions position. Within a minute of its clock the owner reads the
// new presence identity whole and resumes its positions reader at restored_through + 1: its state
// comes to hold the session's presence, so twenty more minutes of its clock request no retirement,
// and it counts a receipt for each handled write since the restore and none for the handled write
// the restore brought back that the stream still holds; each handled write since the restore is
// of a key of its own after it, since the bucket keeps one value of each key.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARestoreOfEitherBucketWhileTheOwnerRunsIsReadAsTheRestoreAsks(t *testing.T) {
	w := startWorld(t, 1, snapshotWorld)
	sid := w.sessionIn(t, "ses_returning", 0)
	filler := w.sessionIn(t, "ses_filler", 0)
	w.register(t, sid, ctxN(1), alpha)
	for range 3 {
		fanouttest.PutPresence(t, w.ops, filler, "instance-filler")
	}
	positions, kept := w.positionWriter(t, sid, ctxN(1)), w.positionWriter(t, sid, ctxN(2))
	positions.Write(t, handled(w.notifications, 1))
	kept.Write(t, handled(w.notifications, 1))
	snap := fanouttest.SnapshotBucket(t, w.ops, native.PositionsBucket)
	positions.Write(t, handled(w.notifications, 2))
	kept.Write(t, handled(w.notifications, 2))
	w.startRouter(t, 0, w.config("router"))
	nudge := w.nudger()

	near := protocol.AbsenceLimit - 10*time.Minute
	former := clocktest.New(time.Now())
	cfg := w.config("replica-a")
	cfg.Clock, cfg.CheckpointEvery = former, 100*time.Millisecond
	a := w.activate(t, 1, cfg, 0)
	w.awaitMarker(t, sid, ctxN(1))
	former.Advance(5 * time.Minute)
	testwait.Until(t, "the former owner's state to hold the context's absence clock started", func() (time.Duration, bool) {
		nudge(t)
		got := w.absenceOf(t, sid, ctxN(1))
		return got, got >= 4*time.Minute
	})
	former.Advance(near - 5*time.Minute)
	testwait.Until(t, "the former owner's state to hold the context within ten minutes of the limit", func() (time.Duration, bool) {
		nudge(t)
		got := w.absenceOf(t, sid, ctxN(1))
		return got, got >= near-time.Minute
	})
	a.crash()

	clk := clocktest.New(time.Now())
	cfg = w.config("replica-b")
	cfg.Clock, cfg.CheckpointEvery = clk, 100*time.Millisecond
	owners, _ := w.startOwners(t, 2, cfg, 0)
	before := w.fullCheckpoint(t, 0)
	if before.PresenceSeq == nil || before.PositionsSeq == nil {
		t.Fatalf("the checkpoint names the readers at %v and %v, want both", before.PresenceSeq, before.PositionsSeq)
	}
	clk.Advance(time.Second)

	const presenceIdentity, positionsIdentity = "presence-made-again", "positions-restored"
	fanouttest.RecreateBucket(t, w.ops, native.PresenceBucket, 1, presenceIdentity, "recreate-presence-1")
	presence := fanouttest.PutPresence(t, w.ops, sid, "instance-a")
	fillerLast := presence
	for fillerLast <= *before.PresenceSeq {
		fillerLast = fanouttest.PutPresence(t, w.ops, filler, "instance-filler")
	}
	link := fanouttest.RestoreBucket(t, w.ops, native.PositionsBucket, snap, 1, positionsIdentity, "restore-positions-1")
	positions.Write(t, handled(w.notifications, 3))
	if last := w.positionWriter(t, sid, ctxN(3)).Write(t, handled(w.notifications, 1)); last > *before.PositionsSeq {
		t.Fatalf("the handled writes since the restore end at %d, want at or below the checkpoint's positions position %d", last, *before.PositionsSeq)
	}
	w.positionWriter(t, sid, ctxN(9)).Write(t, func(p *native.NativePosition) { p.Outcome, p.Repeats = native.OutcomeRepeat, 1 })
	clk.Advance(time.Minute)
	testwait.Until(t, "the owner to read both buckets past the writes since their restores", func() (uint64, bool) {
		clk.Advance(200 * time.Millisecond)
		nudge(t)
		c := w.fullCheckpoint(t, 0)
		again := owners[0].Counts().DeliveredAgain
		return again, again >= 1 && c.PresenceSeq != nil && *c.PresenceSeq >= fillerLast
	})
	c := w.fullCheckpoint(t, 0)
	if c.PresenceStreamID != presenceIdentity || c.PositionsStreamID != positionsIdentity {
		t.Errorf("the checkpoint names the readers under %s and %s, want the restored identities %s and %s", c.PresenceStreamID, c.PositionsStreamID, presenceIdentity, positionsIdentity)
	}
	if w.presenceAt(t, sid, ctxN(1)).IsZero() {
		t.Errorf("the owner's state holds no presence of %s, which the new identity holds at %d", sid, presence)
	}
	if got := owners[0].Counts().Receipts; got != 2 {
		t.Errorf("the owner counted %d receipts, want 2: one for each handled write since the restore and none for those through restored_through %d", got, link.RestoredThrough)
	}
	for range 20 {
		clk.Advance(time.Minute)
		time.Sleep(200 * time.Millisecond)
	}
	if requests := w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0)); len(requests) > 0 {
		t.Errorf("the owner requested %d retirements, want none: %s is present", len(requests), sid)
	}
}
