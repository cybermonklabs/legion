package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const poolReadEvery = 500 * time.Millisecond

// poolReading is one reading of a server's connection pools, taken between At and Done. A pool in
// Full had every connection in use, and each other pool a free one, so nobody queued for it.
type poolReading struct {
	At         time.Time `json:"at"`
	Done       time.Time `json:"done"`
	Server     string    `json:"server"`
	Pools      []string  `json:"pools,omitempty"`
	Full       []string  `json:"full,omitempty"`
	LiveWaitMs int64     `json:"live_wait_at_most_ms,omitempty"`
	Error      string    `json:"error,omitempty"`
}

func (r *poolReading) take(gauges map[string]float64) {
	for key, most := range gauges {
		if name, labels := splitMetricKey(key); name == poolMaxGauge && most > 0 {
			pool := labels["pool"]
			r.Pools = append(r.Pools, pool)
			if gauges[metricKey(poolInUseGauge, labels)] >= most {
				r.Full = append(r.Full, pool)
			}
		}
	}
	slices.Sort(r.Pools)
	slices.Sort(r.Full)
}

// readPools appends a reading of each pod's pools to w until ctx ends. A pod that is slow to answer
// holds up its own readings alone.
func readPools(ctx context.Context, states string, w io.Writer) {
	var mu sync.Mutex
	enc := json.NewEncoder(w)
	started := map[string]bool{}
	var readers sync.WaitGroup
	defer readers.Wait()
	for next := time.Now(); sleepUntil(ctx, next); next = next.Add(poolReadEvery) {
		var pods []podState
		if raw, err := os.ReadFile(states); err != nil || json.Unmarshal(raw, &pods) != nil {
			continue
		}
		for _, p := range pods {
			if p.Port <= 0 || started[p.Name] {
				continue
			}
			started[p.Name] = true
			readers.Go(func() {
				var waited map[float64]float64
				for next := time.Now(); sleepUntil(ctx, next); {
					r := poolReading{At: time.Now().UTC(), Server: p.Name}
					gauges, err := scrapeMetricsPrefix("http://"+podSpec{Port: p.Port}.address(), poolGaugePrefix, poolWaitBuckets)
					if r.Done = time.Now().UTC(); err != nil {
						r.Error = err.Error()
					}
					r.take(gauges)
					if err == nil {
						r.LiveWaitMs, waited = livePoolWait(gauges, waited)
					}
					mu.Lock()
					_ = enc.Encode(r)
					mu.Unlock()
					if next = next.Add(poolReadEvery); next.Before(time.Now()) {
						next = time.Now()
					}
				}
			})
		}
	}
}

// overloadPool is how long a caller can have queued for a connection of one pool: no longer than the
// time between two readings of a server that found a connection free.
type overloadPool struct {
	Pool     string `json:"pool"`
	Readings int    `json:"readings"`
	Unread   int    `json:"readings_failed"`
	Full     int    `json:"full"`
	AtMostMs int64  `json:"longest_wait_at_most_ms"`
}

func overloadPoolWaits(readings []poolReading, from, to time.Time) []overloadPool {
	byServer := map[string][]poolReading{}
	pools := map[string]*overloadPool{}
	for _, r := range readings {
		if r.Done.Before(from) || r.At.After(to) {
			continue
		}
		byServer[r.Server] = append(byServer[r.Server], r)
		for _, name := range r.Pools {
			if pools[name] == nil {
				pools[name] = &overloadPool{Pool: name}
			}
		}
	}
	for _, rs := range byServer {
		slices.SortFunc(rs, func(a, b poolReading) int { return a.At.Compare(b.At) })
		for name, out := range pools {
			if !slices.ContainsFunc(rs, func(r poolReading) bool { return slices.Contains(r.Pools, name) }) {
				continue
			}
			free := from
			for _, r := range rs {
				if out.Readings++; r.Error != "" {
					out.Unread++
					continue
				}
				if slices.Contains(r.Full, name) {
					out.Full++
					continue
				}
				out.AtMostMs = max(out.AtMostMs, r.Done.Sub(free).Milliseconds())
				free = r.At
			}
			out.AtMostMs = max(out.AtMostMs, to.Sub(free).Milliseconds())
		}
	}
	var all []overloadPool
	for _, p := range pools {
		all = append(all, *p)
	}
	slices.SortFunc(all, func(a, b overloadPool) int {
		return cmp.Or(cmp.Compare(b.Full, a.Full), cmp.Compare(a.Pool, b.Pool))
	})
	return all
}

func poolsMarkdown(pools []overloadPool) string {
	var b strings.Builder
	fmt.Fprint(&b, "\n## Waits for a connection by pool\n\nA caller queues only while every connection of the pool is in use, so no wait was longer than the time between two readings that found one free.\n\n| Pool | Readings | Failed readings | Every connection in use | The longest wait at most |\n| --- | --- | --- | --- | --- |\n")
	for _, p := range pools {
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %.1f s |\n", p.Pool, p.Readings, p.Unread, p.Full, float64(p.AtMostMs)/1000)
	}
	return b.String()
}
