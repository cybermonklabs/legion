package fanouttest

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

// CheckpointOrigin identifies one accepted write, including a batch-proven witness member.
// StreamSequence is an acknowledgement-derived identity, never a synthesized raw delivery.
type CheckpointOrigin struct {
	Kind           string     `json:"kind"`
	Stream         string     `json:"stream"`
	StreamSequence uint64     `json:"stream_sequence"`
	Request        Exchange   `json:"request"`
	Acceptance     Exchange   `json:"acceptance"`
	BatchMembers   []Exchange `json:"batch_members,omitempty"`
	accepted       bool
}

// RawCheckpointMatch retains the actual delivery and its single explained origin.
type RawCheckpointMatch struct {
	Delivery RawWrite         `json:"delivery"`
	Origin   CheckpointOrigin `json:"origin"`
}

// RawCheckpointCensus accounts for observed deliveries separately from unobserved origins.
// Missing entries do not assert loss, consumer completeness or a product defect.
type RawCheckpointCensus struct {
	Observed    []RawCheckpointMatch `json:"observed"`
	Missing     []CheckpointOrigin   `json:"missing_raw_deliveries"`
	Unexplained []RawWrite           `json:"unexplained_raw_deliveries,omitempty"`
}

// ReconcileRawCheckpoints rejects every unexplained or ambiguous checkpoint delivery in raw
// after the stopped checkpoint. The caller supplies the complete final observed snapshot.
func ReconcileRawCheckpoints(raw []RawWrite, baseline AcquisitionBaseline, origins []CheckpointOrigin) (RawCheckpointCensus, error) {
	var out RawCheckpointCensus
	if baseline.Checkpoint.Stream == "" || baseline.Checkpoint.Subject == "" || baseline.Checkpoint.StreamSequence == 0 {
		return out, fmt.Errorf("raw checkpoint census has no stopped checkpoint boundary")
	}
	var failures []error
	observed := make([]bool, len(origins))
	for _, write := range raw {
		if write.Subject != baseline.Checkpoint.Subject || write.Stream == baseline.Checkpoint.Stream && write.StreamSequence <= baseline.Checkpoint.StreamSequence {
			continue
		}
		match, matches := -1, 0
		for i, origin := range origins {
			if err := MatchRawCheckpoint(write, origin); err != nil {
				continue
			}
			match, matches = i, matches+1
		}
		if matches != 1 {
			failures = append(failures, fmt.Errorf("observed raw checkpoint stream=%s sequence=%d subject=%s has %d explained origins, want exactly one: %+v", write.Stream, write.StreamSequence, write.Subject, matches, write))
			out.Unexplained = append(out.Unexplained, write)
			continue
		}
		observed[match] = true
		out.Observed = append(out.Observed, RawCheckpointMatch{Delivery: write, Origin: origins[match]})
	}
	for i, origin := range origins {
		if !observed[i] {
			out.Missing = append(out.Missing, origin)
		}
	}
	return out, errors.Join(failures...)
}

// MatchRawCheckpoint checks stream sequence, subject, complete body and every request header.
// Server-added stored headers are retained but do not replace an applicable request condition.
func MatchRawCheckpoint(write RawWrite, origin CheckpointOrigin) error {
	if write.Stream != origin.Stream || write.StreamSequence != origin.StreamSequence || write.Subject != origin.Request.Subject || !bytes.Equal(write.Data, origin.Request.Data) {
		return fmt.Errorf("raw checkpoint does not match origin stream=%s sequence=%d subject=%s", origin.Stream, origin.StreamSequence, origin.Request.Subject)
	}
	requestHeader, err := WireHeaders(origin.Request.Header)
	if err != nil {
		return err
	}
	storedHeader := map[string]string{}
	for name, values := range write.Header {
		name = strings.ToLower(name)
		if _, repeated := storedHeader[name]; repeated || len(values) != 1 {
			return fmt.Errorf("raw checkpoint header %s is repeated or has %d values", name, len(values))
		}
		storedHeader[name] = values[0]
	}
	for name, value := range requestHeader {
		if stored, present := storedHeader[name]; !present || stored != value {
			return fmt.Errorf("raw checkpoint header %s=%q, want request value %q", name, storedHeader[name], value)
		}
	}
	return nil
}
