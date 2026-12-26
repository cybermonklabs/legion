//go:build natslive

// The control store, ENVOY_CONTROL: partition 0's control fence, installed in its acquisition beside
// its copy and mailbox fences, and the leading copy of each pass record, stored there before the
// pass is stored in ENVOY_NOTIFICATIONS. Every read is at a stream's leader, as the operator.

package store_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A watch of partition 0's owner key from before its acquisition captures the revision that sets
// it active: that revision names the control fence's version, which ENVOY_CONTROL stored before it,
// as the first message the stream holds, so nothing is written there before the fence. A later
// term's acquisition stores its own version, and the earlier owner's write under its version is
// refused while the later owner's lands.
func TestPartitionZeroInstallsItsControlFenceBeforeItsFirstControlWrite(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	bucket, err := w.ops.JetStream(stateStream).KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutStateBucket, err)
	}
	watcher, err := bucket.Watch(ctx, store.OwnerKey(0), jetstream.UpdatesOnly())
	if err != nil {
		t.Fatalf("watch partition 0's owner key: %v", err)
	}
	defer watcher.Stop()

	a, aJS, _ := w.acquire(t, 0, config(0, holderA))
	var active jetstream.KeyValueEntry
	var record listenerwire.FanoutOwner
	for active == nil {
		entry := testwait.Receive(t, "the next revision of partition 0's owner key", watcher.Updates())
		if entry == nil {
			continue
		}
		if record, err = listenerwire.DecodeFanout[listenerwire.FanoutOwner](entry.Value()); err != nil {
			t.Fatalf("decode partition 0's owner key at %d: %v", entry.Revision(), err)
		}
		if record.Phase == listenerwire.FanoutPhaseActive {
			active = entry
		}
	}
	versions := w.requireVersions(t, topology.ControlStream, store.ControlFenceSubject, 1)
	if record.ControlFenceSeq == nil || *record.ControlFenceSeq != versions[0].seq || a.ControlFence().Seq != versions[0].seq {
		t.Fatalf("the revision %d that set partition 0 active names the control fence at %v and its owner writes under %d, want the version at %d",
			active.Revision(), record.ControlFenceSeq, a.ControlFence().Seq, versions[0].seq)
	}
	stored, err := w.ops.Leader(topology.ControlStream).MessageAt(ctx, topology.ControlStream, versions[0].seq)
	if err != nil {
		t.Fatalf("read the control fence's version at %d: %v", versions[0].seq, err)
	}
	if !stored.Time.Before(active.Created()) {
		t.Fatalf("the control fence's version was stored at %v, not before the revision that set partition 0 active at %v", stored.Time, active.Created())
	}
	if first, err := w.ops.Leader(topology.ControlStream).NextBySubject(ctx, topology.ControlStream, ">", 0); err != nil || first.Sequence != versions[0].seq {
		t.Fatalf("%s's first message is at %d (%v), want the control fence's version at %d", topology.ControlStream, first.Sequence, err, versions[0].seq)
	}
	if _, err := passCopyUnder(t, aJS, a.ControlFence()); err != nil {
		t.Fatalf("A's write under its control fence: %v", err)
	}

	b, bJS, _ := w.acquire(t, 1, config(0, holderB))
	w.requireVersions(t, topology.ControlStream, store.ControlFenceSubject, 1, 2)
	_, err = passCopyUnder(t, aJS, a.ControlFence())
	requireRefusedByFence(t, "A's write under its control fence after B's acquisition", err)
	if _, err := passCopyUnder(t, bJS, b.ControlFence()); err != nil {
		t.Fatalf("B's write under its control fence: %v", err)
	}
}

// Twenty passes of partition 0's authority writer, a pass falling due every 20 ms. The rig holds
// each pass record's publish on notifications.envoy.authority.pass until the lead checker has read
// both stores, and the 3rd, 7th, 12th and 18th for 100 ms more, so a next pass is due while the
// write is held, less than the writer's acknowledgement wait. While a write is held, ENVOY_CONTROL
// already stores its copy and leads ENVOY_NOTIFICATIONS by that one pass, whose decided fields the
// held write carries once stored; at every step the lead checker holds. Once the passes end, the
// stored times of both stores give the order of each pass's writes: ENVOY_CONTROL stored copy k+1
// after ENVOY_NOTIFICATIONS stored pass k.
func TestEachPassIsStoredInTheControlStoreBeforeTheNotificationsStream(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{PassEvery: 20 * time.Millisecond}, "P01")
	// A pass record's body holds "projects"; a validation record's, empty, does not.
	hold := proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx) }()
	defer func() {
		cancel()
		hold.Release()
		testwait.Receive(t, "the authority writer's Run to end", ran)
	}()

	long := map[int]bool{3: true, 7: true, 12: true, 18: true}
	for k := 1; k <= 20; k++ {
		testwait.Receive(t, "pass "+strconv.Itoa(k)+"'s record to leave the writer", hold.Held())
		lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		if got := len(lead.Notifications.Passes()); lead.Ahead != 1 || got != k-1 {
			t.Fatalf("while pass %d's record is held, ENVOY_CONTROL leads by %d over %d passes, want by its copy alone over %d", k, lead.Ahead, got, k-1)
		}
		copies := lead.Control.Passes()
		copied := copies[len(copies)-1]
		if long[k] {
			time.Sleep(100 * time.Millisecond)
			if again := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}); again.Ahead != 1 || len(again.Control.Passes()) != len(copies) {
				t.Fatalf("after pass %d's record was held through a next pass's due time, ENVOY_CONTROL leads by %d with %d copies, want by the held pass's copy alone, of %d", k, again.Ahead, len(again.Control.Passes()), len(copies))
			}
		}
		held := hold
		hold = proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
		held.Release()
		awaitPasses(t, w, k)
		if got := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes()[k-1]; !fanouttest.SameDecided(got.Record, copied.Record) {
			t.Fatalf("pass %d was stored with %+v, want the decided fields of its copy, %+v", k, got.Record, copied.Record)
		}
	}
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{AheadAllowed: true})
	copies, passes := lead.Control.Passes(), lead.Notifications.Passes()
	for k := 1; k < 20 && k < len(copies); k++ {
		if !copies[k].StoredAt.After(passes[k-1].StoredAt) {
			t.Errorf("ENVOY_CONTROL stored copy %d at %s, not after ENVOY_NOTIFICATIONS stored pass %d at %s", k+1, copies[k].StoredAt, k, passes[k-1].StoredAt)
		}
	}
}

// awaitPasses waits until ENVOY_NOTIFICATIONS holds at least n pass records, read at its leader,
// and answers how many it holds.
func awaitPasses(t *testing.T, w *world, n int) int {
	t.Helper()
	return testwait.Until(t, "ENVOY_NOTIFICATIONS to hold "+strconv.Itoa(n)+" pass records", func() (int, bool) {
		got := 0
		for _, rec := range w.authorityRecords(t, 0) {
			if rec.pass != nil {
				got++
			}
		}
		return got, got >= n
	})
}

// The cut rows' schedules: the stopped owner's pass k+1 is a later pass of its term (cutLater), its
// term's first (cutFirstOfTerm), a later one whose takeover's first read of ENVOY_CONTROL's pass
// subject comes from a deposed leader that lacks copy k+1 (cutStaleControl), its term's first,
// whose takeover's first read of ENVOY_NOTIFICATIONS' pass subject answers pass k, as a deposed
// leader that lacks the term's validation record does (cutStaleNotifications), or the first pass
// of a fresh start with no restore, so ENVOY_NOTIFICATIONS' pass subject holds that term's
// validation record alone and ENVOY_CONTROL's one copy names the stream's current identity
// (cutFreshStart).
const (
	cutLater = iota
	cutFirstOfTerm
	cutStaleControl
	cutStaleNotifications
	cutFreshStart
)

// cutLead is what a cut schedule leaves and reads: the stopped owner's copy of pass k+1, R,
// ENVOY_NOTIFICATIONS' last message on the pass subject when it stopped, and the stored sequence
// of ENVOY_NOTIFICATIONS before the new owner's takeover.
type cutLead struct {
	copied fanouttest.PassLink
	tip    uint64
	after  uint64
}

// cutSchedule is how partition 0's owner comes to stop with pass k+1's copy stored in ENVOY_CONTROL
// alone (cutAfterCopy).
type cutSchedule struct {
	// passes is how many passes the owner stores before pass k+1, each through pass where it is
	// set, which runs pass n with the owner's writer a, whose connection proxy relays.
	passes int
	pass   func(n int, a *store.AuthorityWriter, proxy *testnats.Proxy)
	// projects are the writer's required projects, P01 alone where nil.
	projects []string
	// firstOfTerm has a new owner take partition 0 after those passes and store pass k+1 as its
	// term's first.
	firstOfTerm bool
	// before runs just before pass k+1.
	before func()
	// loseCopyAnswer drops the stream's answer to pass k+1's copy, which then lands unanswered;
	// otherwise pass k+1's ENVOY_NOTIFICATIONS write is held, and stop ends it, answering what runs
	// once the owner stopped: by default the proxy cuts the owner's connection and the held write is
	// dropped.
	loseCopyAnswer bool
	stop           func(proxy *testnats.Proxy, hold *testnats.Withheld) (after func())
	// wantStop is the cause the owner must stop with; nil for any.
	wantStop error
}

// cutAfterCopy runs s with cipher: partition 0's owner stores its passes, then pass k+1's copy in
// ENVOY_CONTROL, and stops before ENVOY_NOTIFICATIONS stores pass k+1, leaving ENVOY_CONTROL one
// pass ahead.
func (w *world) cutAfterCopy(t *testing.T, cipher *cipherRig, s cutSchedule) cutLead {
	t.Helper()
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	projects := s.projects
	if projects == nil {
		projects = []string{"P01"}
	}
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, projects...)
	for n := 1; n <= s.passes; n++ {
		if s.pass != nil {
			s.pass(n, a, proxy)
		} else {
			pass(t, a)
		}
	}
	if s.firstOfTerm {
		owner, _, proxy = w.acquire(t, 1, config(0, holderB))
		a = authorityWriter(t, owner, cipher, store.AuthorityConfig{}, projects...)
	}
	if s.before != nil {
		s.before()
	}
	ran := make(chan error, 1)
	var hold *testnats.Withheld
	if s.loseCopyAnswer {
		proxy.LoseAnswers(store.ControlPassSubject, `"projects"`, 1, 0)
	} else {
		// A pass record's body holds "projects"; a validation record's, empty, does not.
		hold = proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
	}
	go func() { ran <- passUndeadlined(a) }()
	after := func() {}
	if hold != nil {
		requireHeldBefore(t, "pass k+1's ENVOY_NOTIFICATIONS write to leave the writer", hold.Held(), ran)
		if lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}); lead.Ahead != 1 {
			t.Fatalf("with pass k+1's write held, ENVOY_CONTROL leads by %d, want by pass k+1's copy alone", lead.Ahead)
		}
		if s.stop != nil {
			after = s.stop(proxy, hold)
		} else {
			proxy.Cut()
			hold.Release()
		}
	}
	err := testwait.Receive(t, "pass k+1 to end with its owner's stop", ran)
	after()
	if stop := owner.Err(); err == nil || stop == nil || s.wantStop != nil && !errors.Is(stop, s.wantStop) {
		t.Fatalf("pass k+1 = %v, owner's stop %v; want an error and the owner stopped (%v)", err, stop, s.wantStop)
	}
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	if lead.Ahead != 1 || len(lead.Notifications.Passes()) != s.passes {
		t.Fatalf("once its owner stopped, ENVOY_CONTROL leads by %d over %d passes, want by pass k+1's copy alone over %d", lead.Ahead, len(lead.Notifications.Passes()), s.passes)
	}
	copies := lead.Control.Passes()
	cut := cutLead{copied: copies[len(copies)-1]}
	tip, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject)
	if err != nil {
		t.Fatalf("read R, ENVOY_NOTIFICATIONS' pass subject's last message: %v", err)
	}
	cut.tip = tip.Sequence
	return cut
}

// acquireOn acquires partition 0 as holder on conn, a connection as fan-out's storage user.
func acquireOn(t *testing.T, conn *natsgo.Conn, holder string) *store.Owner {
	t.Helper()
	owner, err := store.Acquire(testnats.Context(t), conn, config(0, holder))
	if err != nil {
		t.Fatalf("acquire partition 0 as %s: %v", holder, err)
	}
	return owner
}

// requireRepaired fails the test unless the records ENVOY_NOTIFICATIONS stored after cut.after
// begin with pass k+1, the copy's decided fields with its predecessor_seq naming R, and then the
// new term's validation record on the pass subject naming it, and unless that owner did not stop
// and ENVOY_NOTIFICATIONS holds pass k+1 once.
func (w *world) requireRepaired(t *testing.T, cut cutLead, owner *store.Owner) {
	t.Helper()
	if err := owner.Err(); err != nil {
		t.Fatalf("the new owner stopped: %v; want it running", err)
	}
	records := w.authorityRecords(t, cut.after)
	if len(records) < 2 || records[0].pass == nil || records[0].msg.Subject != native.AuthorityPassSubject ||
		!fanouttest.SameDecided(*records[0].pass, cut.copied.Record) || records[0].names != cut.tip {
		t.Fatalf("the takeover stored first %+v, want pass k+1 with its copy's decided fields %+v, naming R at %d", records, cut.copied.Record, cut.tip)
	}
	if !takeoverValidation(records[1]) || records[1].names != records[0].msg.Sequence {
		t.Fatalf("the takeover stored second %+v, want its term's validation record on the pass subject naming the repair at %d", records[1], records[0].msg.Sequence)
	}
	stored := 0
	for _, link := range fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes() {
		if fanouttest.SameDecided(link.Record, cut.copied.Record) {
			stored++
		}
	}
	if stored != 1 {
		t.Fatalf("ENVOY_NOTIFICATIONS holds pass k+1 %d times, want once", stored)
	}
}

// cutAndRepair runs schedule: partition 0's owner stores pass k, then pass k+1's copy in
// ENVOY_CONTROL, and stops before ENVOY_NOTIFICATIONS stores pass k+1 (cutAfterCopy); then a
// contender takes partition 0 and runs its first pass, whose takeover finds the lead of one and
// repairs it. It answers the cut and the contender.
func cutAndRepair(t *testing.T, w *world, schedule int) (cutLead, *store.Owner) {
	t.Helper()
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	firstOfTerm := schedule == cutFirstOfTerm || schedule == cutStaleNotifications
	member, holder := 1, holderB
	if firstOfTerm {
		member, holder = 2, holderC
	}
	conn, js, contenderProxy := w.fanout(t, member)
	stream, subject := topology.ControlStream, store.ControlPassSubject
	if schedule == cutStaleNotifications {
		stream, subject = bus.Stream, native.AuthorityPassSubject
	}
	get := fanouttest.MessageGet(stream)
	var older []testnats.Answer
	s := cutSchedule{passes: 1, firstOfTerm: firstOfTerm}
	if schedule == cutFreshStart {
		s.passes = 0
	}
	if schedule == cutStaleControl || schedule == cutStaleNotifications {
		s.before = func() {
			recorded := contenderProxy.RecordAnswers(get, fanouttest.LastRead(subject))
			if _, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(testnats.Context(t), stream, subject); err != nil {
				t.Fatalf("read %s's last message on %s, of pass k: %v", stream, subject, err)
			}
			if older = recorded.Answers(); len(older) != 1 {
				t.Fatalf("recorded %d answers to the read of %s's last message on %s, want one", len(older), stream, subject)
			}
		}
	}
	cut := w.cutAfterCopy(t, cipher, s)

	contender := acquireOn(t, conn, holder)
	var stale *testnats.ReplacedAnswers
	if older != nil {
		stale = contenderProxy.StaleAnswers(get, fanouttest.LastRead(subject), 1, older[0])
	}
	cut.after = w.lastSeq(t)
	pass(t, authorityWriter(t, contender, cipher, store.AuthorityConfig{}, "P01"))
	if stale != nil {
		fanouttest.RequireReplaced(t, "the takeover's first read of "+stream+"'s pass subject, of pass k", stale)
	}
	return cut, contender
}

