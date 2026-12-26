package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The head-record adapter: it fills the protocol core's one context value (protocol.ContextRecord)
// from the heads of envoy_context_records that the bucket's source stores in ENVOY_NOTIFICATIONS,
// on notifications.envoy.context.<sid>.<ctx>, and from the context's records in the bucket.
//
// A message on a head subject is a record only when its Nats-Stream-Source header names the
// bucket's stream through an epoch's durable envoy_context_heads_<epoch>, which the server refuses
// on every publish that is not a source's, so no publisher can forge one. The header is read with
// INFRA-8632's contextstate.ReadSourceOrigin, under the external API prefix of ENVOY_NOTIFICATIONS'
// source of the bucket (ContextBucket.SourcePrefix): a head the source stored from the bucket's
// own account, and one it stored across accounts through that prefix, whose first field carries
// the prefix's hash; one under another prefix's hash is no record. A head key's delete marker and a
// purge marker (KV-Operation DEL or PURGE) reach the head subject the same way, and neither is a
// record. A head is decoded with the catch-up wire's codec, a creation record being no head; the
// context's scope, read_only and projects come from its authority parts, whose concatenation
// hashes to ctx, and each topic's text from its digest's key, each read at the bucket stream's
// leader. A head that the context takes copies by, a registered one that carries no loss mark,
// waits for each of those reads: one the bucket cannot yet answer holds its source for a read, as
// every held read does.

// ContextHeadsConsumerPrefix is the name of each epoch's durable consumer of the bucket's stream,
// envoy_context_heads_<epoch>, through which ENVOY_NOTIFICATIONS sources the head keys: a sourced
// head's Nats-Stream-Source names the consumer by the server's hash of its name
// (contextstate.SourceHash), the first epoch is 1, and each restore of either stream starts the
// next.
const ContextHeadsConsumerPrefix = contextstate.HeadSourceConsumerPrefix

// ContextRecordsStream is envoy_context_records' stream, which a sourced head's Nats-Stream-Source
// names.
const ContextRecordsStream = "KV_" + native.ContextRecordsBucket

// streamSourceHeader is the header a source puts on every message it stores, which the server
// refuses on any other publish (nats-server v2.15.1, server/stream.go, JSStreamSource).
const streamSourceHeader = "Nats-Stream-Source"

// ErrHeadRefused is wrapped by the error of a sourced head whose value the catch-up codec refuses:
// the core applies nothing of it, and a later read of the same bytes refuses it again.
var ErrHeadRefused = errors.New("store: a sourced head the head codec refuses")

// ErrKeyUnavailable is wrapped by the error of a read of a key whose stream's per-subject index
// (STREAM.INFO with the key's subject as its filter) counts a message, while the key's read at the
// stream's leader and one read again both answer no message: the stream holds the key and does not
// hand it over. The step that needs the key stops and is taken again later; nothing is decided on
// the key being absent.
var ErrKeyUnavailable = errors.New("store: a key the stream's index lists reads as no message")

// ContextBucket reads the values of envoy_context_records, and the prefix and the epoch its heads
// are read under.
type ContextBucket interface {
	// Value is key's value and true, or false where the bucket holds none at revision, the
	// revision of the head the read is for: a delete or purge marker, or no message that the
	// bucket's stream shows is absent there. An error decides nothing about the key.
	Value(ctx context.Context, key string, revision uint64) ([]byte, bool, error)
	// SourcePrefix is the external API prefix of ENVOY_NOTIFICATIONS' source of the bucket's
	// stream, "" for a source in the bucket's own account. An error decides nothing about it.
	SourcePrefix(ctx context.Context) (string, error)
	// SourceEpoch is the epoch of the bucket's source by catch-up's rule (ReadContextEpoch): the
	// newest whose consumer ENVOY_NOTIFICATIONS' source of the bucket names. An error decides
	// nothing about it.
	SourceEpoch(ctx context.Context) (uint64, error)
}

// LeaderBucket is the ContextBucket that reads each value at the bucket stream's leader, by a
// stream message get of the key's subject (bus.Client.LastBySubject) and, after a "no message"
// answer, the expect-empty guard's reads (bus.ReadSubjectMessage), and the source's prefix from
// ENVOY_NOTIFICATIONS' information at its leader (bus.Client.StreamStatus).
type LeaderBucket struct {
	Client *bus.Client
	// Log takes the alert of a key the bucket's stream lists and does not hand over
	// (ErrKeyUnavailable); nil is slog.Default.
	Log *slog.Logger
	// Unreadable counts each such key, as store.Config.Unreadable does; nil counts nothing.
	Unreadable *metrics.Counter
}

// Value reads key's newest message at ContextRecordsStream's leader: a delete or purge marker
// (KV-Operation DEL or PURGE) is the key absent. A "no message" answer is no proof of absence: a
// deposed leader's older store or a failed load gives it too. So after one, the guard's reads
// decide (bus.ReadSubjectMessage): the stream's information with the key's subject as its filter,
// and where it counts a message of the key the subject's newest message, each read again where
// that message is not found. A marker there is the key absent, with no alert, and a record the
// leader lists and cannot read is ErrKeyUnavailable, logged as an error. Where the information
// that decided counts no message of the key, the key is absent only where its last sequence, which
// a stale server gives only older, reaches revision; otherwise the read is an error, and the head
// waits for a read that decides it.
func (b LeaderBucket) Value(ctx context.Context, key string, revision uint64) ([]byte, bool, error) {
	subject := "$KV." + native.ContextRecordsBucket + "." + key
	msg, err := b.Client.LastBySubject(ctx, ContextRecordsStream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		api := bus.JetStreamAPI{Requests: b.Client.Connection(), Unreadable: b.Unreadable}
		read, readErr := readGuarded(ctx, api, ContextRecordsStream, subject)
		switch {
		case errors.Is(readErr, bus.ErrUnreadableSubject):
			err = fmt.Errorf("%w: %s's index lists %s, for the head at revision %d, and its reads answered no message: %w", ErrKeyUnavailable, ContextRecordsStream, key, revision, readErr)
			cmp.Or(b.Log, slog.Default()).Error("a key of envoy_context_records that its stream lists answered no message twice; the head that needs it waits for a read that answers it",
				"stream", ContextRecordsStream, "key", key, "revision", revision, "error", err)
			return nil, false, err
		case readErr != nil:
			return nil, false, readErr
		case !read.Read.Listed && read.LastSeq >= revision:
			return nil, false, nil
		case !read.Read.Listed:
			return nil, false, fmt.Errorf("store: %s answered no message for %s, and its information, at %d below the head's revision %d, does not show the key absent", ContextRecordsStream, key, read.LastSeq, revision)
		}
		msg, err = read.Message, nil
	}
	switch {
	case err != nil:
		return nil, false, err
	case nats.Header(msg.Header).Get(kvOperationHeader) != "":
		return nil, false, nil
	}
	return msg.Data, true, nil
}

