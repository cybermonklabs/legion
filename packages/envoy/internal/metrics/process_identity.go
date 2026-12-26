package metrics

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/id"
)

type ProcessIdentity struct {
	lifetime string
	start    time.Time
	issued   atomic.Uint64
}

func NewProcessIdentity() *ProcessIdentity {
	return &ProcessIdentity{lifetime: id.New(), start: time.Now().UTC()}
}

type ProcessStamp struct {
	lifetime string
	start    time.Time
	sequence uint64
}

func (p *ProcessIdentity) Issue() ProcessStamp {
	return ProcessStamp{lifetime: p.lifetime, start: p.start, sequence: p.issued.Add(1)}
}

func (p *ProcessIdentity) Snapshot() ProcessStamp {
	return ProcessStamp{lifetime: p.lifetime, start: p.start, sequence: p.issued.Load()}
}

func (s ProcessStamp) Lifetime() string { return s.lifetime }

func (s ProcessStamp) Start() time.Time { return s.start }

func (s ProcessStamp) Sequence() uint64 { return s.sequence }
