//go:build testhooks

package events

type horizonHooks struct {
	afterObservationBoundary func()
	afterObservationParked   func()
	afterObservationStarted  func()
	beforeOwnRunAwaited      func()
}

func (h *horizonHooks) observationBoundaryRead() {
	if h.afterObservationBoundary != nil {
		h.afterObservationBoundary()
	}
}

func (h *horizonHooks) observationParked() {
	if h.afterObservationParked != nil {
		h.afterObservationParked()
	}
}

func (h *horizonHooks) observationStarted() {
	if h.afterObservationStarted != nil {
		h.afterObservationStarted()
	}
}

func (h *horizonHooks) ownRunAwaited() {
	if h.beforeOwnRunAwaited != nil {
		h.beforeOwnRunAwaited()
	}
}
