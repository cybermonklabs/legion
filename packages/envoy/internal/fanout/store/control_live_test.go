//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"math"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// confirmingOwner is a world with envoy_context_records and its source into ENVOY_NOTIFICATIONS,
// the owner of partition 1 of 2 as the router arm runs it on a connection as fan-out's storage user
// through proxy, and a context of a session of that partition, whose head key no one has written.
type confirmingOwner struct {
	w     *world
	heads *fanouttest.Heads
	conn  *natsgo.Conn
	proxy *testnats.Proxy
	// pinned is the replica's pinned connection, through proxy, which the owner confirms on.
	pinned *store.PinnedClient
	owner  *scan.Partition
	c      *fanouttest.HeadContext
	// key is the context's head key, subject its subject in envoy_context_records' stream, and
	// headSubject the subject the bucket's source stores each head on in ENVOY_NOTIFICATIONS.
	key, subject, headSubject string
	// offered is the last source handed to the owner.
	offered uint64
}

func newConfirmingOwner(t *testing.T) *confirmingOwner {
	t.Helper()
	return confirmingOwnerIn(t, startWorld(t))
}

// routedConfig is the configuration of holder's routed owner of partition 1 of 2 in these tests,
// which confirms each registration on pinned, the replica's pinned connection.
func routedConfig(holder string, pinned *store.PinnedClient) scan.Config {
	return scan.Config{
		Partitions: 2, Holder: holder,
		ContextCap: contextCap, ScopePermits: native.ScopePermits,
		Pinned: pinned,
	}
}

// confirmingOwnerIn is newConfirmingOwner's rig in w, the owner's connection made with opts.
func confirmingOwnerIn(t *testing.T, w *world, opts ...natsgo.Option) *confirmingOwner {
	t.Helper()
	return confirmingOwnerOf(t, w, func(cfg scan.Config) scan.Config { return cfg }, opts...)
}

// confirmingOwnerOf is confirmingOwnerIn with the owner's configuration as configure changes it.
func confirmingOwnerOf(t *testing.T, w *world, configure func(scan.Config) scan.Config, opts ...natsgo.Option) *confirmingOwner {
	t.Helper()
	const partition, partitions = uint32(1), uint32(2)
	r := &confirmingOwner{w: w, heads: fanouttest.ContextHeads(t, w.ops)}
	r.conn, r.proxy = w.rig.ConnectFanout(t, 0, opts...)
	r.pinned = w.rig.KeepPinned(t, r.proxy.URL())
	owner, err := scan.ActivateRouted(testnats.Context(t), r.conn, configure(routedConfig(holderA, r.pinned)), partition)
	if err != nil {
		t.Fatalf("activate the owner of partition %d: %v", partition, err)
	}
	t.Cleanup(owner.Close)
	r.owner, r.offered = owner, owner.Seen()
	var session string
	for n := range uint32(10000) {
		if candidate := sid(n); native.FanoutPartition(candidate, partitions) == partition {
			session = candidate
			break
		}
	}
	if session == "" {
		t.Fatal("no fixture session belongs to the owner's partition")
	}
	r.c = r.heads.Context(session, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	if r.key, err = native.ContextHeadKey(r.c.SID, r.c.Ctx); err != nil {
		t.Fatalf("build the context's head key: %v", err)
	}
	if r.subject, err = native.ContextHeadKeySubject(r.c.SID, r.c.Ctx); err != nil {
		t.Fatalf("build the head key's subject: %v", err)
	}
	if r.headSubject, err = native.ContextSubject(r.c.SID, r.c.Ctx); err != nil {
		t.Fatalf("build the context's head subject: %v", err)
	}
	return r
}

// state is the owner's state of the context, and whether it holds one.
func (r *confirmingOwner) state() (protocol.ContextState, bool) {
	st, ok := r.owner.State().Contexts[protocol.ContextKey{Session: r.c.SID, Context: r.c.Ctx}]
	return st, ok
}

// headKey is the head key's newest message in envoy_context_records' stream, read at its leader.
func (r *confirmingOwner) headKey(t *testing.T) bus.SubjectMessage {
	t.Helper()
	msg, err := r.w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, r.subject)
	if err != nil {
		t.Fatalf("read the head key at its leader: %v", err)
	}
	return msg
}

