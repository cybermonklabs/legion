package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const replayTakesAPosition = false

func (r *deliveryRecord) queued(instance *roomCursor, seq uint64, flags queuedClassFlags) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := len(r.delivered) - 1; index >= 0; index-- {
		delivery := &r.delivered[index]
		if delivery.instance == instance && delivery.seq == seq && seq != 0 {
			delivery.queued = &flags
			delivery.contentChanged = flags.contentChanged
			return
		}
	}
}

func (r *classifiedRoom) liveTree(t *testing.T) (*pmdoc.Node, error) {
	t.Helper()
	return r.service.liveTree(r.live(t))
}
