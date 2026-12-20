//go:build natslive

package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
	// install is a contender's step that installs this fence; before takes the steps of its
	// acquisition that come before it, after the owner key, and after those that come after it,
	// before its activation.
	install func(*store.Contender, context.Context) error
	before  func(*testing.T, *store.Contender)
	after   func(*testing.T, *store.Contender)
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
		after: func(t *testing.T, c *store.Contender) {
			t.Helper()
			if err := c.InstallMailboxFence(testnats.Context(t)); err != nil {
				t.Fatalf("install the mailbox fence: %v", err)
			}
		},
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
		after: func(*testing.T, *store.Contender) {},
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

// Each fence holds exactly one version between its owner's writes. An owner's acquisition stores
// one version of each, with no Nats-TTL, since ENVOY_MAILBOXES keeps a message with no TTL for
// ever, and no Nats-Msg-Id. The refresh at the daily tick of the owner's Run, on the fake clock it
// takes and with no wait, stores a new version of each that names the one it replaced, deletes
// that one, and records both new sequences in the owner key: a copy under the old mailbox-fence
// sequence is refused, and one under the new is stored.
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
		v := w.requireVersions(t, fence.stream, fence.subject(p), 1)[0]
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

// An owner deletes nothing but older versions of its own fence subjects, each by its sequence
// once a read at the stream's leader shows the version there. A message stored just below the
// version a refresh stores, in each stream, and another partition's fence versions, stay stored.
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
	notifications, err := w.operator.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	withCells := notifications.CachedInfo().Config
	withCells.Subjects = append(withCells.Subjects, "notifications.envoy.writer.role-service.>")
	if _, err := w.operator.UpdateStream(testnats.Context(t), withCells); err != nil {
		t.Fatalf("capture the role service's writer cells in %s: %v", bus.Stream, err)
	}
	cellSentinels := map[string][]uint64{}
	for _, fence := range fenceKinds {
		body := w.messageAt(t, fence.stream, fence.of(a).Seq).Data
		// The second sentinel has the exact body cleanup is to delete on our own subject.
		// Its foreign subject alone must protect it; no role-service codec is under test.
		for _, data := range [][]byte{[]byte(`{"sentinel":"role-service subject isolation"}`), body} {
			ack, err := w.operator.Publish(testnats.Context(t), cellSubjects[fence.stream], data)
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
		v := w.requireVersions(t, fence.stream, fence.subject(0), 1)[0]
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

// A refresh deletes every version older than the fence's current one before it stores, and the
// version it replaced after; a takeover stores first, so a former owner's leftover costs it no
// delete, and the owner it makes removes the leftover after (store.Owner.RemoveLeftovers). A's
// refresh stores its new version and stops before it deletes the one it replaced, which stays
// beside the new version. B takes the partition over: held at its delete of the version its
// install replaced, A's newest, the fence holds A's two versions and B's, three; once that delete
// goes on, A's first and B's. Then either B, active, removes its leftovers, which leaves B's
// version alone; or B refreshes, which deletes A's first before it stores: held at that delete,
// the fence holds A's first and B's version, not B's next, and B's next alone once the refresh
// ends. The writer's message stored just below each stored version stays stored.
func TestATakeoverRemovesALeftoverAfterItInstallsAndARefreshBeforeItStores(t *testing.T) {
	w := startWorld(t)
	for i, fence := range fenceKinds {
		for j, then := range []string{"B removes its leftovers", "B refreshes"} {
			t.Run(fence.name+", "+then, func(t *testing.T) {
				p := uint32(2*i + j)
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
				heldB := bProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(leftover[1].seq))
				installedB := make(chan error, 1)
				go func() { installedB <- fence.install(b, testnats.Context(t)) }()
				testwait.Receive(t, "B's delete of the version its install replaced", heldB.Held())
				during := w.requireVersions(t, fence.stream, fence.subject(p), 1, 1, 2)
				if during[0].seq != installed.seq || during[1].seq != leftover[1].seq || during[2].seq != belowB+1 {
					t.Fatalf("B's install, held at its delete of the version it replaced, left %+v, want A's first at %d, A's newest at %d and B's at %d", during, installed.seq, leftover[1].seq, belowB+1)
				}
				heldB.Release()
				if err := testwait.Receive(t, "B's install to end", installedB); err != nil {
					t.Fatalf("B's install of %s: %v", fence.name, err)
				}
				if got := w.requireVersions(t, fence.stream, fence.subject(p), 1, 2); got[0].seq != installed.seq || got[1].seq != during[2].seq {
					t.Fatalf("B's install left %+v, want A's first at %d beside B's at %d", got, installed.seq, during[2].seq)
				}
				fence.after(t, b)
				owner, err := b.Activate(testnats.Context(t))
				if err != nil {
					t.Fatalf("activate B: %v", err)
				}

				switch j {
				case 0:
					if err := owner.RemoveLeftovers(testnats.Context(t)); err != nil {
						t.Fatalf("B's removal of its leftovers: %v", err)
					}
					if got := w.requireVersions(t, fence.stream, fence.subject(p), 2); got[0].seq != during[2].seq {
						t.Fatalf("B's removal of its leftovers left %+v, want B's version at %d alone", got, during[2].seq)
					}
				case 1:
					heldOlder := bProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(installed.seq))
					refreshedB := make(chan error, 1)
					go func() { refreshedB <- owner.RefreshFences(testnats.Context(t)) }()
					testwait.Receive(t, "B's refresh's delete of A's first version", heldOlder.Held())
					if got := w.requireVersions(t, fence.stream, fence.subject(p), 1, 2); got[1].seq != during[2].seq {
						t.Fatalf("B's refresh, held at its delete of A's first version, left %+v, want A's first and B's version at %d alone", got, during[2].seq)
					}
					heldOlder.Release()
					if err := testwait.Receive(t, "B's refresh to end", refreshedB); err != nil {
						t.Fatalf("B's refresh: %v", err)
					}
					if got := w.requireVersions(t, fence.stream, fence.subject(p), 2); got[0].seq != fence.of(owner).Seq {
						t.Fatalf("B's refresh left %+v, want its new version at %d alone", got, fence.of(owner).Seq)
					}
				}
				w.requireStored(t, fence.stream, "the writer's message beside the fence", belowA, belowB)
			})
		}
	}
}

