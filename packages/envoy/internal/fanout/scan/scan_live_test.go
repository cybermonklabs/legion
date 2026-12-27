//go:build natslive

package scan_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The topics the tests' contexts follow.
const (
	alpha = "notifications.team.alpha"
	beta  = "notifications.team.beta"
	gamma = "notifications.team.gamma"
)

// One replica's arm owns every partition of three, each through its own durable, and copies every
// eligible source into its contexts' mailboxes: the topics each context follows and its session's
// direct mail. It drains, committing each partition's state and checkpoint, and a second replica
// takes every partition over at once, recovers each one's state from envoy_fanout and copies on,
// but commits nothing past its activation: it crashes, its connection closed with no drain, with
// every source it pulled and copied past its committed checkpoint and unacknowledged. A third
// replica takes every partition over once the crashed one's liveness ages out, recovers the same
// state and checkpoint, reads the sources the crashed replica's deliveries hold straight from the
// stream, stores each copy again under its copy id, and copies on. Once each partition's
// checkpoint has passed the last source, every mailbox holds a copy of each eligible source once,
// in source order, and its one registration marker.
func TestTheScanArmCopiesEveryEligibleSourceOnceInOrderAcrossATakeover(t *testing.T) {
	const partitions = 3
	w := startWorld(t, partitions, fanouttest.Options{})
	type mailbox struct {
		sid, ctx string
		topics   []string
		want     []uint64
	}
	s0, s1, s2 := w.sessionIn(t, "ses_take", 0), w.sessionIn(t, "ses_take", 1), w.sessionIn(t, "ses_take", 2)
	boxes := []*mailbox{
		{sid: s0, ctx: ctxN(1), topics: []string{alpha}},
		{sid: s0, ctx: ctxN(2), topics: []string{alpha, beta}},
		{sid: s1, ctx: ctxN(1), topics: []string{beta}},
		{sid: s2, ctx: ctxN(1), topics: []string{alpha}},
	}

	a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitOwned(t, a.Arm, "replica A to own every partition")
	for _, box := range boxes {
		w.register(t, box.sid, box.ctx, box.topics...)
	}
	for _, box := range boxes {
		w.awaitMarker(t, box.sid, box.ctx)
	}
	// publish stores n sources, a topic each context of one or two partitions follows, direct mail
	// of one session and a topic no context follows in turn, keeps each eligible one in its
	// mailboxes' expected copies, and returns the first one's sequence and the last one's.
	publish := func(n int) (first, last uint64) {
		for i := range n {
			switch i % 5 {
			case 0, 1:
				subject := []string{alpha, beta}[i%5]
				last = w.topic(t, subject)
				for _, box := range boxes {
					if slices.Contains(box.topics, subject) {
						box.want = append(box.want, last)
					}
				}
			case 2, 3:
				sid := []string{s0, s1}[i%5-2]
				last = w.directMail(t, sid)
				for _, box := range boxes {
					if box.sid == sid {
						box.want = append(box.want, last)
					}
				}
			case 4:
				last = w.topic(t, gamma)
			}
			if i == 0 {
				first = last
			}
		}
		return first, last
	}

	_, last := publish(15)
	for _, box := range boxes {
		w.awaitCopies(t, "before the takeovers", box.sid, box.ctx, box.want...)
	}
	for p := range uint32(partitions) {
		w.awaitCheckpoint(t, p, last)
	}
	a.drain(t)

	// The second replica commits its activation's checkpoint and none after it.
	cfg := w.config("replica-b")
	cfg.CheckpointEvery = time.Hour
	b := w.startArm(t, 1, cfg)
	w.awaitOwned(t, b.Arm, "replica B to take every partition over once replica A drained")
	first, _ := publish(25)
	for _, box := range boxes {
		w.awaitCopies(t, "after the first takeover", box.sid, box.ctx, box.want...)
	}
	b.crash(t)
	for p := range uint32(partitions) {
		if got := w.checkpoint(t, p); got >= first {
			t.Fatalf("partition %d's checkpoint is at %d when replica B crashed, want it below the sources from %d that B copied", p, got, first)
		}
	}

	c := w.startArm(t, 2, w.config("replica-c"))
	w.awaitOwned(t, c.Arm, "replica C to take every partition over once replica B's liveness aged out")
	_, last = publish(15)
	for p := range uint32(partitions) {
		w.awaitCheckpoint(t, p, last)
	}
	for _, box := range boxes {
		w.requireCopies(t, "across the takeover", box.sid, box.ctx, box.want...)
		fanouttest.RequireMailboxPredecessors(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, box.sid, box.ctx)))
		if got := w.markers(t, box.sid, box.ctx); !slices.Equal(got, []string{native.MarkerRegistration}) {
			t.Fatalf("the mailbox of %s in %s holds the markers %v across the takeover, want its one registration marker", box.sid, box.ctx, got)
		}
	}
}

// A replica's arm reads through one durable for each partition and no other consumer of
// ENVOY_NOTIFICATIONS, keeps no consumer of ENVOY_MAILBOXES, and reads the presence and positions
// buckets only through the reader durables provisioning made, creating none, whatever the
// sessions: with one session's context registered and with twenty-five sessions' across every
// partition, the durables are exactly scan.Durable of each partition, ENVOY_MAILBOXES has no
// consumer, and each bucket's consumers are exactly scan.ReaderDurable of each partition.
func TestTheScanArmKeepsOneDurablePerPartitionWhateverTheSessions(t *testing.T) {
	const partitions = 4
	w := startWorld(t, partitions, fanouttest.Options{})
	a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitOwned(t, a.Arm, "the replica to own every partition")
	var durables, presence, positions []string
	for p := range uint32(partitions) {
		durables = append(durables, scan.Durable(p))
		if want := "envoy-fanout-p" + strconv.Itoa(int(p)); scan.Durable(p) != want {
			t.Fatalf("scan.Durable(%d) = %q, want %q", p, scan.Durable(p), want)
		}
		presence = append(presence, scan.ReaderDurable(native.PresenceBucket, p))
		positions = append(positions, scan.ReaderDurable(native.PositionsBucket, p))
	}
	slices.Sort(durables)
	slices.Sort(presence)
	slices.Sort(positions)
	type objects struct {
		notifications, mailboxes, presence, positions []string
	}
	read := func() objects {
		return objects{
			notifications: w.consumers(t, bus.Stream),
			mailboxes:     w.consumers(t, native.MailboxStream),
			presence:      w.consumers(t, "KV_"+native.PresenceBucket),
			positions:     w.consumers(t, "KV_"+native.PositionsBucket),
		}
	}
	require := func(what string, got objects) {
		t.Helper()
		if !slices.Equal(got.notifications, durables) || len(got.mailboxes) != 0 || !slices.Equal(got.presence, presence) || !slices.Equal(got.positions, positions) {
			t.Fatalf("with %s: ENVOY_NOTIFICATIONS' consumers are %v, ENVOY_MAILBOXES' %v, and the presence and positions buckets' %v and %v; want exactly %v, none, %v and %v",
				what, got.notifications, got.mailboxes, got.presence, got.positions, durables, presence, positions)
		}
	}

	one := w.sessionIn(t, "ses_durables", 0)
	w.register(t, one, ctxN(1), alpha)
	w.awaitMarker(t, one, ctxN(1))
	first := w.topic(t, alpha)
	w.awaitCopies(t, "one session", one, ctxN(1), first)
	require("one session", read())

	many := []string{one}
	for i := range 24 {
		sid := fmt.Sprintf("ses_many_%d", i)
		w.register(t, sid, ctxN(1), alpha)
		many = append(many, sid)
	}
	second := w.topic(t, alpha)
	for _, sid := range many {
		want := []uint64{second}
		if sid == one {
			want = []uint64{first, second}
		}
		w.awaitCopies(t, "twenty-five sessions", sid, ctxN(1), want...)
	}
	require("twenty-five sessions", read())
}

// hardLimit is each stream's byte limit in a test that fills a stream up.
const hardLimit = 1 << 20

// startFull is a world of one partition whose streams hold at most hardLimit bytes each, and
// partition 0's owner running, with adjust's changes to its configuration on that world, nil for
// none.
func startFull(t *testing.T, adjust func(*world, *scan.Config)) (*world, *scan.Partition) {
	t.Helper()
	w := startWorld(t, 1, fanouttest.Options{NotificationsMaxBytes: hardLimit, MailboxesMaxBytes: hardLimit})
	cfg := w.config("replica-a")
	if adjust != nil {
		adjust(w, &cfg)
	}
	return w, w.startPartition(t, 0, cfg, 0)
}

