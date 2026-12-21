// Package keeper stands in for a package of the module that package api calls, read from its
// summary: a refusal type whose copy a method returns, a call whose arguments are another call's
// results, values function literals assign or declare, and a func value's parameter a callee gives.
package keeper

import "errors"

// ErrGone is a sentinel writeHandlerError maps to 404 NOT_FOUND.
var ErrGone = errors.New("gone")

// ErrBadPointer is what BadPointerError unwraps to.
var ErrBadPointer = errors.New("bad pointer")

// BadPointerError is a refusal writeHandlerError maps to 400 INVALID_POINTER.
type BadPointerError struct{ At string }

func (e *BadPointerError) Error() string { return "bad pointer at " + e.At }

func (e *BadPointerError) Unwrap() error { return ErrBadPointer }

// NamedAt is a copy of the refusal naming address, or nil for no address.
func (e *BadPointerError) NamedAt(address string) *BadPointerError {
	if address == "" {
		return nil
	}
	at := *e
	at.At = address
	return &at
}

// Write refuses an empty id with a BadPointerError.
func Write(id string) error {
	if id == "" {
		return &BadPointerError{At: id}
	}
	return nil
}

func load(id string) (string, error) {
	if id == "" {
		return "", ErrGone
	}
	return id, nil
}

func kept(thing string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return thing, nil
}

// Check hands kept load's two results as its arguments.
func Check(id string) error {
	_, err := kept(load(id))
	return err
}

func view(f func()) { f() }

// Viewed returns what a literal it passes view assigns its named result.
func Viewed(id string) (err error) {
	view(func() { _, err = load(id) })
	return err
}

// Kept returns what a literal it passes view keeps from a local the literal declares itself.
func Kept(id string) (failed error) {
	view(func() {
		_, err := load(id)
		failed = err
	})
	return failed
}

// source hands use each item it holds.
type source func(use func(string) error) error

// stored is the source of the one item id.
func stored(id string) source {
	return func(use func(string) error) error { return use(id) }
}

// foldRead hands use the source it builds, as a fold of stored rows hands its caller's function
// the updates it reads.
func foldRead(id string, use func(source) error) error {
	return use(stored(id))
}

// Folded returns what the function it gives foldRead answers, which calls the source foldRead
// builds with a function that loads each item: the source is that function's own parameter.
func Folded(id string) error {
	return foldRead(id, func(items source) error {
		return items(func(item string) error {
			_, err := load(item)
			return err
		})
	})
}
