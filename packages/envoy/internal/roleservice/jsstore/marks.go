package jsstore

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	marksReadTries    = 3
	fanoutStream      = "KV_" + native.FanoutBucket
	reconciledSubject = "$KV." + native.FanoutBucket + "." + native.MarksReconciledKey
)

// ErrMarksUnavailable means that a read obtained no usable mark evidence. It wraps the cause,
// among them rolelease.ErrStoreFull, a context's error and nats.ErrConnectionClosed.
var ErrMarksUnavailable = errors.New("jsstore: mark evidence is unavailable")

// FanoutIdentitySource answers the current stream identity of envoy_fanout, read over conn within
// ctx, or an error where it is unknown. A configured or caller-supplied string proves no identity,
// and neither does marks-reconciled, the record that the identity checks. This package supplies no
// source: the literal read of marks-reconciled cannot vouch for the stream that holds the key.
// The source must honor ctx and be safe for concurrent calls.
type FanoutIdentitySource func(ctx context.Context, conn *nats.Conn) (string, error)

// MarkReadMode says which fence a read rests on and what an omitted mark means. It is no claim
// policy.
type MarkReadMode uint8

const (
	// MarkReadFresh puts a fence for this read alone. A decision that can take a role (a soft
	// claim, a reap or the gone test) must use it, so it is the zero value.
	MarkReadFresh MarkReadMode = iota
	// MarkReadCached rests on the reader's standing fence, for a decision that takes no role.
	MarkReadCached
	// MarkReadWithhold is MarkReadCached for a wake or a "none waits" answer, whose absent mark
	// only withholds work that a later pass gives: it leaves an omitted mark unconfirmed.
	MarkReadWithhold
)

// MarkReadOptions says what a read is for. Observed is the position of the mark record that
// started the work, if any: its sequence raises the read's minimum under the same stream identity
// and is ignored under another, whose sequences are not comparable.
type MarkReadOptions struct {
	Mode     MarkReadMode
	Observed native.MarkPosition
}

// MarkOrigin is where evidence was read. Fence is the reader's own acknowledged put, Minimum the
// higher of it and the observed sequence, and UpTo the answer's Nats-UpTo-Sequence. An absence
// sequence is the leader's last sequence when it confirmed the key absent, and 0 where it
// confirmed nothing. ReconcileSequence and MarkSequence are 0 where the answer omitted the key.
type MarkOrigin struct {
	MarksStreamID            string
	FanoutStreamID           string
	Generation               uint64
	Fence                    uint64
	Minimum                  uint64
	UpTo                     uint64
	ReconciledSequence       uint64
	ReconcileSequence        uint64
	MarkSequence             uint64
	ReconcileAbsenceSequence uint64
	HeldAbsenceSequence      uint64
	MarkAbsenceSequence      uint64
}

// MarkEvidence is a session's decoded mark, standing or ended, or its absence. Absent is true only
// where the leader confirmed it; a MarkReadWithhold read that found no mark has a nil Record and
// Absent false, which supports no act.
type MarkEvidence struct {
	Record *native.MarkRecord
	Absent bool
	Origin MarkOrigin
}

// MarksReader reads mark evidence over one physical connection for the life of one attempt. It
// creates no store and no consumer. Reads run concurrently; a hold or identity change invalidates
// every fence taken before it was observed.
type MarksReader struct {
	connection *connection
	marks      *Bucket
	identity   FanoutIdentitySource
	mu         sync.Mutex
	marksID    string
	fanoutID   string
	epoch      uint64
	fence      uint64
}

type marksFence struct {
	marksID  string
	fanoutID string
	epoch    uint64
	sequence uint64
}

// NewMarksReader binds the existing mark stores for the life of attempt. conn must use NoReconnect
// and ReconnectBufSize(-1). It makes no request.
func NewMarksReader(attempt context.Context, conn *nats.Conn, identity FanoutIdentitySource) (*MarksReader, error) {
	if identity == nil {
		return nil, errors.New("jsstore: a marks reader requires a source of envoy_fanout's identity")
	}
	marks, err := NewBucket(attempt, conn, native.MarksBucket)
	if err != nil {
		return nil, err
	}
	return &MarksReader{connection: marks.connection, marks: marks, identity: identity}, nil
}

