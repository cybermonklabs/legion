//go:build linux

package xidwindowtest

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func xidThread() int { return unix.Gettid() }

var (
	xidSchedstatPath     = []byte("/proc/thread-self/schedstat\x00")
	xidAtCWD         int = unix.AT_FDCWD
)

const xidClockTries = 16

func readXidThreadClock() xidThreadClock {
	thread := unix.Gettid()
	if held, ok := (*xidHeldClocks.Load())[thread]; ok {
		if reading, read := held.readClock(thread); read {
			return reading
		}
	}
	fd, ok := xidOpenThreadClock()
	if !ok {
		return xidThreadClock{}
	}
	defer xidCloseProc(fd)
	return readXidThreadClockOn(fd, thread)
}

func readXidThreadClockOn(fd uintptr, thread int) xidThreadClock {
	for range xidClockTries {
		before, ok := xidReadSchedstat(fd)
		if !ok {
			return xidThreadClock{}
		}
		at := time.Now()
		var cpu unix.Timespec
		if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &cpu); err != nil {
			return xidThreadClock{}
		}
		after, ok := xidReadSchedstat(fd)
		if !ok || unix.Gettid() != thread {
			return xidThreadClock{}
		}
		if before == after {
			return xidThreadClock{thread: thread, at: at, ran: time.Duration(cpu.Nano()), waited: time.Duration(before.waited)}
		}
	}
	return xidThreadClock{}
}

var (
	xidHeldClocks      atomic.Pointer[map[int]*xidHeldClock]
	xidHeldClocksWrite sync.Mutex
)

type xidHeldClock struct {
	mu        sync.Mutex
	dropped   bool
	schedstat uintptr
	softirqs  *xidSoftirqReader
}

func (c *xidHeldClock) readClock(thread int) (xidThreadClock, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropped {
		return xidThreadClock{}, false
	}
	return readXidThreadClockOn(c.schedstat, thread), true
}

func init() { xidHeldClocks.Store(&map[int]*xidHeldClock{}) }

func xidOpenThreadClock() (uintptr, bool) { return xidOpenProc(xidSchedstatPath) }

func xidOpenProc(path []byte) (fd uintptr, ok bool) {
	fd, _, errno := unix.Syscall6(unix.SYS_OPENAT, uintptr(xidAtCWD),
		uintptr(unsafe.Pointer(&path[0])), uintptr(unix.O_RDONLY|unix.O_CLOEXEC), 0, 0, 0)
	return fd, errno == 0
}

func xidCloseProc(fd uintptr) { unix.Syscall(unix.SYS_CLOSE, fd, 0, 0) }

func xidWatchThreadClock() (stop func(), ok bool) {
	fd, ok := xidOpenThreadClock()
	if !ok {
		return func() {}, false
	}
	thread := unix.Gettid()
	softirqs := xidPinForSoftirqs()
	xidSwapHeldClocks(func(held map[int]*xidHeldClock) { held[thread] = &xidHeldClock{schedstat: fd, softirqs: softirqs} })
	return func() {
		if softirqs != nil {
			softirqs.unpin()
		}
		xidDropThreadClock(thread)
	}, true
}

func xidDropThreadClock(thread int) {
	var clock *xidHeldClock
	xidSwapHeldClocks(func(held map[int]*xidHeldClock) {
		clock = held[thread]
		delete(held, thread)
	})
	if clock == nil {
		return
	}
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.dropped = true
	xidCloseProc(clock.schedstat)
	if clock.softirqs != nil {
		xidCloseProc(clock.softirqs.fd)
	}
}

func xidSwapHeldClocks(change func(map[int]*xidHeldClock)) {
	xidHeldClocksWrite.Lock()
	defer xidHeldClocksWrite.Unlock()
	held := make(map[int]*xidHeldClock, len(*xidHeldClocks.Load())+1)
	for thread, clock := range *xidHeldClocks.Load() {
		held[thread] = clock
	}
	change(held)
	xidHeldClocks.Store(&held)
}

