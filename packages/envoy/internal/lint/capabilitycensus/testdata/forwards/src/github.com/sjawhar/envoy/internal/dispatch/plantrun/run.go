// Package plantrun stands in for a package of the server that calls a func parameter its caller
// passes (decides.go of package api).
package plantrun

import "errors"

// ErrInvalid is plantrun's own error, which no writer maps.
var ErrInvalid = errors.New("invalid")

// Run runs step and returns its error.
func Run(step func() error) error { return step() }

// Twice hands its step on to Run.
func Twice(step func() error) error { return Run(step) }

// Validate passes Run a literal of its own.
func Validate(kind string) error {
	return Run(func() error {
		if kind == "" {
			return ErrInvalid
		}
		return nil
	})
}
