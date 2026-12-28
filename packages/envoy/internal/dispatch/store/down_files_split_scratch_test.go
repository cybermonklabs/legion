package store

// Scratch only (INFRA-9347): it measures the down-file walk run whole and split into parts, each
// part run alone, with the machine's busy CPU (/proc/stat) sampled every 200 ms. It is never merged.

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// splitBusy is the machine's busy CPU in seconds since boot: user, nice, system, irq, softirq and
// steal from /proc/stat's first line, in USER_HZ (100) jiffies.
func splitBusy() float64 {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return -1
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	busy := 0.0
	for i, field := range fields[1:] {
		if i == 3 || i == 4 || i > 7 {
			continue
		}
		value, err := strconv.ParseFloat(field, 64)
		if err != nil {
			return -1
		}
		busy += value
	}
	return busy / 100
}

type splitSample struct {
	at    time.Time
	cores float64
}

type splitSampler struct {
	mu      sync.Mutex
	samples []splitSample
	stop    chan struct{}
	done    chan struct{}
}

func startSplitSampler() *splitSampler {
	sampler := &splitSampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(sampler.done)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		lastBusy, lastAt := splitBusy(), time.Now()
		for {
			select {
			case <-sampler.stop:
				return
			case now := <-tick.C:
				busy := splitBusy()
				cores := (busy - lastBusy) / now.Sub(lastAt).Seconds()
				sampler.mu.Lock()
				sampler.samples = append(sampler.samples, splitSample{at: now, cores: cores})
				sampler.mu.Unlock()
				lastBusy, lastAt = busy, now
			}
		}
	}()
	return sampler
}

func (sampler *splitSampler) close() {
	close(sampler.stop)
	<-sampler.done
}

// quantiles answers the 50th and 90th percentiles and the most of the busy cores sampled between
// from and to, and how many samples there were.
func (sampler *splitSampler) quantiles(from, to time.Time) (p50, p90, most float64, n int) {
	sampler.mu.Lock()
	var cores []float64
	for _, sample := range sampler.samples {
		if !sample.at.Before(from) && !sample.at.After(to) {
			cores = append(cores, sample.cores)
		}
	}
	sampler.mu.Unlock()
	if len(cores) == 0 {
		return 0, 0, 0, 0
	}
	slices.Sort(cores)
	at := func(q float64) float64 { return cores[min(len(cores)-1, int(q*float64(len(cores))))] }
	return at(0.5), at(0.9), cores[len(cores)-1], len(cores)
}

// splitMeasure runs run and logs its wall time, the machine's busy CPU over it, and the sampled
// busy cores.
func splitMeasure(t *testing.T, sampler *splitSampler, what string, run func()) {
	t.Helper()
	at, busy := time.Now(), splitBusy()
	run()
	end := time.Now()
	p50, p90, most, n := sampler.quantiles(at, end)
	t.Logf("SPLIT %s wall %.1fs cpu %.1fs cores p50 %.2f p90 %.2f max %.2f samples %d",
		what, end.Sub(at).Seconds(), splitBusy()-busy, p50, p90, most, n)
}

// splitTotal starts a sampler and answers a func, to defer, that logs the case's wall, busy CPU
// and sampled cores.
func splitTotal(t *testing.T) func() {
	t.Helper()
	sampler := startSplitSampler()
	at, busy := time.Now(), splitBusy()
	return func() {
		end := time.Now()
		p50, p90, most, n := sampler.quantiles(at, end)
		sampler.close()
		t.Logf("SPLIT case wall %.1fs cpu %.1fs cores p50 %.2f p90 %.2f max %.2f samples %d",
			end.Sub(at).Seconds(), splitBusy()-busy, p50, p90, most, n)
	}
}
