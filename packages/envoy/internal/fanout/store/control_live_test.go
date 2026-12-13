//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"errors"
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
	owner *scan.Partition
	c     *fanouttest.HeadContext
	// key is the context's head key, subject its subject in envoy_context_records' stream, and
	// headSubject the subject the bucket's source stores each head on in ENVOY_NOTIFICATIONS.
	key, subject, headSubject string
	// offered is the last source handed to the owner.
	offered uint64
}

func newConfirmingOwner(t *testing.T) *confirmingOwner {
	t.Helper()
	const partition, partitions = uint32(1), uint32(2)
	w := startWorld(t)
	r := &confirmingOwner{w: w, heads: fanouttest.ContextHeads(t, w.operatorConn)}
	r.conn, r.proxy = w.rig.ConnectFanout(t, 0)
	owner, err := scan.ActivateRouted(testnats.Context(t), r.conn, scan.Config{
		Partitions: partitions, Holder: holderA,
		Mailboxes: unboundedAdmission, Notifications: unboundedAdmission,
		ContextCap: contextCap, ScopePermits: native.ScopePermits, Visibility: privateProjects{},
	}, partition)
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
	msg, err := r.w.leader.LastBySubject(testnats.Context(t), store.ContextRecordsStream, r.subject)
	if err != nil {
		t.Fatalf("read the head key at its leader: %v", err)
	}
	return msg
}

// decideThrough hands the owner each source of the context's head subject after the last it was
// handed, through seq, each decided in one turn, which must leave no source held.
func (r *confirmingOwner) decideThrough(t *testing.T, seq uint64) {
	t.Helper()
	for _, msg := range r.w.messagesOn(t, bus.Stream, r.headSubject) {
		if msg.Sequence <= r.offered || msg.Sequence > seq {
			continue
		}
		if err := r.owner.Offer(r.w.storedSource(t, msg.Sequence)); err != nil {
			t.Fatalf("hand the owner the head at %d: %v", msg.Sequence, err)
		}
		r.offered = msg.Sequence
		if err := r.owner.Turn(testnats.Context(t)); err != nil {
			t.Fatalf("decide the head at %d: %v", msg.Sequence, err)
		}
		if r.owner.Settled() != msg.Sequence {
			t.Fatalf("the head at %d is held unsettled: the owner settled through %d", msg.Sequence, r.owner.Settled())
		}
	}
}

// markers are the source sequence each registration marker in the context's mailbox names, in the
// mailbox's order.
func (r *confirmingOwner) markers(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, msg := range r.w.messagesOn(t, native.MailboxStream, mailboxOf(t, r.c.SID, r.c.Ctx)) {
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
	head.Registration.Seq, head.Registration.Stream = &src.Seq, stream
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
		msg, err := w.leader.LastBySubject(testnats.Context(t), bus.Stream, r.headSubject)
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
	// this flush returns, whatever answer the owner waited for.
	if err := r.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the owner's connection: %v", err)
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
			msg, err := r.w.leader.LastBySubject(testnats.Context(t), bus.Stream, r.headSubject)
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

// A loss mark rules out registration even when its head already holds a position or names a
// different registration. Otherwise settling a refused confirmation could revive a lost context.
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
			src, revision := commitUnconfirmedRegistration(t, r.w, r.c)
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
				head.Registration.Seq, head.Registration.Stream = &src.Seq, stream
			}
			if row.foreign {
				head.Registration.ID = "22222222222222222222222222222222"
				head.Change.ID = head.Registration.ID
			}
			value, err := listenerwire.EncodeCatchup(head)
			if err != nil {
				t.Fatalf("encode the loss mark: %v", err)
			}
			if _, err := r.w.bucket(t, native.ContextRecordsBucket).Update(testnats.Context(t), r.key, value, revision); err != nil {
				t.Fatalf("write the loss mark over the unconfirmed registration: %v", err)
			}
			mark := testwait.Until(t, "the loss mark to be sourced", func() (uint64, bool) {
				msg, err := r.w.leader.LastBySubject(testnats.Context(t), bus.Stream, r.headSubject)
				if errors.Is(err, bus.ErrNoMessage) {
					return 0, false
				}
				if err != nil {
					t.Fatalf("read the context's newest sourced head: %v", err)
				}
				return msg.Sequence, bytes.Equal(msg.Data, value)
			})
			written := r.headKey(t)

			r.decideThrough(t, src.Seq)
			if st, ok := r.state(); ok && st.Status == listenerwire.FanoutContextStatusRegistered {
				t.Fatalf("the owner applied the registration over the loss mark: %+v", st)
			}
			if got := r.markers(t); len(got) != 0 {
				t.Fatalf("the owner applied the registration over the loss mark: registration markers at %v", got)
			}
			r.decideThrough(t, mark)
			if st, ok := r.state(); !ok || st.Status != protocol.StatusUnknown {
				t.Fatalf("after the loss mark the context is %+v, present=%t; want it unknown", st, ok)
			}
			if stored := r.headKey(t); stored.Sequence != written.Sequence || !bytes.Equal(stored.Data, written.Data) {
				t.Fatalf("the owner confirmed over the loss mark: the head key is at revision %d, want the mark's %d", stored.Sequence, written.Sequence)
			}
		})
	}
}