// decideThrough hands the owner each source of the context's head subject after the last it was
// handed, through seq, each decided in one turn (decide).
func (r *confirmingOwner) decideThrough(t *testing.T, seq uint64) {
	t.Helper()
	r.decideOnThrough(t, r.headSubject, seq)
}

func (r *confirmingOwner) decideOnThrough(t *testing.T, subject string, seq uint64) {
	t.Helper()
	for _, msg := range r.w.messagesOn(t, bus.Stream, subject) {
		if msg.Sequence > r.offered && msg.Sequence <= seq {
			r.decide(t, msg.Sequence)
		}
	}
}

// decide hands the owner the source at seq, as the router hands it a source of its partition, and
// decides it in one turn, which must leave no source held.
func (r *confirmingOwner) decide(t *testing.T, seq uint64) {
	t.Helper()
	if err := r.owner.Offer(r.w.storedSource(t, seq)); err != nil {
		t.Fatalf("hand the owner the source at %d: %v", seq, err)
	}
	r.offered = seq
	if err := r.owner.Turn(testnats.Context(t)); err != nil {
		t.Fatalf("decide the source at %d: %v", seq, err)
	}
	if r.owner.Settled() != seq {
		t.Fatalf("the source at %d is held unsettled: the owner settled through %d", seq, r.owner.Settled())
	}
}

// markers are the source sequence each registration marker in the context's mailbox names, in the
// mailbox's order.
func (r *confirmingOwner) markers(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, msg := range r.w.mailboxItems(t, mailboxOf(t, r.c.SID, r.c.Ctx)) {
		header := natsgo.Header(msg.Header)
		if header.Get(native.HeaderMarker) != native.MarkerRegistration {
			t.Fatalf("the mailbox holds a message at %d that is no registration marker: %v", msg.Sequence, header)
		}
		out = append(out, header.Get(native.HeaderSourceSeq))
	}
	return out
}

