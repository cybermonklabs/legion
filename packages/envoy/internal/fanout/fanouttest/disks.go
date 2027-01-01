package fanouttest

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DiskUse is what a watch read of the disk that holds one server's store.
type DiskUse struct {
	Dir    string      `json:"dir"`
	Disk   string      `json:"disk"`
	Device string      `json:"device,omitempty"`
	Marks  []DiskMark  `json:"marks"`
	Syncs  []TimedSync `json:"syncs"`
}

// TimedSync is one write and its sync, and how long both took.
type TimedSync struct {
	At      time.Time `json:"at"`
	Seconds float64   `json:"seconds"`
}

// DiskMark is what a disk had done until At.
type DiskMark struct {
	At time.Time `json:"at"`
	DiskCounts
}

// DiskCounts are a disk's counters. A flush makes the disk keep what it was given before, and the kernel
// counts it beside the writes.
type DiskCounts struct {
	Reads        int64 `json:"reads"`
	Writes       int64 `json:"writes"`
	Flushes      int64 `json:"flushes"`
	WrittenBytes int64 `json:"written_bytes"`
	WriteMillis  int64 `json:"write_millis"`
	ReadBytes    int64 `json:"read_bytes,omitempty"`
}

// SyncTimes is how long the timed writes and their syncs took, in seconds.
type SyncTimes struct {
	Syncs  int     `json:"syncs"`
	Median float64 `json:"median"`
	P99    float64 `json:"p99"`
	Most   float64 `json:"most"`
}

// Rate is how many a second there were on average, and in the busiest second.
type Rate struct {
	Mean float64 `json:"mean"`
	Most float64 `json:"most"`
}

// DiskTimes is what one disk, or several together, did in a part of a watch.
type DiskTimes struct {
	Disk         string    `json:"disk,omitempty"`
	Device       string    `json:"device,omitempty"`
	Syncs        SyncTimes `json:"syncs"`
	Reads        Rate      `json:"reads"`
	Writes       Rate      `json:"writes"`
	Flushes      Rate      `json:"flushes"`
	Written      Rate      `json:"written_bytes"`
	WriteSeconds float64   `json:"write_seconds"`
	ReadBytes    int64     `json:"read_bytes,omitempty"`
}

const (
	mountTable = "/proc/self/mountinfo"
	diskTable  = "/proc/diskstats"
)

func diskOf(mounts, disks, dir string) (DiskUse, error) {
	best, number, found := "", "", DiskUse{Dir: dir}
	for line := range strings.Lines(mounts) {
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
			best, number, found.Disk = point, fields[2], fmt.Sprintf("%s, %s on %s", point, from[0], from[1])
		}
	}
	if best == "" {
		return found, fmt.Errorf("no mount holds %s", dir)
	}
	for line := range strings.Lines(disks) {
		if fields := strings.Fields(line); len(fields) > 2 && fields[0]+":"+fields[1] == number {
			found.Device = fields[2]
		}
	}
	return found, nil
}

func diskCounts(table, device string) (DiskCounts, error) {
	const reads, sectorsRead, writes, sectorsWritten, writeMillis, flushes = 3, 5, 7, 9, 10, 18
	const sector = 512
	var c DiskCounts
	for line := range strings.Lines(table) {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[2] != device {
			continue
		}
		for _, column := range []struct {
			at   int
			into *int64
		}{{reads, &c.Reads}, {sectorsRead, &c.ReadBytes}, {writes, &c.Writes}, {sectorsWritten, &c.WrittenBytes}, {writeMillis, &c.WriteMillis}, {flushes, &c.Flushes}} {
			if column.at >= len(fields) {
				return c, fmt.Errorf("%s gives %s %d columns, want more than %d", diskTable, device, len(fields), column.at)
			}
			var err error
			if *column.into, err = strconv.ParseInt(fields[column.at], 10, 64); err != nil {
				return c, fmt.Errorf("%s of %s: %w", diskTable, device, err)
			}
		}
		c.WrittenBytes *= sector
		c.ReadBytes *= sector
		return c, nil
	}
	return c, fmt.Errorf("%s no longer has the disk %s", diskTable, device)
}

func watchDisk(dir string, hold *syncHold) (stop func() (DiskUse, error), err error) {
	mounts, err := os.ReadFile(mountTable)
	if err != nil {
		return nil, err
	}
	table, err := os.ReadFile(diskTable)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	use, err := diskOf(string(mounts), string(table), dir)
	if err != nil {
		return nil, err
	}
	watching, end := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var markErr, syncErr error
	wg.Go(func() { use.Syncs, syncErr = timeSyncs(watching, dir, hold, 1, 100*time.Millisecond) })
	if use.Device != "" {
		wg.Go(func() {
			for nextSecond(watching) {
				at := time.Now()
				table, err := os.ReadFile(diskTable)
				if err != nil {
					markErr = err
					return
				}
				counts, err := diskCounts(string(table), use.Device)
				if err != nil {
					markErr = err
					return
				}
				use.Marks = append(use.Marks, DiskMark{At: at, DiskCounts: counts})
			}
		})
	}
	return func() (DiskUse, error) {
		end()
		wg.Wait()
		return use, errors.Join(markErr, syncErr)
	}, nil
}

