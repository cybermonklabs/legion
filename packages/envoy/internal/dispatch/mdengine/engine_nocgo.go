//go:build !cgo

package mdengine

import "context"

// Available reports whether this build runs the engine.
func Available() bool { return false }

// Engine is the engine of a build without cgo.
type Engine struct{}

// New answers ErrUnavailable.
func New(Config) (*Engine, error) { return nil, ErrUnavailable }

// Install answers ErrUnavailable.
func (*Engine) Install([]byte) error { return ErrUnavailable }

// Warm answers ErrUnavailable.
func (*Engine) Warm(context.Context) error { return ErrUnavailable }

// Call answers ErrUnavailable.
func (*Engine) Call(context.Context, []byte) (string, error) { return "", ErrUnavailable }

// Close does nothing.
func (*Engine) Close() {}