// A takeover that finds three versions of a fence, after a contender crashed mid-takeover, deletes
// the oldest before it stores, so the fence never holds four. A's refresh stores its new version
// and stops before it deletes its first; B's takeover stores its version and stops before it
// deletes A's newest, the version it replaced, which leaves three versions. C's takeover deletes
// A's first before it stores: held at that delete, the fence holds A's two versions and B's, not
// C's. Held at its delete of B's version, the one it replaced, the fence holds A's newest, B's and
// C's, three; once that delete goes on, A's newest and C's.
func TestATakeoverThatFindsThreeVersionsDeletesTheOldestBeforeItStores(t *testing.T) {
	w := startWorld(t)
	for i, fence := range fenceKinds {
		t.Run(fence.name, func(t *testing.T) {
			p := uint32(i)
			a, _, aProxy := w.acquire(t, 0, config(p, holderA))
			installed := w.requireVersions(t, fence.stream, fence.subject(p), 1)[0]
			heldA := aProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(installed.seq))
			ctxA, cancelA := context.WithCancel(testnats.Context(t))
			refreshed := make(chan error, 1)
			go func() { refreshed <- a.RefreshFences(ctxA) }()
			testwait.Receive(t, "A's delete of the version its refresh replaced", heldA.Held())
			newestA := w.requireVersions(t, fence.stream, fence.subject(p), 1, 1)[1]
			cancelA()
			testwait.Receive(t, "A's stopped refresh to end", refreshed)

			b, _, bProxy := w.contender(t, 1, config(p, holderB))
			takeKey(t, b)
			fence.before(t, b)
			heldB := bProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(newestA.seq))
			ctxB, cancelB := context.WithCancel(testnats.Context(t))
			stoppedB := make(chan error, 1)
			go func() { stoppedB <- fence.install(b, ctxB) }()
			testwait.Receive(t, "B's delete of the version its install replaced", heldB.Held())
			three := w.requireVersions(t, fence.stream, fence.subject(p), 1, 1, 2)
			cancelB()
			testwait.Receive(t, "B's stopped install to end", stoppedB)

			c, _, cProxy := w.contender(t, 2, config(p, "replica-c"))
			takeKey(t, c)
			fence.before(t, c)
			heldOldest := cProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(installed.seq))
			heldReplaced := cProxy.Withhold(deleteSubject(fence.stream), deleteRequestOf(three[2].seq))
			done := make(chan error, 1)
			go func() { done <- fence.install(c, testnats.Context(t)) }()
			reached := testwait.Until(t, "C's delete of A's first version, or of the version it replaced", func() (string, bool) {
				select {
				case <-heldOldest.Held():
					return "its delete of A's first version", true
				case <-heldReplaced.Held():
					return "its delete of B's version, after its store", true
				default:
					return "", false
				}
			})
			if reached != "its delete of A's first version" {
				t.Fatalf("C's takeover reached %s first, with %+v stored: it stored beside three versions", reached, w.versions(t, fence.stream, fence.subject(p)))
			}
			w.requireVersions(t, fence.stream, fence.subject(p), 1, 1, 2)
			heldOldest.Release()
			testwait.Receive(t, "C's delete of B's version, the one it replaced", heldReplaced.Held())
			during := w.requireVersions(t, fence.stream, fence.subject(p), 1, 2, 3)
			if during[0].seq != newestA.seq || during[1].seq != three[2].seq {
				t.Fatalf("C's install, held at its delete of the version it replaced, left %+v, want A's newest at %d, B's at %d and C's", during, newestA.seq, three[2].seq)
			}
			heldReplaced.Release()
			if err := testwait.Receive(t, "C's install to end", done); err != nil {
				t.Fatalf("C's install of %s: %v", fence.name, err)
			}
			if got := w.requireVersions(t, fence.stream, fence.subject(p), 1, 3); got[0].seq != newestA.seq || got[1].seq != during[2].seq {
				t.Fatalf("C's install left %+v, want A's newest at %d beside C's at %d", got, newestA.seq, during[2].seq)
			}
		})
	}
}
