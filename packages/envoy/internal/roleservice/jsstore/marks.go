package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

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

// MarkReadOptions says what a read is for.
// Observed is the qualified observation position that started the work, if any; it need not be a
// mark record's revision. Its sequence raises the read's minimum under the same stream identity
// and is ignored under another, whose sequences are not comparable.
type MarkReadOptions struct {
	Mode     MarkReadMode
	Observed native.MarkPosition
}

// MarkOrigin is where evidence was read. Fence is the reader's own acknowledged put, or zero for
// wake recovery. Minimum includes the observed position under the same identity. UpTo is the
// direct answer's Nats-UpTo-Sequence or the recovery read's stable leader tail. An absence sequence
// is the leader's last sequence when it confirmed the key absent, and zero where it confirmed none.
// ReconcileSequence and MarkSequence are zero where the answer omitted the key.
// FanoutStreamID is diagnostic data from marks-reconciled, not an independently read identity.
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
// creates no store and no consumer. Reads run concurrently; a hold, identity change or replacement
// history invalidates every fence taken before it was observed.
type MarksReader struct {
	connection *connection
	marks      *Bucket
	mu         sync.Mutex
	marksID    string
	created    time.Time
	epoch      uint64
	fence      uint64
	discovered marksDiscovered
}

type marksFence struct {
	marksID  string
	created  time.Time
	epoch    uint64
	sequence uint64
}

// NewMarksReader binds the existing mark stores for the life of attempt. conn must use NoReconnect
// and ReconnectBufSize(-1). It makes no request.
func NewMarksReader(attempt context.Context, conn *nats.Conn) (*MarksReader, error) {
	marks, err := NewBucket(attempt, conn, native.MarksBucket)
	if err != nil {
		return nil, err
	}
	return &MarksReader{connection: marks.connection, marks: marks}, nil
}

// Read answers the mark evidence of session sid, or ErrMarksUnavailable. It reads marks-reconciled
// and then, in one multi_last with no up_to_seq, reconcile-gen, hold.barrier, mark.<sid> and
// held.<sid>. An answer that is stale, partial or contradicted by the leader is read again, at most
// three times in all; a refused fence put, a hold, a held session and an unreadable record fail at
// once.
func (r *MarksReader) Read(ctx context.Context, sid string, options MarkReadOptions) (MarkEvidence, error) {
	if options.Mode > MarkReadWithhold {
		return MarkEvidence{}, fmt.Errorf("jsstore: %d is no mark read mode", options.Mode)
	}
	var fence marksFence
	return r.readBound(ctx, sid, options.Observed, func(ctx context.Context) (MarkEvidence, bool, error) {
		return r.read(ctx, sid, options, &fence)
	})
}