// The owner of partition 0 stops after its leading copy of pass k+1 and before its
// ENVOY_NOTIFICATIONS write. The contender's takeover stores pass k+1 there, with the copy's
// decided fields and its predecessor_seq naming R, before its term's validation record on the pass
// subject, which names the repair, and before its own first pass. In the second schedule pass k+1
// is the first of its term, so R is that term's validation record; in the third, the takeover's
// first read of ENVOY_CONTROL's pass subject answers copy k, as a deposed leader that lacks copy
// k+1 does, which reads as a lead of zero: the validation record expecting copy k is refused,
// storing nothing, and the takeover reads both pass subjects again, proves copy k+1 and repairs it.
// In the fourth, R's read is answered "no message" while the stream's index lists the pass subject:
// the takeover answers unavailable and writes nothing in either stream until the read answers. In
// the fifth, ENVOY_NOTIFICATIONS' pass subject is empty beside a copy in ENVOY_CONTROL that names
// ENVOY_NOTIFICATIONS' identity after its one recorded restore: the takeover writes nothing and
// stops the owner at damage, a DamagedError of DamageLead naming the copy. In the sixth, a fresh
// start with no restore, the first term stores its validation record and its first copy and stops
// before its first pass lands, so ENVOY_CONTROL's one copy names ENVOY_NOTIFICATIONS' current
// identity beside a pass subject that holds that term's validation record alone: the next owner
// takes no damage stop and repairs the copy, as in the second schedule.
func TestATakeoverBetweenTheControlWriteAndTheStreamWriteRepairsTheLeadFirst(t *testing.T) {
	for _, row := range []struct {
		name     string
		schedule int
	}{
		{"a later pass of its term", cutLater},
		{"the first pass of its term", cutFirstOfTerm},
		{"a takeover whose first read of ENVOY_CONTROL is stale", cutStaleControl},
		{"a fresh start's first copy", cutFreshStart},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			cut, contender := cutAndRepair(t, w, row.schedule)
			w.requireRepaired(t, cut, contender)
			records := w.authorityRecords(t, cut.after)
			if last := records[len(records)-1]; len(records) < 3 || last.pass == nil || fanouttest.SameDecided(*last.pass, cut.copied.Record) {
				t.Fatalf("the new owner's first pass stored last %+v, want its own pass record after the takeover's two", last)
			}
			rTip, err := w.ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, cut.tip)
			if err != nil {
				t.Fatalf("read R at %d: %v", cut.tip, err)
			}
			firstOfTerm := row.schedule == cutFirstOfTerm || row.schedule == cutFreshStart
			if validation := decodeAuthority(t, rTip).validation; validation != firstOfTerm {
				t.Fatalf("R at %d is a validation record: %t, want %t", cut.tip, validation, firstOfTerm)
			}
			lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
			if lead.Ahead != 0 {
				t.Fatalf("after the new owner's first pass, ENVOY_CONTROL leads by %d, want 0", lead.Ahead)
			}
			var proofs []fanouttest.PassLink
			for _, link := range lead.Control.Links {
				if link.Validation && link.Seq > cut.copied.Seq {
					proofs = append(proofs, link)
				}
			}
			if len(proofs) != 1 || proofs[0].Names != cut.copied.Seq {
				t.Fatalf("ENVOY_CONTROL holds the validation records %+v after copy k+1, want the new term's one, naming copy k+1 at %d", proofs, cut.copied.Seq)
			}
		})
	}
	t.Run("a read of R listed and unreadable", func(t *testing.T) {
		w := startWorld(t)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		conn, _, proxy := w.fanout(t, 1)
		cut := w.cutAfterCopy(t, cipher, cutSchedule{passes: 1})
		contender := acquireOn(t, conn, holderB)
		writer := authorityWriter(t, contender, cipher, store.AuthorityConfig{}, "P01")
		unreadable := proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.LastRead(native.AuthorityPassSubject), testnats.UntilReleased)
		before := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		cut.after = w.lastSeq(t)
		if err := writer.TakeOver(testnats.Context(t)); !errors.Is(err, store.ErrKeyUnavailable) || contender.Err() != nil {
			t.Fatalf("the takeover while R's read answers no message = %v, owner's stop %v; want store.ErrKeyUnavailable and no stop", err, contender.Err())
		}
		during := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		if records := w.authorityRecords(t, cut.after); len(records) != 0 || len(during.Control.Links) != len(before.Control.Links) {
			t.Fatalf("the unavailable takeover stored %+v in ENVOY_NOTIFICATIONS and %d links in ENVOY_CONTROL over %d, want nothing in either", records, len(during.Control.Links), len(before.Control.Links))
		}
		unreadable.Release()
		if err := writer.TakeOver(testnats.Context(t)); err != nil {
			t.Fatalf("the takeover once R's read answers: %v", err)
		}
		w.requireRepaired(t, cut, contender)
	})
	t.Run("an empty pass subject beside a copy after an older restore", func(t *testing.T) {
		w := startWorld(t)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		restored := w.recordRecovery(t, bus.Stream, "notifications-restored", "restore-notifications")
		data, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{
			AuthorityIndexSeq: 1, Projects: []listenerwire.CatchupPassProject{{Project: "P01", Outcome: listenerwire.CatchupPassSucceeded}},
			ControlStreamID: w.streamID(t, topology.ControlStream), NotificationsStreamID: restored.To, CoveredSeq: 1, CoveredAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("encode the planted copy: %v", err)
		}
		ack, err := w.ops.JetStream(topology.ControlStream).Publish(testnats.Context(t), store.ControlPassSubject, data)
		if err != nil {
			t.Fatalf("plant a copy in %s: %v", topology.ControlStream, err)
		}
		owner, _, _ := w.acquire(t, 0, config(0, holderA))
		after := w.lastSeq(t)
		before := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{AheadAllowed: true})
		err = authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01").TakeOver(testnats.Context(t))
		var damaged *store.DamagedError
		if !errors.Is(err, store.ErrDamaged) || !errors.As(err, &damaged) || damaged.Kind != store.DamageLead || damaged.Stream != topology.ControlStream || damaged.Seq != ack.Sequence {
			t.Fatalf("the takeover beside the planted copy at %d = %v; want the damage stop naming that copy in %s", ack.Sequence, err, topology.ControlStream)
		}
		stopped := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{AheadAllowed: true})
		if records := w.authorityRecords(t, after); len(records) != 0 || len(stopped.Control.Links) != len(before.Control.Links) {
			t.Fatalf("the stopped takeover stored %+v in ENVOY_NOTIFICATIONS and %d links in ENVOY_CONTROL over %d, want nothing in either", records, len(stopped.Control.Links), len(before.Control.Links))
		}
	})
}

// After the cut row's repair, every record on each stream's pass subject decodes as a link of that
// stream's chain and names the record stored before it there (CheckLead): the repair in
// ENVOY_NOTIFICATIONS names pass k, the record just before it, and each copy in ENVOY_CONTROL names
// the record before it there. The copies and the passes pair one to one, in order, each pair with
// the same decided fields.
func TestTheChainDecodesAfterATakeoverRepairsALead(t *testing.T) {
	w := startWorld(t)
	cut, _ := cutAndRepair(t, w, cutLater)
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	links := lead.Notifications.Links
	repaired := slices.IndexFunc(links, func(link fanouttest.PassLink) bool { return link.Seq > cut.after })
	if repaired < 1 || links[repaired].Validation || links[repaired].Names != links[repaired-1].Seq || links[repaired-1].Validation {
		t.Fatalf("ENVOY_NOTIFICATIONS' pass subject holds %+v, want the repair after %d naming pass k, the record just before it", links, cut.after)
	}
	copies, passes := lead.Control.Passes(), lead.Notifications.Passes()
	if len(copies) != 3 || len(passes) != 3 {
		t.Fatalf("the stores hold %d copies and %d passes, want three of each: k, k+1 and the new owner's first", len(copies), len(passes))
	}
	for i := range copies {
		if !fanouttest.SameDecided(copies[i].Record, passes[i].Record) {
			t.Errorf("copy %d at %d carries %+v, want the decided fields of pass %d at %d, %+v", i+1, copies[i].Seq, copies[i].Record, i+1, passes[i].Seq, passes[i].Record)
		}
	}
}

// Two owners race the repair. A stale contender takes partition 0 over the stopped owner and is
// held by the rig's proxy once it read both pass subjects, with its repair sent and not yet
// received; the current owner, a later term, takes partition 0 and repairs. Once released, the
// stale contender's repair is refused by its condition on R, the tip having moved, which stops no
// owner: it reads both pass subjects again, once each, finds a lead of zero and writes no second
// repair, and the proxy ends its connection before it stores a validation record. Its takeover's
// error is no fence refusal, and ENVOY_NOTIFICATIONS holds pass k+1 once. In the second schedule,
// the cut row's second, the takeover's first read of R answers pass k, where R is the term's
// validation record: the repair's condition refuses it, and the owner reads again and lands the
// repair once.
func TestTwoOwnersRacingTheRepairWriteLandItOnce(t *testing.T) {
	t.Run("a stale contender", func(t *testing.T) {
		w := startWorld(t)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		staleConn, _, staleProxy := w.fanout(t, 1)
		cut := w.cutAfterCopy(t, cipher, cutSchedule{passes: 1})
		stale := authorityWriter(t, acquireOn(t, staleConn, holderB), cipher, store.AuthorityConfig{}, "P01")
		repairHeld := staleProxy.Withhold(native.AuthorityPassSubject, `"projects"`)
		ran := make(chan error, 1)
		go func() { ran <- stale.TakeOver(testnats.Context(t)) }()
		requireHeldBefore(t, "the stale contender's repair to leave it", repairHeld.Held(), ran)

		cut.after = w.lastSeq(t)
		current, _, _ := w.acquire(t, 2, config(0, holderC))
		if err := authorityWriter(t, current, cipher, store.AuthorityConfig{}, "P01").TakeOver(testnats.Context(t)); err != nil {
			t.Fatalf("the current owner's takeover: %v", err)
		}
		w.requireRepaired(t, cut, current)
		readsOfR := staleProxy.RecordAnswers(fanouttest.MessageGet(bus.Stream), fanouttest.LastRead(native.AuthorityPassSubject))
		readsOfC := staleProxy.RecordAnswers(fanouttest.MessageGet(topology.ControlStream), fanouttest.LastRead(store.ControlPassSubject))
		validationHeld := staleProxy.Withhold(native.AuthorityPassSubject, listenerwire.CatchupAuthorityValidationHeader)
		repairHeld.Release()
		requireHeldBefore(t, "the stale contender's validation record to leave it", validationHeld.Held(), ran)
		staleProxy.Cut()
		validationHeld.Release()
		err := testwait.Receive(t, "the stale contender's takeover to end", ran)
		if err == nil || errors.Is(err, store.ErrFenceRefused) {
			t.Fatalf("the stale contender's takeover = %v, want its unanswered validation record's error and no fence refusal", err)
		}
		if r, c := len(readsOfR.Answers()), len(readsOfC.Answers()); r != 1 || c != 1 {
			t.Fatalf("after its refused repair, the stale contender read R %d times and ENVOY_CONTROL's pass subject %d times, want each once", r, c)
		}
		w.requireRepaired(t, cut, current)
		if records := w.authorityRecords(t, cut.after); len(records) != 2 {
			t.Fatalf("ENVOY_NOTIFICATIONS stored %+v after the stale contender's reads, want the current owner's repair and validation record alone", records)
		}
	})
	t.Run("a stale read of R", func(t *testing.T) {
		w := startWorld(t)
		cut, contender := cutAndRepair(t, w, cutStaleNotifications)
		w.requireRepaired(t, cut, contender)
	})
}

