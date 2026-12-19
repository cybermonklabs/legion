//go:build linux

package storetest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// xidStatPath is /proc/thread-self/stat as openat takes it, built once so that a read allocates
// nothing (readXidOffCPU).
var xidStatPath = []byte("/proc/thread-self/stat\x00")

// xidStatBlkioField is delayacct_blkio_ticks' place among the fields of /proc/<tid>/stat that
// follow the command's closing parenthesis: field 42 of proc(5), counted from the state, field 3.
const xidStatBlkioField = 42 - 3

// xidDelays is what this process can read of the kernel's delay accounting, probed once: a
// runner's kernel decides it, and it does not change while the process runs. taskstats answers
// only a process holding CAP_NET_ADMIN in the network namespace it was registered in, and the
// kernel counts delays only with kernel.task_delayacct set; getrusage's page faults are counted
// on every Linux kernel.
type xidDelays struct {
	sources xidOffCPUSourceStates
	// taskstats is the generic netlink socket a counted taskstats is asked on, and family its
	// family id; mu serializes the asks, since every held thread asks on the one socket.
	mu        sync.Mutex
	taskstats int
	family    uint16
	seq       uint32
}

var xidDelaysProbe = sync.OnceValue(probeXidDelays)

func xidOffCPUSources() xidOffCPUSourceStates { return xidDelaysProbe().sources }

func probeXidDelays() *xidDelays {
	d := &xidDelays{taskstats: -1}
	setting, err := os.ReadFile("/proc/sys/kernel/task_delayacct")
	accounted := err == nil && strings.TrimSpace(string(setting)) == "1"
	notCounted := "kernel.task_delayacct=" + strings.TrimSpace(string(setting))
	if err != nil {
		notCounted = "the kernel keeps no delay accounting: no kernel.task_delayacct"
	}

	d.sources.statBlkio = xidDelaySource{why: "/proc/thread-self/stat has no field 42"}
	if stat, err := os.ReadFile("/proc/thread-self/stat"); err == nil {
		if _, ok := xidStatField(stat, xidStatBlkioField); ok {
			d.sources.statBlkio = xidDelaySource{exposed: true, counted: accounted, why: notCounted}
		}
	}

	sock, family, stats, size, err := xidOpenTaskstats()
	if err != nil {
		d.sources.taskstats = xidDelaySource{why: err.Error()}
		return d
	}
	d.sources.taskstats = xidDelaySource{exposed: true, counted: accounted, why: notCounted}
	d.sources.taskstatsIRQ = size >= int(unsafe.Offsetof(stats.Irq_delay_total))+8
	if accounted {
		d.taskstats, d.family = sock, family
	} else {
		unix.Close(sock)
	}
	return d
}

// readXidOffCPU reads the calling thread's page faults, and its delays where the kernel counts
// them, with no allocation; stat is the thread's /proc/thread-self/stat where the rig holds it
// open, and 0 where it opens the file for the one read.
func readXidOffCPU(stat uintptr) xidOffCPUReading {
	var reading xidOffCPUReading
	var usage unix.Rusage
	if unix.Getrusage(unix.RUSAGE_THREAD, &usage) == nil {
		reading.minflt, reading.majflt = usage.Minflt, usage.Majflt
	}
	d := xidDelaysProbe()
	if d.sources.statBlkio.counted {
		reading.blkioTicks = xidReadBlkioTicks(stat)
	}
	if d.taskstats >= 0 {
		if stats, ok := d.ask(unix.Gettid()); ok {
			reading.blkio, reading.swapin = stats.Blkio_delay_total, stats.Swapin_delay_total
			reading.freepages, reading.thrashing, reading.irq = stats.Freepages_delay_total, stats.Thrashing_delay_total, stats.Irq_delay_total
		}
	}
	return reading
}