// awaitTaken waits until partition 0's durable has delivered seq, and then for two checkpoint
// intervals, in which the owner decides it and every source before it, stores what it may, and
// commits a checkpoint.
func (w *world) awaitTaken(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("partition 0's durable to deliver %d", seq), func() (uint64, bool) {
		c, err := w.ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, scan.Durable(0))
		if err != nil {
			t.Fatalf("read partition 0's durable: %v", err)
		}
		info, err := c.Info(testnats.Context(t))
		if err != nil {
			t.Fatalf("read partition 0's durable: %v", err)
		}
		return info.Delivered.Stream, info.Delivered.Stream >= seq
	})
	time.Sleep(2 * time.Second)
}

// requireCheckpointBelow fails the test unless partition 0's checkpoint is below seq.
func (w *world) requireCheckpointBelow(t *testing.T, what string, seq uint64) {
	t.Helper()
	if got := w.checkpoint(t, 0); got >= seq {
		t.Fatalf("%s: partition 0's checkpoint is at %d, want it below %d", what, got, seq)
	}
}

// A former owner of partition 0 whose authority pass the copy fence refuses, once a contender of a
// later term has installed its copy fence, stops at that refusal (store.ErrFenceRefused), as the
// delivery-promise model's writerPass stops a process whose term the fence no longer names, rather
// than holding the sources after its last decided one and going on. It writes nothing more: its
// next pass and its next step answer the stop, and neither stores an authority record nor a copy.
// The former owner takes no run, so the test takes its steps, and its pass comes after the fence.
func TestAFormerOwnersAuthorityPassTheCopyFenceRefusesStopsIt(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	a := w.sessionIn(t, "ses_former", 0)
	w.register(t, a, ctxN(1))
	conn, formerProxy := w.rig.ConnectFanout(t, 0)
	former, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, formerProxy, w.config("replica-a")), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as replica-a: %v", err)
	}
	t.Cleanup(former.Close)
	testwait.Until(t, "the former owner to apply the registration", func() ([]string, bool) {
		if err := former.CopyStep(testnats.Context(t)); err != nil {
			t.Fatalf("the former owner's copy step: %v", err)
		}
		got := w.markers(t, a, ctxN(1))
		return got, slices.Equal(got, []string{native.MarkerRegistration})
	})

	nextConn, nextProxy := w.rig.ConnectFanout(t, 1)
	next, err := scan.Contend(testnats.Context(t), nextConn, w.pinnedThrough(t, nextProxy, w.config("replica-b")), 0)
	if err != nil {
		t.Fatalf("contend for partition 0 as replica-b: %v", err)
	}
	t.Cleanup(next.Close)
	if err := next.TakeOwnerKey(testnats.Context(t)); err != nil {
		t.Fatalf("replica-b's owner key: %v", err)
	}
	if err := next.InstallCopyFence(testnats.Context(t)); err != nil {
		t.Fatalf("replica-b's copy fence: %v", err)
	}

	stored := len(w.messagesOn(t, bus.Stream, "notifications.envoy.authority.>"))
	if err := former.Pass(testnats.Context(t)); !errors.Is(err, store.ErrFenceRefused) || !errors.Is(err, bus.ErrWrongLastSequence) {
		t.Fatalf("the former owner's pass after the takeover's copy fence: %v; want the fence's refusal and the owner's stop for it", err)
	}
	if err := former.Err(); !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the former owner after its refused pass: %v; want its stop for the copy fence's refusal", err)
	}
	direct := w.directMail(t, a)
	if err := former.Pass(testnats.Context(t)); !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the stopped former owner's next pass: %v; want its stop", err)
	}
	if err := former.CopyStep(testnats.Context(t)); !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the stopped former owner's next step: %v; want its stop", err)
	}
	if records := w.messagesOn(t, bus.Stream, "notifications.envoy.authority.>"); len(records) != stored {
		t.Fatalf("%d authority messages are stored, want the %d of the former owner's takeover and none of its passes", len(records), stored)
	}
	w.requireCopies(t, fmt.Sprintf("after the former owner stopped, with the direct mail at %d stored", direct), a, ctxN(1))
}

// messageGet is the subject of a stream message get of ENVOY_NOTIFICATIONS: each read an owner
// makes at the stream's leader.
const messageGet = "$JS.API.STREAM.MSG.GET." + bus.Stream

// authorityRead is the start of the body of an owner's read of the first authority record at or
// after seq (bus.Client.NextBySubject), as encoding/json writes it. It ends inside the filter's
// prefix, notifications.envoy.authority., so it matches the read of the record after seq whether
// the read takes the change and pass records through one filter or each through its own.
func authorityRead(seq uint64) string {
	return fmt.Sprintf(`{"seq":%d,"next_by_subj":"notifications.envoy.authority.`, seq)
}

// copyStep is p's copy step, which must succeed.
func copyStep(t *testing.T, p *scan.Partition) {
	t.Helper()
	if err := p.CopyStep(testnats.Context(t)); err != nil {
		t.Fatalf("partition 0's copy step: %v", err)
	}
}

// requireHeld fails the test unless p, partition 0's owner, still holds the source at seq: sid's
// context 1 holds no copy, and a commit step leaves the checkpoint below seq.
func (w *world) requireHeld(t *testing.T, p *scan.Partition, what, sid string, seq uint64) {
	t.Helper()
	w.requireCopies(t, what, sid, ctxN(1))
	if err := p.CommitStep(testnats.Context(t)); err != nil {
		t.Fatalf("%s: partition 0's commit step: %v", what, err)
	}
	w.requireCheckpointBelow(t, what, seq)
}

// (F5) A repository event stored while no pass record is fresh is held, and copied only once a
// read reaches the first pass record after it, the index that pass names and the record the index
// names for acme/widget's key, each by sequence. Before partition 0's pass that read finds no pass
// record, and the event stays held. The pass then stores acme/alpha's record and acme/widget's,
// whose set names the context's project, each after its validation record, the index, and its
// pass record after the pass subject's validation record, which the owner's takeover stored at its
// activation. The get of acme/widget's record answers no message, as a deposed leader or a failed
// load answers it: the event stays held, with no copy and the checkpoint below it. Once that get is
// answered, the event is copied.
func TestAHeldRepositoryEventIsCopiedOnlyOnceAReadReachesThePassRecord(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_pass", 0)
	w.register(t, sid, ctxN(1), contracts.GithubRepositoryPrefix("acme", "widget")+".>")
	subject := contracts.GithubSubject("acme", "widget", "pr")
	event := w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/widget"))})

	conn, proxy := w.rig.ConnectFanout(t, 0)
	p, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, proxy, w.config("replica-a")), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as replica-a: %v", err)
	}
	t.Cleanup(p.Close)
	readAfter := proxy.RecordAnswers(messageGet, authorityRead(event+1))
	testwait.Until(t, "the owner to hold the event and read for the pass record after it", func() (int, bool) {
		copyStep(t, p)
		n := len(readAfter.Answers())
		return n, n > 0
	})
	w.requireHeld(t, p, "with no pass record stored after the event", sid, event)
	if got := w.markers(t, sid, ctxN(1)); !slices.Equal(got, []string{native.MarkerRegistration}) {
		t.Fatalf("the context's mailbox holds markers %q, want its registration marker alone", got)
	}

	w.cipher.answer(project, "acme/alpha", "acme/widget")
	if err := p.Pass(testnats.Context(t)); err != nil {
		t.Fatalf("partition 0's pass: %v", err)
	}
	records := w.messagesOn(t, bus.Stream, "notifications.envoy.authority.>")
	var subjects []string
	var widget uint64
	for _, record := range records {
		kind := "record"
		if len(record.Header[listenerwire.CatchupAuthorityValidationHeader]) > 0 {
			kind = "validation"
		} else if record.Subject == native.AuthorityRecordPrefix+"acme.widget" {
			widget = record.Sequence
		}
		subjects = append(subjects, kind+" "+record.Subject)
	}
	// The first is the term's validation record of the pass subject, which the owner's takeover
	// stored at its activation, after the event and before the pass.
	want := []string{
		"validation " + native.AuthorityPassSubject,
		"validation " + native.AuthorityRecordPrefix + "acme.alpha", "record " + native.AuthorityRecordPrefix + "acme.alpha",
		"validation " + native.AuthorityRecordPrefix + "acme.widget", "record " + native.AuthorityRecordPrefix + "acme.widget",
		"record " + native.AuthorityIndexSubject, "record " + native.AuthorityPassSubject,
	}
	if !slices.Equal(subjects, want) || records[0].Sequence <= event {
		t.Fatalf("the takeover and the pass stored %q from %d, want %q after the event at %d", subjects, records[0].Sequence, want, event)
	}

	noMessage := proxy.NoMessageAnswers(t, messageGet, fmt.Sprintf(`{"seq":%d}`, widget), testnats.UntilReleased)
	copyStep(t, p)
	testwait.Receive(t, "the get of acme/widget's record to answer no message", noMessage.Replaced())
	w.requireHeld(t, p, "with the get of acme/widget's record answering no message", sid, event)

	noMessage.Release()
	copyStep(t, p)
	w.requireCopies(t, "once the read reached the pass record, its index and acme/widget's record", sid, ctxN(1), event)
}