// The deposed contender's late repair is a race write the chain passes over. From the cut row's
// stop, ENVOY_CONTROL leads by copy k. Contender B takes partition 0, reads both pass subjects'
// tips and is held at its proxy on its ENVOY_CONTROL validation record. C takes partition 0 over,
// repairs pass k, stores its term's validation records and copy k+1, and the rig holds C's
// ENVOY_NOTIFICATIONS write of pass k+1 at C's proxy, matched by that pass's body alone, armed
// while the Cipher stand-in holds C's pass-k+1 reads: the one stand-in of Dispatch's project
// records makes P01 public after the stop, so copy k and C's repair of it name P01 private and C's
// pass k+1 alone names it public. Released on that hold, B's validation record is refused by the
// tip; B reads both pass subjects again, proves copy k+1, reads R, C's validation record, finds a
// lead of one, repairs it with copy k+1's decided fields and stores its validation record, none of
// which carries a fence. Once B's validation record is stored the rig releases C's pass k+1, which
// lands on its copy fence alone, naming C's validation record, and B stops at its first fenced
// write. Every pass in ENVOY_NOTIFICATIONS carries the decided fields of a copy ENVOY_CONTROL held
// when the pass was written; the walk back from C's pass k+1 by predecessor_seq passes over B's
// repair and B's validation record; and B's repair landed once, for the one read of R it took
// after its release. The Cipher stand-in fails B's read of P01, so a repair of fields B computed
// itself would differ from copy k+1, since Dispatch's answer is B's as it is C's.
func TestADeposedContendersLateRepairIsARaceWriteTheChainPassesOver(t *testing.T) {
	w := startWorld(t)
	projects := []string{"P01", "P02"}
	cipherA, cipherB, cipherC := startCipher(t, projects...), startCipher(t, projects...), startCipher(t, projects...)
	cipherB.records, cipherC.records = cipherA.records, cipherA.records
	for _, c := range []*cipherRig{cipherA, cipherB, cipherC} {
		c.dispatch.answer("P01", "acme/pub")
		c.dispatch.answer("P02", "acme/other")
	}
	cipherB.dispatch.fail("P01")
	bConn, _, bProxy := w.fanout(t, 1)
	bAnswers := bProxy.RecordAnswers(native.AuthorityPassSubject, "")
	cut := w.cutAfterCopy(t, cipherA, cutSchedule{passes: 1, projects: projects})
	cipherA.records.Set("P01", string(native.ProjectVisibilityPublic), 2)
	bOwner := acquireOn(t, bConn, holderB)
	b := authorityWriter(t, bOwner, cipherB, store.AuthorityConfig{}, projects...)
	bProof := bProxy.Withhold(store.ControlPassSubject, listenerwire.CatchupAuthorityValidationHeader)
	bRan := make(chan error, 1)
	go func() { bRan <- passUndeadlined(b) }()
	requireHeldBefore(t, "B's validation record in ENVOY_CONTROL to leave it", bProof.Held(), bRan)

	after := w.lastSeq(t)
	cOwner, _, cProxy := w.acquire(t, 2, config(0, holderC))
	cAnswers := cProxy.RecordAnswers(native.AuthorityPassSubject, "")
	c := authorityWriter(t, cOwner, cipherC, store.AuthorityConfig{}, projects...)
	reads, release := cipherC.dispatch.hold("P01")
	cRan := make(chan error, 1)
	go func() { cRan <- passUndeadlined(c) }()
	requireHeldBefore(t, "C's pass-k+1 read of Cipher", reads, cRan)
	cPass := cProxy.Withhold(native.AuthorityPassSubject, `"visibility":"public"`)
	release()
	requireHeldBefore(t, "C's ENVOY_NOTIFICATIONS write of pass k+1 to leave it", cPass.Held(), cRan)

	readsOfR := bProxy.RecordAnswers(fanouttest.MessageGet(bus.Stream), fanouttest.LastRead(native.AuthorityPassSubject))
	bValidation := bProxy.RecordAnswers(native.AuthorityPassSubject, listenerwire.CatchupAuthorityValidationHeader)
	bProof.Release()
	testwait.Until(t, "B's validation record in ENVOY_NOTIFICATIONS to be stored", func() (int, bool) {
		n := len(bValidation.Answers())
		return n, n > 0
	})
	cPass.Release()
	if err := testwait.Receive(t, "C's pass k+1 to end", cRan); err != nil || cOwner.Err() != nil {
		t.Fatalf("C's pass = %v, C's stop %v; want pass k+1 stored and C running", err, cOwner.Err())
	}
	testwait.Receive(t, "B's pass to end", bRan)
	if stop := bOwner.Err(); !errors.Is(stop, store.ErrFenceRefused) {
		t.Fatalf("B's stop = %v, want store.ErrFenceRefused at its first fenced write", stop)
	}

	copies := passLinks(t, w, topology.ControlStream, store.ControlPassSubject)
	var copied fanouttest.PassLink
	for _, link := range copies {
		if !link.Validation {
			copied = link
		}
	}
	if line := projectLine(copied.Record, "P01"); line.Outcome != listenerwire.CatchupPassSucceeded || line.Visibility != native.ProjectVisibilityPublic {
		t.Fatalf("copy k+1 names P01 %+v, want it read and public, as neither copy k nor any pass B computed names it", line)
	}
	if line := projectLine(cut.copied.Record, "P01"); line.Visibility != native.ProjectVisibilityPrivate {
		t.Fatalf("copy k names P01 %+v, want it private, Dispatch's answer before the stop", line)
	}
	var records []authorityRecord
	for _, rec := range w.authorityRecords(t, after) {
		if rec.msg.Subject == native.AuthorityPassSubject {
			records = append(records, rec)
		}
	}
	if len(records) != 5 ||
		records[0].pass == nil || !fanouttest.SameDecided(*records[0].pass, cut.copied.Record) || records[0].names != cut.tip ||
		!records[1].validation || records[1].names != records[0].msg.Sequence ||
		records[2].pass == nil || !fanouttest.SameDecided(*records[2].pass, copied.Record) || records[2].names != records[1].msg.Sequence ||
		!records[3].validation || records[3].names != records[2].msg.Sequence ||
		records[4].pass == nil || !fanouttest.SameDecided(*records[4].pass, copied.Record) || records[4].names != records[1].msg.Sequence {
		t.Fatalf("ENVOY_NOTIFICATIONS' pass subject holds %+v after the cut, want C's repair of pass k, C's validation record, B's repair of copy k+1 and B's validation record, and C's pass k+1 naming C's validation record over B's two", records)
	}
	var answered []uint64
	for _, answer := range readsOfR.Answers() {
		var got struct {
			Message struct {
				Seq uint64 `json:"seq"`
			} `json:"message"`
		}
		if err := json.Unmarshal(answer.Data, &got); err != nil {
			t.Fatalf("B's read of R answered %q: %v", answer.Data, err)
		}
		answered = append(answered, got.Message.Seq)
	}
	if len(answered) != 2 || answered[0] != records[1].msg.Sequence || answered[1] < records[3].msg.Sequence {
		t.Fatalf("after its release, B's reads of R answered %v, want two: its takeover's read of the lead, answered C's validation record at %d, then its proof's read of the newest pass's lines (readLines), answered at or past B's validation record at %d",
			answered, records[1].msg.Sequence, records[3].msg.Sequence)
	}
	for _, p := range passLinks(t, w, bus.Stream, native.AuthorityPassSubject) {
		if p.Validation {
			continue
		}
		if !slices.ContainsFunc(copies, func(c fanouttest.PassLink) bool {
			return !c.Validation && fanouttest.SameDecided(c.Record, p.Record) && !c.StoredAt.After(p.StoredAt)
		}) {
			t.Errorf("the pass at %d carries %+v, the decided fields of no copy ENVOY_CONTROL held when it was written", p.Seq, p.Record)
		}
	}
	fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{Writers: []fanouttest.LeadWriter{
		{Name: holderB, CopyFence: bOwner.CopyFence().Seq, Answers: bAnswers},
		{Name: holderC, CopyFence: cOwner.CopyFence().Seq, Answers: cAnswers},
	}})
}

// projectLine is project's line of rec, the zero line where rec names no such project.
func projectLine(rec listenerwire.CatchupPassRecord, project string) listenerwire.CatchupPassProject {
	i := slices.IndexFunc(rec.Projects, func(line listenerwire.CatchupPassProject) bool { return line.Project == project })
	if i < 0 {
		return listenerwire.CatchupPassProject{}
	}
	return rec.Projects[i]
}

// passLinks is every message stream holds on subject, read at its leader as the operator and each
// decoded as a link of the stream's chain, with no check of the message each names.
func passLinks(t *testing.T, w *world, stream, subject string) []fanouttest.PassLink {
	t.Helper()
	leader := w.ops.Leader(stream)
	var out []fanouttest.PassLink
	for next := uint64(0); ; {
		msg, err := leader.NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read %s's messages on %s from %d: %v", stream, subject, next, err)
		}
		next = msg.Sequence + 1
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			t.Fatalf("the message at %d on %s in %s does not decode as a link of its chain: %v", msg.Sequence, subject, stream, err)
		}
		out = append(out, fanouttest.PassLink{Seq: msg.Sequence, StoredAt: msg.Time, Validation: link.Validation, Names: link.Names, Record: link.Record})
	}
}

// A lead of one is repaired after each way the write order leaves one. Refusal: once pass k+1's
// copy is stored, ENVOY_NOTIFICATIONS' largest message falls below the pass's size and the server
// refuses the pass definitely, and the owner stops (store.ErrPassRefused) rather than leave the
// copy behind. Timeout: the copy lands and its answer is lost, and the owner stops
// (store.ErrUnanswered). Empty: ENVOY_CONTROL holds no pass, and the owner's first pass's copy
// lands before it stops. Restored: a JetStream restore of ENVOY_CONTROL from a snapshot after pass
// 1, which keeps the control fence's version, brings it back behind pass 2; the owner takes the new
// identity before pass 3, whose copy lands before it stops, so the copy before C names the earlier
// identity. Aged out: pass k waits at a full ENVOY_NOTIFICATIONS and lands, copy k+1 lands, the
// owner stops, and copy k leaves ENVOY_CONTROL by its shortened age, so C's predecessor_seq is
// below the stream's first sequence; the fill is shorter than that age, so the control fence's
// version stands until copy k+1. Each next owner repairs the lead and does not stop. The restored
// row keeps its stores on disk, since its claim rests on a snapshot and restore; the others run on
// memory.
func TestALeadAfterARefusalOrAnEmptyControlStoreIsRepaired(t *testing.T) {
	const controlAge = 10 * time.Second
	for _, row := range []struct {
		name     string
		options  fanouttest.Options
		schedule func(t *testing.T, w *world) cutSchedule
	}{
		{"refusal", fanouttest.Options{}, func(t *testing.T, w *world) cutSchedule {
			return cutSchedule{passes: 1, wantStop: store.ErrPassRefused, stop: func(_ *testnats.Proxy, hold *testnats.Withheld) func() {
				restore := w.limitMessageSize(t, bus.Stream, 128)
				hold.Release()
				return restore
			}}
		}},
		{"timeout", fanouttest.Options{}, func(*testing.T, *world) cutSchedule {
			return cutSchedule{passes: 1, loseCopyAnswer: true, wantStop: store.ErrUnanswered}
		}},
		{"empty", fanouttest.Options{}, func(*testing.T, *world) cutSchedule { return cutSchedule{} }},
		{"restored", fanouttest.Options{FileStore: fanouttest.FileStoreSnapshot}, func(t *testing.T, w *world) cutSchedule {
			r := &restoreRig{world: w}
			var snap testnats.StreamSnapshot
			return cutSchedule{passes: 2, pass: func(n int, a *store.AuthorityWriter, _ *testnats.Proxy) {
				pass(t, a)
				switch n {
				case 1:
					snap = r.snapshot(t, topology.ControlStream)
				case 2:
					r.restore(t, topology.ControlStream, snap, "control-restored", "restore-control")
				}
			}}
		}},
		{"aged out", fanouttest.Options{NotificationsMaxBytes: roomLimit, ControlAge: controlAge}, func(t *testing.T, w *world) cutSchedule {
			return cutSchedule{passes: 1, pass: func(_ int, a *store.AuthorityWriter, proxy *testnats.Proxy) {
				answers := proxy.RecordAnswers(native.AuthorityPassSubject, `"projects"`)
				hold := proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
				ran := make(chan error, 1)
				go func() { ran <- a.Pass(testnats.Context(t)) }()
				testwait.Receive(t, "pass k's record to leave the writer", hold.Held())
				w.fillNotifications(t)
				hold.Release()
				testwait.Until(t, "pass k to be refused for room", func() (int, bool) {
					n := refusedForRoom(answers.Answers())
					return n, n > 0
				})
				w.makeRoom(t)
				if err := testwait.Receive(t, "pass k to land once there is room", ran); err != nil {
					t.Fatalf("pass k, which waited at a full %s: %v", bus.Stream, err)
				}
			}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorldOf(t, row.options)
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			conn, _, _ := w.fanout(t, 1)
			cut := w.cutAfterCopy(t, cipher, row.schedule(t, w))
			if row.options.ControlAge != 0 {
				copies := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()
				if len(copies) != 2 {
					t.Fatalf("ENVOY_CONTROL holds the copies %+v, want copies k and k+1", copies)
				}
				testwait.Until(t, "copy k to leave ENVOY_CONTROL by age", func() (uint64, bool) {
					s, err := w.ops.JetStream(topology.ControlStream).Stream(testnats.Context(t), topology.ControlStream)
					if err != nil {
						t.Fatalf("read %s: %v", topology.ControlStream, err)
					}
					first := s.CachedInfo().State.FirstSeq
					return first, first > copies[0].Seq
				})
			}
			contender := acquireOn(t, conn, holderB)
			cut.after = w.lastSeq(t)
			pass(t, authorityWriter(t, contender, cipher, store.AuthorityConfig{}, "P01"))
			w.requireRepaired(t, cut, contender)
			if lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}); lead.Ahead != 0 {
				t.Fatalf("after the new owner's first pass, ENVOY_CONTROL leads by %d, want 0", lead.Ahead)
			}
		})
	}
}

// passUndeadlined runs a's pass on a context with no deadline, as an arm's Run does, so a write
// whose answer is lost is bounded by its JetStream client's wait.
func passUndeadlined(a *store.AuthorityWriter) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	return a.Pass(ctx)
}

// requireHeldBefore waits until held says the proxy holds a write, and fails the test at once
// where ran, the writer's run, ends first, as a build that never sends that write does.
func requireHeldBefore(t *testing.T, what string, held <-chan struct{}, ran <-chan error) {
	t.Helper()
	select {
	case <-held:
	case err := <-ran:
		t.Fatalf("%s: the run ended first, with %v", what, err)
	}
}

