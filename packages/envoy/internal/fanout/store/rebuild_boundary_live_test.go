//go:build natslive

package store_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// An activation commits at least once each checkpoint interval, and keeps its checkpoint at the
// sources its rebuild has decided, while its restore boundary waits for the bucket's values to land,
// on the scan arm and on the read-once arm alike. Partition 1's owner registers context c1, copies
// s1, checkpoints it and stops; the bucket's source is stalled and c1 follows another topic, whose
// value waits in the bucket; ENVOY_MAILBOXES is restored under a new identity. Owner A activates on
// a fake clock: for each of four seconds a source of c1's topic is stored and the clock moves one
// second, one retry interval at a time and each move once A's rebuild waits on the clock, and each
// second the checkpoint names that second's source. Once the next epoch's source, attached after A
// activated, lands the follow, the activation ends with c1's mailbox holding every copy before
// rebuild_complete.
func TestAnActivationCommitsEachSecondWhileItsBoundaryWaits(t *testing.T) {
	for _, row := range []struct {
		name string
		// activate answers the activation's stop and, on the scan arm, its rebuild's boundary as
		// the partition's Seen; router.Owner exposes none.
		activate func(ctx context.Context, conn *nats.Conn, cfg scan.Config) (func(), uint64, error)
	}{
		{"the scan arm", func(ctx context.Context, conn *nats.Conn, cfg scan.Config) (func(), uint64, error) {
			p, err := scan.ActivateRouted(ctx, conn, cfg, 1)
			if err != nil {
				return nil, 0, err
			}
			return p.Close, p.Seen(), nil
		}},
		{"the read-once arm", func(ctx context.Context, conn *nats.Conn, cfg scan.Config) (func(), uint64, error) {
			o, err := router.ActivateOwner(ctx, conn, router.Config{Config: cfg}, 1)
			if err != nil {
				return nil, 0, err
			}
			return o.Close, 0, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			initialClock := fixturePointClock(t)
			o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
				cfg.Clock = initialClock
				return cfg
			})
			ctx := testnats.Context(t)
			o.decideThrough(t, o.c.Register(restoreTopic))
			s1 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s1)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("commit through s1: %v", err)
			}
			notifications := r.streamID(t, bus.Stream)
			point := awaitFixturePoint(t, r, initialClock, s1, r.copyIn(t, mailboxOf(t, o.c.SID, o.c.Ctx), notifications, s1).Sequence)
			o.owner.Close()
			before := r.lastSeq(t, store.ContextRecordsStream)
			o.heads.PauseSource(true)
			followed := make(chan uint64, 1)
			go func() { followed <- o.c.Follow("notifications.team.beta") }()
			testwait.Until(t, "c1's follow to wait in the bucket", func() (uint64, bool) {
				last := r.lastSeq(t, store.ContextRecordsStream)
				return last, last > before
			})
			link := r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")

			fake := clocktest.New(time.Now())
			var firstLogs logtest.Recorder
			conn, proxy := r.rig.ConnectFanout(t, 0)
			cfg := routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))
			cfg.Clock = fake
			cfg.Logger = slog.New(&firstLogs)
			type activation struct {
				stop func()
				seen uint64
				err  error
			}
			activated := make(chan activation, 1)
			// The cleanup never waits for the activation: one still running ends once
			// testnats.Context's cancel, a later cleanup, ends its waits, and one that answers after
			// the test closes its own partition.
			var ending sync.Mutex
			ended := false
			t.Cleanup(func() {
				ending.Lock()
				ended = true
				var late *activation
				select {
				case a := <-activated:
					late = &a
				default:
				}
				ending.Unlock()
				switch {
				case late == nil:
				case late.err != nil:
					t.Logf("A's activation answered after the test ended: %v", late.err)
				default:
					late.stop()
				}
			})
			go func() {
				stop, seen, err := row.activate(ctx, conn, cfg)
				ending.Lock()
				closeOwn := ended && err == nil
				if !ended {
					activated <- activation{stop, seen, err}
				}
				ending.Unlock()
				if closeOwn {
					stop()
				}
			}()
			headKey, err := native.ContextHeadKeySubject(o.c.SID, o.c.Ctx)
			if err != nil {
				t.Fatal(err)
			}
			c1Subject, err := native.ContextSubject(o.c.SID, o.c.Ctx)
			if err != nil {
				t.Fatal(err)
			}
			// followLanded is the sequence the follow's head landed at in ENVOY_NOTIFICATIONS, read at
			// the stream's leader: followed lags the landing by a poll and a send.
			followLanded := func() (uint64, bool) {
				revision := r.lastOn(t, store.ContextRecordsStream, headKey)
				for _, msg := range r.messagesOn(t, bus.Stream, c1Subject) {
					if fanouttest.SourcedRevision(t, msg.Header) >= revision {
						return msg.Sequence, true
					}
				}
				return 0, false
			}
			endedEarly := func(a activation, what string) string {
				checkpoint, ok := r.checkpoint(t, 1)
				boundary := a.seen
				if boundary == 0 && ok {
					boundary = checkpoint.SourceSeq
				}
				follow, landed := followLanded()
				order := "the boundary passed before the follow landed"
				if landed && follow <= boundary {
					order = "the follow landed at or below the boundary, so the boundary did not pass early: the bucket's source was not held back"
				}
				var b strings.Builder
				fmt.Fprintf(&b, "A's activation answered %v before %s: %s; A's boundary %d (Seen %d), its checkpoint %+v (present %t), c1's follow landed at %d (landed %t)",
					a.err, what, order, boundary, a.seen, checkpoint, ok, follow, landed)
				for _, record := range firstLogs.Records() {
					if record.Level >= slog.LevelWarn {
						fmt.Fprintf(&b, "\n%s:", record.Message)
						record.Attrs(func(attr slog.Attr) bool {
							fmt.Fprintf(&b, " %s=%v", attr.Key, attr.Value)
							return true
						})
					}
				}
				return b.String()
			}
			// beforeTheEnd waits until holds holds, and fails the test at once where A's activation
			// answers first, since nothing the activation has ended can make holds hold.
			beforeTheEnd := func(what string, holds func() (string, bool)) {
				t.Helper()
				var answered *activation
				testwait.Until(t, what, func() (string, bool) {
					if len(activated) > 0 {
						a := <-activated
						answered = &a
						return "the activation answered", true
					}
					return holds()
				})
				if answered != nil {
					if answered.err == nil {
						t.Cleanup(answered.stop)
					}
					t.Fatal(endedEarly(*answered, what))
				}
			}
			beforeTheEnd("A's open rebuild in the checkpoint", func() (string, bool) {
				checkpoint, ok := r.checkpoint(t, 1)
				return fmt.Sprintf("%+v", checkpoint.OpenRebuild), ok && checkpoint.OpenRebuild != nil
			})
			point.requireSelected(t, &firstLogs, protocol.Position{StreamID: notifications, Seq: s1}, link.RestoredThrough)
			var sources []uint64
			for second := range 4 {
				src := r.publish(t, restoreTopic, bus.Stream)
				sources = append(sources, src)
				for range time.Second / scan.DefaultRetryEvery {
					at := fake.Now().Add(scan.DefaultRetryEvery)
					beforeTheEnd("A's rebuild to wait on its clock armed for "+at.Format(time.RFC3339Nano), func() (string, bool) {
						armed := fake.Armed()
						return fmt.Sprintf("%v, the fake at %v", armed, fake.Now()), slices.ContainsFunc(armed, at.Equal)
					})
					fake.Advance(scan.DefaultRetryEvery)
				}
				beforeTheEnd(fmt.Sprintf("a commit in second %d through the source at %d", second+1, src), func() (string, bool) {
					checkpoint, ok := r.checkpoint(t, 1)
					return fmt.Sprint(checkpoint.SourceSeq), ok && checkpoint.SourceStreamID == notifications && checkpoint.SourceSeq >= src
				})
			}
			o.heads.PauseSource(false)
			<-followed
			done := testwait.Until(t, "the activation to end once the follow has landed", func() (activation, bool) {
				fake.Advance(time.Second)
				select {
				case a := <-activated:
					return a, true
				default:
					return activation{}, false
				}
			})
			if done.err != nil {
				t.Fatalf("A's activation: %v", done.err)
			}
			t.Cleanup(done.stop)
			want := []string{native.MarkerRegistration, copyAt(notifications, s1), "gap " + native.GapKindStreamReplaced}
			for _, src := range sources {
				want = append(want, copyAt(notifications, src))
			}
			r.requireLog(t, mailboxOf(t, o.c.SID, o.c.Ctx), append(want, native.MarkerRegistration, native.MarkerRebuildComplete)...)
		})
	}
}

// A registration record that a restore of ENVOY_NOTIFICATIONS lost and that lands again gets its
// registration marker at its new position, before rebuild_complete. Partition 1's owner holds
// context c1, copies s1 and checkpoints it; ENVOY_NOTIFICATIONS is snapshotted; context c2 of the
// same session commits its registration, and the owner confirms it, writing its witness as every
// reader's confirmation does, and stores its marker; the bucket's source is stalled and the stream
// is restored from the snapshot, which lacks c2's records, and the next epoch's source lands the
// confirmation again. Owner A activates: the resolver gives c2's registration the position its
// record landed again at, by the witness's row, so c2's mailbox holds its first marker, the marker
// at that position, the stream_replaced marker right after it, as for any context the partition
// applies only in the rebuild, and then rebuild_complete.
func TestALostRegistrationThatLandsAgainGetsItsMarkerBeforeRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	o := confirmingOwnerIn(t, r.world)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	snap := r.snapshot(t, bus.Stream)
	c2 := o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	c2Subject, err := native.ContextSubject(c2.SID, c2.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	o.decideOnThrough(t, c2Subject, c2.CommitRegistration(restoreTopic))
	o.owner.Close()
	o.heads.DetachEpoch()
	r.restore(t, bus.Stream, snap, "notifications-restored", "restore-notifications-1")
	o.heads.AttachNextEpoch()
	again := testwait.Until(t, "c2's confirmed registration to land again", func() (uint64, bool) {
		held := r.messagesOn(t, bus.Stream, c2Subject)
		if len(held) == 0 {
			return 0, false
		}
		return held[len(held)-1].Sequence, true
	})

	conn, proxy := r.rig.ConnectFanout(t, 0)
	p, err := scan.ActivateRouted(ctx, conn, routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL())), 1)
	if err != nil {
		t.Fatalf("activate partition 1 after the restore: %v", err)
	}
	t.Cleanup(p.Close)
	if p.Seen() < again {
		t.Fatalf("the rebuild took the sources through %d, below c2's record landed again at %d", p.Seen(), again)
	}
	r.requireLog(t, mailboxOf(t, c2.SID, c2.Ctx),
		native.MarkerRegistration, native.MarkerRegistration,
		"gap "+native.GapKindStreamReplaced, native.MarkerRegistration, native.MarkerRebuildComplete)
}