// xidOpenThreadStat opens the calling thread's /proc/thread-self/stat where the kernel counts
// delayacct_blkio_ticks, for the rig to hold beside its schedstat; 0 where it does not count them.
func xidOpenThreadStat() uintptr {
	if !xidDelaysProbe().sources.statBlkio.counted {
		return 0
	}
	fd, ok := xidOpenProc(xidStatPath)
	if !ok {
		return 0
	}
	return fd
}

// xidReadBlkioTicks reads delayacct_blkio_ticks off stat, or off the thread's file opened for the
// one read where stat is 0, into a buffer on the stack.
func xidReadBlkioTicks(stat uintptr) uint64 {
	fd := stat
	if fd == 0 {
		opened, ok := xidOpenProc(xidStatPath)
		if !ok {
			return 0
		}
		defer xidCloseProc(opened)
		fd = opened
	}
	var raw [1024]byte
	n, _, errno := unix.Syscall6(unix.SYS_PREAD64, fd, uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)), 0, 0, 0)
	if errno != 0 {
		return 0
	}
	ticks, _ := xidStatField(raw[:n], xidStatBlkioField)
	return ticks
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

// xidOpenTaskstats opens a generic netlink socket, finds taskstats' family on it and asks once for
// the calling thread's stats: err says why taskstats is not exposed to this process, and size is
// how many bytes of struct taskstats this kernel sends.
func xidOpenTaskstats() (sock int, family uint16, stats unix.Taskstats, size int, err error) {
	sock, err = unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_GENERIC)
	if err != nil {
		return -1, 0, stats, 0, errors.New("no generic netlink socket: " + err.Error())
	}
	family, err = xidTaskstatsFamily(sock)
	if err == nil {
		d := &xidDelays{taskstats: sock, family: family}
		stats, size, err = d.askSized(unix.Gettid())
	}
	if err != nil {
		unix.Close(sock)
		return -1, 0, stats, 0, err
	}
	return sock, family, stats, size, nil
}

// xidTaskstatsFamily asks the generic netlink controller for taskstats' family id.
func xidTaskstatsFamily(sock int) (uint16, error) {
	name := unix.TASKSTATS_GENL_NAME + "\x00"
	attr := 4 + len(name)
	msg := make([]byte, 16+4+xidAlign(attr))
	binary.NativeEndian.PutUint32(msg[0:], uint32(len(msg)))
	binary.NativeEndian.PutUint16(msg[4:], unix.GENL_ID_CTRL)
	binary.NativeEndian.PutUint16(msg[6:], unix.NLM_F_REQUEST)
	binary.NativeEndian.PutUint32(msg[8:], 1)
	msg[16] = unix.CTRL_CMD_GETFAMILY
	msg[17] = 1
	binary.NativeEndian.PutUint16(msg[20:], uint16(attr))
	binary.NativeEndian.PutUint16(msg[22:], unix.CTRL_ATTR_FAMILY_NAME)
	copy(msg[24:], name)
	var reply [4096]byte
	payload, err := xidNetlinkAsk(sock, msg, reply[:])
	if err != nil {
		return 0, errors.New("taskstats' generic netlink family: " + err.Error())
	}
	family, ok := xidNetlinkAttr(payload, unix.CTRL_ATTR_FAMILY_ID)
	if !ok || len(family) < 2 {
		return 0, errors.New("taskstats' generic netlink family: the controller named no family id")
	}
	return binary.NativeEndian.Uint16(family), nil
}

// ask is askSized for a counted taskstats, answering ok rather than why.
func (d *xidDelays) ask(tid int) (unix.Taskstats, bool) {
	stats, _, err := d.askSized(tid)
	return stats, err == nil
}