func (r *MarksReader) readBound(ctx context.Context, sid string, observed native.MarkPosition, read func(context.Context) (MarkEvidence, bool, error)) (MarkEvidence, error) {
	if !native.ValidNativeSessionID(sid) {
		return MarkEvidence{}, fmt.Errorf("jsstore: %q is no session id", sid)
	}
	if (observed.StreamID == "") != (observed.Seq == 0) {
		return MarkEvidence{}, errors.New("jsstore: an observed mark position requires both its stream identity and its sequence")
	}
	ctx, done, err := r.connection.begin(ctx)
	if err != nil {
		return MarkEvidence{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, err)
	}
	defer done()
	var failed error
	for range marksReadTries {
		evidence, again, err := read(ctx)
		if err == nil {
			if err := r.connection.active(ctx); err != nil {
				return MarkEvidence{}, fmt.Errorf("%w: %w", ErrMarksUnavailable, err)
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

func (r *MarksReader) read(ctx context.Context, sid string, options MarkReadOptions, fence *marksFence) (MarkEvidence, bool, error) {
	marksID, created, err := r.marksIdentity(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	if again, err := r.fenceFor(ctx, marksID, created, options.Mode, fence); err != nil {
		return MarkEvidence{}, again, err
	}
	reconciled, reconciledSequence, err := r.reconciled(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	if reconciled.MarksStreamID != marksID {
		return MarkEvidence{}, true, errors.New("jsstore: marks-reconciled does not name the current marks identity")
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
	evidence, again, err := r.evidence(ctx, sid, options.Mode != MarkReadWithhold, page.entries, MarkOrigin{
		MarksStreamID: marksID, FanoutStreamID: reconciled.FanoutStreamID, Generation: reconciled.Generation,
		Fence: fence.sequence, Minimum: minimum, UpTo: page.upTo, ReconciledSequence: reconciledSequence,
	})
	if err != nil {
		return MarkEvidence{}, again, err
	}
	marksNow, createdNow, err := r.marksIdentity(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	if marksNow != marksID {
		r.invalidate()
		return MarkEvidence{}, true, errors.New("jsstore: the marks identity changed during the read")
	}
	if !created.Equal(createdNow) {
		r.invalidate()
		return MarkEvidence{}, false, errors.New("jsstore: marks history was replaced during the read")
	}
	if !r.current(*fence) {
		return MarkEvidence{}, true, errors.New("jsstore: another read invalidated the marks fence")
	}
	return evidence, false, nil
}

func (r *MarksReader) evidence(ctx context.Context, sid string, confirmMark bool, entries map[string]rolelease.Entry, origin MarkOrigin) (MarkEvidence, bool, error) {
	markKey, heldKey := native.MarkRecordKeyPrefix+sid, native.HeldKeyPrefix+sid
	if _, stands := entries[heldKey]; stands {
		return MarkEvidence{}, false, fmt.Errorf("jsstore: the marks of session %s are held", sid)
	}
	var evidence MarkEvidence
	var err error
	generation := native.ReconcileGen{Ended: true}
	if entry, found := entries[native.ReconcileGenKey]; found {
		if generation, err = decodeMarksEntry(entry, native.DecodeReconcileGen); err != nil {
			return MarkEvidence{}, false, err
		}
		origin.ReconcileSequence = entry.Revision
	} else if origin.ReconcileAbsenceSequence, err = r.confirmAbsent(ctx, native.ReconcileGenKey, origin.UpTo); err != nil {
		return MarkEvidence{}, true, err
	}
	if !generation.Ended || generation.Generation != origin.Generation {
		return MarkEvidence{}, true, fmt.Errorf("jsstore: marks generation %d (ended %t) is not the ended generation %d", generation.Generation, generation.Ended, origin.Generation)
	}
	if origin.HeldAbsenceSequence, err = r.confirmAbsent(ctx, heldKey, origin.UpTo); err != nil {
		return MarkEvidence{}, true, err
	}
	if entry, found := entries[markKey]; found {
		record, err := decodeMarksEntry(entry, native.DecodeMarkRecord)
		if err != nil {
			return MarkEvidence{}, false, err
		}
		evidence.Record, origin.MarkSequence = &record, entry.Revision
	} else if confirmMark {
		if origin.MarkAbsenceSequence, err = r.confirmAbsent(ctx, markKey, origin.UpTo); err != nil {
			return MarkEvidence{}, true, err
		}
		evidence.Absent = true
	}
	evidence.Origin = origin
	return evidence, false, nil
}

func (r *MarksReader) fenceFor(ctx context.Context, marksID string, created time.Time, mode MarkReadMode, local *marksFence) (bool, error) {
	r.mu.Lock()
	if r.marksID != marksID || !r.created.Equal(created) {
		r.marksID, r.created, r.fence = marksID, created, 0
		r.epoch++
	}
	epoch := r.epoch
	if local.sequence != 0 && local.marksID == marksID && local.created.Equal(created) && local.epoch == epoch {
		local.sequence = max(local.sequence, r.fence)
		r.mu.Unlock()
		return false, nil
	}
	if mode != MarkReadFresh && r.fence != 0 {
		*local = marksFence{marksID: marksID, created: created, epoch: epoch, sequence: r.fence}
		r.mu.Unlock()
		return false, nil
	}
	r.mu.Unlock()
	sequence, err := r.marks.putPlainRolesFence(ctx)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.epoch != epoch {
		return true, errors.New("jsstore: marks fence invalidated during its put")
	}
	r.fence = max(r.fence, sequence)
	*local = marksFence{marksID: marksID, created: created, epoch: epoch, sequence: r.fence}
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
	return fence.epoch == r.epoch && fence.marksID == r.marksID && fence.created.Equal(r.created)
}

func (r *MarksReader) marksIdentity(ctx context.Context) (string, time.Time, error) {
	page, err := r.connection.info(ctx, r.marks.stream, "", 0)
	if err != nil {
		return "", time.Time{}, err
	}
	marksID := page.Config.Metadata[bus.StreamIDMetadataKey]
	if !native.ValidStreamID(marksID) {
		return "", time.Time{}, fmt.Errorf("jsstore: stream %s has no valid %s metadata", r.marks.stream, bus.StreamIDMetadataKey)
	}
	if page.Created.IsZero() {
		return "", time.Time{}, errors.New("jsstore: marks leader omitted its creation time")
	}
	return marksID, page.Created, nil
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
		return 0, fmt.Errorf("jsstore: the leader holds marks key %s, which the answer omitted", key)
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

// ReadForWakeRecovery reads marks at the leader without putting, requiring or installing a fence.
// Its evidence is only for recovering withheld wakes, never a role-taking decision or a none-waits
// answer. Fence remains zero; a missing mark confirms absence at the leader inside the same
// history bracket, setting Absent true and Origin.MarkAbsenceSequence to the leader's sequence.
func (r *MarksReader) ReadForWakeRecovery(ctx context.Context, sid string, observed native.MarkPosition) (MarkEvidence, error) {
	return r.readBound(ctx, sid, observed, func(ctx context.Context) (MarkEvidence, bool, error) {
		return r.readRecovery(ctx, sid, observed)
	})
}

type marksLeaderHistory struct {
	marksID  string
	created  time.Time
	last     uint64
	messages uint64
}

func (r *MarksReader) leaderHistory(ctx context.Context) (marksLeaderHistory, error) {
	answer, err := r.connection.request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.INFO." + r.marks.stream})
	if err != nil {
		return marksLeaderHistory{}, err
	}
	var page struct {
		streamPage
		State struct {
			Last     uint64  `json:"last_seq"`
			Messages *uint64 `json:"messages"`
		} `json:"state"`
	}
	if err := json.Unmarshal(answer.Data, &page); err != nil {
		return marksLeaderHistory{}, err
	}
	if err := r.connection.checkInfo(r.marks.stream, page.streamPage); err != nil {
		return marksLeaderHistory{}, err
	}
	marksID := page.Config.Metadata[bus.StreamIDMetadataKey]
	if !native.ValidStreamID(marksID) || page.Created.IsZero() || page.State.Messages == nil {
		return marksLeaderHistory{}, errors.New("jsstore: marks leader omitted its identity, creation time or message count")
	}
	return marksLeaderHistory{
		marksID: marksID, created: page.Created,
		last: page.State.Last, messages: *page.State.Messages,
	}, nil
}

func (r *MarksReader) readRecovery(ctx context.Context, sid string, observed native.MarkPosition) (MarkEvidence, bool, error) {
	before, err := r.leaderHistory(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	r.mu.Lock()
	if r.marksID != before.marksID || !r.created.Equal(before.created) {
		r.marksID, r.created, r.fence = before.marksID, before.created, 0
		r.epoch++
	}
	epoch := r.epoch
	r.mu.Unlock()
	minimum := uint64(0)
	if observed.StreamID == before.marksID {
		minimum = observed.Seq
	}
	if before.last < minimum {
		return MarkEvidence{}, true, fmt.Errorf("jsstore: marks leader reflects %d below observed position %d", before.last, minimum)
	}
	reconciled, sequence, err := r.reconciled(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	if reconciled.MarksStreamID != before.marksID {
		return MarkEvidence{}, true, errors.New("jsstore: marks-reconciled does not name the current marks identity")
	}
	entries := make(map[string]rolelease.Entry, 4)
	for _, key := range []string{native.ReconcileGenKey, rolelease.HoldBarrierKey, native.HeldKeyPrefix + sid, native.MarkRecordKeyPrefix + sid} {
		entry, err := r.marks.GetFromLeader(ctx, key)
		if errors.Is(err, rolelease.ErrNotFound) {
			if key == rolelease.HoldBarrierKey {
				if _, err := r.confirmAbsent(ctx, key, before.last); err != nil {
					return MarkEvidence{}, true, err
				}
			}
			continue
		}
		if err != nil {
			return MarkEvidence{}, false, err
		}
		if entry.Revision > before.last {
			return MarkEvidence{}, true, errors.New("jsstore: marks changed after the opening leader read")
		}
		if key == rolelease.HoldBarrierKey {
			r.invalidate()
			return MarkEvidence{}, false, errors.New("jsstore: a hold of the marks bucket stands")
		}
		entries[key] = entry
	}
	evidence, again, err := r.evidence(ctx, sid, true, entries, MarkOrigin{
		MarksStreamID: before.marksID, FanoutStreamID: reconciled.FanoutStreamID, Generation: reconciled.Generation,
		Minimum: minimum, UpTo: before.last, ReconciledSequence: sequence,
	})
	if err != nil {
		return MarkEvidence{}, again, err
	}
	after, err := r.leaderHistory(ctx)
	if err != nil {
		return MarkEvidence{}, false, err
	}
	if before.marksID != after.marksID {
		r.invalidate()
		return MarkEvidence{}, true, errors.New("jsstore: the marks identity changed during recovery")
	}
	if !before.created.Equal(after.created) {
		r.invalidate()
		return MarkEvidence{}, false, errors.New("jsstore: marks history was replaced during recovery")
	}
	if before.last != after.last || before.messages != after.messages {
		return MarkEvidence{}, true, errors.New("jsstore: marks changed during the leader reads")
	}
	if !r.current(marksFence{marksID: before.marksID, created: before.created, epoch: epoch}) {
		return MarkEvidence{}, true, errors.New("jsstore: another read invalidated mark recovery")
	}
	return evidence, false, nil
}
