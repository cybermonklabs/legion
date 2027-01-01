//go:build !testhooks

package events

type horizonHooks struct{}

func (horizonHooks) afterObservationBoundaryForTest() {}
func (horizonHooks) afterObservationParkedForTest()   {}
func (horizonHooks) afterObservationStartedForTest()  {}
func (horizonHooks) beforeOwnRunAwaitedForTest()      {}
