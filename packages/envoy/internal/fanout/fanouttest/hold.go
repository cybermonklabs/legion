package fanouttest

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"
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

// heldWrites are the synced writes that a kernel holds. next says false once no process is left whose writes
// it holds.
type heldWrites interface {
	next() (call uint64, more bool)
	letRun(call uint64)
}

func (h *syncHold) answer(writes heldWrites) {
	var held sync.WaitGroup
	defer held.Wait()
	for {
		call, more := writes.next()
		if !more {
			return
		}
		held.Go(func() {
			time.Sleep(time.Duration(h.wait.Load()))
			writes.letRun(call)
		})
	}
}
