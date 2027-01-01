package kvchunk

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

func (c *Chunks) Fenced() int { return c.copy.FenceLen() }

type chunk struct {
	value []byte
	taken time.Time
}

type Chunks struct {
	copy kvwatch.Copy[chunk]
	now  func() time.Time
}

func NewChunks(now func() time.Time) *Chunks {
	c := &Chunks{now: now}
	c.copy = kvwatch.NewCopy(kvwatch.Rows[chunk]{Decode: c.decode})
	return c
}

func (c *Chunks) decode(entry kvwatch.Entry) (chunk, bool, error) {
	taken := c.now()
	if held, ok := c.copy.Get(entry.Key); ok {
		taken = held.taken
	}
	return chunk{value: entry.Value, taken: taken}, true, nil
}

func (c *Chunks) BeginRead(read kvwatch.Read) { c.copy.BeginRead(read) }

func (c *Chunks) Delivered(entry kvwatch.Entry) error {
	err := c.copy.Delivered(entry)
	if entry.Op != kvwatch.OpPut {
		c.copy.Forget(entry.Key)
	}
	return err
}

func (c *Chunks) CompleteRead() { c.copy.CompleteRead() }

func (c *Chunks) Join(value []byte) ([]byte, Layout, error) {
	layout, err := ReadLayout(value)
	if err != nil || !layout.Chunked() {
		return value, layout, err
	}
	record, err := layout.join(func(key string) ([]byte, error) {
		if held, ok := c.copy.Get(key); ok {
			return held.value, nil
		}
		return nil, fmt.Errorf("%w: the copy holds no %s", ErrDamaged, key)
	})
	return record, layout, err
}

func (c *Chunks) Unnamed(named func(generation string) bool, cutoff time.Time) []string {
	var unnamed []string
	for key, held := range c.copy.All() {
		if wellFormed(key) && !named(generation(key)) && held.taken.Before(cutoff) {
			unnamed = append(unnamed, key)
		}
	}
	slices.Sort(unnamed)
	return unnamed
}

func CollectionReady(ctx context.Context, watcher *kvwatch.Watcher, wait time.Duration, log *slog.Logger) (bool, error) {
	if !watcher.Following() {
		return false, nil
	}
	progress, err := watcher.WaitCaughtUp(ctx, cmp.Or(wait, WriteBound))
	if err != nil {
		return false, err
	}
	if !progress.CaughtUp {
		log.Warn(watcher.Name()+" skipped chunk collection: its cache is behind its bucket",
			slog.String("store", watcher.Name()),
			slog.Uint64("applied_seq", progress.Applied),
			slog.Uint64("last_seq", progress.LastSeq),
		)
		return false, nil
	}
	return watcher.Following() && len(watcher.Unread()) == 0, nil
}