func nextSecond(ctx context.Context) bool {
	select {
	case <-time.After(time.Until(time.Now().Truncate(time.Second).Add(time.Second))):
		return true
	case <-ctx.Done():
		return false
	}
}

// Steady is what the servers' machines must show before a run: in one whole Window of PerSecond synced
// writes of 4 KiB a second to each disk, 99% of them took at most P99 and half of them at most Median, where
// that is above 0, and after it no two of the run's clocks can differ by more than Clocks. Such a window must
// come Within the time after the wait began. A disk is slow at first where its machine still loads the image of
// a container.
type Steady struct {
	P99       time.Duration `json:"p99"`
	Median    time.Duration `json:"median,omitempty"`
	PerSecond int           `json:"per_second"`
	Clocks    time.Duration `json:"clocks"`
	Window    time.Duration `json:"window"`
	Within    time.Duration `json:"within"`
}

// SteadyWindow is how long the timed writes took on each server's disk in one window of a wait, and how
// many seconds two of the clocks can have differed by after it. LogDisks are those of the log's own servers.
type SteadyWindow struct {
	From        time.Time   `json:"from"`
	Disks       []SyncTimes `json:"disks"`
	LogDisks    []SyncTimes `json:"log_disks,omitempty"`
	ClocksApart float64     `json:"clocks_apart"`
}

const steadyEvery = 20 * time.Millisecond

// Writers is how many writers make PerSecond writes a second, or an error where no number of them does.
func (s Steady) Writers() (int, error) {
	each := int(time.Second / steadyEvery)
	if s.P99 <= 0 || s.Median < 0 || s.Clocks <= 0 || s.Window <= 0 || s.Within < s.Window || s.PerSecond <= 0 || s.PerSecond%each != 0 {
		return 0, fmt.Errorf("steady disks as %+v: want times above 0, a window within the wait, and a multiple of %d writes a second", s, each)
	}
	return s.PerSecond / each, nil
}

// AwaitSteady waits until the servers' machines show what is wanted, and gives each window that it timed.
// The error says that they did not. The disks of the log's own servers are timed, and nothing waits for them.
func (s *Sets) AwaitSteady(ctx context.Context, want Steady) ([]SteadyWindow, error) {
	if _, err := want.Writers(); err != nil {
		return nil, err
	}
	var windows []SteadyWindow
	for ends := time.Now().Add(want.Within); !time.Now().Add(want.Window).After(ends); {
		window := SteadyWindow{From: time.Now()}
		err := s.together(func(r *Rig) (err error) {
			into := &window.Disks
			if r != s.Mailboxes {
				into = &window.LogDisks
			}
			*into, err = r.TimeWrites(ctx, want)
			return err
		})
		if err != nil {
			return windows, err
		}
		apart := time.Duration(0)
		if s.Apart() {
			clocks, err := s.readClocks(ctx)
			if err != nil {
				return windows, err
			}
			apart = ClocksApart([]ClockReading{clocks})
		}
		window.ClocksApart = apart.Seconds()
		windows = append(windows, window)
		if apart <= want.Clocks && !slices.ContainsFunc(window.Disks, want.tooSlow) {
			return windows, nil
		}
	}
	median := ""
	if want.Median > 0 {
		median = fmt.Sprintf(", its median at most %s", want.Median)
	}
	return windows, fmt.Errorf("the servers' machines were not steady within %s: after none of %d windows of %s was the p99 of a synced write at most %s on each disk%s and the difference of the clocks at most %s", want.Within, len(windows), want.Window, want.P99, median, want.Clocks)
}

func (s Steady) tooSlow(d SyncTimes) bool {
	return d.Syncs == 0 || d.P99 > s.P99.Seconds() || s.Median > 0 && d.Median > s.Median.Seconds()
}

// TimeWrites times one Window of want's writes on the disk of each server.
func (r *Rig) TimeWrites(ctx context.Context, want Steady) ([]SyncTimes, error) {
	writers, err := want.Writers()
	if err != nil {
		return nil, err
	}
	times := make([]SyncTimes, members)
	err = r.askEachOf(ctx, askTimeWrites, r.askHeld(memberAsk{Writers: writers, Every: steadyEvery, For: want.Window}), func(i int) any { return &times[i] })
	if err != nil {
		return nil, fmt.Errorf("time the writes on the servers' disks: %w", err)
	}
	return times, nil
}

