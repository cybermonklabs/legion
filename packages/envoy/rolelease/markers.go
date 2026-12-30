package rolelease

import (
	"fmt"
	"time"
)

// MarkerCheckpointVersion is the version of the collection checkpoint's form.
const MarkerCheckpointVersion = 1

const markerCheckpointKind = "marker_collection_checkpoint"

// MarkerCollectionCheckpoint is a bucket's marker collection checkpoint, at markers.<generation> in
// envoy_role_leases and at the reserved markers in envoy_role_succession: its bucket's name, the
// holder generation, the stream identity and created time of the history it describes, and
// Frontier, the exclusive end of a completely scanned and purged range. A checkpoint that does not
// decode gives no frontier and permits no purge, no skipped range and no rewrite.
type MarkerCollectionCheckpoint struct {
	Bucket        string
	Generation    uint64
	StreamID      string
	StreamCreated time.Time
	Frontier      uint64
}

// MarkerCheckpointStream is a fresh leader observation of a bucket stream's history and sequence
// bounds for the current serving attempt. FirstSequence is positive and at most LastSequence + 1.
// The empty stream starts at FirstSequence 1 and LastSequence 0.
type MarkerCheckpointStream struct {
	StreamID      string
	StreamCreated time.Time
	FirstSequence uint64
	LastSequence  uint64
}

type markerCheckpointWire struct {
	Kind          *string `json:"kind,omitzero"`
	Version       *uint64 `json:"version,omitzero"`
	Bucket        *string `json:"bucket,omitzero"`
	Generation    *uint64 `json:"generation,omitzero"`
	StreamID      *string `json:"stream_id,omitzero"`
	StreamCreated *string `json:"stream_created,omitzero"`
	Frontier      *uint64 `json:"frontier,omitzero"`
}

