// Package plantstore holds the entry a route stop names, which refuses once in its own body and
// once beneath it where Census.Held pins its own refusal alone, the entry a judge names at-call,
// beneath which a 403 is made that Census.Held does not pin, and two Drops stops (Sweep, SweepAll).
package plantstore

type LockedError struct{ Holder string }

func (e *LockedError) Error() string { return e.Holder }

type ForeignError struct{ Project string }

func (e *ForeignError) Error() string { return e.Project }

type Store struct{ locked bool }

func (s *Store) Stamp(name string) error {
	if err := locked(s.locked, name); err != nil {
		return err
	}
	if name == "" {
		return &LockedError{Holder: "stamp"}
	}
	return nil
}

func locked(is bool, name string) error {
	if is {
		return &LockedError{Holder: name}
	}
	return nil
}

func (s *Store) Hold(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return foreign(name)
}

func foreign(name string) error {
	if name == "foreign" {
		return &ForeignError{Project: name}
	}
	return nil
}

// Sweep drops the lock refusal of each name it meets and answers how many it swept: a Drops stop
// of another package whose signature, which the summary records, carries no error out.
func (s *Store) Sweep(names []string) int {
	swept := 0
	for _, name := range names {
		if err := locked(s.locked, name); err != nil {
			continue
		}
		swept++
	}
	return swept
}

// SweepAll sweeps as Sweep does and answers the first lock refusal it met: a Drops stop of another
// package whose error result carries a refusal out.
func (s *Store) SweepAll(names []string) (int, error) {
	var first error
	swept := 0
	for _, name := range names {
		if err := locked(s.locked, name); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		swept++
	}
	return swept, first
}
