package scan

import "github.com/sjawhar/envoy/internal/fanout/protocol"

// ProcessKey is the process key an answer is keyed by where wake-key does not read.
var ProcessKey = processKey

// SetMarkView posts v as session sid's view on p's views hand-off, with SetPending at pending where
// it names one, as a start's or takeover's reconcile posts a written-back view.
func (p *Partition) SetMarkView(sid string, v protocol.MarkView, pending *protocol.Position) {
	p.marks.post(viewChange{sid: sid, set: true, view: v, pending: pending})
}
