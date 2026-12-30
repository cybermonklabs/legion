package fanouttest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// clockTicks is the kernel's unit of /proc/<pid>/stat's CPU times, 100 a second on every Linux that Go runs on.
const clockTicks = 100

// ProcessUse is what one process took of its machine over a watch, and the most that a second took.
type ProcessUse struct {
	Process             string  `json:"process"`
	Seconds             float64 `json:"seconds"`
	Cores               float64 `json:"cores"`
	PeakCores           float64 `json:"peak_cores"`
	WrittenBytes        int64   `json:"written_bytes"`
	WrittenPerSecond    float64 `json:"written_per_second"`
	PeakWrittenASecond  float64 `json:"peak_written_a_second"`
	PeakResidentBytes   int64   `json:"peak_resident_bytes"`
	lastTicks, lastByte int64
}

// SyncTimes is how long a write of 4 KiB and its sync took in the directory of the rig's stores, in
// seconds, beside the servers' own.
type SyncTimes struct {
	Syncs  int     `json:"syncs"`
	Median float64 `json:"median"`
	P99    float64 `json:"p99"`
	Most   float64 `json:"most"`
}

func readUse(pid int) (ticks, written, resident int64, err error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, 0, err
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	const utime, stime, rss = 11, 12, 21
	var values [3]int64
	for i, field := range []int{utime, stime, rss} {
		if field >= len(fields) {
			return 0, 0, 0, fmt.Errorf("/proc/%d/stat has %d fields", pid, len(fields))
		}
		if values[i], err = strconv.ParseInt(fields[field], 10, 64); err != nil {
			return 0, 0, 0, fmt.Errorf("/proc/%d/stat: %w", pid, err)
		}
	}
	io, err := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	if err != nil {
		return 0, 0, 0, err
	}
	for line := range strings.Lines(string(io)) {
		if value, ok := strings.CutPrefix(line, "write_bytes: "); ok {
			if written, err = strconv.ParseInt(strings.TrimSpace(value), 10, 64); err != nil {
				return 0, 0, 0, fmt.Errorf("/proc/%d/io: %w", pid, err)
			}
			return values[0] + values[1], written, values[2] * int64(os.Getpagesize()), nil
		}
	}
	return 0, 0, 0, fmt.Errorf("/proc/%d/io names no write_bytes", pid)
}

func (u *ProcessUse) take(pid int, seconds float64) error {
	ticks, written, resident, err := readUse(pid)
	if err != nil {
		return err
	}
	if seconds > 0 {
		cores := float64(ticks-u.lastTicks) / clockTicks
		u.Seconds += seconds
		u.Cores += cores
		u.WrittenBytes += written - u.lastByte
		if seconds >= 0.5 {
			u.PeakCores = max(u.PeakCores, cores/seconds)
			u.PeakWrittenASecond = max(u.PeakWrittenASecond, float64(written-u.lastByte)/seconds)
		}
	}
	u.PeakResidentBytes = max(u.PeakResidentBytes, resident)
	u.lastTicks, u.lastByte = ticks, written
	return nil
}

// DiskOf is the file system that holds dir, by its mount point, type and source.
func DiskOf(dir string) (string, error) {
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", err
	}
	best, disk := "", ""
	for line := range strings.Lines(string(mounts)) {
		mount, source, ok := strings.Cut(line, " - ")
		fields, from := strings.Fields(mount), strings.Fields(source)
		if !ok || len(fields) < 5 || len(from) < 2 {
			continue
		}
		point := fields[4]
		if within, err := filepath.Rel(point, dir); err != nil || within == ".." || strings.HasPrefix(within, "../") {
			continue
		}
		if len(point) >= len(best) {
			best, disk = point, fmt.Sprintf("%s, %s on %s", point, from[0], from[1])
		}
	}
	if disk == "" {
		return "", fmt.Errorf("no mount holds %s", dir)
	}
	return disk, nil
}

// Procs is how many cores one process uses and sees.
type Procs struct {
	GOMAXPROCS int `json:"gomaxprocs"`
	Visible    int `json:"visible"`
}

