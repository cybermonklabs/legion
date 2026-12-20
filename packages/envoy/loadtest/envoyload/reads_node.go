package envoyload

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// The TCP states of /proc/net/tcp a NATS read counts.
const (
	TCPEstablished uint8 = 0x01
	TCPTimeWait    uint8 = 0x06
	TCPListen      uint8 = 0x0A
)

// fsTypeNames names the statfs magic numbers of a container's /sys/fs/cgroup as `stat -fc %T`
// prints them.
var fsTypeNames = map[int64]string{
	0x63677270: "cgroup2fs",
	0x0027e0eb: "cgroupfs",
	0x01021994: "tmpfs",
}

// CgroupSnapshot is one read of a container's cgroup v2 files. MemoryMax is memory.max as the file
// writes it (max for no limit); CPUUsageUsec is cpu.stat's usage_usec, the CPU time of every
// process of the container in microseconds. MemoryMax, MemoryEvents, CPUMax and CPUUsageUsec are
// nil where their file was not read.
type CgroupSnapshot struct {
	MemoryCurrent uint64            `json:"memory_current"`
	MemoryStat    map[string]uint64 `json:"memory_stat"`
	IOStat        []IOStatEntry     `json:"io_stat"`
	FSType        string            `json:"fs_type"`
	MemoryMax     *string           `json:"memory_max"`
	MemoryEvents  map[string]uint64 `json:"memory_events"`
	CPUMax        *CPUMax           `json:"cpu_max"`
	CPUUsageUsec  *uint64           `json:"cpu_usage_usec"`
}

// CPUMax is cpu.max (results-v1.schema.json, cpu_max): the container may use QuotaUsec
// microseconds of CPU in each PeriodUsec, so its limit is QuotaUsec/PeriodUsec cores; QuotaUsec is
// nil where the file writes max, for no limit.
type CPUMax struct {
	QuotaUsec  *uint64 `json:"quota_usec"`
	PeriodUsec uint64  `json:"period_usec"`
}

// IOStatEntry is one device's line of io.stat.
type IOStatEntry struct {
	Device string `json:"device"`
	RBytes uint64 `json:"rbytes"`
	WBytes uint64 `json:"wbytes"`
	RIOs   uint64 `json:"rios"`
	WIOs   uint64 `json:"wios"`
	DBytes uint64 `json:"dbytes"`
	DIOs   uint64 `json:"dios"`
}

// ProcSnapshot is one read of a process's /proc files and its network namespace's TCP sockets.
// GoMemLimit is the GOMEMLIMIT of the process's environment, "" where it holds none, and nil where
// the environment was not read.
type ProcSnapshot struct {
	IO         ProcIO            `json:"io"`
	Status     ProcStatus        `json:"status"`
	Stat       ProcStat          `json:"stat"`
	NetTCP     []ProcNetTCPEntry `json:"net_tcp"`
	GoMemLimit *string           `json:"gomemlimit"`
}

// ProcIO is /proc/<pid>/io.
type ProcIO struct {
	RChar               uint64 `json:"rchar"`
	WChar               uint64 `json:"wchar"`
	SyscR               uint64 `json:"syscr"`
	SyscW               uint64 `json:"syscw"`
	ReadBytes           uint64 `json:"read_bytes"`
	WriteBytes          uint64 `json:"write_bytes"`
	CancelledWriteBytes uint64 `json:"cancelled_write_bytes"`
}

