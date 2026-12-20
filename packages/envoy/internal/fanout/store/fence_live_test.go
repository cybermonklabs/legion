//go:build natslive

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fenceKind is one of a partition's two fences as the tests drive it.
type fenceKind struct {
	name    string
	stream  string
	subject func(partition uint32) string
	// of is the fence an owner holds of this kind.
	of func(*store.Owner) store.Fence
	// install is a contender's step that installs this fence, and before the steps of its
	// acquisition that come before it, after the owner key.
	install func(*store.Contender, context.Context) error
	before  func(*testing.T, *store.Contender)
}

// fenceKinds are the copy fence in ENVOY_NOTIFICATIONS and the mailbox fence in ENVOY_MAILBOXES.
var fenceKinds = []fenceKind{
	{
		name:    "the copy fence",
		stream:  bus.Stream,
		subject: func(p uint32) string { return native.CopyFenceSubject(uint64(p)) },
		of:      (*store.Owner).CopyFence,
		install: (*store.Contender).InstallCopyFence,
		before:  func(*testing.T, *store.Contender) {},
	},
	{
		name:    "the mailbox fence",
		stream:  native.MailboxStream,
		subject: func(p uint32) string { return native.MailboxFenceSubject(uint64(p)) },
		of:      (*store.Owner).MailboxFence,
		install: (*store.Contender).InstallMailboxFence,
		before: func(t *testing.T, c *store.Contender) {
			t.Helper()
			if err := c.InstallCopyFence(testnats.Context(t)); err != nil {
				t.Fatalf("install the copy fence: %v", err)
			}
		},
	},
}

// beside stores a test message in stream that is no fence version, as the writer: a source of
// partition's session in ENVOY_NOTIFICATIONS, or a message on its mailbox in ENVOY_MAILBOXES.
func (w *world) beside(t *testing.T, stream string, partition uint32) uint64 {
	t.Helper()
	if stream == bus.Stream {
		return w.source(t, partition)
	}
	subject, _ := mailbox(t, partition)
	return w.publish(t, subject, stream)
}

// deleteRequestOf is the text by which a proxy picks out the delete of the message at seq from
// the other deletes a connection sends: the start of the request fan-out sends,
// {"seq":<seq>,"no_erase":true}.
func deleteRequestOf(seq uint64) string {
	return fmt.Sprintf(`{"seq":%d,`, seq)
}

// deleteSubject is the subject of JetStream's delete of one message of stream.
func deleteSubject(stream string) string {
	return "$JS.API.STREAM.MSG.DELETE." + stream
}

