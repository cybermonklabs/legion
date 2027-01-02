package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

type sample struct {
	wall  time.Duration
	cpu   time.Duration
	parts map[string]time.Duration
	notes map[string]int
	sent  []int
}

type clock struct {
	wall  time.Duration
	parts map[string]time.Duration
	notes map[string]int
	sent  []int
}

func newClock() *clock {
	return &clock{parts: map[string]time.Duration{}, notes: map[string]int{}}
}

func (c *clock) ctx() context.Context { return context.Background() }

func (c *clock) steps(steps map[string]float64) {
	for name, took := range steps {
		c.parts["(in engine) "+name] += time.Duration(took * float64(time.Millisecond))
	}
}

func (c *clock) part(name string, work func()) {
	start := time.Now()
	work()
	took := time.Since(start)
	c.wall += took
	c.parts[name] += took
}

func (c *clock) stays(name string, work func()) {
	start := time.Now()
	work()
	c.parts["(not counted) "+name] += time.Since(start)
}

func (c *clock) count(name string) { c.notes[name]++ }

// piece counts a piece that gave its change: how many bytes of the stored text it has, and whether it is a
// whole paragraph, which as a long one could have given a stretch.
func (c *clock) piece(w *window, text string) {
	size := w.written.to - w.written.from
	c.notes["bytes of pieces"] += size
	c.notes["longest piece"] = max(c.notes["longest piece"], size)
	for _, change := range w.changes {
		size += len(change.With) - (change.To - change.From)
	}
	c.notes["new bytes of pieces"] += size
	c.notes["signs of pieces"] += marksIn(text[w.written.from:w.written.to])
	if w.whole {
		c.count("whole paragraphs")
	}
	if w.whole && size >= windowsFrom {
		c.count("whole long paragraphs")
		c.notes["letters of whole long paragraphs"] += w.p.size()
	}
}

func (c *clock) request(bytes int) {
	c.notes["request bytes"] += bytes
	c.sent = append(c.sent, bytes)
}

func timed(work func(c *clock)) sample {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c := newClock()
	before := processorTime()
	work(c)
	return sample{wall: c.wall, cpu: processorTime() - before, parts: c.parts, notes: c.notes, sent: c.sent}
}

func processorTime() time.Duration {
	var usage syscall.Rusage
	check(syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func percentile(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max((p*len(sorted)+99)/100, 1)-1]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

type row struct {
	Case  string                `json:"case"`
	Arm   string                `json:"arm"`
	N     int                   `json:"n"`
	P50   float64               `json:"p50"`
	P95   float64               `json:"p95"`
	Max   float64               `json:"max"`
	CPU   [2]float64            `json:"process_cpu_p50_p95"`
	Parts map[string][2]float64 `json:"parts_p50_p95"`
	Notes map[string]int        `json:"notes,omitempty"`
}

var rawFile *os.File

func report(name, arm string, samples []sample) {
	walls := make([]time.Duration, 0, len(samples))
	cpus := make([]time.Duration, 0, len(samples))
	parts := map[string][]time.Duration{}
	notes := map[string]int{}
	raw := make([]string, 0, len(samples))
	for _, s := range samples {
		walls = append(walls, s.wall)
		cpus = append(cpus, s.cpu)
		raw = append(raw, fmt.Sprintf("%.3f", ms(s.wall)))
		for part, took := range s.parts {
			parts[part] = append(parts[part], took)
		}
		for note, count := range s.notes {
			notes[note] += count
		}
	}
	slices.Sort(walls)
	slices.Sort(cpus)
	out := row{Case: name, Arm: arm, N: len(samples), P50: ms(percentile(walls, 50)), P95: ms(percentile(walls, 95)), Max: ms(percentile(walls, 100)), CPU: [2]float64{ms(percentile(cpus, 50)), ms(percentile(cpus, 95))}, Parts: map[string][2]float64{}, Notes: notes}
	for _, part := range slices.Sorted(maps.Keys(parts)) {
		slices.Sort(parts[part])
		out.Parts[part] = [2]float64{ms(percentile(parts[part], 50)), ms(percentile(parts[part], 95))}
	}
	encoded, err := json.Marshal(out)
	check(err)
	fmt.Printf("ROW %s\n", encoded)
	if rawFile != nil {
		fmt.Fprintf(rawFile, "%s\t%s\t%s\n", name, arm, strings.Join(raw, " "))
	}
}
