//go:build !cgo

package mdengine

import "errors"

// ErrNoEngine is what every call answers in a build without cgo, which links no V8.
var ErrNoEngine = errors.New("mdengine: this binary was built with CGO_ENABLED=0 and holds no Markdown engine")

// Eval answers ErrNoEngine.
func Eval(string) (string, error) {
	return "", ErrNoEngine
}
