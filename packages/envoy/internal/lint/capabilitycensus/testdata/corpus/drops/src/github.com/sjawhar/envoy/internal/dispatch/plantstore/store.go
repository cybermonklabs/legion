// Package plantstore holds a Drops stop on a function of another package.
package plantstore

type ForeignError struct{ Project string }

func (e *ForeignError) Error() string { return e.Project }

type Store struct{}

// corpus: drops/other-package
func (s *Store) Settle(text string) error {
	if text == "" {
		return &ForeignError{Project: text}
	}
	return nil
}
