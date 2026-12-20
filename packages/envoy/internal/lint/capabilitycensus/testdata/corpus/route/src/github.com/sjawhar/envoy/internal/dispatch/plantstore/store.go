// Package plantstore holds the entry a route stop names.
package plantstore

type LockedError struct{ Holder string }

func (e *LockedError) Error() string { return e.Holder }

type Store struct{ locked bool }

// corpus: route/admitted
func (s *Store) Mark(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}