// SourcePrefix reads the API prefix of ENVOY_NOTIFICATIONS' source of ContextRecordsStream at the
// stream's leader: "" where the source names none, or where the stream holds no such source.
func (b LeaderBucket) SourcePrefix(ctx context.Context) (string, error) {
	status, err := b.Client.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return "", fmt.Errorf("store: read the source of %s: %w", bus.Stream, err)
	}
	for _, source := range status.Sources {
		if source.Name == ContextRecordsStream {
			return source.APIPrefix, nil
		}
	}
	return "", nil
}

// SourceEpoch reads the epoch of ENVOY_NOTIFICATIONS' source of ContextRecordsStream by catch-up's
// rule (ReadContextEpoch).
func (b LeaderBucket) SourceEpoch(ctx context.Context) (uint64, error) {
	return ReadContextEpoch(ctx, b.Client)
}

// HeadRecords is the head-record adapter of an owner of the bucket's source epoch, every epoch
// before it, and each later epoch catch-up's rule gives once a head names it (sourced).
type HeadRecords struct {
	bucket ContextBucket

	mu sync.Mutex
	// epoch is the current epoch, and epochs each epoch up to it, by the server's hash of its
	// consumer's name.
	epoch  uint64
	epochs map[string]uint64
	// prefix is the source's API prefix as last read (ContextBucket.SourcePrefix), and read whether
	// it was read.
	prefix   string
	read     bool
	base     resolutionBase
	baseRead bool
}

// NewHeadRecords is the adapter reading from bucket, of the bucket's source in epoch epoch, 1 for a
// bucket never restored and 0 taken as 1.
func NewHeadRecords(bucket ContextBucket, epoch uint64) *HeadRecords {
	epoch = max(epoch, 1)
	h := &HeadRecords{bucket: bucket, epoch: epoch, epochs: make(map[string]uint64, epoch)}
	for n := uint64(1); n <= epoch; n++ {
		h.epochs[contextstate.SourceHash(ContextHeadsConsumer(n))] = n
	}
	return h
}

// Epoch is the current epoch of the bucket's source the adapter knows.
func (h *HeadRecords) Epoch() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.epoch
}

// ReadContextEpoch is the epoch of the bucket's source an owner reads heads under: the newest whose
<<<<<<< ours
// consumer ENVOY_NOTIFICATIONS's source of the bucket names, by catch-up's rule
// (contextstate.HeadEpochOf), from the bucket's recovery records and ENVOY_NOTIFICATIONS' sources,
// each read at its stream's leader, both reads sent together. An owner reads it at its activation
// and at each recovery in place, since the restore it recovers from may have attached the next
// epoch's consumer, and its head-record adapter reads it again for a head whose source's consumer
// names no epoch the adapter knows, since a restore may attach the next epoch's consumer after the
// owner read it (HeadRecords).
=======
// consumer ENVOY_NOTIFICATIONS's source of the bucket names (ReadHeadEpochs). An owner reads it at
// its activation and at each recovery in place, since the restore it recovers from may have
// attached the next epoch's consumer.
>>>>>>> theirs
func ReadContextEpoch(ctx context.Context, client *bus.Client) (uint64, error) {
	epochs, err := ReadHeadEpochs(ctx, client)
	return epochs.Last, err
}

// ReadHeadEpochs is the epochs of the bucket's source whose records count, by catch-up's rule
// (contextstate.HeadEpochOf), from the bucket's recovery records and ENVOY_NOTIFICATIONS' sources,
// each read at its stream's leader, both reads sent together.
func ReadHeadEpochs(ctx context.Context, client *bus.Client) (contextstate.HeadEpochs, error) {
	var bucket, notifications bus.StreamStatus
	var bucketErr, notificationsErr error
	var reads sync.WaitGroup
	reads.Go(func() { bucket, bucketErr = client.StreamStatus(ctx, ContextRecordsStream, "") })
	reads.Go(func() { notifications, notificationsErr = client.StreamStatus(ctx, bus.Stream, "") })
	reads.Wait()
	if bucketErr != nil {
		return contextstate.HeadEpochs{}, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, bucketErr)
	}
	if notificationsErr != nil {
		return contextstate.HeadEpochs{}, fmt.Errorf("store: read the source of %s: %w", bus.Stream, notificationsErr)
	}
	chain, err := listenerwire.DecodeRecoveryChain(ContextRecordsStream, bucket.ID, bucket.Metadata)
	if err != nil {
		return contextstate.HeadEpochs{}, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, err)
	}
	sources := make([]contextstate.HeadSource, 0, len(notifications.Sources))
	for _, source := range notifications.Sources {
		sources = append(sources, contextstate.HeadSource{Stream: source.Name, Consumer: source.Consumer})
	}
	epochs, err := contextstate.HeadEpochOf(chain, sources)
	if err != nil {
		return contextstate.HeadEpochs{}, fmt.Errorf("store: %w", err)
	}
	return epochs, nil
}

// ContextHeadsConsumer is the name of epoch's durable consumer of the bucket's stream.
func ContextHeadsConsumer(epoch uint64) string {
	return ContextHeadsConsumerPrefix + strconv.FormatUint(epoch, 10)
}

// sourcePrefix is the source's API prefix the adapter holds, read at its first use and, where
// again, read once more.
func (h *HeadRecords) sourcePrefix(ctx context.Context, again bool) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.read && !again {
		return h.prefix, nil
	}
	prefix, err := h.bucket.SourcePrefix(ctx)
	if err != nil {
		return "", err
	}
	h.prefix, h.read = prefix, true
	return prefix, nil
}

// SourcedHead is what a message on a head subject's Nats-Stream-Source says of it: the epoch of
// the source that stored it and the head key's revision it holds.
type SourcedHead struct {
	Epoch, Revision uint64
}

// ErrUnknownEpoch is wrapped by the error of a head whose source's consumer names no epoch the
// adapter knows, even after it read the epoch of the bucket's source again: the owner holds the
// head's session from it and resolves it again each retry interval, and reads no value of it,
// since that read needs the same epoch.
var ErrUnknownEpoch = errors.New("store: a head stored by a source of an epoch the owner does not know")

// sourced is what header says of a message on a head subject, and false where the message is no
// record: its Nats-Stream-Source does not name the bucket's stream through an epoch's consumer
// under the source's API prefix, or it is a delete or purge marker. A header that does not read
// under the prefix the adapter holds is read once more under the prefix read again, since a source
// a restore moved stores its heads under its new prefix's hash; a prefix the bucket does not answer
// is an error. A consumer that names no epoch the adapter knows is looked up once more after the
// epoch of the bucket's source is read again (ContextBucket.SourceEpoch), since a restore may have
// attached the next epoch's source after the adapter read its epoch; an epoch the bucket does not
// answer is an error, and one that still names no epoch the adapter knows is ErrUnknownEpoch.
func (h *HeadRecords) sourced(ctx context.Context, header map[string][]string) (SourcedHead, bool, error) {
	hdr := nats.Header(header)
	if hdr.Get(kvOperationHeader) != "" {
		return SourcedHead{}, false, nil
	}
	value := hdr.Get(streamSourceHeader)
	prefix, err := h.sourcePrefix(ctx, false)
	if err != nil {
		return SourcedHead{}, false, err
	}
	origin, ok := contextstate.ReadSourceOrigin(value, ContextRecordsStream, prefix)
	if !ok {
		if prefix, err = h.sourcePrefix(ctx, true); err != nil {
			return SourcedHead{}, false, err
		}
		origin, ok = contextstate.ReadSourceOrigin(value, ContextRecordsStream, prefix)
	}
	if !ok || origin.ConsumerHash == "" {
		return SourcedHead{}, false, nil
	}
	epoch, err := h.epochOf(ctx, origin.ConsumerHash)
	if err != nil {
		return SourcedHead{}, false, err
	}
	return SourcedHead{Epoch: epoch, Revision: origin.Revision}, true, nil
}