// ProcStatus is the part of /proc/<pid>/status a read keeps; sizes are in kB as the file gives
// them.
type ProcStatus struct {
	Name                     string `json:"name"`
	State                    string `json:"state"`
	Pid                      int    `json:"pid"`
	PPid                     int    `json:"ppid"`
	Threads                  int    `json:"threads"`
	VmPeakKB                 uint64 `json:"vm_peak_kb"`
	VmSizeKB                 uint64 `json:"vm_size_kb"`
	VmHWMKB                  uint64 `json:"vm_hwm_kb"`
	VmRSSKB                  uint64 `json:"vm_rss_kb"`
	RssAnonKB                uint64 `json:"rss_anon_kb"`
	RssFileKB                uint64 `json:"rss_file_kb"`
	VmSwapKB                 uint64 `json:"vm_swap_kb"`
	VoluntaryCtxtSwitches    uint64 `json:"voluntary_ctxt_switches"`
	NonvoluntaryCtxtSwitches uint64 `json:"nonvoluntary_ctxt_switches"`
}

// ProcStat is the part of /proc/<pid>/stat a read keeps. UTime and STime are in clock ticks,
// RSSPages in pages.
type ProcStat struct {
	Pid        int    `json:"pid"`
	Comm       string `json:"comm"`
	State      string `json:"state"`
	PPid       int    `json:"ppid"`
	MinFlt     uint64 `json:"minflt"`
	MajFlt     uint64 `json:"majflt"`
	UTime      uint64 `json:"utime"`
	STime      uint64 `json:"stime"`
	NumThreads int    `json:"num_threads"`
	StartTime  uint64 `json:"starttime"`
	VSize      uint64 `json:"vsize"`
	RSSPages   uint64 `json:"rss_pages"`
}

// ProcNetTCPEntry is one IPv4 socket of /proc/net/tcp.
type ProcNetTCPEntry struct {
	Local   netip.AddrPort `json:"local"`
	Remote  netip.AddrPort `json:"remote"`
	State   uint8          `json:"state"`
	TxQueue uint64         `json:"tx_queue"`
	RxQueue uint64         `json:"rx_queue"`
	UID     int            `json:"uid"`
	Inode   uint64         `json:"inode"`
}

// ParseMemoryCurrent reads memory.current.
func ParseMemoryCurrent(data []byte) (uint64, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("memory.current: %w", err)
	}
	return n, nil
}

// ParseMemoryStat reads memory.stat: one `<name> <bytes or count>` per line.
func ParseMemoryStat(data []byte) (map[string]uint64, error) {
	return parseCgroupCounts("memory.stat", data)
}

// ParseMemoryEvents reads memory.events: one `<event> <count>` per line.
func ParseMemoryEvents(data []byte) (map[string]uint64, error) {
	return parseCgroupCounts("memory.events", data)
}

// ParseMemoryMax reads memory.max: a byte count, or max for no limit.
func ParseMemoryMax(data []byte) (string, error) {
	text := strings.TrimSpace(string(data))
	if text != "max" {
		if _, err := strconv.ParseUint(text, 10, 64); err != nil {
			return "", fmt.Errorf("memory.max: %w", err)
		}
	}
	return text, nil
}

// parseCgroupCounts reads a cgroup file of one `<name> <value>` per line.
func parseCgroupCounts(file string, data []byte) (map[string]uint64, error) {
	counts := map[string]uint64{}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s: line %q is not <name> <value>", file, strings.TrimSpace(line))
		}
		n, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", file, fields[0], err)
		}
		counts[fields[0]] = n
	}
	if len(counts) == 0 {
		return nil, fmt.Errorf("%s: empty", file)
	}
	return counts, nil
}

// ParseCPUMax reads cpu.max: `<quota> <period>` in microseconds, the quota max for no limit.
func ParseCPUMax(data []byte) (CPUMax, error) {
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return CPUMax{}, fmt.Errorf("cpu.max: %q is not <quota> <period>", strings.TrimSpace(string(data)))
	}
	var limit CPUMax
	if fields[0] != "max" {
		quota, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return CPUMax{}, fmt.Errorf("cpu.max quota: %w", err)
		}
		limit.QuotaUsec = &quota
	}
	period, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || period == 0 {
		return CPUMax{}, fmt.Errorf("cpu.max: period %q is not a positive count of microseconds", fields[1])
	}
	limit.PeriodUsec = period
	return limit, nil
}

