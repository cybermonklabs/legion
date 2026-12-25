// Package plantstore holds the entries the judges name at-call.
package plantstore

type LockedError struct{ Holder string }

func (e *LockedError) Error() string { return e.Holder }

type ForeignError struct{ Project string }

func (e *ForeignError) Error() string { return e.Project }

type Store struct{ locked bool }

// corpus: atcall/admitted
func (s *Store) Hold(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}

// corpus: atcall/new-refusal-beneath
func (s *Store) Stamp(name string) error {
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

// corpus: atcall/result-dropped
func (s *Store) Mark(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}

// corpus: atcall/dropped-one-up
func (s *Store) Seal(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}

func (s *Store) Lock(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}

func (s *Store) Note(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}

// corpus: atcall/second-judge-misses-a-rule
func (s *Store) Close(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}

// corpus: atcall/admitted-each-judge-names-the-rule
func (s *Store) Reopen(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}

// corpus: atcall/unpaired-judge-held-to-every-rule
func (s *Store) Archive(name string) error {
	if s.locked {
		return &LockedError{Holder: name}
	}
	return nil
}