func (h *HeadRecords) epochOf(ctx context.Context, consumerHash string) (uint64, error) {
	h.mu.Lock()
	epoch, ok := h.epochs[consumerHash]
	h.mu.Unlock()
	if ok {
		return epoch, nil
	}
	last, err := h.bucket.SourceEpoch(ctx)
	if err != nil {
		return 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for n := h.epoch + 1; n <= last; n++ {
		h.epochs[contextstate.SourceHash(ContextHeadsConsumer(n))] = n
	}
	h.epoch = max(h.epoch, last)
	if epoch, ok := h.epochs[consumerHash]; ok {
		return epoch, nil
	}
	return 0, fmt.Errorf("%w: consumer hash %s", ErrUnknownEpoch, consumerHash)
}

// Record is the record src, a message on a context's head subject, holds, for the core; nil where
// the message is no record. known is the core's state of the context, whose scope and topic texts
// need not be read again, nil for a context no head has spoken for. A head the context takes copies
// by needs every read; one that copies nothing reads what the bucket holds, for the follow state at
// an earlier position. An error wrapping ErrHeadRefused is a head the codec refuses, which the core
// takes as no record; any other error, one wrapping ErrKeyUnavailable among them, is a read the
// bucket did not answer, for which the caller holds src and reads again.
func (h *HeadRecords) Record(ctx context.Context, src protocol.Source, known *protocol.ContextState) (*protocol.ContextRecord, error) {
	cls := protocol.Classify(src.Subject)
	if cls.Class != protocol.ClassContextRecord {
		return nil, fmt.Errorf("store: %s is no context's head subject", src.Subject)
	}
<<<<<<< ours
	sid, cid := cls.Session, cls.Context
	rec, err := h.Head(ctx, src)
	if err != nil || rec == nil || rec.Head == nil {
		return rec, err
	}
	at := SourcedHead{Epoch: rec.Epoch, Revision: rec.Revision}
	head := rec.Head
	// A head the context takes copies by needs every read; one that copies nothing reads what the
	// bucket holds, for the follow state at an earlier position.
=======
	at, ok, err := h.sourced(ctx, src.Header)
	if err != nil || !ok {
		return nil, err
	}
	rec := &protocol.ContextRecord{Epoch: at.Epoch, Revision: at.Revision}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](src.Data); err == nil {
		return rec, nil
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](src.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: the head at %d of %s: %w", ErrHeadRefused, src.Seq, src.Subject, err)
	}
	rec.Head = &head
	if err := h.readHead(ctx, cls.Session, cls.Context, rec, known, fmt.Sprintf("the head at %d of %s", src.Seq, src.Subject)); err != nil {
		return nil, err
	}
	return rec, nil
}

func (h *HeadRecords) readHead(ctx context.Context, sid, cid string, rec *protocol.ContextRecord, known *protocol.ContextState, what string) error {
	head := rec.Head
>>>>>>> theirs
	needed := head.Status == listenerwire.CatchupStatusRegistered && head.Lost == ""
	var texts map[string]string
	var scope *protocol.Scope
	if known != nil {
		texts = known.Texts()
		if known.Parts == head.Parts && known.Scope.Scope != "" {
			s := known.Scope
			scope = &s
		}
	}
	if scope == nil {
		var err error
		if scope, err = h.scope(ctx, sid, cid, head.Parts, needed, rec.Revision); err != nil {
			return err
		}
	}
	rec.Scope = scope
	required := map[string]bool{}
	if needed {
		for _, digest := range head.Follows {
			required[digest] = true
		}
		if head.Registration.Transfer != nil {
			for _, digest := range head.Registration.Accepted {
				required[digest] = true
			}
		}
	}
	digests := slices.Concat(head.Follows, head.Registration.Accepted)
	for _, touch := range head.Change.Topics {
		digests = append(digests, touch.Digest)
	}
	rec.Texts = make(map[string]string, len(digests))
	tried := make(map[string]bool, len(digests))
	for _, digest := range digests {
		if tried[digest] {
			continue
		}
		tried[digest] = true
		if text, ok := texts[digest]; ok {
			rec.Texts[digest] = text
			continue
		}
		text, ok, err := h.topic(ctx, sid, cid, digest, rec.Revision)
		switch {
		case err != nil:
			return err
		case ok:
			rec.Texts[digest] = text
		case required[digest]:
			return fmt.Errorf("store: the bucket holds no text of the topic %s that %s follows", digest, what)
		}
	}
	return nil
}

// StartState is the state the core holds of key's context, a head key the owner read at a start
// below ENVOY_NOTIFICATIONS' first sequence (ReadStartHeads), from the first retained source after
// at on (protocol.RetainedState): the head key's value, with its scope and topic texts read from the
// bucket as Record reads a head's, as the state in force, and the epoch and change of each record
// of the context's subject that ENVOY_NOTIFICATIONS, of identity, holds after at, read at its
// leader on client. ok is false for a key that holds no head, which leaves the context no state. A
// read that fails answers its error.
func (h *HeadRecords) StartState(ctx context.Context, client *bus.Client, identity string, key HeadKey, at uint64) (protocol.ContextState, bool, error) {
	if key.Head == nil {
		return protocol.ContextState{}, false, nil
	}
	value := protocol.ContextRecord{Epoch: h.Epoch(), Revision: key.Revision, Head: key.Head}
	if err := h.readHead(ctx, key.Session, key.Context, &value, nil, fmt.Sprintf("the head key of %s/%s at revision %d", key.Session, key.Context, key.Revision)); err != nil {
		return protocol.ContextState{}, false, err
	}
	inForce, _ := protocol.ApplyHead(protocol.ContextState{}, false, value, at)
	subject, err := native.ContextSubject(key.Session, key.Context)
	if err != nil {
		return protocol.ContextState{}, false, err
	}
	var later []protocol.Source
	for from := at + 1; ; {
		msg, err := client.NextBySubject(ctx, bus.Stream, subject, from)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return protocol.ContextState{}, false, fmt.Errorf("store: read the records of %s from %d at its leader: %w", subject, from, err)
		}
		from = msg.Sequence + 1
		sourced, ok, err := h.sourced(ctx, msg.Header)
		if err != nil {
			return protocol.ContextState{}, false, err
		}
		if !ok {
			continue
		}
		rec := &protocol.ContextRecord{Epoch: sourced.Epoch, Revision: sourced.Revision}
		if head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data); err == nil {
			rec.Head = &head
		}
		later = append(later, protocol.Source{StreamID: identity, Seq: msg.Sequence, Subject: msg.Subject, StoredAt: msg.Time, Header: msg.Header, Data: msg.Data, Context: rec})
	}
	return protocol.RetainedState(at, inForce, later), true, nil
}