// EncodeMarkerCollectionCheckpoint encodes the checkpoint stored at key. It refuses a checkpoint
// that DecodeMarkerCollectionCheckpoint would refuse.
func EncodeMarkerCollectionCheckpoint(key string, checkpoint MarkerCollectionCheckpoint) ([]byte, error) {
	data, err := encodeCanonical(markerCheckpointWire{
		Kind:          new(markerCheckpointKind),
		Version:       new(uint64(MarkerCheckpointVersion)),
		Bucket:        new(checkpoint.Bucket),
		Generation:    new(checkpoint.Generation),
		StreamID:      new(checkpoint.StreamID),
		StreamCreated: new(formatFixedTime(checkpoint.StreamCreated)),
		Frontier:      new(checkpoint.Frontier),
	})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeMarkerCollectionCheckpoint(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeMarkerCollectionCheckpoint strictly decodes the checkpoint stored at key, markers.<generation>
// of the lease bucket or markers of the succession bucket. Key and body agree on the bucket and, in
// the lease bucket, on the generation.
func DecodeMarkerCollectionCheckpoint(key string, data []byte) (MarkerCollectionCheckpoint, error) {
	info, err := keyOf(KindMarkerCheckpoint, key)
	if err != nil {
		return MarkerCollectionCheckpoint{}, err
	}
	bucket, keyGeneration := info.Bucket, info.Generation
	var wire markerCheckpointWire
	if err := decodeStrict(KindMarkerCheckpoint, key, data, &wire); err != nil {
		return MarkerCollectionCheckpoint{}, err
	}
	c := recordCheck{kind: KindMarkerCheckpoint, key: key}
	if kind := c.text("kind", wire.Kind); c.err == nil && kind != markerCheckpointKind {
		c.fail("member \"kind\" is %q, not %s", kind, markerCheckpointKind)
	}
	if version := c.counter("version", wire.Version, 0); c.err == nil && version != MarkerCheckpointVersion {
		c.fail("member \"version\" is %d, not %d", version, MarkerCheckpointVersion)
	}
	checkpoint := MarkerCollectionCheckpoint{
		Bucket:        c.text("bucket", wire.Bucket),
		Generation:    c.generation("generation", wire.Generation),
		StreamID:      c.stream("stream_id", wire.StreamID),
		StreamCreated: c.time("stream_created", wire.StreamCreated),
		Frontier:      c.counter("frontier", wire.Frontier, 1),
	}
	switch {
	case c.err != nil:
	case checkpoint.Bucket != bucket:
		c.fail("member \"bucket\" is %q, and the key is %s's", checkpoint.Bucket, bucket)
	case keyGeneration != 0 && checkpoint.Generation != keyGeneration:
		c.fail("member \"generation\" is %d, and the key's generation %d", checkpoint.Generation, keyGeneration)
	}
	if c.err != nil {
		return MarkerCollectionCheckpoint{}, c.err
	}
	return checkpoint, nil
}

// BeginMarkerCheckpoint validates the current serving attempt's leader stream observation and the
// generation, which must match any generation in key. It strictly decodes any present checkpoint.
// A missing checkpoint, a different generation or stream history, or a frontier above LastSequence
// starts at FirstSequence. Otherwise it retains the stored frontier, including below FirstSequence.
// It always describes a create or revision-conditioned update, even at an unchanged frontier.
// Only a successful store acknowledgment supplies a sequence for the collector's age sample.
func BeginMarkerCheckpoint(key string, read KeyRead, generation uint64, stream MarkerCheckpointStream) (MarkerCollectionCheckpoint, Batch, error) {
	info, err := keyOf(KindMarkerCheckpoint, key)
	if err != nil {
		return MarkerCollectionCheckpoint{}, Batch{}, err
	}
	c := recordCheck{kind: KindMarkerCheckpoint, key: key}
	c.generation("generation", &generation)
	c.stream("stream_id", &stream.StreamID)
	c.counter("first_sequence", &stream.FirstSequence, 1)
	c.counter("last_sequence", &stream.LastSequence, 0)
	switch {
	case c.err != nil:
	case info.Generation != 0 && generation != info.Generation:
		c.fail("generation %d does not match the key's generation %d", generation, info.Generation)
	case !RecordTime(stream.StreamCreated).valid():
		c.fail("stream created time %s is not a time from 1970 to 9999", stream.StreamCreated)
	case stream.FirstSequence > stream.LastSequence+1:
		c.fail("first sequence %d exceeds last sequence %d plus one", stream.FirstSequence, stream.LastSequence)
	}
	if c.err != nil {
		return MarkerCollectionCheckpoint{}, Batch{}, c.err
	}
	stored, present := read.value()
	var prior MarkerCollectionCheckpoint
	if present {
		prior, err = DecodeMarkerCollectionCheckpoint(key, stored)
		if err != nil {
			return MarkerCollectionCheckpoint{}, Batch{}, err
		}
	}
	checkpoint := MarkerCollectionCheckpoint{
		Bucket:        info.Bucket,
		Generation:    generation,
		StreamID:      stream.StreamID,
		StreamCreated: stream.StreamCreated.UTC(),
		Frontier:      stream.FirstSequence,
	}
	if present && prior.Generation == generation && prior.StreamID == stream.StreamID &&
		prior.StreamCreated.Equal(stream.StreamCreated) && prior.Frontier <= stream.LastSequence {
		checkpoint.Frontier = prior.Frontier
	}
	value, err := EncodeMarkerCollectionCheckpoint(key, checkpoint)
	if err != nil {
		return MarkerCollectionCheckpoint{}, Batch{}, err
	}
	op := CreateOp(key, value)
	if present {
		op = UpdateOp(key, value, read.Entry.Revision)
	}
	return checkpoint, NewBatch(info.Bucket, []WriteKind{WriteMarkerCheckpoint}, op), nil
}

// AdvanceMarkerCheckpoint describes a pass's write of the marker collection checkpoint next at
// key, from read, the checkpoint as the pass read it: a create where read holds no value, and an
// update at the revision read otherwise. It writes nothing where read already holds next's
// frontier of the same generation and stream history. It refuses a read value that does not decode,
// so no pass rewrites a malformed checkpoint, or lowers a frontier of the same generation and history.
// The write is outside the registry of write kinds: a refused one leaves the earlier checkpoint to
// the next pass.
func AdvanceMarkerCheckpoint(key string, read KeyRead, next MarkerCollectionCheckpoint) (*Batch, error) {
	info, err := keyOf(KindMarkerCheckpoint, key)
	if err != nil {
		return nil, err
	}
	value, err := EncodeMarkerCollectionCheckpoint(key, next)
	if err != nil {
		return nil, err
	}
	op := CreateOp(key, value)
	if stored, ok := read.value(); ok {
		prior, err := DecodeMarkerCollectionCheckpoint(key, stored)
		if err != nil {
			return nil, err
		}
		if prior.Generation == next.Generation && prior.StreamID == next.StreamID && prior.StreamCreated.Equal(next.StreamCreated) {
			switch {
			case next.Frontier == prior.Frontier:
				return nil, nil
			case next.Frontier < prior.Frontier:
				return nil, fmt.Errorf("rolelease: the checkpoint at %s would lower its frontier from %d to %d", key, prior.Frontier, next.Frontier)
			}
		}
		op = UpdateOp(key, value, read.Entry.Revision)
	}
	batch := NewBatch(info.Bucket, []WriteKind{WriteMarkerCheckpoint}, op)
	return &batch, nil
}

// RaiseSweepWatermark describes the raise of the role's sweep watermark to through, by one
// compare-and-set on the Active lease read. It writes nothing where the watermark of through's
// stream identity is already at or above through, and restarts a watermark of another stream
// identity at through. The raise is outside the registry of write kinds: a refused one leaves the
// earlier watermark, and the next pass raises it again from what it reads. An undecided mark refuses it with
// ErrUndecided: no copy of the role may leave under the mark.
func RaiseSweepWatermark(read LeaseRead, through StreamPosition) (*Batch, error) {
	r, err := read.Record()
	if err != nil {
		return nil, err
	}
	a := r.Authority()
	switch {
	case r.Lease.Undecided != nil:
		return nil, fmt.Errorf("%w: %s", ErrUndecided, read.Key)
	case a == nil:
		return nil, fmt.Errorf("rolelease: %s holds no Active lease whose sweep watermark could rise", read.Key)
	case a.SweepWatermarkFor(through.StreamID) >= through.Sequence:
		return nil, nil
	}
	raised := a.clone()
	raised.SweepWatermark = &through
	return r.write(WriteSweepWatermark, r.with(raised))
}
