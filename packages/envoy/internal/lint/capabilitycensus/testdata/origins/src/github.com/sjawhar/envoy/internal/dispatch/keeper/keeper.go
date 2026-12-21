// Package keeper stands in for a package of the module that package api calls, which the census
// reads from its summary: a refusal type whose copy a method returns, a call whose arguments are
// another call's results, and a named result a function literal assigns.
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
