package roleservice

import (
	"context"

	"github.com/sjawhar/envoy/rolelease"
)

// tellNoneWaits tells the owner of a suspended session that no message waits for it.
func (e *Engine) tellNoneWaits(ctx context.Context, session string, mark rolelease.Mark) error {
	return nil
}
