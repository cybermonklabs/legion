package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrUnconfirmed is wrapped by ConfirmRegistration's error where the head key settles no position
// of the registration yet: the caller holds the source and confirms again later, on the same
// revision.
var ErrUnconfirmed = errors.New("store: the head key settles no position of the registration")

// ConfirmRegistration confirms rec, the record of src, a registration's sourced head whose
// registration_seq is null, before the owner applies it, and answers the record the owner applies:
// rec with the registration's position in its head's registration_seq and registration_stream, or
// nil where the owner applies nothing of the registration. epoch is the current epoch of the
// bucket's source the owner's head-record adapter knows (HeadRecords.Epoch).
//
// The confirmation is the same head with src's own position, src.Seq and native.RegistrationStream
// of src.StreamID, as both its birth pair and its witness, since the resolver's third row gives the
// own record's pair, and, since it rewrites the registration's commit record, rec.Revision as the
// revision of the registration's identity and its change's where the head names none, and as the
// head's expected_revision, the revision its write expects, which catch-up's scan compares with
// the head before it; every other member kept, lost included, written on the head key of
// envoy_context_records conditional on rec.Revision, the registration's revision, with no
// Nats-Msg-Id, no landing check and no sync
// (bus.Client.PublishIfLastSubjectSequence). A write the stream refuses for any other cause, the
// bucket's stream full among them, is its error: the caller holds the source and confirms it again
// on the same revision, so the confirmation is stored before the registration applies.
//
// Before it writes, the owner reads the head key at the bucket stream's leader, and over a head that
// carries a loss mark it writes nothing and applies nothing (lost). A refusal on that revision means
// a later write came first; an unanswered write may have landed or not. Either is decided by the
// head key, read again (settle). A head key still at rec.Revision after an unanswered write is
// written again, on that revision only; the owner never confirms on a newer revision. A stopped
// owner writes nothing and answers its stop; one whose replica's clock skew holds its writes
// (ClockSkew.Held) writes nothing and answers the hold, so the source waits to be confirmed again.
//
// One call makes its every read and write, each write again among them, on the replica's pinned
// client as it stands at the call's start (Config.Pinned), and none on a later client, which could
// reach a store restored since the call read it. A call whose connection ends answers
// bus.ErrConnectionEnded, beside bus.ErrUnacknowledged where its write had no answer, and the
// caller holds the source and confirms it again, on the client standing then. An owner whose
// configuration names no pinned connection confirms nothing and answers why.
func (o *Owner) ConfirmRegistration(ctx context.Context, src protocol.Source, rec protocol.ContextRecord, epoch uint64) (*protocol.ContextRecord, error) {
	if o.cfg.Partition == listenerwire.RouterSlot {
		return nil, errors.New("store: the router confirms no registration")
	}
	if !rec.IsRegistration() || rec.Head.Registration.ContextRetirementPair != nil {
		return nil, fmt.Errorf("store: the head at %d of %s is no unconfirmed registration", src.Seq, src.Subject)
	}
	cls := protocol.Classify(src.Subject)
	subject, err := native.ContextHeadKeySubject(cls.Session, cls.Context)
	if err != nil {
		return nil, err
	}
	stream, err := native.RegistrationStream(src.StreamID)
	if err != nil {
		return nil, fmt.Errorf("store: the registration_stream of the head at %d of %s: %w", src.Seq, src.Subject, err)
	}
	own := *rec.Head
	own.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: src.Seq, Stream: stream}
	if own.Registration.Identity.Revision == nil {
		commit := rec.Revision
		own.Registration.Identity.Revision = &commit
		if own.Change.ID == own.Registration.ID && own.Change.Identity.Revision == nil {
			own.Change.Identity.Revision = &commit
		}
	}
	own.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: own.Registration.Identity, ContextRetirementPair: *own.Registration.ContextRetirementPair}
	own.ExpectedRevision = rec.Revision
	value, err := listenerwire.EncodeCatchup(own)
	if err != nil {
		return nil, err
	}
	atOwn := rec
	atOwn.Head = &own
	h, err := o.pinned()
	if err != nil {
		return nil, err
	}
	msg, err := h.client.LastBySubject(ctx, ContextRecordsStream, subject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return nil, fmt.Errorf("store: read %s at its leader before a confirmation: %w", subject, err)
	case o.lost(msg, subject, rec.Head.Registration.ID):
		return nil, nil
	}
	for range maxAttempts {
		if err := o.cfg.ClockSkew.Held(); err != nil {
			return nil, err
		}
		if err := o.Err(); err != nil {
			return nil, err
		}
		if err := o.h.mayServe(ctx); err != nil {
			return nil, err
		}
		attempt, cancel := context.WithTimeout(ctx, o.h.js.Options().DefaultTimeout)
		_, err = h.client.PublishIfLastSubjectSequence(attempt, ContextRecordsStream, bus.SubjectWrite{Subject: subject, Data: value}, "", rec.Revision)
		cancel()
		switch {
		case err == nil:
			return &atOwn, nil
		case !errors.Is(err, bus.ErrWrongLastSequence) && !errors.Is(err, bus.ErrUnacknowledged):
			return nil, fmt.Errorf("store: confirm the registration on %s at revision %d: %w", subject, rec.Revision, err)
		}
		written := err
		settled, again, err := o.settle(ctx, h, subject, rec, atOwn, epoch)
		switch {
		case again:
		case err != nil && errors.Is(written, bus.ErrUnacknowledged):
			return nil, fmt.Errorf("%w, after the confirmation's write: %w", err, written)
		default:
			return settled, err
		}
	}
	return nil, fmt.Errorf("%w: the confirmation on %s at revision %d had no answer after %d attempts", ErrUnconfirmed, subject, rec.Revision, maxAttempts)
}

