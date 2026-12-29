//go:build !testhooks

package docs

// DisableAwarenessOutageRenewalForTest is unavailable without the testhooks build tag.
func (s *Service) DisableAwarenessOutageRenewalForTest() error {
	return ErrTestHooksOff
}

func (s *Service) awarenessOutageRenewalEnabled() bool { return true }
