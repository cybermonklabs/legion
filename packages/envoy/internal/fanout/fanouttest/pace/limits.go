// Package pace measures one fan-out replica that owns every slice reading a past day of the
// notification log, under a hard bound of 2 CPUs and 8 GiB: the replica runs in a container with those
// limits, of the test's isolated Docker or beside the run's own, and records the bound it read inside it.
package pace

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
)

// The bound the replica runs under.
const (
	BoundCPUs  = 2
	BoundBytes = 8 << 30
)

// Cgroup is one reading of the cgroup (version 2) that a process runs in.
type Cgroup struct {
	At             time.Time        `json:"at"`
	CPUMax         string           `json:"cpu_max"`
	MemoryMax      string           `json:"memory_max"`
	MemorySwapMax  string           `json:"memory_swap_max,omitempty"`
	MemorySwapPeak *int64           `json:"memory_swap_peak,omitempty"`
	MemoryPeak     int64            `json:"memory_peak,omitempty"`
	CPUStat        map[string]int64 `json:"cpu_stat"`
	MemoryEvents   map[string]int64 `json:"memory_events,omitempty"`
}

// ReadCgroup reads the cgroup whose interface files are in dir. cpu.max, memory.max and cpu.stat
// are required; memory.swap.max, memory.swap.peak, memory.peak and memory.events are read where the kernel has
// them.
func ReadCgroup(dir string) (Cgroup, error) {
	c := Cgroup{At: time.Now()}
	read := func(name string, required bool) (string, error) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && (required || !errors.Is(err, os.ErrNotExist)) {
			return "", fmt.Errorf("read the cgroup's %s: %w", name, err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	var err error
	if c.CPUMax, err = read("cpu.max", true); err != nil {
		return c, err
	}
	if c.MemoryMax, err = read("memory.max", true); err != nil {
		return c, err
	}
	if c.MemorySwapMax, err = read("memory.swap.max", false); err != nil {
		return c, err
	}
	swapPeak, err := read("memory.swap.peak", false)
	if err != nil {
		return c, err
	}
	if swapPeak != "" {
		bytes, err := strconv.ParseInt(swapPeak, 10, 64)
		if err != nil {
			return c, fmt.Errorf("the cgroup's memory.swap.peak %q: %w", swapPeak, err)
		}
		c.MemorySwapPeak = &bytes
	}
	peak, err := read("memory.peak", false)
	if err != nil {
		return c, err
	}
	if peak != "" {
		if c.MemoryPeak, err = strconv.ParseInt(peak, 10, 64); err != nil {
			return c, fmt.Errorf("the cgroup's memory.peak %q: %w", peak, err)
		}
	}
	stat, err := read("cpu.stat", true)
	if err != nil {
		return c, err
	}
	if c.CPUStat, err = counters(stat); err != nil {
		return c, fmt.Errorf("the cgroup's cpu.stat: %w", err)
	}
	events, err := read("memory.events", false)
	if err != nil {
		return c, err
	}
	if events != "" {
		if c.MemoryEvents, err = counters(events); err != nil {
			return c, fmt.Errorf("the cgroup's memory.events: %w", err)
		}
	}
	return c, nil
}

func counters(text string) (map[string]int64, error) {
	values := map[string]int64{}
	for line := range strings.Lines(text) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			return nil, fmt.Errorf("line %q is no name and value", line)
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("line %q: %w", line, err)
		}
		values[name] = n
	}
	return values, nil
}

// ReadSwapTotal is the swap of the host whose /proc/meminfo is meminfo, in bytes.
func ReadSwapTotal(meminfo string) (int64, error) {
	data, err := os.ReadFile(meminfo)
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(data)) {
		value, ok := strings.CutPrefix(line, "SwapTotal:")
		if !ok {
			continue
		}
		kib, ok := strings.CutSuffix(strings.TrimSpace(value), " kB")
		if !ok {
			return 0, fmt.Errorf("%s gives SwapTotal %q, not in kB", meminfo, strings.TrimSpace(value))
		}
		n, err := strconv.ParseInt(strings.TrimSpace(kib), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s gives SwapTotal %q: %w", meminfo, strings.TrimSpace(value), err)
		}
		return n << 10, nil
	}
	return 0, fmt.Errorf("%s holds no SwapTotal", meminfo)
}

// Limits is the bound the replica ran under: its cgroup as it read it before and after its run,
// the host's swap as it read it, and, by process of the run, the cores it may use, its GOMAXPROCS and
// the cores it sees.
type Limits struct {
	Program     fanouttest.File             `json:"program,omitzero"`
	Before      *Cgroup                     `json:"before"`
	After       *Cgroup                     `json:"after"`
	SwapTotal   *int64                      `json:"swap_total"`
	Cores       map[string]string           `json:"cores"`
	Procs       map[string]fanouttest.Procs `json:"procs"`
	Use         *fanouttest.MachineUse      `json:"use"`
	WindowCores float64                     `json:"window_cores"`
	Minutes     []fanouttest.MinuteUse      `json:"minutes"`
}

