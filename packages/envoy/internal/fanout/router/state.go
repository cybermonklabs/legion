package router

import (
	"context"

	"github.com/sjawhar/envoy/listenerwire"
)

type routingChange struct {
	seq   uint64
	key   string
	value []byte
}

// Each intermediate batch checkpoints its last head. A crash between batches
// therefore recovers a view at exactly that checkpoint, never a partial future view.
func (r *Router) commitView(ctx context.Context, through uint64, checkpoint listenerwire.FanoutCheckpoint) error {
	for len(r.viewChanges) > 0 && r.viewChanges[0].seq <= through {
		changed := map[string][]byte{}
		n := 0
		for n < len(r.viewChanges) && r.viewChanges[n].seq <= through {
			change := r.viewChanges[n]
			if _, exists := changed[change.key]; !exists && len(changed) == 999 {
				break
			}
			changed[change.key] = change.value
			n++
		}
		checkpoint.SourceSeq = r.viewChanges[n-1].seq
		if err := r.owner.Advance(ctx, checkpoint, changed); err != nil {
			return err
		}
		if err := r.owner.Checkpoint(ctx); err != nil {
			return err
		}
		r.committed = checkpoint.SourceSeq
		clear(r.viewChanges[:n])
		r.viewChanges = r.viewChanges[n:]
	}
	checkpoint.SourceSeq = through
	return r.owner.Advance(ctx, checkpoint, nil)
}
