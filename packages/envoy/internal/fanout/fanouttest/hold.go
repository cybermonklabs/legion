package fanouttest

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// syncHold makes each synced write wait before it starts: those of the functions that it runs, and those of
// each process that they start, to its end. A write that waits gives its disk nothing to do.
type syncHold struct {
	wait   atomic.Int64
	failed atomic.Pointer[error]
}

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
			err = errors.Join(do(), h.failure())
		}
		done <- err
	}()
	return <-done
}

// heldWrites are the synced writes that a kernel holds. next says false where none came for a while, and is
// io.EOF once no process is left whose writes it holds.
type heldWrites interface {
	next() (call uint64, came bool, err error)
	letRun(call uint64) error
}

// answer ends where a write can't be let run. The kernel then fails each write that it still holds, so nothing
// waits for good.
func (h *syncHold) answer(writes heldWrites) {
	var held sync.WaitGroup
	defer held.Wait()
	for h.failure() == nil {
		call, came, err := writes.next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			h.fail(fmt.Errorf("take the next synced write that the kernel holds: %w", err))
			return
		}
		if !came {
			continue
		}
		held.Go(func() {
			time.Sleep(time.Duration(h.wait.Load()))
			err := writes.letRun(call)
			for errors.Is(err, syscall.EINTR) {
				err = writes.letRun(call)
			}
			if callerIsGone := errors.Is(err, syscall.ENOENT); err != nil && !callerIsGone {
				h.fail(fmt.Errorf("let a synced write run that the kernel held: %w", err))
			}
		})
	}
}

func (h *syncHold) fail(err error) { h.failed.CompareAndSwap(nil, &err) }

// failure is why the hold ended before the processes whose writes it held.
func (h *syncHold) failure() error {
	if err := h.failed.Load(); err != nil {
		return *err
	}
	return nil
}