// pinned are the handles every read and write of one confirmation goes through: the replica's
// pinned client as it stands now (Config.Pinned). An owner's storage connection never stands in for
// it, since nats.go reconnects that connection in place.
func (o *Owner) pinned() (handles, error) {
	if o.cfg.Pinned == nil {
		return handles{}, errors.New("store: the owner's configuration names no pinned connection to confirm a registration on")
	}
	client := o.cfg.Pinned.Client()
	if client == nil {
		return handles{}, errors.New("store: the replica has dialled no pinned connection yet")
	}
	return handles{client: client, api: bus.JetStreamAPI{Requests: client.APIRequester(), Unreadable: o.cfg.Unreadable}}, nil
}

// ErrWitnessRefused is wrapped by HeadAttempt.WriteWitness's error where the head key no longer
// holds the revision the attempt read: a later write came first, so the owner reads the head key
// again and resolves its registration again.
var ErrWitnessRefused = errors.New("store: the head key moved past the revision a witness record is conditional on")

// HeadAttempt is one attempt of a partition owner's on a context's head key: its every read and
// write goes through the replica's pinned client as it stood at the attempt's start
// (Config.Pinned), and none through a later client, which could reach a store restored since the
// attempt read the key. A call whose connection ended answers bus.ErrConnectionEnded.
type HeadAttempt struct {
	o *Owner
	h handles
}

// HeadAttempt starts an attempt on the client the replica's pinned connection holds now. An owner
// whose configuration names no pinned connection, and the router, start none and answer why.
func (o *Owner) HeadAttempt() (*HeadAttempt, error) {
	if o.cfg.Partition == listenerwire.RouterSlot {
		return nil, errors.New("store: the router writes no head key")
	}
	h, err := o.pinned()
	if err != nil {
		return nil, err
	}
	return &HeadAttempt{o: o, h: h}, nil
}

// HeadKey is one head key of envoy_context_records as a read at the bucket stream's leader found
// it: its context, the key's revision, and its head, nil where the key holds a creation record, a
// delete or purge marker, or nothing, whose revision is then the marker's or 0.
type HeadKey struct {
	Session, Context string
	Revision         uint64
	Head             *listenerwire.CatchupContextHead
}