// A write of the owner's first pass lands and its answer is lost: the pass record, a key's record
// or the index. The owner stops (store.ErrUnanswered) and reads nothing back. Where the pass record
// landed, the next owner's takeover finds a lead of zero, writes no copy, and its validation
// record names that pass; where a key's record landed, the next owner's pass proves the key's
// chain, its validation record on the key's subject naming that record; where the index landed,
// the next owner's pass stores its own index, which its pass record names. Each next owner goes on.
func TestATimedOutPassThatLandedLeavesNoLead(t *testing.T) {
	key := native.AuthorityRecordPrefix + "acme.pub"
	for _, row := range []struct {
		name, subject, contains string
	}{
		{"the pass record", native.AuthorityPassSubject, `"projects"`},
		{"a key's record", key, `"repositories"`},
		{"the index", native.AuthorityIndexSubject, `"keys"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			owner, _, proxy := w.acquire(t, 0, config(0, holderA))
			a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
			lost := proxy.LoseAnswers(row.subject, row.contains, 1, 0)
			err := passUndeadlined(a)
			testwait.Receive(t, "the lost answer of "+row.subject, lost.Lost())
			requireStop(t, "the pass whose write on "+row.subject+" went unanswered", err, store.ErrUnanswered)
			landed, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, row.subject)
			if err != nil {
				t.Fatalf("read the unanswered write on %s: %v", row.subject, err)
			}
			copies := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes())

			b, _, _ := w.acquire(t, 1, config(0, holderB))
			writer := authorityWriter(t, b, cipher, store.AuthorityConfig{}, "P01")
			after := w.lastSeq(t)
			if err := writer.TakeOver(testnats.Context(t)); err != nil {
				t.Fatalf("the next owner's takeover: %v", err)
			}
			lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
			if lead.Ahead != 0 || len(lead.Control.Passes()) != copies {
				t.Fatalf("after the next owner's takeover, ENVOY_CONTROL leads by %d with %d copies, want a lead of zero and the %d copies before it", lead.Ahead, len(lead.Control.Passes()), copies)
			}
			records := w.authorityRecords(t, after)
			if len(records) != 1 || !takeoverValidation(records[0]) {
				t.Fatalf("the next owner's takeover stored %+v, want its validation record on the pass subject alone", records)
			}
			if row.subject == native.AuthorityPassSubject && records[0].names != landed.Sequence {
				t.Fatalf("the takeover's validation record names %d, want the pass that landed unanswered at %d", records[0].names, landed.Sequence)
			}
			after = w.lastSeq(t)
			pass(t, writer)
			records = w.authorityRecords(t, after)
			switch row.subject {
			case key:
				first := slices.IndexFunc(records, func(rec authorityRecord) bool { return rec.validation && rec.msg.Subject == key })
				if first < 0 || records[first].names != landed.Sequence {
					t.Fatalf("the next owner's pass stored %+v, want a validation record on %s naming the record that landed unanswered at %d", records, key, landed.Sequence)
				}
			case native.AuthorityIndexSubject:
				last := records[len(records)-1]
				if last.pass == nil || last.pass.AuthorityIndexSeq <= landed.Sequence {
					t.Fatalf("the next owner's pass stored last %+v, want its pass record naming its own index after the one that landed unanswered at %d", last, landed.Sequence)
				}
			}
			if err := b.Err(); err != nil {
				t.Fatalf("the next owner stopped: %v", err)
			}
		})
	}
}

// A pass whose own context ends while one of its writes waits for its answer: the write's outcome
// is unknown, so the owner stops (store.ErrUnanswered), and the write lands once the proxy lets it
// go. The next owner's takeover reads both stores: where the write was the pass's copy, it repairs
// that copy into ENVOY_NOTIFICATIONS; where it was the pass record, which landed there, it finds a
// lead of nothing and repairs nothing; where it was the index, its first pass stores an index of
// its own, which its pass record names. After the takeover and again after the next owner's pass,
// ENVOY_NOTIFICATIONS holds each pass once, with no second copy; ENVOY_CONTROL then leads by
// nothing, and the next owner goes on.
func TestAPassCutByItsOwnContextStopsTheOwnerOnTheUnknownOutcome(t *testing.T) {
	for _, row := range []struct {
		name, subject, contains string
	}{
		{"its copy", store.ControlPassSubject, `"projects"`},
		{"its pass record", native.AuthorityPassSubject, `"projects"`},
		{"its index", native.AuthorityIndexSubject, `"keys"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			owner, _, proxy := w.acquire(t, 0, config(0, holderA))
			a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
			pass(t, a)
			cipher.dispatch.answer("P01", "acme/pub", "acme/two")
			stream := streamOf(row.subject)
			lastOn := func() uint64 {
				last, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, row.subject)
				if err != nil {
					t.Fatalf("read %s's last message: %v", row.subject, err)
				}
				return last.Sequence
			}
			before := lastOn()
			hold := proxy.Withhold(row.subject, row.contains)
			ctx, cancel := context.WithCancel(testnats.Context(t))
			ran := make(chan error, 1)
			go func() { ran <- a.Pass(ctx) }()
			requireHeldBefore(t, "the pass's write on "+row.subject+" to leave the writer", hold.Held(), ran)
			cancel()
			err := testwait.Receive(t, "the pass to end with its context", ran)
			hold.Release()
			requireStop(t, "the pass whose context ended at its write on "+row.subject, err, store.ErrUnanswered)
			if !errors.Is(owner.Err(), store.ErrUnanswered) {
				t.Fatalf("the owner's stop after the cut pass is %v, want store.ErrUnanswered", owner.Err())
			}
			landed := testwait.Until(t, "the held write on "+row.subject+" to land", func() (uint64, bool) {
				last := lastOn()
				return last, last > before
			})
			copies := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()

			b, _, _ := w.acquire(t, 1, config(0, holderB))
			writer := authorityWriter(t, b, cipher, store.AuthorityConfig{}, "P01")
			after := w.lastSeq(t)
			if err := writer.TakeOver(testnats.Context(t)); err != nil {
				t.Fatalf("the next owner's takeover: %v", err)
			}
			requireOneCopyEach(t, "after the next owner's takeover", fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}))
			records := w.authorityRecords(t, after)
			repaired := slices.ContainsFunc(records, func(rec authorityRecord) bool {
				return rec.pass != nil && fanouttest.SameDecided(*rec.pass, copies[len(copies)-1].Record)
			})
			if repaired != (row.subject == store.ControlPassSubject) {
				t.Fatalf("the next owner's takeover stored %+v; its repair of the newest copy %+v is %t, want %t", records, copies[len(copies)-1].Record, repaired, row.subject == store.ControlPassSubject)
			}
			after = w.lastSeq(t)
			pass(t, writer)
			if row.subject == native.AuthorityIndexSubject {
				records = w.authorityRecords(t, after)
				if last := records[len(records)-1]; last.pass == nil || last.pass.AuthorityIndexSeq <= landed {
					t.Fatalf("the next owner's pass stored last %+v, want its pass record naming its own index after the one that landed at %d", last, landed)
				}
			}
			lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
			if lead.Ahead != 0 || b.Err() != nil {
				t.Fatalf("after the next owner's pass ENVOY_CONTROL leads by %d and the next owner's stop is %v, want a lead of nothing and the owner running", lead.Ahead, b.Err())
			}
			requireOneCopyEach(t, "after the next owner's pass", lead)
		})
	}
}

// requireOneCopyEach fails the test unless ENVOY_NOTIFICATIONS holds, as lead read it, exactly one
// pass of the decided fields of each copy ENVOY_CONTROL holds: no copy lacks its pass, and no pass
// is stored twice, as a repair of a pass that already landed would store it.
func requireOneCopyEach(t *testing.T, when string, lead fanouttest.Lead) {
	t.Helper()
	for _, c := range lead.Control.Passes() {
		if n := lead.Notifications.Copies(c.Record); n != 1 {
			t.Fatalf("%s ENVOY_NOTIFICATIONS holds %d copies of the pass whose copy is at %d in ENVOY_CONTROL, %+v; want one, no second copy", when, n, c.Seq, c.Record)
		}
	}
}

// streamOf is the stream that captures subject: ENVOY_CONTROL for its subjects, and
// ENVOY_NOTIFICATIONS for fan-out's other control records.
func streamOf(subject string) string {
	if strings.HasPrefix(subject, topology.ControlFanoutPrefix) {
		return topology.ControlStream
	}
	return bus.Stream
}

// A write of a pass's copy that ENVOY_CONTROL refuses. Fence: the rig moves the control fence
// to another term's version, so the copy is refused by the fence: the owner stops
// (store.ErrFenceRefused), its context ends, which ends its pulls, it acknowledges nothing, its Run
// and so its liveness renewal end, and it stores no pass in ENVOY_NOTIFICATIONS. Definite refusal:
// ENVOY_CONTROL's largest message falls below the copy's size, so the server refuses the copy and
// stores nothing: the pass is discarded, the owner goes on, and its next pass, once the limit is
// back, reads Cipher again and is stored in both streams.
func TestAFailedControlStoreWriteStopsTheOwner(t *testing.T) {
	t.Run("fence", func(t *testing.T) {
		w := startWorld(t)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		owner, _, _ := w.acquire(t, 0, config(0, holderA))
		a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
		pass(t, a)
		ran := make(chan error, 1)
		go func() { ran <- owner.Run(testnats.Context(t)) }()
		moved, err := listenerwire.EncodeFanout(listenerwire.FanoutFence{Term: 99, Holder: holderC, Phase: listenerwire.FanoutPhaseActive, FenceSeq: owner.ControlFence().Seq})
		if err != nil {
			t.Fatalf("encode another term's control-fence version: %v", err)
		}
		fence := owner.ControlFence()
		if _, err := w.ops.Leader(topology.ControlStream).PublishIfLastSubjectSequence(testnats.Context(t), topology.ControlStream,
			bus.SubjectWrite{Subject: fence.Subject, Data: moved}, fence.Subject, fence.Seq); err != nil {
			t.Fatalf("move the control fence: %v", err)
		}
		after, copies := w.lastSeq(t), len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes())
		requireStop(t, "the pass whose copy the moved control fence refuses", a.Pass(testnats.Context(t)), store.ErrFenceRefused)
		if cause := context.Cause(owner.Context()); !errors.Is(cause, store.ErrFenceRefused) {
			t.Fatalf("the owner's context ended with %v, want its stop", cause)
		}
		requireStop(t, "the owner's Run", testwait.Receive(t, "the owner's Run and its renewal to end", ran), store.ErrFenceRefused)
		requireStop(t, "a hold of a source after the stop", owner.Hold(1, store.Delivery{Ack: func() error {
			t.Errorf("the owner acknowledged a source after its stop")
			return nil
		}}), store.ErrFenceRefused)
		if records := w.authorityRecords(t, after); len(records) != 0 {
			t.Fatalf("the stopped owner stored %+v in ENVOY_NOTIFICATIONS, want nothing", records)
		}
		if got := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()); got != copies {
			t.Fatalf("ENVOY_CONTROL holds %d copies, want the %d before the refused one", got, copies)
		}
	})
	t.Run("definite refusal", func(t *testing.T) {
		w := startWorld(t)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		owner, _, _ := w.acquire(t, 0, config(0, holderA))
		a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
		pass(t, a)
		before := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		after := w.lastSeq(t)
		restore := w.limitMessageSize(t, topology.ControlStream, 128)
		if err := a.Pass(testnats.Context(t)); err == nil || owner.Err() != nil {
			t.Fatalf("the pass whose copy ENVOY_CONTROL refuses = %v, owner's stop %v; want its refusal and no stop", err, owner.Err())
		}
		restore()
		refused := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		if len(refused.Control.Links) != len(before.Control.Links) || len(w.authorityRecords(t, after)) != 0 {
			t.Fatalf("the refused pass stored ENVOY_CONTROL's links %+v and ENVOY_NOTIFICATIONS' records after %d, want neither", refused.Control.Links, after)
		}
		cipher.dispatch.answer("P01", "acme/pub", "acme/two")
		pass(t, a)
		lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		records := w.authorityRecords(t, after)
		if lead.Ahead != 0 || !slices.ContainsFunc(records, func(rec authorityRecord) bool { return rec.key == "acme.two" && !rec.validation }) {
			t.Fatalf("the next pass stored %+v, with ENVOY_CONTROL leading by %d, want acme/two's record from its own read of Cipher and a lead of zero", records, lead.Ahead)
		}
	})
}

// Partition 0's owner runs its passes every 50 ms. Once a pass is stored, the rig holds the next
// pass's ENVOY_NOTIFICATIONS write, pass k+1's, its copy already in ENVOY_CONTROL, which may be the
// second pass or a later one, since a next pass can be stored before the hold is armed: pass k is
// the newest ENVOY_NOTIFICATIONS stores once the write is held. The rig fills ENVOY_NOTIFICATIONS
// to its byte limit and lets the write go: it is refused for room and waits, and while next passes
// fall due ENVOY_CONTROL leads by pass k+1's copy alone over pass k. The old owner stops. The
// contender's acquisition waits at its copy fence, which the full stream refuses, and writes no
// pass copy; once the rig makes room, it acquires, its takeover repairs pass k+1 first, and its
// first pass's copy comes after the repair.
func TestATakeoverWhileNotificationsIsFullDecidesNothingAgainstAMissingPass(t *testing.T) {
	w := startWorldOf(t, fanouttest.Options{NotificationsMaxBytes: roomLimit})
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{PassEvery: 50 * time.Millisecond}, "P01")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx) }()
	awaitPasses(t, w, 1)
	hold := proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
	requireHeldBefore(t, "pass k+1's ENVOY_NOTIFICATIONS write to leave the writer", hold.Held(), ran)
	k := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes())
	w.fillNotifications(t)
	hold.Release()
	time.Sleep(300 * time.Millisecond)
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	if lead.Ahead != 1 || len(lead.Notifications.Passes()) != k {
		t.Fatalf("with pass k+1 waiting at the full stream through next passes' due times, ENVOY_CONTROL leads by %d over %d passes, want by pass k+1's copy alone over pass k, the %d stored when its write was held", lead.Ahead, len(lead.Notifications.Passes()), k)
	}
	copies := lead.Control.Passes()
	tip, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject)
	if err != nil {
		t.Fatalf("read R, ENVOY_NOTIFICATIONS' pass subject's last message: %v", err)
	}
	cut := cutLead{copied: copies[len(copies)-1], tip: tip.Sequence}
	proxy.Cut()
	cancel()
	testwait.Receive(t, "the old owner's Run to end", ran)

	conn, _, _ := w.fanout(t, 1)
	acquired := make(chan *store.Owner, 1)
	go func() { acquired <- acquireOn(t, conn, holderB) }()
	select {
	case <-acquired:
		t.Fatal("the contender acquired partition 0 while ENVOY_NOTIFICATIONS was full, want it waiting at its copy fence")
	case <-time.After(time.Second):
	}
	if again := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}); len(again.Control.Passes()) != len(copies) {
		t.Fatalf("while the contender waits, ENVOY_CONTROL holds %d copies, want the %d before it", len(again.Control.Passes()), len(copies))
	}
	cut.after = w.lastSeq(t)
	w.makeRoom(t)
	contender := testwait.Receive(t, "the contender's acquisition once there is room", acquired)
	writer := authorityWriter(t, contender, cipher, store.AuthorityConfig{}, "P01")
	if err := writer.TakeOver(testnats.Context(t)); err != nil {
		t.Fatalf("the contender's takeover: %v", err)
	}
	w.requireRepaired(t, cut, contender)
	pass(t, writer)
	final := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	passes, newest := final.Notifications.Passes(), final.Control.Passes()
	repaired := slices.IndexFunc(passes, func(p fanouttest.PassLink) bool { return fanouttest.SameDecided(p.Record, cut.copied.Record) })
	if final.Ahead != 0 || repaired < 0 || !newest[len(newest)-1].StoredAt.After(passes[repaired].StoredAt) {
		t.Fatalf("after the contender's first pass, ENVOY_CONTROL leads by %d with copies %+v and passes %+v, want a lead of zero and the first copy after the repair", final.Ahead, newest, passes)
	}
}

// fillControl stores filler in ENVOY_CONTROL as the operator, on catch-up's witness subject, which
// no test reads, until the stream refuses one byte more: messages of 1 KiB, then of 64 B, then of
// 1 B, each until the stream's byte limit refuses one, so no pass copy fits.
func (w *world) fillControl(t *testing.T) {
	t.Helper()
	js := w.ops.JetStream(topology.ControlStream)
	for _, size := range []int{1 << 10, 64, 1} {
		for {
			if _, err := js.Publish(testnats.Context(t), "notifications.envoy.control.catchup.witness", make([]byte, size)); err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler in %s: %v; want it stored or refused at the byte limit", topology.ControlStream, err)
				}
				break
			}
		}
	}
}

// With ENVOY_CONTROL's byte limit low and ENVOY_CONTROL alone filled, the owner's next pass copy is
// refused for room and waits unsettled: no pass lands in ENVOY_NOTIFICATIONS without its copy, and
// the owner keeps its term. Once the rig lifts the limit, the pass is stored in both streams, its
// copy first.
func TestAFullControlStoreHoldsThePassUntilRoomReturns(t *testing.T) {
	w := startWorldOf(t, fanouttest.Options{ControlMaxBytes: 64 << 10})
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	pass(t, a)
	w.fillControl(t)
	cipher.dispatch.answer("P01", "acme/pub", "acme/two")
	ran := make(chan error, 1)
	go func() { ran <- passUndeadlined(a) }()
	select {
	case err := <-ran:
		t.Fatalf("the pass at a full ENVOY_CONTROL ended with %v, want it waiting for room", err)
	case <-time.After(time.Second):
	}
	if err := owner.Err(); err != nil {
		t.Fatalf("the owner stopped while its copy waited for room: %v", err)
	}
	if lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}); len(lead.Notifications.Passes()) != 1 || len(lead.Control.Passes()) != 1 {
		t.Fatalf("while the copy waits, the stores hold %d copies and %d passes, want the first pass's alone in each", len(lead.Control.Passes()), len(lead.Notifications.Passes()))
	}
	fanouttest.LiftControlByteLimit(t, w.ops)
	if err := testwait.Receive(t, "the pass to end once ENVOY_CONTROL has room", ran); err != nil {
		t.Fatalf("the pass once ENVOY_CONTROL has room: %v", err)
	}
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	copies, passes := lead.Control.Passes(), lead.Notifications.Passes()
	if lead.Ahead != 0 || len(copies) != 2 || len(passes) != 2 || !fanouttest.SameDecided(copies[1].Record, passes[1].Record) || !copies[1].StoredAt.Before(passes[1].StoredAt) {
		t.Fatalf("after room returned, the stores hold copies %+v and passes %+v, want the second pass in both, its copy first", copies, passes)
	}
}

