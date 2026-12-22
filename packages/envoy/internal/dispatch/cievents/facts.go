package cievents

import (
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// laneFacts is what one message tells each row it writes, whatever its kind (plan D3, D7): its
// stream position, publish time and claim; whether it is a GitHub delivery (or its marker, or its
// replay); and, for a repair or backfill answer, its read: the read point (the stream's position
// when the read began), the read time, GitHub's HTTP status, the phase, and whether the answer holds
// the object (200 with a whole body).
type laneFacts struct {
	epoch, seq  int64
	publishedAt time.Time
	claim       string
	delivery    bool

	read       *cievidence.ReadPoint
	readAt     time.Time
	readStatus int32
	readPhase  string
	holds      bool
}

// laneFactsOf is msg's facts: a delivery's, or a repair answer's with its read.
func laneFactsOf(msg Message) laneFacts {
	facts := laneFacts{epoch: msg.StreamEpoch, seq: int64(msg.StreamSeq), publishedAt: msg.PublishedAt.UTC(), claim: clean(msg.ID)}
	if r := msg.Repair; r != nil {
		facts.read = &cievidence.ReadPoint{Boundary: r.Boundary, BoundaryEpoch: r.BoundaryEpoch, ReadAt: r.ReadAt.UTC()}
		facts.readAt, facts.readStatus, facts.readPhase = r.ReadAt.UTC(), int32(r.Status), clean(r.Phase)
		facts.holds = r.Status == 200 && !r.TooLarge && len(r.Body) > 0
	} else {
		facts.delivery = true
	}
	return facts
}

// rowFacts are the facts every row of the record keeps for the repair (plan D7), and the stream
// position of the message whose state it holds with that message's claim (plan D3).
type rowFacts struct {
	FirstStoredAt                   time.Time
	FirstDeliveryAt, LastDeliveryAt *time.Time
	LastMessageAt                   time.Time
	ReadAt                          *time.Time
	ReadStatus                      *int32
	ReadPhase                       *string
	// OKReadAt is the read time of the newest answer GitHub gave 200, which a completion's proof
	// time takes (ci_repair_needs); a later failed read leaves it. Only suites and workflow-run
	// attempts store it, the two kinds whose proof the needs read.
	OKReadAt               *time.Time
	StreamSeq, StreamEpoch int64
	Delivery               string
}

// newRowFacts are the facts of a row the message inserts: first stored and last message at its
// publish time.
func (m laneFacts) newRowFacts() rowFacts {
	return rowFacts{FirstStoredAt: m.publishedAt, LastMessageAt: m.publishedAt}
}

// note writes the message onto f: its publish time as the last message's, a delivery's as the first
// and last delivery's, a read answer's read facts where it is the newer read by read time, and a 200
// answer that holds the object as OKReadAt where it is the newest such read. It
// answers how the message moves the object's gone mark: cleared by a delivery or a 200 answer, set
// by a 404 or 410 to the object's own read (a 404 while minting the token is a failed read), and
// left otherwise (keep).
func (m laneFacts) note(f *rowFacts) (gone, keep bool) {
	f.LastMessageAt = latest(f.LastMessageAt, m.publishedAt)
	keep = true
	if m.delivery {
		f.FirstDeliveryAt = earliestOf(f.FirstDeliveryAt, m.publishedAt)
		f.LastDeliveryAt = latestOf(f.LastDeliveryAt, m.publishedAt)
		gone, keep = false, false
	}
	if m.read != nil && m.holds {
		f.OKReadAt = latestOf(f.OKReadAt, m.readAt)
	}
	if m.read != nil && (f.ReadAt == nil || !m.readAt.Before(*f.ReadAt)) {
		readAt, status := m.readAt, m.readStatus
		f.ReadAt, f.ReadStatus, f.ReadPhase = &readAt, &status, nullText(m.readPhase)
		switch {
		case status == 200:
			gone, keep = false, false
		case (status == 404 || status == 410) && m.readPhase != contracts.RepairPhaseToken:
			gone, keep = true, false
		}
	}
	return gone, keep
}

// observed is the stream position at which the message observed the object: a delivery's own, or a
// read answer's boundary, the stream's position when the read began (plan D3, D19).
func (m laneFacts) observed() (epoch, seq int64) {
	if m.read != nil {
		return m.read.BoundaryEpoch, int64(m.read.Boundary)
	}
	return m.epoch, m.seq
}

// observe moves f's stream position, and its claim with it, to where the message observed the
// object: always where back is true, else only where that is later than the position held.
func (m laneFacts) observe(f *rowFacts, back bool) {
	epoch, seq := m.observed()
	if back || positionAfter(epoch, seq, f.StreamEpoch, f.StreamSeq) {
		f.StreamEpoch, f.StreamSeq, f.Delivery = epoch, seq, m.claim
	}
}

// readsAfterMarker reports whether the message is a read answer begun at or after f's position, the
// marker's while the object is body_omitted: such an answer with a body clears the mark.
func (m laneFacts) readsAfterMarker(f rowFacts) bool {
	return m.read != nil && positionAtOrBefore(f.StreamEpoch, f.StreamSeq, m.read.BoundaryEpoch, int64(m.read.Boundary))
}