// A partition's restart recovers its newest deciding pass from its checkpoint, with the identities
// of ENVOY_NOTIFICATIONS and ENVOY_CONTROL that pass names (FanoutCheckpoint's pass_stream_id and
// pass_control_stream_id). Partition 0's owner stores a pass, commits a checkpoint past it and
// stops; a GitHub event of acme/widget is stored within the freshness window; a new owner takes the
// partition. With no restore, the recovered pass decides the event, which is copied. Where
// ENVOY_CONTROL took a new identity in place meanwhile, as a restore does, the event is read under
// that identity, the recovered pass names the earlier one and decides nothing: the event is held
// until the new owner's first pass, which decides it. Where the checkpoint holds no ENVOY_CONTROL
// identity, as one written before it was declared, the recovered pass decides nothing either.
func TestARestartAfterAControlStoreRestoreDecidesNothingByItsRecoveredPass(t *testing.T) {
	for _, row := range []struct {
		name                       string
		restore, dropped, wantHeld bool
	}{
		{"a restart with no restore", false, false, false},
		{"a restart after a restore of ENVOY_CONTROL", true, false, true},
		{"a checkpoint written before the field", false, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testnats.Context(t)
			w := startWorld(t, 1, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_restart", 0)
			w.register(t, sid, ctxN(1), contracts.GithubRepositoryPrefix("acme", "widget")+".>")
			w.cipher.answer(project, "acme/widget")
			conn, firstProxy := w.rig.ConnectFanout(t, 0)
			first, err := activatePartition(ctx, conn, w.pinnedThrough(t, firstProxy, w.config("replica-a")), 0)
			if err != nil {
				t.Fatalf("activate partition 0 as replica-a: %v", err)
			}
			if err := first.Pass(ctx); err != nil {
				t.Fatalf("replica-a's pass: %v", err)
			}
			passes := w.messagesOn(t, bus.Stream, native.AuthorityPassSubject)
			pass := passes[len(passes)-1].Sequence
			testwait.Until(t, "replica-a's checkpoint to pass its pass record", func() (uint64, bool) {
				copyStep(t, first)
				if err := first.CommitStep(ctx); err != nil {
					t.Fatalf("replica-a's commit step: %v", err)
				}
				got := w.checkpoint(t, 0)
				return got, got >= pass
			})
			first.Close()
			if row.restore {
				w.takeIdentity(t, topology.ControlStream, "control-restored")
			}
			if row.dropped {
				w.dropPassControlIdentity(t, 0)
			}
			subject := contracts.GithubSubject("acme", "widget", "pr")
			event := w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/widget"))})

			conn, proxy := w.rig.ConnectFanout(t, 1)
			second, err := activatePartition(ctx, conn, w.pinnedThrough(t, proxy, w.config("replica-b")), 0)
			if err != nil {
				t.Fatalf("activate partition 0 as replica-b: %v", err)
			}
			t.Cleanup(second.Close)
			readAfter := proxy.RecordAnswers(messageGet, authorityRead(event+1))
			if !row.wantHeld {
				testwait.Until(t, "the event's copy, decided by the recovered pass", func() ([]uint64, bool) {
					copyStep(t, second)
					if n := len(readAfter.Answers()); n != 0 {
						t.Fatalf("replica-b read for a pass after the event at %d %d times, want the event decided by the recovered pass", event, n)
					}
					got := w.copiedSources(t, sid, ctxN(1))
					return got, slices.Equal(got, []uint64{event})
				})
				return
			}
			testwait.Until(t, "replica-b to hold the event and read for a pass after it", func() (int, bool) {
				copyStep(t, second)
				if got := w.copiedSources(t, sid, ctxN(1)); len(got) != 0 {
					t.Fatalf("replica-b copied the sources %v, want the event at %d held: the recovered pass decided it", got, event)
				}
				n := len(readAfter.Answers())
				return n, n > 0
			})
			w.requireHeld(t, second, "with the recovered pass deciding nothing", sid, event)
			if err := second.Pass(ctx); err != nil {
				t.Fatalf("replica-b's pass: %v", err)
			}
			testwait.Until(t, "the event's copy, decided by replica-b's first pass", func() ([]uint64, bool) {
				copyStep(t, second)
				got := w.copiedSources(t, sid, ctxN(1))
				return got, slices.Equal(got, []uint64{event})
			})
		})
	}
}

// TestACheckpointKeepsTheFieldsThisReleaseDoesNotKnowThroughItsOwnersCommits writes a field this
// release does not know into partition 0's checkpoint between two owners, as a later release that
// declares it would, and requires the next owner's commits each to write it back unchanged
// (listenerwire.FanoutCheckpoint), so a rollback to this release keeps what the later one wrote.
func TestACheckpointKeepsTheFieldsThisReleaseDoesNotKnowThroughItsOwnersCommits(t *testing.T) {
	const name, value = "ends_frontier_at", `{"seq":7,"stream_id":"notifications-a"}`
	ctx := testnats.Context(t)
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unknown", 0)
	w.register(t, sid, ctxN(1), alpha)
	conn, firstProxy := w.rig.ConnectFanout(t, 0)
	first, err := activatePartition(ctx, conn, w.pinnedThrough(t, firstProxy, w.config("replica-a")), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as replica-a: %v", err)
	}
	source := w.topic(t, alpha)
	testwait.Until(t, "replica-a's checkpoint to pass its first source", func() (uint64, bool) {
		copyStep(t, first)
		if err := first.CommitStep(ctx); err != nil {
			t.Fatalf("replica-a's commit step: %v", err)
		}
		got := w.checkpoint(t, 0)
		return got, got >= source
	})
	first.Close()
	fanouttest.AddUnknownCheckpointField(t, w.ops, 0, name, value)

	conn, proxy := w.rig.ConnectFanout(t, 1)
	second, err := activatePartition(ctx, conn, w.pinnedThrough(t, proxy, w.config("replica-b")), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as replica-b: %v", err)
	}
	t.Cleanup(second.Close)
	for commit := 1; commit <= 2; commit++ {
		source := w.topic(t, alpha)
		checkpoint := testwait.Until(t, fmt.Sprintf("replica-b's commit %d to pass the source at %d", commit, source), func() (listenerwire.FanoutCheckpoint, bool) {
			copyStep(t, second)
			if err := second.CommitStep(ctx); err != nil {
				t.Fatalf("replica-b's commit step: %v", err)
			}
			got := fanouttest.LeaderCheckpoint(t, w.ops, 0)
			return got, got.SourceSeq >= source
		})
		if want := (listenerwire.FanoutUnknown{name: value}); !maps.Equal(checkpoint.Unknown, want) {
			t.Fatalf("replica-b's commit %d wrote the fields this release does not know as %v, want %v kept unchanged", commit, checkpoint.Unknown, want)
		}
	}
}

// takeIdentity gives stream the identity identity in place, as the operator, with the test-written
// recovery record a restore writes, naming the identity it held and its last sequence as
// restored_through.
func (w *world) takeIdentity(t *testing.T, stream, identity string) {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	info := s.CachedInfo()
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{
		RecoveryID:       "restore-" + identity,
		PreviousStreamID: info.Config.Metadata[bus.StreamIDMetadataKey],
		StreamID:         identity,
		RestoredThrough:  info.State.LastSeq,
	})
	if err != nil {
		t.Fatalf("encode the test-written recovery record: %v", err)
	}
	cfg := info.Config
	metadata := map[string]string{}
	for key, value := range cfg.Metadata {
		metadata[key] = value
	}
	metadata[bus.StreamIDMetadataKey] = identity
	metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(record)
	cfg.Metadata = metadata
	if _, err := w.ops.JetStream(stream).UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("give %s the identity %s: %v", stream, identity, err)
	}
}

