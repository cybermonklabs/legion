// Package plantstore refuses beneath an entry of package api in each form a writer maps: a
// package-level error returned, an error type built, a package-level error wrapped, an error whose
// Unwrap returns a mapped one, an error built by a method of an unexported type, and one a package
// beneath it returns.
package plantstore

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/plantdeep"
)

var (
	ErrSealed = errors.New("sealed")
	ErrWords  = errors.New("words")
)

type LockedError struct{ Holder string }

func (e *LockedError) Error() string { return e.Holder }

type WordsError struct{ Words string }

func (e *WordsError) Error() string { return wordsOf(e) }

func wordsOf(e *WordsError) string {
	if e.Words == "" {
		_ = sealed(true)
	}
	return e.Words
}

type SealedWrap struct{ Name string }

func (e SealedWrap) Error() string { return e.Name }

func (e SealedWrap) Unwrap() error { return ErrSealed }

type WiderError struct{ Child string }

func (e *WiderError) Error() string { return e.Child }

type Store struct{ sealed, locked bool }

func (s *Store) Apply(name string) error {
	if err := sealed(s.sealed); err != nil {
		return err
	}
	if err := locked(s.locked, name); err != nil {
		return err
	}
	if err := wrapSealed(name); err != nil {
		return err
	}
	if err := worded(name); err != nil {
		return err
	}
	if err := (pointerCheck{parentAuthorOnly: s.locked, childPublic: s.sealed}).decide(); err != nil {
		return err
	}
	if err := wrapped(name); err != nil {
		return err
	}
	return plantdeep.Check(name)
}

func sealed(is bool) error {
	if is {
		return ErrSealed
	}
	return nil
}

func locked(is bool, name string) error {
	if is {
		return &LockedError{Holder: name}
	}
	return nil
}

func wrapSealed(name string) error {
	if name == "" {
		return fmt.Errorf("apply %s: %w", name, ErrSealed)
	}
	return nil
}

func wrapped(name string) error {
	if name == "wrapped" {
		return SealedWrap{Name: name}
	}
	return nil
}

func worded(name string) error {
	if name == "worded" {
		return &WordsError{Words: name}
	}
	return nil
}

type pointerCheck struct{ parentAuthorOnly, childPublic bool }

func (c pointerCheck) decide() error {
	if c.parentAuthorOnly && c.childPublic {
		return &WiderError{Child: "child"}
	}
	return nil
}

func (s *Store) Stamp(name string) error {
	if name == "" {
		return &LockedError{Holder: "stamp"}
	}
	return nil
}

func (s *Store) Mark() error {
	if s.sealed {
		return ErrSealed
	}
	return nil
}

func (s *Store) Visibility(value string) error {
	if value == "author" {
		return &LockedError{Holder: value}
	}
	return nil
}

func (s *Store) Quiet() error { return nil }

type checker struct{}

func (checker) Check() error { return ErrSealed }

func NewChecker() checker { return checker{} }