// A run of passes discarded before their copy, against the margin between the streams' ages.
// Both streams' maximum ages are scaled down by one factor, ENVOY_NOTIFICATIONS' 72 hours to 36 s
// and ENVOY_CONTROL's 48 hours to 24 s, so the margin is 12 s. Pass k is stored in both streams;
// then ENVOY_CONTROL's largest message falls below the copy's size, as the refusal row's
// definite-refusal schedule has it, so each pass of the run is discarded before its copy, with the
// owner running, and the writer's discard counter counts each, beside an error line. The limit
// lifts and copy k+1 lands, while ENVOY_NOTIFICATIONS, filled, keeps pass k+1 waiting, and its
// owner gives up. Once a read at ENVOY_NOTIFICATIONS' leader finds the pass subject empty, pass k
// having aged out, the next owner takes over. Inside the margin copy k+1 aged out of ENVOY_CONTROL
// before pass k left ENVOY_NOTIFICATIONS, so ENVOY_CONTROL holds no copy and the takeover goes on.
// Past it copy k+1 still stands beside the empty pass subject, and the takeover stops at damage,
// a DamagedError of DamageLead naming copy k+1, after the discards' error lines.
func TestADiscardRunPastTheAgeMarginStopsATakeoverWithTheDamageAlert(t *testing.T) {
	const scale = 7200
	notificationsAge := contracts.DeliveryDuplicateWindow / scale
	controlAge := topology.ControlFixedSettings().Stream.MaxAge / scale
	margin := notificationsAge - controlAge
	for _, row := range []struct {
		name string
		// discards is how long the run of discards lasts.
		discards time.Duration
		damaged  bool
	}{
		{"a run of discards inside the margin", margin / 4, false},
		{"a run of discards past the margin", margin + margin/2, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testnats.Context(t)
			w := startWorldOf(t, fanouttest.Options{NotificationsAge: notificationsAge, ControlAge: controlAge, NotificationsMaxBytes: roomLimit})
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			var logs logtest.Recorder
			cfg := config(0, holderA)
			cfg.Logger = slog.New(&logs)
			owner, _, _ := w.acquire(t, 0, cfg)
			registry := metrics.New()
			discarded := registry.NewCounter(passesDiscarded, "partition 0's passes discarded before their copy")
			a := authorityWriter(t, owner, cipher, store.AuthorityConfig{Discarded: discarded}, "P01")
			pass(t, a)

			restore := w.limitMessageSize(t, topology.ControlStream, 128)
			run := 0
			for start := time.Now(); run == 0 || time.Since(start) < row.discards; run++ {
				if err := a.Pass(ctx); err == nil || owner.Err() != nil {
					t.Fatalf("a pass whose copy ENVOY_CONTROL refuses = %v, owner's stop %v; want its discard and no stop", err, owner.Err())
				}
				time.Sleep(250 * time.Millisecond)
			}
			restore()
			if got := discardedCount(t, registry); got != int64(run) {
				t.Fatalf("the discard counter reads %d after a run of %d discards, want %d", got, run, run)
			}
			if got := len(discardLines(logs.Records())); got != run {
				t.Fatalf("the writer logged %d error lines of a discard over a run of %d, want one each", got, run)
			}

			copies := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()
			w.fillNotifications(t)
			waiting, cancel := context.WithCancel(ctx)
			ran := make(chan error, 1)
			go func() { ran <- a.Pass(waiting) }()
			copied := testwait.Until(t, "copy k+1 to land while pass k+1 waits at the full stream", func() (fanouttest.PassLink, bool) {
				links := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()
				if len(links) <= len(copies) {
					return fanouttest.PassLink{}, false
				}
				return links[len(links)-1], true
			})
			cancel()
			testwait.Receive(t, "pass k+1 to end with its context", ran)

			testwait.Until(t, "ENVOY_NOTIFICATIONS' pass subject to hold nothing, pass k having aged out", func() (uint64, bool) {
				last, err := w.ops.Leader(bus.Stream).LastBySubject(ctx, bus.Stream, native.AuthorityPassSubject)
				if errors.Is(err, bus.ErrNoMessage) {
					return 0, true
				}
				if err != nil {
					t.Fatalf("read ENVOY_NOTIFICATIONS' pass subject at its leader: %v", err)
				}
				return last.Sequence, false
			})
			last, lastErr := w.ops.Leader(topology.ControlStream).LastBySubject(ctx, topology.ControlStream, store.ControlPassSubject)

			w.makeRoom(t)
			next := config(0, holderB)
			next.Logger = slog.New(&logs)
			b, _, _ := w.acquire(t, 1, next)
			err := authorityWriter(t, b, cipher, store.AuthorityConfig{Discarded: discarded}, "P01").TakeOver(ctx)
			if !row.damaged {
				if err != nil || b.Err() != nil {
					t.Fatalf("the takeover once the pass subject emptied = %v, owner's stop %v; want no damage stop", err, b.Err())
				}
				if !errors.Is(lastErr, bus.ErrNoMessage) {
					t.Fatalf("ENVOY_CONTROL's pass subject's last message was at %d (%v) as the pass subject emptied, want copy k+1 aged out and nothing there", last.Sequence, lastErr)
				}
				return
			}
			if lastErr != nil || last.Sequence != copied.Seq {
				t.Fatalf("ENVOY_CONTROL's pass subject's last message was at %d (%v) as the pass subject emptied, want copy k+1 at %d still there", last.Sequence, lastErr, copied.Seq)
			}
			var damaged *store.DamagedError
			if !errors.Is(err, store.ErrDamaged) || !errors.As(err, &damaged) || damaged.Kind != store.DamageLead || damaged.Stream != topology.ControlStream || damaged.Seq != copied.Seq {
				t.Fatalf("the takeover beside copy k+1 at %d and an empty pass subject = %v; want the damage stop naming that copy in %s", copied.Seq, err, topology.ControlStream)
			}
			records := logs.Records()
			alert := slices.IndexFunc(records, func(r slog.Record) bool {
				return r.Level == slog.LevelError && strings.Contains(r.Message, "a candidate for the stream-damage entry")
			})
			first := slices.IndexFunc(records, func(r slog.Record) bool { return r.Level == slog.LevelError })
			if alert < 0 || first < 0 || first > alert || !strings.Contains(records[first].Message, "discarded before its copy") {
				t.Fatalf("the error lines run %v, want the discards' lines first and then the damage alert", errorMessages(records))
			}
		})
	}
}

// passesDiscarded is the series the writer's discard counter is, envoy_fanout_passes_discarded_total.
const passesDiscarded = "envoy_fanout_passes_discarded_total"

