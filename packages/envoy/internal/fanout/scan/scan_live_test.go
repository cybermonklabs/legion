//go:build natslive

package scan_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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

	a := w.startArm(t, 0, w.config("replica-a", unbounded))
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
	cfg := w.config("replica-b", unbounded)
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

	c := w.startArm(t, 2, w.config("replica-c", unbounded))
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
	a := w.startArm(t, 0, w.config("replica-a", unbounded))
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

// hardLimit is each stream's byte limit in the soft-limit tests, the hard limit a settling write
// stops at, far above their soft limit.
const hardLimit = 1 << 20

// held are the admission bounds of the soft-limit tests: a soft limit of 64 KiB, a reading age
// ten times the second between two readings, so a slow read of a loaded machine refuses nothing,
// and writer bytes of 64 KiB.
var held = softlimit.Settings{SoftLimit: 64 << 10, ReadingAge: 10 * time.Second, WriterBytes: 64 << 10}

// startHeld is a world of one partition whose streams hold at most mailboxesMax and hardLimit
// bytes, and partition 0's owner running with the held bounds, with adjust's changes to its
// configuration on that world, nil for none.
func startHeld(t *testing.T, mailboxesMax int64, adjust func(*world, *scan.Config)) (*world, *scan.Partition) {
	t.Helper()
	w := startWorld(t, 1, fanouttest.Options{NotificationsMaxBytes: hardLimit, MailboxesMaxBytes: mailboxesMax})
	cfg := w.config("replica-a", held)
	if adjust != nil {
		adjust(w, &cfg)
	}
	return w, w.startPartition(t, 0, cfg, 0)
}

// mailboxFill and notificationsFill are p's readings of each stream.
func mailboxFill(p *scan.Partition) func() softlimit.Fill {
	return func() softlimit.Fill { f, _ := p.Fill(); return f }
}

