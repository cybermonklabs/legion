package storetest

import (
	"fmt"
	"syscall"
)

// The rig counts the time a held thread spent off a CPU, neither running nor waiting for one, as
// the code's (XidGap.Made), and the thread's clocks cannot say what that time went to: a sleep the
// code asked for, or a page fault, block I/O or a wait on a page another thread is reading, which
// the kernel spends for the host's own reasons. Only the kernel can tell them apart, and only as
// far as a runner's kernel exposes it, so each gap's message carries the kernel's own counters
// beside its clocks, and names each one the rig could not read, with why.

// xidOffCPUReading is the kernel's counters for the calling thread at one reading of its clocks
// (readXidOffCPU): its page faults (getrusage RUSAGE_THREAD) and delayacct_blkio_ticks of
// /proc/thread-self/stat, each with whether this reading read it (faults, blkio), and
// kernel.task_delayacct as the rig read it, with when (delayacct). The zero reading read neither.
type xidOffCPUReading struct {
	minflt, majflt int64
	blkioTicks     uint64
	faults, blkio  xidSourceRead
	delayacct      string
}

// xidSourceRead is whether a reading read one source: ok where it did, and else why not, with the
// errno of the system call that failed where one did. The zero value read nothing.
type xidSourceRead struct {
	ok    bool
	why   string
	errno syscall.Errno
}

// text names the source's state where the reading did not read it.
func (r xidSourceRead) text() string {
	switch {
	case r.why == "":
		return "not read"
	case r.errno != 0:
		return r.why + " (" + r.errno.Error() + ")"
	default:
		return r.why
	}
}

// XidOffCPU is a gap's off-CPU breakdown: for each source the readings at both its ends read, its
// thread's counter at its end less the one at its start. A difference with an end that was not
// read would print a lifetime total, a negative count or a wrapped one as a count, so a source
// either end did not read has no count, and FaultsUnread or BlkioUnread says why; each is empty
// where the gap has the count. A delay counted on a page-in is the host's; the rig does not take
// it out of a gap, so a window's verdict does not depend on what a runner exposes.
type XidOffCPU struct {
	MinorFaults, MajorFaults int64
	// BlkioTicks is delayacct_blkio_ticks, in the kernel's clock ticks (USER_HZ, 1/100 s). The
	// kernel counts it only while kernel.task_delayacct is set, which can change while the process
	// runs, so Delayacct is that setting as the rig read it, and when.
	BlkioTicks                uint64
	Delayacct                 string
	FaultsUnread, BlkioUnread string
}

func xidOffCPUBetween(from, to xidOffCPUReading) XidOffCPU {
	off := XidOffCPU{FaultsUnread: xidUnreadBetween(from.faults, to.faults), BlkioUnread: xidUnreadBetween(from.blkio, to.blkio)}
	if off.FaultsUnread == "" {
		off.MinorFaults, off.MajorFaults = to.minflt-from.minflt, to.majflt-from.majflt
	}
	if off.BlkioUnread == "" {
		off.BlkioTicks, off.Delayacct = to.blkioTicks-from.blkioTicks, to.delayacct
	}
	return off
}

// xidUnreadBetween says why a gap has no count of a source, from whether the readings at its start
// and end read it: empty where both did.
func xidUnreadBetween(start, end xidSourceRead) string {
	switch {
	case start.ok && end.ok:
		return ""
	case end.ok:
		return "at the gap's start, " + start.text()
	case start.ok:
		return "at the gap's end, " + end.text()
	case start.text() == end.text():
		return start.text()
	default:
		return "at the gap's start, " + start.text() + ", and at its end, " + end.text()
	}
}

// detail is the breakdown in the words of a gap's line (XidWindow.Detail).
func (o XidOffCPU) detail() string {
	faults := "its thread's page faults: " + o.FaultsUnread
	if o.FaultsUnread == "" {
		faults = fmt.Sprintf("its thread took %d minor and %d major page faults", o.MinorFaults, o.MajorFaults)
	}
	blkio := o.BlkioUnread
	if o.BlkioUnread == "" {
		blkio = fmt.Sprintf("+%d (ticks of 1/100 s; %s)", o.BlkioTicks, o.Delayacct)
	}
	return faults + "; delayacct_blkio_ticks: " + blkio
}
