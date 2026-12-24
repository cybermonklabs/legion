package rolelease

import (
	"strings"
	"time"
)

// MarkerCheckpointVersion is the version of the collection checkpoint's form.
const MarkerCheckpointVersion = 1

const (
	leasesBucketName      = "envoy_role_leases"
	successionBucketName  = "envoy_role_succession"
	markerCheckpointKind  = "marker_collection_checkpoint"
	successionMarkersKey  = "markers"
	leaseMarkersKeyPrefix = "markers."
)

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

type markerCheckpointWire struct {
	Kind          *string `json:"kind,omitzero"`
	Version       *uint64 `json:"version,omitzero"`
	Bucket        *string `json:"bucket,omitzero"`
	Generation    *uint64 `json:"generation,omitzero"`
	StreamID      *string `json:"stream_id,omitzero"`
	StreamCreated *string `json:"stream_created,omitzero"`
	Frontier      *uint64 `json:"frontier,omitzero"`
}

func markersKey(generation uint64) string { return leaseMarkersKeyPrefix + generationToken(generation) }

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
	bucket, keyGeneration := successionBucketName, uint64(0)
	if key != successionMarkersKey {
		token, found := strings.CutPrefix(key, leaseMarkersKeyPrefix)
		if !found || strings.Contains(token, ".") {
			return MarkerCollectionCheckpoint{}, malformed(KindMarkerCheckpoint, key, "the key is neither markers.<generation> nor markers")
		}
		generation, err := parseGenerationToken(KindMarkerCheckpoint, key, token)
		if err != nil {
			return MarkerCollectionCheckpoint{}, err
		}
		bucket, keyGeneration = leasesBucketName, generation
	}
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
		Generation:    c.counter("generation", wire.Generation, 1),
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