// Read answers the mark evidence of session sid, or ErrMarksUnavailable. It reads marks-reconciled
// and then, in one multi_last with no up_to_seq, reconcile-gen, hold.barrier, mark.<sid> and
// held.<sid>. An answer that is stale, partial or contradicted by the leader is read again, at most
// three times in all; a refused fence put, a hold, a held session and an unreadable record fail at
// once.
func (r *MarksReader) Read(ctx context.Context, sid string, options MarkReadOptions) (MarkEvidence, error) {
	if !native.ValidNativeSessionID(sid) {
		return MarkEvidence{}, fmt.Errorf("jsstore: %q is no session id", sid)
	}
	if options.Mode > MarkReadWithhold {
		return MarkEvidence{}, fmt.Errorf("jsstore: %d is no mark read mode", options.Mode)
	}
	if (options.Observed.StreamID == "") != (options.Observed.Seq == 0) {
		return MarkEvidence{}, errors.New("jsstore: an observed mark position requires both its stream identity and its sequence")
	}
	ctx, done, err := r.connection.begin(ctx)
	if err != nil {
		return MarkEvidence{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, err)
	}
	defer done()
	var fence marksFence
	var failed error
	for range marksReadTries {
		evidence, again, err := r.read(ctx, sid, options, &fence)
		if err == nil {
			if err := r.connection.attempt.Err(); err != nil {
				return MarkEvidence{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, err)
			}
			if err := ctx.Err(); err != nil {
				return MarkEvidence{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, err)
			}
			if !r.connection.conn.IsConnected() {
				return MarkEvidence{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, nats.ErrConnectionClosed)
			}
			return evidence, nil
		}
		failed = err
		if !again || ctx.Err() != nil {
			break
		}
	}
	return MarkEvidence{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, failed)
}

