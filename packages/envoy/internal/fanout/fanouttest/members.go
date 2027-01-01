package fanouttest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const clockTicks = 100

// ProcessUse is what one process took of its machine over a watch, and the most that a second took.
type ProcessUse struct {
	Process             string     `json:"process"`
	Seconds             float64    `json:"seconds"`
	Cores               float64    `json:"cores"`
	PeakCores           float64    `json:"peak_cores"`
	WrittenBytes        int64      `json:"written_bytes"`
	WrittenPerSecond    float64    `json:"written_per_second"`
	PeakWrittenASecond  float64    `json:"peak_written_a_second"`
	PeakResidentBytes   int64      `json:"peak_resident_bytes"`
	Reads               []ReadMark `json:"reads,omitempty"`
	lastTicks, lastByte int64
}

// ReadMark is how many bytes a process had read from its disk until At.
type ReadMark struct {
	At    time.Time `json:"at"`
	Bytes int64     `json:"bytes"`
}

// ReadOver is how many bytes the process read from its disk from from to to, and whether the watch read both
// ends.
func (u *ProcessUse) ReadOver(from, to time.Time) (int64, bool) {
	at := func(when time.Time) int {
		return slices.IndexFunc(u.Reads, func(m ReadMark) bool { return !m.At.Before(when) })
	}
	first, last := at(from), at(to)
	if first < 0 || last < 0 {
		return 0, false
	}
	return u.Reads[last].Bytes - u.Reads[first].Bytes, true
}

type processReading struct{ ticks, read, written, resident int64 }

func readUse(pid int) (processReading, error) {
	var none processReading
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return none, err
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	const utime, stime, rss = 11, 12, 21
	var values [3]int64
	for i, field := range []int{utime, stime, rss} {
		if field >= len(fields) {
			return none, fmt.Errorf("/proc/%d/stat has %d fields", pid, len(fields))
		}
		if values[i], err = strconv.ParseInt(fields[field], 10, 64); err != nil {
			return none, fmt.Errorf("/proc/%d/stat: %w", pid, err)
		}
	}
	io, err := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	if err != nil {
		return none, err
	}
	use := processReading{ticks: values[0] + values[1], read: -1, written: -1, resident: values[2] * int64(os.Getpagesize())}
	for line := range strings.Lines(string(io)) {
		name, value, _ := strings.Cut(line, ": ")
		into := map[string]*int64{"read_bytes": &use.read, "write_bytes": &use.written}[name]
		if into == nil {
			continue
		}
		if *into, err = strconv.ParseInt(strings.TrimSpace(value), 10, 64); err != nil {
			return none, fmt.Errorf("/proc/%d/io: %w", pid, err)
		}
	}
	if use.read < 0 || use.written < 0 {
		return none, fmt.Errorf("/proc/%d/io does not name both read_bytes and write_bytes", pid)
	}
	return use, nil
}

func (u *ProcessUse) take(pid int, seconds float64) error {
	now, err := readUse(pid)
	if err != nil {
		return err
	}
	if seconds > 0 {
		cores := float64(now.ticks-u.lastTicks) / clockTicks
		u.Seconds += seconds
		u.Cores += cores
		u.WrittenBytes += now.written - u.lastByte
		if seconds >= 0.5 {
			u.PeakCores = max(u.PeakCores, cores/seconds)
			u.PeakWrittenASecond = max(u.PeakWrittenASecond, float64(now.written-u.lastByte)/seconds)
		}
	}
	u.PeakResidentBytes = max(u.PeakResidentBytes, now.resident)
	u.lastTicks, u.lastByte = now.ticks, now.written
	u.Reads = append(u.Reads, ReadMark{At: time.Now(), Bytes: now.read})
	return nil
}

// Procs is how many cores one process uses and sees.
type Procs struct {
	GOMAXPROCS int `json:"gomaxprocs"`
	Visible    int `json:"visible"`
}

