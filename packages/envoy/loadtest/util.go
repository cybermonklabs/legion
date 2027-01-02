package main

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func sleepUntil(ctx context.Context, t time.Time) bool { return sleepUntilOn(ctx, clock.Real(), t) }

func sleepUntilOn(ctx context.Context, c clock.Clock, t time.Time) bool {
	d := t.Sub(c.Now())
	if d <= 0 {
		return ctx.Err() == nil
	}
	return c.Sleep(ctx, d) == nil
}

// fetchTo writes what url answers to path, as gzip with compressed.
func fetchTo(url, path string, compressed bool, timeout time.Duration, lg *log.Logger) {
	resp, err := (&http.Client{Timeout: timeout}).Get(url)
	if err != nil {
		lg.Printf("fetch %s: %v", redactURL(url), err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		lg.Printf("fetch %s: %d %s", redactURL(url), resp.StatusCode, trunc(b))
		return
	}
	f, err := os.Create(path)
	if err != nil {
		lg.Printf("create %s: %v", path, err)
		return
	}
	defer f.Close()
	var out io.Writer = f
	if compressed {
		packed := gzip.NewWriter(f)
		defer func() {
			if err := packed.Close(); err != nil {
				lg.Printf("write %s: %v", path, err)
			}
		}()
		out = packed
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		lg.Printf("fetch %s: %v", redactURL(url), err)
	}
}

func writeJSONFile(path string, v any, mode os.FileMode, lg *log.Logger) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		err = os.WriteFile(path, append(b, '\n'), mode&^0o111)
	}
	if err == nil {
		err = os.Chmod(path, mode&^0o111)
	}
	if err != nil {
		lg.Printf("write %s: %v", path, err)
	}
}

func writeIndentedJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// median is the middle of sorted, the mean of its two middle ones where it holds an even number.
func median(sorted []float64) float64 {
	n := len(sorted)
	return (sorted[(n-1)/2] + sorted[n/2]) / 2
}

func nearestRank[T cmp.Ordered](sorted []T, q float64) T {
	rank := int(math.Ceil(q * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

const metaMode os.FileMode = 0o600

const collectorChunk = 4096

type collector[T any] struct {
	mu     sync.Mutex
	chunks [][]T
}

func newCollector[T any](capacity int) *collector[T] {
	return &collector[T]{chunks: [][]T{make([]T, 0, capacity)}}
}

func (c *collector[T]) add(x T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	last := len(c.chunks) - 1
	if len(c.chunks[last]) == cap(c.chunks[last]) {
		c.chunks = append(c.chunks, make([]T, 0, collectorChunk))
		last++
	}
	c.chunks[last] = append(c.chunks[last], x)
}

func (c *collector[T]) snapshot() []T {
	c.mu.Lock()
	chunks := slices.Clone(c.chunks)
	c.mu.Unlock()
	return slices.Concat(chunks...)
}