// ReadHead reads sid's context cid's head key at the bucket stream's leader, by the guard's reader
// rule (readLast), so a key the leader lists and cannot read is ErrKeyUnavailable. A head the codec
// refuses wraps ErrHeadRefused.
func (a *HeadAttempt) ReadHead(ctx context.Context, sid, cid string) (HeadKey, error) {
	subject, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return HeadKey{}, err
	}
	key := HeadKey{Session: sid, Context: cid}
	msg, found, err := readLast(ctx, a.h, a.o.log, ContextRecordsStream, subject, strings.TrimPrefix(subject, "$KV."+native.ContextRecordsBucket+"."))
	switch {
	case err != nil:
		return HeadKey{}, fmt.Errorf("store: read %s at its leader: %w", subject, err)
	case !found:
		return key, nil
	}
	key.Revision = msg.Sequence
	if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
		return key, nil
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](msg.Data); err == nil {
		return key, nil
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
	if err != nil {
		return HeadKey{}, fmt.Errorf("%w: %s at revision %d: %w", ErrHeadRefused, subject, msg.Sequence, err)
	}
	key.Head = &head
	return key, nil
}

// WriteWitness writes the witness record of key, a confirmed registration's head this attempt read,
// whose resolution by the resolver's third or fourth row gave pair: key's head with the witness of
// its registration's identity at pair, each null revision written as the revision it names
// (contextstate.NameRevisions) and key.Revision as its expected_revision, and nothing else
// changed, conditional on key.Revision. It refuses a head that carries lost or holds no birth pair,
// whose confirmation writes the witness. A refusal of the condition wraps ErrWitnessRefused; an
// unanswered write is decided by the head key read again on the same client: still at key.Revision,
// it is written again, holding this record it is done, and moved past it otherwise wraps
// ErrWitnessRefused. A stopped owner writes nothing and answers its stop, and one whose replica's
// clock skew holds its writes answers the hold.
func (a *HeadAttempt) WriteWitness(ctx context.Context, key HeadKey, pair native.ContextRetirementPair) error {
	if key.Head == nil || key.Head.Lost != "" || key.Head.Registration.ContextRetirementPair == nil {
		return fmt.Errorf("store: the head key of %s/%s at revision %d holds no confirmed registration a witness record may name", key.Session, key.Context, key.Revision)
	}
	subject, err := native.ContextHeadKeySubject(key.Session, key.Context)
	if err != nil {
		return err
	}
	record := *key.Head
	contextstate.NameRevisions(&record, key.Revision)
	record.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: record.Registration.Identity, ContextRetirementPair: pair}
	record.ExpectedRevision = key.Revision
	value, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		return err
	}
	for range maxAttempts {
		if err := a.o.cfg.ClockSkew.Held(); err != nil {
			return err
		}
		if err := a.o.Err(); err != nil {
			return err
		}
		if err := a.o.h.mayServe(ctx); err != nil {
			return err
		}
		attempt, cancel := context.WithTimeout(ctx, a.o.h.js.Options().DefaultTimeout)
		_, err := a.h.client.PublishIfLastSubjectSequence(attempt, ContextRecordsStream, bus.SubjectWrite{Subject: subject, Data: value}, "", key.Revision)
		cancel()
		switch {
		case err == nil:
			return nil
		case errors.Is(err, bus.ErrWrongLastSequence):
			return fmt.Errorf("%w: %s at revision %d: %w", ErrWitnessRefused, subject, key.Revision, err)
		case !errors.Is(err, bus.ErrUnacknowledged):
			return fmt.Errorf("store: write the witness record on %s at revision %d: %w", subject, key.Revision, err)
		}
		written := err
		msg, found, err := readLast(ctx, a.h, a.o.log, ContextRecordsStream, subject, strings.TrimPrefix(subject, "$KV."+native.ContextRecordsBucket+"."))
		switch {
		case err != nil:
			return fmt.Errorf("store: read %s at its leader after the witness record's write: %w, after: %w", subject, err, written)
		case found && msg.Sequence == key.Revision:
		case found && msg.Sequence > key.Revision && bytes.Equal(msg.Data, value):
			return nil
		default:
			return fmt.Errorf("%w: %s moved past revision %d after an unanswered write", ErrWitnessRefused, subject, key.Revision)
		}
	}
	return fmt.Errorf("%w: the witness record on %s at revision %d had no answer after %d attempts", ErrUndecided, subject, key.Revision, maxAttempts)
}

