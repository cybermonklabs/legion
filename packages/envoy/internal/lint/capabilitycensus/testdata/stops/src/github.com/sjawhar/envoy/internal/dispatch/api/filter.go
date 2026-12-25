package api

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

// stampOrSkip skips the lock refusal of the store's Stamp, a route stop it reaches through
// stampOnce: its test of LockedError, whose 409 a refusal beneath the stop carries, is an item of
// the stop Census.Held does not pin, and its test of ForeignError, whose 403 no refusal beneath
// the stop carries, is none.
func (s *server) stampOrSkip(name string) error {
	err := s.stampOnce(name)
	var held *plantstore.LockedError
	if errors.As(err, &held) {
		return nil
	}
	var foreign *plantstore.ForeignError
	if errors.As(err, &foreign) {
		return nil
	}
	return err
}

func (s *server) stampOnce(name string) error {
	return s.store.Stamp(name)
}