// The next owner of a partition whose rebuild has not passed its boundary keeps the boundary and
// the owed markers the checkpoint stores, on the same replica or on another. Partition 1's owner
// copies s1 and checkpoints it; ENVOY_MAILBOXES is snapshotted; the owner copies s2 and stops;
// the stream is restored from the snapshot. Owner A activates; in the first two rows it reads its
// boundary before its first rebuild step, commits it with its open rebuild while it rebuilds, and
// stops before the boundary; then source n is stored.
// The partition's next owner, A again after a restart or B after a takeover, rebuilds to the stored
// boundary: the mailbox holds the stream_replaced marker and the copy of s2 once each, then
// rebuild_complete once, and n's copy only after it. In the last row A takes no commit step: it
// passes its boundary and stores rebuild_complete, and then context c2 of the same session
// registers before B takes the partition over, so B passes the boundary A stored before its
// rebuild_complete, and c2's mailbox, registered above it, holds no rebuild_complete.
func TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers(t *testing.T) {
	for _, row := range []struct {
		name   string
		holder string
		member int
		passed bool
	}{
		{"a restart", holderA, 0, false},
		{"a takeover", holderB, 1, false},
		{"a takeover after rebuild_complete before any commit step", holderB, 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			initialClock := fixturePointClock(t)
			o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
				cfg.Clock = initialClock
				return cfg
			})
			ctx := testnats.Context(t)
			o.decideThrough(t, o.c.Register(restoreTopic))
			mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
			s1 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s1)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatalf("commit through s1: %v", err)
			}
			notifications := r.streamID(t, bus.Stream)
			point := awaitFixturePoint(t, r, initialClock, s1, r.copyIn(t, mailbox, notifications, s1).Sequence)
			snap := r.snapshot(t, native.MailboxStream)
			s2 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s2)
			o.owner.Close()
			link := r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

			var firstLogs logtest.Recorder
			firstConn, firstProxy := r.rig.ConnectFanout(t, 0)
			cfg := routedConfig(holderA, r.rig.KeepPinned(t, firstProxy.URL()))
			cfg.Logger = slog.New(&firstLogs)
			first, stop := activateWith(t, firstConn, cfg, holderA)
			point.requireSelected(t, &firstLogs, protocol.Position{StreamID: notifications, Seq: s1}, link.RestoredThrough)
			if row.passed {
				testwait.Until(t, "A's rebuild to pass its boundary with no commit step", func() (bool, bool) {
					done, err := first.RebuildStep(ctx)
					if err != nil && !errors.Is(err, store.ErrUndecided) {
						t.Fatalf("a step of A's rebuild: %v", err)
					}
					return done, done
				})
				r.requireLog(t, mailbox,
					native.MarkerRegistration, copyAt(notifications, s1),
					"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2), native.MarkerRegistration, native.MarkerRebuildComplete)
			} else {
				// The boundary read beside the steps waits for A's own sync record to land, so the
				// steps can reach the stream's tail first and end the rebuild in the step that takes
				// the boundary. Read first, the boundary leaves steps to take after a commit.
				if err := first.AwaitRebuildBoundary(ctx); err != nil {
					t.Fatalf("A's boundary read: %v", err)
				}
				open := testwait.Until(t, "A's open rebuild to name its boundary in the checkpoint", func() (*listenerwire.FanoutOpenRebuild, bool) {
					done, err := first.RebuildStep(ctx)
					if err != nil && !errors.Is(err, store.ErrUndecided) {
						t.Fatalf("a step of A's rebuild: %v", err)
					}
					if done {
						t.Fatal("A passed its boundary before it committed the boundary")
					}
					if err := first.CommitStep(ctx); err != nil {
						t.Fatalf("A's commit during its rebuild: %v", err)
					}
					checkpoint, ok := r.checkpoint(t, 1)
					return checkpoint.OpenRebuild, ok && checkpoint.OpenRebuild != nil && checkpoint.OpenRebuild.Through != nil
				})
				r.requireBoundaryPastSync(t, "A", *open.Through)
			}
			n := r.publish(t, restoreTopic, bus.Stream)
			stop()
			var later string
			if row.passed {
				c2 := o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
				c2.Register(restoreTopic)
				later = mailboxOf(t, c2.SID, c2.Ctx)
			}

			conn, proxy := r.rig.ConnectFanout(t, row.member)
			next, err := scan.ActivateRouted(ctx, conn, routedConfig(row.holder, r.rig.KeepPinned(t, proxy.URL())), 1)
			if err != nil {
				t.Fatalf("activate partition 1 as %s after A stopped: %v", row.holder, err)
			}
			t.Cleanup(next.Close)
			if next.Seen() >= n {
				t.Fatalf("the next owner's rebuild took the sources through %d, past n, at %d, stored after the boundary's read", next.Seen(), n)
			}
			offerFrom(t, r, next, n)
			r.requireLog(t, mailbox,
				native.MarkerRegistration, copyAt(notifications, s1),
				"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2),
				native.MarkerRegistration, native.MarkerRebuildComplete, copyAt(notifications, n))
			if row.passed {
				r.requireLog(t, later, native.MarkerRegistration)
			}
		})
	}
}

// The restore boundary waits until every value envoy_context_records held at the rebuild's start
// has landed in ENVOY_NOTIFICATIONS, and the wait holds no copy and no gap marker. Partition 1's
// owner holds contexts c1 and c2 of one session, registered, copies s1 to both and checkpoints it,
// and stops. The bucket's source is stalled, and c2 registers again: its commit waits in the
// bucket. ENVOY_MAILBOXES is snapshotted, s2 is stored, and the stream is restored from the
// snapshot. Owner A activates and rebuilds: while the source is stalled it stores the
// stream_replaced marker and copies s2 to both, and passes no boundary. Once the next epoch's
// source, attached after A activated, lands the commit, A reads its boundary and decides c2's new
// registration before rebuild_complete.
func TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile(t *testing.T) {
	r := startRestoreRig(t)
	fake := fixturePointClock(t)
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.Clock = fake
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	c2 := o.heads.Context(o.c.SID, testScope.Scope, testScope.ReadOnly, project, "OTHER")
	c2Subject, err := native.ContextSubject(c2.SID, c2.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	o.decideOnThrough(t, c2Subject, c2.Register(restoreTopic))
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	covered := max(r.lastOn(t, native.MailboxStream, mailboxOf(t, o.c.SID, o.c.Ctx)), r.lastOn(t, native.MailboxStream, mailboxOf(t, c2.SID, c2.Ctx)))
	point := awaitFixturePoint(t, r, fake, s1, covered)
	o.owner.Close()
	c2HeadKey, err := native.ContextHeadKeySubject(c2.SID, c2.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := r.lastOn(t, store.ContextRecordsStream, c2HeadKey)
	o.heads.DetachEpoch()
	registered := make(chan uint64, 1)
	go func() { registered <- c2.Register(restoreTopic) }()
	testwait.Until(t, "c2's new registration to wait in the bucket", func() (uint64, bool) {
		last := r.lastOn(t, store.ContextRecordsStream, c2HeadKey)
		return last, last > before
	})
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	link := r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

	var logs logtest.Recorder
	p := activateEndRows(t, r, holderA, 0, slog.New(&logs))
	point.requireSelected(t, &logs, protocol.Position{StreamID: r.streamID(t, bus.Stream), Seq: s1}, link.RestoredThrough)
	testwait.Until(t, "A's rebuild to reach the stream's tail and wait for its boundary", func() (error, bool) {
		done, err := p.RebuildStep(ctx)
		if done {
			t.Fatal("A passed its boundary while c2's new registration had not landed")
		}
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of A's rebuild: %v", err)
		}
		return err, err != nil
	})
	notifications := r.streamID(t, bus.Stream)
	c1Mailbox, c2Mailbox := mailboxOf(t, o.c.SID, o.c.Ctx), mailboxOf(t, c2.SID, c2.Ctx)
	r.requireLog(t, c1Mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2))
	o.heads.AttachNextEpoch()
	<-registered
	landed, err := r.ops.Leader(bus.Stream).LastBySubject(ctx, bus.Stream, c2Subject)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("c2's sourced head after attaching the next epoch: revision=%d origin=%q",
		fanouttest.SourcedRevision(t, landed.Header), nats.Header(landed.Header).Get("Nats-Stream-Source"))
	testwait.Until(t, "A's rebuild to pass its boundary", func() (bool, bool) {
		done, err := p.RebuildStep(ctx)
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of A's rebuild: %v", err)
		}
		return done, done
	})
	offerFrom(t, r, p, p.Seen()+1)
	t.Logf("A's recovered session %s held=%t", o.c.SID, p.HeldSession(o.c.SID))
	for _, record := range logs.Records() {
		if record.Level >= slog.LevelWarn {
			record.Attrs(func(attr slog.Attr) bool {
				t.Logf("%s: %s=%v", record.Message, attr.Key, attr.Value)
				return true
			})
		}
	}
	r.requireLog(t, c1Mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2), native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireLog(t, c2Mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2),
		native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
}

