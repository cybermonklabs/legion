//go:build !(editorengine && cgo && linux)

package editorengine

import "context"

// CallTimed answers ErrUnavailable.
func (*Engine) CallTimed(context.Context, []byte) (string, Timing, error) {
	return "", Timing{}, ErrUnavailable
}

// Profile answers ErrUnavailable.
func (*Engine) Profile(func()) ([]Line, error) { return nil, ErrUnavailable }
