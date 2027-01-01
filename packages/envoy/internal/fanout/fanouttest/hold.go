package fanouttest

import (
	"runtime"
	"sync/atomic"
)

// syncHold makes each synced write wait before it starts: those of the functions that it runs, and those of
// each process that they start, to its end. A write that waits gives its disk nothing to do.
type syncHold struct{ wait atomic.Int64 }

// run runs do on a thread of its own, which ends with it: what holds a thread's writes cannot be taken off it.
func (h *syncHold) run(do func() error) error {
	if h == nil {
		return do()
	}
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		err := h.take()
		if err == nil {
			err = do()
		}
		done <- err
	}()
	return <-done
}
