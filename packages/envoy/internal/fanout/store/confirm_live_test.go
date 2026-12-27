//go:build natslive

package store_test

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A confirmation's attempt makes every call on the replica's pinned connection that stood at its
// start, never on a later one, which could reach a store restored since the attempt read it. The
// rig's proxy cuts that connection once the stream has stored the attempt's conditional write and
// while its acknowledgement is held, and lets dials through again at once: the write answers
// bus.ErrUnacknowledged, and its read-back on the ended connection bus.ErrConnectionEnded. The
// replica dials one replacement for the drop, and the proxy records no call of the attempt on it.
// The next attempt, on the replacement, settles the registration at the position the unanswered
// write stored.
func TestAConfirmationWhoseConnectionEndsMidAttemptFailsWithErrConnectionEnded(t *testing.T) {
	w := startWorld(t)
	proxy := testnats.StartProxy(t, w.rig.Servers[0].URL(), testnats.ProxyRecordSubjects())
	pinned := w.rig.KeepPinned(t, proxy.URL())
	cfg := config(1, holderA)
	cfg.Pinned = pinned
	u := unconfirmedRegistration(t, w, cfg)
	// attemptCalls are the subjects among subjects of an attempt's reads and write of the head key.
	attemptCalls := func(subjects []string) []string {
		return slices.DeleteFunc(subjects, func(subject string) bool {
			return subject != u.subject && subject != fanouttest.MessageGet(store.ContextRecordsStream) && subject != fanouttest.StreamInfo(store.ContextRecordsStream)
		})
	}

	first := pinned.Client()
	held := proxy.WithholdPublishAck(store.ContextRecordsStream, u.revision+1)
	defer held.Release()
	ctx := testnats.Context(t)
	answered := make(chan error, 1)
	go func() {
		_, err := u.owner.ConfirmRegistration(ctx, u.src, u.rec, u.epoch)
		answered <- err
	}()
	testwait.Until(t, "the stream to store the attempt's write on the pinned connection", func() (bool, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the attempt answered %v before the stream stored its write on the pinned connection", err)
		case <-held.Held():
			return true, true
		default:
		}
		return false, false
	})
	if calls := attemptCalls(proxy.TakeSubjects(t)); !slices.Contains(calls, u.subject) {
		t.Fatalf("the attempt's calls on the pinned connection are %v; want its write on %s among them", calls, u.subject)
	}
	relayed := proxy.Relayed()
	proxy.Cut()
	proxy.Restore()
	err := testwait.Receive(t, "the attempt whose pinned connection ended", answered)
	if !errors.Is(err, bus.ErrUnacknowledged) || !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the attempt answered %v; want its write's bus.ErrUnacknowledged and its read-back's bus.ErrConnectionEnded", err)
	}
	held.Release()
	testwait.Until(t, "the replica to dial the pinned connection's replacement", func() (bool, bool) {
		replaced := pinned.Client() != first
		return replaced, replaced
	})
	if n := proxy.Relayed() - relayed; n != 1 {
		t.Fatalf("the replica dialled %d pinned connections for one drop; want one replacement", n)
	}
	if calls := attemptCalls(proxy.TakeSubjects(t)); len(calls) != 0 {
		t.Fatalf("the attempt went on over the replacement connection: %v", calls)
	}
	if seq := u.newest(t, w); seq != u.revision+1 {
		t.Fatalf("the head key's newest message is at %d; want the unanswered write, stored at %d", seq, u.revision+1)
	}

	confirmed, err := u.owner.ConfirmRegistration(ctx, u.src, u.rec, u.epoch)
	if err != nil || confirmed == nil || confirmed.Head.Registration.ContextRetirementPair == nil || confirmed.Head.Registration.Seq != u.src.Seq {
		t.Fatalf("the next attempt answered %+v, %v; want the registration at its stored position %d", confirmed, err, u.src.Seq)
	}
	if calls := attemptCalls(proxy.TakeSubjects(t)); len(calls) == 0 {
		t.Fatal("the next attempt made no call on the replacement connection")
	}
	if seq := u.newest(t, w); seq != u.revision+1 {
		t.Fatalf("the head key's newest message is at %d after the next attempt; want the unanswered write at %d, written once", seq, u.revision+1)
	}
}

