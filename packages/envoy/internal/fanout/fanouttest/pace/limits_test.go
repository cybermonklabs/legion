package pace

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestReadCgroupReadsTheBoundAndTheCPUAndMemoryCounters(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"cpu.max":          "200000 100000\n",
		"memory.max":       "8589934592\n",
		"memory.swap.max":  "0\n",
		"memory.swap.peak": "4096\n",
		"memory.peak":      "1048576\n",
		"cpu.stat":         "usage_usec 4000000\nuser_usec 3000000\nsystem_usec 1000000\nnr_throttled 7\n",
		"memory.events":    "low 0\nhigh 0\nmax 2\noom 0\noom_kill 0\n",
	})
	got, err := ReadCgroup(dir)
	if err != nil {
		t.Fatalf("ReadCgroup: %v", err)
	}
	if got.CPUMax != "200000 100000" || got.MemoryMax != "8589934592" || got.MemorySwapMax != "0" || got.MemoryPeak != 1<<20 {
		t.Fatalf("ReadCgroup read %+v, want cpu.max 200000 100000, memory.max 8589934592, memory.swap.max 0 and memory.peak 1048576", got)
	}
	if got.MemorySwapPeak == nil || *got.MemorySwapPeak != 4096 {
		t.Fatalf("ReadCgroup read memory.swap.peak %v, want 4096", got.MemorySwapPeak)
	}
	if got.CPUStat["usage_usec"] != 4_000_000 || got.CPUStat["nr_throttled"] != 7 || got.MemoryEvents["max"] != 2 {
		t.Fatalf("ReadCgroup read cpu.stat %v and memory.events %v, want usage_usec 4000000, nr_throttled 7 and max 2", got.CPUStat, got.MemoryEvents)
	}
	if got.At.IsZero() {
		t.Fatal("ReadCgroup gave no time of its reading")
	}
}

func TestReadCgroupRefusesADirectoryThatHoldsNoCPUBound(t *testing.T) {
	dir := writeFiles(t, map[string]string{"memory.max": "max\n", "cpu.stat": "usage_usec 1\n"})
	if _, err := ReadCgroup(dir); err == nil || !strings.Contains(err.Error(), "cpu.max") {
		t.Fatalf("ReadCgroup of a directory without cpu.max: %v, want an error naming cpu.max", err)
	}
}

var runProcesses = []string{"replica", "nats n1", "nats n2", "nats n3"}

func boundLimits() Limits {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	reading := func(at time.Time, usage int64) *Cgroup {
		return &Cgroup{At: at, CPUMax: "200000 100000", MemoryMax: strconv.Itoa(8 << 30), MemorySwapMax: "max", CPUStat: map[string]int64{"usage_usec": usage}}
	}
	noSwap := int64(0)
	return Limits{
		Before:    reading(at, 1_000_000),
		After:     reading(at.Add(10*time.Second), 16_000_000),
		SwapTotal: &noSwap,
		Cores:     map[string]string{"replica": "0-7", "nats n1": "0-7", "nats n2": "0-7", "nats n3": "0-7"},
		Procs:     map[string]fanouttest.Procs{"replica": {GOMAXPROCS: 2, Visible: 8}, "nats n1": {GOMAXPROCS: 8, Visible: 8}, "nats n2": {GOMAXPROCS: 8, Visible: 8}, "nats n3": {GOMAXPROCS: 8, Visible: 8}},
	}
}

func TestReadSwapTotalReadsTheHostsSwapInBytes(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"swap":   "MemTotal:       16384000 kB\nSwapTotal:       4194304 kB\nSwapFree:        4194304 kB\n",
		"noswap": "MemTotal:       16384000 kB\nSwapTotal:             0 kB\n",
		"none":   "MemTotal:       16384000 kB\n",
	})
	if got, err := ReadSwapTotal(filepath.Join(dir, "swap")); err != nil || got != 4<<30 {
		t.Fatalf("ReadSwapTotal of 4194304 kB: %d, %v; want %d", got, err, int64(4<<30))
	}
	if got, err := ReadSwapTotal(filepath.Join(dir, "noswap")); err != nil || got != 0 {
		t.Fatalf("ReadSwapTotal of 0 kB: %d, %v; want 0", got, err)
	}
	if got, err := ReadSwapTotal(filepath.Join(dir, "none")); err == nil {
		t.Fatalf("ReadSwapTotal of a meminfo without SwapTotal: %d, want an error", got)
	}
}