// Each mailbox fence holds exactly one version between its owner's writes. An owner's acquisition
// stores one version of each fence, with no Nats-TTL, since ENVOY_MAILBOXES keeps a message with no
// TTL for ever, and no Nats-Msg-Id. The refresh at the daily tick of the owner's Run, on the fake
// clock it takes and with no wait, stores a new version of each that names the one it replaced,
// deletes the mailbox fence's replaced version and keeps the copy fence's, and records both new
// sequences in the owner key: a copy under the old mailbox-fence sequence is refused, and one under
// the new is stored.
func TestARefreshedMailboxFenceKeepsExactlyOneVersion(t *testing.T) {
	w := startWorld(t)
	const p = 0
	start := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	cfg := config(p, holderA)
	cfg.Clock = fake
	a, aJS, _ := w.acquire(t, 0, cfg)
	installed := map[string]uint64{}
	for _, fence := range fenceKinds {
		v := w.requireVersions(t, fence.stream, fence.subject(p), 1)[0]
		if v.seq != fence.of(a).Seq || v.header.Get(jetstream.MsgIDHeader) != "" || v.header.Get(native.HeaderNatsTTL) != "" {
			t.Fatalf("%s's version at %d with headers %v, want the owner's at %d with no Nats-Msg-Id and no Nats-TTL", fence.name, v.seq, v.header, fence.of(a).Seq)
		}
		installed[fence.name] = v.seq
	}

	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	go func() { _ = a.Run(ctx) }()
	fake.AwaitArmedAt(t, "the daily fence refresh", start.Add(24*time.Hour))
	fake.Set(start.Add(24 * time.Hour))
	fake.AwaitArmedAt(t, "the next daily fence refresh, armed once this one's work is done", start.Add(48*time.Hour))

	for _, fence := range fenceKinds {
		terms := []uint64{1}
		if fence.stream == bus.Stream {
			terms = []uint64{1, 1}
		}
		got := w.requireVersions(t, fence.stream, fence.subject(p), terms...)
		if got[0].seq != installed[fence.name] && fence.stream == bus.Stream {
			t.Fatalf("the copy fence's first version is at %d after the refresh, want the installed one at %d kept", got[0].seq, installed[fence.name])
		}
		v := got[len(got)-1]
		want := listenerwire.FanoutFence{Term: 1, Holder: holderA, Phase: listenerwire.FanoutPhaseActive, FenceSeq: installed[fence.name]}
		if v.seq != fence.of(a).Seq || v.seq <= installed[fence.name] || v.fence.Term != want.Term || v.fence.Holder != want.Holder ||
			v.fence.Phase != want.Phase || v.fence.FenceSeq != want.FenceSeq || v.header.Get(native.HeaderNatsTTL) != "" {
			t.Fatalf("%s holds %+v at %d, want %+v at the owner's new sequence %d", fence.name, v.fence, v.seq, want, fence.of(a).Seq)
		}
	}
	w.requireOwner(t, p, 1, holderA, listenerwire.FanoutPhaseActive, a)
	_, err := w.copyUnder(t, aJS, p, w.source(t, p), installed["the mailbox fence"])
	requireRefusedByFence(t, "a copy under the replaced mailbox-fence version", err)
	if _, err := w.copyUnder(t, aJS, p, w.source(t, p), a.MailboxFence().Seq); err != nil {
		t.Fatalf("a copy under the refreshed mailbox fence: %v", err)
	}
}

// The copy fence deletes nothing: its versions leave ENVOY_NOTIFICATIONS by age. A's refresh
// stores a new copy-fence version beside the one it replaced, B's takeover stores its own beside
// both, each naming the version before it, and neither A nor B sends a delete on
// ENVOY_NOTIFICATIONS. Each still deletes its mailbox fence's replaced version, so the mailbox
// fence holds one version after each write.
func TestACopyFenceWriteDeletesNothing(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, aProxy := w.acquire(t, 0, config(p, holderA))
	installed := w.requireVersions(t, bus.Stream, native.CopyFenceSubject(p), 1)[0]
	if err := a.RefreshFences(testnats.Context(t)); err != nil {
		t.Fatalf("A's refresh: %v", err)
	}
	if sent := aProxy.TakeSubjects(t); slices.Contains(sent, deleteSubject(bus.Stream)) {
		t.Fatalf("A's acquisition and refresh sent a delete on %s: %v", bus.Stream, sent)
	}
	refreshed := w.requireVersions(t, bus.Stream, native.CopyFenceSubject(p), 1, 1)
	if refreshed[0].seq != installed.seq || refreshed[1].seq != a.CopyFence().Seq || refreshed[1].fence.FenceSeq != installed.seq {
		t.Fatalf("the copy fence after A's refresh holds %+v, want A's first version at %d and its refreshed one at %d naming it", refreshed, installed.seq, a.CopyFence().Seq)
	}
	if got := w.requireVersions(t, native.MailboxStream, native.MailboxFenceSubject(p), 1); got[0].seq != a.MailboxFence().Seq {
		t.Fatalf("the mailbox fence after A's refresh holds %+v, want A's refreshed version at %d alone", got, a.MailboxFence().Seq)
	}

	b, _, bProxy := w.acquire(t, 1, config(p, holderB))
	if sent := bProxy.TakeSubjects(t); slices.Contains(sent, deleteSubject(bus.Stream)) {
		t.Fatalf("B's takeover sent a delete on %s: %v", bus.Stream, sent)
	}
	taken := w.requireVersions(t, bus.Stream, native.CopyFenceSubject(p), 1, 1, 2)
	if taken[0].seq != installed.seq || taken[1].seq != refreshed[1].seq || taken[2].seq != b.CopyFence().Seq || taken[2].fence.FenceSeq != refreshed[1].seq {
		t.Fatalf("the copy fence after B's takeover holds %+v, want A's two versions at %d and %d and B's at %d naming A's newest", taken, installed.seq, refreshed[1].seq, b.CopyFence().Seq)
	}
	if got := w.requireVersions(t, native.MailboxStream, native.MailboxFenceSubject(p), 2); got[0].seq != b.MailboxFence().Seq {
		t.Fatalf("the mailbox fence after B's takeover holds %+v, want B's version at %d alone", got, b.MailboxFence().Seq)
	}
}