// MachineUse is what everything in this process's container, and everything on its machine, took over a
// watch, in cores, beside the container's bound and the machine's cores.
type MachineUse struct {
	CPUMax       string  `json:"cpu_max"`
	Cores        float64 `json:"cores"`
	PeakCores    float64 `json:"peak_cores"`
	NodeCores    int     `json:"node_cores"`
	NodeBusy     float64 `json:"node_busy"`
	PeakNodeBusy float64 `json:"peak_node_busy"`
	// Marks are the watch's readings, once a second.
	Marks   []MachineMark `json:"marks"`
	seconds float64
}

// MachineMark is the CPU that this process's container and its machine had taken until At, in seconds.
type MachineMark struct {
	At        time.Time `json:"at"`
	Container float64   `json:"container"`
	Node      float64   `json:"node"`
}

// MinuteUse is the cores that this process's container and its machine took in one minute, as shares of
// the container's bound and of the machine's cores.
type MinuteUse struct {
	From      time.Time `json:"from"`
	Container float64   `json:"container"`
	Machine   float64   `json:"machine"`
}

// Minutes are the minutes from from to to, of which the last can be shorter, as far as the watch read
// them once a second. A container with no bound of its CPU has the machine's.
func (m *MachineUse) Minutes(from, to time.Time) []MinuteUse {
	bound := float64(m.NodeCores)
	if quota, period, ok := strings.Cut(m.CPUMax, " "); ok && quota != "max" {
		q, errQ := strconv.ParseFloat(quota, 64)
		p, errP := strconv.ParseFloat(period, 64)
		if errQ == nil && errP == nil && p > 0 {
			bound = q / p
		}
	}
	at := func(when time.Time) (MachineMark, bool) {
		i := slices.IndexFunc(m.Marks, func(mark MachineMark) bool { return !mark.At.Before(when) })
		if i < 0 {
			return MachineMark{}, false
		}
		return m.Marks[i], true
	}
	var minutes []MinuteUse
	for ; from.Before(to); from = from.Add(time.Minute) {
		end := from.Add(time.Minute)
		if end.After(to) {
			end = to
		}
		first, started := at(from)
		last, ended := at(end)
		seconds := last.At.Sub(first.At).Seconds()
		if !started || !ended || seconds <= 0 {
			return minutes
		}
		minutes = append(minutes, MinuteUse{From: from, Container: (last.Container - first.Container) / seconds / bound, Machine: (last.Node - first.Node) / seconds / float64(m.NodeCores)})
	}
	return minutes
}

func readMachine() (marks MachineMark, nodeCores int, err error) {
	marks.At = time.Now()
	container, err := os.ReadFile("/sys/fs/cgroup/cpu.stat")
	if err != nil {
		return marks, 0, err
	}
	for line := range strings.Lines(string(container)) {
		if value, ok := strings.CutPrefix(line, "usage_usec "); ok {
			used, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return marks, 0, fmt.Errorf("the container's cpu.stat: %w", err)
			}
			marks.Container = float64(used) / 1e6
		}
	}
	node, err := os.ReadFile("/proc/stat")
	if err != nil {
		return marks, 0, err
	}
	for line := range strings.Lines(string(node)) {
		fields := strings.Fields(line)
		if len(fields) < 9 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		if fields[0] != "cpu" {
			nodeCores++
			continue
		}
		const idle, ioWait = 4, 5
		for i, field := range fields[1:9] {
			ticks, err := strconv.ParseInt(field, 10, 64)
			if err != nil {
				return marks, 0, fmt.Errorf("/proc/stat: %w", err)
			}
			if i+1 != idle && i+1 != ioWait {
				marks.Node += float64(ticks) / clockTicks
			}
		}
	}
	return marks, nodeCores, nil
}

func (m *MachineUse) take(seconds float64) error {
	marks, cores, err := readMachine()
	if err != nil {
		return err
	}
	if seconds > 0 {
		last := m.Marks[len(m.Marks)-1]
		container, node := marks.Container-last.Container, marks.Node-last.Node
		m.seconds += seconds
		m.Cores += container
		m.NodeBusy += node
		if seconds >= 0.5 {
			m.PeakCores, m.PeakNodeBusy = max(m.PeakCores, container/seconds), max(m.PeakNodeBusy, node/seconds)
		}
	}
	m.NodeCores, m.Marks = cores, append(m.Marks, marks)
	return nil
}

