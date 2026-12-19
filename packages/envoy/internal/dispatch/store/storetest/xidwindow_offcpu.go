package storetest

import (
	"fmt"
	"time"
)

// The rig counts the time a held thread spent off a CPU, neither running nor waiting for one, as
// the code's (XidGap.Made), and the thread's clocks cannot say what that time went to: a sleep the
// code asked for, or a page fault, block I/O, direct reclaim or a wait on a page another thread is
// reading, which the kernel spends for the host's own reasons. Only the kernel can tell them
// apart, and only as far as a runner's kernel exposes it, so each gap's message carries the
// kernel's own counters beside its clocks and names, for each source, whether it was there.

// xidOffCPUReading is the kernel's counters for the calling thread at one reading of its clocks
// (readXidThreadClockOn): its page faults (getrusage RUSAGE_THREAD), and, where the kernel counts
// them, its delays: delayacct_blkio_ticks of /proc/thread-self/stat, and taskstats' block I/O,
// swap-in, direct reclaim, thrashing and IRQ delays, in nanoseconds.
type xidOffCPUReading struct {
	minflt, majflt                           int64
	blkioTicks                               uint64
	blkio, swapin, freepages, thrashing, irq uint64
}

// XidOffCPU is a gap's off-CPU breakdown, its thread's counters at its end less those at its
// start: the page faults it took (always counted), and the kernel's delays where its source
// counts them (xidOffCPUSources). A delay counted on a page-in or a reclaim is the host's; the rig
// does not take it out of a gap, so a window's verdict does not depend on what a runner exposes.
type XidOffCPU struct {
	MinorFaults, MajorFaults int64
	// BlkioTicks is delayacct_blkio_ticks, in the kernel's clock ticks (USER_HZ, 1/100 s).
	BlkioTicks                               uint64
	BlockIO, SwapIn, Reclaim, Thrashing, IRQ time.Duration
}

func xidOffCPUBetween(from, to xidOffCPUReading) XidOffCPU {
	return XidOffCPU{
		MinorFaults: to.minflt - from.minflt,
		MajorFaults: to.majflt - from.majflt,
		BlkioTicks:  to.blkioTicks - from.blkioTicks,
		BlockIO:     time.Duration(to.blkio - from.blkio),
		SwapIn:      time.Duration(to.swapin - from.swapin),
		Reclaim:     time.Duration(to.freepages - from.freepages),
		Thrashing:   time.Duration(to.thrashing - from.thrashing),
		IRQ:         time.Duration(to.irq - from.irq),
	}
}

// xidDelaySource is whether this process can read one source of the kernel's delay accounting:
// exposed where the kernel gives it to this process, counted where it also counts (with
// kernel.task_delayacct set), and why it cannot be read where it is not exposed or not counted.
type xidDelaySource struct {
	exposed, counted bool
	why              string
}

// state names the source's state, or its gap's value where it counts.
func (s xidDelaySource) state(value func() string) string {
	switch {
	case !s.exposed:
		return "not exposed (" + s.why + ")"
	case !s.counted:
		return "exposed, not counted (" + s.why + ")"
	default:
		return value()
	}
}

// detail is the breakdown in the words of a gap's line (XidWindow.Detail).
func (o XidOffCPU) detail() string { return o.detailFrom(xidOffCPUSources()) }

// detailFrom is detail with the sources' states given.
func (o XidOffCPU) detailFrom(sources xidOffCPUSourceStates) string {
	return fmt.Sprintf("its thread took %d minor and %d major page faults; taskstats: %s; delayacct_blkio_ticks: %s",
		o.MinorFaults, o.MajorFaults,
		sources.taskstats.state(func() string {
			irq := XidMillis(o.IRQ)
			if !sources.taskstatsIRQ {
				irq = "not counted by this kernel's taskstats"
			}
			return fmt.Sprintf("block I/O %s, swap-in %s, direct reclaim %s, thrashing %s, IRQ %s",
				XidMillis(o.BlockIO), XidMillis(o.SwapIn), XidMillis(o.Reclaim), XidMillis(o.Thrashing), irq)
		}),
		sources.statBlkio.state(func() string { return fmt.Sprintf("+%d (ticks of 1/100 s)", o.BlkioTicks) }))
}

// xidOffCPUSourceStates is what xidOffCPUSources answers: the state of each source of delay
// accounting, and whether this kernel's taskstats carries the IRQ delay.
type xidOffCPUSourceStates struct {
	taskstats, statBlkio xidDelaySource
	taskstatsIRQ         bool
}
