package listenerwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"
)

// WakeRecordGenerationMetadata identifies the activation that created a project wake durable.
const WakeRecordGenerationMetadata = "envoy.wake_record_generation"

// WakeTrustRecord names the first trusted sequence boundary for a project's wake reader.
// A replacement after a stream rollback names the capture it supersedes.
type WakeTrustRecord struct {
	Project          string               `json:"project"`
	Stream           string               `json:"stream"`
	StreamID         string               `json:"envoy_stream_id"`
	Sequence         uint64               `json:"last_sequence"`
	Private          bool                 `json:"private"`
	RecordGeneration int64                `json:"record_generation,omitempty"`
	Supersedes       *WakeTrustSupersedes `json:"supersedes,omitempty"`
}

// WakeTrustSupersedes records the observation authorizing a lower boundary on the same stream.
type WakeTrustSupersedes struct {
	Generation      int64     `json:"generation"`
	BoundarySeq     uint64    `json:"boundary_seq"`
	ObservedLastSeq uint64    `json:"observed_last_seq"`
	ReadAt          time.Time `json:"read_at"`
	Reason          string    `json:"reason"`
}

// ReadWakeTrustRecord reads the retained record without consulting the broker. A record without a
// generation is generation 1; a later generation must carry the complete rollback observation.
func ReadWakeTrustRecord(r io.Reader) (WakeTrustRecord, error) {
	const maxBytes = 8192
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return WakeTrustRecord{}, err
	}
	if len(data) > maxBytes {
		return WakeTrustRecord{}, errors.New("wake trust record is too large")
	}
	var wire struct {
		WakeTrustRecord
		Sequence         *uint64         `json:"last_sequence"`
		Private          *bool           `json:"private"`
		RecordGeneration json.RawMessage `json:"record_generation"`
		Supersedes       json.RawMessage `json:"supersedes"`
	}
	if err := decodeWakeTrustObject(data, &wire); err != nil {
		return WakeTrustRecord{}, err
	}
	if wire.Sequence == nil || wire.Private == nil {
		return WakeTrustRecord{}, errors.New("wake trust record needs last_sequence and private")
	}
	out := wire.WakeTrustRecord
	out.Sequence, out.Private = *wire.Sequence, *wire.Private
	if out.Project == "" || out.Stream == "" || out.StreamID == "" || out.Sequence >= math.MaxInt64 {
		return WakeTrustRecord{}, errors.New("wake trust record needs a project, stream, stream identity and a representable boundary")
	}
	out.RecordGeneration = 1
	if wire.RecordGeneration != nil {
		var generation int64
		if err := json.Unmarshal(wire.RecordGeneration, &generation); err != nil || generation < 1 {
			return WakeTrustRecord{}, errors.New("wake trust record_generation must be a positive integer")
		}
		out.RecordGeneration = generation
	}
	if out.RecordGeneration == 1 {
		if wire.Supersedes != nil {
			return WakeTrustRecord{}, errors.New("wake trust generation 1 cannot supersede a record")
		}
		return out, nil
	}
	var proof struct {
		Generation      *int64     `json:"generation"`
		BoundarySeq     *uint64    `json:"boundary_seq"`
		ObservedLastSeq *uint64    `json:"observed_last_seq"`
		ReadAt          *time.Time `json:"read_at"`
		Reason          string     `json:"reason"`
	}
	if err := decodeWakeTrustObject(wire.Supersedes, &proof); err != nil {
		return WakeTrustRecord{}, errors.New("wake trust supersedes must be a complete rollback observation")
	}
	if proof.Generation == nil || *proof.Generation != out.RecordGeneration-1 ||
		proof.BoundarySeq == nil || *proof.BoundarySeq >= math.MaxInt64 ||
		proof.ObservedLastSeq == nil || *proof.ObservedLastSeq != out.Sequence || out.Sequence >= *proof.BoundarySeq ||
		proof.ReadAt == nil || proof.ReadAt.IsZero() || proof.Reason != "stream-rollback" {
		return WakeTrustRecord{}, errors.New("wake trust supersedes must name the prior generation and a captured tail below its boundary")
	}
	out.Supersedes = &WakeTrustSupersedes{Generation: *proof.Generation, BoundarySeq: *proof.BoundarySeq,
		ObservedLastSeq: *proof.ObservedLastSeq, ReadAt: proof.ReadAt.UTC(), Reason: proof.Reason}
	return out, nil
}

func decodeWakeTrustObject(data []byte, value any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("wake trust file must contain one JSON object")
	}
	return nil
}