func newMachineUse() (MachineUse, error) {
	bound, err := os.ReadFile("/sys/fs/cgroup/cpu.max")
	return MachineUse{CPUMax: strings.TrimSpace(string(bound))}, err
}

func (m *MachineUse) average() {
	if m.seconds > 0 {
		m.Cores /= m.seconds
		m.NodeBusy /= m.seconds
	}
}

// WatchMachine reads what this process's container and its machine take, once a second, until the stop
// that it returns.
func WatchMachine(ctx context.Context) (stop func() (MachineUse, error), err error) {
	machine, err := newMachineUse()
	if err != nil {
		return nil, err
	}
	if err := machine.take(0); err != nil {
		return nil, err
	}
	watching, end := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		for {
			select {
			case <-time.After(time.Second):
			case <-watching.Done():
				done <- nil
				return
			}
			if err := machine.take(time.Since(machine.Marks[len(machine.Marks)-1].At).Seconds()); err != nil {
				done <- err
				return
			}
		}
	}()
	return func() (MachineUse, error) {
		end()
		err := <-done
		machine.average()
		return machine, err
	}, nil
}

// Use is what a watch read: each member and the loader, the machine, and the disk's syncs.
type Use struct {
	Processes []ProcessUse `json:"processes"`
	Machine   MachineUse   `json:"machine"`
	Syncs     SyncTimes    `json:"syncs"`
}

// WatchUse reads each member's CPU, memory and written bytes, and this process's, once a second, and
// times a write and sync in dir ten times a second, until the stop that it returns.
func (r *Rig) WatchUse(ctx context.Context, dir string) (stop func() (Use, error), err error) {
	pids := []int{os.Getpid()}
	uses := []ProcessUse{{Process: "loader"}}
	for i, member := range r.members {
		pids = append(pids, member.Process.Pid)
		uses = append(uses, ProcessUse{Process: fmt.Sprintf("n%d", i+1)})
	}
	machine, err := newMachineUse()
	if err != nil {
		return nil, err
	}
	take := func(seconds float64) error {
		if err := machine.take(seconds); err != nil {
			return fmt.Errorf("read what the machine uses: %w", err)
		}
		for i := range uses {
			if err := uses[i].take(pids[i], seconds); err != nil {
				return fmt.Errorf("read what %s uses: %w", uses[i].Process, err)
			}
		}
		return nil
	}
	if err := take(0); err != nil {
		return nil, err
	}
	probe, err := os.Create(filepath.Join(dir, "sync-probe"))
	if err != nil {
		return nil, err
	}
	watching, end := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var useErr, syncErr error
	var took []float64
	last := time.Now()
	wg.Go(func() {
		for useErr == nil {
			select {
			case <-time.After(time.Second):
			case <-watching.Done():
				return
			}
			now := time.Now()
			useErr = take(now.Sub(last).Seconds())
			last = now
		}
	})
	wg.Go(func() {
		page := bytes.Repeat([]byte{'x'}, 4096)
		for syncErr == nil {
			select {
			case <-time.After(100 * time.Millisecond):
			case <-watching.Done():
				return
			}
			began := time.Now()
			if _, syncErr = probe.WriteAt(page, 0); syncErr == nil {
				syncErr = probe.Sync()
			}
			took = append(took, time.Since(began).Seconds())
		}
	})
	return func() (Use, error) {
		end()
		wg.Wait()
		for i := range uses {
			if uses[i].Seconds > 0 {
				uses[i].Cores /= uses[i].Seconds
				uses[i].WrittenPerSecond = float64(uses[i].WrittenBytes) / uses[i].Seconds
			}
		}
		machine.average()
		slices.Sort(took)
		times := SyncTimes{Syncs: len(took), Median: percentile(took, 0.5), P99: percentile(took, 0.99), Most: percentile(took, 1)}
		return Use{Processes: uses, Machine: machine, Syncs: times}, errors.Join(useErr, syncErr, probe.Close())
	}, nil
}
