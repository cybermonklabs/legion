//go:build testhooks

package xidwindowtest

import "time"

type XidGap struct {
	Clock      time.Duration
	Ran        time.Duration
	Runnable   time.Duration
	GoRunnable time.Duration
	GoWaiting  time.Duration
	GoSyscall  time.Duration
	Read       bool
	Traced     bool
	Softirqs   XidSoftirqs
	SoftirqCPU int
	Counted    bool
}

type xidGoStates struct {
	Runnable, Waiting, Syscall time.Duration
}

func (g XidGap) Asleep() time.Duration { return max(g.Clock-g.Ran-g.Runnable, 0) }

func (g XidGap) Made() time.Duration {
	if !g.Read {
		return g.Clock
	}
	return min(g.Clock-g.GoRunnable, g.Ran+g.Asleep()+g.GoWaiting)
}

func xidStretch(from, to time.Time, fromClock, toClock xidThreadClock, thread int, reading *xidTraceReading) XidGap {
	span := XidGap{Clock: max(to.Sub(from), 0)}
	if thread != 0 && fromClock.thread == thread && toClock.thread == thread {
		span.Read = true
		span.Ran = toClock.ran - fromClock.ran
		span.Runnable = toClock.waited - fromClock.waited
		if reading != nil {
			var states xidGoStates
			states, span.Traced = reading.goStates(thread, from, to)
			span.GoRunnable, span.GoWaiting, span.GoSyscall = states.Runnable, states.Waiting, states.Syscall
		}
	}
	return span
}

func xidGapBetween(before, after XidStatement, reading *xidTraceReading) XidGap {
	thread := before.locked
	if after.locked != thread {
		thread = 0
	}
	gap := xidStretch(before.End, after.Start, before.ended, after.started, thread, reading)
	countGap(&gap, before, after)
	return gap
}

func (s XidStatement) span(reading *xidTraceReading) XidGap {
	return xidStretch(s.Start, s.End, s.started, s.ended, s.locked, reading)
}

func (s XidStatement) Ran() time.Duration { return s.span(nil).Ran }