type xidSchedstat struct {
	waited, runs int64
}

func xidReadSchedstat(fd uintptr) (xidSchedstat, bool) {
	var raw [64]byte
	n, _, errno := unix.Syscall6(unix.SYS_PREAD64, fd, uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)), 0, 0, 0)
	if errno != 0 {
		return xidSchedstat{}, false
	}
	var fields [3]int64
	if !xidFields(raw[:n], fields[:]) {
		return xidSchedstat{}, false
	}
	return xidSchedstat{waited: fields[1], runs: fields[2]}, true
}

func xidFields(line []byte, into []int64) bool {
	field := 0
	digits := 0
	for _, c := range line {
		if c >= '0' && c <= '9' {
			into[field] = into[field]*10 + int64(c-'0')
			digits++
			continue
		}
		if digits == 0 {
			return false
		}
		field++
		digits = 0
		if field == len(into) {
			return true
		}
	}
	return field == len(into)-1 && digits > 0
}

const (
	xidMempolicyDefault = 0
	xidMempolicyLocal   = 4
)

var xidNUMABalancing = sync.OnceValue(func() bool {
	setting, err := os.ReadFile("/proc/sys/kernel/numa_balancing")
	if err != nil || string(bytes.TrimSpace(setting)) == "0" {
		return false
	}
	online, err := os.ReadFile("/sys/devices/system/node/online")
	return err == nil && bytes.ContainsAny(online, "-,")
})

func xidHoldThread() (release func(), held bool) {
	if !xidNUMABalancing() {
		return func() {}, true
	}
	var mode int
	var nodes [16]uint64
	if _, _, errno := unix.Syscall6(unix.SYS_GET_MEMPOLICY, uintptr(unsafe.Pointer(&mode)),
		uintptr(unsafe.Pointer(&nodes[0])), uintptr(len(nodes)*64), 0, 0, 0); errno != 0 {
		return func() {}, false
	}
	if _, _, errno := unix.Syscall(unix.SYS_SET_MEMPOLICY, xidMempolicyLocal, 0, 0); errno != 0 {
		return func() {}, false
	}
	return func() {
		if mode == xidMempolicyDefault {
			unix.Syscall(unix.SYS_SET_MEMPOLICY, xidMempolicyDefault, 0, 0)
			return
		}
		unix.Syscall(unix.SYS_SET_MEMPOLICY, uintptr(mode), uintptr(unsafe.Pointer(&nodes[0])), uintptr(len(nodes)*64))
	}, true
}

func xidHoldWindowMemory() (unheld string) {
	balancing := xidNUMABalancing()
	tracing := xidMappedBeforeTrace.Load() != nil
	maps, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		if !balancing && !tracing {
			return ""
		}
		return fmt.Sprintf("the process's mappings could not be read to hold them: %v", err)
	}
	refused := false
	if balancing {
		for line := range bytes.Lines(maps) {
			fields := bytes.Fields(line)
			if len(fields) < 2 || len(fields[1]) < 4 || fields[1][1] != 'w' || fields[1][3] != 'p' {
				continue
			}
			start, end, ok := xidMappingRange(fields[0])
			if !ok {
				continue
			}
			_, _, errno := unix.Syscall6(unix.SYS_MBIND, start, end-start, xidMempolicyLocal, 0, 0, 0)
			if errno == unix.EPERM || errno == unix.ENOSYS {
				refused = true
			}
		}
	}
	tracer := xidFindTracerMemory(maps)
	for _, r := range tracer {
		unix.Syscall(unix.SYS_MADVISE, r.start, r.end-r.start, unix.MADV_POPULATE_WRITE)
	}
	if refused {
		return "the kernel refused mbind MPOL_LOCAL on the process's mappings, so NUMA balancing may move a page under the window's thread"
	}
	if !tracing || len(tracer) > 0 {
		return ""
	}
	searched := "no mapping carries the runtime's names, and no anonymous writable mapping but the Go heap's and threads' stacks was mapped since the rig started the trace"
	if xidRuntimeNamesMappings(maps) {
		searched = "no mapping is named the tracer's ([anon: Go: trace buffer] or [anon: Go: trace arena alloc])"
	}
	return fmt.Sprintf("none of the execution tracer's memory was found to make present (%s), so the tracer's first writes inside a gap could land on pages never touched, which the gap would read as the code's time", searched)
}

