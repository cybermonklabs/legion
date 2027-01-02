//go:build !(editorengine && cgo && linux)

package editorengine

import "context"

// Linked says whether this build holds the editor's code.
const Linked = false

// Engine is the engine of a build without the editor's code.
type Engine struct{}

// New answers ErrUnavailable.
func New(Config) (*Engine, error) { return nil, ErrUnavailable }

// Install answers ErrUnavailable.
func (*Engine) Install([]byte) error { return ErrUnavailable }

// Warm answers ErrUnavailable.
func (*Engine) Warm(context.Context) error { return ErrUnavailable }

// Call answers ErrUnavailable.
func (*Engine) Call(context.Context, []byte) (string, error) { return "", ErrUnavailable }

// Instances is 0.
func (*Engine) Instances() int { return 0 }

// Close does nothing.
func (*Engine) Close() {}