func (r *MarksReader) read(ctx context.Context, sid string, options MarkReadOptions, fence *marksFence) (evidence MarkEvidence, again bool, err error) {
	marksID, fanoutID, err := r.identities(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	if again, err := r.fenceFor(ctx, marksID, fanoutID, options.Mode, fence); err != nil {
		return MarkEvidence{}, again, err
	}
	reconciled, reconciledSequence, err := r.reconciled(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	if reconciled.MarksStreamID != marksID || reconciled.FanoutStreamID != fanoutID {
		return MarkEvidence{}, true, errors.New("jsstore: marks-reconciled does not name the current stream identities")
	}
	markKey, heldKey := native.MarkRecordKeyPrefix+sid, native.HeldKeyPrefix+sid
	page, err := r.marks.direct(ctx, []string{native.ReconcileGenKey, rolelease.HoldBarrierKey, markKey, heldKey})
	if err != nil {
		return MarkEvidence{}, true, err
	}
	if _, stands := page.entries[rolelease.HoldBarrierKey]; stands {
		r.invalidate()
		return MarkEvidence{}, false, errors.New("jsstore: a hold of the marks bucket stands")
	}
	minimum := fence.sequence
	if options.Observed.StreamID == marksID {
		minimum = max(minimum, options.Observed.Seq)
	}
	if page.upTo < minimum {
		return MarkEvidence{}, true, fmt.Errorf("jsstore: marks answer reflects %d below fence %d", page.upTo, minimum)
	}
	if _, stands := page.entries[heldKey]; stands {
		return MarkEvidence{}, false, fmt.Errorf("jsstore: the marks of session %s are held", sid)
	}
	origin := MarkOrigin{
		MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: reconciled.Generation,
		Fence: fence.sequence, Minimum: minimum, UpTo: page.upTo, ReconciledSequence: reconciledSequence,
	}
	generation := native.ReconcileGen{Ended: true}
	if entry, found := page.entries[native.ReconcileGenKey]; found {
		if generation, err = decodeMarksEntry(entry, native.DecodeReconcileGen); err != nil {
			return MarkEvidence{}, false, err
		}
		origin.ReconcileSequence = entry.Revision
	} else if origin.ReconcileAbsenceSequence, err = r.confirmAbsent(ctx, native.ReconcileGenKey, page.upTo); err != nil {
		return MarkEvidence{}, true, err
	}
	if !generation.Ended || generation.Generation != reconciled.Generation {
		return MarkEvidence{}, true, fmt.Errorf("jsstore: marks generation %d (ended %t) is not the ended generation %d", generation.Generation, generation.Ended, reconciled.Generation)
	}
	if origin.HeldAbsenceSequence, err = r.confirmAbsent(ctx, heldKey, page.upTo); err != nil {
		return MarkEvidence{}, true, err
	}
	if entry, found := page.entries[markKey]; found {
		record, err := decodeMarksEntry(entry, native.DecodeMarkRecord)
		if err != nil {
			return MarkEvidence{}, false, err
		}
		evidence.Record, origin.MarkSequence = &record, entry.Revision
	} else if options.Mode != MarkReadWithhold {
		if origin.MarkAbsenceSequence, err = r.confirmAbsent(ctx, markKey, page.upTo); err != nil {
			return MarkEvidence{}, true, err
		}
		evidence.Absent = true
	}
	marksNow, fanoutNow, err := r.identities(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	if marksNow != marksID || fanoutNow != fanoutID {
		r.invalidate()
		return MarkEvidence{}, true, errors.New("jsstore: a mark store's identity changed during the read")
	}
	if !r.current(*fence) {
		return MarkEvidence{}, true, errors.New("jsstore: another read invalidated the marks fence")
	}
	evidence.Origin = origin
	return evidence, false, nil
}

func (r *MarksReader) fenceFor(ctx context.Context, marksID, fanoutID string, mode MarkReadMode, local *marksFence) (bool, error) {
	r.mu.Lock()
	if r.marksID != marksID || r.fanoutID != fanoutID {
		r.marksID, r.fanoutID, r.fence = marksID, fanoutID, 0
		r.epoch++
	}
	epoch := r.epoch
	if local.sequence != 0 && local.marksID == marksID && local.fanoutID == fanoutID && local.epoch == epoch {
		local.sequence = max(local.sequence, r.fence)
		r.mu.Unlock()
		return false, nil
	}
	if mode != MarkReadFresh && r.fence != 0 {
		*local = marksFence{marksID: marksID, fanoutID: fanoutID, epoch: epoch, sequence: r.fence}
		r.mu.Unlock()
		return false, nil
	}
	r.mu.Unlock()
	sequence, err := r.putFence(ctx)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.epoch != epoch {
		return true, errors.New("jsstore: marks fence invalidated during its put")
	}
	r.fence = max(r.fence, sequence)
	*local = marksFence{marksID: marksID, fanoutID: fanoutID, epoch: epoch, sequence: r.fence}
	return false, nil
}

func (r *MarksReader) invalidate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch++
	r.fence = 0
}

func (r *MarksReader) current(fence marksFence) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fence.epoch == r.epoch && fence.marksID == r.marksID && fence.fanoutID == r.fanoutID
}

func (r *MarksReader) identities(ctx context.Context) (marksID, fanoutID string, err error) {
	fanoutID, err = r.identity(ctx, r.connection.conn)
	if err != nil {
		return "", "", fmt.Errorf("jsstore: read envoy_fanout's identity: %w", err)
	}
	if !native.ValidStreamID(fanoutID) {
		return "", "", fmt.Errorf("jsstore: %q is no identity of envoy_fanout", fanoutID)
	}
	page, err := r.connection.info(ctx, r.marks.stream, "", 0)
	if err != nil {
		return "", "", err
	}
	marksID = page.Config.Metadata[bus.StreamIDMetadataKey]
	if !native.ValidStreamID(marksID) {
		return "", "", fmt.Errorf("jsstore: stream %s has no valid %s metadata", r.marks.stream, bus.StreamIDMetadataKey)
	}
	return marksID, fanoutID, nil
}

func (r *MarksReader) putFence(ctx context.Context) (uint64, error) {
	answer, err := r.connection.request(ctx, &nats.Msg{Subject: r.marks.subject(rolelease.RolesFenceKey)})
	if err != nil {
		return 0, fmt.Errorf("%w: marks fence put: %w", rolelease.ErrAnswerLost, err)
	}
	ack, err := decodeAck(answer.Data)
	if err != nil {
		return 0, err
	}
	if ack.Stream != r.marks.stream || ack.Sequence == 0 || ack.Duplicate || ack.Batch != "" || ack.Count != 0 {
		return 0, fmt.Errorf("%w: inconsistent marks fence acknowledgement", rolelease.ErrAnswerLost)
	}
	return ack.Sequence, nil
}

func (r *MarksReader) reconciled(ctx context.Context) (native.MarksReconciled, uint64, error) {
	answer, err := r.connection.request(ctx, &nats.Msg{Subject: "$JS.API.DIRECT.GET." + fanoutStream + "." + reconciledSubject})
	if err != nil {
		return native.MarksReconciled{}, 0, err
	}
	if status := answer.Header.Get("Status"); status != "" {
		return native.MarksReconciled{}, 0, fmt.Errorf("jsstore: direct get of marks-reconciled answered %s %s", status, answer.Header.Get("Description"))
	}
	if stream, subject := answer.Header.Get("Nats-Stream"), answer.Header.Get("Nats-Subject"); stream != fanoutStream || subject != reconciledSubject {
		return native.MarksReconciled{}, 0, fmt.Errorf("jsstore: direct get of marks-reconciled answered %q of stream %q", subject, stream)
	}
	sequence, err := uintHeader(answer, "Nats-Sequence")
	if err != nil {
		return native.MarksReconciled{}, 0, err
	}
	if sequence == 0 {
		return native.MarksReconciled{}, 0, errors.New("jsstore: marks-reconciled answer names sequence zero")
	}
	deleted, err := markerOf(answer.Header.Get("KV-Operation"))
	if err != nil {
		return native.MarksReconciled{}, 0, err
	}
	entry := rolelease.Entry{Key: native.MarksReconciledKey, Value: answer.Data, Revision: sequence, Deleted: deleted}
	reconciled, err := decodeMarksEntry(entry, native.DecodeMarksReconciled)
	return reconciled, sequence, err
}

func (r *MarksReader) confirmAbsent(ctx context.Context, key string, upTo uint64) (uint64, error) {
	read, last, err := r.connection.readSubject(ctx, r.marks.stream, r.marks.subject(key), upTo)
	if err != nil {
		return 0, err
	}
	if read.Listed {
		return 0, fmt.Errorf("jsstore: the leader holds marks key %s, which the direct answer omitted", key)
	}
	return last, nil
}

func decodeMarksEntry[T any](entry rolelease.Entry, decode func([]byte) (T, error)) (T, error) {
	if entry.Deleted {
		var none T
		return none, fmt.Errorf("jsstore: marks key %s holds a delete marker at %d", entry.Key, entry.Revision)
	}
	return decode(entry.Value)
}