// ParseCPUStatUsage reads cpu.stat's usage_usec: one `<name> <microseconds or count>` per line.
func ParseCPUStatUsage(data []byte) (uint64, error) {
	counts, err := parseCgroupCounts("cpu.stat", data)
	if err != nil {
		return 0, err
	}
	usage, ok := counts["usage_usec"]
	if !ok {
		return 0, errors.New("cpu.stat: no usage_usec")
	}
	return usage, nil
}

// ParseIOStat reads io.stat: one `<major>:<minor> <key>=<value>...` per device.
func ParseIOStat(data []byte) ([]IOStatEntry, error) {
	var entries []IOStatEntry
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		e := IOStatEntry{Device: fields[0]}
		for _, kv := range fields[1:] {
			key, value, ok := strings.Cut(kv, "=")
			if !ok {
				return nil, fmt.Errorf("io.stat %s: %q is not <key>=<value>", e.Device, kv)
			}
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("io.stat %s %s: %w", e.Device, key, err)
			}
			switch key {
			case "rbytes":
				e.RBytes = n
			case "wbytes":
				e.WBytes = n
			case "rios":
				e.RIOs = n
			case "wios":
				e.WIOs = n
			case "dbytes":
				e.DBytes = n
			case "dios":
				e.DIOs = n
			}
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// ReadCgroupDir reads the cgroup v2 files of dir, as /sys/fs/cgroup in a container. io.stat is
// read where the io controller gives it. memory.max, memory.events, cpu.max and cpu.stat are read
// where they can be; each one's failure leaves it not read and fails nothing else.
func ReadCgroupDir(dir string) (CgroupSnapshot, error) {
	var s CgroupSnapshot
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return CgroupSnapshot{}, fmt.Errorf("statfs %s: %w", dir, err)
	}
	magic := int64(st.Type)
	s.FSType = fsTypeNames[magic]
	if s.FSType == "" {
		s.FSType = fmt.Sprintf("0x%x", magic)
	}
	data, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err == nil {
		s.MemoryCurrent, err = ParseMemoryCurrent(data)
	}
	if err != nil {
		return CgroupSnapshot{}, err
	}
	data, err = os.ReadFile(filepath.Join(dir, "memory.stat"))
	if err == nil {
		s.MemoryStat, err = ParseMemoryStat(data)
	}
	if err != nil {
		return CgroupSnapshot{}, err
	}
	data, err = os.ReadFile(filepath.Join(dir, "io.stat"))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return CgroupSnapshot{}, err
	default:
		if s.IOStat, err = ParseIOStat(data); err != nil {
			return CgroupSnapshot{}, err
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "memory.max")); err == nil {
		if limit, err := ParseMemoryMax(data); err == nil {
			s.MemoryMax = &limit
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "memory.events")); err == nil {
		s.MemoryEvents, _ = ParseMemoryEvents(data)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "cpu.max")); err == nil {
		if limit, err := ParseCPUMax(data); err == nil {
			s.CPUMax = &limit
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "cpu.stat")); err == nil {
		if usage, err := ParseCPUStatUsage(data); err == nil {
			s.CPUUsageUsec = &usage
		}
	}
	return s, nil
}

// ParseProcIO reads /proc/<pid>/io.
func ParseProcIO(data []byte) (ProcIO, error) {
	var p ProcIO
	fields := map[string]*uint64{
		"rchar":                 &p.RChar,
		"wchar":                 &p.WChar,
		"syscr":                 &p.SyscR,
		"syscw":                 &p.SyscW,
		"read_bytes":            &p.ReadBytes,
		"write_bytes":           &p.WriteBytes,
		"cancelled_write_bytes": &p.CancelledWriteBytes,
	}
	seen := 0
	for line := range strings.Lines(string(data)) {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		dst, required := fields[key]
		if !required {
			continue
		}
		if dst == nil {
			return ProcIO{}, fmt.Errorf("proc io: %s twice", key)
		}
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return ProcIO{}, fmt.Errorf("proc io %s: %w", key, err)
		}
		*dst = n
		fields[key] = nil // Keep the key to distinguish repeats from unknown fields.
		seen++
	}
	if seen != len(fields) {
		return ProcIO{}, fmt.Errorf("proc io: %d of its %d values", seen, len(fields))
	}
	return p, nil
}