// dropPassControlIdentity rewrites partition's checkpoint without its pass's ENVOY_CONTROL
// identity, as the operator, as a checkpoint written before the field was declared holds it.
func (w *world) dropPassControlIdentity(t *testing.T, partition uint32) {
	t.Helper()
	kv, err := w.ops.JetStream("KV_"+topology.FanoutStateBucket).KeyValue(testnats.Context(t), topology.FanoutStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutStateBucket, err)
	}
	entry, err := kv.Get(testnats.Context(t), listenerwire.CheckpointKey(partition))
	if err != nil {
		t.Fatalf("read partition %d's checkpoint: %v", partition, err)
	}
	var checkpoint map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &checkpoint); err != nil {
		t.Fatalf("read partition %d's checkpoint as JSON: %v", partition, err)
	}
	if _, ok := checkpoint["last_pass_seq"]; !ok {
		t.Fatalf("partition %d's checkpoint %s records no pass", partition, entry.Value())
	}
	delete(checkpoint, "pass_control_stream_id")
	value, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatalf("encode partition %d's checkpoint: %v", partition, err)
	}
	if _, err := kv.Update(testnats.Context(t), listenerwire.CheckpointKey(partition), value, entry.Revision()); err != nil {
		t.Fatalf("rewrite partition %d's checkpoint: %v", partition, err)
	}
}

// decisions are the decisions Config.OnDecided took, from any owner's goroutine.
type decisions struct {
	mu  sync.Mutex
	all []scan.Decision
}

func (d *decisions) take(decision scan.Decision) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.all = append(d.all, decision)
}

// of is each decision taken of the source at seq, in the order taken.
func (d *decisions) of(seq uint64) []scan.Decision {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []scan.Decision
	for _, decision := range d.all {
		if decision.Seq == seq {
			out = append(out, decision)
		}
	}
	return out
}

// A partition owner hands Config.OnDecided each source its core decides once the decision is made,
// with the source, its class, the decision, the core's reason and the contexts the core copies it
// to or withholds it from. A context of a session of partition 1 follows acme/widgets' events and
// acme/gadgets'. An event of acme/widgets stored before any pass record is held for the pass, and
// decided by it. Partition 0's pass reads acme/widgets in the project, so the next event of
// acme/widgets is copied, one of acme/gadgets, which no record lists, is withheld as not in the
// project, and direct mail of the session is copied: one decision each, the held event's after its
// hold.
func TestAnOwnerHandsTheDecisionHookEachSourceItsCoreDecides(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_decided", 1)
	w.register(t, sid, ctxN(1), contracts.GithubRepositoryPrefix("acme", "widgets")+".>", contracts.GithubRepositoryPrefix("acme", "gadgets")+".>")
	var got decisions
	cfg := w.config("replica-a")
	cfg.OnDecided = got.take
	activate := func(partition uint32) *scan.Partition {
		conn, proxy := w.rig.ConnectFanout(t, int(partition))
		p, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), partition)
		if err != nil {
			t.Fatalf("activate partition %d: %v", partition, err)
		}
		t.Cleanup(p.Close)
		return p
	}
	p0, p1 := activate(0), activate(1)
	event := func(repository string) (uint64, string) {
		subject := contracts.GithubSubject("acme", repository, "pr")
		return w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/"+repository))}), subject
	}
	step := func(what string, done func() bool) {
		testwait.Until(t, what, func() (uint64, bool) {
			if err := p1.CopyStep(testnats.Context(t)); err != nil {
				t.Fatalf("partition 1's copy step: %v", err)
			}
			return p1.DecidedThrough(), done()
		})
	}

	held, heldSubject := event("widgets")
	step("partition 1 to take the event stored before any pass", func() bool { return p1.DecidedThrough() >= held })
	w.requireCopies(t, "with no pass record stored", sid, ctxN(1))
	w.cipher.answer(project, "acme/widgets")
	if err := p0.Pass(testnats.Context(t)); err != nil {
		t.Fatalf("partition 0's pass: %v", err)
	}
	authorised, authorisedSubject := event("widgets")
	outside, outsideSubject := event("gadgets")
	direct := w.directMail(t, sid)
	step("partition 1 to copy the direct mail", func() bool { return slices.Contains(w.copiedSources(t, sid, ctxN(1)), direct) })
	w.requireCopies(t, "once partition 1 copied the direct mail", sid, ctxN(1), held, authorised, direct)

	ctx := contextOf(t, sid, ctxN(1))
	copied := []protocol.ContextKey{{Session: sid, Context: ctx}}
	want := map[uint64][]scan.Decision{
		held: {
			{Arm: "scan", Partition: 1, Seq: held, Subject: heldSubject, Family: "github", Decision: "held", Reason: "pass"},
			{Arm: "scan", Partition: 1, Seq: held, Subject: heldSubject, Family: "github", Decision: "copied", Recipients: copied},
		},
		authorised: {{Arm: "scan", Partition: 1, Seq: authorised, Subject: authorisedSubject, Family: "github", Decision: "copied", Recipients: copied}},
		outside: {{Arm: "scan", Partition: 1, Seq: outside, Subject: outsideSubject, Family: "github", Decision: "withheld", Reason: "not_in_project",
			Withheld: []protocol.Withheld{{Source: protocol.Position{StreamID: w.notifications, Seq: outside}, Session: sid, Context: ctx, Reason: "not_in_project"}}}},
		direct: {{Arm: "scan", Partition: 1, Seq: direct, Subject: contracts.AgentSubject(project, sid), Family: "direct", Decision: "copied", Recipients: copied}},
	}
	for _, seq := range []uint64{held, authorised, outside, direct} {
		if taken := got.of(seq); !reflect.DeepEqual(taken, want[seq]) {
			t.Errorf("the hook took the source at %d as\n%+v\nwant\n%+v", seq, taken, want[seq])
		}
	}
}

// A repository event stored while partition 0 had no owner for longer than the freshness window, so
// that no pass record was stored in the window before it, is held in every partition until the
// first pass after it. The new owner of partition 0 takes its standing from the last records its
// validation records prove, and runs that first pass with no wait for its own core, which holds
// the same event: so the event is copied in every partition. A shortened freshness window stands
// for the spec's 60 seconds, so a wait past it on the wall clock stands for an owner gap past 90.
func TestTheFirstPassAfterATakeoverDecidesAnEventEveryPartitionHolds(t *testing.T) {
	const window = 2 * time.Second
	w := startWorld(t, 2, fanouttest.Options{})
	topic := contracts.GithubRepositoryPrefix("acme", "widget") + ".>"
	sids := []string{w.sessionIn(t, "ses_gap", 0), w.sessionIn(t, "ses_gap", 1)}
	w.cipher.answer(project, "acme/widget")
	cfg := w.config("replica-a")
	cfg.FreshnessWindow = window
	a := w.startArm(t, 0, cfg)
	w.awaitOwned(t, a.Arm, "replica A to own every partition")
	for _, sid := range sids {
		w.register(t, sid, ctxN(1), topic)
		w.awaitMarker(t, sid, ctxN(1))
	}
	passes := func() []bus.SubjectMessage {
		var out []bus.SubjectMessage
		for _, msg := range w.messagesOn(t, bus.Stream, native.AuthorityPassSubject) {
			if len(msg.Header[listenerwire.CatchupAuthorityValidationHeader]) == 0 {
				out = append(out, msg)
			}
		}
		return out
	}
	testwait.Until(t, "replica A's first pass", func() (int, bool) { n := len(passes()); return n, n > 0 })
	a.drain(t)
	last := passes()[len(passes())-1]
	if wait := time.Until(last.Time.Add(window + time.Second)); wait > 0 {
		time.Sleep(wait)
	}
	subject := contracts.GithubSubject("acme", "widget", "pr")
	event := w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/widget"))})

	cfg.Holder = "replica-b"
	b := w.startArm(t, 1, cfg)
	w.awaitOwned(t, b.Arm, "replica B to take every partition over")
	for _, sid := range sids {
		w.awaitCopies(t, "once the new owner's first pass decides the held event", sid, ctxN(1), event)
	}
}