// MachineUse is what everything in this process's container, and everything on its machine, took over a
// watch, in cores, beside the container's bound and the machine's cores. CPUMax is empty where the container's
// cgroup shows no bound, and NoTime says that it does not show what the container took.
type MachineUse struct {
	CPUMax       string        `json:"cpu_max"`
	NoTime       bool          `json:"no_time,omitempty"`
	Usable       int           `json:"usable"`
	Cores        float64       `json:"cores"`
	PeakCores    float64       `json:"peak_cores"`
	NodeCores    int           `json:"node_cores"`
	NodeBusy     float64       `json:"node_busy"`
	PeakNodeBusy float64       `json:"peak_node_busy"`
	Marks        []MachineMark `json:"marks"`
	seconds      float64
	cgroup       string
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

func (m *MachineUse) markAt(when time.Time) (MachineMark, bool) {
	i := slices.IndexFunc(m.Marks, func(mark MachineMark) bool { return !mark.At.Before(when) })
	if i < 0 {
		return MachineMark{}, false
	}
	return m.Marks[i], true
}

// Until is the time of the watch's last reading.
func (m *MachineUse) Until() time.Time {
	if len(m.Marks) == 0 {
		return time.Time{}
	}
	return m.Marks[len(m.Marks)-1].At
}

// CoresOver are the cores that this process's container and its machine took on average from from to to,
// or 0 where the watch did not read both ends.
func (m *MachineUse) CoresOver(from, to time.Time) (container, node float64) {
	first, started := m.markAt(from)
	last, ended := m.markAt(to)
	seconds := last.At.Sub(first.At).Seconds()
	if !started || !ended || seconds <= 0 {
		return 0, 0
	}
	return (last.Container - first.Container) / seconds, (last.Node - first.Node) / seconds
}

// Minutes are the minutes from from to to, of which the last can be shorter, as far as the watch read
// them once a second. There are none where the container's cgroup lacks its bound or its time.
func (m *MachineUse) Minutes(from, to time.Time) []MinuteUse {
	if m.CPUMax == "" || m.NoTime {
		return nil
	}
	bound := float64(m.Usable)
	if quota, period, ok := strings.Cut(m.CPUMax, " "); ok && quota != "max" {
		q, errQ := strconv.ParseFloat(quota, 64)
		p, errP := strconv.ParseFloat(period, 64)
		if errQ == nil && errP == nil && p > 0 {
			bound = min(bound, q/p)
		}
	}
	var minutes []MinuteUse
	for ; from.Before(to); from = from.Add(time.Minute) {
		end := from.Add(time.Minute)
		if end.After(to) {
			end = to
		}
		first, started := m.markAt(from)
		last, ended := m.markAt(end)
		seconds := last.At.Sub(first.At).Seconds()
		if !started || !ended || seconds <= 0 {
			return minutes
		}
		minutes = append(minutes, MinuteUse{From: from, Container: (last.Container - first.Container) / seconds / bound, Machine: (last.Node - first.Node) / seconds / float64(m.NodeCores)})
	}
	return minutes
}

func readIfThere(dir, name string) (text string, there bool, err error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	return string(data), err == nil, err
}

func (m *MachineUse) read() (marks MachineMark, nodeCores int, err error) {
	marks.At = time.Now()
	container, there, err := readIfThere(m.cgroup, "cpu.stat")
	if err != nil {
		return marks, 0, err
	}
	m.NoTime = m.NoTime || !there
	for line := range strings.Lines(container) {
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
	marks, cores, err := m.read()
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

// Cgroup is where the cgroup (version 2) of a process's container shows itself.
const Cgroup = "/sys/fs/cgroup"

func newMachineUse(cgroup string) (MachineUse, error) {
	bound, _, err := readIfThere(cgroup, "cpu.max")
	return MachineUse{CPUMax: strings.TrimSpace(bound), Usable: runtime.NumCPU(), cgroup: cgroup}, err
}

func (m *MachineUse) average() {
	if m.seconds > 0 {
		m.Cores /= m.seconds
		m.NodeBusy /= m.seconds
	}
}

// WatchMachine reads what this process's container, whose cgroup shows itself in cgroup, and its machine
// take, once a second, until the stop that it returns.
func WatchMachine(ctx context.Context, cgroup string) (stop func() (MachineUse, error), err error) {
	machine, err := newMachineUse(cgroup)
	if err != nil {
		return nil, err
	}
	if err := machine.take(0); err != nil {
		return nil, err
	}
	end := eachSecond(ctx, machine.take)
	return func() (MachineUse, error) {
		err := end()
		machine.average()
		return machine, err
	}, nil
}

// WatchedPast is how long a watch must go on after a time for a reading that is not before it. A replica can
// have stored every copy before the window's last second is over.
const WatchedPast = 1500 * time.Millisecond

func eachSecond(ctx context.Context, take func(seconds float64) error) (stop func() error) {
	watching, end := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		for last := time.Now(); ; {
			select {
			case <-time.After(time.Second):
			case <-watching.Done():
				done <- nil
				return
			}
			now := time.Now()
			if err := take(now.Sub(last).Seconds()); err != nil {
				done <- err
				return
			}
			last = now
		}
	}()
	return func() error {
		end()
		return <-done
	}
}

// PlaceUse is what one process took, and what its container and its machine took beside it.
type PlaceUse struct {
	Process ProcessUse `json:"process"`
	Machine MachineUse `json:"machine"`
}

func watchUse(name string, pid int) (stop func() (PlaceUse, error), err error) {
	use := PlaceUse{Process: ProcessUse{Process: name}}
	if use.Machine, err = newMachineUse(Cgroup); err != nil {
		return nil, err
	}
	take := func(seconds float64) error {
		if err := use.Machine.take(seconds); err != nil {
			return fmt.Errorf("read what the machine of %s uses: %w", name, err)
		}
		if err := use.Process.take(pid, seconds); err != nil {
			return fmt.Errorf("read what %s uses: %w", name, err)
		}
		return nil
	}
	if err := take(0); err != nil {
		return nil, err
	}
	end := eachSecond(context.Background(), take)
	return func() (PlaceUse, error) {
		err := end()
		if p := &use.Process; p.Seconds > 0 {
			p.Cores /= p.Seconds
			p.WrittenPerSecond = float64(p.WrittenBytes) / p.Seconds
		}
		use.Machine.average()
		return use, err
	}, nil
}

// WatchUse reads what the loader, which is this process, and each server take of their machines, once a
// second, until the stop that it returns. The loader is the first.
func (r *Rig) WatchUse(ctx context.Context) (stop func() ([]PlaceUse, error), err error) {
	loader, err := watchUse("loader", os.Getpid())
	if err != nil {
		return nil, err
	}
	if err := r.askEach(ctx, askWatch, memberAsk{Of: ofUse}, nil); err != nil {
		_, stopErr := loader()
		return nil, errors.Join(err, stopErr)
	}
	after := context.WithoutCancel(ctx)
	return func() ([]PlaceUse, error) {
		uses := make([]PlaceUse, 1+members)
		var loaderErr error
		uses[0], loaderErr = loader()
		return uses, errors.Join(loaderErr, r.askEach(after, askWatched, memberAsk{Of: ofUse}, func(i int) any { return &uses[1+i] }))
	}, nil
}

// WatchDisks reads what each server's disk does at each whole second, and times a write and its sync on it
// ten times a second, until the stop that it returns.
func (r *Rig) WatchDisks(ctx context.Context) (stop func() ([]DiskUse, error), err error) {
	if err := r.askEachOf(ctx, askWatch, r.askHeld(memberAsk{Of: ofDisk}), nil); err != nil {
		return nil, err
	}
	return func() ([]DiskUse, error) {
		disks := make([]DiskUse, members)
		return disks, r.askEach(context.WithoutCancel(ctx), askWatched, memberAsk{Of: ofDisk}, func(i int) any { return &disks[i] })
	}, nil
}

// AllowedCores is the Cpus_allowed_list of the process whose /proc status file is status, and empty where the
// kernel gives none.
func AllowedCores(status string) (string, error) {
	data, err := os.ReadFile(status)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(data)) {
		if list, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
			return strings.TrimSpace(list), nil
		}
	}
	return "", nil
}