// A restore boundary passes only once every head value the bucket held has landed, however the
// read of the newest head key is answered. Partition 1's owner registers context c1, copies s1,
// checkpoints it and stops; the bucket's source is paused and c1 follows another topic, whose head
// waits in the bucket above the newest head read so far; ENVOY_MAILBOXES is restored. Owner A
// activates through a proxy that answers each read of the newest head key, in one row "no message"
// while the stream lists head keys, as a leader that cannot load it answers, and in the other the
// older head read before the follow, as a leader that lost its quorum answers from an older prefix.
// A's rebuild does not pass its boundary before its boundary read holds it: the read decides
// nothing, or the owner puts its sync record, which cannot land while the source is paused. Once
// the proxy answers the reads and the source resumes, A passes its boundary at or past the follow.
func TestARebuildBoundaryDoesNotPassAnUnprovedNewestHead(t *testing.T) {
	for _, row := range []struct {
		name  string
		stale bool
	}{
		{"a listed head answers no message", false},
		{"an older head answers while a newer head waits", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRestoreRig(t)
			o := confirmingOwnerIn(t, r.world)
			ctx := testnats.Context(t)
			o.decideThrough(t, o.c.Register(restoreTopic))
			s1 := r.publish(t, restoreTopic, bus.Stream)
			o.decide(t, s1)
			if err := o.owner.CommitStep(ctx); err != nil {
				t.Fatal(err)
			}
			o.owner.Close()
			conn, proxy := r.rig.ConnectFanout(t, 0)
			recorded := proxy.RecordAnswers(fanouttest.MessageGet(store.ContextRecordsStream), lastBySubject(headKeysFilter))
			old, err := (&bus.Client{Conn: conn}).LastBySubject(ctx, store.ContextRecordsStream, headKeysFilter)
			if err != nil {
				t.Fatal(err)
			}
			answers := recorded.Answers()
			if len(answers) != 1 {
				t.Fatalf("the newest-head read recorded %d answers; want one", len(answers))
			}
			o.heads.PauseSource(true)
			followed := make(chan uint64, 1)
			go func() { followed <- o.c.Follow("notifications.team.beta") }()
			key, err := native.ContextHeadKeySubject(o.c.SID, o.c.Ctx)
			if err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the newer head to wait in the bucket", func() (uint64, bool) {
				last := r.lastOn(t, store.ContextRecordsStream, key)
				return last, last > old.Sequence
			})
			r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-head-read")
			var replaced *testnats.ReplacedAnswers
			if row.stale {
				replaced = proxy.StaleAnswers(fanouttest.MessageGet(store.ContextRecordsStream), lastBySubject(headKeysFilter), testnats.UntilReleased, answers[0])
			} else {
				replaced = proxy.NoMessageAnswers(t, fanouttest.MessageGet(store.ContextRecordsStream), lastBySubject(headKeysFilter), testnats.UntilReleased)
			}
			defer replaced.Release()
			syncs := proxy.RecordPublishes(native.ContextSyncKeySubject)
			var logs logtest.Recorder
			cfg := routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))
			cfg.Logger = slog.New(&logs)
			p, _ := activateWith(t, conn, cfg, holderA)
			testwait.Until(t, "the boundary read to hold the rebuild", func() (bool, bool) {
				done, err := p.RebuildStep(ctx)
				if done {
					t.Fatal("the rebuild passed its boundary before the newer head landed")
				}
				if err != nil && !errors.Is(err, store.ErrUndecided) {
					t.Fatal(err)
				}
				held := len(syncs.Publishes()) > 0
				for _, record := range logs.Records() {
					held = held || record.Message == "the owner could not read its restore boundary yet; it reads it again"
				}
				return held, held && errors.Is(err, store.ErrUndecided)
			})
			testwait.Receive(t, "the newest-head answer to be replaced", replaced.Replaced())
			replaced.Release()
			o.heads.PauseSource(false)
			follow := testwait.Receive(t, "the newer head to land", followed)
			testwait.Until(t, "the rebuild to finish once the head can be read and has landed", func() (bool, bool) {
				done, err := p.RebuildStep(ctx)
				if err != nil && !errors.Is(err, store.ErrUndecided) {
					t.Fatal(err)
				}
				return done, done
			})
			if p.Seen() < follow {
				t.Fatalf("the rebuild ended through %d before the newer head at %d", p.Seen(), follow)
			}
		})
	}
}

// A refused put of the sync record holds the restore boundary and rebuild_complete alone, and the
// boundary's wait counts from its start across a takeover. Partition 1's owner registers context
// c1, copies s1, checkpoints it and stops; c1's head key is written again while the bucket's
// source is detached, and the next epoch's source lands only values written after it, so no landed
// head proves that value and only an owner's sync record can; ENVOY_MAILBOXES is restored under a
// new identity. Owner A activates on a fake clock with its puts of h.sync withheld, as a grant
// that refuses them leaves them: it stores the stream_replaced marker, copies s2 and commits it,
// with no boundary in its open rebuild, and once the clock has moved 301 s past the wait's start
// its wait="boundary" series reads at least 300. B takes the partition over with its puts withheld
// too, and its series reads at least 300 at once, since the open rebuild keeps the wait's start.
// Once B's puts go through, B reads its boundary, c1's mailbox holds rebuild_complete after s2's
// copy, and the series reads 0.
func TestARefusedSyncPutHoldsOnlyTheBoundaryWhoseWaitSurvivesATakeover(t *testing.T) {
	r := startRestoreRig(t)
	initialClock := fixturePointClock(t)
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.Clock = initialClock
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	notifications := r.streamID(t, bus.Stream)
	point := awaitFixturePoint(t, r, initialClock, s1, r.copyIn(t, mailbox, notifications, s1).Sequence)
	r1, ok := o.state()
	if !ok || r1.CutStreamID == "" {
		t.Fatalf("the owner holds no resolved registration of c1: %+v", r1)
	}
	o.owner.Close()
	o.heads.DetachEpoch()
	key, err := native.ContextHeadKey(o.c.SID, o.c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	value, err := listenerwire.EncodeCatchup(o.c.Head())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ops.Leader(store.ContextRecordsStream).PutKey(ctx, native.ContextRecordsBucket, key, value); err != nil {
		t.Fatalf("write c1's head key again: %v", err)
	}
	o.heads.AttachNextEpochAfterBucket()
	link := r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")

	fake := clocktest.New(time.Now())
	var firstLogs logtest.Recorder
	a, aWait, _, stopA := activateRefusingSync(t, r, fake, holderA, 0, slog.New(&firstLogs))
	point.requireSelected(t, &firstLogs, protocol.Position{StreamID: notifications, Seq: s1}, link.RestoredThrough)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	testwait.Until(t, "A to copy s2 while its puts of h.sync are refused", func() ([]string, bool) {
		if done, err := stepWithin(t, a); done || err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of A's rebuild while its puts of h.sync are refused: done %t, %v", done, err)
		}
		log := r.mailboxLog(t, mailbox)
		return log, slices.Contains(log, copyAt(notifications, s2))
	})
	if err := a.CommitStep(ctx); err != nil {
		t.Fatalf("A's commit while its boundary waits: %v", err)
	}
	if checkpoint, ok := r.checkpoint(t, 1); !ok || checkpoint.SourceSeq < s2 || checkpoint.OpenRebuild == nil || checkpoint.OpenRebuild.Through != nil || checkpoint.OpenRebuild.WaitSince.IsZero() {
		t.Fatalf("A's commit while its boundary waits is %+v (present %t); want one at or past s2, %d, whose open rebuild names the wait's start and no boundary", checkpoint, ok, s2)
	}
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2))
	fake.Advance(301 * time.Second)
	testwait.Until(t, "A's boundary wait to pass 300 s", func() (float64, bool) {
		fake.Advance(100 * time.Millisecond)
		wait := landingWait(t, aWait, scan.LandingWaitBoundary)
		return wait, wait >= 300
	})
	stopA()

	b, bWait, bHeld, _ := activateRefusingSync(t, r, fake, holderB, 1, nil)
	wait := testwait.Until(t, "B's boundary wait to begin", func() (float64, bool) {
		if done, err := stepWithin(t, b); done || err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of B's rebuild while its puts of h.sync are refused: done %t, %v", done, err)
		}
		fake.Advance(100 * time.Millisecond)
		wait := landingWait(t, bWait, scan.LandingWaitBoundary)
		return wait, wait > 0
	})
	if wait < 300 {
		t.Fatalf("B's boundary wait reads %g s after the takeover; want at least 300, counted from the start A's open rebuild stored", wait)
	}
	testwait.Receive(t, "B's first put of h.sync to reach the proxy", bHeld.Held())
	bHeld.Drop()
	testwait.Until(t, "B to read its boundary once its puts of h.sync go through, and pass it", func() (bool, bool) {
		fake.Advance(100 * time.Millisecond)
		done, err := stepWithin(t, b)
		if err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of B's rebuild: %v", err)
		}
		return done, done
	})
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, copyAt(notifications, s2), native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireMarkerID(t, mailbox, native.FanoutMarker{
		Kind: native.MarkerRegistration, SourceStreamID: r1.CutStreamID, SourceSeq: r1.Cut,
		RegistrationOrigin: r1.RegistrationOrigin, RegistrationRevision: r1.RegistrationRevision,
		NotificationsStreamID: notifications,
		RebuildPlace:          native.RebuildPlaceEnd, RebuildRecoveryIDs: []string{"restore-mailboxes-1"},
	})
	if wait := landingWait(t, bWait, scan.LandingWaitBoundary); wait != 0 {
		t.Fatalf("B's boundary wait reads %g s once B has read its boundary; want 0", wait)
	}
}

func activateStepwise(t *testing.T, r *restoreRig, holder string, member int) (*scan.Partition, func()) {
	t.Helper()
	conn, proxy := r.rig.ConnectFanout(t, member)
	return activateWith(t, conn, routedConfig(holder, r.rig.KeepPinned(t, proxy.URL())), holder)
}

func activateRefusingSync(t *testing.T, r *restoreRig, fake *clocktest.Fake, holder string, member int, logger *slog.Logger) (*scan.Partition, *metrics.Registry, *testnats.Withheld, func()) {
	t.Helper()
	conn, proxy := r.rig.ConnectFanout(t, member)
	held := proxy.Withhold(native.ContextSyncKeySubject, "")
	registry := metrics.New()
	cfg := routedConfig(holder, r.rig.KeepPinned(t, proxy.URL()))
	cfg.Clock = fake
	if logger != nil {
		cfg.Logger = logger
	}
	cfg.LandingWait = registry.NewFixedGauge("envoy_fanout_landing_wait_seconds", "The rig's landing waits.",
		metrics.Label{Name: "partition", Values: []string{"0", "1"}},
		metrics.Label{Name: "wait", Values: []string{scan.LandingWaitStart, scan.LandingWaitBoundary}})
	p, stop := activateWith(t, conn, cfg, holder)
	return p, registry, held, stop
}

func activateWith(t *testing.T, conn *nats.Conn, cfg scan.Config, holder string) (*scan.Partition, func()) {
	t.Helper()
	ctx := testnats.Context(t)
	a, err := scan.ContendRouted(ctx, conn, cfg, 1)
	if err != nil {
		t.Fatalf("contend for partition 1 as %s: %v", holder, err)
	}
	stop := sync.OnceFunc(a.Close)
	t.Cleanup(stop)
	for _, step := range []func(context.Context) error{a.TakeOwnerKey, a.InstallCopyFence, a.InstallMailboxFence, a.InstallControlFence} {
		if err := step(ctx); err != nil {
			t.Fatalf("an acquisition step of partition 1 as %s: %v", holder, err)
		}
	}
	p, err := a.Activate(ctx)
	if err != nil {
		t.Fatalf("activate partition 1 as %s: %v", holder, err)
	}
	if err := p.Start(ctx); err != nil {
		t.Fatalf("start partition 1's owner as %s: %v", holder, err)
	}
	return p, stop
}

func stepWithin(t *testing.T, p *scan.Partition) (bool, error) {
	t.Helper()
	type step struct {
		done bool
		err  error
	}
	stepped := make(chan step, 1)
	go func() {
		done, err := p.RebuildStep(testnats.Context(t))
		stepped <- step{done, err}
	}()
	select {
	case s := <-stepped:
		return s.done, s.err
	case <-time.After(30 * time.Second):
		t.Fatal("a rebuild step has not returned in 30 s: it holds the rebuild's copies")
		return false, nil
	}
}