// ErrUnresolved is wrapped by HeadRecords.Resolve's error where the resolver gives a head's
// registration unavailable: the owner decides nothing on it, holds its source and resolves it
// again.
var ErrUnresolved = errors.New("store: the resolver gives the registration unavailable")

// Resolve gives rec, the record of src the adapter read (Record), the resolver's result for its
// head's registration (protocol.ContextRecord.Resolution, contextstate.ResolveRegistrationFrom)
// where the head is registered and carries no lost, and leaves any other head with none. The
// evidence is read through client, each read at its stream's leader:
//
//   - ENVOY_NOTIFICATIONS' identity, chain of recovery records and first sequence, and the epochs
//     of the bucket's source from its latest restore on (contextstate.HeadEpochOf), from one
//     stream information of each stream, read at the adapter's first resolution and again where
//     src names another identity of ENVOY_NOTIFICATIONS, which then must be the stream's now;
//   - the head's revision as the record's, which a record keeps, so a read of it again finds it
//     unchanged;
//   - the records of src's head subject in ENVOY_NOTIFICATIONS, read forward by a message get of
//     the next on the subject, each current where an epoch from the bucket's latest restore on
//     stored it, only as far as the rows the resolver reaches need; a "no message" answer at or
//     below the subject's last record the reads know, src's own or the newest a read of the
//     subject's last message finds, is a read that fails.
//
// A pair of the first three rows is decided on that reading, which no later first sequence, clock
// or read changes. Any other result is decided again on evidence read anew: both streams'
// information, the stored time of ENVOY_NOTIFICATIONS' first record for a registration that holds
// a witness, the source's first current record where the fifth row's fourth way can decide
// (contextstate.ReadsSourceFirst), the clock once the records are read, and ENVOY_NOTIFICATIONS'
// identity read again after them. An unavailable result wraps ErrUnresolved, and a read that fails
// is its error.
func (h *HeadRecords) Resolve(ctx context.Context, client *bus.Client, now func() time.Time, src protocol.Source, rec *protocol.ContextRecord) error {
	head := rec.Head
	if head == nil || head.Lost != "" || head.Status != listenerwire.CatchupStatusRegistered {
		return nil
	}
	reg := head.Registration
	base, err := h.resolutionBase(ctx, client, src.StreamID, false)
	if err != nil {
		return err
	}
	records := newSubjectRecords(ctx, h, client, src, base)
	result := contextstate.ResolveRegistrationFrom(reg, reg.Identity, base.evidence(rec, now()), records)
	if records.failure != nil {
		return records.failure
	}
	if result.Outcome != listenerwire.CatchupResolutionPair || result.Row > 3 {
		if base, err = h.resolutionBase(ctx, client, src.StreamID, true); err != nil {
			return err
		}
		records = newSubjectRecords(ctx, h, client, src, base)
		ev := base.evidence(rec, time.Time{})
		if reg.Witness != nil {
			if ev.FirstRecordTime, err = firstRecordTime(ctx, client, ev.FirstSeq); err != nil {
				return err
			}
		}
		if contextstate.ReadsSourceFirst(reg, head) {
			if ev.SourceFirstRevision, err = contextstate.SourceFirst(sourcedRecords{ctx: ctx, h: h, client: client, first: base.first}, ev.FirstSeq); err != nil {
				return fmt.Errorf("store: read the source's first current record: %w", err)
			}
		}
		contextstate.ResolveRegistrationFrom(reg, reg.Identity, ev, records)
		if records.failure != nil {
			return records.failure
		}
		ev.Clock = now()
		again, err := client.StreamStatus(ctx, bus.Stream, "")
		if err != nil {
			return fmt.Errorf("store: read %s's identity again: %w", bus.Stream, err)
		}
		ev.Again.Notifications = again.ID
		result = contextstate.ResolveRegistrationFrom(reg, reg.Identity, ev, records)
	}
	if result.Outcome == listenerwire.CatchupResolutionUnavailable {
		return fmt.Errorf("%w: the registration %s of the head at %d of %s: %s", ErrUnresolved, reg.ID, src.Seq, src.Subject, result.Cause)
	}
	resolution := result.CatchupResolutionResult
	rec.Resolution = &resolution
	return nil
}

type resolutionBase struct {
	history  listenerwire.CatchupResolutionHistory
	firstSeq uint64
	first    uint64
}

func (b resolutionBase) evidence(rec *protocol.ContextRecord, clock time.Time) contextstate.Evidence {
	return contextstate.Evidence{
		Head: rec.Head, HeadRevision: rec.Revision, History: b.history, HistoryRead: true, FirstSeq: b.firstSeq,
		Clock: clock, SkewMs: uint64(contracts.ClockSkewBound.Milliseconds()),
		Again: listenerwire.CatchupResolutionAgain{HeadRevision: rec.Revision, Notifications: b.history.Identity},
	}
}

func (h *HeadRecords) resolutionBase(ctx context.Context, client *bus.Client, identity string, again bool) (resolutionBase, error) {
	h.mu.Lock()
	base, read := h.base, h.baseRead
	h.mu.Unlock()
	if read && !again && base.history.Identity == identity {
		return base, nil
	}
	var bucket, notifications bus.StreamStatus
	var bucketErr, notificationsErr error
	var reads sync.WaitGroup
	reads.Go(func() { bucket, bucketErr = client.StreamStatus(ctx, ContextRecordsStream, "") })
	reads.Go(func() { notifications, notificationsErr = client.StreamStatus(ctx, bus.Stream, "") })
	reads.Wait()
	if bucketErr != nil {
		return resolutionBase{}, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, bucketErr)
	}
	if notificationsErr != nil {
		return resolutionBase{}, fmt.Errorf("store: read %s's recovery records: %w", bus.Stream, notificationsErr)
	}
	if notifications.ID != identity {
		return resolutionBase{}, fmt.Errorf("store: %s's identity is %q, not %q, the identity the head was read under", bus.Stream, notifications.ID, identity)
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, notifications.ID, notifications.Metadata)
	if err != nil {
		return resolutionBase{}, fmt.Errorf("store: read %s's recovery records: %w", bus.Stream, err)
	}
	bucketChain, err := listenerwire.DecodeRecoveryChain(ContextRecordsStream, bucket.ID, bucket.Metadata)
	if err != nil {
		return resolutionBase{}, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, err)
	}
	sources := make([]contextstate.HeadSource, 0, len(notifications.Sources))
	for _, source := range notifications.Sources {
		sources = append(sources, contextstate.HeadSource{Stream: source.Name, Consumer: source.Consumer})
	}
	epochs, err := contextstate.HeadEpochOf(bucketChain, sources)
	if err != nil {
		return resolutionBase{}, fmt.Errorf("store: %w", err)
	}
	base = resolutionBase{history: listenerwire.CatchupResolutionHistory{Identity: chain.Identity}, firstSeq: notifications.FirstSequence, first: epochs.First}
	for _, link := range chain.Links() {
		base.history.Restores = append(base.history.Restores, listenerwire.CatchupRecoveryRecord{
			RecoveryID: link.RecoveryID, PreviousStreamID: link.From, StreamID: link.To, RestoredThrough: link.RestoredThrough,
		})
	}
	h.mu.Lock()
	h.base, h.baseRead = base, true
	h.mu.Unlock()
	return base, nil
}