// discardedCount is what registry's passesDiscarded series, which has no labels, reads; 0 where it
// holds none.
func discardedCount(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(passesDiscarded)), "\n") {
		if value, ok := strings.CutPrefix(line, passesDiscarded+" "); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

// discardLines are the records of records that report a pass discarded before its copy.
func discardLines(records []slog.Record) []slog.Record {
	var out []slog.Record
	for _, r := range records {
		if r.Level == slog.LevelError && strings.Contains(r.Message, "discarded before its copy") {
			out = append(out, r)
		}
	}
	return out
}

// errorMessages are the messages of records' error lines, in order.
func errorMessages(records []slog.Record) []string {
	var out []string
	for _, r := range records {
		if r.Level == slog.LevelError {
			out = append(out, r.Message)
		}
	}
	return out
}

// ENVOY_CONTROL is restored behind with a test-written recovery record of a new identity, and the
// owners go on with no repair copy. First, the rig's restore stand-in (restoreStandIn) puts back
// ENVOY_CONTROL's messages from before the second term's control fence while that term's owner
// passes, so the fence's version is gone: the owner's identity read before its next pass finds the
// restore and stops it with store.ErrRestored, and a new owner installs a fresh control fence and
// passes. Second, JetStream's own snapshot restore, from a snapshot taken after the term's control
// fence and its first copy and followed by a second copy, so that the writer's tip is above the
// restored stream's last sequence, runs under the writer hold: the owner meets the restore in the
// recovery records after the hold, takes the new identity in place, forgets its ENVOY_CONTROL tip
// and stores a validation record there before its next copy, which names it, and that pass names
// the new identity. Third, the owner stops after copy k+1, which made P01 private where pass k
// named it public, and before its ENVOY_NOTIFICATIONS write, and ENVOY_CONTROL is restored from a
// snapshot before copy k+1: the new owner writes no repair copy, its first pass names the new
// identity, and the stand-in of catch-up's rule never reads P01 public from pass k and reads it
// private from that first new pass. Fourth, the second schedule's restore runs
// under the writer hold while the Cipher stand-in holds the pass's read, after the pass's identity
// read and before its copy, for less than the read's bound: the read after the hold catches it
// before the copy, which the writer discards with the pass, storing nothing in ENVOY_CONTROL.
// Fifth, the first schedule's restore with a control-fence refresh falling due before the next
// pass: the refresh finds the version gone and stops the owner, which writes no fence version and
// no copy, and the new owner goes on as in the first. Each schedule ends, after the first pass
// under the new identity, with both stores at the same newest pass, every pass naming the
// identities it was computed under, every record on each pass subject decoding, and a stand-in of
// catch-up's rule finding no deciding pass from the restore until that first new pass, and that one
// deciding (requireFirstNewPassDecides). Each row keeps its stores on disk, since its claim rests
// on a snapshot and restore.
func TestARestoreOfTheControlStoreBehindGoesOnWithNoRepairCopy(t *testing.T) {
	const restored = "control-restored"
	t.Run("the control fence's version gone", func(t *testing.T) {
		w := startWorldOf(t, snapshotWorld)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		first, _, _ := w.acquire(t, 0, config(0, holderA))
		pass(t, authorityWriter(t, first, cipher, store.AuthorityConfig{}, "P01"))
		owner, _, _ := w.acquire(t, 1, config(0, holderB))
		a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
		pass(t, a)
		original := w.streamID(t, topology.ControlStream)
		versions := fanouttest.FenceVersions(t, w.ops.Leader(topology.ControlStream), topology.ControlStream, store.ControlFenceSubject)
		boundary := w.lastSeq(t)
		w.restoreStandIn(t, topology.ControlStream, versions[len(versions)-1]-1, restored, "restore-control")
		if err := a.Pass(testnats.Context(t)); !errors.Is(err, store.ErrRestored) || !errors.Is(owner.Err(), store.ErrRestored) {
			t.Fatalf("the pass after a restore that lost the control fence's version = %v, owner's stop %v; want store.ErrRestored", err, owner.Err())
		}
		next, _, _ := w.acquire(t, 2, config(0, holderC))
		pass(t, authorityWriter(t, next, cipher, store.AuthorityConfig{}, "P01"))
		requireRestoreRowEnd(t, w, boundary, original, restored)
	})
	t.Run("the control fence's version gone, a refresh due first", func(t *testing.T) {
		w := startWorldOf(t, snapshotWorld)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		first, _, _ := w.acquire(t, 0, config(0, holderA))
		pass(t, authorityWriter(t, first, cipher, store.AuthorityConfig{}, "P01"))
		owner, _, _ := w.acquire(t, 1, config(0, holderB))
		pass(t, authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01"))
		original := w.streamID(t, topology.ControlStream)
		versions := fanouttest.FenceVersions(t, w.ops.Leader(topology.ControlStream), topology.ControlStream, store.ControlFenceSubject)
		boundary := w.lastSeq(t)
		w.restoreStandIn(t, topology.ControlStream, versions[len(versions)-1]-1, restored, "restore-control")
		last, notifications := lastSeqOf(t, w, topology.ControlStream), w.lastSeq(t)
		err := owner.RefreshFences(testnats.Context(t))
		if !errors.Is(err, store.ErrRestored) || !errors.Is(owner.Err(), store.ErrRestored) {
			t.Fatalf("the refresh after a restore that lost the control fence's version = %v, owner's stop %v; want store.ErrRestored", err, owner.Err())
		}
		if got, gotNotifications := lastSeqOf(t, w, topology.ControlStream), w.lastSeq(t); got != last || gotNotifications != notifications {
			t.Fatalf("the stopped refresh left %s's last sequence at %d and %s's at %d, want %d and %d, no fence written", topology.ControlStream, got, bus.Stream, gotNotifications, last, notifications)
		}
		next, _, _ := w.acquire(t, 2, config(0, holderC))
		pass(t, authorityWriter(t, next, cipher, store.AuthorityConfig{}, "P01"))
		requireRestoreRowEnd(t, w, boundary, original, restored)
	})
	t.Run("a writer's tip above the restored stream", func(t *testing.T) {
		w := startWorldOf(t, snapshotWorld)
		r := &restoreRig{world: w}
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		owner, _, _ := w.acquireReconnecting(t, 0, config(0, holderA))
		a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
		pass(t, a)
		snap := r.snapshot(t, topology.ControlStream)
		pass(t, a)
		original := w.streamID(t, topology.ControlStream)
		boundary := w.lastSeq(t)
		w.rig.HoldWriters(t)
		link := r.restore(t, topology.ControlStream, snap, restored, "restore-control")
		pass(t, a)
		requireValidatedAfter(t, w, link.RestoredThrough)
		requireRestoreRowEnd(t, w, boundary, original, restored)
	})
	t.Run("a leading copy the restore took away", func(t *testing.T) {
		w := startWorldOf(t, snapshotWorld)
		r := &restoreRig{world: w}
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		cipher.records.Set("P01", string(native.ProjectVisibilityPublic), 2)
		conn, _, _ := w.fanout(t, 1)
		var snap testnats.StreamSnapshot
		cut := w.cutAfterCopy(t, cipher, cutSchedule{passes: 1, before: func() {
			snap = r.snapshot(t, topology.ControlStream)
			cipher.records.Set("P01", string(native.ProjectVisibilityPrivate), 3)
		}})
		if line := projectLine(cut.copied.Record, "P01"); line.Visibility != native.ProjectVisibilityPrivate {
			t.Fatalf("copy k+1 names P01 %+v, want it made private", line)
		}
		original := w.streamID(t, topology.ControlStream)
		boundary := w.lastSeq(t)
		r.restore(t, topology.ControlStream, snap, restored, "restore-control")
		contender := acquireOn(t, conn, holderB)
		pass(t, authorityWriter(t, contender, cipher, store.AuthorityConfig{}, "P01"))
		for _, rec := range w.authorityRecords(t, boundary) {
			if rec.pass != nil && fanouttest.SameDecided(*rec.pass, cut.copied.Record) {
				t.Fatalf("the new owner stored %+v, the copy the restore took away, want no repair", rec)
			}
		}
		first := requireRestoreRowEnd(t, w, boundary, original, restored)
		passes := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes()
		at := slices.IndexFunc(passes, func(p fanouttest.PassLink) bool { return p.Seq == first.Seq })
		if at < 1 || projectLine(passes[at-1].Record, "P01").Visibility != native.ProjectVisibilityPublic {
			t.Fatalf("ENVOY_NOTIFICATIONS holds the passes %+v, want pass k naming P01 public just before the first new pass at %d", passes, first.Seq)
		}
		decides := catchUpRule(t, w)
		for i := range at {
			if got := catchUpVisibility(passes[:i+1], decides, "P01"); got == native.ProjectVisibilityPublic {
				t.Errorf("with ENVOY_NOTIFICATIONS through the pass at %d, catch-up's rule reads P01 public from before the restore", passes[i].Seq)
			}
		}
		if got := catchUpVisibility(passes[:at+1], decides, "P01"); got != native.ProjectVisibilityPrivate {
			t.Fatalf("with ENVOY_NOTIFICATIONS through the first new pass, catch-up's rule reads P01 %q, want private", got)
		}
	})
	t.Run("a restore under the writer hold during the pass", func(t *testing.T) {
		w := startWorldOf(t, snapshotWorld)
		r := &restoreRig{world: w}
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		owner, conn, _ := w.acquireReconnecting(t, 0, config(0, holderA))
		a := authorityWriter(t, owner, cipher, store.AuthorityConfig{ReadTimeout: time.Minute}, "P01")
		pass(t, a)
		snap := r.snapshot(t, topology.ControlStream)
		pass(t, a)
		original := w.streamID(t, topology.ControlStream)
		held, release := cipher.dispatch.hold("P01")
		ran := make(chan error, 1)
		go func() { ran <- passUndeadlined(a) }()
		requireHeldBefore(t, "the pass's read of Cipher", held, ran)
		boundary := w.lastSeq(t)
		w.rig.HoldWriters(t)
		link := r.restore(t, topology.ControlStream, snap, restored, "restore-control")
		testwait.Until(t, "the owner's connection to come back after the writer hold", func() (uint64, bool) {
			return conn.Stats().Reconnects, conn.Stats().Reconnects > 0 && conn.IsConnected()
		})
		release()
		if err := testwait.Receive(t, "the pass held across the restore to end", ran); !errors.Is(err, store.ErrComputedUnderEarlierIdentity) || owner.Err() != nil {
			t.Fatalf("the pass whose reads of Cipher the restore came during = %v, owner's stop %v; want store.ErrComputedUnderEarlierIdentity and the owner running", err, owner.Err())
		}
		if last := lastSeqOf(t, w, topology.ControlStream); last != link.RestoredThrough {
			t.Fatalf("after the discarded pass, %s's last sequence is %d, want the restored stream's last, %d", topology.ControlStream, last, link.RestoredThrough)
		}
		pass(t, a)
		requireValidatedAfter(t, w, link.RestoredThrough)
		requireRestoreRowEnd(t, w, boundary, original, restored)
	})
}

// requireValidatedAfter fails the test unless ENVOY_CONTROL's pass subject holds, after through,
// the restored stream's last sequence, a validation record naming the subject's last record at or
// below through, then a copy naming that validation record, and nothing else.
func requireValidatedAfter(t *testing.T, w *world, through uint64) {
	t.Helper()
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	at := slices.IndexFunc(lead.Control.Links, func(link fanouttest.PassLink) bool { return link.Seq > through })
	if at <= 0 {
		t.Fatalf("ENVOY_CONTROL's pass subject holds %+v, want records at and after %d", lead.Control.Links, through)
	}
	links := lead.Control.Links[at:]
	if len(links) != 2 || !links[0].Validation || links[0].Names != lead.Control.Links[at-1].Seq || links[1].Validation || links[1].Names != links[0].Seq {
		t.Fatalf("the pass after the restore stored %+v in ENVOY_CONTROL, want a validation record naming the restored stream's last record at %d and then a copy naming it", links, lead.Control.Links[at-1].Seq)
	}
}

// requireRestoreRowEnd fails the test unless both stores' newest passes carry the same decided
// fields and name restored, ENVOY_CONTROL's identity, every record on each pass subject decodes
// (CheckLead), every pass names ENVOY_NOTIFICATIONS' identity and ENVOY_CONTROL's as it was when
// the pass was stored, original for a pass at or below boundary, ENVOY_NOTIFICATIONS' last
// sequence before ENVOY_CONTROL was restored, and restored after it, and a stand-in of catch-up's
// rule finds the first pass after boundary deciding and none before it
// (requireFirstNewPassDecides). It answers that first new pass.
func requireRestoreRowEnd(t *testing.T, w *world, boundary uint64, original, restored string) fanouttest.PassLink {
	t.Helper()
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	copies, passes := lead.Control.Passes(), lead.Notifications.Passes()
	if lead.Ahead != 0 || len(copies) == 0 || len(passes) == 0 || !fanouttest.SameDecided(copies[len(copies)-1].Record, passes[len(passes)-1].Record) || passes[len(passes)-1].Record.ControlStreamID != restored {
		t.Fatalf("the stores end with copies %+v and passes %+v, ENVOY_CONTROL leading by %d, want the same newest pass in both, naming %s", copies, passes, lead.Ahead, restored)
	}
	notifications := w.streamID(t, bus.Stream)
	for _, p := range passes {
		want := restored
		if p.Seq <= boundary {
			want = original
		}
		if p.Record.ControlStreamID != want || p.Record.NotificationsStreamID != notifications {
			t.Errorf("the pass at %d names %s and %s, want %s and %s, the identities it was computed under", p.Seq, p.Record.ControlStreamID, p.Record.NotificationsStreamID, want, notifications)
		}
	}
	return requireFirstNewPassDecides(t, w, lead, boundary)
}

// catchUpRule is a stand-in of catch-up's rule, which takes a project's visibility only from a
// pass that names both stores' current identities and is fresh by its covered time: it reports
// whether a pass decides now.
func catchUpRule(t *testing.T, w *world) func(fanouttest.PassLink) bool {
	t.Helper()
	control, notifications := w.streamID(t, topology.ControlStream), w.streamID(t, bus.Stream)
	return func(p fanouttest.PassLink) bool {
		return p.Record.ControlStreamID == control && p.Record.NotificationsStreamID == notifications && time.Since(p.Record.CoveredAt) <= protocol.FreshnessWindow
	}
}

// catchUpVisibility is project's visibility as catch-up's rule takes it from passes, by decides
// (catchUpRule): the newest pass of them that decides gives it, and none gives none.
func catchUpVisibility(passes []fanouttest.PassLink, decides func(fanouttest.PassLink) bool, project string) native.ProjectVisibility {
	for i := len(passes) - 1; i >= 0; i-- {
		if decides(passes[i]) {
			return projectLine(passes[i].Record, project).Visibility
		}
	}
	return native.ProjectVisibilityUnknown
}

// requireFirstNewPassDecides fails the test unless, by the stand-in of catch-up's rule
// (catchUpRule), the first pass ENVOY_NOTIFICATIONS stored after boundary decides and no pass
// before it does, and answers that pass.
func requireFirstNewPassDecides(t *testing.T, w *world, lead fanouttest.Lead, boundary uint64) fanouttest.PassLink {
	t.Helper()
	decides := catchUpRule(t, w)
	passes := lead.Notifications.Passes()
	first := slices.IndexFunc(passes, func(p fanouttest.PassLink) bool { return p.Seq > boundary })
	if first < 0 {
		t.Fatalf("ENVOY_NOTIFICATIONS holds no pass after %d: %+v", boundary, passes)
	}
	for _, p := range passes[:first] {
		if decides(p) {
			t.Errorf("the pass at %d, from before the restore, decides under the stores' current identities", p.Seq)
		}
	}
	if !decides(passes[first]) {
		t.Fatalf("the first pass after the restore, %+v, decides nothing under the stores' current identities", passes[first])
	}
	return passes[first]
}

// lastSeqOf is stream's last sequence, read at its leader.
func lastSeqOf(t *testing.T, w *world, stream string) uint64 {
	t.Helper()
	status, err := w.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	return status.LastSequence
}

// restoreStandIn is the rig's restore stand-in, as the operator: it reads stream's messages through
// through, deletes the stream, creates it again from its row's settings, under the identity it
// held, at its original first sequence, writes those messages back in order at their own
// sequences, with no condition, and writes the restore's recovery record with the identity it gives
// the stream (recordRecovery).
func (w *world) restoreStandIn(t *testing.T, stream string, through uint64, identity, recoveryID string) {
	t.Helper()
	ctx := testnats.Context(t)
	i := slices.IndexFunc(w.stores, func(s topology.Store) bool { return s.Name() == stream })
	if i < 0 {
		t.Fatalf("no store row names %s", stream)
	}
	js := w.ops.JetStream(stream)
	s, err := js.Stream(ctx, stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	info := s.CachedInfo()
	var msgs []*jetstream.RawStreamMsg
	for seq := info.State.FirstSeq; seq <= through; seq++ {
		msg, err := s.GetMsg(ctx, seq)
		if err != nil {
			t.Fatalf("read %s's message at %d: %v", stream, seq, err)
		}
		msgs = append(msgs, msg)
	}
	if err := js.DeleteStream(ctx, stream); err != nil {
		t.Fatalf("delete %s before its restore: %v", stream, err)
	}
	legacy, err := w.ops.Conn(stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	cfg := *w.stores[i].Stream
	cfg.FirstSeq = info.State.FirstSeq
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: info.Config.Metadata[bus.StreamIDMetadataKey]}
	if _, err := legacy.AddStream(&cfg); err != nil {
		t.Fatalf("create %s again: %v", stream, err)
	}
	for _, msg := range msgs {
		header := natsgo.Header{}
		for key, values := range msg.Header {
			if !strings.HasPrefix(key, "Nats-Expected-") {
				header[key] = values
			}
		}
		ack, err := js.PublishMsg(ctx, &natsgo.Msg{Subject: msg.Subject, Header: header, Data: msg.Data})
		if err != nil || ack.Sequence != msg.Sequence {
			t.Fatalf("write %s's message at %d back: %+v, %v", stream, msg.Sequence, ack, err)
		}
	}
	testnats.AwaitStreamCopies(t, legacy, stream, w.stores[i].Config().Replicas)
	w.recordRecovery(t, stream, identity, recoveryID)
}

// ENVOY_CONTROL holds two passes ENVOY_NOTIFICATIONS lacks, planted by the rig under both stores'
// current identities with no restore of ENVOY_NOTIFICATIONS; the lead invariant is not read here,
// since the planted state breaks it. The new owner proves both pass subjects' tips, each with a
// validation record naming the tip it read, writes no pass and no repair, and stops at damage, a
// DamagedError of DamageLead naming ENVOY_CONTROL and the newest copy, and each DamageCleared read
// of that damage answers not cleared while the state stands. In the second schedule, from the cut
// row's lead of one, the takeover's first read of ENVOY_CONTROL's pass subject answers a later copy
// that the stream does not hold, as a deposed leader showing a lead of two does: the validation
// record expecting it is refused, the read again finds the lead of one, and the owner repairs it
// and does not stop. In the third, from a lead of one over passes k-1 and k, the takeover's first
// read of ENVOY_NOTIFICATIONS' pass subject answers pass k-1, as a deposed leader lacking pass k
// does, which reads as a lead of two: the proof of that tip finds pass k instead, so the takeover
// reads both pass subjects again, finds the lead of one and repairs it, and the owner does not stop.
func TestAControlStoreMoreThanOnePassAheadStopsTheOwnerWithTheDamageAlert(t *testing.T) {
	t.Run("two passes ahead", func(t *testing.T) {
		w := startWorld(t)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		owner, _, _ := w.acquire(t, 0, config(0, holderA))
		pass(t, authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01"))
		newest := w.plantCopies(t, 2)
		after := w.lastSeq(t)
		tip := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.AuthorityPassSubject)
		b, _, _ := w.acquire(t, 1, config(0, holderB))
		err := authorityWriter(t, b, cipher, store.AuthorityConfig{}, "P01").TakeOver(testnats.Context(t))
		var damaged *store.DamagedError
		if !errors.Is(err, store.ErrDamaged) || !errors.As(err, &damaged) || damaged.Kind != store.DamageLead || damaged.Stream != topology.ControlStream || damaged.Seq != newest {
			t.Fatalf("the takeover over two planted copies = %v; want the damage stop naming the newest copy at %d in %s", err, newest, topology.ControlStream)
		}
		var proofs []authorityRecord
		for _, rec := range w.authorityRecords(t, after) {
			if rec.pass != nil {
				t.Fatalf("the stopped takeover stored the pass record %+v, want no pass and no repair", rec)
			}
			if rec.validation && rec.msg.Subject == native.AuthorityPassSubject {
				proofs = append(proofs, rec)
			}
		}
		if len(proofs) != 1 || proofs[0].names != tip.Sequence {
			t.Fatalf("the stopped takeover stored the validation records %+v on ENVOY_NOTIFICATIONS' pass subject, want one naming its tip at %d", proofs, tip.Sequence)
		}
		last := fanouttest.LastOn(t, w.ops.Leader(topology.ControlStream), topology.ControlStream, store.ControlPassSubject)
		proof, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](last.Sequence, last.Header[listenerwire.CatchupAuthorityValidationHeader], last.Data)
		if err != nil || !proof.Validation || proof.Names != newest {
			t.Fatalf("ENVOY_CONTROL's pass subject ends with %+v (%v), want the takeover's validation record naming the newest copy at %d", proof, err, newest)
		}
		conn, _, _ := w.fanout(t, 2)
		for range 2 {
			if cleared, err := store.DamageCleared(testnats.Context(t), conn, nil, damaged); err != nil || cleared {
				t.Fatalf("DamageCleared while two planted copies lead = %t, %v; want not cleared", cleared, err)
			}
		}
	})
	t.Run("a deposed leader's read showing a lead of two", func(t *testing.T) {
		w := startWorld(t)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		conn, js, proxy := w.fanout(t, 1)
		cut := w.cutAfterCopy(t, cipher, cutSchedule{passes: 1})
		get := fanouttest.MessageGet(topology.ControlStream)
		recorded := proxy.RecordAnswers(get, fanouttest.LastRead(store.ControlPassSubject))
		if _, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(testnats.Context(t), topology.ControlStream, store.ControlPassSubject); err != nil {
			t.Fatalf("read ENVOY_CONTROL's pass subject's last message: %v", err)
		}
		answers := recorded.Answers()
		if len(answers) != 1 {
			t.Fatalf("recorded %d answers to the read of ENVOY_CONTROL's pass subject's last message, want one", len(answers))
		}
		contender := acquireOn(t, conn, holderB)
		stale := proxy.StaleAnswers(get, fanouttest.LastRead(store.ControlPassSubject), 1, leadOfTwo(t, w, answers[0], cut.copied))
		cut.after = w.lastSeq(t)
		if err := authorityWriter(t, contender, cipher, store.AuthorityConfig{}, "P01").TakeOver(testnats.Context(t)); err != nil {
			t.Fatalf("the takeover after a read showing a lead of two: %v", err)
		}
		fanouttest.RequireReplaced(t, "the takeover's first read of ENVOY_CONTROL's pass subject", stale)
		w.requireRepaired(t, cut, contender)
	})
	t.Run("a deposed leader's read of ENVOY_NOTIFICATIONS showing a lead of two", func(t *testing.T) {
		w := startWorld(t)
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		conn, js, proxy := w.fanout(t, 1)
		get := fanouttest.MessageGet(bus.Stream)
		var older []testnats.Answer
		cut := w.cutAfterCopy(t, cipher, cutSchedule{passes: 2, pass: func(n int, a *store.AuthorityWriter, _ *testnats.Proxy) {
			pass(t, a)
			if n != 1 {
				return
			}
			recorded := proxy.RecordAnswers(get, fanouttest.LastRead(native.AuthorityPassSubject))
			if _, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject); err != nil {
				t.Fatalf("read ENVOY_NOTIFICATIONS' pass subject's last message, of pass k-1: %v", err)
			}
			if older = recorded.Answers(); len(older) != 1 {
				t.Fatalf("recorded %d answers to the read of ENVOY_NOTIFICATIONS' pass subject's last message, want one", len(older))
			}
		}})
		contender := acquireOn(t, conn, holderB)
		stale := proxy.StaleAnswers(get, fanouttest.LastRead(native.AuthorityPassSubject), 1, older[0])
		after := w.lastSeq(t)
		if err := authorityWriter(t, contender, cipher, store.AuthorityConfig{}, "P01").TakeOver(testnats.Context(t)); err != nil || contender.Err() != nil {
			t.Fatalf("the takeover after a read of pass k-1 = %v, owner's stop %v; want the repair and the owner running", err, contender.Err())
		}
		fanouttest.RequireReplaced(t, "the takeover's first read of ENVOY_NOTIFICATIONS' pass subject, of pass k-1", stale)
		records := w.authorityRecords(t, after)
		if len(records) < 2 || !takeoverValidation(records[0]) || records[0].names != cut.tip || records[1].pass == nil || !fanouttest.SameDecided(*records[1].pass, cut.copied.Record) || records[1].names != records[0].msg.Sequence {
			t.Fatalf("the takeover stored %+v, want first its validation record proving pass k at %d, then pass k+1 with its copy's decided fields %+v naming it", records, cut.tip, cut.copied.Record)
		}
	})
}

// ENVOY_NOTIFICATIONS is restored behind with a test-written recovery record of a new identity
// (restoreRig.restore), and the new owner waits for its first new pass: its takeover writes no
// repair copy into ENVOY_NOTIFICATIONS, stores its validation record and its first pass under the
// new identity, each pass's own copy stored in ENVOY_CONTROL before it as on any pass, and goes on,
// and every record on each stream's pass subject decodes as a link of its chain. First, the
// restore brings ENVOY_NOTIFICATIONS back three passes; the new owner's passes decide again, so a
// GitHub event stored after them is copied into the mailbox of the context it permits. Second, the
// restore takes it back to exactly the pass before ENVOY_CONTROL's newest copy, so the one-pass
// lead would match too. Third, the restore comes from a snapshot taken before fan-out starts, so it
// empties the pass subject after ENVOY_CONTROL's oldest copy, which the rig reads empty at the
// leader before the takeover: the new owner takes no damage stop. Fourth, after that restore a
// first new owner stores its validation record and stops before its first copy, and a second
// takeover follows once the rig reads the pass subject holding that validation record alone: the
// next owner writes no repair copy and takes no damage stop either. Fifth, the same with the first
// new owner stopped after storing its first copy in ENVOY_CONTROL, under the new identity, so
// ENVOY_CONTROL's newest copy names that identity while its oldest names the earlier one, by which
// the restore is judged. Each row keeps its stores on disk, since its claim rests on a snapshot and
// restore.
func TestARestoreOfNotificationsWaitsForTheFirstNewPass(t *testing.T) {
	const restored = "notifications-restored"
	for _, row := range []struct {
		name string
		// before is how many passes the old owner stores before the snapshot, and after how many
		// after it; early takes the snapshot before partition 0's acquisition.
		before, after int
		early         bool
		// stoppedFirst has a first new owner store its validation record and stop before its
		// first pass lands, ahead of the owner whose passes the row reads: before its first copy,
		// or after storing it where afterCopy is set.
		stoppedFirst, afterCopy bool
		// copies has the row read a GitHub event's copy after the new owner's passes.
		copies bool
	}{
		{name: "three passes back", before: 1, after: 3, copies: true},
		{name: "back to the pass before the newest copy", before: 2, after: 1},
		{name: "an emptied pass subject", after: 2, early: true},
		{name: "a second takeover after the emptied pass subject, the first stopped before its copy", after: 2, early: true, stoppedFirst: true},
		{name: "a second takeover after the emptied pass subject, the first stopped after its copy", after: 2, early: true, stoppedFirst: true, afterCopy: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorldOf(t, snapshotWorld)
			r := &restoreRig{world: w}
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			cipher.records.Set("P01", "public", 1)
			var snap testnats.StreamSnapshot
			if row.early {
				snap = r.snapshot(t, bus.Stream)
			}
			owner, _, _ := w.acquire(t, 0, config(0, holderA))
			a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
			for range row.before {
				pass(t, a)
			}
			if !row.early {
				snap = r.snapshot(t, bus.Stream)
			}
			for range row.after {
				pass(t, a)
			}
			copies := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()
			r.restore(t, bus.Stream, snap, restored, "restore-notifications")
			if row.early {
				if _, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject); !errors.Is(err, bus.ErrNoMessage) {
					t.Fatalf("the read of the restored pass subject's last message at the leader = %v, want no message", err)
				}
			}
			member, holder := 1, holderB
			if row.stoppedFirst {
				first, _, firstProxy := w.acquire(t, 1, config(0, holderB))
				fw := authorityWriter(t, first, cipher, store.AuthorityConfig{}, "P01")
				if row.afterCopy {
					// A pass record's body holds "projects"; a validation record's, empty, does not.
					hold := firstProxy.Withhold(native.AuthorityPassSubject, `"projects"`)
					ran := make(chan error, 1)
					go func() { ran <- passUndeadlined(fw) }()
					requireHeldBefore(t, "the first new owner's first pass record to leave it", hold.Held(), ran)
					firstProxy.Cut()
					hold.Release()
					if err := testwait.Receive(t, "the first new owner's first pass to end", ran); err == nil || first.Err() == nil {
						t.Fatalf("the first new owner's first pass = %v, its stop %v; want it stopped before its pass landed", err, first.Err())
					}
					held := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{Restored: true}).Control.Passes()
					if len(held) != len(copies)+1 || held[len(held)-1].Record.NotificationsStreamID != restored {
						t.Fatalf("ENVOY_CONTROL holds the copies %+v, want the old owner's and then the first new owner's, naming %s", held, restored)
					}
					copies = held
				} else if err := fw.TakeOver(testnats.Context(t)); err != nil {
					t.Fatalf("the first new owner's takeover: %v", err)
				}
				if links := passLinks(t, w, bus.Stream, native.AuthorityPassSubject); len(links) != 1 || !links[0].Validation {
					t.Fatalf("the restored pass subject holds %+v before the second takeover, want the first new owner's validation record alone", links)
				}
				member, holder = 2, holderC
			}
			after := w.lastSeq(t)
			next, _, _ := w.acquire(t, member, config(0, holder))
			b := authorityWriter(t, next, cipher, store.AuthorityConfig{}, "P01")
			pass(t, b)
			pass(t, b)
			if err := next.Err(); err != nil {
				t.Fatalf("the new owner stopped: %v; want it going on", err)
			}
			var onPass []authorityRecord
			for _, rec := range w.authorityRecords(t, after) {
				if rec.msg.Subject == native.AuthorityPassSubject {
					onPass = append(onPass, rec)
				}
			}
			if len(onPass) != 3 || !takeoverValidation(onPass[0]) || onPass[1].pass == nil || onPass[2].pass == nil {
				t.Fatalf("the new owner stored %+v on the pass subject, want its validation record and its two passes alone", onPass)
			}
			for _, rec := range onPass[1:] {
				if rec.pass.NotificationsStreamID != restored {
					t.Errorf("the pass at %d names %s, want the restored identity %s", rec.msg.Sequence, rec.pass.NotificationsStreamID, restored)
				}
				for _, c := range copies {
					if fanouttest.SameDecided(*rec.pass, c.Record) {
						t.Errorf("the new owner stored %+v, a copy ENVOY_CONTROL held before its takeover, want no repair copy in ENVOY_NOTIFICATIONS", rec)
					}
				}
			}
			control := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{Restored: true}).Control.Passes()
			for _, rec := range onPass[1:] {
				if !slices.ContainsFunc(control, func(c fanouttest.PassLink) bool {
					return fanouttest.SameDecided(c.Record, *rec.pass) && c.StoredAt.Before(rec.msg.Time)
				}) {
					t.Errorf("the new owner's pass at %d has no copy of its decided fields stored before it in ENVOY_CONTROL, want its own copy first", rec.msg.Sequence)
				}
			}
			if row.copies {
				requireCopiedAfterThePasses(t, w, next)
			}
		})
	}
}

