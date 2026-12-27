package scan

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
)

// ProcessKey is the process key an answer is keyed by where wake-key does not read.
var ProcessKey = processKey

// ActivateGuardedBy is Activate with the partition's start guard probing on guard, in place of the
// storage connection, on which the reconcile reads the mark stores' identities with the same request.
func ActivateGuardedBy(ctx context.Context, conn *nats.Conn, guard *bus.Client, cfg Config, partition uint32) (*Partition, error) {
	a, err := Contend(ctx, conn, cfg, partition)
	if err != nil {
		return nil, err
	}
	l := a.p.marks
	l.guard = store.NewStartGuard(guard, l.cfg.Setting, a.p.clock, a.p.log)
	p, err := a.activate(ctx)
	if err != nil {
		a.Close()
		return nil, err
	}
	return p, nil
}

// SetMarkView posts v as session sid's view on p's views hand-off, with SetPending at pending where
// it names one, as a start's or takeover's reconcile posts a written-back view.
func (p *Partition) SetMarkView(sid string, v protocol.MarkView, pending *protocol.Position) {
	p.marks.post(viewChange{sid: sid, set: true, view: v, pending: pending})
}