type subjectRecord struct {
	record contextstate.Record
	found  bool
	err    error
}

type subjectRecords struct {
	ctx     context.Context
	h       *HeadRecords
	client  *bus.Client
	subject string
	last    uint64
	bounded bool
	first   uint64
	read    map[uint64]subjectRecord
	failure error
}

func newSubjectRecords(ctx context.Context, h *HeadRecords, client *bus.Client, src protocol.Source, base resolutionBase) *subjectRecords {
	return &subjectRecords{ctx: ctx, h: h, client: client, subject: src.Subject, last: src.Seq, first: base.first, read: map[uint64]subjectRecord{}}
}

func (r *subjectRecords) Next(from uint64) (contextstate.Record, bool, error) {
	got, ok := r.read[from]
	if !ok {
		got = r.next(from)
		r.read[from] = got
		if got.err != nil && r.failure == nil {
			r.failure = got.err
		}
	}
	return got.record, got.found, got.err
}

func (r *subjectRecords) next(from uint64) subjectRecord {
	for {
		msg, err := r.client.NextBySubject(r.ctx, bus.Stream, r.subject, from)
		if errors.Is(err, bus.ErrNoMessage) {
			if !r.bounded {
				last, lastErr := r.client.LastBySubject(r.ctx, bus.Stream, r.subject)
				if lastErr != nil && !errors.Is(lastErr, bus.ErrNoMessage) {
					return subjectRecord{err: fmt.Errorf("store: read the last record of %s at its leader: %w", r.subject, lastErr)}
				}
				r.last, r.bounded = max(r.last, last.Sequence), true
			}
			if from <= r.last {
				return subjectRecord{err: fmt.Errorf("store: %s answered no message from %d, at or below its record at %d: %w", r.subject, from, r.last, err)}
			}
			return subjectRecord{}
		}
		if err != nil {
			return subjectRecord{err: fmt.Errorf("store: read the records of %s from %d at its leader: %w", r.subject, from, err)}
		}
		at, ok, err := r.h.sourced(r.ctx, msg.Header)
		if err != nil {
			return subjectRecord{err: err}
		}
		if !ok {
			from = msg.Sequence + 1
			continue
		}
		record := listenerwire.CatchupResolutionRecord{Seq: msg.Sequence, Revision: at.Revision}
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](msg.Data); err != nil {
			if head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data); err != nil {
				record.Corrupt = true
			} else {
				record.Head = &head
			}
		}
		return subjectRecord{record: contextstate.Record{CatchupResolutionRecord: record, Current: at.Epoch >= r.first}, found: true}
	}
}

type sourcedRecords struct {
	ctx    context.Context
	h      *HeadRecords
	client *bus.Client
	first  uint64
}

func (r sourcedRecords) Next(from uint64) (contextstate.Record, bool, error) {
	for {
		msg, err := r.client.NextBySubject(r.ctx, bus.Stream, native.ContextPrefix+">", from)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return contextstate.Record{}, false, nil
		case err != nil:
			return contextstate.Record{}, false, fmt.Errorf("store: read the records of %s> from %d at its leader: %w", native.ContextPrefix, from, err)
		}
		at, ok, err := r.h.sourced(r.ctx, msg.Header)
		if err != nil {
			return contextstate.Record{}, false, err
		}
		if ok {
			record := listenerwire.CatchupResolutionRecord{Seq: msg.Sequence, Revision: at.Revision}
			return contextstate.Record{CatchupResolutionRecord: record, Current: at.Epoch >= r.first}, true, nil
		}
		from = msg.Sequence + 1
	}
}

func firstRecordTime(ctx context.Context, client *bus.Client, seq uint64) (*time.Time, error) {
	if seq == 0 {
		return nil, nil
	}
	msg, err := client.MessageAt(ctx, bus.Stream, seq)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("store: read the record at %s's first sequence %d: %w", bus.Stream, seq, err)
	}
	return &msg.Time, nil
}

// scope is the scope sid's context cid's parts authority parts hold, read in order for the head at
// revision; nil where the bucket does not hold every part, which is an error where the head needs
// it.
func (h *HeadRecords) scope(ctx context.Context, sid, cid string, parts uint64, needed bool, revision uint64) (*protocol.Scope, error) {
	values := make([][]byte, 0, parts)
	for n := range parts {
		key, err := native.ContextAuthorityKey(sid, cid, n)
		if err != nil {
			return nil, err
		}
		value, ok, err := h.bucket.Value(ctx, key, revision)
		if err != nil {
			return nil, fmt.Errorf("store: read the authority part %s: %w", key, err)
		}
		if !ok {
			if needed {
				return nil, fmt.Errorf("store: the bucket holds no authority part %s of a head the context takes copies by", key)
			}
			return nil, nil
		}
		values = append(values, value)
	}
	scope, readOnly, projects, err := listenerwire.DecodeCatchupAuthorityParts(sid, cid, values)
	if err != nil {
		if needed {
			return nil, fmt.Errorf("store: the authority parts of %s/%s: %w", sid, cid, err)
		}
		return nil, nil
	}
	// The stored authority parts carry read_only but no approve-only flag, since the context id
	// hashes none, and no Envoy verifier admits an approve-only token as a session's: a context's
	// scope is never approve-only, as catch-up reads every record's scope too (internal/catchup's
	// scopeOfRecord).
	return &protocol.Scope{Scope: scope, ReadOnly: readOnly, ApproveOnly: false, Projects: projects}, nil
}

// topic is the text of sid's context cid's topic of digest for the head at revision, and false where
// the bucket holds none, or holds text that is not the digest's.
func (h *HeadRecords) topic(ctx context.Context, sid, cid, digest string, revision uint64) (string, bool, error) {
	key, err := native.ContextTopicKey(sid, cid, digest)
	if err != nil {
		return "", false, err
	}
	value, ok, err := h.bucket.Value(ctx, key, revision)
	if err != nil {
		return "", false, fmt.Errorf("store: read the topic text %s: %w", key, err)
	}
	if !ok {
		return "", false, nil
	}
	text, err := listenerwire.DecodeCatchupTopicText(value)
	if err != nil {
		return "", false, nil
	}
	if got, err := native.TopicDigest(text); err != nil || got != digest {
		return "", false, nil
	}
	return text, true, nil
}

// HydrateTopics reads only routing hints; it cannot grant copy authority.
func (h *HeadRecords) HydrateTopics(ctx context.Context, sid, cid string, st protocol.ContextState) (protocol.ContextState, error) {
	topics := make([]string, 0, len(st.Follows))
	for _, digest := range st.Follows {
		text, ok, err := h.topic(ctx, sid, cid, digest, st.Revision)
		if err != nil {
			return st, err
		}
		if !ok {
			return st, fmt.Errorf("store: no routing text for %s/%s's topic %s", sid, cid, digest)
		}
		topics = append(topics, text)
	}
	st.Topics = topics
	return st, nil
}

