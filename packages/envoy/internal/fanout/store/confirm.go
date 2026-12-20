package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/softlimit"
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
// of src.StreamID, and, since it rewrites the registration's commit record, rec.Revision as the
// revision of the registration's identity and its change's where the head names none, every other
// member kept, lost included, written on the head key of envoy_context_records conditional on
// rec.Revision, the registration's revision, with no Nats-Msg-Id, no landing check and no sync
// (bus.Client.PublishIfLastSubjectSequence). Admission takes it as a settling write on the
// reservation that catch-up made when it admitted the registration, which already holds the bytes
// of the head the bucket's source stores in ENVOY_NOTIFICATIONS: no reading, no further charge, and
// no refusal at the soft limit.
//
// Before it writes, the owner reads the head key at the bucket stream's leader, and over a head that
// carries a loss mark it writes nothing and applies nothing (lost). A refusal on that revision means
// a later write came first; an unanswered write may have landed or not. Either is decided by the
// head key, read again (settle). A head key still at rec.Revision after an unanswered write is
// written again, on that revision only; the owner never confirms on a newer revision. A stopped
// owner writes nothing and answers its stop; one whose replica's clock skew holds its writes
// (ClockSkew.Held) writes nothing and answers the hold, so the source waits to be confirmed again.
func (o *Owner) ConfirmRegistration(ctx context.Context, src protocol.Source, rec protocol.ContextRecord, epoch uint64) (*protocol.ContextRecord, error) {
	if o.cfg.Partition == RouterSlot {
		return nil, errors.New("store: the router confirms no registration")
	}
	if !rec.IsRegistration() || rec.Head.Registration.Seq != nil {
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
	own.Registration.Seq, own.Registration.Stream = &src.Seq, stream
	if own.Registration.Identity.Revision == nil {
		commit := rec.Revision
		own.Registration.Identity.Revision = &commit
		if own.Change.ID == own.Registration.ID && own.Change.Identity.Revision == nil {
			own.Change.Identity.Revision = &commit
		}
	}
	value, err := listenerwire.EncodeCatchup(own)
	if err != nil {
		return nil, err
	}
	atOwn := rec
	atOwn.Head = &own
	msg, err := o.h.client.LastBySubject(ctx, ContextRecordsStream, subject)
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
		admitted, err := o.cfg.Notifications.Admit(softlimit.Settling, "", softlimit.StoredSize(src.Subject, src.Header, value))
		if err != nil {
			return nil, fmt.Errorf("store: admit the confirmation on %s: %w", subject, err)
		}
		attempt, cancel := context.WithTimeout(ctx, o.h.js.Options().DefaultTimeout)
		_, err = o.h.client.PublishIfLastSubjectSequence(attempt, ContextRecordsStream, bus.SubjectWrite{Subject: subject, Data: value}, "", rec.Revision)
		cancel()
		answer(admitted, err)
		switch {
		case err == nil:
			return &atOwn, nil
		case !errors.Is(err, bus.ErrWrongLastSequence) && !errors.Is(err, bus.ErrUnacknowledged):
			return nil, fmt.Errorf("store: confirm the registration on %s at revision %d: %w", subject, rec.Revision, err)
		}
		settled, again, err := o.settle(ctx, subject, rec, atOwn, epoch)
		if !again {
			return settled, err
		}
	}
	return nil, fmt.Errorf("%w: the confirmation on %s at revision %d had no answer after %d attempts", ErrUnconfirmed, subject, rec.Revision, maxAttempts)
}

// settle decides rec's registration from its head key on subject, read at the bucket stream's leader
// after a confirmation that was refused or had no answer, and answers the record the owner applies,
// or nil where it applies nothing, or again where the head key is still at rec.Revision. atOwn is
// rec at its own sourced record's position, the position its confirmation holds.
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
func (o *Owner) settle(ctx context.Context, subject string, rec, atOwn protocol.ContextRecord, epoch uint64) (*protocol.ContextRecord, bool, error) {
	id := rec.Head.Registration.ID
	superseded := func(over string) (*protocol.ContextRecord, bool, error) {
		o.log.Info("a later write replaced an unconfirmed registration; the owner applies it once at its own sourced record's position",
			"partition", o.cfg.Partition, "subject", subject, "registration", id, "head_registration", over, "seq", *atOwn.Head.Registration.Seq)
		return &atOwn, false, nil
	}
	ended := func() (*protocol.ContextRecord, bool, error) {
		if rec.Epoch != epoch {
			return nil, false, fmt.Errorf("%w: %s holds no value, and the registration's head is of epoch %d, before the current %d", ErrUnconfirmed, subject, rec.Epoch, epoch)
		}
		return superseded("")
	}
	msg, err := o.h.client.LastBySubject(ctx, ContextRecordsStream, subject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return ended()
	case err != nil:
		return nil, false, fmt.Errorf("store: read %s at its leader after a confirmation: %w", subject, err)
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
	case head.Registration.ID == id && head.Registration.Seq != nil:
		stored := *rec.Head
		stored.Registration.Seq, stored.Registration.Stream = head.Registration.Seq, head.Registration.Stream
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