// An owner whose configuration names no pinned connection confirms no registration and writes
// nothing to the head key: its storage connection, which nats.go reconnects in place, never stands
// in for the pinned one.
func TestAnOwnerWithNoPinnedConnectionConfirmsNothing(t *testing.T) {
	w := startWorld(t)
	u := unconfirmedRegistration(t, w, config(1, holderA))
	confirmed, err := u.owner.ConfirmRegistration(testnats.Context(t), u.src, u.rec, u.epoch)
	if err == nil || confirmed != nil {
		t.Fatalf("the owner with no pinned connection answered %+v, %v; want a refusal", confirmed, err)
	}
	if seq := u.newest(t, w); seq != u.revision {
		t.Fatalf("the head key's newest message is at %d; want the registration's commit at %d alone", seq, u.revision)
	}
}

// headKeys begins the subject of every head key of envoy_context_records.
const headKeys = "$KV.envoy_context_records.h."

// headKeyCondition is the header a kind of head-key write rests on, and the value its write gives
// it; a put of h.sync rests on none, name "".
type headKeyCondition struct{ name, value string }

// Every write fan-out makes to a head key of envoy_context_records carries the condition its kind
// of write rests on, and nothing that makes it more than a conditional put. The rig's proxy records
// each publish of the replica's pinned connection under the head keys with its header block, and
// each is on a subject its row names and carries that subject's condition header once, at the
// row's value, and neither KV-Operation, which makes it a marker a read takes as no key, nor
// Nats-Rollup, which drops the key's earlier records; each subject the row names is published.
// The proxy records a publish before the stream answers it, so the publishes are judged before
// the row's own answer. A registration's confirmation writes h.<sid>.<ctx> conditional on
// Nats-Expected-Last-Subject-Sequence at the registration's revision, and a witness record at the
// revision its owner read; a put of h.sync, the bus's key-value put, carries the owner's nonce in
// its sync record and neither a condition nor a Nats-Msg-Id.
func TestEveryHeadKeyWriteCarriesOnlyItsCondition(t *testing.T) {
	for _, row := range []struct {
		name string
		// write makes the row's writes on a replica whose pinned connection runs through proxy,
		// and returns the condition each head key it writes carries, by subject, and its error.
		write func(t *testing.T, w *world, proxy *testnats.Proxy) (map[string]headKeyCondition, error)
	}{
		{name: "a registration's confirmation", write: confirmationWrite},
		{name: "a witness record", write: witnessWrite},
		{name: "a put of h.sync", write: syncWrite},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			proxy := testnats.StartProxy(t, w.rig.Servers[0].URL())
			recorded := proxy.RecordPublishes(headKeys)
			conditions, err := row.write(t, w, proxy)
			published := map[string]bool{}
			for _, publish := range recorded.Publishes() {
				published[publish.Subject] = true
				condition, named := conditions[publish.Subject]
				if !named {
					t.Errorf("the replica published on %s, a head key the row's write does not name", publish.Subject)
					continue
				}
				var header natsgo.Header
				if publish.Header != nil {
					var decodeErr error
					if header, decodeErr = natsgo.DecodeHeadersMsg(publish.Header); decodeErr != nil {
						t.Errorf("decode the header block of the publish on %s: %v", publish.Subject, decodeErr)
						continue
					}
				}
				switch {
				case condition.name == "":
					for _, name := range []string{"Nats-Expected-Last-Subject-Sequence", "Nats-Msg-Id"} {
						if values, ok := header[name]; ok {
							t.Errorf("the publish on %s carries %s %q; want none on a put of h.sync", publish.Subject, name, values)
						}
					}
				default:
					if got := header[condition.name]; !slices.Equal(got, []string{condition.value}) {
						t.Errorf("the publish on %s carries %s %q; want %q alone", publish.Subject, condition.name, got, condition.value)
					}
				}
				for _, name := range []string{"KV-Operation", "Nats-Rollup"} {
					if values, ok := header[name]; ok {
						t.Errorf("the publish on %s carries %s %q; want none on a head-key write", publish.Subject, name, values)
					}
				}
			}
			for subject := range conditions {
				if !published[subject] {
					t.Errorf("the replica made no publish on %s", subject)
				}
			}
			if err != nil {
				t.Fatalf("the row's write answered %v", err)
			}
		})
	}
}

// confirmationWrite confirms a registration of a context of sid(1), committed with no position,
// through partition 1's owner, whose pinned connection runs through proxy: its write of the head
// key rests on the registration's revision.
func confirmationWrite(t *testing.T, w *world, proxy *testnats.Proxy) (map[string]headKeyCondition, error) {
	t.Helper()
	cfg := config(1, holderA)
	cfg.Pinned = w.rig.KeepPinned(t, proxy.URL())
	u := unconfirmedRegistration(t, w, cfg)
	_, err := u.owner.ConfirmRegistration(testnats.Context(t), u.src, u.rec, u.epoch)
	return map[string]headKeyCondition{u.subject: {name: "Nats-Expected-Last-Subject-Sequence", value: strconv.FormatUint(u.revision, 10)}}, err
}

