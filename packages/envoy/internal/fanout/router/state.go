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

// commitView advances the router's checkpoint to through with every view change at or below it, in
// groups of at most 999 keys, the most one state batch carries beside its checkpoint, each group
// at the sequence of its last change. Owner.Advance commits the pending batch before a group that
// would not fit beside it, so a committed checkpoint never covers a view change it does not carry
// and no view change lands above its checkpoint; the periodic checkpoint commits the rest.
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
		clear(r.viewChanges[:n])
		r.viewChanges = r.viewChanges[n:]
	}
	checkpoint.SourceSeq = through
	return r.owner.Advance(ctx, checkpoint, nil)
}
