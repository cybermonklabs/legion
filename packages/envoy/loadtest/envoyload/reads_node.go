package envoyload

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// The TCP states of /proc/net/tcp a NATS read counts.
const (
	TCPEstablished uint8 = 0x01
	TCPTimeWait    uint8 = 0x06
	TCPListen      uint8 = 0x0A
)

var fsTypeNames = map[int64]string{
	0x63677270: "cgroup2fs",
	0x0027e0eb: "cgroupfs",
	0x01021994: "tmpfs",
}

// CgroupSnapshot is one read of a container's cgroup v2 files. MemoryMax is memory.max as the file
// writes it (max for no limit); it, MemoryEvents and IOPressure are nil where their file was not
// read. IOPressure is io.pressure by its line's name, some or full.
type CgroupSnapshot struct {
	MemoryCurrent uint64              `json:"memory_current"`
	MemoryStat    map[string]uint64   `json:"memory_stat"`
	IOStat        []IOStatEntry       `json:"io_stat"`
	IOPressure    map[string]Pressure `json:"io_pressure"`
	FSType        string              `json:"fs_type"`
	MemoryMax     *string             `json:"memory_max"`
	MemoryEvents  map[string]uint64   `json:"memory_events"`
}

// Pressure is one line of a cgroup pressure file: the share of time, in percent, that some or all
// of the container's tasks stalled over the last 10, 60 and 300 seconds, and the whole time they
// have stalled, in microseconds.
type Pressure struct {
	Avg10   float64 `json:"avg10"`
	Avg60   float64 `json:"avg60"`
	Avg300  float64 `json:"avg300"`
	TotalUS uint64  `json:"total_us"`
}

var stepNodeFiles = []string{"memory.current", "memory.stat", "io.stat", "io.pressure", "diskstats"}

func (a nodeAnswer) file(name string) []byte {
	if name == "diskstats" {
		return []byte(a.Disk)
	}
	return a.Cgroup.file(name)
}