// requireCopiedAfterThePasses fails the test unless a GitHub event of acme/pub stored now, after
// the owner's passes under ENVOY_NOTIFICATIONS' identity, is copied into the mailbox of a context
// whose public scope permits P01, the core stepping the context's record and every authority
// record the stream holds, and the owner's copy writer storing the copy.
func requireCopiedAfterThePasses(t *testing.T, w *world, owner *store.Owner) {
	t.Helper()
	cw := writerOf(t, owner, 0)
	reg := registrationOf(contracts.GithubRepositoryPrefix("acme", "pub") + ".>")
	reg.Scope = &protocol.Scope{Scope: native.ProjectScopePublic}
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	var stored []protocol.Source
	for _, rec := range w.authorityRecords(t, 0) {
		stored = append(stored, w.storedSource(t, rec.msg.Sequence))
	}
	stored = append(stored, w.contextRecord(t, sid(0), ctxN(1), reg))
	for _, src := range stored {
		if result, err := core.Step(src); err != nil || result.Pending != nil || result.Unreadable != nil {
			t.Fatalf("Step(%d %s): %+v, %v", src.Seq, src.Subject, result, err)
		}
	}
	subject := contracts.GithubSubject("acme", "pub", "pr")
	src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/pub"))}))
	result, err := core.Step(src)
	var copies []protocol.Write
	for _, write := range result.Writes {
		if write.Kind == protocol.WriteCopy {
			copies = append(copies, write)
		}
	}
	if err != nil || result.Pending != nil || len(copies) != 1 {
		t.Fatalf("Step(the event after the new owner's passes): %+v, %v; want one copy", result, err)
	}
	w.requireOneMessage(t, mailboxOf(t, sid(0), ctxN(1)), storeOne(t, cw, copies[0], src))
}

// plantCopies stores n pass copies on ENVOY_CONTROL's pass subject as the operator, each naming
// the record stored before it there and both stores' current identities, with decided fields no
// pass of ENVOY_NOTIFICATIONS carries, and answers the newest copy's sequence.
func (w *world) plantCopies(t *testing.T, n int) uint64 {
	t.Helper()
	last, err := w.ops.Leader(topology.ControlStream).LastBySubject(testnats.Context(t), topology.ControlStream, store.ControlPassSubject)
	if err != nil {
		t.Fatalf("read ENVOY_CONTROL's pass subject's last message: %v", err)
	}
	seq := last.Sequence
	control, notifications := w.streamID(t, topology.ControlStream), w.streamID(t, bus.Stream)
	for i := range n {
		ack, err := w.ops.JetStream(topology.ControlStream).Publish(testnats.Context(t), store.ControlPassSubject, mustCatchup(t, listenerwire.CatchupPassRecord{
			PredecessorSeq: seq, AuthorityIndexSeq: 1, Projects: []listenerwire.CatchupPassProject{{Project: "P01", Outcome: listenerwire.CatchupPassSucceeded}},
			ControlStreamID: control, NotificationsStreamID: notifications, CoveredSeq: uint64(1000 + i), CoveredAt: time.Now(),
		}))
		if err != nil {
			t.Fatalf("plant a copy in %s: %v", topology.ControlStream, err)
		}
		seq = ack.Sequence
	}
	return seq
}

// leadOfTwo is answer, a stream message get's answer of ENVOY_CONTROL's pass subject's last
// message, copy, made over into one a deposed leader showing a lead of two gives: a later copy, at
// the next sequence, naming copy, which the stream does not hold.
func leadOfTwo(t *testing.T, w *world, answer testnats.Answer, copy fanouttest.PassLink) testnats.Answer {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(answer.Data, &body); err != nil {
		t.Fatalf("read the recorded answer: %v", err)
	}
	var message map[string]any
	if err := json.Unmarshal(body["message"], &message); err != nil {
		t.Fatalf("read the recorded answer's message: %v", err)
	}
	ahead := copy.Record
	ahead.PredecessorSeq, ahead.CoveredSeq = copy.Seq, copy.Record.CoveredSeq+1
	message["seq"] = copy.Seq + 1
	message["data"] = base64.StdEncoding.EncodeToString(mustCatchup(t, ahead))
	raw, err := json.Marshal(message)
	if err != nil {
		t.Fatalf("encode the answer's message: %v", err)
	}
	body["message"] = raw
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	return testnats.Answer{Header: answer.Header, Data: data}
}

// passCopyUnder stores, as js, a message on ENVOY_CONTROL's pass subject under fence, as fan-out
// writes a pass copy: no Nats-Msg-Id, and the control fence's last sequence its one condition. Its
// body is no record's: the fence decides the write by its headers alone.
func passCopyUnder(t *testing.T, js jetstream.JetStream, fence store.Fence) (uint64, error) {
	t.Helper()
	return (&bus.Client{Conn: js.Conn()}).PublishIfLastSubjectSequence(testnats.Context(t), fence.Stream,
		bus.SubjectWrite{Subject: store.ControlPassSubject, Data: []byte(`{"test":"copy"}`)}, fence.Subject, fence.Seq)
}

// freshness drives partition 0's core in the arm's place over what ENVOY_NOTIFICATIONS stores:
// a context whose public scope permits P01, following acme/pub's events, the authority records,
// and GitHub events of acme/pub, each stepped in stored order; owner's copy writer stores the
// copies the core owes and owner reads the passes a held source waits for.
type freshness struct {
	w       *world
	owner   *store.Owner
	cw      *store.CopyWriter
	core    *protocol.Partition
	stepped uint64
	context *protocol.Source
}

// newFreshness is a freshness over owner's writes with the core's freshness window, registering the
// context now.
func newFreshness(t *testing.T, w *world, owner *store.Owner, window time.Duration) *freshness {
	t.Helper()
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits, FreshnessWindow: window}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	reg := registrationOf(contracts.GithubRepositoryPrefix("acme", "pub") + ".>")
	reg.Scope = &protocol.Scope{Scope: native.ProjectScopePublic}
	src := w.contextRecord(t, sid(0), ctxN(1), reg)
	return &freshness{w: w, owner: owner, cw: writerOf(t, owner, 0), core: core, context: &src}
}