func TestJudgeLimitsFailsSwapTheHostCanGiveTheReplica(t *testing.T) {
	swap, none, some := int64(4<<30), int64(0), int64(4096)
	for _, tc := range []struct {
		name, want string
		change     func(*Limits)
	}{
		{"no swap limit on a host without swap", "", func(*Limits) {}},
		{"no swap limit on a host with swap", "memory.swap.max", func(l *Limits) { l.SwapTotal = &swap }},
		{"a swap limit of 0 on a host with swap", "", func(l *Limits) {
			l.SwapTotal = &swap
			l.Before.MemorySwapMax, l.After.MemorySwapMax = "0", "0"
		}},
		{"no swap limit after the run on a host with swap", "memory.swap.max", func(l *Limits) {
			l.SwapTotal = &swap
			l.Before.MemorySwapMax = "0"
		}},
		{"no swap limit on a host with swap, and none used", "", func(l *Limits) {
			l.SwapTotal, l.Before.MemorySwapPeak, l.After.MemorySwapPeak = &swap, &none, &none
		}},
		{"no swap limit on a host with swap, and some used", "memory.swap.peak is 4096 bytes", func(l *Limits) {
			l.SwapTotal, l.Before.MemorySwapPeak, l.After.MemorySwapPeak = &swap, &none, &some
		}},
		{"no swap limit on a host with swap, and no reading after the run", "memory.swap.max", func(l *Limits) {
			l.SwapTotal, l.Before.MemorySwapPeak, l.After = &swap, &none, nil
		}},
		{"no swap limit and the host's swap unread", "SwapTotal", func(l *Limits) { l.SwapTotal = nil }},
		{"a swap limit of 0 and the host's swap unread", "", func(l *Limits) {
			l.SwapTotal = nil
			l.Before.MemorySwapMax, l.After.MemorySwapMax = "0", "0"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := boundLimits()
			tc.change(&l)
			failures := JudgeLimits(l, runProcesses)
			switch {
			case tc.want == "" && len(failures) != 0:
				t.Fatalf("JudgeLimits: %q, want none", failures)
			case tc.want != "" && (len(failures) != 1 || !strings.Contains(failures[0], tc.want)):
				t.Fatalf("JudgeLimits: %q, want one failure naming %s", failures, tc.want)
			}
		})
	}
}

func TestJudgeStartTakesSwapThatTheKernelCounts(t *testing.T) {
	swap, none := int64(4<<30), int64(0)
	l := boundLimits()
	l.SwapTotal, l.After = &swap, nil
	if failures := JudgeStart(l, runProcesses); len(failures) != 1 || !strings.Contains(failures[0], "memory.swap.max") {
		t.Fatalf("JudgeStart where nothing counts the replica's swap: %q, want one failure naming memory.swap.max", failures)
	}
	l.Before.MemorySwapPeak = &none
	if failures := JudgeStart(l, runProcesses); len(failures) != 0 {
		t.Fatalf("JudgeStart where the kernel counts the replica's swap: %q, want none", failures)
	}
}

func TestJudgeLimitsPassesTwoCPUsAndEightGiBReadBeforeAndAfter(t *testing.T) {
	l := boundLimits()
	if failures := JudgeLimits(l, runProcesses); len(failures) != 0 {
		t.Fatalf("JudgeLimits of 2 CPUs and 8 GiB read before and after, with every process's cores: %q, want none", failures)
	}
	if got := l.CoresUsed(); got != 1.5 {
		t.Fatalf("CoresUsed of 15 CPU seconds in 10 s: %v, want 1.5", got)
	}
}

func TestJudgeLimitsFailsAMissingOrLooserBound(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*Limits)
	}{
		{"no reading before the run", "before", func(l *Limits) { l.Before = nil }},
		{"no CPU bound", "cpu.max", func(l *Limits) { l.Before.CPUMax = "max 100000" }},
		{"three CPUs", "cpu.max", func(l *Limits) { l.After.CPUMax = "300000 100000" }},
		{"an unreadable CPU bound", "cpu.max", func(l *Limits) { l.Before.CPUMax = "200000" }},
		{"no memory bound", "memory.max", func(l *Limits) { l.Before.MemoryMax = "max" }},
		{"nine GiB", "memory.max", func(l *Limits) { l.After.MemoryMax = strconv.Itoa(9 << 30) }},
		{"no CPU counter", "usage_usec", func(l *Limits) { delete(l.After.CPUStat, "usage_usec") }},
		{"no cores of a server", "nats n2", func(l *Limits) { delete(l.Cores, "nats n2") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := boundLimits()
			tc.change(&l)
			failures := JudgeLimits(l, runProcesses)
			if len(failures) != 1 || !strings.Contains(failures[0], tc.want) {
				t.Fatalf("JudgeLimits: %q, want one failure naming %s", failures, tc.want)
			}
		})
	}
}