// A partition owner the copy fence stops hands back each delivery it holds, so the durable
// delivers them again at once to whoever pulls next, the partition's next owner, rather than after
// its acknowledgement wait (scan.AckWait). Owner A takes a source from the partition's durable and
// commits nothing past it; a contender takes the owner key and installs its copy fence, a later
// message of the durable; A's authority pass is refused, which stops A. The durable's next delivery
// is then one of those A held, again, at or below that source, not the contender's fence version.
func TestAStoppedOwnerHandsBackItsDeliveries(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	ctx := testnats.Context(t)
	conn, formerProxy := w.rig.ConnectFanout(t, 0)
	former, err := activatePartition(ctx, conn, w.pinnedThrough(t, formerProxy, w.config("replica-a")), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as replica-a: %v", err)
	}
	t.Cleanup(former.Close)
	src := w.topic(t, alpha)
	for former.Seen() < src {
		if err := former.CopyStep(ctx); err != nil {
			t.Fatalf("the former owner's copy step: %v", err)
		}
	}
	nextConn, nextProxy := w.rig.ConnectFanout(t, 1)
	next, err := scan.Contend(ctx, nextConn, w.pinnedThrough(t, nextProxy, w.config("replica-b")), 0)
	if err != nil {
		t.Fatalf("contend for partition 0 as replica-b: %v", err)
	}
	t.Cleanup(next.Close)
	if err := next.TakeOwnerKey(ctx); err != nil {
		t.Fatalf("replica-b's owner key: %v", err)
	}
	if err := next.InstallCopyFence(ctx); err != nil {
		t.Fatalf("replica-b's copy fence: %v", err)
	}
	if err := former.Pass(ctx); !errors.Is(err, store.ErrFenceRefused) {
		t.Fatalf("the former owner's pass after the takeover's copy fence: %v; want its stop", err)
	}

	durable, err := w.ops.JetStream(bus.Stream).Consumer(ctx, bus.Stream, scan.Durable(0))
	if err != nil {
		t.Fatalf("open partition 0's durable: %v", err)
	}
	const within = 5 * time.Second
	msg, err := durable.Next(jetstream.FetchMaxWait(within))
	if err != nil {
		t.Fatalf("the durable delivered nothing within %s of the former owner's stop, a sixth of its acknowledgement wait of %s: %v", within, scan.AckWait, err)
	}
	meta, err := msg.Metadata()
	if err != nil {
		t.Fatalf("read the delivery's metadata: %v", err)
	}
	if meta.NumDelivered < 2 || meta.Sequence.Stream > src {
		t.Fatalf("the durable's next delivery is the message at %d, delivered %d times; want one the former owner held, at or below the source at %d, delivered again", meta.Sequence.Stream, meta.NumDelivered, src)
	}
}

// With ENVOY_MAILBOXES full, every source of the partition with a copy waits unsettled, copied
// nowhere, and the checkpoint stays below the first. Once the stream accepts again, every copy is
// stored once, in source order in each mailbox, and the checkpoint passes the last source.
func TestOnceCapacityReturnsEveryWriteStoresInSourceOrder(t *testing.T) {
	w, _ := startFull(t, nil)
	a, b := w.sessionIn(t, "ses_order_a", 0), w.sessionIn(t, "ses_order_b", 0)
	w.register(t, a, ctxN(1), alpha)
	w.register(t, a, ctxN(2))
	w.register(t, b, ctxN(1), alpha)
	for _, box := range [][2]string{{a, ctxN(1)}, {a, ctxN(2)}, {b, ctxN(1)}} {
		w.awaitMarker(t, box[0], box[1])
	}

	w.fillUp(t, native.MailboxStream)
	s1 := w.directMail(t, a)
	s2 := w.topic(t, alpha)
	s3 := w.directMail(t, b)
	s4 := w.directMail(t, a)
	s5 := w.topic(t, alpha)
	w.awaitTaken(t, s5)
	for _, box := range [][2]string{{a, ctxN(1)}, {a, ctxN(2)}, {b, ctxN(1)}} {
		w.requireCopies(t, "with ENVOY_MAILBOXES full", box[0], box[1])
	}
	w.requireCheckpointBelow(t, "with ENVOY_MAILBOXES full", s1)

	w.purgeFiller(t, native.MailboxStream)
	w.awaitCheckpoint(t, 0, s5)
	w.requireCopies(t, "once the stream accepts again", a, ctxN(1), s1, s2, s4, s5)
	w.requireCopies(t, "once the stream accepts again", a, ctxN(2), s1, s4)
	w.requireCopies(t, "once the stream accepts again", b, ctxN(1), s2, s3, s5)
}

// While envoy_context_records' stream refuses a new registration's confirmation for room, the
// partition copies nothing at or past the registration's sourced head: not the topic message the
// new context follows, whose copy depends on the registration, nor the direct mail stored after it,
// to the new context's session or to another session of the partition, whose context, registered
// and confirmed before, follows the same topic. Its checkpoint stays below the head, and its owner
// keeps running: it confirms again each retry interval, commits, and renews its liveness. The test
// holds the owner's pulls back (scan.Config.BeforePull) while it commits the registration and leaves
// its confirmation to the owner, fills the bucket's stream, and stores the topic message and the
// direct mails. Once the bucket's byte limit is raised, the confirmation is stored, the registration
// applies, and every copy follows, in source order.
func TestThePartitionCopiesNothingPastAnUnstoredConfirmation(t *testing.T) {
	var logs logtest.Recorder
	// gate is the channel each pull waits to be closed; waiting hears that a pull waits on one that
	// is not, when the owner has decided every source it took.
	var gate atomic.Pointer[chan struct{}]
	open := make(chan struct{})
	close(open)
	gate.Store(&open)
	waiting := make(chan struct{}, 1)
	w := startWorld(t, 1, fanouttest.Options{})
	cfg := w.config("replica-a")
	cfg.Logger = slog.New(&logs)
	cfg.BeforePull = func(ctx context.Context) error {
		g := *gate.Load()
		select {
		case <-g:
			return nil
		default:
		}
		select {
		case waiting <- struct{}{}:
		default:
		}
		select {
		case <-g:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	p := w.startPartition(t, 0, cfg, 0)
	b := w.sessionIn(t, "ses_confirmed", 0)
	w.register(t, b, ctxN(1), alpha)
	w.awaitMarker(t, b, ctxN(1))
	earlier := w.topic(t, alpha)
	w.awaitCopies(t, "before the new registration", b, ctxN(1), earlier)

	pulls := make(chan struct{})
	gate.Store(&pulls)
	testwait.Receive(t, "the owner's next pull to wait at the gate", waiting)
	a := w.sessionIn(t, "ses_unconfirmed", 0)
	c := w.heads.Context(a, native.ProjectScopePerson, false, contextProjects(t, ctxN(1))...)
	registered := c.CommitRegistration(alpha)
	raise := fanouttest.FillContextRecords(t, w.ops)
	followed := w.topic(t, alpha)
	other := w.directMail(t, b)
	direct := w.directMail(t, a)
	close(pulls)

	headSubject, err := native.ContextHeadKeySubject(a, c.Ctx)
	if err != nil {
		t.Fatalf("the head-key subject of %s/%s: %v", a, c.Ctx, err)
	}
	head := func() (listenerwire.CatchupContextHead, []byte) {
		t.Helper()
		msg, err := w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, headSubject)
		if err != nil {
			t.Fatalf("read %s at its leader: %v", headSubject, err)
		}
		h, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
		if err != nil {
			t.Fatalf("decode the head on %s: %v", headSubject, err)
		}
		return h, msg.Data
	}
	refusals := func() []slog.Record {
		var out []slog.Record
		for _, r := range logs.Records() {
			if !strings.HasPrefix(r.Message, "the owner could not settle a registration's confirmation") {
				continue
			}
			r.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "seq" && attr.Value.Kind() == slog.KindUint64 && attr.Value.Uint64() == registered {
					out = append(out, r)
				}
				return true
			})
		}
		return out
	}
	testwait.Until(t, "the owner to confirm again through two checkpoint intervals and renew its liveness, or a copy at or past the registration", func() (string, bool) {
		r := refusals()
		copiedNew, copiedOther := w.copiedSources(t, a, ctxN(1)), w.copiedSources(t, b, ctxN(1))
		if len(copiedNew) > 0 || len(copiedOther) > 1 {
			return fmt.Sprintf("copies %v and %v", copiedNew, copiedOther), true
		}
		if len(r) < 2 || r[len(r)-1].Time.Sub(r[0].Time) < 2*store.CheckpointEvery {
			return fmt.Sprintf("%d refused confirmations", len(r)), false
		}
		renewed := fanouttest.LastRenewal(t, w.ops, 0)
		return fmt.Sprintf("%d refused confirmations from %s, the liveness renewed at %s", len(r), r[0].Time, renewed), renewed.After(r[0].Time)
	})
	w.requireCopies(t, "while the confirmation waits unstored", a, ctxN(1))
	w.requireCopies(t, "while the confirmation waits unstored", b, ctxN(1), earlier)
	if got := w.markers(t, a, ctxN(1)); len(got) != 0 {
		t.Fatalf("while the confirmation waits unstored, the mailbox of %s holds the markers %v, want none", a, got)
	}
	w.requireCheckpointBelow(t, "while the confirmation waits unstored", registered)
	if err := p.Err(); err != nil {
		t.Fatalf("the owner stopped while the confirmation waited unstored: %v", err)
	}
	if h, value := head(); h.Registration.ID != c.Head().Registration.ID || h.Registration.ContextRetirementPair != nil {
		t.Fatalf("the head on %s is %s while the confirmation waits unstored, want registration %s with no position", headSubject, value, c.Head().Registration.ID)
	}
	refused := refusals()
	var cause string
	refused[0].Attrs(func(attr slog.Attr) bool {
		if attr.Key == "error" {
			cause = attr.Value.String()
		}
		return true
	})
	if !strings.Contains(cause, "maximum bytes exceeded") {
		t.Fatalf("the owner's confirmation was refused with %q, want a refusal at the bucket's byte limit", cause)
	}
	t.Logf("the owner's confirmation of the registration at %d was refused %d times in %s, the first with %q", registered, len(refused), refused[len(refused)-1].Time.Sub(refused[0].Time), cause)

	raise()
	w.awaitCheckpoint(t, 0, direct)
	w.awaitMarker(t, a, ctxN(1))
	w.requireCopies(t, "once the bucket's limit is raised", a, ctxN(1), followed, direct)
	w.requireCopies(t, "once the bucket's limit is raised", b, ctxN(1), earlier, followed, other)
	stream, err := native.RegistrationStream(w.notifications)
	if err != nil {
		t.Fatalf("the registration_stream of %s: %v", w.notifications, err)
	}
	if h, value := head(); h.Registration.ID != c.Head().Registration.ID || h.Registration.ContextRetirementPair == nil || h.Registration.Seq != registered || h.Registration.Stream != stream {
		t.Fatalf("the head on %s is %s once the bucket's limit is raised, want registration %s confirmed at %d in %s", headSubject, value, c.Head().Registration.ID, registered, stream)
	}
}