// settle decides rec's registration from its head key on subject, read through h at the bucket
// stream's leader by the guard's reader rule (readLast) after a confirmation that was refused or
// had no answer, and answers the record the owner applies, or nil where it applies nothing, or
// again where the head key is still at rec.Revision. atOwn is rec at its own sourced record's
// position, the position its confirmation holds. A head key the leader lists and cannot read
// decides nothing (ErrKeyUnavailable).
//
//   - A head that carries a loss mark, of whatever registration, with or without a position and at
//     whatever revision: nothing (lost).
//   - A head of the same registration with its position: rec at that stored position.
//   - A head of another registration, or a collection record: every writer confirms a registration
//     before it writes over it, so the registration took effect, and the owner applies it once, at
//     atOwn's position; later records then take effect in their own order.
//   - No value, where the key's normal end removed it in the source's epoch: as another
//     registration. A key a restore of the bucket lost since that epoch stays unsettled.
//   - Anything else, a head of the same registration with no position among it, wraps
//     ErrUnconfirmed: the owner never confirms on a newer revision.
func (o *Owner) settle(ctx context.Context, h handles, subject string, rec, atOwn protocol.ContextRecord, epoch uint64) (*protocol.ContextRecord, bool, error) {
	id := rec.Head.Registration.ID
	superseded := func(over string) (*protocol.ContextRecord, bool, error) {
		o.log.Info("a later write replaced an unconfirmed registration; the owner applies it once at its own sourced record's position",
			"partition", o.cfg.Partition, "subject", subject, "registration", id, "head_registration", over, "seq", atOwn.Head.Registration.Seq)
		return &atOwn, false, nil
	}
	ended := func() (*protocol.ContextRecord, bool, error) {
		if rec.Epoch != epoch {
			return nil, false, fmt.Errorf("%w: %s holds no value, and the registration's head is of epoch %d, before the current %d", ErrUnconfirmed, subject, rec.Epoch, epoch)
		}
		return superseded("")
	}
	msg, found, err := readLast(ctx, h, o.log, ContextRecordsStream, subject, strings.TrimPrefix(subject, "$KV."+native.ContextRecordsBucket+"."))
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("store: read %s at its leader after a confirmation: %w", subject, err)
	case !found:
		return ended()
	case o.lost(msg, subject, id):
		return nil, false, nil
	case msg.Sequence == rec.Revision:
		return nil, true, nil
	case msg.Sequence < rec.Revision:
		return nil, false, fmt.Errorf("%w: %s is at revision %d, before the registration's %d", ErrUnconfirmed, subject, msg.Sequence, rec.Revision)
	case nats.Header(msg.Header).Get(kvOperationHeader) != "":
		return ended()
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](msg.Data); err == nil {
		return ended()
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("%w: %s holds a value the head codec refuses: %w", ErrUnconfirmed, subject, err)
	case head.Registration.ID == id && head.Registration.ContextRetirementPair != nil:
		stored := *rec.Head
		stored.Registration.ContextRetirementPair, stored.Registration.Witness = head.Registration.ContextRetirementPair, head.Registration.Witness
		rec.Head = &stored
		return &rec, false, nil
	case head.Registration.ID != id || head.Collect != nil:
		return superseded(head.Registration.ID)
	}
	return nil, false, fmt.Errorf("%w: %s moved past revision %d without the position of registration %s", ErrUnconfirmed, subject, rec.Revision, id)
}

