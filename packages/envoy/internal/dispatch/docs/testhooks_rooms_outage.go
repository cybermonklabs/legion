//go:build testhooks

package docs

// DisableAwarenessOutageRenewalForTest stops periodic outage marks alone.
// Call it before room synchronization starts. Connection changes still announce awareness.
func (s *Service) DisableAwarenessOutageRenewalForTest() error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	h.outageRenewalOff = true
	h.mu.Unlock()
	return nil
}

func (s *Service) awarenessOutageRenewalEnabled() bool {
	h := s.hooks
	if h == nil {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.outageRenewalOff
}