// An owner deletes nothing but older versions of its own mailbox-fence subject, each by its
// sequence once a read at the stream's leader shows the version there, and no copy-fence version. A
// message stored just below the version a refresh stores, in each stream, and another partition's
// fence versions, stay stored.
// Then ENVOY_MAILBOXES starts again from nothing, a stand-in for a restore from a snapshot that
// holds none of the fence's versions, and the writer's messages fill it up to the sequence the
// owner's mailbox fence was stored at, which the owner still holds: the owner's writes under it are
// refused, and its repair, which finds no version of its fence at the leader, deletes nothing and
// stores the fence again, so the message at that sequence stays stored.
func TestFanoutDeletesOnlyOlderVersionsOfItsOwnFenceSubjects(t *testing.T) {
	w := startWorld(t)
	a, aJS, _ := w.acquire(t, 0, config(0, holderA))
	w.acquire(t, 1, config(1, holderB))
	others := map[string][]version{}
	for _, fence := range fenceKinds {
		others[fence.name] = w.requireVersions(t, fence.stream, fence.subject(1), 1)
	}
	role := w.roleService(t, 1)
	roleCopy := w.roleCopy(t, role, "role-copy:fence-cleanup")
	// These stored gap headers are the role-gap contract's expired fixture; fan-out does not
	// own the role mailbox's copies or gap evidence.
	roleGap, err := role.PublishMsg(testnats.Context(t), &natsgo.Msg{
		Subject: roleMailbox(t),
		Header: natsgo.Header{
			native.HeaderNatsTTL:                         {native.RoleCopyTTL},
			native.HeaderMailboxStreamID:                 {w.streamID(t, native.MailboxStream)},
			native.HeaderRolePredecessor:                 {native.FormatSequence(roleCopy)},
			native.HeaderNatsExpectedLastSubjectSequence: {native.FormatSequence(roleCopy)},
			native.HeaderMarker:                          {native.MarkerGap},
			native.HeaderGapKind:                         {native.GapKindExpired},
			native.HeaderGapSeq:                          {native.FormatSequence(roleCopy)},
		},
	})
	if err != nil {
		t.Fatalf("store the role gap marker: %v", err)
	}
	cellSubjects := map[string]string{
		bus.Stream:           "notifications.envoy.writer.role-service.0",
		native.MailboxStream: "notifications.envoy.mailbox.writer.role-service.0",
	}
	// The role service's writer cells are a family of ENVOY_NOTIFICATIONS that fan-out's rig does
	// not declare, so the stream captures it here; ENVOY_MAILBOXES' mailbox family captures its cell.
	notifications, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	withCells := notifications.CachedInfo().Config
	withCells.Subjects = append(withCells.Subjects, "notifications.envoy.writer.role-service.>")
	if _, err := w.ops.JetStream(withCells.Name).UpdateStream(testnats.Context(t), withCells); err != nil {
		t.Fatalf("capture the role service's writer cells in %s: %v", bus.Stream, err)
	}
	cellSentinels := map[string][]uint64{}
	for _, fence := range fenceKinds {
		body := w.messageAt(t, fence.stream, fence.of(a).Seq).Data
		// The second sentinel has the exact body cleanup is to delete on our own subject.
		// Its foreign subject alone must protect it; no role-service codec is under test.
		for _, data := range [][]byte{[]byte(`{"sentinel":"role-service subject isolation"}`), body} {
			ack, err := w.ops.JetStream(fence.stream).Publish(testnats.Context(t), cellSubjects[fence.stream], data)
			if err != nil {
				t.Fatalf("store the role-service subject-isolation sentinel in %s: %v", fence.stream, err)
			}
			cellSentinels[fence.stream] = append(cellSentinels[fence.stream], ack.Sequence)
		}
	}

	below := map[string]uint64{}
	for _, fence := range fenceKinds {
		below[fence.name] = w.beside(t, fence.stream, 0)
	}
	if err := a.RefreshFences(testnats.Context(t)); err != nil {
		t.Fatalf("A's refresh: %v", err)
	}
	for _, fence := range fenceKinds {
		terms := []uint64{1}
		if fence.stream == bus.Stream {
			terms = []uint64{1, 1}
		}
		got := w.requireVersions(t, fence.stream, fence.subject(0), terms...)
		v := got[len(got)-1]
		if v.seq != below[fence.name]+1 {
			t.Fatalf("%s's new version is at %d, want it just above the test message at %d", fence.name, v.seq, below[fence.name])
		}
		w.requireStored(t, fence.stream, "the test message just below "+fence.name+"'s new version", below[fence.name])
		w.requireStored(t, fence.stream, "the role-service subject-isolation sentinels", cellSentinels[fence.stream]...)
		if got := w.versions(t, fence.stream, fence.subject(1)); len(got) != 1 || got[0].seq != others[fence.name][0].seq {
			t.Fatalf("partition 1's %s holds %+v, want its one version at %d untouched", fence.name, got, others[fence.name][0].seq)
		}
	}
	w.requireStored(t, native.MailboxStream, "the role copy", roleCopy)
	w.requireStored(t, native.MailboxStream, "the role gap marker", roleGap.Sequence)

	stale := a.MailboxFence().Seq
	w.recreate(t, native.MailboxStream)
	subject, _ := mailbox(t, 0)
	var data []uint64
	for len(data) == 0 || data[len(data)-1] < stale {
		data = append(data, w.publish(t, subject, native.MailboxStream))
	}
	if data[len(data)-1] != stale {
		t.Fatalf("the writer's messages reached %d, want one at the stale fence sequence %d", data[len(data)-1], stale)
	}
	_, err = w.copyUnder(t, aJS, 0, w.source(t, 0), stale)
	requireRefusedByFence(t, "A's copy under its fence's sequence from before the restart", err)

	if err := a.RefreshFences(testnats.Context(t)); err != nil {
		t.Fatalf("A's repair: %v", err)
	}
	repaired := w.requireVersions(t, native.MailboxStream, native.MailboxFenceSubject(0), 1)[0]
	if repaired.fence.FenceSeq != 0 || repaired.seq != a.MailboxFence().Seq {
		t.Fatalf("A's repaired mailbox fence %+v at %d, want a first version at the owner's sequence %d", repaired.fence, repaired.seq, a.MailboxFence().Seq)
	}
	w.requireStored(t, native.MailboxStream, "the writer's message", data...)
}