// catchUp steps every authority record ENVOY_NOTIFICATIONS stored after the last source stepped
// and before sequence before, and the context record, in stored order, none of which may be held.
func (f *freshness) catchUp(t *testing.T, before uint64) {
	t.Helper()
	var sources []protocol.Source
	for _, rec := range f.w.authorityRecords(t, f.stepped) {
		if rec.msg.Sequence < before {
			sources = append(sources, f.w.storedSource(t, rec.msg.Sequence))
		}
	}
	if f.context != nil {
		sources = append(sources, *f.context)
		f.context = nil
	}
	slices.SortFunc(sources, func(a, b protocol.Source) int { return cmp.Compare(a.Seq, b.Seq) })
	for _, src := range sources {
		if result, err := f.core.Step(src); err != nil || result.Pending != nil || result.Unreadable != nil {
			t.Fatalf("Step(%d %s): %+v, %v", src.Seq, src.Subject, result, err)
		}
		f.stepped = src.Seq
	}
}

// event stores a GitHub event of acme/pub now and answers it as a source; the core steps it later
// (decide).
func (f *freshness) event(t *testing.T) protocol.Source {
	t.Helper()
	subject := contracts.GithubSubject("acme", "pub", "pr")
	return f.w.storedSource(t, f.w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/pub"))}))
}

// decide steps every source stored before src (catchUp) and then src, and answers its result.
func (f *freshness) decide(t *testing.T, src protocol.Source) protocol.Result {
	t.Helper()
	f.catchUp(t, src.Seq)
	result, err := f.core.Step(src)
	if err != nil {
		t.Fatalf("Step(the event at %d): %v", src.Seq, err)
	}
	f.stepped = src.Seq
	return result
}

// resume reads the pass pending waits for through the owner (Owner.ReadPass) and resumes the core
// with it.
func (f *freshness) resume(t *testing.T, pending protocol.Pending) protocol.Result {
	t.Helper()
	read, err := f.owner.ReadPass(testnats.Context(t), pending)
	if err != nil {
		t.Fatalf("read the pass the event at %d waits for: %v", pending.Source.Seq, err)
	}
	result, err := f.core.Resume(read)
	if err != nil {
		t.Fatalf("Resume(the event at %d): %v", pending.Source.Seq, err)
	}
	for _, src := range read.Sources {
		f.stepped = max(f.stepped, src.Seq)
	}
	return result
}

// requireHeld fails the test unless result holds its source for a pass, with no write and no
// context it was withheld from, and answers what it waits for.
func requireHeld(t *testing.T, what string, result protocol.Result) protocol.Pending {
	t.Helper()
	if result.Pending == nil || result.Pending.Kind != protocol.PendingPass || len(result.Writes) != 0 || len(result.Withheld) != 0 {
		t.Fatalf("%s: %+v; want it held for a pass, with no write and withheld from no context", what, result)
	}
	return *result.Pending
}

// requireCopied fails the test unless result copies src into the context's mailbox, with no marker,
// and the copy writer stores that copy there.
func (f *freshness) requireCopied(t *testing.T, what string, result protocol.Result, src protocol.Source) {
	t.Helper()
	var copies []protocol.Write
	for _, write := range result.Writes {
		switch write.Kind {
		case protocol.WriteCopy:
			copies = append(copies, write)
		case protocol.WriteMarker:
			t.Errorf("%s owes a %s marker, want none", what, write.Marker)
		}
	}
	if result.Pending != nil || len(copies) != 1 {
		t.Fatalf("%s: %+v; want one copy", what, result)
	}
	f.w.requireOneMessage(t, mailboxOf(t, sid(0), ctxN(1)), storeOne(t, f.cw, copies[0], src))
}

// A GitHub source stored after a restore of ENVOY_NOTIFICATIONS waits for the first new pass. The
// restore takes ENVOY_NOTIFICATIONS back one pass under a new identity, and the new owner's first
// pass has its reads of Cipher held: a GitHub event stored meanwhile sits in the window before that
// pass. The old pass, under the earlier identity, is fresh by its covered time, which the row reads,
// so only its identity keeps it from deciding: the event is held, and once the new pass lands the
// read of it decides the event, which is copied. It keeps its stores on disk, since its claim
// rests on a snapshot and restore.
func TestASourceAfterANotificationsRestoreWaitsForTheFirstNewPass(t *testing.T) {
	const restored = "notifications-restored"
	w := startWorldOf(t, snapshotWorld)
	r := &restoreRig{world: w}
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	cipher.records.Set("P01", "public", 1)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	pass(t, a)
	snap := r.snapshot(t, bus.Stream)
	pass(t, a)
	r.restore(t, bus.Stream, snap, restored, "restore-notifications")

	next, _, _ := w.acquire(t, 1, config(0, holderB))
	b := authorityWriter(t, next, cipher, store.AuthorityConfig{ReadTimeout: time.Minute}, "P01")
	held, release := cipher.dispatch.hold("P01")
	ran := make(chan error, 1)
	go func() { ran <- passUndeadlined(b) }()
	requireHeldBefore(t, "the new owner's first pass's read of Cipher", held, ran)
	f := newFreshness(t, w, next, protocol.FreshnessWindow)
	src := f.event(t)
	var old *listenerwire.CatchupPassRecord
	for _, rec := range w.authorityRecords(t, 0) {
		if rec.pass != nil {
			old = rec.pass
		}
	}
	if old == nil || old.NotificationsStreamID == restored || src.StoredAt.Sub(old.CoveredAt) >= protocol.FreshnessWindow {
		t.Fatalf("the restored stream's newest pass is %+v, want one of the earlier identity whose covered time is within %s before the event at %s", old, protocol.FreshnessWindow, src.StoredAt)
	}
	pending := requireHeld(t, "the event after the restore", f.decide(t, src))
	release()
	if err := testwait.Receive(t, "the new owner's first pass to end", ran); err != nil {
		t.Fatalf("the new owner's first pass: %v", err)
	}
	f.requireCopied(t, "the event once the first new pass is read", f.resume(t, pending), src)
}

// A pass that waited longer than the freshness window lands with its old covered pair and is not
// fresh. The core's window is shortened to 2 s. Pass 1 decides; pass 2's write waits at a full
// ENVOY_NOTIFICATIONS for 3 s and lands once the rig makes room, its covered time 3 s old. A GitHub
// event stored just after it is not decided by it: it is held, and pass 3, the next pass that
// decides, decides it, and it is copied. In the second schedule the event's window holds the late
// pass alone, the event stored once pass 1 is out of every window: it is held for the next computed
// pass, withheld from no context, and owes no repository_withheld marker.
func TestALatePassIsNotFresh(t *testing.T) {
	const window = 2 * time.Second
	for _, row := range []struct {
		name string
		// after is how long after the late pass lands the event is stored.
		after time.Duration
	}{
		{"an event just after the late pass", 0},
		{"an event whose window holds the late pass alone", window / 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorldOf(t, fanouttest.Options{NotificationsMaxBytes: roomLimit})
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			cipher.records.Set("P01", "public", 1)
			owner, _, _ := w.acquire(t, 0, config(0, holderA))
			a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
			f := newFreshness(t, w, owner, window)
			pass(t, a)
			w.fillNotifications(t)
			ran := make(chan error, 1)
			go func() { ran <- passUndeadlined(a) }()
			time.Sleep(window + time.Second)
			w.makeRoom(t)
			if err := testwait.Receive(t, "the late pass to land", ran); err != nil {
				t.Fatalf("the late pass: %v", err)
			}
			time.Sleep(row.after)
			src := f.event(t)
			result := f.decide(t, src)
			requireNoWithheldMarker(t, "the event after the late pass", result)
			pending := requireHeld(t, "the event after the late pass", result)
			pass(t, a)
			result = f.resume(t, pending)
			requireNoWithheldMarker(t, "the event once the next pass is read", result)
			f.requireCopied(t, "the event once the next pass is read", result, src)
		})
	}
}

// requireNoWithheldMarker fails the test unless result withholds its source from no context and
// owes no repository_withheld marker.
func requireNoWithheldMarker(t *testing.T, what string, result protocol.Result) {
	t.Helper()
	for _, write := range result.Writes {
		if write.Kind == protocol.WriteMarker && write.Marker == native.GapKindRepositoryWithheld {
			t.Fatalf("%s owes a %s marker in %s: %+v; want none", what, write.Marker, write.Mailbox, result)
		}
	}
	if len(result.Withheld) != 0 {
		t.Fatalf("%s is withheld: %+v; want it withheld from no context", what, result.Withheld)
	}
}

// A slow pass covers only what its reads saw. The core's window is shortened to 2 s. Pass 1
// decides; pass 2's reads of Cipher are held for 3 s, and a GitHub event stored then, more than the
// window after pass 2's covered read, is held: pass 2 lands after it and decides nothing for it,
// and pass 3 decides it, and it is copied.
func TestASlowPassCoversOnlyWhatItsReadsSaw(t *testing.T) {
	const window = 2 * time.Second
	w := startWorld(t)
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	cipher.records.Set("P01", "public", 1)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{ReadTimeout: time.Minute}, "P01")
	f := newFreshness(t, w, owner, window)
	pass(t, a)
	held, release := cipher.dispatch.hold("P01")
	ran := make(chan error, 1)
	go func() { ran <- passUndeadlined(a) }()
	requireHeldBefore(t, "pass 2's read of Cipher", held, ran)
	time.Sleep(window + time.Second)
	src := f.event(t)
	release()
	if err := testwait.Receive(t, "pass 2 to end", ran); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	pending := requireHeld(t, "the event during pass 2's reads", f.decide(t, src))
	again := requireHeld(t, "the event once pass 2 is read", f.resume(t, pending))
	pass(t, a)
	f.requireCopied(t, "the event once pass 3 is read", f.resume(t, again), src)
}

// A source stored before a waiting pass lands is held for a fresh pass. The core's window is
// shortened to 2 s. Pass 1 decides; then ENVOY_NOTIFICATIONS is full for longer than the window
// while pass 2 waits, its read of P01 having failed, so a pass that decided the source would
// withhold it. With no copy-fence refresh due, the rig holds pass 2's next retry at the owner's
// proxy, raises the stream's byte limit by the room of one message alone, which a GitHub event of
// acme/pub then takes, releases the retry, which is refused for room again, and makes room: pass 2
// lands after the event with its old covered position and decides nothing for it. On the live
// path the event is held, still held once pass 2 is read, and copied once pass 3, the first pass
// whose covered position is after it, is read. Then a second context registers with a transfer
// whose start is just before the event, and the backfill planner, over the same stored records,
// keeps the registration held once its read reaches the waiting pass and copies the event once its
// next read reaches pass 3, with no repository_withheld marker.
func TestASourceBeforeAWaitingPassIsHeldForAFreshOne(t *testing.T) {
	const window = 2 * time.Second
	w := startWorldOf(t, fanouttest.Options{NotificationsMaxBytes: roomLimit})
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	cipher.records.Set("P01", "public", 1)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	f := newFreshness(t, w, owner, window)
	pass(t, a)

	cipher.dispatch.fail("P01")
	answers := proxy.RecordAnswers(native.AuthorityPassSubject, `"projects"`)
	w.fillNotifications(t)
	ran := make(chan error, 1)
	go func() { ran <- passUndeadlined(a) }()
	testwait.Until(t, "pass 2 to be refused for room", func() (int, bool) {
		n := refusedForRoom(answers.Answers())
		return n, n > 0
	})
	cipher.dispatch.answer("P01", "acme/pub")
	time.Sleep(window + time.Second)
	retry := proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
	requireHeldBefore(t, "pass 2's retry to leave the writer", retry.Held(), ran)
	subject := contracts.GithubSubject("acme", "pub", "pr")
	data := fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/pub"))
	w.roomForOne(t, subject, data)
	ack, err := w.ops.JetStream(bus.Stream).Publish(testnats.Context(t), subject, data)
	if err != nil {
		t.Fatalf("store the GitHub event in the one message's room: %v", err)
	}
	src := w.storedSource(t, ack.Sequence)
	refused := refusedForRoom(answers.Answers())
	retry.Release()
	testwait.Until(t, "pass 2's retry to be refused for room again", func() (int, bool) {
		n := refusedForRoom(answers.Answers())
		return n, n > refused
	})
	w.makeRoom(t)
	if err := testwait.Receive(t, "pass 2 to land", ran); err != nil {
		t.Fatalf("pass 2, which waited at a full %s: %v", bus.Stream, err)
	}

	pending := requireHeld(t, "the event before the waiting pass", f.decide(t, src))
	result := f.resume(t, pending)
	requireNoWithheldMarker(t, "the event once the waiting pass is read", result)
	again := requireHeld(t, "the event once the waiting pass is read", result)
	var waited *listenerwire.CatchupPassRecord
	for _, rec := range w.authorityRecords(t, src.Seq) {
		if rec.pass != nil {
			waited = rec.pass
		}
	}
	if waited == nil || waited.CoveredSeq >= src.Seq || src.StoredAt.Sub(waited.CoveredAt) <= window {
		t.Fatalf("the pass stored after the event is %+v, want the waiting pass with its covered position before the event at %d and more than %s older than it", waited, src.Seq, window)
	}
	pass(t, a)
	f.requireCopied(t, "the event once pass 3 is read", f.resume(t, again), src)

	reg := registrationWith(&listenerwire.CatchupHeadTransfer{ID: strings.Repeat("0", 31) + "2", Start: src.Seq - 1}, contracts.GithubRepositoryPrefix("acme", "pub")+".>")
	reg.Scope = &protocol.Scope{Scope: native.ProjectScopePublic}
	registration := w.contextRecord(t, sid(1), ctxN(2), reg)
	f.catchUp(t, registration.Seq)
	b := heldBackfill(t, owner, f.core, registration)
	result, err = b.Resume(testnats.Context(t))
	if err != nil {
		t.Fatalf("the backfill's resumption through the waiting pass: %v", err)
	}
	requireNoWithheldMarker(t, "the event in the backfill through the waiting pass", result)
	if result.Pending == nil || result.Pending.Kind != protocol.PendingBackfillAuthority || len(result.Writes) != 0 {
		t.Fatalf("the backfill's resumption through the waiting pass = %+v; want the registration held for a next pass, with no write", result)
	}
	result, err = b.Resume(testnats.Context(t))
	if err != nil || result.Pending != nil {
		t.Fatalf("the backfill's resumption through pass 3 = %+v, %v; want the writes it owes", result, err)
	}
	requireNoWithheldMarker(t, "the event in the backfill through pass 3", result)
	if _, err := b.Store(testnats.Context(t), f.cw); err != nil {
		t.Fatalf("the backfill's stores: %v", err)
	}
	w.requireBackfillLog(t, mailboxOf(t, sid(1), ctxN(2)), copyAt(w.streamID(t, bus.Stream), src.Seq), native.MarkerRegistration)
}

// roomForOne raises ENVOY_NOTIFICATIONS' byte limit, as the operator, to the bytes it holds and the
// stored size of one message of data on subject with no header, as the operator publishes it into
// its own account (fanouttest.SmallestFiller and its body), so that message takes all the room.
func (w *world) roomForOne(t *testing.T, subject string, data []byte) {
	t.Helper()
	js := w.ops.JetStream(bus.Stream)
	s, err := js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	info := s.CachedInfo()
	cfg := info.Config
	cfg.MaxBytes = int64(info.State.Bytes) + fanouttest.SmallestFiller(subject) + int64(len(data))
	if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("raise %s's byte limit to %d: %v", bus.Stream, cfg.MaxBytes, err)
	}
}