// Resume recovers saved context metadata without reading mutable authority or topic keys.
// Hydrate verifies those reads before a registered context can take copies.
func (h *HeadRecords) Resume(ctx context.Context, sid, cid string, value listenerwire.FanoutContextState) (protocol.ContextState, error) {
	st := protocol.ContextState{
<<<<<<< ours
		Status:             value.Status,
		Change:             value.Change,
		CutStreamID:        value.CutStreamID,
		RegistrationOrigin: value.RegistrationOrigin,
		Accepted:           slices.Clone(value.Accepted),
		Follows:            slices.Clone(value.Follows),
		Absence:            time.Duration(value.AbsenceMs) * time.Millisecond,
		Unhydrated:         value.Status == listenerwire.FanoutContextStatusRegistered,
	}
	if value.Cut != nil {
		st.Cut = *value.Cut
	}
	if value.RegistrationRevision != nil {
		st.RegistrationRevision = *value.RegistrationRevision
=======
		Status:       value.Status,
		Change:       value.Change,
		UnknownUntil: value.UnknownUntil,
		Cut:          value.Cut,
		Revision:     value.Revision,
		Epoch:        value.Epoch,
		Parts:        value.Parts,
		Accepted:     slices.Clone(value.Accepted),
		Follows:      slices.Clone(value.Follows),
		Absence:      time.Duration(value.AbsenceMs) * time.Millisecond,
>>>>>>> theirs
	}
	if value.RetiredSeq != nil {
		st.RetiredSeq = *value.RetiredSeq
	}
	if value.Revision != nil {
		st.Revision = *value.Revision
	}
	if value.Epoch != nil {
		st.Epoch = *value.Epoch
	}
	if value.Parts != nil {
		st.Parts = *value.Parts
	}
	return st, nil
}

// Hydrate reads the scope and followed topic texts required by st, preserving its saved metadata
// on every failed read. An absent key is no evidence of retirement or registration loss.
func (h *HeadRecords) Hydrate(ctx context.Context, sid, cid string, st protocol.ContextState) (protocol.ContextState, error) {
	needed := st.Status == listenerwire.FanoutContextStatusRegistered
	if !needed {
		return st, nil
	}
	scope, err := h.scope(ctx, sid, cid, st.Parts, needed, st.Revision)
	if err != nil {
		return st, err
	}
	var topics []string
	for _, digest := range st.Follows {
		text, ok, err := h.topic(ctx, sid, cid, digest, st.Revision)
		switch {
		case err != nil:
			return st, err
		case ok:
			topics = append(topics, text)
		case needed:
			return st, fmt.Errorf("store: the bucket holds no text of the topic %s that %s/%s follows", digest, sid, cid)
		}
	}
	if scope != nil {
		st.Scope = *scope
	}
	st.Topics, st.Unhydrated = topics, false
	return st, nil
}

// ContextStateValue is st as envoy_fanout stores it, with presenceAt, the stored time of its
// session's last presence record the owner read: its topics by digest and its scope by the count of
// its authority parts. A state no head has put in force, with no change, has no value.
func ContextStateValue(st protocol.ContextState, presenceAt time.Time) (listenerwire.FanoutContextState, bool) {
	if st.Change == "" {
		return listenerwire.FanoutContextState{}, false
	}
	value := listenerwire.FanoutContextState{
<<<<<<< ours
		Status:     st.Status,
		Change:     st.Change,
		Revision:   new(st.Revision),
		Epoch:      new(st.Epoch),
		Parts:      new(st.Parts),
		Accepted:   slices.Clone(st.Accepted),
		Follows:    slices.Clone(st.Follows),
		PresenceAt: presenceAt,
		AbsenceMs:  uint64(st.Absence / time.Millisecond),
=======
		Status:       st.Status,
		Change:       st.Change,
		UnknownUntil: st.UnknownUntil,
		Cut:          st.Cut,
		Revision:     st.Revision,
		Epoch:        st.Epoch,
		Parts:        st.Parts,
		Accepted:     slices.Clone(st.Accepted),
		Follows:      slices.Clone(st.Follows),
		PresenceAt:   presenceAt,
		AbsenceMs:    uint64(st.Absence / time.Millisecond),
>>>>>>> theirs
	}
	if st.Cut != 0 {
		cut := st.Cut
		value.Cut = &cut
	}
	if st.CutStreamID != "" {
		value.CutStreamID, value.RegistrationOrigin, value.RegistrationRevision = st.CutStreamID, st.RegistrationOrigin, new(st.RegistrationRevision)
	}
	if st.RetiredSeq != 0 {
		seq := st.RetiredSeq
		value.RetiredSeq = &seq
	}
	if value.Accepted == nil {
		value.Accepted = []string{}
	}
	if value.Follows == nil {
		value.Follows = []string{}
	}
	return value, true
}

// Head authenticates and decodes src without reading the context's authority parts or topic
// texts. Its source epoch, revision and head have the same meaning as Record's; a creation
// record has no head, a message not stored by the bucket's source has no record, and a value the
// head codec refuses answers ErrHeadRefused.
func (h *HeadRecords) Head(ctx context.Context, src protocol.Source) (*protocol.ContextRecord, error) {
	at, ok, err := h.sourced(ctx, src.Header)
	if err != nil || !ok {
		return nil, err
	}
	rec := &protocol.ContextRecord{Epoch: at.Epoch, Revision: at.Revision}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](src.Data); err == nil {
		return rec, nil
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](src.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: the head at %d of %s: %w", ErrHeadRefused, src.Seq, src.Subject, err)
	}
	rec.Head = &head
	return rec, nil
}

// UnresolvedValue is the held value of a context whose head src the owner could not resolve and
// has not put in force: the status, change, revision, epoch, parts and topics src's head holds,
// and no cut, which only its resolution gives. It is false where src holds no head: no record, or
// a creation record. A header the adapter cannot read is an error, as Record's is.
func (h *HeadRecords) UnresolvedValue(ctx context.Context, src protocol.Source) (listenerwire.FanoutContextState, bool, error) {
	rec, err := h.Head(ctx, src)
	if errors.Is(err, ErrHeadRefused) {
		return listenerwire.FanoutContextState{}, false, nil
	}
	if err != nil || rec == nil || rec.Head == nil {
		return listenerwire.FanoutContextState{}, false, err
	}
	head := rec.Head
	at := SourcedHead{Epoch: rec.Epoch, Revision: rec.Revision}
	value := listenerwire.FanoutContextState{
		Status:   listenerwire.FanoutContextStatus(head.Status),
		Change:   head.Change.ID,
		Revision: new(at.Revision),
		Epoch:    new(at.Epoch),
		Parts:    new(head.Parts),
		Accepted: slices.Sorted(slices.Values(head.Registration.Accepted)),
		Follows:  slices.Sorted(slices.Values(head.Follows)),
	}
	if value.Accepted == nil {
		value.Accepted = []string{}
	}
	if value.Follows == nil {
		value.Follows = []string{}
	}
	return value, true, nil
}

