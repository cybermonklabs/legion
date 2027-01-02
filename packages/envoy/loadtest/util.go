package main

import (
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

func sleepUntil(ctx context.Context, t time.Time) bool {
	c := clock.Real()
	d := t.Sub(c.Now())
	if d <= 0 {
		return ctx.Err() == nil
	}
	return c.Sleep(ctx, d) == nil
}

func fetchTo(url, path string, timeout time.Duration, lg *log.Logger) {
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
	if _, err := io.Copy(f, resp.Body); err != nil {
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

const metaMode os.FileMode = 0o600

const collectorBlock = 1 << 16

// collector keeps its items in blocks that never move. A single growing slice would copy every item under the mutex at
// each growth. The runtime cannot preempt that copy, so a garbage collection that starts in it stops the whole generator.
type collector[T any] struct {
	mu     sync.Mutex
	blocks [][]T
}

func newCollector[T any](capacity int) *collector[T] {
	return &collector[T]{blocks: [][]T{make([]T, 0, capacity)}}
}

func (c *collector[T]) add(x T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	last := len(c.blocks) - 1
	if len(c.blocks[last]) == cap(c.blocks[last]) {
		c.blocks = append(c.blocks, make([]T, 0, collectorBlock))
		last++
	}
	c.blocks[last] = append(c.blocks[last], x)
}

func (c *collector[T]) snapshot() []T {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Concat(c.blocks...)
}