// witnessWrite writes the witness record of a registration of a context of sid(1) a reader
// confirmed with no witness, through partition 1's owner, whose pinned connection runs through
// proxy: it rests on the head key's revision the owner read.
func witnessWrite(t *testing.T, w *world, proxy *testnats.Proxy) (map[string]headKeyCondition, error) {
	t.Helper()
	c := confirmedWithoutWitnessOn(t, w, proxy)
	attempt, key := c.read(t)
	err := attempt.WriteWitness(testnats.Context(t), key, c.pair)
	return map[string]headKeyCondition{c.subject: {name: "Nats-Expected-Last-Subject-Sequence", value: strconv.FormatUint(key.Revision, 10)}}, err
}

// syncWrite waits on the landing of a head value of a session of partition 1 that ENVOY_NOTIFICATIONS
// holds no record of, through partition 1's owner, whose pinned connection runs through proxy:
// with the bucket's source paused it puts a sync record to h.sync, of a 32-hex nonce, and once the
// source resumes the sync lands.
func syncWrite(t *testing.T, w *world, proxy *testnats.Proxy) (map[string]headKeyCondition, error) {
	t.Helper()
	l := headLandingOn(t, w, proxy)
	l.heads.PauseSource(true)
	revision := l.create(t, "ses_landing_b", ctxN(2))
	done := l.await(t, []store.HeadKey{{Session: "ses_landing_b", Context: ctxN(2), Revision: revision}})
	untilSyncBound(t, "the owner's put of h.sync", func() bool {
		_, err := l.bucket.Get(testnats.Context(t), native.ContextSyncKey)
		return err == nil
	})
	l.heads.PauseSource(false)
	err := testwait.Receive(t, "the landing once the sync is stored", done)
	requireOwnersSync(t, l)
	return map[string]headKeyCondition{native.ContextSyncKeySubject: {}}, err
}

// unconfirmed is a registration of a context of sid(1) committed with no position, and the owner
// of partition 1 that meets it.
type unconfirmed struct {
	owner *store.Owner
	// src is the registration's sourced head, rec its record as the head-record adapter reads it in
	// epoch, revision its commit's revision of the head key, and subject the head key's subject.
	src      protocol.Source
	rec      protocol.ContextRecord
	epoch    uint64
	revision uint64
	subject  string
}

// unconfirmedRegistration acquires partition 1 with cfg on a storage connection of its own through
// member 0, and commits a registration of a context of sid(1) with no position.
func unconfirmedRegistration(t *testing.T, w *world, cfg store.Config) unconfirmed {
	t.Helper()
	heads := fanouttest.ContextHeads(t, w.ops)
	owner, _, _ := w.acquire(t, 0, cfg)
	c := heads.Context(sid(1), testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	src, revision := commitUnconfirmedRegistration(t, w, c, backfillTopic)
	adapter := store.NewHeadRecords(store.LeaderBucket{Client: w.ops.Leader(store.ContextRecordsStream)}, 1)
	rec, err := adapter.Record(testnats.Context(t), src, nil)
	if err != nil || rec == nil || !rec.IsRegistration() {
		t.Fatalf("adapt the unconfirmed registration's head: %+v, %v", rec, err)
	}
	subject, err := native.ContextHeadKeySubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("build the head key's subject: %v", err)
	}
	return unconfirmed{owner: owner, src: src, rec: *rec, epoch: adapter.Epoch(), revision: revision, subject: subject}
}

// newest is the sequence of the head key's newest message, read at its stream's leader.
func (u unconfirmed) newest(t *testing.T, w *world) uint64 {
	t.Helper()
	msg, err := w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, u.subject)
	if err != nil {
		t.Fatalf("read the head key at its leader: %v", err)
	}
	return msg.Sequence
}

