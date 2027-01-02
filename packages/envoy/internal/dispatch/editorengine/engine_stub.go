//go:build !(editorengine && cgo && linux)

package editorengine

// Started answers ErrUnavailable.
func Started() (string, error) { return "", ErrUnavailable }