func landingWait(t *testing.T, registry *metrics.Registry, wait string) float64 {
	t.Helper()
	const name = "envoy_fanout_landing_wait_seconds"
	text := string(registry.Text(name))
	prefix := name + `{partition="1",wait="` + wait + `"} `
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the series %s%s: %v", prefix, value, err)
			}
			return seconds
		}
	}
	t.Fatalf("the registry serves no series %s; it serves:\n%s", prefix, text)
	return 0
}

func offerFrom(t *testing.T, r *restoreRig, p *scan.Partition, from uint64) {
	t.Helper()
	for _, msg := range r.messagesOn(t, bus.Stream, ">") {
		if msg.Sequence < from || msg.Sequence <= p.Seen() {
			continue
		}
		if err := p.Offer(r.storedSource(t, msg.Sequence)); err != nil {
			t.Fatalf("hand the owner the source at %d: %v", msg.Sequence, err)
		}
		if err := p.Turn(testnats.Context(t)); err != nil {
			t.Fatalf("decide the source at %d: %v", msg.Sequence, err)
		}
	}
}

func (r *restoreRig) lastSeq(t *testing.T, stream string) uint64 {
	t.Helper()
	status, err := r.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s at its leader: %v", stream, err)
	}
	return status.LastSequence
}

// These fixtures have one boundary reader, so the sync subject identifies its write bound.
func (r *restoreRig) syncRecord(t *testing.T, who string) uint64 {
	t.Helper()
	msg, err := r.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.ContextSyncSubject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		t.Fatalf("%s's boundary read put no sync record: %s holds no message on %s", who, bus.Stream, native.ContextSyncSubject)
	case err != nil:
		t.Fatalf("read the newest message on %s in %s: %v", native.ContextSyncSubject, bus.Stream, err)
	}
	return msg.Sequence
}

func (r *restoreRig) requireBoundaryPastSync(t *testing.T, who string, through uint64) {
	t.Helper()
	if synced := r.syncRecord(t, who); through < synced {
		t.Fatalf("%s's stored boundary %d lies below its own sync record at %d: the boundary was read before that record landed", who, through, synced)
	}
}

// An owner that lags behind ENVOY_NOTIFICATIONS' tail when a restore comes copies every source up
// to the tail before rebuild_complete. Context c1 follows a topic; owner A copies s1 and
// checkpoints it; ENVOY_MAILBOXES is snapshotted; s2 and s3 are stored, and A has not decided them
// when the stream is restored from the snapshot under a new identity. Owner B recovers: its
// rebuild ends at the stream's tail, at or past s3, so c1's mailbox holds the stream_replaced
// marker, the copies of s2 and s3, and only then rebuild_complete.
func TestALaggingOwnersRebuildRunsToTheStreamsTailBeforeRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	snap := r.snapshot(t, native.MailboxStream)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	s3 := r.publish(t, restoreTopic, bus.Stream)
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if rec.Through < s3 {
		t.Fatalf("the rebuild ends at %d, want at or past the stream's tail when the restore came, %d", rec.Through, s3)
	}
	notifications := r.streamID(t, bus.Stream)
	r.requireLog(t, mailboxOf(t, sid(0), c1),
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced,
		copyAt(notifications, s2), copyAt(notifications, s3),
		native.MarkerRegistration, native.MarkerRebuildComplete)
}