// ParseProcStatus reads /proc/<pid>/status.
func ParseProcStatus(data []byte) (ProcStatus, error) {
	var p ProcStatus
	kb := map[string]*uint64{
		"VmPeak":  &p.VmPeakKB,
		"VmSize":  &p.VmSizeKB,
		"VmHWM":   &p.VmHWMKB,
		"VmRSS":   &p.VmRSSKB,
		"RssAnon": &p.RssAnonKB,
		"RssFile": &p.RssFileKB,
		"VmSwap":  &p.VmSwapKB,
	}
	counts := map[string]*uint64{
		"voluntary_ctxt_switches":    &p.VoluntaryCtxtSwitches,
		"nonvoluntary_ctxt_switches": &p.NonvoluntaryCtxtSwitches,
	}
	ints := map[string]*int{"Pid": &p.Pid, "PPid": &p.PPid, "Threads": &p.Threads}
	for line := range strings.Lines(string(data)) {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		var err error
		switch {
		case key == "Name":
			p.Name = value
		case key == "State":
			p.State = value
		case kb[key] != nil:
			*kb[key], err = strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(value, "kB")), 10, 64)
		case counts[key] != nil:
			*counts[key], err = strconv.ParseUint(value, 10, 64)
		case ints[key] != nil:
			*ints[key], err = strconv.Atoi(value)
		}
		if err != nil {
			return ProcStatus{}, fmt.Errorf("proc status %s: %w", key, err)
		}
	}
	if p.Name == "" || p.Pid == 0 {
		return ProcStatus{}, errors.New("proc status: no Name or Pid")
	}
	return p, nil
}

// ParseProcStat reads /proc/<pid>/stat. comm runs to the line's last ')', since a process may
// name itself with spaces and parentheses.
func ParseProcStat(data []byte) (ProcStat, error) {
	line := string(bytes.TrimSpace(data))
	open, end := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
	if open < 1 || end < open {
		return ProcStat{}, fmt.Errorf("proc stat: no (comm) in %q", line)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line[:open]))
	if err != nil {
		return ProcStat{}, fmt.Errorf("proc stat pid: %w", err)
	}
	// rest[i] is field i+3 of proc(5): the state, then ppid, ... rss at field 24.
	rest := strings.Fields(line[end+1:])
	if len(rest) < 22 {
		return ProcStat{}, fmt.Errorf("proc stat: %d fields after comm, want at least 22", len(rest))
	}
	p := ProcStat{Pid: pid, Comm: line[open+1 : end], State: rest[0]}
	u := func(field int) uint64 {
		if err != nil {
			return 0
		}
		var n uint64
		n, err = strconv.ParseUint(rest[field-3], 10, 64)
		return n
	}
	p.PPid = int(u(4))
	p.MinFlt, p.MajFlt = u(10), u(12)
	p.UTime, p.STime = u(14), u(15)
	p.NumThreads = int(u(20))
	p.StartTime, p.VSize, p.RSSPages = u(22), u(23), u(24)
	if err != nil {
		return ProcStat{}, fmt.Errorf("proc stat: %w", err)
	}
	return p, nil
}