// CoresUsed is the CPU the replica's cgroup used between its two readings, in CPU seconds a wall
// second; 0 where a reading is missing.
func (l Limits) CoresUsed() float64 {
	if l.Before == nil || l.After == nil {
		return 0
	}
	seconds := l.After.At.Sub(l.Before.At).Seconds()
	if seconds <= 0 {
		return 0
	}
	return float64(l.After.CPUStat["usage_usec"]-l.Before.CPUStat["usage_usec"]) / 1e6 / seconds
}

// JudgeLimits is every reason l does not show the replica held to BoundCPUs and BoundBytes: no reading
// before its run, a bound unlimited or above it in either reading, swap that it used or can have used past
// memory.max, or no cores or GOMAXPROCS read for one of processes. A replica that did not end by itself
// leaves no reading after its run.
func JudgeLimits(l Limits, processes []string) []string {
	return append(l.judgeBounds(processes), l.judgeSwap(l.After)...)
}

// JudgeStart is every reason not to start the replica under l, which holds no reading after its run yet. Docker
// sets no swap limit where dockerd's own cgroup has none, so swap that the host can give is a reason only
// where the kernel does not count what the replica uses of it.
func JudgeStart(l Limits, processes []string) []string {
	return append(l.judgeBounds(processes), l.judgeSwap(l.Before)...)
}

func (l Limits) judgeBounds(processes []string) []string {
	var failures []string
	for _, reading := range []struct {
		name string
		c    *Cgroup
	}{{"before", l.Before}, {"after", l.After}} {
		if reading.c == nil {
			if reading.name == "before" {
				failures = append(failures, "the replica's cgroup was not read before its run")
			}
			continue
		}
		if cpus, err := cpuBound(reading.c.CPUMax); err != nil {
			failures = append(failures, fmt.Sprintf("cpu.max %s the run: %v", reading.name, err))
		} else if cpus > BoundCPUs {
			failures = append(failures, fmt.Sprintf("cpu.max %s the run is %q, %.2f CPUs, above %d", reading.name, reading.c.CPUMax, cpus, BoundCPUs))
		}
		if bytes, err := strconv.ParseInt(reading.c.MemoryMax, 10, 64); err != nil {
			failures = append(failures, fmt.Sprintf("memory.max %s the run is %q, no bound of bytes", reading.name, reading.c.MemoryMax))
		} else if bytes > BoundBytes {
			failures = append(failures, fmt.Sprintf("memory.max %s the run is %d bytes, above %d", reading.name, bytes, BoundBytes))
		}
		if _, ok := reading.c.CPUStat["usage_usec"]; !ok {
			failures = append(failures, fmt.Sprintf("cpu.stat %s the run holds no usage_usec", reading.name))
		}
	}
	for _, process := range processes {
		if l.Cores[process] == "" {
			failures = append(failures, fmt.Sprintf("no cores were read for %s", process))
		}
		if p := l.Procs[process]; p.GOMAXPROCS == 0 || p.Visible == 0 {
			failures = append(failures, fmt.Sprintf("no GOMAXPROCS and number of visible cores were read for %s", process))
		}
	}
	return failures
}

func (l Limits) judgeSwap(last *Cgroup) []string {
	if l.Before == nil {
		return nil
	}
	open := swapOpen(l.Before, cmp.Or(last, l.Before))
	switch {
	case open == "" || l.SwapTotal != nil && *l.SwapTotal == 0:
		return nil
	case l.SwapTotal == nil:
		return []string{fmt.Sprintf("memory.swap.max is %q and the host's SwapTotal was not read, so the replica may have paged past memory.max", open)}
	case last == nil || last.MemorySwapPeak == nil:
		return []string{fmt.Sprintf("memory.swap.max is %q on a host with %d bytes of swap, so the replica may have paged past memory.max", open, *l.SwapTotal)}
	case *last.MemorySwapPeak > 0:
		return []string{fmt.Sprintf("memory.swap.peak is %d bytes, so the replica paged past memory.max", *last.MemorySwapPeak)}
	}
	return nil
}

func swapOpen(readings ...*Cgroup) string {
	for _, c := range readings {
		if c.MemorySwapMax != "0" {
			if c.MemorySwapMax == "" {
				return "absent"
			}
			return c.MemorySwapMax
		}
	}
	return ""
}

func cpuBound(cpuMax string) (float64, error) {
	quota, period, ok := strings.Cut(cpuMax, " ")
	if !ok {
		return 0, fmt.Errorf("%q is no quota and period", cpuMax)
	}
	if quota == "max" {
		return 0, fmt.Errorf("%q sets no quota", cpuMax)
	}
	q, errQ := strconv.ParseInt(quota, 10, 64)
	p, errP := strconv.ParseInt(period, 10, 64)
	if errQ != nil || errP != nil || q <= 0 || p <= 0 {
		return 0, fmt.Errorf("%q is no quota and period of microseconds", cpuMax)
	}
	return float64(q) / float64(p), nil
}