// A registration committed under ENVOY_MAILBOXES' old identity above the partition's checkpoint,
// and another context's first registration, both before the restore, each get their registration
// marker before rebuild_complete, in a restarted owner's recovery. Context c1 follows a topic;
// owner A copies s1 and checkpoints it; ENVOY_MAILBOXES is snapshotted; context c2's registration is
// stored and A stores its marker, which no checkpoint covers; context c3's first registration is
// stored and A has not decided it; the stream is restored from the snapshot, which lacks c2's
// marker. Owner B recovers from the checkpoint: its rebuild decides both registrations, so c2's
// and c3's mailboxes each hold a registration marker and then rebuild_complete, and c1's holds
// rebuild_complete after its stream_replaced marker.
func TestARegistrationAboveTheCheckpointGetsItsMarkerBeforeRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2, c3 := ctxN(1), ctxN(2), ctxN(3)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	atCheckpoint := aArm.State()
	snap := r.snapshot(t, native.MailboxStream)
	r.register(t, aArm, c2, restoreTopic)
	if got := r.mailboxLog(t, mailboxOf(t, sid(0), c2)); !slices.Equal(got, []string{native.MarkerRegistration}) {
		t.Fatalf("before the restore c2's mailbox holds %q, want its registration marker", got)
	}
	first := r.contextRecord(t, sid(0), c3, registrationOf(restoreTopic))
	r.records[first.Seq] = *first.Context
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")

	_, bw := r.owner(t, 1, holderB)
	r.recoverAndRebuild(t, bw, atCheckpoint)
	notifications := r.streamID(t, bus.Stream)
	r.requireLog(t, mailboxOf(t, sid(0), c1),
		native.MarkerRegistration, copyAt(notifications, s1),
		"gap "+native.GapKindStreamReplaced, native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireLog(t, mailboxOf(t, sid(0), c2), native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireLog(t, mailboxOf(t, sid(0), c3), native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
}

// The same registrations, committed before the restore above the source a live owner had reached,
// each get their registration marker before rebuild_complete in the owner's recovery in place.
// Context c1 follows a topic; owner A, on a storage connection that reconnects, copies s1 and
// checkpoints it; ENVOY_MAILBOXES is snapshotted; context c2's registration and context c3's first
// registration are stored, and A has decided neither; ENVOY_MAILBOXES is restored from the snapshot
// while A's connection is held. A recovers in place and rebuilds: c2's and c3's mailboxes each hold
// a registration marker and then rebuild_complete.
func TestARegistrationAboveTheReachedSourceGetsItsMarkerBeforeRebuildCompleteInPlace(t *testing.T) {
	r := startRestoreRig(t)
	a, aConn, aProxy := r.acquireReconnecting(t, 0, config(0, holderA))
	aw := writerOf(t, a, 0)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2, c3 := ctxN(1), ctxN(2), ctxN(3)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	atCheckpoint := aArm.State()
	snap := r.snapshot(t, native.MailboxStream)
	for _, ctx := range []string{c2, c3} {
		src := r.contextRecord(t, sid(0), ctx, registrationOf(restoreTopic))
		r.records[src.Seq] = *src.Context
	}
	r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")
	holdWriter(t, aConn, aProxy)
	ctx := testnats.Context(t)
	if found, err := aw.Restored(ctx); err != nil || !found {
		t.Fatalf("A's writer reports a restore since its last read: %t, %v; want one", found, err)
	}
	rec, err := aw.RecoverInPlace(ctx, protocol.Position{StreamID: r.streamID(t, bus.Stream), Seq: s1})
	if err != nil {
		t.Fatalf("A's recovery in place: %v", err)
	}
	state := atCheckpoint.Clone()
	state.Applied = rec.After
	if err := aw.Rebuild(ctx, rec, r.arm(t, aw, rec.Chain, state)); err != nil {
		t.Fatalf("A's rebuild in place: %v", err)
	}
	for _, c := range []string{c2, c3} {
		r.requireLog(t, mailboxOf(t, sid(0), c), native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
	}
}

// In a rebuild after a restore of ENVOY_MAILBOXES, a registration marker the rebuild stores at the
// registration's own place lands as a new message above restored_through, under an id that takes in
// the rebuild's recovery id, though the restore kept the marker stored there before: a duplicate
// answer naming the kept marker would leave no marker of the pair above restored_through for a
// library to activate on. Context c1 follows a topic; owner A copies s1 and registers context c2,
// storing c2's marker; ENVOY_MAILBOXES is snapshotted with that marker; A registers context c3,
// storing c3's marker, and checkpoints c3's registration; the stream is restored from the snapshot,
// which lacks c3's marker. Owner B recovers: its rebuild starts at or before s1, the source of the
// restored stream's newest copy, and decides both registrations again. c2's mailbox holds the kept
// marker, the stream_replaced marker, then c2's marker at its own place stored anew above
// restored_through under another id, the first registration marker above restored_through, then
// the end-phase marker and rebuild_complete; c3's holds the stream_replaced marker, its marker
// stored once, the end-phase marker and rebuild_complete.
func TestARebuildAfterAMailboxRestoreStoresARegistrationsOwnMarkerAgainAsANewMessage(t *testing.T) {
	r := startRestoreRig(t)
	a, aw, at := fixturePointOwner(t, r)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2, c3 := ctxN(1), ctxN(2), ctxN(3)
	kept, lost := mailboxOf(t, sid(0), c2), mailboxOf(t, sid(0), c3)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s1)
	point := requireFixturePoint(t, r, 0, at, s1, r.copyIn(t, mailboxOf(t, sid(0), c1), r.streamID(t, bus.Stream), s1).Sequence)
	r.register(t, aArm, c2, restoreTopic)
	keptSeqs := registrationMarkerSeqs(t, r, kept)
	if len(keptSeqs) != 1 {
		t.Fatalf("before the restore c2's mailbox holds registration markers at %v, want one", keptSeqs)
	}
	snap := r.snapshot(t, native.MailboxStream)
	r.register(t, aArm, c3, restoreTopic)
	last := aArm.decided[len(aArm.decided)-1]
	commitRecoveryPoint(t, r, a, aw, last)
	checkpoint := requireFixtureCheckpoint(t, r, 0, last, r.lastOn(t, native.MailboxStream, lost))
	point.requireOnly(t, r, 0)
	link := r.restore(t, native.MailboxStream, snap, "mailboxes-restored", "restore-mailboxes-1")
	if *checkpoint.CoveredCopySeq <= link.RestoredThrough {
		t.Fatalf("c3's checkpoint covers %d, want it above the restored mailbox tail %d", *checkpoint.CoveredCopySeq, link.RestoredThrough)
	}

	var logs logtest.Recorder
	cfg := config(0, holderB)
	cfg.Logger = slog.New(&logs)
	b, _, _ := r.acquire(t, 1, cfg)
	bw := writerOf(t, b, 0)
	rec, bArm := r.recoverAndRebuild(t, bw, aArm.State())
	if rec.After.Seq > s1 {
		t.Fatalf("the rebuild starts after %+v, want at or before s1 at %d, the source of the restored stream's newest copy", rec.After, s1)
	}
	point.requireRecovery(t, rec, &logs, link.RestoredThrough)
	requireOwnMarkersStoredAnew(t, r, bArm, link.RestoredThrough, kept, keptSeqs[0], lost)
	r.requireLog(t, kept, native.MarkerRegistration, "gap "+native.GapKindStreamReplaced, native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireLog(t, lost, "gap "+native.GapKindStreamReplaced, native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
}

func requireOwnMarkersStoredAnew(t *testing.T, r *restoreRig, arm *partitionArm, above uint64, kept string, keptSeq uint64, lost string) {
	t.Helper()
	stores := map[string][]uint64{}
	for _, s := range arm.stored {
		if s.write.Kind == protocol.WriteMarker && s.write.Marker == native.MarkerRegistration {
			stores[s.write.Mailbox] = append(stores[s.write.Mailbox], s.seq)
		}
	}
	got := registrationMarkerSeqs(t, r, kept)
	if len(stores[kept]) != 1 || stores[kept][0] <= above || len(got) != 3 || got[0] != keptSeq || got[1] != stores[kept][0] {
		t.Fatalf("the rebuild's stores of c2's marker at its own place answered %v and c2's mailbox holds registration markers at %v; want one store landing above restored_through %d, after the kept marker at %d and before the end-phase marker", stores[kept], got, above, keptSeq)
	}
	msgID := func(seq uint64) string {
		return nats.Header(r.messageAt(t, native.MailboxStream, seq).Header).Get(jetstream.MsgIDHeader)
	}
	if msgID(stores[kept][0]) == msgID(keptSeq) {
		t.Fatalf("c2's marker stored anew at %d has the kept marker's id %s", stores[kept][0], msgID(keptSeq))
	}
	if got := registrationMarkerSeqs(t, r, lost); len(stores[lost]) != 1 || len(got) != 2 || got[0] != stores[lost][0] {
		t.Fatalf("c3's registration markers are at %v after the rebuild's stores answered %v, want its own marker once, then the end-phase marker", got, stores[lost])
	}
}

// After a restore of both streams, each under a new identity, a registration marker the rebuild
// stores at the registration's own place lands as a new message above ENVOY_MAILBOXES'
// restored_through, under an id that takes in the rebuild's recovery ids, though the restore kept
// the marker stored there before. Context c1 follows a topic; owner A copies s1 and registers
// context c2, storing c2's marker; ENVOY_MAILBOXES is snapshotted with that marker; A registers
// context c3, storing c3's marker, and checkpoints c3's registration; ENVOY_NOTIFICATIONS is
// snapshotted with both registrations; both streams are restored from their snapshots under new
// identities. Owner B recovers and decides both registrations again: c2's marker is stored anew
// above restored_through with another id than the kept one, and c3's once, each before the
// end-phase marker.
func TestARebuildAfterARestoreOfBothStreamsStoresAKeptOwnMarkerAgainAsANewMessage(t *testing.T) {
	r := startRestoreRig(t)
	a, aw, at := fixturePointOwner(t, r)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2, c3 := ctxN(1), ctxN(2), ctxN(3)
	kept, lost := mailboxOf(t, sid(0), c2), mailboxOf(t, sid(0), c3)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	commitRecoveryPoint(t, r, a, aw, s1)
	point := requireFixturePoint(t, r, 0, at, s1, r.copyIn(t, mailboxOf(t, sid(0), c1), r.streamID(t, bus.Stream), s1).Sequence)
	r.register(t, aArm, c2, restoreTopic)
	keptSeqs := registrationMarkerSeqs(t, r, kept)
	if len(keptSeqs) != 1 {
		t.Fatalf("before the restore c2's mailbox holds registration markers at %v, want one", keptSeqs)
	}
	mailboxSnap := r.snapshot(t, native.MailboxStream)
	r.register(t, aArm, c3, restoreTopic)
	last := aArm.decided[len(aArm.decided)-1]
	commitRecoveryPoint(t, r, a, aw, last)
	checkpoint := requireFixtureCheckpoint(t, r, 0, last, r.lastOn(t, native.MailboxStream, lost))
	point.requireOnly(t, r, 0)
	notificationsSnap := r.snapshot(t, bus.Stream)
	const recovery = "restore-both-1"
	r.restore(t, bus.Stream, notificationsSnap, "notifications-restored", recovery)
	link := r.restore(t, native.MailboxStream, mailboxSnap, "mailboxes-restored", recovery)
	if *checkpoint.CoveredCopySeq <= link.RestoredThrough {
		t.Fatalf("c3's checkpoint covers %d, want it above the restored mailbox tail %d", *checkpoint.CoveredCopySeq, link.RestoredThrough)
	}

	var logs logtest.Recorder
	cfg := config(0, holderB)
	cfg.Logger = slog.New(&logs)
	b, _, _ := r.acquire(t, 1, cfg)
	bw := writerOf(t, b, 0)
	rec, bArm := r.recoverAndRebuild(t, bw, aArm.State())
	point.requireRecovery(t, rec, &logs, link.RestoredThrough)
	requireOwnMarkersStoredAnew(t, r, bArm, link.RestoredThrough, kept, keptSeqs[0], lost)
}

// registrationMarkerSeqs are the sequences of ENVOY_MAILBOXES that hold a registration marker in
// mailbox, oldest first.
func registrationMarkerSeqs(t *testing.T, r *restoreRig, mailbox string) []uint64 {
	t.Helper()
	var seqs []uint64
	for _, msg := range r.messagesOn(t, native.MailboxStream, mailbox) {
		if nats.Header(msg.Header).Get(native.HeaderMarker) == native.MarkerRegistration {
			seqs = append(seqs, msg.Sequence)
		}
	}
	return seqs
}

// A context first registered after a restore, above the checkpoint and at or below the rebuild's
// boundary, gets rebuild_complete. Context c1 follows a topic; owner A copies s1 and checkpoints
// it; ENVOY_MAILBOXES is restored under a new identity; then context c2's registration is stored.
// Owner B recovers: its boundary is the stream's tail, at or past c2's registration, so c2's
// mailbox holds its registration marker and then rebuild_complete.
func TestAContextFirstRegisteredAfterARestoreGetsRebuildComplete(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1, c2 := ctxN(1), ctxN(2)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")
	src := r.contextRecord(t, sid(0), c2, registrationOf(restoreTopic))
	r.records[src.Seq] = *src.Context

	_, bw := r.owner(t, 1, holderB)
	rec, _ := r.recoverAndRebuild(t, bw, aArm.State())
	if rec.Through < src.Seq {
		t.Fatalf("the rebuild ends at %d, below c2's registration at %d", rec.Through, src.Seq)
	}
	r.requireLog(t, mailboxOf(t, sid(0), c2), native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
}

func TestASecondRestoreBeforeTheBoundaryReplacesTheOpenRebuild(t *testing.T) {
	r := startRestoreRig(t)
	fanouttest.ContextHeads(t, r.ops)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	const first, second = "restore-mailboxes-1", "restore-mailboxes-2"
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored-1", first)

	b, _, proxy := r.acquire(t, 1, config(0, holderB))
	bw := writerOf(t, b, 0)
	ctx := testnats.Context(t)
	rec, err := bw.Recover(ctx)
	if err != nil {
		t.Fatalf("B's recovery: %v", err)
	}
	if open := rec.OpenRebuild(); open == nil || !slices.Equal(open.RecoveryIDs, []string{first}) {
		t.Fatalf("B's open rebuild is %+v, want one that owes restore 1's rebuild_complete", open)
	}
	storeOpenRebuild(t, bw, rec)
	state := aArm.State().Clone()
	state.Applied = rec.After
	bArm := r.arm(t, bw, rec.Chain, state)
	rebuilding, err := bw.StartRebuild(ctx, rec, bArm)
	if err != nil {
		t.Fatalf("B's rebuild start: %v", err)
	}
	before := map[string]uint64{}
	for _, stream := range []string{bus.Stream, native.MailboxStream, store.ContextRecordsStream, fanouttest.StateStream, topology.ControlStream} {
		before[stream] = r.lastSeq(t, stream)
	}
	reads := proxy.RecordAnswers(fanouttest.StreamInfo(bus.Stream), "")
	if err := rebuilding.AwaitBoundary(ctx); err != nil {
		t.Fatalf("B's boundary read: %v", err)
	}
	if open := rec.OpenRebuild(); open == nil || open.Through == nil || *open.Through != before[bus.Stream] {
		t.Fatalf("B's open rebuild is %+v, want the native boundary at %d", open, before[bus.Stream])
	}
	if len(bArm.decided) != 0 || len(bArm.stored) != 0 || len(bArm.owed) != 0 || bArm.State().Applied != rec.After {
		t.Fatalf("B's boundary read processed a source or end phase: decided=%v stored=%v owed=%v applied=%+v, want %+v",
			bArm.decided, bArm.stored, bArm.owed, bArm.State().Applied, rec.After)
	}
	for stream, last := range before {
		if got := r.lastSeq(t, stream); got != last {
			t.Fatalf("B's boundary read wrote %s through %d, want unchanged tail %d", stream, got, last)
		}
	}
	readCount := len(reads.Answers())
	if readCount == 0 {
		t.Fatal("B's boundary read made no native notification stream read")
	}
	c2 := ctxN(2)
	registration := r.contextRecord(t, sid(0), c2, registrationOf(restoreTopic))
	r.records[registration.Seq] = *registration.Context
	if registration.Seq <= rec.Through {
		t.Fatalf("c2's registration is at %d, at or below B's boundary %d", registration.Seq, rec.Through)
	}
	if err := rebuilding.AwaitBoundary(ctx); err != nil {
		t.Fatalf("B's repeated boundary wait: %v", err)
	}
	if rec.Through != before[bus.Stream] || len(reads.Answers()) != readCount {
		t.Fatalf("B read another boundary after c2 registered: through=%d reads=%d, want %d/%d",
			rec.Through, len(reads.Answers()), before[bus.Stream], readCount)
	}
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored-2", second)

	_, cw := r.owner(t, 2, holderC)
	rec, _ = r.recoverAndRebuild(t, cw, aArm.State())
	if open := rec.OpenRebuild(); open == nil || !slices.Equal(open.RecoveryIDs, []string{second}) {
		t.Fatalf("C's open rebuild is %+v, want one that owes restore 2's rebuild_complete alone", open)
	}
	requireRebuildCompletes(t, r, mailbox, second)
	r.requireLog(t, mailbox,
		native.MarkerRegistration, copyAt(r.streamID(t, bus.Stream), s1),
		"gap "+native.GapKindStreamReplaced, "gap "+native.GapKindStreamReplaced,
		native.MarkerRegistration, native.MarkerRebuildComplete)
	r.requireEndMarker(t, aArm, c1, second)
	r.requireLog(t, mailboxOf(t, sid(0), c2), native.MarkerRegistration, native.MarkerRegistration, native.MarkerRebuildComplete)
	requireRebuildCompletes(t, r, mailboxOf(t, sid(0), c2), second)
}

func TestABoundaryReadSurvivesItsCallerAndEndsWithItsOwner(t *testing.T) {
	for _, stopOwner := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop_owner_%t", stopOwner), func(t *testing.T) {
			r := startRestoreRig(t)
			fanouttest.ContextHeads(t, r.ops)
			a, aw := r.owner(t, 0, holderA)
			aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
			r.register(t, aArm, ctxN(1), restoreTopic)
			source := r.processNew(t, aArm, restoreTopic)
			r.commit(t, a, aw, source)
			r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes")
			b, _, proxy := r.acquire(t, 1, config(0, holderB))
			bw := writerOf(t, b, 0)
			ctx := testnats.Context(t)
			rec, err := bw.Recover(ctx)
			if err != nil {
				t.Fatalf("B's recovery: %v", err)
			}
			state := aArm.State().Clone()
			state.Applied = rec.After
			bArm := r.arm(t, bw, rec.Chain, state)
			rebuilding, err := bw.StartRebuild(ctx, rec, bArm)
			if err != nil {
				t.Fatalf("B's rebuild start: %v", err)
			}
			reads := proxy.RecordAnswers(fanouttest.StreamInfo(bus.Stream), "")
			held := proxy.Withhold(fanouttest.StreamInfo(bus.Stream), "")
			defer held.Release()
			cancelled, cancel := context.WithCancel(ctx)
			defer cancel()
			first := make(chan error, 1)
			go func() { first <- rebuilding.AwaitBoundary(cancelled) }()
			testwait.Receive(t, "the native boundary read to reach the proxy", held.Held())
			if stopOwner {
				cause := errors.New("the test ends the boundary's owner")
				stop := b.Abandon(cause)
				if err := testwait.Receive(t, "the boundary wait to end with its owner", first); !errors.Is(err, cause) || !errors.Is(err, store.ErrAbandoned) {
					t.Fatalf("the stopped owner's boundary wait returned %v, want %v", err, stop)
				}
				return
			}
			cancel()
			if err := testwait.Receive(t, "the cancelled caller's boundary wait", first); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled boundary wait returned %v, want context cancellation", err)
			}
			if rec.OpenRebuild().Through != nil || len(bArm.decided) != 0 || len(bArm.stored) != 0 {
				t.Fatalf("the cancelled boundary wait applied progress: open=%+v decided=%v stored=%v",
					rec.OpenRebuild(), bArm.decided, bArm.stored)
			}
			select {
			case <-b.Context().Done():
				t.Fatalf("cancelling the boundary caller stopped its owner: %v", b.Err())
			default:
			}
			next := make(chan error, 1)
			go func() { next <- rebuilding.AwaitBoundary(ctx) }()
			through := r.lastSeq(t, bus.Stream)
			held.Release()
			if err := testwait.Receive(t, "the next caller to take the owner-lifetime boundary", next); err != nil {
				t.Fatalf("the next boundary wait: %v", err)
			}
			if open := rec.OpenRebuild(); open.Through == nil || *open.Through != through {
				t.Fatalf("the resumed boundary wait returned open=%+v, want through %d", open, through)
			}
			if count := len(reads.Answers()); count != 2 {
				t.Fatalf("the boundary used %d notification stream reads, want the landing proof and final tail read once each", count)
			}
			later := r.publish(t, restoreTopic, bus.Stream)
			if err := rebuilding.AwaitBoundary(ctx); err != nil {
				t.Fatalf("the repeated boundary wait: %v", err)
			}
			if rec.Through != through || rec.Through >= later || len(reads.Answers()) != 2 {
				t.Fatalf("the repeated wait read past its boundary: through=%d later=%d reads=%d", rec.Through, later, len(reads.Answers()))
			}
			if err := rebuilding.AwaitBoundary(cancelled); !errors.Is(err, context.Canceled) {
				t.Fatalf("a cancelled caller of the known boundary returned %v, want context cancellation", err)
			}
			if len(bArm.decided) != 0 || len(bArm.stored) != 0 || len(bArm.owed) != 0 || bArm.State().Applied != rec.After {
				t.Fatalf("boundary waits processed a source or end phase: decided=%v stored=%v owed=%v applied=%+v",
					bArm.decided, bArm.stored, bArm.owed, bArm.State().Applied)
			}
		})
	}
}

func TestAnOwnerWithoutARebuildRefusesABoundaryWait(t *testing.T) {
	ctx := testnats.Context(t)
	if err := new(scan.Partition).AwaitRebuildBoundary(ctx); err == nil {
		t.Error("a partition with no rebuild accepted a boundary wait")
	}
	r := startRestoreRig(t)
	fanouttest.ContextHeads(t, r.ops)
	conn, proxy := r.rig.ConnectFanout(t, 0)
	owner, err := router.ActivateOwner(ctx, conn, router.Config{Config: routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))}, 1)
	if err != nil {
		t.Fatalf("activate the routed owner: %v", err)
	}
	t.Cleanup(owner.Close)
	if err := owner.AwaitRebuildBoundary(ctx); err == nil {
		t.Error("a routed owner whose rebuild ended accepted a boundary wait")
	}
}