func notificationsFill(p *scan.Partition) func() softlimit.Fill {
	return func() softlimit.Fill { _, f := p.Fill(); return f }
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

// With ENVOY_NOTIFICATIONS past the soft limit, partition 0's authority pass owes a change record
// of a repository Cipher now answers, and the soft limit refuses it. Direct mail of a session of
// the partition, stored after that refusal, is not copied while the change waits unstored, through
// several passes the soft limit refuses. Once capacity returns, the change record stores, and only
// then the direct mail's copy.
func TestThePartitionCopiesNothingPastAnUnstoredAuthorityChange(t *testing.T) {
	w, p := startHeld(t, hardLimit, nil)
	a := w.sessionIn(t, "ses_control", 0)
	w.register(t, a, ctxN(1))
	w.awaitMarker(t, a, ctxN(1))

	w.fill(t, bus.Stream, 96<<10)
	awaitAlert(t, bus.Stream, notificationsFill(p))
	// The read after the new answer is a pass's that owes the change record; the read after that
	// comes once that pass's refusal has returned.
	reads := w.cipher.answer(project, "acme/widgets")
	w.cipher.awaitReads(t, project, reads+2)
	direct := w.directMail(t, a)
	w.awaitTaken(t, direct)
	w.cipher.awaitReads(t, project, reads+5)
	w.requireCopies(t, "while the authority change waits unstored", a, ctxN(1))
	if changes := w.messagesOn(t, bus.Stream, native.AuthorityRecordPrefix+">"); len(changes) != 0 {
		t.Fatalf("%d authority change records are stored past the soft limit, want none", len(changes))
	}
	w.requireCheckpointBelow(t, "while the authority change waits unstored", direct)

	w.purgeFiller(t, bus.Stream)
	w.awaitCopies(t, "once capacity returned", a, ctxN(1), direct)
	if changes := w.messagesOn(t, bus.Stream, native.AuthorityRecordPrefix+">"); len(changes) == 0 {
		t.Fatalf("the direct mail was copied with the authority change still unstored")
	}
	w.awaitCheckpoint(t, 0, direct)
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
	conn, _ := w.rig.ConnectFanout(t, 0)
	former, err := scan.Activate(testnats.Context(t), conn, w.config("replica-a", unbounded), 0)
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

	nextConn, _ := w.rig.ConnectFanout(t, 1)
	next, err := scan.Contend(testnats.Context(t), nextConn, w.config("replica-b", unbounded), 0)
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
	if records := w.messagesOn(t, bus.Stream, "notifications.envoy.authority.>"); len(records) != 0 {
		t.Fatalf("%d authority records are stored, want none of the former owner's", len(records))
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
// pass record after its own. The get of acme/widget's record answers no message, as a deposed
// leader or a failed load answers it: the event stays held, with no copy and the checkpoint below
// it. Once that get is answered, the event is copied.
func TestAHeldRepositoryEventIsCopiedOnlyOnceAReadReachesThePassRecord(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_pass", 0)
	w.register(t, sid, ctxN(1), contracts.GithubRepositoryPrefix("acme", "widget")+".>")
	subject := contracts.GithubSubject("acme", "widget", "pr")
	event := w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/widget"))})

	conn, proxy := w.rig.ConnectFanout(t, 0)
	p, err := scan.Activate(testnats.Context(t), conn, w.config("replica-a", unbounded), 0)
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
	want := []string{
		"validation " + native.AuthorityRecordPrefix + "acme.alpha", "record " + native.AuthorityRecordPrefix + "acme.alpha",
		"validation " + native.AuthorityRecordPrefix + "acme.widget", "record " + native.AuthorityRecordPrefix + "acme.widget",
		"record " + native.AuthorityIndexSubject, "validation " + native.AuthorityPassSubject, "record " + native.AuthorityPassSubject,
	}
	if !slices.Equal(subjects, want) || records[0].Sequence <= event {
		t.Fatalf("the pass stored %q from %d, want %q after the event at %d", subjects, records[0].Sequence, want, event)
	}

	noMessage := proxy.NoMessageAnswers(t, messageGet, fmt.Sprintf(`{"seq":%d}`, widget), testnats.UntilReleased)
	copyStep(t, p)
	testwait.Receive(t, "the get of acme/widget's record to answer no message", noMessage.Replaced())
	w.requireHeld(t, p, "with the get of acme/widget's record answering no message", sid, event)

	noMessage.Release()
	copyStep(t, p)
	w.requireCopies(t, "once the read reached the pass record, its index and acme/widget's record", sid, ctxN(1), event)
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
	cfg := w.config("replica-a", unbounded)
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
	conn, _ := w.rig.ConnectFanout(t, 0)
	former, err := scan.Activate(ctx, conn, w.config("replica-a", unbounded), 0)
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
	nextConn, _ := w.rig.ConnectFanout(t, 1)
	next, err := scan.Contend(ctx, nextConn, w.config("replica-b", unbounded), 0)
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

// With ENVOY_MAILBOXES past the soft limit, every source of the partition with a copy waits
// unsettled, copied nowhere, and the checkpoint stays below the first. Once capacity returns, every
// copy is stored once, in source order in each mailbox, and the checkpoint passes the last source.
func TestOnceCapacityReturnsEveryWriteStoresInSourceOrder(t *testing.T) {
	w, p := startHeld(t, hardLimit, nil)
	a, b := w.sessionIn(t, "ses_order_a", 0), w.sessionIn(t, "ses_order_b", 0)
	w.register(t, a, ctxN(1), alpha)
	w.register(t, a, ctxN(2))
	w.register(t, b, ctxN(1), alpha)
	for _, box := range [][2]string{{a, ctxN(1)}, {a, ctxN(2)}, {b, ctxN(1)}} {
		w.awaitMarker(t, box[0], box[1])
	}

	w.fill(t, native.MailboxStream, 96<<10)
	awaitAlert(t, native.MailboxStream, mailboxFill(p))
	s1 := w.directMail(t, a)
	s2 := w.topic(t, alpha)
	s3 := w.directMail(t, b)
	s4 := w.directMail(t, a)
	s5 := w.topic(t, alpha)
	w.awaitTaken(t, s5)
	for _, box := range [][2]string{{a, ctxN(1)}, {a, ctxN(2)}, {b, ctxN(1)}} {
		w.requireCopies(t, "past the soft limit", box[0], box[1])
	}
	w.requireCheckpointBelow(t, "past the soft limit", s1)

	w.purgeFiller(t, native.MailboxStream)
	w.awaitCheckpoint(t, 0, s5)
	w.requireCopies(t, "once capacity returned", a, ctxN(1), s1, s2, s4, s5)
	w.requireCopies(t, "once capacity returned", a, ctxN(2), s1, s4)
	w.requireCopies(t, "once capacity returned", b, ctxN(1), s2, s3, s5)
}

// With ENVOY_MAILBOXES past the soft limit, direct mail of session B waits unsettled; then the
// role-service stand-in publishes a sender notice of session A, which B's waiting source owes
// nothing. The owner looks past B's source and stores the notice in both of A's contexts from the
// reserve, while B's source waits and the checkpoint stays below it. Once capacity returns B's copy
// is stored, and only then does the checkpoint pass B's source and the notice.
func TestANoticeBehindAnotherSessionsWaitingSourceStoresWhileTheCheckpointStays(t *testing.T) {
	w, p := startHeld(t, hardLimit, nil)
	a, b := w.sessionIn(t, "ses_notice_a", 0), w.sessionIn(t, "ses_notice_b", 0)
	w.register(t, a, ctxN(1))
	w.register(t, a, ctxN(2))
	w.register(t, b, ctxN(1))
	for _, box := range [][2]string{{a, ctxN(1)}, {a, ctxN(2)}, {b, ctxN(1)}} {
		w.awaitMarker(t, box[0], box[1])
	}

	w.fill(t, native.MailboxStream, 96<<10)
	awaitAlert(t, native.MailboxStream, mailboxFill(p))
	waiting := w.directMail(t, b)
	notice := w.notice(t, a)
	w.awaitCopies(t, "the notice past B's waiting source", a, ctxN(1), notice)
	w.awaitCopies(t, "the notice past B's waiting source", a, ctxN(2), notice)
	w.awaitTaken(t, notice)
	w.requireCopies(t, "B's source behind the soft limit", b, ctxN(1))
	w.requireCheckpointBelow(t, "with the notice stored past B's waiting source", waiting)

	w.purgeFiller(t, native.MailboxStream)
	w.awaitCopies(t, "once capacity returned", b, ctxN(1), waiting)
	w.awaitCheckpoint(t, 0, notice)
	w.requireCopies(t, "once capacity returned", a, ctxN(1), notice)
	w.requireCopies(t, "once capacity returned", a, ctxN(2), notice)
}

// With ENVOY_MAILBOXES past the soft limit, a topic one of session A's two contexts follows waits
// unsettled; then the role-service stand-in publishes a sender notice of A. The waiting source owes
// A a copy, so the notice waits behind it, in neither of A's contexts, with the checkpoint below
// the topic. Once capacity returns, the following context holds the topic's copy and then the
// notice's, and the other context the notice's.
func TestANoticeBehindAWaitingCopyForItsSenderWaitsAndStoresAfterIt(t *testing.T) {
	w, p := startHeld(t, hardLimit, nil)
	a := w.sessionIn(t, "ses_own", 0)
	w.register(t, a, ctxN(1), alpha)
	w.register(t, a, ctxN(2))
	w.awaitMarker(t, a, ctxN(1))
	w.awaitMarker(t, a, ctxN(2))

	w.fill(t, native.MailboxStream, 96<<10)
	awaitAlert(t, native.MailboxStream, mailboxFill(p))
	waiting := w.topic(t, alpha)
	notice := w.notice(t, a)
	w.awaitTaken(t, notice)
	w.requireCopies(t, "the notice behind its session's waiting copy", a, ctxN(1))
	w.requireCopies(t, "the notice behind its session's waiting copy", a, ctxN(2))
	w.requireCheckpointBelow(t, "with the notice behind its session's waiting copy", waiting)

	w.purgeFiller(t, native.MailboxStream)
	w.awaitCheckpoint(t, 0, notice)
	w.requireCopies(t, "once capacity returned", a, ctxN(1), waiting, notice)
	w.requireCopies(t, "once capacity returned", a, ctxN(2), notice)
}

// A sender notice of session A, whose two contexts are registered, arrives with ENVOY_MAILBOXES
// holding room for one copy of it below its hard limit. Its first copy stores from the reserve and
// the stream refuses its second, so the notice waits unsettled, and the checkpoint stays below it
// through the commits that follow. Once room returns the second copy stores, and only then does
// the checkpoint pass the notice. The copies' size is read from an earlier notice of A, which
// differs from it in its source sequence alone.
func TestTheCheckpointPassesANoticeOnlyAfterBothCopiesAreStored(t *testing.T) {
	const mailboxesMax = 256 << 10
	w, _ := startHeld(t, mailboxesMax, func(_ *world, cfg *scan.Config) {
		// One pass, on taking the partition, so the stream's sequences move only with the test's
		// sources.
		cfg.Authority.PassEvery = time.Hour
	})
	a := w.sessionIn(t, "ses_both", 0)
	w.register(t, a, ctxN(1))
	w.register(t, a, ctxN(2))
	w.awaitMarker(t, a, ctxN(1))
	w.awaitMarker(t, a, ctxN(2))
	probe := w.notice(t, a)
	w.awaitCopies(t, "an earlier notice", a, ctxN(1), probe)
	w.awaitCopies(t, "an earlier notice", a, ctxN(2), probe)
	w.awaitCheckpoint(t, 0, probe)

	copies := w.messagesOn(t, native.MailboxStream, mailboxOf(t, a, ctxN(2)))
	last := copies[len(copies)-1]
	next := w.streamLastSeq(t, bus.Stream) + 1
	size := softlimit.StoredSize(last.Subject, last.Header, last.Data) + uint64(len(strconv.FormatUint(next, 10))-len(strconv.FormatUint(probe, 10)))
	w.fillTo(t, mailboxesMax, size+size/2)
	if room := mailboxesMax - w.streamBytes(t, native.MailboxStream); room < size || room >= 2*size {
		t.Fatalf("ENVOY_MAILBOXES holds room for %d bytes, want room for one copy of %d bytes and not two", room, size)
	}

	notice := w.notice(t, a)
	if notice != next {
		t.Fatalf("the notice is at %d, want %d, the sequence its copies' size was read for", notice, next)
	}
	w.awaitCopies(t, "the notice's first copy", a, ctxN(1), probe, notice)
	w.awaitTaken(t, notice)
	w.requireCopies(t, "the notice's second copy refused at the hard limit", a, ctxN(2), probe)
	w.requireCheckpointBelow(t, "with one copy of the notice stored", notice)

	w.deleteOneFiller(t)
	w.awaitCopies(t, "the notice's second copy, once room returned", a, ctxN(2), probe, notice)
	w.awaitCheckpoint(t, 0, notice)
	w.requireCopies(t, "once room returned", a, ctxN(1), probe, notice)
}

// With ENVOY_MAILBOXES past the soft limit, a message of the daemon's agent-input family addressed
// to session A, above the cut, is an ordinary write: its copy waits unsettled, stored nowhere and
// taking nothing of the reserve, with the checkpoint below it. Once capacity returns it stores.
func TestAnAgentInputCopyAtTheSoftLimitWaitsAndUsesNoReserve(t *testing.T) {
	w, p := startHeld(t, hardLimit, func(w *world, cfg *scan.Config) {
		cfg.AgentInputAfter = &protocol.Position{StreamID: w.notifications, Seq: 0}
	})
	a := w.sessionIn(t, "ses_input", 0)
	w.register(t, a, ctxN(1))
	w.awaitMarker(t, a, ctxN(1))
	subject, err := native.AgentInputSubject(strings.ToLower(project), a, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("native.AgentInputSubject: %v", err)
	}

	w.fill(t, native.MailboxStream, 96<<10)
	awaitAlert(t, native.MailboxStream, mailboxFill(p))
	before := w.streamBytes(t, native.MailboxStream)
	input := w.publish(t, w.writer, &natsgo.Msg{Subject: subject, Data: []byte(`{"test":"agent input"}`)})
	w.awaitTaken(t, input)
	w.requireCopies(t, "the agent input past the soft limit", a, ctxN(1))
	if after := w.streamBytes(t, native.MailboxStream); after != before {
		t.Fatalf("ENVOY_MAILBOXES holds %d bytes with the agent input waiting, want the %d it held before: nothing of the reserve taken", after, before)
	}
	w.requireCheckpointBelow(t, "with the agent input waiting", input)

	w.purgeFiller(t, native.MailboxStream)
	w.awaitCopies(t, "once capacity returned", a, ctxN(1), input)
	w.awaitCheckpoint(t, 0, input)
}

// streamLastSeq is stream's last sequence, as its leader answers.
func (w *world) streamLastSeq(t *testing.T, stream string) uint64 {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	return s.CachedInfo().State.LastSeq
}

// streamBytes is stream's stored bytes, as its leader answers.
func (w *world) streamBytes(t *testing.T, stream string) uint64 {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s's bytes: %v", stream, err)
	}
	return s.CachedInfo().State.Bytes
}

// fillTo stores filler in ENVOY_MAILBOXES as the test writer until the stream, whose byte limit is
// limit, holds room for room bytes and less than a filler message more: messages of 1 KiB, then
// one of the size that leaves room.
func (w *world) fillTo(t *testing.T, limit, room uint64) {
	t.Helper()
	subject := fillerSubject(t, native.MailboxStream)
	overhead := softlimit.StoredSize(subject, nil, nil)
	store := func(data []byte) {
		ack, err := w.writer.Publish(testnats.Context(t), subject, data)
		if err != nil || ack.Stream != native.MailboxStream {
			t.Fatalf("store filler on %s: %+v, %v", subject, ack, err)
		}
	}
	full := uint64(1 << 10)
	for {
		left := limit - w.streamBytes(t, native.MailboxStream) - room
		switch {
		case left >= overhead+full:
			store(make([]byte, full))
		case left > overhead:
			store(make([]byte, left-overhead))
			return
		default:
			return
		}
	}
}

// deleteOneFiller takes one of ENVOY_MAILBOXES' filler messages away, as the operator: room for
// what waits returns.
func (w *world) deleteOneFiller(t *testing.T) {
	t.Helper()
	filler := w.messagesOn(t, native.MailboxStream, fillerSubject(t, native.MailboxStream))
	if len(filler) == 0 {
		t.Fatalf("ENVOY_MAILBOXES holds no filler to take away")
	}
	s, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	if err := s.DeleteMsg(testnats.Context(t), filler[0].Sequence); err != nil {
		t.Fatalf("delete the filler at %d: %v", filler[0].Sequence, err)
	}
}
