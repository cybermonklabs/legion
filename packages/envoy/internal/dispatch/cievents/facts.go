package cievents

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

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

type rowFacts struct {
	FirstStoredAt                   time.Time
	FirstDeliveryAt, LastDeliveryAt *time.Time
	LastMessageAt                   time.Time
	ReadAt                          *time.Time
	ReadStatus                      *int32
	ReadPhase                       *string
	OKReadAt                        *time.Time
	StreamSeq, StreamEpoch          int64
	Delivery                        string
}

func (m laneFacts) newRowFacts() rowFacts {
	return rowFacts{FirstStoredAt: m.publishedAt, LastMessageAt: m.publishedAt}
}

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

func (m laneFacts) observed() (epoch, seq int64) {
	if m.read != nil {
		return m.read.BoundaryEpoch, int64(m.read.Boundary)
	}
	return m.epoch, m.seq
}

func (m laneFacts) observedAt() time.Time {
	if m.read != nil {
		return m.readAt
	}
	return m.publishedAt
}

func (m laneFacts) observe(f *rowFacts, back bool) {
	epoch, seq := m.observed()
	if back || positionAfter(epoch, seq, f.StreamEpoch, f.StreamSeq) {
		f.StreamEpoch, f.StreamSeq, f.Delivery = epoch, seq, m.claim
	}
}

func (m laneFacts) readsAfterMarker(f rowFacts) bool {
	return m.read != nil && positionAtOrBefore(f.StreamEpoch, f.StreamSeq, m.read.BoundaryEpoch, int64(m.read.Boundary))
}
