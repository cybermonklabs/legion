package fanouttest

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// CheckpointPhaseBound records a relay mark known to precede a recorded harness phase.
// It is a relay observation bound, never a stored timestamp.
type CheckpointPhaseBound struct {
	Mark  int       `json:"relay_mark"`
	At    time.Time `json:"at"`
	Phase string    `json:"phase"`
}

// CheckpointFrontierEvidence separates observed raw deliveries from accepted-body evidence.
// Route is "raw-delivery" or "accepted-request"; Interval is "protected", "uncertain" or "post-cutoff".
type CheckpointFrontierEvidence struct {
	Route      string                        `json:"evidence_route"`
	Interval   string                        `json:"interval"`
	Basis      string                        `json:"interval_basis"`
	Origin     CheckpointOrigin              `json:"origin"`
	Raw        *RawWrite                     `json:"raw_delivery,omitempty"`
	PhaseBound *CheckpointPhaseBound         `json:"phase_bound,omitempty"`
	AckRead    int                           `json:"ack_read_position"`
	AckReadAt  time.Time                     `json:"ack_read_at"`
	Checkpoint listenerwire.FanoutCheckpoint `json:"checkpoint"`
}

// ClassifyCheckpointEvidence decodes an accepted checkpoint origin's complete body and classifies
// its interval relative to ended using real raw StoredAt when present or one-sided relay bounds.
// No stored time or consumer delivery is inferred when raw is nil.
func ClassifyCheckpointEvidence(origin CheckpointOrigin, raw *RawWrite, phase *CheckpointPhaseBound, ended time.Time) (CheckpointFrontierEvidence, error) {
	if ended.IsZero() {
		return CheckpointFrontierEvidence{}, fmt.Errorf("exact ended cutoff is unset")
	}
	if !origin.accepted || origin.Stream == "" || origin.StreamSequence == 0 || origin.Request.Subject == "" {
		return CheckpointFrontierEvidence{}, fmt.Errorf("incomplete checkpoint origin: %+v", origin)
	}
	acceptance := origin.Acceptance
	ack, err := AcceptedAck(acceptance)
	if err != nil {
		return CheckpointFrontierEvidence{}, fmt.Errorf("accepted checkpoint origin lacks paired acknowledgement: %w", err)
	}
	if ack.Stream != origin.Stream || ack.Sequence < origin.StreamSequence || len(origin.BatchMembers) == 0 && ack.Sequence != origin.StreamSequence {
		return CheckpointFrontierEvidence{}, fmt.Errorf("checkpoint origin %s/%d disagrees with acknowledgement %+v", origin.Stream, origin.StreamSequence, ack)
	}
	reply, err := PairedReply(acceptance)
	if err != nil {
		return CheckpointFrontierEvidence{}, err
	}
	header, err := WireHeaders(origin.Request.Header)
	if err != nil {
		return CheckpointFrontierEvidence{}, err
	}
	if header["kv-operation"] != "" {
		return CheckpointFrontierEvidence{}, fmt.Errorf("checkpoint origin %s/%d carries key operation %q", origin.Stream, origin.StreamSequence, header["kv-operation"])
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](origin.Request.Data)
	if err != nil {
		return CheckpointFrontierEvidence{}, fmt.Errorf("decode accepted checkpoint %s/%d: %w", origin.Stream, origin.StreamSequence, err)
	}
	out := CheckpointFrontierEvidence{
		Origin:     origin,
		PhaseBound: phase,
		AckRead:    reply.Read,
		AckReadAt:  reply.ReadAt,
		Checkpoint: checkpoint,
	}
	if raw != nil {
		if err := MatchRawCheckpoint(*raw, origin); err != nil {
			return CheckpointFrontierEvidence{}, err
		}
		if raw.StoredAt.IsZero() {
			return CheckpointFrontierEvidence{}, fmt.Errorf("matched raw checkpoint %s/%d has no stored timestamp", raw.Stream, raw.StreamSequence)
		}
		copied := *raw
		out.Route = "raw-delivery"
		out.Basis = "actual-raw-stored-time"
		out.Raw = &copied
		if raw.StoredAt.Before(ended) {
			out.Interval = "protected"
		} else {
			out.Interval = "post-cutoff"
		}
		return out, nil
	}
	out.Route = "accepted-request"
	if !reply.ReadAt.IsZero() && reply.ReadAt.Before(ended) {
		out.Basis = "committing-reply-before-ended"
		out.Interval = "protected"
		return out, nil
	}
	if phase != nil && !phase.At.IsZero() && phase.At.Before(ended) && phase.Mark > 0 && reply.Read < phase.Mark {
		out.Basis = "awaited-phase-before-ended"
		out.Interval = "protected"
		return out, nil
	}
	if !origin.Request.WroteAt.IsZero() && !origin.Request.WroteAt.Before(ended) {
		out.Basis = "member-request-at-or-after-ended"
		out.Interval = "post-cutoff"
		return out, nil
	}
	out.Interval = "uncertain"
	out.Basis = "unresolved-relative-to-ended"
	return out, nil
}

// CheckCheckpointFrontier enforces the ninth frontier obligation on protected and uncertain
// checkpoint evidence without letting witness headers, restart labels or source sequence exempt it.
// Post-cutoff records and member-request lower bounds are retained outside that assertion.
func CheckCheckpointFrontier(evidence CheckpointFrontierEvidence, firstFrontier, retirementStored time.Time) error {
	switch evidence.Interval {
	case "post-cutoff":
		return nil
	case "protected", "uncertain":
	default:
		return fmt.Errorf("unknown checkpoint evidence interval %q for %s/%d", evidence.Interval, evidence.Origin.Stream, evidence.Origin.StreamSequence)
	}
	prefix := fmt.Sprintf("checkpoint %s/%d route=%s interval=%s source=%d", evidence.Origin.Stream, evidence.Origin.StreamSequence, evidence.Route, evidence.Interval, evidence.Checkpoint.SourceSeq)
	if evidence.Checkpoint.EndsFrontierAt.IsZero() {
		if evidence.Interval == "uncertain" {
			return fmt.Errorf("incomplete temporal evidence: %s carries no frontier and its interval membership relative to ended is unproved", prefix)
		}
		return fmt.Errorf("%s carries no frontier while a hold stood", prefix)
	}
	if firstFrontier.IsZero() {
		if !retirementStored.IsZero() && evidence.Checkpoint.EndsFrontierAt.After(retirementStored) {
			if evidence.Interval == "uncertain" {
				return fmt.Errorf("incomplete temporal evidence: %s carries frontier %s after retirement stored %s with unproved interval membership", prefix, evidence.Checkpoint.EndsFrontierAt.Format(time.RFC3339Nano), retirementStored.Format(time.RFC3339Nano))
			}
			return fmt.Errorf("%s set frontier %s after retirement stored %s", prefix, evidence.Checkpoint.EndsFrontierAt.Format(time.RFC3339Nano), retirementStored.Format(time.RFC3339Nano))
		}
		return nil
	}
	if !evidence.Checkpoint.EndsFrontierAt.Equal(firstFrontier) {
		if evidence.Interval == "uncertain" {
			return fmt.Errorf("incomplete temporal evidence: %s carries frontier %s (want %s) with unproved interval membership", prefix, evidence.Checkpoint.EndsFrontierAt.Format(time.RFC3339Nano), firstFrontier.Format(time.RFC3339Nano))
		}
		return fmt.Errorf("%s carries frontier %s, want first activation's %s kept", prefix, evidence.Checkpoint.EndsFrontierAt.Format(time.RFC3339Nano), firstFrontier.Format(time.RFC3339Nano))
	}
	return nil
}