// headKeyPrefix begins the subject of every head key of envoy_context_records, h.<sid>.<ctx>, and
// headKeysFilter matches each of them; h.sync, one token shorter, is none.
const (
	headKeyPrefix  = "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + "."
	headKeysFilter = headKeyPrefix + "*.*"
)

// PartitionHeads reads every head key of envoy_context_records whose session is of partition of
// partitions, or of every partition for listenerwire.RouterSlot: the keys a stream information of
// the bucket's stream at its leader lists under the head keys' filter, page by page
// (bus.Client.StreamStatus), each then read at the leader (ReadHead), in subject order. A key the
// leader lists and holds no message of when it is read, one removed between the two reads, is left
// out. An owner reads them after a restore of the bucket, and after a restart whose checkpoint is
// below ENVOY_NOTIFICATIONS' first sequence, before it copies a source.
func (a *HeadAttempt) PartitionHeads(ctx context.Context, partition, partitions uint32) ([]HeadKey, error) {
	status, err := a.h.client.StreamStatus(ctx, ContextRecordsStream, headKeysFilter)
	if err != nil {
		return nil, fmt.Errorf("store: list the head keys of %s: %w", ContextRecordsStream, err)
	}
	var keys []HeadKey
	for _, subject := range slices.Sorted(maps.Keys(status.Subjects)) {
		sid, cid, ok := strings.Cut(strings.TrimPrefix(subject, headKeyPrefix), ".")
		if !ok || partition != listenerwire.RouterSlot && native.FanoutPartition(sid, partitions) != partition {
			continue
		}
		if named, err := native.ContextHeadKeySubject(sid, cid); err != nil || named != subject {
			continue
		}
		key, err := a.ReadHead(ctx, sid, cid)
		if err != nil {
			return nil, err
		}
		if key.Revision != 0 {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// headLandingPoll is how long an owner waits before it reads again a landing no read proves yet.
const headLandingPoll = 100 * time.Millisecond

// HeadLanding decides whether the head values an owner's attempt read have landed in
// ENVOY_NOTIFICATIONS, by the landing rule, from one reading of envoy_context_records' recovery
// records and ENVOY_NOTIFICATIONS' sources at their leaders: a record of the bucket's source counts
// only where its Nats-Stream-Source names an epoch from the one the bucket's latest restore began
// through the one ENVOY_NOTIFICATIONS' source names now (contextstate.HeadEpochOf), since a restore
// of the bucket reuses its revisions, so an earlier epoch's record of a higher revision proves
// nothing of a value written since. It puts at most one sync record, under a nonce of its own.
type HeadLanding struct {
	a *HeadAttempt
	// restoredThrough is the bucket's latest restore's restored_through, which restored reports it
	// has.
	restoredThrough uint64
	restored        bool
	// counted holds the server's hash of the consumer name of each counted epoch, and prefix is the
	// external API prefix of ENVOY_NOTIFICATIONS' source of the bucket.
	counted map[string]bool
	prefix  string
	// nonce is the sync record's, and synced the revision of h.sync that stored it, 0 before.
	nonce  string
	synced uint64
	last   uint64
}

// Landing reads the state the landing of the attempt's head values is decided under (HeadLanding):
// the bucket's recovery records, ENVOY_NOTIFICATIONS' sources and the newest message of the bucket's
// head keys, each at its stream's leader, the three reads sent together. The landing waits for that
// head message's revision alone: the bucket's other keys, the texts, authority parts and budgets,
// reach no subject the source lands, so the bucket's last sequence is most often no head's.
func (a *HeadAttempt) Landing(ctx context.Context) (*HeadLanding, error) {
	l := &HeadLanding{a: a, nonce: id.New()}
	last, err := l.read(ctx)
	if err != nil {
		return nil, err
	}
	l.last = last
	return l, nil
}

func (l *HeadLanding) read(ctx context.Context) (uint64, error) {
	var bucket, notifications bus.StreamStatus
	var head bus.SubjectMessage
	var bucketErr, notificationsErr, headErr error
	var reads sync.WaitGroup
	reads.Go(func() { bucket, bucketErr = l.a.h.client.StreamStatus(ctx, ContextRecordsStream, "") })
	reads.Go(func() { notifications, notificationsErr = l.a.h.client.StreamStatus(ctx, bus.Stream, "") })
	reads.Go(func() { head, headErr = l.a.h.client.LastBySubject(ctx, ContextRecordsStream, headKeysFilter) })
	reads.Wait()
	if bucketErr != nil {
		return 0, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, bucketErr)
	}
	if notificationsErr != nil {
		return 0, fmt.Errorf("store: read the source of %s: %w", bus.Stream, notificationsErr)
	}
	switch {
	case errors.Is(headErr, bus.ErrNoMessage):
		head = bus.SubjectMessage{}
	case headErr != nil:
		return 0, fmt.Errorf("store: read the newest head key of %s: %w", ContextRecordsStream, headErr)
	}
	chain, err := listenerwire.DecodeRecoveryChain(ContextRecordsStream, bucket.ID, bucket.Metadata)
	if err != nil {
		return 0, fmt.Errorf("store: read %s's recovery records: %w", ContextRecordsStream, err)
	}
	l.counted, l.prefix = map[string]bool{}, ""
	sources := make([]contextstate.HeadSource, 0, len(notifications.Sources))
	for _, source := range notifications.Sources {
		sources = append(sources, contextstate.HeadSource{Stream: source.Name, Consumer: source.Consumer})
		if source.Name == ContextRecordsStream {
			l.prefix = source.APIPrefix
		}
	}
	epochs, err := contextstate.HeadEpochOf(chain, sources)
	if err != nil {
		return 0, fmt.Errorf("store: %w", err)
	}
	for n := epochs.First; n <= epochs.Last; n++ {
		l.counted[contextstate.SourceHash(ContextHeadsConsumer(n))] = true
	}
	l.restored, l.restoredThrough = epochs.Restored, epochs.Restore.RestoredThrough
	return head.Sequence, nil
}

// Await returns once every value of keys has landed: a value at or below the bucket's
// restored_through has; a value above it has once the newest record of
// notifications.envoy.context.> of a counted epoch names its revision or a later one, since the
// source stores the bucket's messages in order. While such a record names a lower revision, it
// reads again. Where the stream holds no such record, it puts its sync record to h.sync, once
// (sync), and waits until notifications.envoy.context.sync holds a counted record of that revision
// or a later one, which proves every value written before the sync. ctx's end, the owner's stop,
// and a read that fails end it with their error.
func (l *HeadLanding) Await(ctx context.Context, keys []HeadKey) error {
	need := l.need(keys)
	if need == 0 {
		return nil
	}
	for {
		if landed, err := l.check(ctx, need); err != nil || landed {
			return err
		}
		if err := l.a.o.clock.Sleep(ctx, headLandingPoll); err != nil {
			return err
		}
	}
}

func (l *HeadLanding) need(keys []HeadKey) uint64 {
	var need uint64
	for _, key := range keys {
		if key.Revision == 0 || l.restored && key.Revision <= l.restoredThrough {
			continue
		}
		need = max(need, key.Revision)
	}
	return need
}

func (l *HeadLanding) check(ctx context.Context, need uint64) (bool, error) {
	if err := l.a.o.Err(); err != nil {
		return false, err
	}
	newest, counted, err := l.sourced(ctx, native.ContextPrefix+">")
	switch {
	case err != nil:
		return false, err
	case counted && newest >= need:
		return true, nil
	case !counted && l.synced == 0:
		return false, l.sync(ctx)
	case l.synced > need:
		synced, counted, err := l.sourced(ctx, native.ContextSyncSubject)
		return err == nil && counted && synced >= l.synced, err
	}
	return false, nil
}

// StartHeads is a start's read of every head key of its owner's partition, and the landing of their
// values in ENVOY_NOTIFICATIONS that the start waits for before it copies a source (R6).
type StartHeads struct {
	// Keys is every head key of the partition, in subject order (HeadAttempt.PartitionHeads).
	Keys    []HeadKey
	landing *HeadLanding
	need    uint64
}

// ReadStartHeads reads every head key of the owner's partition of partitions, every partition's for
// the router slot, at the bucket stream's leader on the owner's storage connection
// (HeadAttempt.PartitionHeads), a bucket whose stream does not exist holding none, and, where it
// read a key, the state their landing is decided under (HeadAttempt.Landing). An owner reads them
// after a restore of the bucket, and after a restart whose checkpoint is below
// ENVOY_NOTIFICATIONS' first sequence, before it copies a source.
func (o *Owner) ReadStartHeads(ctx context.Context, partitions uint32) (*StartHeads, error) {
	a := &HeadAttempt{o: o, h: o.h}
	keys, err := a.PartitionHeads(ctx, o.cfg.Partition, partitions)
	switch {
	case errors.Is(err, bus.ErrNoStream):
		return &StartHeads{}, nil
	case err != nil:
		return nil, err
	}
	s := &StartHeads{Keys: keys}
	if len(keys) == 0 {
		return s, nil
	}
	if s.landing, err = a.Landing(ctx); err != nil {
		return nil, err
	}
	s.need = s.landing.need(keys)
	return s, nil
}

// Landed answers nil once every value of Keys has landed in ENVOY_NOTIFICATIONS, by the landing
// rule (HeadLanding.Await), and an error wrapping ErrUndecided while one has not, for the owner to
// check again a retry interval later, the sync record put once where no record proves it. The
// owner's stop and a read or put that fails answer their error.
func (s *StartHeads) Landed(ctx context.Context) error {
	if s.need == 0 {
		return nil
	}
	landed, err := s.landing.check(ctx, s.need)
	switch {
	case err != nil:
		return err
	case !landed:
		return fmt.Errorf("%w: a head value the start read, at revision %d or below, has not landed in %s", ErrUndecided, s.need, bus.Stream)
	}
	return nil
}

func (l *HeadLanding) landed(ctx context.Context) (bool, error) {
	if l.last == 0 || l.restored && l.last <= l.restoredThrough {
		return true, nil
	}
	if err := l.a.o.Err(); err != nil {
		return false, err
	}
	newest, counted, err := l.sourced(ctx, native.ContextPrefix+">")
	if err == nil && !counted {
		if _, err = l.read(ctx); err == nil {
			newest, counted, err = l.sourced(ctx, native.ContextPrefix+">")
		}
	}
	switch {
	case err != nil:
		return false, err
	case counted && newest >= l.last:
		return true, nil
	case l.synced == 0:
		return false, l.sync(ctx)
	}
	synced, counted, err := l.sourced(ctx, native.ContextSyncSubject)
	return err == nil && counted && synced >= l.synced, err
}

// sourced is the revision the newest message on subject of ENVOY_NOTIFICATIONS names, read at the
// stream's leader, where that message is a record of the bucket's source through a counted epoch's
// consumer; counted is false where the subject holds none, which a "no message" shows only where
// the leader lists none there (newestOrNone), or its newest message is no such record.
func (l *HeadLanding) sourced(ctx context.Context, subject string) (uint64, bool, error) {
	msg, found, err := newestOrNone(ctx, l.a.h.client, l.a.h.api.Unreadable, bus.Stream, subject)
	switch {
	case err != nil:
		return 0, false, fmt.Errorf("store: read the newest record of %s at its leader: %w", subject, err)
	case !found:
		return 0, false, nil
	}
	origin, ok := contextstate.ReadSourceOrigin(nats.Header(msg.Header).Get(streamSourceHeader), ContextRecordsStream, l.prefix)
	if !ok || !l.counted[origin.ConsumerHash] {
		return 0, false, nil
	}
	return origin.Revision, true, nil
}

// sync puts the landing's sync record, its nonce, to h.sync on the attempt's client, through the
// bus's key-value put, which takes no publication id, and keeps the revision that stores it. It
// makes one attempt: a put the stream or the grant refused stored nothing, and one whose answer did
// not come is decided by h.sync read again at the leader on the same client, holding the nonce
// where it stored; where neither stored, synced stays 0 and the landing's next check puts it
// again, so the bucket stores one sync record of the landing. The owner's stop, its replica's
// clock-skew hold and the end of the attempt's connection or of ctx end it with their error.
func (l *HeadLanding) sync(ctx context.Context) error {
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextSync{Nonce: l.nonce})
	if err != nil {
		return err
	}
	if err := l.a.o.cfg.ClockSkew.Held(); err != nil {
		return err
	}
	if err := l.a.o.Err(); err != nil {
		return err
	}
	attempt, cancel := context.WithTimeout(ctx, l.a.o.h.js.Options().DefaultTimeout)
	revision, err := l.a.h.client.PutKey(attempt, native.ContextRecordsBucket, native.ContextSyncKey, body)
	cancel()
	switch {
	case err == nil:
		l.synced = revision
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, bus.ErrConnectionEnded):
		return fmt.Errorf("store: put the sync record: %w", err)
	case errors.Is(err, bus.ErrUnacknowledged):
		msg, found, readErr := readLast(ctx, l.a.h, l.a.o.log, ContextRecordsStream, native.ContextSyncKeySubject, native.ContextSyncKey)
		if readErr != nil {
			return fmt.Errorf("store: read %s after an unanswered put of the sync record: %w", native.ContextSyncKey, readErr)
		}
		if found && nats.Header(msg.Header).Get(kvOperationHeader) == "" {
			if stored, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextSync](msg.Data); err == nil && stored.Nonce == l.nonce {
				l.synced = msg.Sequence
				return nil
			}
		}
		l.a.o.log.Warn("the owner's sync record had no answer and is not stored; the landing's next check puts it again",
			"partition", l.a.o.cfg.Partition, "key", native.ContextSyncKey, "error", err)
	default:
		l.a.o.log.Warn("the stream refused the owner's sync record; the landing's next check puts it again",
			"partition", l.a.o.cfg.Partition, "key", native.ContextSyncKey, "error", err)
	}
	return nil
}