type gatedBoundaryArm struct {
	*partitionArm
	stopping atomic.Bool
	once     sync.Once
	ended    chan struct{}
	release  chan struct{}
}

func (a *gatedBoundaryArm) BoundaryWait(wait time.Duration) {
	if wait == 0 && a.stopping.Load() {
		a.once.Do(func() { close(a.ended) })
		<-a.release
	}
}

func TestARebuildStopReturnsOnlyOnceItsBoundaryReadHasEnded(t *testing.T) {
	r := startRestoreRig(t)
	fanouttest.ContextHeads(t, r.ops)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	r.register(t, aArm, ctxN(1), restoreTopic)
	source := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, source)
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes")
	b, _, proxy := r.acquire(t, 1, config(0, holderB))
	bw := writerOf(t, b, 0)
	ctx := testnats.Context(t)
	rec, err := bw.Recover(ctx)
	if err != nil {
		t.Fatalf("B's recovery: %v", err)
	}
	state := aArm.State().Clone()
	state.Applied = rec.After
	bArm := &gatedBoundaryArm{partitionArm: r.arm(t, bw, rec.Chain, state), ended: make(chan struct{}), release: make(chan struct{})}
	rebuilding, err := bw.StartRebuild(ctx, rec, bArm)
	if err != nil {
		t.Fatalf("B's rebuild start: %v", err)
	}
	held := proxy.Withhold(fanouttest.StreamInfo(bus.Stream), "")
	defer held.Release()
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- rebuilding.AwaitBoundary(cancelled) }()
	testwait.Receive(t, "the boundary read to reach the proxy", held.Held())
	cancel()
	if err := testwait.Receive(t, "the cancelled boundary wait", first); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled boundary wait returned %v, want context cancellation", err)
	}

	bArm.stopping.Store(true)
	stopping, stopped := make(chan uint64, 1), make(chan struct{})
	go func() {
		stopping <- goroutinetest.ID()
		rebuilding.Stop()
		close(stopped)
	}()
	id := testwait.Receive(t, "Stop to start", stopping)
	testwait.Receive(t, "the boundary read to report its wait as 0 as it ends", bArm.ended)
	testwait.Until(t, "Stop to wait for its boundary read", func() (string, bool) {
		select {
		case <-stopped:
			t.Fatal("Stop returned while its boundary read had not returned")
		default:
		}
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.Contains(trace, "store.(*Rebuilding).Stop(") && strings.Contains(trace, "sync.(*WaitGroup).Wait(")
	})
	close(bArm.release)
	testwait.Receive(t, "Stop once its boundary read has returned", stopped)
	if done, err := rebuilding.Step(ctx); done || err == nil {
		t.Fatalf("a step of the stopped rebuild answered done %t, %v; want an error", done, err)
	}
	if err := b.Err(); err != nil {
		t.Fatalf("stopping the rebuild stopped its owner: %v", err)
	}
}

func TestAPartitionCloseStopsTheBoundaryReadOfARebuildInPlace(t *testing.T) {
	r := startRestoreRig(t)
	registry := metrics.New()
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.LandingWait = registry.NewFixedGauge("envoy_fanout_landing_wait_seconds", "The rig's landing waits.",
			metrics.Label{Name: "partition", Values: []string{"0", "1"}},
			metrics.Label{Name: "wait", Values: []string{scan.LandingWaitStart, scan.LandingWaitBoundary}})
		return cfg
	}, reconnecting()...)
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")
	r.holdRenewedWriter(t, o.conn, o.proxy, 1, holderA, o.owner.Term())
	if began, err := o.owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("the owner's recovery in place after the restore: began %t, %v; want a rebuild", began, err)
	}
	held := o.proxy.Withhold(fanouttest.StreamInfo(bus.Stream), "")
	defer held.Release()
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- o.owner.AwaitRebuildBoundary(cancelled) }()
	testwait.Receive(t, "the rebuild in place's boundary read to reach the proxy", held.Held())
	cancel()
	if err := testwait.Receive(t, "the cancelled boundary wait", first); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled boundary wait returned %v, want context cancellation", err)
	}
	testwait.Until(t, "the rebuild in place's boundary wait to be reported", func() (float64, bool) {
		wait := landingWait(t, registry, scan.LandingWaitBoundary)
		return wait, wait > 0
	})
	o.owner.Close()
	if wait := landingWait(t, registry, scan.LandingWaitBoundary); wait != 0 {
		t.Fatalf("after Partition.Close of a rebuild in place, boundary wait reads %g s; want 0", wait)
	}
}

type unfinishedBoundaryWait struct {
	r     *restoreRig
	fake  *clocktest.Fake
	s2    uint64
	p     *scan.Partition
	waits *metrics.Registry
	held  *testnats.Withheld
	close func()
}

func startUnfinishedBoundaryWait(t *testing.T) unfinishedBoundaryWait {
	t.Helper()
	r := startRestoreRig(t)
	initialClock := fixturePointClock(t)
	o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
		cfg.Clock = initialClock
		return cfg
	})
	ctx := testnats.Context(t)
	o.decideThrough(t, o.c.Register(restoreTopic))
	mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
	s1 := r.publish(t, restoreTopic, bus.Stream)
	o.decide(t, s1)
	if err := o.owner.CommitStep(ctx); err != nil {
		t.Fatalf("commit through s1: %v", err)
	}
	notifications := r.streamID(t, bus.Stream)
	point := awaitFixturePoint(t, r, initialClock, s1, r.copyIn(t, mailbox, notifications, s1).Sequence)
	o.owner.Close()
	o.heads.DetachEpoch()
	key, err := native.ContextHeadKey(o.c.SID, o.c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	value, err := listenerwire.EncodeCatchup(o.c.Head())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ops.Leader(store.ContextRecordsStream).PutKey(ctx, native.ContextRecordsBucket, key, value); err != nil {
		t.Fatalf("write c1's head key again: %v", err)
	}
	o.heads.AttachNextEpochAfterBucket()
	link := r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")

	fake := clocktest.New(time.Now())
	var logs logtest.Recorder
	a, aWait, aHeld, stopA := activateRefusingSync(t, r, fake, holderA, 0, slog.New(&logs))
	point.requireSelected(t, &logs, protocol.Position{StreamID: notifications, Seq: s1}, link.RestoredThrough)
	s2 := r.publish(t, restoreTopic, bus.Stream)
	testwait.Until(t, "A to copy s2 while its puts of h.sync are refused", func() ([]string, bool) {
		if done, err := stepWithin(t, a); done || err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("a step of A's rebuild while its puts of h.sync are refused: done %t, %v", done, err)
		}
		log := r.mailboxLog(t, mailbox)
		return log, slices.Contains(log, copyAt(notifications, s2))
	})
	fake.Advance(301 * time.Second)
	testwait.Until(t, "A's boundary wait to pass 300 s", func() (float64, bool) {
		fake.Advance(100 * time.Millisecond)
		wait := landingWait(t, aWait, scan.LandingWaitBoundary)
		return wait, wait >= 300
	})
	return unfinishedBoundaryWait{r: r, fake: fake, s2: s2, p: a, waits: aWait, held: aHeld, close: stopA}
}

