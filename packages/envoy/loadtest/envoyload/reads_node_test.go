package envoyload

import (
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// writeTestFiles writes each name's content under dir, making its directories.
func writeTestFiles(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheNodeReadsParseTheCapturedCgroupFiles(t *testing.T) {
	t.Parallel()
	memoryCurrent := capturedBytes(t, "node/memory.current")
	memoryStat := capturedBytes(t, "node/memory.stat")
	ioStat := capturedBytes(t, "node/io.stat")

	current, err := ParseMemoryCurrent(memoryCurrent)
	if err != nil || current != 22736896 {
		t.Errorf("memory.current: got %d, %v, want 22736896", current, err)
	}

	stat, err := ParseMemoryStat(memoryStat)
	if err != nil {
		t.Fatal(err)
	}
	if len(stat) != 66 {
		t.Errorf("memory.stat: got %d values, want the capture's 66", len(stat))
	}
	for name, want := range map[string]uint64{
		"anon":          14839808,
		"file":          1376256,
		"kernel":        2822144,
		"inactive_anon": 14639104,
		"active_file":   942080,
		"slab":          1052392,
		"pgfault":       1191085,
		"pgmajfault":    1,
		"thp_swpout":    0,
	} {
		if got, ok := stat[name]; !ok || got != want {
			t.Errorf("memory.stat %s: got %d (present %v), want %d", name, got, ok, want)
		}
	}

	wantIO := []IOStatEntry{{Device: "259:0", RBytes: 12288, WBytes: 1384448, RIOs: 3, WIOs: 330}}
	entries, err := ParseIOStat(ioStat)
	if err != nil || !slices.Equal(entries, wantIO) {
		t.Errorf("io.stat: got %+v, %v, want %+v", entries, err, wantIO)
	}

	// The name ReadCgroupDir gives the cgroup v2 filesystem is the one `stat -fc %T` printed.
	if got, want := fsTypeNames[0x63677270], strings.TrimSpace(string(capturedBytes(t, "node/cgroup-fs-type.txt"))); got != want || want != "cgroup2fs" {
		t.Errorf("the cgroup v2 filesystem is named %q, the capture %q", got, want)
	}

	dir := t.TempDir()
	writeTestFiles(t, dir, map[string][]byte{"memory.current": memoryCurrent, "memory.stat": memoryStat, "io.stat": ioStat})
	snap, err := ReadCgroupDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if snap.MemoryCurrent != 22736896 || !reflect.DeepEqual(snap.MemoryStat, stat) || !slices.Equal(snap.IOStat, wantIO) || snap.FSType == "" {
		t.Errorf("ReadCgroupDir: got %+v", snap)
	}

	noIO := t.TempDir()
	writeTestFiles(t, noIO, map[string][]byte{"memory.current": memoryCurrent, "memory.stat": memoryStat})
	if snap, err := ReadCgroupDir(noIO); err != nil || snap.IOStat != nil || snap.MemoryCurrent != 22736896 {
		t.Errorf("a cgroup without the io controller: got %+v, %v", snap, err)
	}
	if _, err := ReadCgroupDir(filepath.Join(noIO, "absent")); err == nil {
		t.Error("ReadCgroupDir read a directory that does not exist")
	}

	for what, refused := range map[string]func() error{
		"memory.current of max":      func() error { _, err := ParseMemoryCurrent([]byte("max\n")); return err },
		"memory.stat without values": func() error { _, err := ParseMemoryStat([]byte("anon\n")); return err },
		"empty memory.stat":          func() error { _, err := ParseMemoryStat(nil); return err },
		"io.stat without =":          func() error { _, err := ParseIOStat([]byte("259:0 rbytes\n")); return err },
	} {
		if refused() == nil {
			t.Errorf("%s was read", what)
		}
	}
}

// The node reads its container's memory.max and memory.events and the GOMEMLIMIT of its server's
// environment. A file it cannot read or parse is not read, and fails no other read.
func TestTheNodeReadsTheContainersMemoryAndGoMemLimit(t *testing.T) {
	t.Parallel()
	memoryCurrent := capturedBytes(t, "node/memory.current")
	memoryStat := capturedBytes(t, "node/memory.stat")
	dir := t.TempDir()
	writeTestFiles(t, dir, map[string][]byte{"memory.current": memoryCurrent, "memory.stat": memoryStat,
		"memory.max": []byte("10737418240\n"), "memory.events": []byte("low 0\nhigh 0\nmax 37\noom 1\noom_kill 1\noom_group_kill 0\n")})
	snap, err := ReadCgroupDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	wantEvents := map[string]uint64{"low": 0, "high": 0, "max": 37, "oom": 1, "oom_kill": 1, "oom_group_kill": 0}
	if snap.MemoryMax == nil || *snap.MemoryMax != "10737418240" || !reflect.DeepEqual(snap.MemoryEvents, wantEvents) {
		t.Errorf("ReadCgroupDir: memory.max %v, memory.events %v; want 10737418240 and %v", snap.MemoryMax, snap.MemoryEvents, wantEvents)
	}
	writeTestFiles(t, dir, map[string][]byte{"memory.max": []byte("max\n")})
	if snap, err := ReadCgroupDir(dir); err != nil || snap.MemoryMax == nil || *snap.MemoryMax != "max" {
		t.Errorf("a cgroup with no limit: memory.max %v, %v; want max", snap.MemoryMax, err)
	}
	for name, files := range map[string]map[string][]byte{
		"absent":    {},
		"malformed": {"memory.max": []byte("ten gibibytes\n"), "memory.events": []byte("oom_kill\n")},
	} {
		dir := t.TempDir()
		writeTestFiles(t, dir, map[string][]byte{"memory.current": memoryCurrent, "memory.stat": memoryStat})
		writeTestFiles(t, dir, files)
		if snap, err := ReadCgroupDir(dir); err != nil || snap.MemoryCurrent != 22736896 || snap.MemoryMax != nil || snap.MemoryEvents != nil {
			t.Errorf("%s memory.max and memory.events: got %v and %v, %v; want both not read beside memory.current", name, snap.MemoryMax, snap.MemoryEvents, err)
		}
	}

	proc := map[string][]byte{"29/io": capturedBytes(t, "node/proc-io"), "29/status": capturedBytes(t, "node/proc-status"),
		"29/stat": capturedBytes(t, "node/proc-stat"), "29/net/tcp": capturedBytes(t, "node/proc-net-tcp")}
	for _, row := range []struct {
		name    string
		environ []byte
		want    *string
	}{
		{"set", []byte("PATH=/usr/bin\x00XGOMEMLIMIT=1MiB\x00GOMEMLIMIT=8192MiB\x00GOMEMLIMIT=1MiB\x00HOME=/work/home-nats-0\x00"), new("8192MiB")},
		{"unset", []byte("PATH=/usr/bin\x00HOME=/work/home-nats-0\x00"), new("")},
		{"not read", nil, nil},
	} {
		root := t.TempDir()
		writeTestFiles(t, root, proc)
		if row.environ != nil {
			writeTestFiles(t, root, map[string][]byte{"29/environ": row.environ})
		}
		snap, err := ReadProcPID(root, 29)
		if err != nil || snap.Status.Pid != 29 || !reflect.DeepEqual(snap.GoMemLimit, row.want) {
			t.Errorf("GOMEMLIMIT %s: got %s, %v; want %s beside the other proc reads", row.name, workloadRaw(snap.GoMemLimit), err, workloadRaw(row.want))
		}
	}
}

// The node reads its container's cpu.max, the quota and period of its CPU limit (no quota for no
// limit), and the CPU time cpu.stat's usage_usec counts. A file it cannot read or parse is not read,
// and fails no other read.
func TestTheNodeReadsTheContainersCPULimitAndUsage(t *testing.T) {
	t.Parallel()
	memoryCurrent := capturedBytes(t, "node/memory.current")
	memoryStat := capturedBytes(t, "node/memory.stat")
	cpuStat := []byte("usage_usec 81234567\nuser_usec 70000000\nsystem_usec 11234567\nnr_periods 912\nnr_throttled 3\nthrottled_usec 40000\nnr_bursts 0\nburst_usec 0\n")
	for _, row := range []struct {
		name  string
		files map[string][]byte
		max   *CPUMax
		usage *uint64
	}{
		{"a limit of two cores", map[string][]byte{"cpu.max": []byte("200000 100000\n"), "cpu.stat": cpuStat}, &CPUMax{QuotaUsec: new(uint64(200000)), PeriodUsec: 100000}, new(uint64(81234567))},
		{"no limit", map[string][]byte{"cpu.max": []byte("max 100000\n"), "cpu.stat": cpuStat}, &CPUMax{PeriodUsec: 100000}, new(uint64(81234567))},
		{"absent", map[string][]byte{}, nil, nil},
		{"malformed", map[string][]byte{"cpu.max": []byte("two cores\n"), "cpu.stat": []byte("user_usec 70000000\n")}, nil, nil},
	} {
		dir := t.TempDir()
		writeTestFiles(t, dir, map[string][]byte{"memory.current": memoryCurrent, "memory.stat": memoryStat})
		writeTestFiles(t, dir, row.files)
		snap, err := ReadCgroupDir(dir)
		if err != nil || snap.MemoryCurrent != 22736896 || !reflect.DeepEqual(snap.CPUMax, row.max) || !reflect.DeepEqual(snap.CPUUsageUsec, row.usage) {
			t.Errorf("%s: cpu.max %s and usage_usec %s beside memory.current %d, %v; want %s and %s", row.name,
				workloadRaw(snap.CPUMax), workloadRaw(snap.CPUUsageUsec), snap.MemoryCurrent, err, workloadRaw(row.max), workloadRaw(row.usage))
		}
	}
	for what, refused := range map[string]func() error{
		"cpu.max with no period":        func() error { _, err := ParseCPUMax([]byte("200000\n")); return err },
		"cpu.max with a zero period":    func() error { _, err := ParseCPUMax([]byte("200000 0\n")); return err },
		"cpu.max with a negative quota": func() error { _, err := ParseCPUMax([]byte("-1 100000\n")); return err },
		"cpu.stat with no usage_usec":   func() error { _, err := ParseCPUStatUsage([]byte("user_usec 7\n")); return err },
	} {
		if refused() == nil {
			t.Errorf("%s was read", what)
		}
	}
}

func TestTheProcessReadsParseTheCapturedProcFiles(t *testing.T) {
	t.Parallel()
	procIO := capturedBytes(t, "node/proc-io")
	procStatus := capturedBytes(t, "node/proc-status")
	procStat := capturedBytes(t, "node/proc-stat")
	procNetTCP := capturedBytes(t, "node/proc-net-tcp")

	wantIO := ProcIO{
		RChar:               12291381,
		WChar:               20414275,
		SyscR:               38704,
		SyscW:               21547,
		ReadBytes:           12288,
		WriteBytes:          1515520,
		CancelledWriteBytes: 278528,
	}
	if got, err := ParseProcIO(procIO); err != nil || got != wantIO {
		t.Errorf("proc io: got %+v, %v, want %+v", got, err, wantIO)
	}

	wantStatus := ProcStatus{
		Name:                     "nats-server",
		State:                    "S (sleeping)",
		Pid:                      29,
		PPid:                     1,
		Threads:                  8,
		VmPeakKB:                 1277492,
		VmSizeKB:                 1277492,
		VmHWMKB:                  28948,
		VmRSSKB:                  28948,
		RssAnonKB:                13032,
		RssFileKB:                15916,
		VoluntaryCtxtSwitches:    9,
		NonvoluntaryCtxtSwitches: 1,
	}
	if got, err := ParseProcStatus(procStatus); err != nil || got != wantStatus {
		t.Errorf("proc status: got %+v, %v, want %+v", got, err, wantStatus)
	}

	wantStat := ProcStat{
		Pid:        29,
		Comm:       "nats-server",
		State:      "S",
		PPid:       1,
		MinFlt:     5871,
		MajFlt:     1,
		UTime:      173,
		STime:      103,
		NumThreads: 8,
		StartTime:  197888,
		VSize:      1308151808,
		RSSPages:   5922,
	}
	if got, err := ParseProcStat(procStat); err != nil || got != wantStat {
		t.Errorf("proc stat: got %+v, %v, want %+v", got, err, wantStat)
	}
	// A comm with spaces and parentheses ends at the line's last ')'.
	oddName := strings.Replace(string(procStat), "(nats-server)", "(a) b (c))", 1)
	wantOdd := wantStat
	wantOdd.Comm = "a) b (c)"
	if got, err := ParseProcStat([]byte(oddName)); err != nil || got != wantOdd {
		t.Errorf("proc stat of an odd comm: got %+v, %v, want %+v", got, err, wantOdd)
	}

	sockets, err := ParseProcNetTCP(procNetTCP)
	if err != nil {
		t.Fatal(err)
	}
	if len(sockets) != 139 {
		t.Fatalf("proc net tcp: got %d sockets, want the capture's 139", len(sockets))
	}
	loopback := netip.MustParseAddr("127.0.0.1")
	states := map[uint8]int{}
	var listening []uint16
	for _, s := range sockets {
		states[s.State]++
		if s.State == TCPListen {
			if s.Local.Addr() != loopback || s.Remote != netip.AddrPortFrom(netip.IPv4Unspecified(), 0) {
				t.Errorf("a listening socket %+v is not on loopback", s)
			}
			listening = append(listening, s.Local.Port())
		}
		if s.TxQueue != 0 || s.RxQueue != 0 {
			t.Errorf("socket %+v has queued bytes, which the capture has none of", s)
		}
	}
	if want := map[uint8]int{TCPEstablished: 45, TCPTimeWait: 82, TCPListen: 12}; !reflect.DeepEqual(states, want) {
		t.Errorf("proc net tcp states: got %v, want %v", states, want)
	}
	if want := []uint16{14220, 14221, 14222, 16220, 16221, 16222, 18220, 18221, 18222, 19220, 19221, 19222}; !slices.Equal(listening, want) {
		t.Errorf("listening ports: got %v, want %v", listening, want)
	}
	for i, want := range map[int]ProcNetTCPEntry{
		0:   {Local: netip.AddrPortFrom(loopback, 14220), Remote: netip.AddrPortFrom(netip.IPv4Unspecified(), 0), State: TCPListen, UID: 1000, Inode: 387265},
		14:  {Local: netip.AddrPortFrom(loopback, 16220), Remote: netip.AddrPortFrom(loopback, 44580), State: TCPEstablished, UID: 1000, Inode: 361445},
		138: {Local: netip.AddrPortFrom(loopback, 54028), Remote: netip.AddrPortFrom(loopback, 18222), State: TCPTimeWait},
	} {
		if sockets[i] != want {
			t.Errorf("socket %d: got %+v, want %+v", i, sockets[i], want)
		}
	}
	queued := "   0: 0100007F:0FA0 0100007F:C350 01 0000001A:00000F00 00:00000000 00000000  1000        0 4242 1 0000000000000000 20 4 30 10 -1\n"
	wantQueued := ProcNetTCPEntry{Local: netip.AddrPortFrom(loopback, 4000), Remote: netip.AddrPortFrom(loopback, 50000), State: TCPEstablished, TxQueue: 26, RxQueue: 3840, UID: 1000, Inode: 4242}
	if got, err := ParseProcNetTCP([]byte(queued)); err != nil || len(got) != 1 || got[0] != wantQueued {
		t.Errorf("a socket with queued bytes: got %+v, %v, want %+v", got, err, wantQueued)
	}

	root := t.TempDir()
	writeTestFiles(t, root, map[string][]byte{"29/io": procIO, "29/status": procStatus, "29/stat": procStat, "29/net/tcp": procNetTCP})
	snap, err := ReadProcPID(root, 29)
	if err != nil {
		t.Fatal(err)
	}
	if snap.IO != wantIO || snap.Status != wantStatus || snap.Stat != wantStat || !slices.Equal(snap.NetTCP, sockets) {
		t.Errorf("ReadProcPID: got %+v", snap)
	}
	if _, err := ReadProcPID(root, 30); err == nil {
		t.Error("ReadProcPID read a pid that has no files")
	}

	for what, refused := range map[string]func() error{
		"proc stat without (comm)": func() error { _, err := ParseProcStat([]byte("29 nats-server S 1")); return err },
		"short proc stat":          func() error { _, err := ParseProcStat([]byte("29 (nats-server) S 1 1 1")); return err },
		"proc io without rchar": func() error {
			_, err := ParseProcIO([]byte(strings.Replace(string(procIO), "rchar:", "xchar:", 1)))
			return err
		},
		"proc status without Pid": func() error {
			_, err := ParseProcStatus([]byte(strings.Replace(string(procStatus), "\nPid:", "\nXPid:", 1)))
			return err
		},
		"proc net tcp with an IPv6 address": func() error {
			_, err := ParseProcNetTCP([]byte(strings.Replace(queued, "0100007F:0FA0", "00000000000000000000000001000000:0FA0", 1)))
			return err
		},
	} {
		if refused() == nil {
			t.Errorf("%s was read", what)
		}
	}
}

func TestTheProcIOReadRequiresEachCounterExactlyOnce(t *testing.T) {
	t.Parallel()
	procIO := string(capturedBytes(t, "node/proc-io"))
	lines := strings.Split(strings.TrimSpace(procIO), "\n")
	if len(lines) != 7 {
		t.Fatalf("proc io capture: got %d lines, want 7", len(lines))
	}
	want := ProcIO{
		RChar:               12291381,
		WChar:               20414275,
		SyscR:               38704,
		SyscW:               21547,
		ReadBytes:           12288,
		WriteBytes:          1515520,
		CancelledWriteBytes: 278528,
	}
	reordered := slices.Clone(lines)
	slices.Reverse(reordered)
	zeroLines := make([]string, len(lines))
	wantMax := want
	wantMax.RChar = ^uint64(0)
	type testCase struct {
		name, input string
		want        ProcIO
		wantError   string
	}
	tests := []testCase{
		{"reordered", strings.Join(reordered, "\n"), want, ""},
		{"unknown fields", "future_counter: not-a-number\n\nignored line\n" + procIO + "future_counter: still-not-a-number\n", want, ""},
		{"maximum unsigned value", replaceOnce(t, procIO, lines[0], "rchar: 18446744073709551615"), wantMax, ""},
		{"empty", "", ProcIO{}, "proc io: 0 of its 7 values"},
		{"unknown fields only", "future_counter: 0\n", ProcIO{}, "proc io: 0 of its 7 values"},
		{"seven rchar lines", strings.Repeat(lines[0]+"\n", 7), ProcIO{}, "proc io: rchar twice"},
		{"negative value", replaceOnce(t, procIO, lines[0], "rchar: -1"), ProcIO{}, "proc io rchar:"},
		{"unsigned overflow", replaceOnce(t, procIO, lines[0], "rchar: 18446744073709551616"), ProcIO{}, "proc io rchar:"},
		{"nonnumeric value", replaceOnce(t, procIO, lines[0], "rchar: invalid"), ProcIO{}, "proc io rchar:"},
		{"repeated zero value", replaceOnce(t, procIO, lines[0], "rchar: 0") + "rchar: 0\n", ProcIO{}, "proc io: rchar twice"},
	}
	for i, line := range lines {
		key, _, _ := strings.Cut(line, ":")
		zeroLines[i] = key + ": 0"
		missing := slices.Delete(slices.Clone(lines), i, i+1)
		replaced := slices.Clone(lines)
		repeated := lines[(i+1)%len(lines)]
		repeatedKey, _, _ := strings.Cut(repeated, ":")
		replaced[i] = repeated
		tests = append(tests,
			testCase{"missing " + key, strings.Join(missing, "\n"), ProcIO{}, "proc io: 6 of its 7 values"},
			testCase{"repeated " + key, procIO + line + "\n", ProcIO{}, "proc io: " + key + " twice"},
			testCase{"missing " + key + " replaced by " + repeatedKey, strings.Join(replaced, "\n"), ProcIO{}, "proc io: " + repeatedKey + " twice"},
		)
	}
	tests = append(tests, testCase{"zero counters", strings.Join(zeroLines, "\n"), ProcIO{}, ""})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseProcIO([]byte(tt.input))
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Errorf("got %+v, %v, want error %q", got, err, tt.wantError)
				}
				if got != (ProcIO{}) {
					t.Errorf("a refused read returned %+v, want no counters", got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("got %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

func TestTheProcessReadRejectsInvalidIOCounters(t *testing.T) {
	t.Parallel()
	procIO := string(capturedBytes(t, "node/proc-io"))
	procStatus := capturedBytes(t, "node/proc-status")
	procStat := capturedBytes(t, "node/proc-stat")
	procNetTCP := capturedBytes(t, "node/proc-net-tcp")
	first, _, _ := strings.Cut(procIO, "\n")
	for _, tt := range []struct {
		name, input, wantError string
	}{
		{"missing counter", replaceOnce(t, procIO, "cancelled_write_bytes:", "unknown_counter:"), "proc io: 6 of its 7 values"},
		{"seven repeated counters", strings.Repeat(first+"\n", 7), "proc io: rchar twice"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeTestFiles(t, root, map[string][]byte{
				"29/io":      []byte(tt.input),
				"29/status":  procStatus,
				"29/stat":    procStat,
				"29/net/tcp": procNetTCP,
			})
			snap, err := ReadProcPID(root, 29)
			if err == nil || err.Error() != tt.wantError {
				t.Errorf("got %+v, %v, want error %q", snap, err, tt.wantError)
			}
			if !reflect.DeepEqual(snap, ProcSnapshot{}) {
				t.Errorf("a refused read returned %+v, want no snapshot", snap)
			}
		})
	}
}
