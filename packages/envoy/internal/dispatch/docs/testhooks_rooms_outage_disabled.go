//go:build !testhooks

package docs

func (s *Service) awarenessOutageRenewalEnabled() bool { return true }