func TestAPartitionCloseAndDrainStopTheBoundaryRead(t *testing.T) {
	t.Run("close_stops_the_read", func(t *testing.T) {
		w := startUnfinishedBoundaryWait(t)
		w.close()
		if wait := landingWait(t, w.waits, scan.LandingWaitBoundary); wait != 0 {
			t.Fatalf("after Partition.Close, boundary wait reads %g s; want 0", wait)
		}
		w.held.Drop()
		testwait.Until(t, "no armed fake-clock timers to remain after Partition.Close", func() ([]time.Time, bool) {
			armed := w.fake.Armed()
			return armed, len(armed) == 0
		})
		w.fake.Advance(time.Minute)
		if wait := landingWait(t, w.waits, scan.LandingWaitBoundary); wait != 0 {
			t.Fatalf("after advancing the clock past Close, boundary wait reads %g s; want 0", wait)
		}
	})

	t.Run("drain_commits_and_stops_the_read", func(t *testing.T) {
		w := startUnfinishedBoundaryWait(t)
		if cp, ok := w.r.checkpoint(t, 1); ok && cp.SourceSeq >= w.s2 {
			t.Fatalf("checkpoint %+v already reached s2=%d before Drain", cp, w.s2)
		}
		if err := w.p.Drain(testnats.Context(t)); err != nil {
			t.Fatalf("Drain while boundary waits: %v", err)
		}
		if err := w.p.Err(); err != nil {
			t.Fatalf("Drain stopped owner: %v", err)
		}
		if wait := landingWait(t, w.waits, scan.LandingWaitBoundary); wait != 0 {
			t.Fatalf("after Partition.Drain, boundary wait reads %g s; want 0", wait)
		}
		if cp, ok := w.r.checkpoint(t, 1); !ok || cp.SourceSeq < w.s2 || cp.OpenRebuild == nil || cp.OpenRebuild.Through != nil {
			t.Fatalf("checkpoint after Drain is %+v (present %t); want SourceSeq >= %d with open rebuild and no boundary", cp, ok, w.s2)
		}
		w.held.Drop()
		w.fake.Advance(time.Minute)
		if wait := landingWait(t, w.waits, scan.LandingWaitBoundary); wait != 0 {
			t.Fatalf("after advancing the clock past Drain, boundary wait reads %g s; want 0", wait)
		}
	})

	t.Run("caller_cancel_leaves_the_read_to_the_next_caller", func(t *testing.T) {
		r := startRestoreRig(t)
		initialClock := fixturePointClock(t)
		o := confirmingOwnerOf(t, r.world, func(cfg scan.Config) scan.Config {
			cfg.Clock = initialClock
			return cfg
		})
		ctx := testnats.Context(t)
		o.decideThrough(t, o.c.Register(restoreTopic))
		mailbox := mailboxOf(t, o.c.SID, o.c.Ctx)
		s1 := r.publish(t, restoreTopic, bus.Stream)
		o.decide(t, s1)
		if err := o.owner.CommitStep(ctx); err != nil {
			t.Fatalf("commit through s1: %v", err)
		}
		notifications := r.streamID(t, bus.Stream)
		awaitFixturePoint(t, r, initialClock, s1, r.copyIn(t, mailbox, notifications, s1).Sequence)
		o.owner.Close()
		r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored", "restore-mailboxes-1")

		conn, proxy := r.rig.ConnectFanout(t, 0)
		registry := metrics.New()
		cfg := routedConfig(holderA, r.rig.KeepPinned(t, proxy.URL()))
		fake := clocktest.New(time.Now())
		cfg.Clock = fake
		cfg.LandingWait = registry.NewFixedGauge("envoy_fanout_landing_wait_seconds", "The rig's landing waits.",
			metrics.Label{Name: "partition", Values: []string{"0", "1"}},
			metrics.Label{Name: "wait", Values: []string{scan.LandingWaitStart, scan.LandingWaitBoundary}})
		a, _ := activateWith(t, conn, cfg, holderA)

		reads := proxy.RecordAnswers(fanouttest.StreamInfo(bus.Stream), "")
		held := proxy.Withhold(fanouttest.StreamInfo(bus.Stream), "")
		defer held.Release()

		cancelled, cancel := context.WithCancel(ctx)
		defer cancel()
		first := make(chan error, 1)
		go func() { first <- a.AwaitRebuildBoundary(cancelled) }()
		testwait.Receive(t, "the partition boundary read to reach the proxy", held.Held())

		cancel()
		if err := testwait.Receive(t, "the cancelled partition boundary wait", first); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled AwaitRebuildBoundary returned %v, want context.Canceled", err)
		}
		if err := a.Err(); err != nil {
			t.Fatalf("cancelling AwaitRebuildBoundary stopped partition owner: %v", err)
		}

		syncs := len(r.messagesOn(t, bus.Stream, native.ContextSyncSubject))
		next := make(chan error, 1)
		go func() { next <- a.AwaitRebuildBoundary(ctx) }()
		held.Release()
		// The read checks the landing of its sync record again only a landing poll later on fake.
		// Moved before that record lands, the check misses it and reads bus.Stream's information
		// again, which the count below takes for a read made again.
		testwait.Until(t, "A's sync record to land in "+bus.Stream, func() (int, bool) {
			n := len(r.messagesOn(t, bus.Stream, native.ContextSyncSubject))
			return n, n > syncs
		})
		fake.AwaitArmedAt(t, "the boundary read's next landing poll", fake.Now().Add(store.HeadLandingPoll))
		fake.Advance(store.HeadLandingPoll)
		if err := testwait.Receive(t, "the next caller to receive the surviving partition boundary", next); err != nil {
			t.Fatalf("next AwaitRebuildBoundary after caller cancel: %v", err)
		}
		if count := len(reads.Answers()); count != 2 {
			t.Fatalf("partition boundary used %d notification stream reads, want 2 (landing proof and tail read): the cancelled caller's read did not survive", count)
		}
		if wait := landingWait(t, registry, scan.LandingWaitBoundary); wait != 0 {
			t.Fatalf("after boundary completed, boundary wait reads %g s; want 0", wait)
		}
	})
}

// A second restore of ENVOY_NOTIFICATIONS during the first one's rebuild stores a second
// stream_replaced marker in each registered mailbox, acknowledged as a new message: each names the
// identity its restore gave the stream, so the two differ in id though both start past the same
// restored_through. Context c1 follows a topic; owner A copies s1 and checkpoints it;
// ENVOY_NOTIFICATIONS is restored under a new identity (restore 1), losing s2; owner B recovers and
// starts its rebuild, which stores restore 1's stream_replaced marker, and stops; the stream is
// restored again from a snapshot taken then (restore 2), whose restored_through equals restore 1's.
// Owner C recovers and rebuilds: c1's mailbox holds both markers, restore 2's naming its own
// identity at the first sequence past restore 1's restored_through.
func TestASecondNotificationsRestoreDuringTheRebuildStoresASecondStreamReplacedMarker(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	snap := r.snapshot(t, bus.Stream)
	r.publish(t, restoreTopic, bus.Stream)
	const first, second = "notifications-restored-1", "notifications-restored-2"
	link1 := r.restore(t, bus.Stream, snap, first, "restore-notifications-1")

	_, bw := r.owner(t, 1, holderB)
	ctx := testnats.Context(t)
	rec, err := bw.Recover(ctx)
	if err != nil {
		t.Fatalf("B's recovery: %v", err)
	}
	state := aArm.State().Clone()
	state.Applied = rec.After
	if _, err := bw.StartRebuild(ctx, rec, r.arm(t, bw, rec.Chain, state)); err != nil {
		t.Fatalf("B's rebuild start: %v", err)
	}
	gap := link1.RestoredThrough + 1
	link2 := r.restore(t, bus.Stream, r.snapshot(t, bus.Stream), second, "restore-notifications-2")
	if link2.RestoredThrough < link1.RestoredThrough {
		t.Fatalf("restore 2's restored_through %d lies below restore 1's %d", link2.RestoredThrough, link1.RestoredThrough)
	}

	_, cw := r.owner(t, 2, holderC)
	r.recoverAndRebuild(t, cw, aArm.State())
	replaced := 0
	for _, entry := range r.mailboxLog(t, mailbox) {
		if entry == "gap "+native.GapKindStreamReplaced {
			replaced++
		}
	}
	if replaced != 2 {
		t.Fatalf("%s holds %d stream_replaced markers, want restore 1's and restore 2's: %q", mailbox, replaced, r.mailboxLog(t, mailbox))
	}
	r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: second, GapFirstSeq: gap})
}

// A retention gap and the stream_replaced gap of one stream identity stand together in one open
// rebuild: after a restore of ENVOY_NOTIFICATIONS whose stream no longer holds the source after the
// mapped checkpoint, both name the identity the restore gave the stream. Context c1 follows a
// topic; owner A copies s1 and checkpoints it; s2 and s3 are stored, and age takes every message
// the stream holds; the stream is snapshotted and restored under a new identity. Owner B recovers:
// the checkpoint stores its open rebuild with both gaps, and c1's mailbox holds the stream_replaced
// marker naming the new identity past the restored tail, and the retention marker after s1, whose
// id names the identity that first stored that position, as every retention marker's does.
func TestARetentionGapAndAStreamReplacedGapOfOneStreamStandTogetherInOneOpenRebuild(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	r.publish(t, restoreTopic, bus.Stream)
	s3 := r.publish(t, restoreTopic, bus.Stream)
	fanouttest.AgeOut(t, r.ops, s3+1)
	old := r.streamID(t, bus.Stream)
	const restored = "notifications-restored"
	link := r.restore(t, bus.Stream, r.snapshot(t, bus.Stream), restored, "restore-notifications-1")

	_, bw := r.owner(t, 1, holderB)
	rec, err := bw.Recover(testnats.Context(t))
	if err != nil {
		t.Fatalf("B's recovery: %v", err)
	}
	storeOpenRebuild(t, bw, rec)
	checkpoint, ok := r.checkpoint(t, 0)
	if !ok || checkpoint.OpenRebuild == nil || len(checkpoint.OpenRebuild.Gaps) != 2 {
		t.Fatalf("partition 0's checkpoint holds the open rebuild %+v, want one with a stream_replaced gap and a retention gap", checkpoint.OpenRebuild)
	}
	for _, gap := range checkpoint.OpenRebuild.Gaps {
		if gap.StreamID != restored {
			t.Fatalf("the open rebuild's %s gap names %s, want the new identity %s", gap.Kind, gap.StreamID, restored)
		}
	}
	state := aArm.State().Clone()
	state.Applied = rec.After
	if err := bw.Rebuild(testnats.Context(t), rec, r.arm(t, bw, rec.Chain, state)); err != nil {
		t.Fatalf("B's rebuild: %v", err)
	}
	r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: restored, GapFirstSeq: link.RestoredThrough + 1})
	r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.GapKindRetention, GapStreamID: old, GapFirstSeq: s1 + 1})
}

