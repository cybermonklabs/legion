package parttest

import (
	"sync"
	"testing"
)

// NewRelease returns a channel that the second result closes, or the end of the test does.
func NewRelease(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return ch, release
}