// Case (f2) of fanout-v-eligibility: the proxy holds the owner's conditional confirmation after the
// owner took the registration's revision, so a catch-up reader's confirmation on that revision
// lands first and is sourced before the owner's write reaches the server.
func TestARefusedConfirmationReadsTheHeadKeyAgainAndAppliesOnce(t *testing.T) {
	r := newConfirmingOwner(t)
	w := r.w
	src, revision := commitUnconfirmedRegistration(t, w, r.c, backfillTopic)
	stream, err := native.RegistrationStream(src.StreamID)
	if err != nil {
		t.Fatalf("build the registration's stream: %v", err)
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](src.Data)
	if err != nil {
		t.Fatalf("decode the unconfirmed registration: %v", err)
	}
	head.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: src.Seq, Stream: stream}
	confirmed, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		t.Fatalf("encode the catch-up reader's confirmation: %v", err)
	}

	held := r.proxy.Withhold(r.subject, "")
	ctx, cancel := context.WithCancel(testnats.Context(t))
	finished := make(chan struct{})
	var processErr error
	go func() {
		processErr = r.owner.Process(ctx, src)
		close(finished)
	}()
	t.Cleanup(func() {
		cancel()
		held.Release()
		testwait.Receive(t, "the owner's registration processing to end", finished)
	})
	testwait.Until(t, "the owner's confirmation to reach the hold on its write path", func() (bool, bool) {
		select {
		case <-finished:
			t.Fatalf("the owner ended registration processing before its confirmation write: %v", processErr)
		default:
		}
		select {
		case <-held.Held():
			return true, true
		default:
			return false, false
		}
	})

	readerRevision, err := w.bucket(t, native.ContextRecordsBucket).Update(testnats.Context(t), r.key, confirmed, revision)
	if err != nil {
		t.Fatalf("the catch-up reader's confirmation on the registration's revision %d: %v", revision, err)
	}
	readerHead := testwait.Until(t, "the catch-up reader's confirmation to be sourced into ENVOY_NOTIFICATIONS", func() (uint64, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, r.headSubject)
		if err != nil {
			t.Fatalf("read the registration's sourced heads: %v", err)
		}
		return msg.Sequence, msg.Sequence > src.Seq && bytes.Equal(msg.Data, confirmed)
	})
	held.Release()
	testwait.Receive(t, "the owner to apply the registration after its refused confirmation", finished)
	if processErr != nil {
		t.Fatalf("the owner took its refused confirmation as an error: %v", processErr)
	}
	// The server reads a connection's operations in order, so the released write is judged before
	// this flush of the pinned connection it went on returns, whatever answer the owner waited for.
	if err := r.pinned.Client().Flush(testnats.Context(t)); err != nil {
		t.Fatalf("flush the owner's pinned connection: %v", err)
	}

	if stored := r.headKey(t); stored.Sequence != readerRevision || !bytes.Equal(stored.Data, confirmed) {
		t.Fatalf("the head key is at revision %d holding %s; want the catch-up reader's confirmation alone, at %d", stored.Sequence, stored.Data, readerRevision)
	}
	if got := w.messagesOn(t, bus.Stream, r.headSubject); len(got) != 3 || got[2].Sequence != readerHead {
		t.Fatalf("the head subject holds %d records; want the creation, the commit and the catch-up reader's confirmation at %d alone", len(got), readerHead)
	}
	if st, ok := r.state(); !ok || st.Status != listenerwire.FanoutContextStatusRegistered || st.Cut != src.Seq {
		t.Fatalf("the context is %+v, present=%t; want it registered at the stored position %d", st, ok, src.Seq)
	}
	if got := r.markers(t); len(got) != 1 || got[0] != native.FormatSequence(src.Seq) {
		t.Fatalf("the mailbox holds registration markers at %v; want one, at the stored position %d", got, src.Seq)
	}
}

// supersede commits a first registration of r's context and then, before the owner meets that
// commit, writes the record form names over it, as catch-up does once it has confirmed the
// registration: a later registration of the context under another id; the context's retirement
// and the collection record of its keys; or that collection and the keys' delete, the normal end
// of a retired context. It answers the sequences at which the bucket's source stored the first
// registration's commit and, for the later registration, its commit, 0 for the other forms.
func (r *confirmingOwner) supersede(t *testing.T, form string) (first, later uint64) {
	t.Helper()
	first = r.c.Register()
	switch form {
	case "registration":
		return first, r.c.Register()
	case "collection", "end":
		r.c.Retire()
		collection := r.c.Head()
		collection.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
		r.c.Write(collection)
	}
	if form == "end" {
		if err := r.w.bucket(t, native.ContextRecordsBucket).Delete(testnats.Context(t), r.key); err != nil {
			t.Fatalf("delete the retired context's head key: %v", err)
		}
		testwait.Until(t, "the head key's delete marker to be sourced", func() (bool, bool) {
			msg, err := r.w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, r.headSubject)
			if err != nil {
				t.Fatalf("read the context's newest sourced head: %v", err)
			}
			deleted := natsgo.Header(msg.Header).Get("KV-Operation") == "DEL"
			return deleted, deleted
		})
	}
	return first, 0
}