// A later restore replaces an open rebuild the partition keeps past its boundary, as a held
// session's position keeps it, and the first restore's rebuild_complete is never owed again.
// Context c1 follows a topic; owner A copies s1 and checkpoints it; ENVOY_MAILBOXES is restored
// under a new identity (restore 1), and snapshotted again before any marker of the rebuild; owner B
// recovers and rebuilds, storing restore 1's rebuild_complete, copies s2, and commits a checkpoint
// past the boundary that still holds the open rebuild. ENVOY_MAILBOXES is restored from the second
// snapshot (restore 2), which lacks restore 1's rebuild_complete. Owner C recovers: its open
// rebuild names restore 2 alone, and c1's mailbox holds restore 2's rebuild_complete and none of
// restore 1's.
func TestALaterRestoreReplacesAnOpenRebuildKeptPastItsBoundary(t *testing.T) {
	r := startRestoreRig(t)
	a, aw := r.owner(t, 0, holderA)
	aArm := r.arm(t, aw, listenerwire.RecoveryChain{}, protocol.State{})
	c1 := ctxN(1)
	mailbox := mailboxOf(t, sid(0), c1)
	r.register(t, aArm, c1, restoreTopic)
	s1 := r.processNew(t, aArm, restoreTopic)
	r.commit(t, a, aw, s1)
	const first, second = "restore-mailboxes-1", "restore-mailboxes-2"
	r.restore(t, native.MailboxStream, r.snapshot(t, native.MailboxStream), "mailboxes-restored-1", first)
	beforeRebuild := r.snapshot(t, native.MailboxStream)

	b, bw := r.owner(t, 1, holderB)
	ctx := testnats.Context(t)
	rec, err := bw.Recover(ctx)
	if err != nil {
		t.Fatalf("B's recovery: %v", err)
	}
	storeOpenRebuild(t, bw, rec)
	state := aArm.State().Clone()
	state.Applied = rec.After
	bArm := r.arm(t, bw, rec.Chain, state)
	if err := bw.Rebuild(ctx, rec, bArm); err != nil {
		t.Fatalf("B's rebuild: %v", err)
	}
	requireRebuildCompletes(t, r, mailbox, first)
	s2 := r.processNew(t, bArm, restoreTopic)
	kept := r.checkpointAt(t, b, bw, s2)
	kept.OpenRebuild = rec.OpenRebuild()
	if kept.OpenRebuild == nil || kept.OpenRebuild.Through == nil || *kept.OpenRebuild.Through >= s2 {
		t.Fatalf("B's open rebuild is %+v, want one whose boundary lies below s2, at %d", kept.OpenRebuild, s2)
	}
	if err := b.Advance(ctx, kept, nil); err != nil {
		t.Fatalf("B's progress past its boundary, keeping its open rebuild: %v", err)
	}
	if err := b.Checkpoint(ctx); err != nil {
		t.Fatalf("B's commit past its boundary, keeping its open rebuild: %v", err)
	}
	r.restore(t, native.MailboxStream, beforeRebuild, "mailboxes-restored-2", second)

	_, cw := r.owner(t, 2, holderC)
	rec, _ = r.recoverAndRebuild(t, cw, bArm.State())
	if open := rec.OpenRebuild(); open == nil || !slices.Equal(open.RecoveryIDs, []string{second}) {
		t.Fatalf("C's open rebuild is %+v, want one that owes restore 2's rebuild_complete alone", open)
	}
	requireRebuildCompletes(t, r, mailbox, second)
}

func storeOpenRebuild(t *testing.T, cw *store.CopyWriter, rec *store.Recovery) {
	t.Helper()
	checkpoint := *rec.Checkpoint
	checkpoint.OpenRebuild = rec.OpenRebuild()
	if err := cw.StoreOpenRebuild(testnats.Context(t), checkpoint); err != nil {
		t.Fatalf("store the open rebuild in the checkpoint: %v", err)
	}
}

func requireRebuildCompletes(t *testing.T, r *restoreRig, mailbox string, recoveryIDs ...string) {
	t.Helper()
	completes := 0
	for _, entry := range r.mailboxLog(t, mailbox) {
		if entry == native.MarkerRebuildComplete {
			completes++
		}
	}
	if completes != len(recoveryIDs) {
		t.Fatalf("%s holds %d rebuild_complete markers, want one of each of %q", mailbox, completes, recoveryIDs)
	}
	for _, id := range recoveryIDs {
		r.requireMarkerID(t, mailbox, native.FanoutMarker{Kind: native.MarkerRebuildComplete, RecoveryID: id})
	}
}

func fixturePointClock(t *testing.T) *clocktest.Fake {
	t.Helper()
	fake := clocktest.Held()
	stop, stopped := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
	go func() {
		defer close(stopped)
		ticks := time.NewTicker(5 * time.Millisecond)
		defer ticks.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticks.C:
				fake.Advance(0)
			}
		}
	}()
	return fake
}

func fixturePointOwner(t *testing.T, r *restoreRig) (*store.Owner, *store.CopyWriter, time.Time) {
	t.Helper()
	fake := &pointClock{at: time.Now()}
	cfg := config(0, holderA)
	cfg.Clock = fake.clock()
	owner, _, _ := r.acquire(t, 0, cfg)
	return owner, writerOf(t, owner, 0), fake.now()
}

type fixtureRecoveryPoint struct {
	key     string
	after   protocol.Position
	covered uint64
}

func requireFixtureCheckpoint(t *testing.T, r *restoreRig, partition uint32, after, covered uint64) listenerwire.FanoutCheckpoint {
	t.Helper()
	checkpoint, ok := r.checkpoint(t, partition)
	source := r.streamID(t, bus.Stream)
	mailboxes, err := r.ops.Leader(native.MailboxStream).StreamStatus(testnats.Context(t), native.MailboxStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || checkpoint.SourceStreamID != source || checkpoint.SourceSeq != after ||
		checkpoint.MailboxStreamID != mailboxes.ID || checkpoint.CoveredCopySeq == nil || *checkpoint.CoveredCopySeq != covered ||
		covered == 0 || covered < mailboxes.FirstSequence || covered > mailboxes.LastSequence {
		t.Fatalf("partition %d's checkpoint is %+v, want %s/%d covering retained %s/%d through %d", partition, checkpoint, source, after, mailboxes.ID, covered, mailboxes.LastSequence)
	}
	return checkpoint
}

func requireFixturePoint(t *testing.T, r *restoreRig, partition uint32, at time.Time, after, covered uint64) fixtureRecoveryPoint {
	t.Helper()
	checkpoint := requireFixtureCheckpoint(t, r, partition, after, covered)
	key := pointKeyOf(partition, checkpoint.MailboxStreamID, checkpoint.SourceStreamID, covered, at)
	point := testwait.Until(t, "the owner's recovery point at "+key, func() (storedPoint, bool) {
		value, ok := r.points(t, partition)[key]
		return value, ok
	})
	if point.Start != after || point.Floor != 0 {
		t.Fatalf("the owner's point %s is %+v, want source start %d and no open-copy floor", key, point, after)
	}
	return fixtureRecoveryPoint{key: key, after: protocol.Position{StreamID: checkpoint.SourceStreamID, Seq: after}, covered: covered}
}

func awaitFixturePoint(t *testing.T, r *restoreRig, fake *clocktest.Fake, after, covered uint64) fixtureRecoveryPoint {
	t.Helper()
	requireFixtureCheckpoint(t, r, 1, after, covered)
	at := fake.Now().Truncate(time.Minute).Add(time.Minute + time.Second)
	fake.Set(at)
	return requireFixturePoint(t, r, 1, at, after, covered)
}

func (p fixtureRecoveryPoint) requireOnly(t *testing.T, r *restoreRig, partition uint32) {
	t.Helper()
	points := r.points(t, partition)
	if point, ok := points[p.key]; !ok || len(points) != 1 || point.Start != p.after.Seq {
		t.Fatalf("partition %d holds points %+v, want only %s starting after %+v", partition, points, p.key, p.after)
	}
}

func (p fixtureRecoveryPoint) requireRecovery(t *testing.T, recovery *store.Recovery, logs *logtest.Recorder, through uint64) {
	t.Helper()
	after, linked := recovery.Chain.Map(p.after.StreamID, p.after.Seq)
	want := protocol.Position{StreamID: recovery.Chain.Identity, Seq: after}
	if !linked || recovery.After != want {
		t.Fatalf("the rebuild starts after %+v, want point %s mapped from %+v to %+v (linked %t)", recovery.After, p.key, p.after, want, linked)
	}
	recovery.LogStart(nil)
	p.requireSelected(t, logs, want, through)
}

func (p fixtureRecoveryPoint) requireSelected(t *testing.T, logs *logtest.Recorder, after protocol.Position, through uint64) {
	t.Helper()
	type selection struct {
		point   string
		after   protocol.Position
		through uint64
	}
	got := testwait.Until(t, "the recovered owner's selected point "+p.key, func() (selection, bool) {
		for _, record := range logs.Records() {
			var selected selection
			found := false
			record.Attrs(func(attr slog.Attr) bool {
				switch attr.Key {
				case "point":
					selected.point = attr.Value.String()
				case "source_stream_id":
					selected.after.StreamID = attr.Value.String()
				case "source_start":
					selected.after.Seq, found = attr.Value.Uint64(), true
				case "restored_through":
					selected.through = attr.Value.Uint64()
				}
				return true
			})
			if found {
				return selected, true
			}
		}
		return selection{}, false
	})
	if got.point != stateSubject(p.key) || got.after != after || got.through != through || p.covered > through {
		t.Fatalf("the recovered owner selected %+v, want point %s after %+v with coverage %d at or below restored tail %d", got, stateSubject(p.key), after, p.covered, through)
	}
}