// The owner's confirmation of a registration that it meets at its own record is the witness's
// first write: the one conditional write sets the birth pair and the witness to that record's
// position, the witness naming the registration's identity with its commit's revision, since the
// resolver's third row gives the own record's pair.
func TestAnUnconfirmedRegistrationsConfirmationCarriesTheWitness(t *testing.T) {
	w := startWorld(t)
	proxy := testnats.StartProxy(t, w.rig.Servers[0].URL())
	cfg := config(1, holderA)
	cfg.Pinned = w.rig.KeepPinned(t, proxy.URL())
	u := unconfirmedRegistration(t, w, cfg)
	confirmed, err := u.owner.ConfirmRegistration(testnats.Context(t), u.src, u.rec, u.epoch)
	if err != nil || confirmed == nil {
		t.Fatalf("the confirmation answered %+v, %v", confirmed, err)
	}
	stream, err := native.RegistrationStream(u.src.StreamID)
	if err != nil {
		t.Fatal(err)
	}
	pair := native.ContextRetirementPair{Seq: u.src.Seq, Stream: stream}
	commit := u.revision
	want := &listenerwire.CatchupHeadWitness{
		Identity:              listenerwire.CatchupHeadIdentity{Origin: u.rec.Head.Registration.Identity.Origin, Revision: &commit},
		ContextRetirementPair: pair,
	}
	msg, err := w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, u.subject)
	if err != nil {
		t.Fatalf("read the head key at its leader: %v", err)
	}
	stored, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
	if err != nil {
		t.Fatalf("decode the confirmed head %s: %v", msg.Data, err)
	}
	if msg.Sequence != u.revision+1 || stored.Registration.ContextRetirementPair == nil || *stored.Registration.ContextRetirementPair != pair {
		t.Fatalf("the head key holds %s at %d; want the confirmation at %d with the birth pair %+v", msg.Data, msg.Sequence, u.revision+1, pair)
	}
	if !reflect.DeepEqual(stored.Registration.Witness, want) {
		t.Fatalf("the confirmation's witness is %+v; want %+v, the birth pair under the registration's identity", stored.Registration.Witness, want)
	}
	if !reflect.DeepEqual(confirmed.Head.Registration.Witness, want) {
		t.Fatalf("the record the owner applies carries the witness %+v; want %+v", confirmed.Head.Registration.Witness, want)
	}
}

// A registration a reader confirmed with no witness gets, from the partition owner that resolves
// it to a pair by the resolver's third or fourth row, a witness record: the head key's value with
// the witness added, each null revision written as the revision it names and the revision it read
// as its expected_revision, and nothing else changed, written once, on the replica's pinned
// connection, conditional on the head key's revision the owner read. A head key that changes
// between the owner's read and its write refuses the record by that condition, and a record whose
// attempt's pinned connection ended, as a restore's writer hold ends it, goes on no later one.
func TestAConfirmedRegistrationGetsAWitnessRecordThatChangesNothingElse(t *testing.T) {
	t.Run("written once on the revision read", func(t *testing.T) {
		c := confirmedWithoutWitness(t)
		recorded := c.proxy.RecordPublishes(headKeys)
		attempt, key := c.read(t)
		if err := attempt.WriteWitness(testnats.Context(t), key, c.pair); err != nil {
			t.Fatalf("the witness record answered %v", err)
		}
		revision := key.Revision
		want := c.head.Head()
		want.Change.Identity.Revision = &revision
		registration := *want.Registration.Identity.Revision
		want.Registration.Witness = &listenerwire.CatchupHeadWitness{
			Identity:              listenerwire.CatchupHeadIdentity{Origin: want.Registration.Identity.Origin, Revision: &registration},
			ContextRetirementPair: c.pair,
		}
		want.ExpectedRevision = revision
		value, err := listenerwire.EncodeCatchup(want)
		if err != nil {
			t.Fatal(err)
		}
		msg := c.newest(t)
		if msg.Sequence <= revision || !bytes.Equal(msg.Data, value) {
			t.Fatalf("the head key holds %s at %d; want %s above %d", msg.Data, msg.Sequence, value, revision)
		}
		var publishes []string
		for _, publish := range recorded.Publishes() {
			header, err := natsgo.DecodeHeadersMsg(publish.Header)
			if err != nil {
				t.Fatalf("decode the header block of the publish on %s: %v", publish.Subject, err)
			}
			publishes = append(publishes, publish.Subject+" "+header.Get("Nats-Expected-Last-Subject-Sequence"))
		}
		if want := []string{c.subject + " " + strconv.FormatUint(revision, 10)}; !slices.Equal(publishes, want) {
			t.Fatalf("the pinned connection published %v under the head keys; want %v", publishes, want)
		}
	})
	t.Run("refused by its condition when the head key changes", func(t *testing.T) {
		c := confirmedWithoutWitness(t)
		attempt, key := c.read(t)
		c.head.Follow("notifications.team.beta")
		changed := c.newest(t)
		err := attempt.WriteWitness(testnats.Context(t), key, c.pair)
		if !errors.Is(err, store.ErrWitnessRefused) {
			t.Fatalf("the witness record over a changed head key answered %v; want store.ErrWitnessRefused", err)
		}
		if after := c.newest(t); after.Sequence != changed.Sequence || !bytes.Equal(after.Data, changed.Data) {
			t.Fatalf("the head key holds %s at %d; want the later follow %s at %d alone", after.Data, after.Sequence, changed.Data, changed.Sequence)
		}
	})
	t.Run("sent on no later connection once its attempt's ended", func(t *testing.T) {
		c := confirmedWithoutWitness(t)
		attempt, key := c.read(t)
		first := c.pinned.Client()
		c.proxy.Cut()
		c.proxy.Restore()
		testwait.Until(t, "the replica to dial the pinned connection's replacement", func() (bool, bool) {
			replaced := c.pinned.Client() != first && c.pinned.Client().Connected()
			return replaced, replaced
		})
		err := attempt.WriteWitness(testnats.Context(t), key, c.pair)
		if !errors.Is(err, bus.ErrConnectionEnded) {
			t.Fatalf("the witness record of an ended attempt answered %v; want bus.ErrConnectionEnded", err)
		}
		if after := c.newest(t); after.Sequence != key.Revision {
			t.Fatalf("the head key's newest message is at %d; want the revision %d the attempt read, unwritten", after.Sequence, key.Revision)
		}
	})
}