// askSized asks taskstats for thread tid's stats, with no allocation, and answers how many bytes
// of struct taskstats the kernel sent; fields past them read zero.
func (d *xidDelays) askSized(tid int) (stats unix.Taskstats, size int, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seq++
	var msg [28]byte
	binary.NativeEndian.PutUint32(msg[0:], uint32(len(msg)))
	binary.NativeEndian.PutUint16(msg[4:], d.family)
	binary.NativeEndian.PutUint16(msg[6:], unix.NLM_F_REQUEST)
	binary.NativeEndian.PutUint32(msg[8:], d.seq)
	msg[16] = unix.TASKSTATS_CMD_GET
	msg[17] = 1
	binary.NativeEndian.PutUint16(msg[20:], 8)
	binary.NativeEndian.PutUint16(msg[22:], unix.TASKSTATS_CMD_ATTR_PID)
	binary.NativeEndian.PutUint32(msg[24:], uint32(tid))
	var reply [2048]byte
	payload, err := xidNetlinkAsk(d.taskstats, msg[:], reply[:])
	if err != nil {
		return stats, 0, errors.New("taskstats: " + err.Error())
	}
	stats, size, ok := xidTaskstatsOf(payload)
	if !ok {
		return stats, 0, errors.New("taskstats: the answer carried no stats")
	}
	return stats, size, nil
}

// xidTaskstatsOf reads a thread's struct taskstats off a TASKSTATS_CMD_GET answer's attributes,
// where it is nested in TASKSTATS_TYPE_AGGR_PID, and answers how many of its bytes the kernel
// sent: an older kernel sends a shorter struct, whose later fields read zero.
func xidTaskstatsOf(attrs []byte) (stats unix.Taskstats, size int, ok bool) {
	raw, ok := xidNetlinkAttr(attrs, unix.TASKSTATS_TYPE_AGGR_PID)
	if ok {
		raw, ok = xidNetlinkAttr(raw, unix.TASKSTATS_TYPE_STATS)
	}
	if !ok {
		return stats, 0, false
	}
	return stats, copy(unsafe.Slice((*byte)(unsafe.Pointer(&stats)), unsafe.Sizeof(stats)), raw), true
}

// xidNetlinkAsk sends msg to the kernel on sock and answers the attributes of its reply, past the
// netlink and generic netlink headers, read into reply; a netlink error answers as an error.
func xidNetlinkAsk(sock int, msg, reply []byte) ([]byte, error) {
	if _, _, errno := unix.Syscall6(unix.SYS_SENDTO, uintptr(sock), uintptr(unsafe.Pointer(&msg[0])), uintptr(len(msg)), 0, 0, 0); errno != 0 {
		return nil, errno
	}
	n, _, errno := unix.Syscall6(unix.SYS_RECVFROM, uintptr(sock), uintptr(unsafe.Pointer(&reply[0])), uintptr(len(reply)), 0, 0, 0)
	if errno != 0 {
		return nil, errno
	}
	if n < 16 {
		return nil, unix.EBADMSG
	}
	if binary.NativeEndian.Uint16(reply[4:]) == unix.NLMSG_ERROR {
		if n >= 20 {
			if code := int32(binary.NativeEndian.Uint32(reply[16:])); code < 0 {
				return nil, unix.Errno(-code)
			}
		}
		return nil, unix.EBADMSG
	}
	length := min(int(binary.NativeEndian.Uint32(reply[0:])), int(n))
	if length < 20 {
		return nil, unix.EBADMSG
	}
	return reply[20:length], nil
}

// xidNetlinkAttr finds attribute kind among attrs and answers its payload.
func xidNetlinkAttr(attrs []byte, kind uint16) ([]byte, bool) {
	for len(attrs) >= 4 {
		length := int(binary.NativeEndian.Uint16(attrs[0:]))
		if length < 4 || length > len(attrs) {
			return nil, false
		}
		if binary.NativeEndian.Uint16(attrs[2:])&^unix.NLA_F_NESTED == kind {
			return attrs[4:length], true
		}
		attrs = attrs[min(xidAlign(length), len(attrs)):]
	}
	return nil, false
}

func xidAlign(n int) int { return (n + 3) &^ 3 }
