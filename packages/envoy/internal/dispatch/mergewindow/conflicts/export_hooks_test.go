//go:build testhooks

package conflicts

import (
	"net/http"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func PauseRepack(t testing.TB) (reached <-chan struct{}, release func()) {
	t.Helper()
	stopped := make(chan struct{}, 1)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	old := repackPause
	repackPause = func() {
		select {
		case stopped <- struct{}{}:
		default:
		}
		<-gate
	}
	t.Cleanup(func() {
		release()
		repackPause = old
	})
	return stopped, release
}

func PauseBaseMove(t testing.TB, base string) (reached <-chan struct{}, release func()) {
	t.Helper()
	stopped := make(chan struct{}, 1)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	old := baseMovePause
	baseMovePause = func(to string) {
		if to != base {
			return
		}
		select {
		case stopped <- struct{}{}:
		default:
		}
		<-gate
	}
	t.Cleanup(func() {
		release()
		baseMovePause = old
	})
	return stopped, release
}

func PauseRemerge(t testing.TB, merge string) (reached <-chan struct{}, release func()) {
	t.Helper()
	stopped := make(chan struct{}, 1)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	old := remergePause
	remergePause = func(at string) {
		if at != merge {
			return
		}
		select {
		case stopped <- struct{}{}:
		default:
		}
		<-gate
	}
	t.Cleanup(func() {
		release()
		select {
		case <-stopped:
		default:
		}
		remergePause = old
	})
	return stopped, release
}

func NewHandlerOn(gitDir, origin string, parallel int, c clock.Clock, observe func(k int, kept bool)) http.Handler {
	h := newHandler(gitDir, origin, parallel, false)
	h.clock, h.observePut = c, observe
	return h
}