// A missing fence keeps stale writes refused until it is installed again. Every stored version of
// the owner's mailbox fence is deleted by fault injection, and nothing else: the copy stored under
// it stays. A copy under the sequence the owner holds is refused, since the subject holds no
// version; the owner's repair stores a first version, a copy under it is stored, and one under the
// old sequence is still refused.
func TestAMissingMailboxFenceRefusesStaleWritesUntilReinstalled(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, aJS, _ := w.acquire(t, 0, config(p, holderA))
	old := a.MailboxFence().Seq
	first, err := w.copyUnder(t, aJS, p, w.source(t, p), old)
	if err != nil {
		t.Fatalf("A's copy under its mailbox fence: %v", err)
	}

	w.deleteVersions(t, native.MailboxStream, native.MailboxFenceSubject(p))
	w.requireVersions(t, native.MailboxStream, native.MailboxFenceSubject(p))
	w.requireStored(t, native.MailboxStream, "the copy stored under the fence", first.Sequence)
	_, err = w.copyUnder(t, aJS, p, w.source(t, p), old)
	requireRefusedByFence(t, "a copy under the missing fence's sequence", err)

	if err := a.RefreshFences(testnats.Context(t)); err != nil {
		t.Fatalf("A's repair: %v", err)
	}
	reinstalled := w.requireVersions(t, native.MailboxStream, native.MailboxFenceSubject(p), 1)[0]
	if reinstalled.fence.FenceSeq != 0 || reinstalled.seq != a.MailboxFence().Seq {
		t.Fatalf("the reinstalled fence %+v at %d, want a first version at the owner's sequence %d", reinstalled.fence, reinstalled.seq, a.MailboxFence().Seq)
	}
	if _, err := w.copyUnder(t, aJS, p, w.source(t, p), a.MailboxFence().Seq); err != nil {
		t.Fatalf("a copy under the reinstalled fence: %v", err)
	}
	_, err = w.copyUnder(t, aJS, p, w.source(t, p), old)
	requireRefusedByFence(t, "a copy under the old sequence after the reinstall", err)
	w.requireStored(t, native.MailboxStream, "the copy stored under the fence", first.Sequence)
}

