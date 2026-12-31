package kvchunk

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/nats-io/nats.go/jetstream"
)

const MarkerGrace = 5 * time.Minute

type Markers struct {
	seen map[string]time.Time
}

func NewMarkers() *Markers { return &Markers{seen: map[string]time.Time{}} }

func (m *Markers) Delivered(entry kvwatch.Entry, now time.Time) {
	if entry.Op == kvwatch.OpPut || !wellFormed(entry.Key) {
		delete(m.seen, entry.Key)
		return
	}
	if _, ok := m.seen[entry.Key]; !ok {
		m.seen[entry.Key] = now
	}
}

func (m *Markers) Due(cutoff time.Time) []string {
	var due []string
	for key, seen := range m.seen {
		if !seen.After(cutoff) {
			due = append(due, key)
		}
	}
	slices.Sort(due)
	return due
}

func (m *Markers) Forget(keys []string) {
	for _, key := range keys {
		delete(m.seen, key)
	}
}

func PurgeMarkers(ctx context.Context, kv bus.KeyValue, keys []string) (int, error) {
	for _, key := range keys {
		if !wellFormed(key) {
			return 0, fmt.Errorf("purge the marker of %q: not a key in the shape of a chunk's, %s<generation>.<index>", key, Prefix)
		}
	}
	if len(keys) == 0 {
		return 0, nil
	}
	within := func() (context.Context, context.CancelFunc) {
		if _, ok := ctx.Deadline(); ok {
			return context.WithCancel(ctx)
		}
		return context.WithTimeout(ctx, bus.RequestTimeout)
	}
	opened, cancel := within()
	stream, answered, err := bus.BoundedOn(opened, kv, func() (jetstream.Stream, error) {
		return kv.Streams().Stream(opened, "KV_"+kv.Bucket())
	})
	cancel()
	eventline.APIError("PurgeMarkers", "STREAM.INFO", err)
	if !answered || err != nil {
		return 0, fmt.Errorf("open the stream of bucket %s to purge its chunk markers: %w", kv.Bucket(), bus.Reconnecting(err))
	}
	for purged, key := range keys {
		request, cancel := within()
		_, answered, err := bus.BoundedOn(request, kv, func() (struct{}, error) {
			return struct{}{}, stream.Purge(request, jetstream.WithPurgeSubject("$KV."+kv.Bucket()+"."+key))
		})
		cancel()
		eventline.APIError("PurgeMarkers", "STREAM.PURGE", err)
		if !answered || err != nil {
			return purged, fmt.Errorf("purge the marker of chunk %s: %w", key, bus.Reconnecting(err))
		}
	}
	return len(keys), nil
}