// ParseProcNetTCP reads /proc/net/tcp: its IPv4 sockets with their queues.
func ParseProcNetTCP(data []byte) ([]ProcNetTCPEntry, error) {
	var entries []ProcNetTCPEntry
	for line := range strings.Lines(string(data)) {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == "sl" {
			continue
		}
		if len(f) < 10 {
			return nil, fmt.Errorf("proc net tcp: short line %q", strings.TrimSpace(line))
		}
		e, err := parseProcNetTCPLine(f)
		if err != nil {
			return nil, fmt.Errorf("proc net tcp %s %w", f[0], err)
		}
		entries = append(entries, e)
	}
	return entries, nil
}

func parseProcNetTCPLine(f []string) (ProcNetTCPEntry, error) {
	var e ProcNetTCPEntry
	var err error
	if e.Local, err = parseProcNetAddr(f[1]); err != nil {
		return e, err
	}
	if e.Remote, err = parseProcNetAddr(f[2]); err != nil {
		return e, err
	}
	state, err := strconv.ParseUint(f[3], 16, 8)
	if err != nil {
		return e, fmt.Errorf("state: %w", err)
	}
	e.State = uint8(state)
	tx, rx, ok := strings.Cut(f[4], ":")
	if !ok {
		return e, fmt.Errorf("queues %q are not tx:rx", f[4])
	}
	if e.TxQueue, err = strconv.ParseUint(tx, 16, 64); err != nil {
		return e, fmt.Errorf("tx_queue: %w", err)
	}
	if e.RxQueue, err = strconv.ParseUint(rx, 16, 64); err != nil {
		return e, fmt.Errorf("rx_queue: %w", err)
	}
	if e.UID, err = strconv.Atoi(f[7]); err != nil {
		return e, fmt.Errorf("uid: %w", err)
	}
	if e.Inode, err = strconv.ParseUint(f[9], 10, 64); err != nil {
		return e, fmt.Errorf("inode: %w", err)
	}
	return e, nil
}

// parseProcNetAddr reads `<address>:<port>` in hex, the IPv4 address in host (little-endian)
// byte order.
func parseProcNetAddr(s string) (netip.AddrPort, error) {
	addr, port, ok := strings.Cut(s, ":")
	if !ok || len(addr) != 8 {
		return netip.AddrPort{}, fmt.Errorf("address %q is not an IPv4 <address>:<port>", s)
	}
	b, err := hex.DecodeString(addr)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("address %q: %w", s, err)
	}
	p, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("port %q: %w", s, err)
	}
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{b[3], b[2], b[1], b[0]}), uint16(p)), nil
}

// ReadProcPID reads pid's io, status and stat under procRoot, and the TCP sockets of its
// network namespace. Its environment's GOMEMLIMIT is read where the environment can be; that read
// failing leaves it not read and fails nothing else.
func ReadProcPID(procRoot string, pid int) (ProcSnapshot, error) {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	read := func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) }
	var s ProcSnapshot
	data, err := read("io")
	if err == nil {
		s.IO, err = ParseProcIO(data)
	}
	if err != nil {
		return ProcSnapshot{}, err
	}
	if data, err = read("status"); err == nil {
		s.Status, err = ParseProcStatus(data)
	}
	if err != nil {
		return ProcSnapshot{}, err
	}
	if data, err = read("stat"); err == nil {
		s.Stat, err = ParseProcStat(data)
	}
	if err != nil {
		return ProcSnapshot{}, err
	}
	if data, err = read(filepath.Join("net", "tcp")); err == nil {
		s.NetTCP, err = ParseProcNetTCP(data)
	}
	if err != nil {
		return ProcSnapshot{}, err
	}
	if data, err := read("environ"); err == nil {
		s.GoMemLimit = new(environValue(data, "GOMEMLIMIT"))
	}
	return s, nil
}

// environValue is name's value in /proc/<pid>/environ's NUL-separated entries, the first where the
// environment names it twice, as Go's runtime reads it; "" where it names none.
func environValue(environ []byte, name string) string {
	for entry := range strings.SplitSeq(string(environ), "\x00") {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value
		}
	}
	return ""
}
