package fanouttest

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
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

// heldWrites are the synced writes that a kernel holds. next waits for one until until, or for as long as it
// takes where that is zero. It is io.EOF once no process is left whose writes the kernel holds.
type heldWrites interface {
	next(until time.Time) (call uint64, came bool, err error)
	letRun(call uint64) error
}

type waitingWrite struct {
	call uint64
	due  time.Time
}

// answer does all its waiting in next. A goroutine and a timer for each write would add milliseconds to it, since
// Go's scheduler wakes an idle program late. It ends where a write can't be let run. The kernel then fails each
// write that it still holds, so nothing waits for good.
func (h *syncHold) answer(writes heldWrites) {
	var waiting []waitingWrite
	for {
		var until time.Time
		if len(waiting) > 0 {
			until = waiting[0].due
		}
		call, came, err := writes.next(until)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			h.fail(fmt.Errorf("take the next synced write that the kernel holds: %w", err))
			return
		}
		if came {
			waiting = append(waiting, waitingWrite{call: call, due: time.Now().Add(time.Duration(h.wait.Load()))})
			slices.SortStableFunc(waiting, func(a, b waitingWrite) int { return a.due.Compare(b.due) })
		}
		for len(waiting) > 0 && !time.Now().Before(waiting[0].due) {
			if err := letRun(writes, waiting[0].call); err != nil {
				h.fail(fmt.Errorf("let a synced write run that the kernel held: %w", err))
				return
			}
			waiting = waiting[1:]
		}
	}
}

// letRun gives an interrupted answer again, since the kernel has not taken it. A call that is no longer there
// needs none.
func letRun(writes heldWrites, call uint64) error {
	err := writes.letRun(call)
	for errors.Is(err, syscall.EINTR) {
		err = writes.letRun(call)
	}
	if errors.Is(err, syscall.ENOENT) {
		return nil
	}
	return err
}

func (h *syncHold) fail(err error) { h.failed.CompareAndSwap(nil, &err) }

// failure is why the hold ended before the processes whose writes it held.
func (h *syncHold) failure() error {
	if err := h.failed.Load(); err != nil {
		return *err
	}
	return nil
}