// testSuperseded runs one superseded form: the owner's confirmation of the first registration is
// refused, the head key no longer holds that registration's position, and the owner applies the
// registration once at its own sourced record's position and writes nothing; then it applies the
// later records in their order, a later registration at its own position.
func testSuperseded(t *testing.T, form string) {
	r := newConfirmingOwner(t)
	first, later := r.supersede(t, form)
	r.decideThrough(t, first)
	if st, ok := r.state(); !ok || st.Status != listenerwire.FanoutContextStatusRegistered || st.Cut != first {
		t.Fatalf("after the first registration the context is %+v, present=%t; want it registered at its own position %d", st, ok, first)
	}
	if later == 0 {
		r.decideThrough(t, math.MaxUint64)
		if form == "end" {
			r.c = r.heads.Context(r.c.SID, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
		}
		later = r.c.Register()
	}
	written := r.headKey(t)
	r.decideThrough(t, math.MaxUint64)

	if stored := r.headKey(t); stored.Sequence != written.Sequence || !bytes.Equal(stored.Data, written.Data) {
		t.Fatalf("the owner wrote the head key: it is at revision %d, want catch-up's last write at %d", stored.Sequence, written.Sequence)
	}
	if got, want := r.markers(t), []string{native.FormatSequence(first), native.FormatSequence(later)}; !slices.Equal(got, want) {
		t.Fatalf("the mailbox holds registration markers at %v; want the first registration once at %d, then the later one at %d", got, first, later)
	}
	if st, ok := r.state(); !ok || st.Status != listenerwire.FanoutContextStatusRegistered || st.Cut != later {
		t.Fatalf("the context is %+v, present=%t; want the later registration in force at its own position %d", st, ok, later)
	}
}

func TestARegistrationALaterRegistrationReplacedAppliesOnceAtItsOwnPosition(t *testing.T) {
	testSuperseded(t, "registration")
}

func TestACollectedRegistrationAppliesOnceAtItsOwnPosition(t *testing.T) {
	testSuperseded(t, "collection")
}

func TestARegistrationWhoseKeyEndedAppliesOnceAtItsOwnPosition(t *testing.T) {
	testSuperseded(t, "end")
}

// Case (m9) of fanout-v-eligibility: a restore marks a context lost over its unconfirmed
// registration, and a stand-in collector that never confirms writes the collection record over
// the mark, keeping it; no other writer touches the head key. The owner then meets the
// registration unconfirmed under that lost head, whose mark it reads from the head itself, of
// whatever registration and with or without a position: it writes nothing to the head key and
// applies nothing, so no confirmation head lands after the collection record, and fan-out copies
// nothing to the context until a later registration ends the loss.
func TestARefusedConfirmationOverALossMarkAppliesNothing(t *testing.T) {
	for _, row := range []struct {
		name    string
		pair    bool
		foreign bool
	}{
		{name: "same registration without position"},
		{name: "same registration with position", pair: true},
		{name: "different registration without position", foreign: true},
		{name: "different registration with position", pair: true, foreign: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newConfirmingOwner(t)
			bucket := r.w.bucket(t, native.ContextRecordsBucket)
			// write writes head into the head key on revision on, and answers the revision it took
			// and the sequence its sourced head landed at, once the bucket's source stored it.
			write := func(what string, head listenerwire.CatchupContextHead, on uint64) (uint64, uint64) {
				t.Helper()
				value, err := listenerwire.EncodeCatchup(head)
				if err != nil {
					t.Fatalf("encode %s: %v", what, err)
				}
				revision, err := bucket.Update(testnats.Context(t), r.key, value, on)
				if err != nil {
					t.Fatalf("write %s on revision %d: %v", what, on, err)
				}
				return revision, testwait.Until(t, what+" to be sourced", func() (uint64, bool) {
					msg, err := r.w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, r.headSubject)
					if err != nil {
						t.Fatalf("read the context's newest sourced head: %v", err)
					}
					return msg.Sequence, bytes.Equal(msg.Data, value)
				})
			}
			mailbox := mailboxOf(t, r.c.SID, r.c.Ctx)
			// mailboxLog lists the application items and their source sequences.
			mailboxLog := func() []string {
				out := []string{}
				for _, msg := range r.w.mailboxItems(t, mailbox) {
					header := natsgo.Header(msg.Header)
					kind := header.Get(native.HeaderMarker)
					if kind == "" {
						kind = "copy"
					}
					out = append(out, kind+" "+header.Get(native.HeaderSourceSeq))
				}
				return out
			}

			src, revision := commitUnconfirmedRegistration(t, r.w, r.c, backfillTopic)
			head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](src.Data)
			if err != nil {
				t.Fatalf("decode the unconfirmed registration: %v", err)
			}
			head.Lost = listenerwire.CatchupLostKept
			if row.pair {
				stream, err := native.RegistrationStream(src.StreamID)
				if err != nil {
					t.Fatalf("build the registration's stream: %v", err)
				}
				head.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: src.Seq, Stream: stream}
			}
			if row.foreign {
				head.Registration.ID = "22222222222222222222222222222222"
				head.Change.ID = head.Registration.ID
			}
			markRevision, mark := write("the restore's loss mark", head, revision)
			head.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
			_, collected := write("the collection record", head, markRevision)
			written := r.headKey(t)
			r.proxy.TakeSubjects(t)

			r.decideThrough(t, src.Seq)
			if st, ok := r.state(); ok && st.Status == listenerwire.FanoutContextStatusRegistered {
				t.Fatalf("the owner applied the registration over the loss mark: %+v", st)
			}
			if got := r.markers(t); len(got) != 0 {
				t.Fatalf("the owner applied the registration over the loss mark: registration markers at %v", got)
			}
			r.decideThrough(t, mark)
			if st, ok := r.state(); !ok || st.Status != protocol.StatusLost {
				t.Fatalf("after the loss mark the context is %+v, present=%t; want it lost", st, ok)
			}
			r.decideThrough(t, collected)
			if st, ok := r.state(); !ok || st.Status != protocol.StatusLost {
				t.Fatalf("after the collection record the context is %+v, present=%t; want it lost", st, ok)
			}
			lostSource := r.w.publish(t, backfillTopic, bus.Stream)
			r.decide(t, lostSource)
			if err := r.pinned.Client().Flush(testnats.Context(t)); err != nil {
				t.Fatalf("flush the owner's pinned connection: %v", err)
			}

			if stored := r.headKey(t); stored.Sequence != written.Sequence || !bytes.Equal(stored.Data, written.Data) {
				t.Fatalf("the owner confirmed over the loss mark: the head key is at revision %d, want the collection record's %d", stored.Sequence, written.Sequence)
			}
			if got := r.w.messagesOn(t, bus.Stream, r.headSubject); len(got) != 4 || got[3].Sequence != collected {
				t.Fatalf("the head subject holds %d records; want the creation, the commit, the loss mark and the collection record at %d last", len(got), collected)
			}
			if slices.Contains(r.proxy.TakeSubjects(t), r.subject) {
				t.Fatalf("the owner wrote to the head key %s over the loss mark", r.subject)
			}
			if got := mailboxLog(); len(got) != 0 {
				t.Fatalf("the lost context's mailbox holds %q; want nothing before a registration ends the loss", got)
			}

			_, again := write("a later registration", *registrationOf(backfillTopic).Head, written.Sequence)
			r.decideThrough(t, again)
			if st, ok := r.state(); !ok || st.Status != listenerwire.FanoutContextStatusRegistered || st.Cut != again {
				t.Fatalf("after the later registration the context is %+v, present=%t; want it registered at %d", st, ok, again)
			}
			later := r.w.publish(t, backfillTopic, bus.Stream)
			r.decide(t, later)
			if got, want := mailboxLog(), []string{native.MarkerRegistration + " " + native.FormatSequence(again), "copy " + native.FormatSequence(later)}; !slices.Equal(got, want) {
				t.Fatalf("the context's mailbox holds %q; want %q, no copy of the source at %d decided while it was lost", got, want, lostSource)
			}
		})
	}
}