// The schedule of a mailbox fence's writes, the one fence whose writes delete: before an owner
// stores a new version it deletes every
// version older than the fence's current one, a former owner's leftover among them; then it
// stores; then it deletes the version it replaced. A's refresh stores its new version and stops
// before it deletes the one it replaced, so its leftover stays beside the new version. B takes the
// partition over: its first write is the delete of A's leftover, which the test holds back, and
// the fence holds A's two versions then and none of B's, so an install that deletes the leftover
// only after its store, or never, is seen with three versions stored. B then stops after storing
// its version, before deleting the one it replaced: it deleted A's leftover first, so the fence
// holds two versions then, never three. Once B's delete goes on, the fence holds B's version
// alone. The writer's message stored just below each stored version stays stored.
func TestARefreshStoppedAfterItsStoreThenATakeoverNeverHoldsThreeVersions(t *testing.T) {
	w := startWorld(t)
	for i, fence := range fenceKinds[1:] {
		t.Run(fence.name, func(t *testing.T) {
			p := uint32(i)
			a, _, aProxy := w.acquire(t, 0, config(p, holderA))
			installed := w.requireVersions(t, fence.stream, fence.subject(p), 1)[0]

			belowA := w.beside(t, fence.stream, p)
			held := aProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(installed.seq))
			ctx, cancel := context.WithCancel(testnats.Context(t))
			refreshed := make(chan error, 1)
			go func() { refreshed <- a.RefreshFences(ctx) }()
			testwait.Receive(t, "A's delete of the version its refresh replaced to leave A", held.Held())
			leftover := w.requireVersions(t, fence.stream, fence.subject(p), 1, 1)
			if leftover[0].seq != installed.seq || leftover[1].seq != belowA+1 {
				t.Fatalf("A's stopped refresh left %+v, want its first version at %d and its new one at %d", leftover, installed.seq, belowA+1)
			}
			cancel()
			if err := testwait.Receive(t, "A's stopped refresh to end", refreshed); err == nil {
				t.Fatalf("A's refresh completed with its delete held back")
			}

			belowB := w.beside(t, fence.stream, p)
			b, _, bProxy := w.contender(t, 1, config(p, holderB))
			takeKey(t, b)
			fence.before(t, b)
			heldLeftover := bProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(installed.seq))
			heldB := bProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(leftover[1].seq))
			installedB := make(chan error, 1)
			go func() { installedB <- fence.install(b, testnats.Context(t)) }()
			first := testwait.Until(t, "B's first delete, of A's leftover or of the version its install replaced", func() (string, bool) {
				select {
				case <-heldLeftover.Held():
					return "A's leftover", true
				default:
				}
				select {
				case <-heldB.Held():
					return "the version it replaced", true
				default:
				}
				return "", false
			})
			before := w.requireVersions(t, fence.stream, fence.subject(p), 1, 1)
			if first != "A's leftover" || before[0].seq != installed.seq || before[1].seq != leftover[1].seq {
				t.Fatalf("B's install held at its delete of %s with %+v stored, want it held at its delete of A's leftover at %d, with A's two versions alone stored", first, before, installed.seq)
			}
			heldLeftover.Release()
			testwait.Receive(t, "B's delete of the version its install replaced to leave B", heldB.Held())
			during := w.requireVersions(t, fence.stream, fence.subject(p), 1, 2)
			if during[0].seq != leftover[1].seq || during[1].seq != belowB+1 {
				t.Fatalf("B's stopped install left %+v, want A's newest version at %d and B's at %d", during, leftover[1].seq, belowB+1)
			}

			heldB.Release()
			if err := testwait.Receive(t, "B's install to end", installedB); err != nil {
				t.Fatalf("B's install of %s: %v", fence.name, err)
			}
			after := w.requireVersions(t, fence.stream, fence.subject(p), 2)
			if after[0].seq != during[1].seq || after[0].fence.FenceSeq != leftover[1].seq {
				t.Fatalf("B's install left %+v, want its version at %d naming A's at %d", after, during[1].seq, leftover[1].seq)
			}
			w.requireStored(t, fence.stream, "the writer's message beside the fence", belowA, belowB)
		})
	}
}