// A copy that fits under ENVOY_MAILBOXES' byte limit is stored at once, however full the stream:
// the owner holds no copy back short of the limit. The server counts a copy against the limit with
// the Nats-Request-Info header it adds to a write across accounts, as fan-out's storage user's
// are, and removes before it stores the copy. With the stream's room at least the next copy's
// counted size and short of it plus the smallest filler message, direct mail of a session of the
// partition, its next write with no refused write of the partition before it, is copied as soon as
// the owner takes it, and the checkpoint passes it.
func TestACopyThatFitsUnderTheByteLimitIsStoredAtOnce(t *testing.T) {
	var logs logtest.Recorder
	w, _ := startFull(t, func(_ *world, cfg *scan.Config) { cfg.Logger = slog.New(&logs) })
	// Each sequence a copy's header names takes as many digits in the copy of the mail that fits
	// as in the first copy, so both take the same stored size: the sources are past 99 and below
	// 1000, and the mailbox's messages past 9 and below 100.
	for w.topic(t, gamma) < 100 {
	}
	filler := fillerSubject(t, native.MailboxStream)
	for range 10 {
		if _, err := w.writer.Publish(testnats.Context(t), filler, nil); err != nil {
			t.Fatalf("store filler on %s: %v", filler, err)
		}
	}
	fanout, _ := w.rig.ConnectFanout(t, 0)
	bound, probe := fanouttest.RequestInfoBound(t, w.ops, native.MailboxStream, fanout, mailboxOf(t, "ses_probe", ctxN(1)), natsgo.Header{"Probe": []string{"1"}})
	a := w.sessionIn(t, "ses_fits", 0)
	w.register(t, a, ctxN(1))
	w.awaitMarker(t, a, ctxN(1))
	first := w.directMail(t, a)
	w.awaitCopies(t, "with the stream's room", a, ctxN(1), first)
	// The second copy names a copy as its predecessor, as the next one does: the server counts the
	// next copy as it counted the second.
	before := fanouttest.MailboxRoom(t, w.ops)
	second := w.directMail(t, a)
	w.awaitCopies(t, "with the stream's room", a, ctxN(1), first, second)
	size := before - fanouttest.MailboxRoom(t, w.ops)

	// The mail that fits is the partition's next write: every source before it is settled, below
	// the checkpoint, no write of the partition was refused, and the mailbox holds every copy owed
	// before it.
	w.awaitCheckpoint(t, 0, second)
	room := size + bound
	slack, smallest := bound-probe, fanouttest.SmallestFiller(filler)
	t.Logf("the next copy stores %d bytes, and the server adds at most %d bytes to it (%d to the probe): the room is %d, %d above the probe's count", size, bound, probe, room, slack)
	if slack >= smallest {
		t.Fatalf("the room is %d bytes above the probe's count, not short of the smallest filler message's %d", slack, smallest)
	}
	fanouttest.FillMailboxesTo(t, w.ops, w.writer, filler, room)
	w.requireCopies(t, "with the stream filled to the next copy's size", a, ctxN(1), first, second)
	if n := fanouttest.RefusedWrites(logs.Records()); n != 0 {
		t.Fatalf("partition 0 refused %d writes before the mail that fits, want none", n)
	}
	fits := w.directMail(t, a)
	w.awaitTaken(t, fits)
	w.requireCopies(t, "once the owner took the mail that fits", a, ctxN(1), first, second, fits)
	if got := w.checkpoint(t, 0); got < fits {
		t.Fatalf("partition 0's checkpoint is at %d once the owner took the mail that fits, want it at %d or past", got, fits)
	}
	if got := fanouttest.MailboxRoom(t, w.ops); got != bound {
		t.Fatalf("%s has room for %d bytes after the copy, want %d: the copy's stored size is not the second copy's %d", native.MailboxStream, got, bound, size)
	}
}

