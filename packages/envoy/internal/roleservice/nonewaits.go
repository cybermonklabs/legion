package roleservice

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// tellNoneWaits tells the owner of a suspended session that no message waits for it. Each telling of
// one mark has the same id, so the owner's lane keeps it once.
func (e *Engine) tellNoneWaits(ctx context.Context, session string, mark rolelease.Mark) error {
	message := native.NoneWaits{Session: session, Actor: mark.Actor, BindingGeneration: mark.Binding, N: mark.Number}
	body, err := native.EncodeLaneMessage(native.LaneMessage{NoneWaits: &message})
	if err != nil {
		return fmt.Errorf("tell the owner of %s that no mail waits: %w", session, err)
	}
	key, err := e.wakeKey(ctx)
	if err != nil {
		return fmt.Errorf("tell the owner of %s that no mail waits: %w", session, err)
	}
	return e.stores.Notices.Store(ctx, mark.Lane, native.NoneWaitsMsgID(key, mark.Lane, message), body)
}