// witnessCase is a registration of a context of sid(1) that a reader committed and confirmed with
// no witness, followed by a follow, and the owner of partition 1 whose pinned connection runs
// through proxy.
type witnessCase struct {
	w      *world
	owner  *store.Owner
	proxy  *testnats.Proxy
	pinned *store.PinnedClient
	head   *fanouttest.HeadContext
	// subject is the head key's subject, and pair the registration's own record's pair, as the
	// resolver's third row gives it.
	subject string
	pair    native.ContextRetirementPair
}

func confirmedWithoutWitness(t *testing.T) witnessCase {
	t.Helper()
	w := startWorld(t)
	return confirmedWithoutWitnessOn(t, w, testnats.StartProxy(t, w.rig.Servers[0].URL()))
}

// confirmedWithoutWitnessOn is a witnessCase on w, whose owner's pinned connection runs through
// proxy.
func confirmedWithoutWitnessOn(t *testing.T, w *world, proxy *testnats.Proxy) witnessCase {
	t.Helper()
	cfg := config(1, holderA)
	cfg.Pinned = w.rig.KeepPinned(t, proxy.URL())
	owner, _, _ := w.acquire(t, 0, cfg)
	head := fanouttest.ContextHeads(t, w.ops).Context(sid(1), testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	cut := head.Register(backfillTopic)
	head.Follow("notifications.team.gamma")
	subject, err := native.ContextHeadKeySubject(head.SID, head.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	registered := head.Head().Registration
	if registered.ContextRetirementPair == nil || registered.Witness != nil || head.Head().Change.Identity.Revision != nil {
		t.Fatalf("the fixture's head is not a confirmed registration with no witness under a follow's own record: %+v", head.Head())
	}
	return witnessCase{w: w, owner: owner, proxy: proxy, pinned: cfg.Pinned, head: head, subject: subject,
		pair: native.ContextRetirementPair{Seq: cut, Stream: registered.Stream}}
}

// read starts an attempt of the owner's and reads the head key on it.
func (c witnessCase) read(t *testing.T) (*store.HeadAttempt, store.HeadKey) {
	t.Helper()
	attempt, err := c.owner.HeadAttempt()
	if err != nil {
		t.Fatalf("start an attempt on the head key: %v", err)
	}
	key, err := attempt.ReadHead(testnats.Context(t), c.head.SID, c.head.Ctx)
	if err != nil || key.Head == nil || key.Revision != c.newest(t).Sequence {
		t.Fatalf("the attempt read %+v, %v; want the head key's newest value", key, err)
	}
	return attempt, key
}

// newest is the head key's newest message, read at its stream's leader.
func (c witnessCase) newest(t *testing.T) bus.SubjectMessage {
	t.Helper()
	msg, err := c.w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, c.subject)
	if err != nil {
		t.Fatalf("read the head key at its leader: %v", err)
	}
	return msg
}