// lost reports whether msg, the head key's newest message, is a head that carries a loss mark, and
// logs it where it is: the context is lost under the rule in force, so the owner confirms nothing
// over it and applies nothing of the registration id, and the mark's own sourced record applies the
// loss. The owner reads the mark from the head itself, before its write and after a refusal,
// whatever the head's revision: a restore of the bucket reuses revisions, so a write conditional on
// the registration's revision can land over a mark the restore wrote at that revision, and a
// refusal does not say what came first.
func (o *Owner) lost(msg bus.SubjectMessage, subject, id string) bool {
	if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
		return false
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
	if err != nil || head.Lost == "" {
		return false
	}
	o.log.Info("the head key carries a loss mark; the owner confirms nothing and applies nothing of the registration",
		"partition", o.cfg.Partition, "subject", subject, "registration", id, "head_registration", head.Registration.ID, "lost", head.Lost)
	return true
}

// pinnedRedialWait is how long a replica waits after a dial of its pinned connection that failed
// before it dials again.
const pinnedRedialWait = time.Second

// PinnedClient is a replica's pinned connection, which each of its owners shares (Config.Pinned):
// a client dialled with bus.WithoutReconnect, on which each registration's confirmation makes its
// every read and write, on the client standing at its start (Owner.ConfirmRegistration). A
// confirmation so never goes on over a later connection, which could reach a store restored since
// it read the head key: one whose connection ends answers bus.ErrConnectionEnded. The replica dials
// the replacement only once the client's connection has ended, once for each drop, and dials again
// each pinnedRedialWait while a dial fails, whatever it failed on: a writer hold refuses the
// credential until its release.
type PinnedClient struct {
	stop context.CancelFunc
	done chan struct{}

	mu      sync.Mutex
	client  *bus.Client
	changed chan struct{}
}

// KeepPinnedClient dials the replica's pinned client (DialPinned of name, urls, seed, logger and
// options) in the background, and the replacement of each whose connection ends, until ctx ends or
// Close; either closes the client it holds. Each dial that fails is logged to logger.
func KeepPinnedClient(ctx context.Context, name string, urls []string, seed string, logger *slog.Logger, options ...bus.ConnectOption) *PinnedClient {
	ctx, stop := context.WithCancel(ctx)
	p := &PinnedClient{stop: stop, done: make(chan struct{}), changed: make(chan struct{})}
	go p.keep(ctx, func() (*bus.Client, error) { return DialPinned(name, urls, seed, logger, options...) }, logger)
	return p
}

// Client is the replica's pinned client as it stands now: nil before its first dial, and from the
// end of its connection until the replacement is dialled, a client whose every call answers
// bus.ErrConnectionEnded.
func (p *PinnedClient) Client() *bus.Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.client
}

// Changed closes when the pinned client is replaced; a new call observes the next replacement.
func (p *PinnedClient) Changed() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.changed == nil {
		p.changed = make(chan struct{})
	}
	return p.changed
}

// Close stops the replica's dials and closes the client it holds, and returns once a dial under
// way has ended.
func (p *PinnedClient) Close() {
	p.stop()
	<-p.done
}

// keep dials the pinned client, and the replacement of each whose connection ends, until ctx ends.
func (p *PinnedClient) keep(ctx context.Context, dial func() (*bus.Client, error), log *slog.Logger) {
	defer close(p.done)
	for ctx.Err() == nil {
		client, err := dial()
		if err != nil {
			log.Warn("the replica could not dial its pinned connection; it dials again", "wait", pinnedRedialWait.String(), "error", err)
			wait := time.NewTimer(pinnedRedialWait)
			select {
			case <-wait.C:
			case <-ctx.Done():
				wait.Stop()
			}
			continue
		}
		p.mu.Lock()
		p.client = client
		if p.changed != nil {
			close(p.changed)
		}
		p.changed = make(chan struct{})
		p.mu.Unlock()
		awaitEnd(ctx, client)
		client.Close()
	}
}

// awaitEnd returns once client's connection has ended, or ctx ends.
func awaitEnd(ctx context.Context, client *bus.Client) {
	for {
		changed := client.ConnectionChanged()
		if !client.Connected() {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}