// A mailbox-fence delete before a store that never gets an answer stores nothing. A's refresh stores
// its new
// version and stops before it deletes the one it replaced, which stays beside the new version. B
// takes the partition over, and its first write, the delete of A's leftover, is held back, and so
// is that delete sent again: B's install fails unavailable (store.ErrUnavailable), and the fence
// holds A's two versions alone, none of B's, so an install that stored after the unanswered delete
// is seen with three versions. B sends no delete of A's newest version. Once the held deletes go
// on, A's leftover is gone and A's newest version stays.
func TestAnUnansweredDeleteBeforeAStoreStoresNothing(t *testing.T) {
	w := startWorld(t)
	for i, fence := range fenceKinds[1:] {
		t.Run(fence.name, func(t *testing.T) {
			p := uint32(i)
			a, _, aProxy := w.acquire(t, 0, config(p, holderA))
			installed := w.requireVersions(t, fence.stream, fence.subject(p), 1)[0]
			held := aProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(installed.seq))
			ctx, cancel := context.WithCancel(testnats.Context(t))
			refreshed := make(chan error, 1)
			go func() { refreshed <- a.RefreshFences(ctx) }()
			testwait.Receive(t, "A's delete of the version its refresh replaced to leave A", held.Held())
			leftover := w.requireVersions(t, fence.stream, fence.subject(p), 1, 1)
			cancel()
			if err := testwait.Receive(t, "A's stopped refresh to end", refreshed); err == nil {
				t.Fatalf("A's refresh completed with its delete held back")
			}

			b, _, bProxy := w.contender(t, 1, config(p, holderB))
			takeKey(t, b)
			fence.before(t, b)
			heldLeftover := bProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(installed.seq))
			heldNewest := bProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(leftover[1].seq))
			if err := fence.install(b, testnats.Context(t)); !errors.Is(err, store.ErrUnavailable) {
				t.Fatalf("B's install with its delete of A's leftover unanswered: %v, want NATS unavailable", err)
			}
			if got := w.requireVersions(t, fence.stream, fence.subject(p), 1, 1); got[0].seq != installed.seq || got[1].seq != leftover[1].seq {
				t.Fatalf("B's unavailable install left %+v, want A's two versions alone, at %d and %d", got, installed.seq, leftover[1].seq)
			}
			select {
			case <-heldNewest.Held():
				t.Fatalf("B sent a delete of A's newest version at %d after its delete of A's leftover went unanswered", leftover[1].seq)
			default:
			}

			heldLeftover.Release()
			testwait.Until(t, "B's held delete of A's leftover to remove it", func() ([]version, bool) {
				got := w.versions(t, fence.stream, fence.subject(p))
				return got, len(got) == 1 && got[0].seq == leftover[1].seq
			})
		})
	}
}