func xidHoldMemory() bool { return xidHoldWindowMemory() == "" }

var xidFindTracerMemory = xidTracerRanges

type xidTracerRange struct{ start, end uintptr }

var xidMappedBeforeTrace atomic.Pointer[[]xidTracerRange]

func xidMappedRanges(maps []byte) []xidTracerRange {
	var ranges []xidTracerRange
	for line := range bytes.Lines(maps) {
		if fields := bytes.Fields(line); len(fields) > 0 {
			if start, end, ok := xidMappingRange(fields[0]); ok {
				ranges = append(ranges, xidTracerRange{start, end})
			}
		}
	}
	return ranges
}

func xidTracerRanges(maps []byte) []xidTracerRange {
	before := xidMappedBeforeTrace.Load()
	if !xidRuntimeNamesMappings(maps) && before != nil {
		probe := new([64]byte)
		xidHeapProbe.Store(probe)
		return xidUnnamedTracerRanges(maps, *before, uintptr(unsafe.Pointer(probe)))
	}
	var named []xidTracerRange
	for line := range bytes.Lines(maps) {
		if !xidTracerMapping(line) {
			continue
		}
		if start, end, ok := xidMappingRange(bytes.Fields(line)[0]); ok {
			named = append(named, xidTracerRange{start, end})
		}
	}
	return named
}

func xidRuntimeNamesMappings(maps []byte) bool {
	return bytes.Contains(maps, []byte("[anon: Go: "))
}

var xidHeapProbe atomic.Pointer[[64]byte]

func xidUnnamedTracerRanges(maps []byte, before []xidTracerRange, heap uintptr) []xidTracerRange {
	page := uintptr(os.Getpagesize())
	var ranges []xidTracerRange
	var guardEnd uintptr
	for line := range bytes.Lines(maps) {
		fields := bytes.Fields(line)
		if len(fields) < 5 {
			continue
		}
		start, end, ok := xidMappingRange(fields[0])
		if !ok {
			continue
		}
		aboveGuard := guardEnd == start
		guardEnd = 0
		perms := fields[1]
		if string(perms) == "---p" && end-start == page {
			guardEnd = end
		}
		if len(fields) != 5 || len(perms) < 4 || perms[1] != 'w' || perms[3] != 'p' || aboveGuard || (heap >= start && heap < end) {
			continue
		}
		for _, covered := range before {
			if covered.end <= start || covered.start >= end {
				continue
			}
			if covered.start > start {
				ranges = append(ranges, xidTracerRange{start, covered.start})
			}
			start = max(start, covered.end)
			if start >= end {
				break
			}
		}
		if start < end {
			ranges = append(ranges, xidTracerRange{start, end})
		}
	}
	return ranges
}

func xidTracerMapping(line []byte) bool {
	return bytes.HasSuffix(bytes.TrimRight(line, "\n"), []byte("[anon: Go: trace buffer]")) ||
		bytes.HasSuffix(bytes.TrimRight(line, "\n"), []byte("[anon: Go: trace arena alloc]"))
}

func xidMappingRange(field []byte) (start, end uintptr, ok bool) {
	dash := bytes.IndexByte(field, '-')
	if dash < 0 {
		return 0, 0, false
	}
	first, err := strconv.ParseUint(string(field[:dash]), 16, strconv.IntSize)
	if err != nil {
		return 0, 0, false
	}
	last, err := strconv.ParseUint(string(field[dash+1:]), 16, strconv.IntSize)
	if err != nil || last <= first {
		return 0, 0, false
	}
	return uintptr(first), uintptr(last), true
}
