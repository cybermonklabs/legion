//go:build linux

package storetest

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// xidStatBlkioField is delayacct_blkio_ticks' place among the fields of /proc/<tid>/stat that
// follow the command's closing parenthesis: field 42 of proc(5), counted from the state, field 3.
const xidStatBlkioField = 42 - 3

// xidDelayacct is what this process found of delayacct_blkio_ticks, probed once, at the first hold
// (xidOpenThreadStat). state names why a held thread's reading does not read it, and is empty
// where the kernel counts it; setting is kernel.task_delayacct as the probe read it, and when. The
// kernel counts the delay only while that setting is 1, and it can change while the process runs,
// so the line names the value the state rests on. A kernel with no such setting was either built
// without delay accounting or predates the setting and may count by default, so its counter is
// read as neither counted nor not.
type xidDelayacct struct {
	state, setting string
}

var xidDelayacctProbe = sync.OnceValue(probeXidDelayacct)

func probeXidDelayacct() xidDelayacct {
	value, settingErr := os.ReadFile("/proc/sys/kernel/task_delayacct")
	at := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	d := xidDelayacct{setting: "kernel.task_delayacct=" + strings.TrimSpace(string(value)) + ", read at " + at}
	if settingErr != nil {
		d.setting = "no kernel.task_delayacct (" + settingErr.Error() + "), read at " + at
	}
	stat, statErr := os.ReadFile("/proc/thread-self/stat")
	_, exposed := xidStatField(stat, xidStatBlkioField)
	switch {
	case statErr != nil:
		d.state = "not exposed (" + statErr.Error() + ")"
	case !exposed:
		d.state = "not exposed (/proc/thread-self/stat has no field 42)"
	case settingErr != nil:
		d.state = "exposed, counting unknown (" + d.setting + ")"
	case strings.TrimSpace(string(value)) != "1":
		d.state = "exposed, not counted (" + d.setting + ")"
	}
	return d
}

// xidHeldStat is a held thread's /proc/thread-self/stat: open as fd since the hold where the
// kernel counts delayacct_blkio_ticks, and else why a reading does not read it (unread), with
// kernel.task_delayacct as the probe read it (delayacct).
type xidHeldStat struct {
	fd        uintptr
	open      bool
	unread    xidSourceRead
	delayacct string
}

// xidOpenThreadStat opens the calling thread's stat at its hold, for the rig to read beside its
// schedstat, where the kernel counts delayacct_blkio_ticks.
func xidOpenThreadStat() xidHeldStat {
	probe := xidDelayacctProbe()
	stat := xidHeldStat{unread: xidSourceRead{why: probe.state}, delayacct: probe.setting}
	if probe.state != "" {
		return stat
	}
	fd, err := unix.Open("/proc/thread-self/stat", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		stat.unread.why = "not read: its stat did not open at the hold (" + err.Error() + ")"
		return stat
	}
	stat.fd, stat.open = uintptr(fd), true
	return stat
}

// read reads delayacct_blkio_ticks off the stat the hold opened, with one pread into a buffer on
// the stack.
func (s *xidHeldStat) read() (uint64, xidSourceRead) {
	if !s.open {
		return 0, s.unread
	}
	var raw [1024]byte
	n, _, errno := unix.Syscall6(unix.SYS_PREAD64, s.fd, uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)), 0, 0, 0)
	if errno != 0 {
		return 0, xidSourceRead{why: "not read: the pread of its stat failed", errno: errno}
	}
	ticks, ok := xidStatField(raw[:n], xidStatBlkioField)
	if !ok {
		return 0, xidSourceRead{why: "not read: its stat line had no field 42"}
	}
	return ticks, xidSourceRead{ok: true}
}

// xidUnheld is why a reading on a thread the rig does not hold has no counters.
var xidUnheld = xidSourceRead{why: "not read: the rig did not hold its thread"}

// readXidOffCPU reads the calling thread's off-CPU counters for one reading of its clocks, with no
// allocation: on a thread the rig holds (stat, its held stat), its page faults with one getrusage,
// and delayacct_blkio_ticks with one pread of stat where the kernel counts it. On a thread the rig
// does not hold (stat nil) it reads neither, and says so: such a reading is a BEGIN's own, taken
// before the hold, or one after the thread's clock was dropped, and neither ends a gap the rig
// judges.
func readXidOffCPU(stat *xidHeldStat) xidOffCPUReading {
	if stat == nil {
		return xidOffCPUReading{faults: xidUnheld, blkio: xidUnheld}
	}
	reading := xidOffCPUReading{delayacct: stat.delayacct}
	var usage unix.Rusage
	if _, _, errno := unix.Syscall(unix.SYS_GETRUSAGE, unix.RUSAGE_THREAD, uintptr(unsafe.Pointer(&usage)), 0); errno != 0 {
		reading.faults = xidSourceRead{why: "not read: getrusage failed", errno: errno}
	} else {
		reading.minflt, reading.majflt, reading.faults.ok = usage.Minflt, usage.Majflt, true
	}
	reading.blkioTicks, reading.blkio = stat.read()
	return reading
}

// xidStatField parses the field at index after the command's closing parenthesis of a
// /proc/<tid>/stat line, in place; the command itself may hold spaces and parentheses.
func xidStatField(line []byte, index int) (uint64, bool) {
	paren := bytes.LastIndexByte(line, ')')
	if paren < 0 {
		return 0, false
	}
	rest := line[paren+1:]
	field := -1
	var value uint64
	inField := false
	for _, c := range rest {
		if c == ' ' || c == '\n' {
			if inField && field == index {
				return value, true
			}
			inField = false
			continue
		}
		if !inField {
			inField = true
			field++
			value = 0
		}
		if field == index && c >= '0' && c <= '9' {
			value = value*10 + uint64(c-'0')
		}
	}
	return value, inField && field == index
}
