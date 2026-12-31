//go:build testhooks

package events

type horizonHooks struct {
	afterObservationBoundary func()
	afterObservationParked   func()
	afterObservationStarted  func()
	beforeOwnRunAwaited      func()
}

func (h *horizonHooks) afterObservationBoundaryForTest() {
	if h.afterObservationBoundary != nil {
		h.afterObservationBoundary()
	}
}

func (h *horizonHooks) afterObservationParkedForTest() {
	if h.afterObservationParked != nil {
		h.afterObservationParked()
	}
}

func (h *horizonHooks) afterObservationStartedForTest() {
	if h.afterObservationStarted != nil {
		h.afterObservationStarted()
	}
}

func (h *horizonHooks) beforeOwnRunAwaitedForTest() {
	if h.beforeOwnRunAwaited != nil {
		h.beforeOwnRunAwaited()
	}
}

func (b *Broker) SubscriberCount() int { return b.stream.SubscriberCount() }

func (s *Stream[T]) SubscriberCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subscribers)
}