func timeSyncs(ctx context.Context, dir string, hold *syncHold, writers int, every time.Duration) ([]TimedSync, error) {
	by, errs := make([][]TimedSync, writers), make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			errs[i] = hold.run(func() (err error) {
				by[i], err = timeWriter(ctx, dir, every)
				return err
			})
		})
	}
	wg.Wait()
	timed := slices.Concat(by...)
	slices.SortFunc(timed, func(a, b TimedSync) int { return a.At.Compare(b.At) })
	return timed, errors.Join(errs...)
}

func timeWriter(ctx context.Context, dir string, every time.Duration) (timed []TimedSync, err error) {
	probe, err := os.CreateTemp(dir, "sync-probe-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, probe.Close(), os.Remove(probe.Name())) }()
	page := bytes.Repeat([]byte{'x'}, 4096)
	for next := time.Now(); ; next = next.Add(every) {
		select {
		case <-ctx.Done():
			return timed, nil
		case <-time.After(time.Until(next)):
		}
		if ctx.Err() != nil {
			return timed, nil
		}
		began := time.Now()
		if _, err := probe.WriteAt(page, 0); err != nil {
			return timed, err
		}
		if err := probe.Sync(); err != nil {
			return timed, err
		}
		timed = append(timed, TimedSync{At: began, Seconds: time.Since(began).Seconds()})
	}
}

// Over is what the disk did from from to to.
func (u DiskUse) Over(from, to time.Time) DiskTimes {
	within := func(at time.Time) int {
		switch {
		case at.Before(from):
			return -1
		case at.After(to):
			return 1
		}
		return 0
	}
	timed := part(u.Syncs, func(s TimedSync) int { return within(s.At) })
	did := DiskTimes{Disk: u.Disk, Device: u.Device, Syncs: syncTimes(timed)}
	did.count(part(u.Marks, func(m DiskMark) int { return within(m.At) }))
	return did
}

func part[T any](ordered []T, side func(T) int) []T {
	from := func(least int) int {
		i, _ := slices.BinarySearchFunc(ordered, least, func(e T, least int) int { return side(e) - least })
		return i
	}
	return ordered[from(0):from(1)]
}

// Together is what several disks did in each second in which all of them were read.
func Together(disks []DiskUse) DiskUse {
	var all DiskUse
	if len(disks) == 0 {
		return all
	}
	second := func(m DiskMark) int64 { return m.At.Round(time.Second).Unix() }
	for _, mark := range disks[0].Marks {
		sum, whole := mark, true
		for _, other := range disks[1:] {
			i, found := slices.BinarySearchFunc(other.Marks, second(mark), func(m DiskMark, at int64) int { return cmp.Compare(second(m), at) })
			if !found {
				whole = false
				break
			}
			c := other.Marks[i].DiskCounts
			sum.Reads, sum.Writes, sum.Flushes = sum.Reads+c.Reads, sum.Writes+c.Writes, sum.Flushes+c.Flushes
			sum.WrittenBytes, sum.WriteMillis = sum.WrittenBytes+c.WrittenBytes, sum.WriteMillis+c.WriteMillis
			sum.ReadBytes += c.ReadBytes
		}
		if whole {
			all.Marks = append(all.Marks, sum)
		}
	}
	return all
}

func syncTimes(timed []TimedSync) SyncTimes {
	var took []float64
	for _, s := range timed {
		took = append(took, s.Seconds)
	}
	slices.Sort(took)
	return SyncTimes{Syncs: len(took), Median: percentile(took, 0.5), P99: percentile(took, 0.99), Most: percentile(took, 1)}
}

func (d *DiskTimes) count(marks []DiskMark) {
	if len(marks) < 2 {
		return
	}
	rates := func(a, b DiskMark) (reads, writes, flushes, written float64) {
		seconds := b.At.Sub(a.At).Seconds()
		return float64(b.Reads-a.Reads) / seconds, float64(b.Writes-a.Writes) / seconds, float64(b.Flushes-a.Flushes) / seconds, float64(b.WrittenBytes-a.WrittenBytes) / seconds
	}
	for i, mark := range marks[1:] {
		if mark.At.Sub(marks[i].At) < 500*time.Millisecond {
			continue
		}
		reads, writes, flushes, written := rates(marks[i], mark)
		d.Reads.Most, d.Writes.Most = max(d.Reads.Most, reads), max(d.Writes.Most, writes)
		d.Flushes.Most, d.Written.Most = max(d.Flushes.Most, flushes), max(d.Written.Most, written)
	}
	first, last := marks[0], marks[len(marks)-1]
	d.Reads.Mean, d.Writes.Mean, d.Flushes.Mean, d.Written.Mean = rates(first, last)
	d.ReadBytes = last.ReadBytes - first.ReadBytes
	if writes := last.Writes - first.Writes; writes > 0 {
		d.WriteSeconds = float64(last.WriteMillis-first.WriteMillis) / 1e3 / float64(writes)
	}
}