// Every condition fan-out writes under keeps it across its account's imports, as fan-out's storage
// user sends it, so a write under a stale condition is refused: once owner A has refreshed both
// fences, a control record in ENVOY_NOTIFICATIONS conditional on the copy-fence version the refresh
// replaced, a copy conditional on the mailbox-fence version it replaced, and a new version of
// either fence over the version it replaced (each on Nats-Expected-Last-Subject-Sequence); the
// confirmation of a context's head key on a revision below the key's newest; and the delete of a
// message of ENVOY_MAILBOXES, the one stream fan-out deletes in, that a delete took already. Each
// write under its current condition, through the same import, is stored.
func TestEveryConditionHoldsAcrossTheImport(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, aJS, _ := w.acquire(t, 0, config(p, holderA))
	client := &bus.Client{Conn: aJS.Conn()}
	ctx := testnats.Context(t)
	write := func(stream, subject, condition string, seq uint64) error {
		_, err := client.PublishIfLastSubjectSequence(ctx, stream, bus.SubjectWrite{Subject: subject, Data: []byte(`{"test":"condition"}`)}, condition, seq)
		return err
	}
	replacedCopy, replacedMailbox := a.CopyFence(), a.MailboxFence()
	if err := a.RefreshFences(ctx); err != nil {
		t.Fatalf("A's refresh of its fences: %v", err)
	}
	copyFence, mailboxFence := a.CopyFence(), a.MailboxFence()
	mailbox := mailboxOf(t, sid(p), ctxN(1))
	for _, row := range []struct {
		what, stream, subject, condition string
		replaced, current                uint64
	}{
		{"a control record under the copy fence", bus.Stream, native.RetirementRequestSubject(p), copyFence.Subject, replacedCopy.Seq, copyFence.Seq},
		{"a copy under the mailbox fence", native.MailboxStream, mailbox, mailboxFence.Subject, replacedMailbox.Seq, mailboxFence.Seq},
		{"a version of the copy fence", bus.Stream, copyFence.Subject, "", replacedCopy.Seq, copyFence.Seq},
		{"a version of the mailbox fence", native.MailboxStream, mailboxFence.Subject, "", replacedMailbox.Seq, mailboxFence.Seq},
	} {
		requireRefusedByFence(t, fmt.Sprintf("%s on the version at %d the refresh replaced", row.what, row.replaced), write(row.stream, row.subject, row.condition, row.replaced))
		if err := write(row.stream, row.subject, row.condition, row.current); err != nil {
			t.Fatalf("%s on its current version at %d: %v", row.what, row.current, err)
		}
	}

	heads := fanouttest.ContextHeads(t, w.ops)
	c := heads.Context("ses_condition", "infra", false, project)
	c.Register("notifications.team.alpha")
	headKey, err := native.ContextHeadKeySubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the head key's subject: %v", err)
	}
	records := w.ops.Leader(store.ContextRecordsStream)
	stored, err := records.LastBySubject(ctx, store.ContextRecordsStream, headKey)
	if err != nil {
		t.Fatalf("read the head key at its leader: %v", err)
	}
	requireRefusedByFence(t, fmt.Sprintf("the head key's confirmation on revision %d, below its newest", stored.Sequence-1),
		write(store.ContextRecordsStream, headKey, "", stored.Sequence-1))
	if again, err := records.LastBySubject(ctx, store.ContextRecordsStream, headKey); err != nil || again.Sequence != stored.Sequence {
		t.Fatalf("the head key after the refused confirmation is at %d, %v; want its revision %d", again.Sequence, err, stored.Sequence)
	}
	if err := write(store.ContextRecordsStream, headKey, "", stored.Sequence); err != nil {
		t.Fatalf("the head key's confirmation on its revision %d: %v", stored.Sequence, err)
	}

	seq := w.beside(t, native.MailboxStream, p)
	if err := deleteAs(t, client, native.MailboxStream, seq); err != nil {
		t.Fatalf("delete the message at %d of %s: %v", seq, native.MailboxStream, err)
	}
	if err := deleteAs(t, client, native.MailboxStream, seq); err == nil {
		t.Fatalf("a delete of the message at %d of %s, which a delete took already, was answered as done", seq, native.MailboxStream)
	}
}

// deleteAs deletes the message at seq of stream as client, by the request fan-out sends, and
// returns the stream's refusal.
func deleteAs(t *testing.T, client *bus.Client, stream string, seq uint64) error {
	t.Helper()
	reply, err := client.Conn.RequestWithContext(testnats.Context(t), deleteSubject(stream), []byte(deleteRequestOf(seq)+`"no_erase":true}`))
	if err != nil {
		t.Fatalf("send the delete of %d of %s: %v", seq, stream, err)
	}
	var answer struct {
		Success bool                `json:"success"`
		Error   *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		t.Fatalf("decode the answer to the delete of %d of %s: %v", seq, stream, err)
	}
	if answer.Error != nil {
		return answer.Error
	}
	if !answer.Success {
		t.Fatalf("the delete of %d of %s was answered %s", seq, stream, reply.Data)
	}
	return nil
}