func (s CgroupSnapshot) file(name string) []byte {
	var text strings.Builder
	switch name {
	case "memory.current":
		fmt.Fprintln(&text, s.MemoryCurrent)
	case "memory.stat":
		for key, value := range s.MemoryStat {
			fmt.Fprintf(&text, "%s %d\n", key, value)
		}
	case "io.stat":
		for _, e := range s.IOStat {
			fmt.Fprintf(&text, "%s rbytes=%d wbytes=%d rios=%d wios=%d dbytes=%d dios=%d\n",
				e.Device, e.RBytes, e.WBytes, e.RIOs, e.WIOs, e.DBytes, e.DIOs)
		}
	case "io.pressure":
		for _, line := range slices.Sorted(maps.Keys(s.IOPressure)) {
			p := s.IOPressure[line]
			fmt.Fprintf(&text, "%s avg10=%.2f avg60=%.2f avg300=%.2f total=%d\n", line, p.Avg10, p.Avg60, p.Avg300, p.TotalUS)
		}
	}
	return []byte(text.String())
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

// ProcStat is the part of /proc/<pid>/stat a read keeps. UTime and STime are in clock ticks, and so
// are CUTime and CSTime, those of the children the process has reaped; RSSPages is in pages.
type ProcStat struct {
	Pid        int    `json:"pid"`
	Comm       string `json:"comm"`
	State      string `json:"state"`
	PPid       int    `json:"ppid"`
	MinFlt     uint64 `json:"minflt"`
	MajFlt     uint64 `json:"majflt"`
	UTime      uint64 `json:"utime"`
	STime      uint64 `json:"stime"`
	CUTime     uint64 `json:"cutime"`
	CSTime     uint64 `json:"cstime"`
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

// DiskStat is what one disk has completed since it was attached, after the kernel merged neighbouring
// requests, which is what a disk's rating limits. A container's io.stat counts each request before
// that, and leaves out the file system's journal and metadata.
type DiskStat struct {
	Device       string `json:"device"`
	Reads        uint64 `json:"reads"`
	ReadBytes    uint64 `json:"read_bytes"`
	Writes       uint64 `json:"writes"`
	WritesMerged uint64 `json:"writes_merged"`
	WriteBytes   uint64 `json:"write_bytes"`
	BusyMS       uint64 `json:"busy_ms"`
}

const diskSectorBytes = 512

// ParseDiskLine reads one line of /proc/diskstats.
func ParseDiskLine(line string) (*DiskStat, error) {
	fields := strings.Fields(line)
	if len(fields) < 14 {
		return nil, fmt.Errorf("diskstats: line %q has %d fields, fewer than 14", strings.TrimSpace(line), len(fields))
	}
	counts := make([]uint64, 11)
	for i := range counts {
		n, err := strconv.ParseUint(fields[3+i], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("diskstats %s: %w", fields[2], err)
		}
		counts[i] = n
	}
	return &DiskStat{Device: fields[2], Reads: counts[0], ReadBytes: counts[2] * diskSectorBytes,
		Writes: counts[4], WritesMerged: counts[5], WriteBytes: counts[6] * diskSectorBytes, BusyMS: counts[9]}, nil
}

func readDiskLine(procRoot, dir string) (string, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		return "", fmt.Errorf("stat %s: %w", dir, err)
	}
	data, err := os.ReadFile(filepath.Join(procRoot, "diskstats"))
	if err != nil {
		return "", err
	}
	major, minor := strconv.FormatUint(uint64(unix.Major(uint64(st.Dev))), 10), strconv.FormatUint(uint64(unix.Minor(uint64(st.Dev))), 10)
	for line := range strings.Lines(string(data)) {
		if fields := strings.Fields(line); len(fields) > 2 && fields[0] == major && fields[1] == minor {
			return line, nil
		}
	}
	return "", fmt.Errorf("diskstats: no line of device %s:%s, which holds %s", major, minor, dir)
}

// ParsePressure reads a pressure file: `<some or full> avg10=<percent> avg60=<percent>
// avg300=<percent> total=<microseconds>` per line.
func ParsePressure(data []byte) (map[string]Pressure, error) {
	lines := map[string]Pressure{}
	for line := range strings.Lines(string(data)) {
		var name string
		var p Pressure
		if _, err := fmt.Sscanf(line, "%s avg10=%f avg60=%f avg300=%f total=%d", &name, &p.Avg10, &p.Avg60, &p.Avg300, &p.TotalUS); err != nil {
			return nil, fmt.Errorf("pressure: line %q: %w", strings.TrimSpace(line), err)
		}
		lines[name] = p
	}
	if len(lines) == 0 {
		return nil, errors.New("pressure: empty")
	}
	return lines, nil
}

// ReadCgroupDir reads the cgroup v2 files of dir, as /sys/fs/cgroup in a container. io.stat is
// read where the io controller gives it. memory.max, memory.events and io.pressure are read where
// they can be; one's failure leaves it not read and fails nothing else.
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
	if data, err := os.ReadFile(filepath.Join(dir, "io.pressure")); err == nil {
		s.IOPressure, _ = ParsePressure(data)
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
		fields[key] = nil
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
	p.UTime, p.STime, p.CUTime, p.CSTime = u(14), u(15), u(16), u(17)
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

func environValue(environ []byte, name string) string {
	for entry := range strings.SplitSeq(string(environ), "\x00") {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value
		}
	}
	return ""
}

type processTree struct {
	pid   int
	start uint64
}

type processTreeSample struct {
	processes     int
	memory, ticks uint64
}

const processTreeReads = 10

func newProcessTree(proc fs.FS, pid int) (processTree, error) {
	root, err := readProcStat(proc, pid)
	return processTree{pid: pid, start: root.StartTime}, err
}

func (p processTree) sample(proc fs.FS) (processTreeSample, error) {
	for range processTreeReads {
		before, err := p.root(proc)
		if err != nil {
			return processTreeSample{}, err
		}
		sample, err := p.read(proc, before)
		if err != nil {
			return processTreeSample{}, err
		}
		after, err := p.root(proc)
		if err != nil {
			return processTreeSample{}, err
		}
		if after.CUTime+after.CSTime == before.CUTime+before.CSTime {
			return sample, nil
		}
	}
	return processTreeSample{}, fmt.Errorf("process tree of PID %d: a child of it ended during each of %d reads", p.pid, processTreeReads)
}

func (p processTree) root(proc fs.FS) (ProcStat, error) {
	root, err := readProcStat(proc, p.pid)
	if err == nil && root.StartTime != p.start {
		err = fmt.Errorf("another process has the PID: it started at tick %d, not %d", root.StartTime, p.start)
	}
	if err != nil {
		return ProcStat{}, fmt.Errorf("process tree of PID %d: %w", p.pid, err)
	}
	return root, nil
}

func (p processTree) read(proc fs.FS, root ProcStat) (processTreeSample, error) {
	entries, err := fs.ReadDir(proc, ".")
	if err != nil {
		return processTreeSample{}, fmt.Errorf("process tree of PID %d: %w", p.pid, err)
	}
	children := map[int][]ProcStat{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := readProcStat(proc, pid)
		if processGone(err) {
			continue
		}
		if err != nil {
			return processTreeSample{}, fmt.Errorf("process tree of PID %d: %w", p.pid, err)
		}
		children[stat.PPid] = append(children[stat.PPid], stat)
	}
	var sample processTreeSample
	tree := []ProcStat{root}
	for ; sample.processes < len(tree); sample.processes++ {
		member := tree[sample.processes]
		tree = append(tree, children[member.Pid]...)
		memory, err := readProportionalMemory(proc, member.Pid)
		if err != nil && (member.Pid == p.pid || !processGone(err)) {
			return processTreeSample{}, fmt.Errorf("process tree of PID %d: %w", p.pid, err)
		}
		sample.memory += memory
		sample.ticks += member.UTime + member.STime + member.CUTime + member.CSTime
	}
	return sample, nil
}

func processGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func readProcStat(proc fs.FS, pid int) (ProcStat, error) {
	raw, err := fs.ReadFile(proc, fmt.Sprintf("%d/stat", pid))
	if err != nil {
		return ProcStat{}, err
	}
	stat, err := ParseProcStat(raw)
	if err == nil && stat.Pid != pid {
		err = fmt.Errorf("the stat of PID %d names PID %d: %w", pid, stat.Pid, syscall.ESRCH)
	}
	return stat, err
}

func readProportionalMemory(proc fs.FS, pid int) (uint64, error) {
	raw, err := fs.ReadFile(proc, fmt.Sprintf("%d/smaps", pid))
	if err != nil {
		return 0, err
	}
	var kb uint64
	mapped := false
	for line := range bytes.Lines(raw) {
		value, ok := bytes.CutPrefix(line, []byte("Pss:"))
		if !ok {
			continue
		}
		share, err := strconv.ParseUint(string(bytes.TrimSpace(bytes.TrimSuffix(bytes.TrimSpace(value), []byte("kB")))), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("the smaps of PID %d: %w", pid, err)
		}
		kb, mapped = kb+share, true
	}
	if !mapped {
		return 0, fmt.Errorf("the smaps of PID %d hold no mapping: %w", pid, syscall.ESRCH)
	}
	return kb * 1024, nil
}
