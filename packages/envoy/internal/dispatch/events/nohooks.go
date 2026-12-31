//go:build !testhooks

package events

type horizonHooks struct{}

func (horizonHooks) observationBoundaryRead() {}
func (horizonHooks) observationParked()       {}
func (horizonHooks) observationStarted()      {}
func (horizonHooks) ownRunAwaited()           {}
