//go:build testhooks

package conflicts

import (
	"fmt"
	"net/http"
	"time"
)

type workerHooks struct {
	observePut func(k int, kept bool)
	pause      func(req Request)
}

func (h workerHooks) runBeforeBaseEntered(req Request) {
	if h.pause != nil {
		h.pause(req)
	}
}

func (h workerHooks) runAfterPut(k int, kept bool) {
	if h.observePut != nil {
		h.observePut(k, kept)
	}
}

var repackPause func()

var baseMovePause func(base string)

var remergePause func(merge string)

type repositoryHooks struct{}

func (repositoryHooks) runBeforeRepack() {
	if pause := repackPause; pause != nil {
		pause()
	}
}

func (repositoryHooks) runBeforeBaseMove(base string) {
	if pause := baseMovePause; pause != nil {
		pause(base)
	}
}

func (repositoryHooks) runBeforeRemerge(merge string) {
	if pause := remergePause; pause != nil {
		pause(merge)
	}
}

func SetStallBound(h http.Handler, stall time.Duration) error {
	wh, ok := h.(*handler)
	if !ok {
		return fmt.Errorf("%T is not a handler NewHandler or NewUnchangedHandler made", h)
	}
	if stall < time.Second {
		return fmt.Errorf("a stall bound is at least one second, not %s", stall)
	}
	wh.stall = stall
	return nil
}

// PauseConflictWork makes a handler NewHandler made call pause with each conflicts request that has
// answers still to work out, once it has fetched the request's commits and before it
// enters the request's base or works out an answer. The request holds no lock of the repository
// while pause runs, so a base move can land then; its work goes on when pause returns.
func PauseConflictWork(h http.Handler, pause func(req Request)) error {
	wh, ok := h.(*handler)
	if !ok || wh.unchanged {
		return fmt.Errorf("%T is not a handler NewHandler made", h)
	}
	wh.pause = pause
	return nil
}