// While ENVOY_NOTIFICATIONS refuses partition 0's authority change record, which a pass owes for a
// repository Cipher now answers, direct mail of a session of the partition, stored after that
// refusal, is not copied, through several passes the stream refuses. The operator's message size
// limit, at least the size the server counts of a direct mail and short of it plus the smallest
// message, below the record's, stands for any refusal of a control write while sources are
// stored. Once the limit is back, the change record stores, and only then the direct mail's copy.
func TestThePartitionCopiesNothingPastAnUnstoredAuthorityChange(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	w.startPartition(t, 0, w.config("replica-a"), 0)
	a := w.sessionIn(t, "ses_control", 0)
	w.register(t, a, ctxN(1))
	w.awaitMarker(t, a, ctxN(1))
	earlier := w.directMail(t, a)
	w.awaitCopies(t, "the earlier direct mail's copy", a, ctxN(1), earlier)
	reply, err := w.ops.Conn(bus.Stream).RequestWithContext(testnats.Context(t), fanouttest.MessageGet(bus.Stream), []byte(fanouttest.SeqRead(earlier)))
	if err != nil {
		t.Fatalf("read the earlier direct mail: %v", err)
	}
	var stored struct {
		Message struct{ Hdrs, Data []byte } `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &stored); err != nil || stored.Message.Data == nil {
		t.Fatalf("the earlier direct mail reads %s (%v), want its message", reply.Data, err)
	}

	probeSubject := contracts.AgentSubject(project, "ses_probe")
	bound, probe := fanouttest.RequestInfoBound(t, w.ops, bus.Stream, w.writer.Conn(), probeSubject, nil)
	limit := int64(len(stored.Message.Hdrs)+len(stored.Message.Data)) + bound
	slack, smallest := bound-probe, fanouttest.SmallestFiller(probeSubject)
	t.Logf("a direct mail stores %d bytes, and the server adds at most %d bytes to it (%d to the probe): the limit is %d, %d above the probe's count", len(stored.Message.Hdrs)+len(stored.Message.Data), bound, probe, limit, slack)
	if slack >= smallest {
		t.Fatalf("the limit is %d bytes above the probe's count, not short of the smallest message's %d", slack, smallest)
	}
	restore := fanouttest.LimitNotificationsMessageSize(t, w.ops, int32(limit))
	// The read after the new answer is a pass's that owes the change record; the read after that
	// comes once that pass's refusal has returned.
	reads := w.cipher.answer(project, "acme/widgets")
	w.cipher.awaitReads(t, project, reads+2)
	direct := w.directMail(t, a)
	w.awaitTaken(t, direct)
	w.cipher.awaitReads(t, project, reads+5)
	w.requireCopies(t, "while the authority change waits unstored", a, ctxN(1), earlier)
	if changes := w.messagesOn(t, bus.Stream, native.AuthorityRecordPrefix+">"); len(changes) != 0 {
		t.Fatalf("%d authority change records are stored past the message size limit, want none", len(changes))
	}
	w.requireCheckpointBelow(t, "while the authority change waits unstored", direct)

	restore()
	w.awaitCopies(t, "once the stream takes the change record", a, ctxN(1), earlier, direct)
	if changes := w.messagesOn(t, bus.Stream, native.AuthorityRecordPrefix+">"); len(changes) == 0 {
		t.Fatalf("the direct mail was copied with the authority change still unstored")
	}
	w.awaitCheckpoint(t, 0, direct)
}

// A partition owner whose copy-fence refresh ENVOY_NOTIFICATIONS refuses for room keeps running,
// copying and committing: the copy-fence version it holds stays valid, its copies go to
// ENVOY_MAILBOXES under its mailbox fence, and its checkpoints to envoy_fanout, so the refresh waits,
// made again each retry interval, beside them. Partition 1's owner runs on a fake clock with a Batch
// of 4, and the test holds its pulls back (scan.Config.BeforePull) while it stores a backlog of 100
// direct mails, fills ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES keeping room, and moves the fake clock
// past the refresh interval, so the refresh's store of the copy fence is refused for room. Then it
// lets the pulls go: while the refresh waits, the owner copies the whole backlog, in order, in
// batches of four, its checkpoint passes the backlog's last mail, it renews its liveness, and it
// keeps running, the copy fence's newest version still the one it held. Once the operator lifts
// ENVOY_NOTIFICATIONS' byte limit (fanouttest.LiftNotificationsByteLimit), which keeps the stream's
// refusal of deletes and purges, the refresh lands: the copy fence's newest version is the owner's,
// of its term, past the one it held.
func TestACopyFenceRefreshRefusedForRoomLeavesItsOwnerCopying(t *testing.T) {
	const partition, batch, mails = 1, 4, 100
	w := startWorld(t, 2, fanouttest.Options{NotificationsMaxBytes: hardLimit, MailboxesMaxBytes: hardLimit})
	sid := w.sessionIn(t, "ses_refused_refresh", partition)
	w.register(t, sid, ctxN(1))
	fake := clocktest.New(time.Now())
	var logs logtest.Recorder
	// gate is the channel each pull waits to be closed: a closed one lets the pulls go.
	var gate atomic.Pointer[chan struct{}]
	open := make(chan struct{})
	close(open)
	gate.Store(&open)
	cfg := w.config("replica-refused")
	cfg.Clock, cfg.Logger, cfg.FenceRefreshEvery, cfg.Batch = fake, slog.New(&logs), time.Hour, batch
	cfg.BeforePull = func(ctx context.Context) error {
		select {
		case <-*gate.Load():
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	p := w.startPartition(t, 0, cfg, partition)
	w.awaitMarker(t, sid, ctxN(1))
	pulls := make(chan struct{})
	gate.Store(&pulls)
	copyFence := func() bus.SubjectMessage {
		return fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(partition))
	}
	held := copyFence().Sequence

	backlog := make([]uint64, mails)
	for i := range backlog {
		backlog[i] = w.directMail(t, sid)
	}
	w.fillUp(t, bus.Stream)
	fake.Advance(cfg.FenceRefreshEvery)
	testwait.Until(t, "the owner's refresh to be refused for room, or the owner to stop", func() (bool, bool) {
		refused := slices.ContainsFunc(logs.Records(), func(r slog.Record) bool { return strings.Contains(r.Message, "refused for room") })
		return refused, refused || p.Err() != nil
	})
	if err := p.Err(); err != nil {
		t.Fatalf("the owner stopped at its refresh refused for room: %v", err)
	}
	if got := len(w.copiedSources(t, sid, ctxN(1))); got > batch {
		t.Fatalf("the owner copied %d of its backlog before its refresh was refused, want at most the %d one pull under way may take", got, batch)
	}
	refusedAt := w.checkpoint(t, partition)
	livenessKey := fanouttest.LivenessSubject(store.LivenessKey(partition))
	renewal := func() (time.Time, bool) {
		msg, err := w.ops.Leader(fanouttest.LivenessStream).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, livenessKey)
		return msg.Time, err == nil
	}
	renewed, ok := renewal()
	if !ok {
		t.Fatalf("the owner's liveness key is gone when its refresh is refused for room")
	}

	close(pulls)
	last := backlog[len(backlog)-1]
	testwait.WithinPolling(t, 60*time.Second, 100*time.Millisecond, "the backlog's copies and a checkpoint past it while the refresh waits for room", func() bool {
		fake.Advance(cfg.RetryEvery)
		return slices.Equal(w.copiedSources(t, sid, ctxN(1)), backlog) && w.checkpoint(t, partition) >= last
	})
	if err := p.Err(); err != nil {
		t.Fatalf("the owner stopped while its refresh waited for room: %v", err)
	}
	if now := copyFence().Sequence; now != held {
		t.Fatalf("the copy fence's newest version is at %d once the owner copied and committed its backlog, want the one it held while its refresh waits, at %d", now, held)
	}
	t.Logf("while the refresh waited for room the checkpoint went from %d to %d, past the backlog's last mail at %d", refusedAt, w.checkpoint(t, partition), last)
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "a renewal of the owner's liveness while the refresh waits for room, its key kept", func() bool {
		fake.Advance(cfg.RetryEvery)
		at, ok := renewal()
		return ok && at.After(renewed)
	})
	if now := copyFence().Sequence; now != held {
		t.Fatalf("the copy fence's newest version is at %d once the owner renewed its liveness, want the one it held while its refresh waits, at %d", now, held)
	}

	fanouttest.LiftNotificationsByteLimit(t, w.ops)
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "the refresh to land once ENVOY_NOTIFICATIONS has room", func() bool {
		fake.Advance(cfg.RetryEvery)
		return copyFence().Sequence > held
	})
	version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](copyFence().Data)
	if err != nil {
		t.Fatalf("the copy fence's newest version: %v", err)
	}
	if version.Term != p.Term() || version.Holder != cfg.Holder {
		t.Fatalf("the copy fence's newest version is %+v, want the owner's, term %d of %s", version, p.Term(), cfg.Holder)
	}
	if err := p.Err(); err != nil {
		t.Fatalf("the owner stopped once its refresh landed: %v", err)
	}
}

// With ENVOY_MAILBOXES full and a Batch of 4, twelve direct mails of a session of the partition
// each wait unsettled: the owner holds at most four decided sources unsettled at once, pulls no
// further source while it holds four, so its durable delivers nothing past the fourth mail, and its
// counts name four as the partition's most. Its timed window reads four, and so does the next, which
// it holds four through. Once the stream accepts again, every copy is stored once, in source order,
// the checkpoint passes the last mail, and a window reads no source above it.
func TestAPartitionHoldsAtMostBatchSourcesUnsettled(t *testing.T) {
	const batch, mails = 4, 12
	w, p := startFull(t, func(_ *world, cfg *scan.Config) {
		cfg.Batch = batch
		// One pass, on taking the partition, so the stream's sources are the test's alone.
		cfg.Authority.PassEvery = time.Hour
	})
	a := w.sessionIn(t, "ses_window", 0)
	registered := w.register(t, a, ctxN(1))
	w.awaitMarker(t, a, ctxN(1))
	w.awaitCheckpoint(t, 0, registered)

	w.fillUp(t, native.MailboxStream)
	var sent []uint64
	for range mails {
		sent = append(sent, w.directMail(t, a))
	}
	w.awaitTaken(t, sent[batch-1])
	durable, err := w.ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, scan.Durable(0))
	if err != nil {
		t.Fatalf("read partition 0's durable: %v", err)
	}
	info, err := durable.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read partition 0's durable: %v", err)
	}
	if info.Delivered.Stream != sent[batch-1] {
		t.Fatalf("partition 0's durable delivered through %d with %d mails unsettled, want through the %dth mail at %d and no further", info.Delivered.Stream, batch, batch, sent[batch-1])
	}
	if got := p.Counts().MaxUnsettled[0]; got != batch {
		t.Fatalf("partition 0 held at most %d sources unsettled, want %d, its Batch", got, batch)
	}
	w.requireCopies(t, "with ENVOY_MAILBOXES full", a, ctxN(1))
	w.requireCheckpointBelow(t, "with ENVOY_MAILBOXES full", sent[0])
	if got := p.TakeWindowMaxAboveCheckpoint(); got != batch {
		t.Fatalf("partition 0's window read %d decided sources above its committed checkpoint with ENVOY_MAILBOXES full, want %d, its Batch", got, batch)
	}
	if got := p.TakeWindowMaxAboveCheckpoint(); got != batch {
		t.Fatalf("partition 0's next window, which it held %d decided sources above its checkpoint through, read %d", batch, got)
	}

	w.purgeFiller(t, native.MailboxStream)
	w.awaitCheckpoint(t, 0, sent[mails-1])
	w.requireCopies(t, "once the stream accepts again", a, ctxN(1), sent...)
	testwait.Until(t, "a window of partition 0's that reads no decided source above its committed checkpoint", func() (int, bool) {
		n := p.TakeWindowMaxAboveCheckpoint()
		return n, n == 0
	})
	if got := p.Counts().MaxUnsettled[0]; got > batch {
		t.Fatalf("partition 0 held %d sources unsettled at once, past its Batch of %d", got, batch)
	}
}

// A partition with a Batch of 4 drains a backlog of four hundred direct mails of a session of the
// partition, stored before its owner starts, each copy's id taken already by a role copy a session
// had stored under it, so each copy is stored under a nonce whose key the owner creates first.
// Whenever four decided sources sit above its committed checkpoint and the first is settled, the
// owner commits at once, before it pulls another source, rather than at its one-second interval,
// and the commit purges the nonce keys of the sources it passes. So the owner never holds a full
// window half a second after its first source settled, and the backlog, a hundred windows, drains in
// under fifty seconds, where an owner that commits only at its interval holds each window up to a
// second and takes a second a window: the checkpoint passes the last mail, and every copy is stored
// once, in source order. The owner's counts name four as its most decided sources above its
// committed checkpoint at once and as its most live nonce keys, at least the four purge markers of
// one commit at a full window within their TTL, and at least three commits within one second, past
// the two an owner that commits only at its interval reaches.
func TestADrainingPartitionCommitsAtOnceWhenBatchSourcesSitAboveItsCheckpoint(t *testing.T) {
	const batch, mails = 4, 400
	w := startWorld(t, 1, fanouttest.Options{})
	a := w.sessionIn(t, "ses_drain", 0)
	w.register(t, a, ctxN(1))
	ids := make([]string, mails)
	taken := make([]string, mails)
	for i := range ids {
		ids[i] = fmt.Sprintf("drain-%d", i)
		taken[i] = native.FanoutMsgIDPrefix + mailCopyID(t, a, ctxN(1), ids[i])
	}
	w.roleCopies(t, taken...)
	var sent []uint64
	for _, id := range ids {
		sent = append(sent, w.directMailUnder(t, a, id))
	}

	cfg := w.config("replica-a")
	cfg.Batch = batch
	began := time.Now()
	p := w.startPartition(t, 0, cfg, 0)
	for w.checkpoint(t, 0) < sent[mails-1] && time.Since(began) < 100*time.Second {
		time.Sleep(100 * time.Millisecond)
	}
	took := time.Since(began)
	c := p.Counts()
	t.Logf("the drain took %s; partition 0's maxima: %+v", took, c.Maxima)
	if took >= 50*time.Second {
		t.Errorf("the backlog of %d mails, %d windows, took %s to drain, want under 50s", mails, mails/batch, took)
	}
	if got := c.MaxCommitLagMillis[0]; got >= 500 {
		t.Errorf("partition 0 held a full window %dms after the window's first source settled before a commit passed it, want under 500ms", got)
	}
	w.requireCopies(t, "once the checkpoint passed the last mail", a, ctxN(1), sent...)
	if got := c.MaxAboveCheckpoint[0]; got != batch {
		t.Fatalf("partition 0 held at most %d decided sources above its committed checkpoint, want %d, its Batch", got, batch)
	}
	if got := c.MaxLiveNonces[0]; got != batch {
		t.Fatalf("partition 0 held at most %d live nonce keys, want %d, one for each source of a full window", got, batch)
	}
	if got := c.MaxNonceMarkers[0]; got < batch {
		t.Fatalf("partition 0's most purge markers within their TTL is %d, want at least the %d one commit at a full window purges", got, batch)
	}
	if got := c.MaxCommitsPerSecond[0]; got < 3 {
		t.Fatalf("partition 0 committed at most %d checkpoints within one second, want at least 3, past the two an owner that commits only at its one-second interval reaches", got)
	}
}

// mailBody is the body of each direct mail directMailUnder stores.
var mailBody = []byte(`{"test":"direct"}`)

// directMailUnder stores, as the test writer, a source on sid's direct subject under the tests'
// project and the raw publication id msgID, and returns its sequence.
func (w *world) directMailUnder(t *testing.T, sid, msgID string) uint64 {
	t.Helper()
	header := natsgo.Header{}
	header.Set(jetstream.MsgIDHeader, msgID)
	return w.publish(t, w.writer, &natsgo.Msg{Subject: contracts.AgentSubject(project, sid), Header: header, Data: mailBody})
}

// mailCopyID is the copy id of the copy into sid's mailbox in its context named n of a direct mail
// directMailUnder stores under msgID.
func mailCopyID(t *testing.T, sid, n, msgID string) string {
	t.Helper()
	digest, err := native.ComputePublicationDigest(native.StatedSender(mailBody), native.MsgIDPublicationID(msgID), contracts.AgentSubject(project, sid))
	if err != nil {
		t.Fatalf("the publication digest of the mail under %s: %v", msgID, err)
	}
	id, err := native.CopyID(digest, mailboxOf(t, sid, n))
	if err != nil {
		t.Fatalf("the copy id of the mail under %s: %v", msgID, err)
	}
	return id
}

// roleCopies stores, as the role-service stand-in, a role copy under each raw publication id of
// msgIDs, in order, on a role mailbox no context of a test follows, with the header the role
// service writes: a message of ENVOY_MAILBOXES under each id that is no copy of fan-out's.
func (w *world) roleCopies(t *testing.T, msgIDs ...string) {
	t.Helper()
	mailbox, err := native.RoleMailboxSubject(project, "implementer")
	if err != nil {
		t.Fatalf("the role mailbox subject: %v", err)
	}
	s, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	var last uint64
	if msgs := w.messagesOn(t, native.MailboxStream, mailbox); len(msgs) > 0 {
		last = msgs[len(msgs)-1].Sequence
	}
	for _, msgID := range msgIDs {
		headers, err := native.BuildRoleCopyHeader(native.RoleCopy{
			OriginSubject:   "notifications.team.role-test",
			Sender:          "ses_role_sender",
			PublicationID:   native.MsgIDPublicationID(msgID),
			OriginProject:   project,
			MailboxSubject:  mailbox,
			MailboxStreamID: s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey],
			Predecessor:     last,
		})
		if err != nil {
			t.Fatalf("build the role copy header: %v", err)
		}
		header := natsgo.Header(headers.Map())
		header.Set(jetstream.MsgIDHeader, msgID)
		ack, err := w.role.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: mailbox, Header: header, Data: []byte(`{"test":"role copy"}`)})
		if err != nil || ack.Duplicate {
			t.Fatalf("the role service's role copy under %s: %+v, %v", msgID, ack, err)
		}
		last = ack.Sequence
	}
}

// With the source check on and the contracts' lane table, an owner's core withholds a source whose
// envelope names a publisher the table refuses on its subject, and copies one the table allows:
// direct mail of a session naming github, then direct mail naming the session's own claim, agent.
// The mailbox holds the second alone, and the hook takes the first as withheld once under
// forged_source, naming no context.
func TestAnOwnerWithTheSourceCheckOnWithholdsAForgedSource(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_forged", 0)
	var got decisions
	cfg := w.config("replica-a")
	cfg.SourceCheck, cfg.PublisherSourceAllowed = true, native.PublisherSourceAllowed
	cfg.OnDecided = got.take
	w.startArm(t, 0, cfg)
	w.register(t, sid, ctxN(1))
	w.awaitMarker(t, sid, ctxN(1))
	subject := contracts.AgentSubject(project, sid)
	mail := func(source string) uint64 {
		return w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: []byte(`{"source":"` + source + `"}`)})
	}
	forged, sent := mail("github"), mail("agent")
	testwait.Until(t, "the owner to copy the mail naming agent", func() ([]uint64, bool) {
		copied := w.copiedSources(t, sid, ctxN(1))
		return copied, slices.Contains(copied, sent)
	})
	w.requireCopies(t, "once the owner copied the mail naming agent", sid, ctxN(1), sent)
	want := []scan.Decision{{Arm: "scan", Partition: 0, Seq: forged, Subject: subject, Family: "direct", Decision: "withheld", Reason: "forged_source",
		Withheld: []protocol.Withheld{{Source: protocol.Position{StreamID: w.notifications, Seq: forged}, Reason: "forged_source"}}}}
	if taken := got.of(forged); !reflect.DeepEqual(taken, want) {
		t.Errorf("the hook took the mail naming github as\n%+v\nwant\n%+v", taken, want)
	}
}
